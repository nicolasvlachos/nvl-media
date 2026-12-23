package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/database/postgres"
)

func TestDatabaseWaitCancellation(t *testing.T) {
	for _, mode := range []string{"read-pool", "write-pool", "write-lock", "migration-lock"} {
		t.Run(mode, func(t *testing.T) {
			c, cfg := isolatedPostgres(t)
			db := stdlib.OpenDB(*cfg)
			defer db.Close()
			db.SetMaxOpenConns(1)
			repo := postgres.New(db)
			must(t, repo.Migrate(c))
			blocker, e := db.BeginTx(c, nil)
			must(t, e)
			defer blocker.Rollback()
			if strings.HasSuffix(mode, "lock") {
				db.SetMaxOpenConns(2)
				_, e = blocker.ExecContext(c, "SELECT pg_advisory_xact_lock(1558467212,1)")
				must(t, e)
			}
			request, cancel := context.WithTimeout(c, 150*time.Millisecond)
			defer cancel()
			entered := false
			switch mode {
			case "read-pool":
				e = repo.Read(request, func(media.ReadTx) error { entered = true; return nil })
			case "migration-lock":
				e = repo.Migrate(request)
			default:
				e = repo.Update(request, func(media.WriteTx) error { entered = true; return nil })
			}
			if !errors.Is(request.Err(), context.DeadlineExceeded) || e == nil || entered {
				t.Fatalf("work ran after deadline: entered=%v err=%v", entered, e)
			}
			must(t, blocker.Rollback())
			must(t, repo.Migrate(c))
			must(t, repo.Update(c, func(media.WriteTx) error { return nil }))
			if db.Stats().InUse != 0 {
				t.Fatal("connection not returned")
			}
		})
	}
}

func TestMigrationRollbackAtEachStep(t *testing.T) {
	for i, step := range postgres.Migrations() {
		t.Run(step.Name, func(t *testing.T) {
			c, cfg := isolatedPostgres(t)
			db := stdlib.OpenDB(*cfg)
			defer db.Close()
			tx, e := db.BeginTx(c, nil)
			must(t, e)
			defer tx.Rollback()
			for _, m := range postgres.Migrations()[:i+1] {
				must(t, m.Apply(c, tx))
			}
			must(t, tx.Rollback())
			var absent bool
			must(t, db.QueryRowContext(c, "SELECT to_regclass('nvl_media_assets') IS NULL").Scan(&absent))
			if !absent {
				t.Fatal("partial schema persisted")
			}
			r := postgres.New(db)
			must(t, r.Migrate(c))
			must(t, r.Migrate(c))
			must(t, r.Read(c, func(tx media.ReadTx) error { _, e := tx.DueObjects(time.Now(), 1); return e }))
		})
	}
}

// Capture only the two scheduler queries in the measured read. Reuse
// their SQL and parameters so the cutoff is independent of the server zone.
type deadlineTrace struct{ queries []pgx.TraceQueryStartData }
type measureDeadlines struct{}

func (p *deadlineTrace) TraceQueryStart(c context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	if c.Value(measureDeadlines{}) == true && len(q.Args) > 0 {
		q.Args = append([]any(nil), q.Args...)
		p.queries = append(p.queries, q)
	}
	return c
}

func (*deadlineTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

type deadlinePlan struct {
	Node  string `json:"Node Type"`
	Index string `json:"Index Name"`
	// PostgreSQL 18 can return fractional per-loop row counts.
	Rows  float64 `json:"Actual Rows"`
	Loops float64 `json:"Actual Loops"`
	Hits  int     `json:"Shared Hit Blocks"`
	Reads int     `json:"Shared Read Blocks"`
	Plans []deadlinePlan
}

func (p deadlinePlan) indexes(t *testing.T) []string {
	t.Helper()
	if p.Loops == 0 {
		return nil
	}
	if p.Node == "Seq Scan" {
		t.Error("unexpected sequential scan of historical rows")
	}
	var used []string
	if p.Index != "" {
		used = append(used, p.Index)
	}
	for _, sub := range p.Plans {
		used = append(used, sub.indexes(t)...)
	}
	return used
}

func TestLargeDeadlineHistory(t *testing.T) {
	c, cfg := isolatedPostgres(t)
	trace := &deadlineTrace{}
	cfg.Tracer = trace
	cfg.RuntimeParams["timezone"] = "Asia/Kathmandu"
	db := stdlib.OpenDB(*cfg)
	defer db.Close()
	repo := postgres.New(db)
	must(t, repo.Migrate(c))
	n := 1000
	if os.Getenv("NVL_TEST_STRESS") == "1" {
		n = 1000000
	}
	now := time.Date(2030, 1, 1, 0, 0, 0, 555, time.UTC)
	// Historical jobs are terminal. Confirmed removals are next due in the future.
	for _, q := range []string{
		`INSERT INTO nvl_media_jobs (id,state,run_at,run_at_ns,lease_until,lease_until_ns,payload)
 SELECT lpad(to_hex(i),32,'0')::uuid,'succeeded','2020-01-01',0,'2020-01-01',0,'{"State":"succeeded"}' FROM generate_series(1,$1::integer) i`,
		`INSERT INTO nvl_media_objects (disk,object_key,state,created_at,not_before,attempts,write_confirmed)
 SELECT 'pub','history/'||i,'removed','2020-01-01','2032-01-01',1,true FROM generate_series(1,$1::integer) i`,
	} {
		_, e := db.ExecContext(c, q, n)
		must(t, e)
	}
	must(t, repo.Update(c, func(tx media.WriteTx) error {
		for i := 1; i <= 128; i++ {
			due := now.Add(time.Duration(i-64) * time.Nanosecond)
			if e := tx.InsertJob(media.Job{ID: media.JobID(recordID(i)), State: media.JobPending, RunAt: due}); e != nil {
				return e
			}
			if e := tx.InsertObject(media.ObjectRecord{Disk: "pub", Key: fmt.Sprintf("new/%03d", i), State: media.ObjectGarbage, WriteConfirmed: true, CreatedAt: now.Add(-time.Hour), NotBefore: due}); e != nil {
				return e
			}
		}
		return nil
	}))
	_, e := db.ExecContext(c, "ANALYZE nvl_media_jobs; ANALYZE nvl_media_objects")
	must(t, e)
	for _, table := range []string{"nvl_media_jobs", "nvl_media_objects"} {
		var count int
		must(t, db.QueryRowContext(c, "SELECT count(*) FROM "+table).Scan(&count))
		if count != n+128 {
			t.Fatal(table, count)
		}
	}
	for _, limit := range []int{1, 32, 100} {
		readCtx := context.WithValue(c, measureDeadlines{}, limit == 32)
		before := time.Now()
		must(t, repo.Read(readCtx, func(tx media.ReadTx) error {
			jobs, e := tx.DueJobs(now, limit)
			if e != nil {
				return e
			}
			objects, e := tx.DueObjects(now, limit)
			if e != nil {
				return e
			}
			if len(jobs) != min(limit, 64) || len(objects) != len(jobs) {
				return fmt.Errorf("wrong due rows %d %d", len(jobs), len(objects))
			}
			for i, j := range jobs {
				if string(j.ID) != recordID(i+1) || objects[i].Key != fmt.Sprintf("new/%03d", i+1) {
					return fmt.Errorf("wrong order at %d", i)
				}
			}
			return nil
		}))
		t.Logf("historical rows per table=%d limit=%d due jobs and objects=%v", n, limit, time.Since(before))
	}
	if len(trace.queries) != 2 {
		t.Fatalf("expected job and object polls, got %d queries", len(trace.queries))
	}
	for i, q := range trace.queries {
		var raw []byte
		must(t, db.QueryRowContext(c, "EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) "+q.SQL, q.Args...).Scan(&raw))
		var explain []struct{ Plan deadlinePlan }
		must(t, json.Unmarshal(raw, &explain))
		if len(explain) != 1 || explain[0].Plan.Rows != 32 {
			t.Fatal("plan did not execute the same 32-row poll")
		}
		if n >= 1000000 {
			plan := explain[0].Plan
			// The planner may choose either an ordered partial index or a
			// timestamp index with an incremental sort, depending on statistics.
			indexes := plan.indexes(t)
			if len(indexes) == 0 {
				t.Error("historical data was not skipped by an index")
			}
			t.Logf("%s 32 rows, shared blocks=%d, indexes=%v", []string{"jobs", "objects"}[i], plan.Hits+plan.Reads, indexes)
		}
	}
}
