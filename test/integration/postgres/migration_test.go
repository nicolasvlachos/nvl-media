package integration_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math/rand"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/database/memory"
	"github.com/nicolasvlachos/nvl-media/media/database/postgres"
)

func installConfirmedWrites(t *testing.T, ctx context.Context, db *sql.DB) {
	t.Helper()
	_, e := db.ExecContext(ctx, postgres.Schema+postgres.UpgradePins+postgres.UpgradeConfirmedWrites)
	must(t, e)
}
func recordID(i int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", i) }
func TestMigration(t *testing.T) {
	for _, zone := range []struct {
		name    string
		seconds int
	}{{"UTC", 0}, {"Kathmandu", 20700}, {"Kiritimati", 50400}, {"Marquesas", -34200}} {
		t.Run(zone.name, func(t *testing.T) {
			ctx, cfg := isolatedPostgres(t)
			cfg.RuntimeParams["timezone"] = "America/New_York"
			db := stdlib.OpenDB(*cfg)
			defer db.Close()
			installConfirmedWrites(t, ctx, db)
			loc := time.FixedZone(zone.name, zone.seconds)
			// Include the epoch, negative timestamps, leap day, DST and rollover.
			anchors := []time.Time{
				time.Date(1969, 12, 31, 23, 59, 59, 0, loc), time.Date(1970, 1, 1, 0, 0, 0, 0, loc), time.Date(2000, 2, 29, 23, 59, 59, 0, loc),
				time.Date(2026, 3, 8, 1, 59, 59, 0, loc), time.Date(2026, 11, 1, 1, 30, 0, 0, loc), time.Date(2038, 1, 19, 3, 14, 7, 0, loc)}
			times := []time.Time{}
			for _, ns := range []int{0, 100000000, 120000000, 123000000, 123400000, 123450000, 123456000, 123456700, 123456780, 123456789, 999999999} {
				times = append(times, anchors[len(times)%len(anchors)].Add(time.Duration(ns)))
			}
			for ns := 0; ns < 1000; ns++ {
				times = append(times, anchors[ns%len(anchors)].Add(time.Duration(999999000+ns)))
			}
			tx, e := db.BeginTx(ctx, nil)
			must(t, e)
			for i, at := range times {
				id := recordID(i + 1)
				lease := at.Add(time.Duration(i%13 - 6))
				if i%7 == 0 {
					lease = time.Time{}
				}
				job := media.Job{ID: media.JobID(id), State: media.JobPending, RunAt: at, LeaseUntil: lease, MaxAttempts: 5}
				upload := media.UploadSession{ID: media.UploadID(id), State: media.UploadReceiving, ExpiresAt: at, LeaseUntil: lease, Filename: "δοκιμή.pdf"}
				if i%7 != 0 {
					job.State = media.JobRunning
					upload.State = media.UploadCompleting
				}
				jb, e := json.Marshal(job)
				must(t, e)
				ub, e := json.Marshal(upload)
				must(t, e)
				_, e = tx.ExecContext(ctx, "INSERT INTO nvl_media_jobs VALUES ($1,$2,$3,$4,$5::jsonb)", id, job.State, at.Round(time.Microsecond), lease.Round(time.Microsecond), string(jb))
				must(t, e)
				_, e = tx.ExecContext(ctx, "INSERT INTO nvl_media_upload_sessions VALUES ($1,$2,$3::jsonb)", id, at.Round(time.Microsecond), string(ub))
				must(t, e)
			}
			must(t, tx.Commit())
			digest := func() string {
				var s string
				must(t, db.QueryRowContext(ctx, "SELECT md5(string_agg(j.payload::text||u.payload::text,',' ORDER BY j.id)) FROM nvl_media_jobs j JOIN nvl_media_upload_sessions u USING(id)").Scan(&s))
				return s
			}
			before := digest()
			repo := postgres.New(db)
			must(t, repo.Migrate(ctx))
			must(t, repo.Migrate(ctx))
			t.Run("json-preserved", func(t *testing.T) {
				if digest() != before {
					t.Fatal("payloads changed")
				}
			})
			rows, e := db.QueryContext(ctx, "SELECT j.run_at,j.run_at_ns,j.lease_until,j.lease_until_ns,u.expires_at,u.expires_at_ns,u.lease_until,u.lease_until_ns FROM nvl_media_jobs j JOIN nvl_media_upload_sessions u USING(id) ORDER BY j.id")
			must(t, e)
			defer rows.Close()
			type pair struct {
				ts time.Time
				ns int
			}
			var got [][4]pair
			for rows.Next() {
				var v [4]pair
				must(t, rows.Scan(&v[0].ts, &v[0].ns, &v[1].ts, &v[1].ns, &v[2].ts, &v[2].ns, &v[3].ts, &v[3].ns))
				got = append(got, v)
			}
			must(t, rows.Err())
			if len(got) != len(times) {
				t.Fatal(len(got))
			}
			for k, name := range []string{"run", "job-lease", "expiry", "session-lease"} {
				t.Run(name, func(t *testing.T) {
					for i, at := range times {
						want := at
						if k%2 == 1 {
							want = at.Add(time.Duration(i%13 - 6))
							if i%7 == 0 {
								want = time.Time{}
							}
						}
						p := got[i][k]
						if !p.ts.Equal(want.Truncate(time.Microsecond)) || p.ns != want.Nanosecond()%1000 {
							t.Fatalf("row %d: %s + %d != %s", i, p.ts, p.ns, want)
						}
					}
				})
			}
		})
	}
}
func TestUpgradeRecovery(t *testing.T) {
	for _, mode := range []string{"advisory-wait", "reader-lock", "late-bad-time", "bad-job", "missing-lease", "parallel", "partial-ddl", "index-failure", "nonstandard-strings"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cfg := isolatedPostgres(t)
			if mode == "nonstandard-strings" {
				cfg.RuntimeParams["standard_conforming_strings"] = "off"
			}
			db := stdlib.OpenDB(*cfg)
			defer db.Close()
			installConfirmedWrites(t, ctx, db)
			at := time.Date(2026, 12, 31, 23, 59, 59, 999999999, time.UTC)
			id := recordID(17)
			jb, e := json.Marshal(media.Job{ID: media.JobID(id), State: media.JobPending, RunAt: at})
			must(t, e)
			ub, e := json.Marshal(media.UploadSession{ID: media.UploadID(id), State: media.UploadReceiving, ExpiresAt: at})
			must(t, e)
			exec := func(s string, args ...any) { t.Helper(); _, err := db.ExecContext(ctx, s, args...); must(t, err) }
			exec("INSERT INTO nvl_media_jobs VALUES($1,'pending',$2,$2,$3::jsonb)", id, at, string(jb))
			exec("INSERT INTO nvl_media_upload_sessions VALUES($1,$2,$3::jsonb)", id, at, string(ub))
			repo := postgres.New(db)
			switch mode {
			case "parallel":
				var wg sync.WaitGroup
				errs := make([]error, 6)
				start := make(chan struct{})
				for i := range errs {
					wg.Add(1)
					go func() { defer wg.Done(); <-start; errs[i] = repo.Migrate(ctx) }()
				}
				close(start)
				wg.Wait()
				for _, e := range errs {
					must(t, e)
				}
			case "partial-ddl":
				exec("ALTER TABLE nvl_media_jobs ADD COLUMN run_at_ns smallint")
				exec("ALTER TABLE nvl_media_upload_sessions ADD COLUMN lease_until timestamptz")
			case "nonstandard-strings":
			default:
				work, cancel := context.WithCancel(ctx)
				defer cancel()
				var held *sql.Tx
				switch mode {
				case "advisory-wait", "reader-lock":
					held, e = db.BeginTx(ctx, nil)
					must(t, e)
					defer held.Rollback()
					stmt := "SELECT pg_advisory_xact_lock(1558467212,1)"
					if mode == "reader-lock" {
						stmt = "LOCK TABLE nvl_media_upload_sessions IN ACCESS SHARE MODE"
					}
					_, e = held.ExecContext(ctx, stmt)
					must(t, e)
					work, cancel = context.WithTimeout(ctx, 250*time.Millisecond)
					defer cancel()
				case "late-bad-time":
					exec("UPDATE nvl_media_upload_sessions SET payload=jsonb_set(payload,'{ExpiresAt}',to_jsonb('bad'::text))")
				case "bad-job":
					exec("UPDATE nvl_media_jobs SET payload=jsonb_set(payload,'{RunAt}',to_jsonb('bad'::text))")
				case "missing-lease":
					exec("UPDATE nvl_media_upload_sessions SET payload=payload-'LeaseUntil'")
				case "index-failure":
					exec("CREATE VIEW nvl_media_active_expiry AS SELECT 1 AS test") // IF NOT EXISTS may see an unrelated relation.
				}
				e = repo.Migrate(work)
				if held != nil {
					must(t, held.Rollback())
				}
				if mode == "index-failure" && e == nil {
					var n int
					must(t, db.QueryRowContext(ctx, "SELECT count(*) FROM pg_indexes WHERE schemaname=current_schema() AND indexname='nvl_media_active_expiry'").Scan(&n))
					if n != 1 {
						t.Fatal("success but the required index is absent after a same-name relation collision")
					}
					return
				}
				if e == nil {
					t.Fatal("expected interrupted upgrade")
				}
				var n int
				must(t, db.QueryRowContext(ctx, "SELECT count(*) FROM information_schema.columns WHERE table_schema=current_schema() AND table_name IN ('nvl_media_jobs','nvl_media_upload_sessions') AND column_name LIKE '%_ns'").Scan(&n))
				if n != 0 {
					t.Fatal("partial upgrade")
				}
				if mode == "index-failure" {
					exec("DROP VIEW nvl_media_active_expiry")
				}
				exec("UPDATE nvl_media_jobs SET payload=$1::jsonb", string(jb))
				exec("UPDATE nvl_media_upload_sessions SET payload=$1::jsonb", string(ub))
			}
			must(t, repo.Migrate(ctx))
			var jobs, uploads, indexes int
			must(t, db.QueryRowContext(ctx, "SELECT (SELECT count(*) FROM nvl_media_jobs WHERE run_at_ns=999),(SELECT count(*) FROM nvl_media_upload_sessions WHERE expires_at_ns=999),(SELECT count(*) FROM pg_indexes WHERE schemaname=current_schema() AND indexname IN ('nvl_media_pending_run','nvl_media_running_lease','nvl_media_active_expiry'))").Scan(&jobs, &uploads, &indexes))
			if jobs != 1 || uploads != 1 || indexes != 3 {
				t.Fatalf("jobs=%d uploads=%d indexes=%d", jobs, uploads, indexes)
			}
		})
	}
}
func TestDueParity(t *testing.T) {
	ctx, cfg := isolatedPostgres(t)
	base := time.Date(2026, 12, 31, 23, 59, 59, 999999999, time.UTC)
	for _, plan := range []string{"force_custom_plan", "force_generic_plan"} {
		cfg.RuntimeParams["plan_cache_mode"] = plan
		db := stdlib.OpenDB(*cfg)
		defer db.Close()
		pg := postgres.New(db)
		must(t, pg.Migrate(ctx))
		_, e := db.ExecContext(ctx, "TRUNCATE nvl_media_jobs,nvl_media_upload_sessions")
		must(t, e)
		mem := memory.New()
		for _, repo := range []media.Repository{mem, pg} {
			randgen := rand.New(rand.NewSource(20261220))
			must(t, repo.Update(ctx, func(tx media.WriteTx) error {
				for i := 1; i <= 320; i++ {
					id := recordID(i)
					run := base.Add(time.Duration(randgen.Intn(4001) - 2000))
					lease := base.Add(time.Duration(randgen.Intn(4001) - 2000))
					if i%5 == 0 {
						run = base
					}
					if i%11 == 0 {
						lease = base
					}
					job := media.Job{ID: media.JobID(id), State: []media.JobState{media.JobPending, media.JobRunning, media.JobSucceeded, media.JobFailed}[i%4], RunAt: run, LeaseUntil: lease}
					u := media.UploadSession{ID: media.UploadID(id), State: []media.UploadState{media.UploadReceiving, media.UploadCompleting, media.UploadFinished, media.UploadAborted}[i%4], ExpiresAt: run, LeaseUntil: lease}
					if e := tx.InsertJob(job); e != nil {
						return e
					}
					if e := tx.InsertUploadSession(u); e != nil {
						return e
					}
					if i%3 == 0 {
						job.RunAt, job.LeaseUntil = lease, run
						u.ExpiresAt, u.LeaseUntil = lease, run
						if e := tx.SaveJob(job); e != nil {
							return e
						}
						if e := tx.SaveUploadSession(u); e != nil {
							return e
						}
					}
				}
				return nil
			}))
		}
		for _, delta := range []int{-2001, -1500, -1000, -999, -501, -1, 0, 1, 499, 999, 1000, 1500, 2001} {
			for _, limit := range []int{0, 1, 2, 3, 16, 100, 1000} {
				t.Run(fmt.Sprintf("%s/%+dns/limit%d", plan, delta, limit), func(t *testing.T) {
					at := base.Add(time.Duration(delta)).In(time.FixedZone("zone", -12600))
					collect := func(r media.Repository) []string {
						var out []string
						must(t, r.Read(ctx, func(tx media.ReadTx) error {
							j, e := tx.DueJobs(at, limit)
							if e != nil {
								return e
							}
							for _, x := range j {
								out = append(out, "j"+string(x.ID))
							}
							u, e := tx.DueUploads(at, limit)
							if e != nil {
								return e
							}
							for _, x := range u {
								out = append(out, "u"+string(x.ID))
							}
							return nil
						}))
						return out
					}
					if !slices.Equal(collect(mem), collect(pg)) {
						t.Fatal("mismatched eligibility or order")
					}
				})
			}
		}
	}
}
