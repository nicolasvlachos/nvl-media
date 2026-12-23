package integration_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/database/postgres"
)

// Run only the forward step, as a Laravel installation with five ledger
// entries would. The original SQL deliberately accepts an existing column.
func TestJournalConstraints(t *testing.T) {
	for _, tc := range []struct {
		name, declaration, remainder string
		reject                       bool
	}{
		{"nullable", "smallint", "NULL", false},
		{"no-default", "smallint", "713", false},
		{"missing-bound", "smallint NOT NULL DEFAULT 0", "999", false},
		{"healthy", "smallint NOT NULL DEFAULT 0 CHECK(not_before_ns BETWEEN 0 AND 999)", "221", false},
		{"default", "smallint DEFAULT 1", "1", true},
		{"integer", "integer DEFAULT 0", "999", true},
		{"negative", "smallint DEFAULT 0", "-1", true},
		{"over", "smallint DEFAULT 0", "1000", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, db := startUpgrade(t, "step4")
			_, err := db.ExecContext(ctx, "ALTER TABLE nvl_media_objects ADD COLUMN not_before_ns "+tc.declaration+"; UPDATE nvl_media_objects SET not_before_ns="+tc.remainder+";"+postgres.UpgradeJournalPrecision)
			must(t, err)
			_, err = db.ExecContext(ctx, "SET quote_all_identifiers=on")
			must(t, err)
			repo := postgres.New(db)
			check := func() error {
				return repo.Read(ctx, func(tx media.ReadTx) error { return tx.(interface{ CheckJournalSchema() error }).CheckJournalSchema() })
			}
			if (check() == nil) != (tc.name == "healthy") {
				t.Fatal("unexpected readiness before migration")
			}
			apply := func() error {
				tx, e := db.BeginTx(ctx, nil)
				if e != nil {
					return e
				}
				defer tx.Rollback()
				if e = postgres.Migrations()[5].Apply(ctx, tx); e != nil {
					return e
				}
				return tx.Commit()
			}
			err = apply()
			if tc.reject {
				if err == nil || !strings.Contains(err.Error(), "not_before_ns") {
					t.Fatalf("expected named migration failure, got %v", err)
				}
				if check() == nil {
					t.Fatal("unsafe schema reported ready")
				}
			} else {
				must(t, err)
				must(t, apply())
				must(t, check())
			}
			var actual, quoted string
			must(t, db.QueryRowContext(ctx, "SELECT not_before_ns::text, current_setting('quote_all_identifiers') FROM nvl_media_objects WHERE object_key='before'").Scan(&actual, &quoted))
			want := tc.remainder
			if want == "NULL" {
				want = "0"
			}
			if actual != want || quoted != "on" {
				t.Fatalf("got remainder %q, quoting %q", actual, quoted)
			}
		})
	}
}

// A later lease can have an earlier run/expiry. Exercise the exact probe
// boundary in both plan modes, including a tie where the ID decides.
func TestMixedLeases(t *testing.T) {
	ctx, cfg := isolatedPostgres(t)
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, plan := range []string{"force_custom_plan", "force_generic_plan"} {
		cfg.RuntimeParams["plan_cache_mode"] = plan
		db := stdlib.OpenDB(*cfg)
		defer db.Close()
		db.SetMaxOpenConns(1)
		repo := postgres.New(db)
		must(t, repo.Migrate(ctx))
		_, err := db.ExecContext(ctx, "TRUNCATE nvl_media_jobs,nvl_media_upload_sessions")
		must(t, err)
		must(t, repo.Update(ctx, func(tx media.WriteTx) error {
			for i := 1; i <= 260; i++ {
				id := recordID(i)
				run := base.Add(-time.Duration(i/2+1) * time.Nanosecond)
				lease := base.Add(time.Duration(i) * time.Nanosecond)
				if err := tx.InsertJob(media.Job{ID: media.JobID(id), State: media.JobRunning, RunAt: run, LeaseUntil: lease}); err != nil {
					return err
				}
				if err := tx.InsertUploadSession(media.UploadSession{ID: media.UploadID(id), State: media.UploadCompleting, ExpiresAt: run, LeaseUntil: lease}); err != nil {
					return err
				}
			}
			return nil
		}))
		for _, eligible := range []int{1, 100, 128, 129, 257} {
			for _, limit := range []int{1, 2, 100, 300} {
				t.Run(fmt.Sprintf("%s/due%d/limit%d", plan, eligible, limit), func(t *testing.T) {
					at := base.Add(time.Duration(eligible) * time.Nanosecond)
					must(t, repo.Read(ctx, func(tx media.ReadTx) error {
						jobs, err := tx.DueJobs(at, limit)
						if err != nil {
							return err
						}
						uploads, err := tx.DueUploads(at, limit)
						if err != nil {
							return err
						}
						want := min(eligible, limit)
						if len(jobs) != want || len(uploads) != want {
							return fmt.Errorf("wanted %d jobs and uploads, got %d and %d", want, len(jobs), len(uploads))
						}
						pos := 0
						for pair := eligible / 2; pair >= 0; pair-- {
							for _, i := range []int{2 * pair, 2*pair + 1} {
								if i < 1 || i > eligible || pos == want {
									continue
								}
								id := recordID(i)
								if string(jobs[pos].ID) != id || string(uploads[pos].ID) != id {
									return fmt.Errorf("incorrect deadline or tie order at %d, want %s", pos, id)
								}
								pos++
							}
						}
						return nil
					}))
				})
			}
		}
	}
}
