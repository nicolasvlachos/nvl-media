package integration_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/database/memory"
	"github.com/nicolasvlachos/nvl-media/media/database/postgres"
)

// The earlier ID is not yet due. A post-LIMIT filter would starve the second row.
func TestDeadlineBatchLimit(t *testing.T) {
	for _, backend := range []string{"postgres", "memory"} {
		for _, offset := range []int{0, 20700, -12600} {
			for _, ns := range []int{0, 999999000} {
				t.Run(fmt.Sprintf("%s/zone%+d/%dns", backend, offset, ns), func(t *testing.T) {
					ctx, cfg := isolatedPostgres(t)
					var repo media.Repository = memory.New()
					if backend == "postgres" {
						db := stdlib.OpenDB(*cfg)
						defer db.Close()
						pg := postgres.New(db)
						must(t, pg.Migrate(ctx))
						repo = pg
					}
					now := time.Date(2026, 1, 1, 0, 0, 59, ns, time.FixedZone("zone", offset))
					id := func(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }
					must(t, repo.Update(ctx, func(tx media.WriteTx) error {
						for i, delta := range []int{999, 0} {
							at := now.Add(time.Duration(delta))
							if e := tx.InsertJob(media.Job{ID: media.JobID(id(i)), Kind: media.PurgeJob, State: media.JobPending, RunAt: at, LeaseUntil: at, MaxAttempts: 5}); e != nil {
								return e
							}
							if e := tx.InsertUploadSession(media.UploadSession{ID: media.UploadID(id(i)), State: media.UploadCompleting, ExpiresAt: now.Add(-time.Hour), LeaseUntil: at}); e != nil {
								return e
							}
						}
						return nil
					}))
					must(t, repo.Read(ctx, func(tx media.ReadTx) error {
						jobs, e := tx.DueJobs(now.UTC(), 1)
						if e != nil {
							return e
						}
						if len(jobs) != 1 || jobs[0].ID != media.JobID(id(1)) {
							t.Error("wrong job won bounded selection")
						}
						sessions, e := tx.DueUploads(now.UTC(), 1)
						if e != nil {
							return e
						}
						if len(sessions) != 1 || sessions[0].ID != media.UploadID(id(1)) {
							t.Error("wrong session won bounded selection")
						}
						jobs, e = tx.DueJobs(now.Add(time.Microsecond), 2)
						if e != nil {
							return e
						}
						if len(jobs) != 2 {
							t.Error("both jobs should be due")
						}
						return nil
					}))
				})
			}
		}
	}
}
