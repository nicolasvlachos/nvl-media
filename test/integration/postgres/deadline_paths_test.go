package integration_test

import (
	"fmt"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/database/postgres"
)

// Probe location must never affect the ordered batch or the exact lease cutoff.
func TestDeadlinePaths(t *testing.T) {
	ctx, cfg := isolatedPostgres(t)
	base := time.Date(2038, 1, 19, 3, 14, 7, 999999000, time.UTC)
	for _, plan := range []string{"force_generic_plan", "force_custom_plan"} {
		cfg.RuntimeParams["plan_cache_mode"] = plan
		db := stdlib.OpenDB(*cfg)
		defer db.Close()
		db.SetMaxOpenConns(1)
		repo := postgres.New(db)
		must(t, repo.Migrate(ctx))
		for _, first := range []int{1, 32, 33, 1025} {
			_, err := db.ExecContext(ctx, "TRUNCATE nvl_media_jobs,nvl_media_upload_sessions")
			must(t, err)
			must(t, repo.Update(ctx, func(tx media.WriteTx) error {
				for i := 1; i <= 2048; i++ {
					// Eligibility order is reversed within the eligible suffix.
					id := recordID(i)
					run := base.Add(time.Duration(i-3000) * time.Microsecond)
					lease := base.Add(time.Nanosecond)
					if i >= first {
						lease = base.Add(time.Duration(first-i) * time.Microsecond)
					}
					if err := tx.InsertJob(media.Job{ID: media.JobID(id), State: media.JobRunning, RunAt: run, LeaseUntil: lease}); err != nil {
						return err
					}
					if err := tx.InsertUploadSession(media.UploadSession{ID: media.UploadID(id), State: media.UploadCompleting, ExpiresAt: run, LeaseUntil: lease}); err != nil {
						return err
					}
				}
				return nil
			}))
			for _, n := range []int{0, 2, 128, 129, 1000, 3000} {
				t.Run(fmt.Sprintf("%s/first%d/n%d", plan, first, n), func(t *testing.T) {
					must(t, repo.Read(ctx, func(tx media.ReadTx) error {
						jobs, e := tx.DueJobs(base, n)
						if e != nil {
							return e
						}
						uploads, e := tx.DueUploads(base, n)
						if e != nil {
							return e
						}
						want := min(n, 2049-first)
						if len(jobs) != want || len(uploads) != want {
							return fmt.Errorf("wanted %d jobs and uploads, got %d and %d", want, len(jobs), len(uploads))
						}
						for i := range want {
							id := recordID(first + i)
							if string(jobs[i].ID) != id || string(uploads[i].ID) != id {
								return fmt.Errorf("unexpected deadline order at %d", i)
							}
						}
						return nil
					}))
				})
			}
		}
	}
}

// The timed workload is opt-in. The ordinary regression still checks for
// lost updates, using the exact same transaction and a shorter run.
func TestConcurrentWriters(t *testing.T) {
	for _, workers := range []int{1, 4, 16} {
		t.Run(fmt.Sprint(workers), func(t *testing.T) {
			ctx, cfg := isolatedPostgres(t)
			db := stdlib.OpenDB(*cfg)
			defer db.Close()
			db.SetMaxOpenConns(workers)
			repo := postgres.New(db)
			if os.Getenv("NVL_TEST_WRITER_LIMIT") == "1" {
				var err error
				repo, err = postgres.NewWithWriterLimit(db, 1)
				must(t, err)
			}
			must(t, repo.Migrate(ctx))
			_, err := db.ExecContext(ctx, installOldSchema)
			must(t, err)
			rounds := 8
			if os.Getenv("NVL_TEST_STRESS") == "1" {
				rounds = 3000
			}
			total := workers * rounds
			latency := make([]time.Duration, total)
			entry := make([]time.Duration, total)
			failures := make([]error, workers)
			var wg sync.WaitGroup
			gate := make(chan struct{})
			for id := range workers {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-gate
					for j := range rounds {
						index := id*rounds + j
						start := time.Now()
						failures[id] = repo.Update(ctx, func(tx media.WriteTx) error {
							entry[index] = time.Since(start)
							v, e := tx.Object("private", "before")
							if e != nil {
								return e
							}
							v.Attempts++
							return tx.SaveObject(v)
						})
						latency[index] = time.Since(start)
						if failures[id] != nil {
							return
						}
					}
				}()
			}
			start := time.Now()
			close(gate)
			wg.Wait()
			elapsed := time.Since(start)
			for _, e := range failures {
				must(t, e)
			}
			var count int
			must(t, db.QueryRowContext(ctx, "SELECT attempts FROM nvl_media_objects WHERE object_key='before'").Scan(&count))
			if count != total {
				t.Fatalf("persisted %d of %d", count, total)
			}
			slices.Sort(latency)
			slices.Sort(entry)
			t.Logf("writers=%d writes=%d writes_per_sec=%.1f p50_us=%d p95_us=%d p99_us=%d entry_p95_us=%d", workers, total, float64(total)/elapsed.Seconds(), latency[total/2].Microseconds(), latency[total*95/100].Microseconds(), latency[total*99/100].Microseconds(), entry[total*95/100].Microseconds())
		})
	}
}
