package integration_test

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/database/postgres"
)

// Older drivers may round a timestamp into the next second. The JSON snapshot
// still contains the original instant. Check migration, repeated migration,
// saves and ordering with a smaller ID deliberately assigned to the later row.
func TestDeadlineUpgrade(t *testing.T) {
	ctx, cfg := isolatedPostgres(t)
	db := stdlib.OpenDB(*cfg)
	defer db.Close()
	_, err := db.ExecContext(ctx, postgres.Schema+postgres.UpgradePins+postgres.UpgradeConfirmedWrites)
	must(t, err)
	repo := postgres.New(db)
	at := time.Date(2026, 1, 1, 0, 0, 59, 999999999, time.FixedZone("zone", 20700))
	id := func(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }
	for i := 1; i <= 2; i++ {
		deadline := at.Add(time.Duration(1 - i))
		job := media.Job{ID: media.JobID(id(i)), State: media.JobRunning, RunAt: deadline, LeaseUntil: deadline, MaxAttempts: 5}
		session := media.UploadSession{ID: media.UploadID(id(i)), State: media.UploadCompleting, ExpiresAt: deadline, LeaseUntil: deadline}
		b, e := json.Marshal(job)
		must(t, e)
		_, e = db.ExecContext(ctx, "INSERT INTO nvl_media_jobs(id,state,run_at,lease_until,payload) VALUES ($1,'running',$2,$2,$3::jsonb)", id(i), at.Round(time.Microsecond), string(b))
		must(t, e)
		b, e = json.Marshal(session)
		must(t, e)
		_, e = db.ExecContext(ctx, "INSERT INTO nvl_media_upload_sessions(id,expires_at,payload) VALUES ($1,$2,$3::jsonb)", id(i), at.Round(time.Microsecond), string(b))
		must(t, e)
	}
	must(t, repo.Migrate(ctx))
	must(t, repo.Migrate(ctx))
	check := func(t *testing.T, when time.Time, limit int, want ...int) {
		t.Helper()
		must(t, repo.Read(ctx, func(tx media.ReadTx) error {
			jobs, e := tx.DueJobs(when, limit)
			if e != nil {
				return e
			}
			uploads, e := tx.DueUploads(when, limit)
			if e != nil {
				return e
			}
			if len(jobs) != len(want) || len(uploads) != len(want) {
				return fmt.Errorf("at %v got %d jobs and %d uploads, want %d", when, len(jobs), len(uploads), len(want))
			}
			for j, k := range want {
				if string(jobs[j].ID) != id(k) || string(uploads[j].ID) != id(k) {
					return fmt.Errorf("wrong order at index %d", j)
				}
			}
			return nil
		}))
	}
	t.Run("before", func(t *testing.T) { check(t, at.Add(-2), 2) })
	t.Run("first", func(t *testing.T) { check(t, at.Add(-1), 2, 2) })
	t.Run("limit", func(t *testing.T) { check(t, at, 1, 2) })
	t.Run("both", func(t *testing.T) { check(t, at, 2, 2, 1) })
	must(t, repo.Update(ctx, func(tx media.WriteTx) error {
		j, e := tx.Job(media.JobID(id(2)))
		if e != nil {
			return e
		}
		j.State = media.JobPending
		j.RunAt = at.Add(time.Second)
		if e = tx.SaveJob(j); e != nil {
			return e
		}
		u, e := tx.UploadSession(media.UploadID(id(2)))
		if e != nil {
			return e
		}
		u.LeaseUntil = j.RunAt
		return tx.SaveUploadSession(u)
	}))
	t.Run("updated-before", func(t *testing.T) { check(t, at.Add(time.Second-1), 2, 1) })
	// Jobs order by run time, sessions by original expiry.
	t.Run("updated-at", func(t *testing.T) {
		must(t, repo.Read(ctx, func(tx media.ReadTx) error {
			jobs, e := tx.DueJobs(at.Add(time.Second), 2)
			if e != nil {
				return e
			}
			uploads, e := tx.DueUploads(at.Add(time.Second), 2)
			if e != nil {
				return e
			}
			if len(jobs) != 2 || len(uploads) != 2 || string(jobs[0].ID) != id(1) || string(uploads[0].ID) != id(2) {
				return fmt.Errorf("incorrect post-save selection")
			}
			return nil
		}))
	})
}
