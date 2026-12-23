package integration_test

import (
	"context"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/database/memory"
	"github.com/nicolasvlachos/nvl-media/media/database/postgres"
	"github.com/nicolasvlachos/nvl-media/media/storage"
)

func TestDeadlines(t *testing.T) {
	ctx, cfg := isolatedPostgres(t)
	db := stdlib.OpenDB(*cfg)
	defer db.Close()
	pg := postgres.New(db)
	must(t, pg.Migrate(ctx))
	for _, backend := range []struct {
		name string
		repo media.Repository
	}{{"memory", memory.New()}, {"postgres", pg}} {
		r := backend.repo
		for i, ns := range []int{0, 1, 499, 500, 501, 999} {
			at := time.Date(2026, 12, 20, 1, i, 0, ns, time.UTC)
			id := func(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", 10*i+n) }
			must(t, r.Update(ctx, func(tx media.WriteTx) error {
				for j, state := range []media.JobState{media.JobPending, media.JobRunning} {
					job := media.Job{ID: media.JobID(id(j)), Kind: media.PurgeJob, State: state, RunAt: at, LeaseUntil: at, MaxAttempts: 3}
					if j == 1 {
						job.RunAt = at.Add(-time.Hour)
						job.LeaseToken = "active"
						job.Attempts = 1
					}
					if e := tx.InsertJob(job); e != nil {
						return e
					}
				}
				for j, state := range []media.UploadState{media.UploadReceiving, media.UploadCompleting} {
					v := media.UploadSession{ID: media.UploadID(id(j + 2)), State: state, ExpiresAt: at, LeaseUntil: at}
					if j == 1 {
						v.ExpiresAt = at.Add(-time.Second)
						v.LeaseToken = "active"
					}
					if e := tx.InsertUploadSession(v); e != nil {
						return e
					}
				}
				return nil
			}))
			for _, delta := range []int{-1000, -1, 0, 1, 1000} {
				now := at.Add(time.Duration(delta))
				found := [4]bool{}
				must(t, r.Read(ctx, func(tx media.ReadTx) error {
					jobs, e := tx.DueJobs(now, 100)
					if e != nil {
						return e
					}
					for _, j := range jobs {
						for k := 0; k < 2; k++ {
							if string(j.ID) == id(k) {
								found[k] = true
							}
						}
					}
					sessions, e := tx.DueUploads(now, 100)
					if e != nil {
						return e
					}
					for _, v := range sessions {
						for k := 2; k < 4; k++ {
							if string(v.ID) == id(k) {
								found[k] = true
							}
						}
					}
					return nil
				}))
				for k, what := range []string{"run", "worker-lease", "upload-expiry", "completion-lease"} {
					t.Run(fmt.Sprintf("%s/%s/%dns/delta%+d", backend.name, what, ns, delta), func(t *testing.T) {
						if found[k] != (delta >= 0) {
							t.Fatalf("deadline %s, query %s, due=%t", at, now, found[k])
						}
					})
				}
			}
		}
	}
}

func TestPruneDeadlines(t *testing.T) {
	ctx, cfg := isolatedPostgres(t)
	db := stdlib.OpenDB(*cfg)
	defer db.Close()
	pg := postgres.New(db)
	must(t, pg.Migrate(ctx))
	disk, e := storage.NewLocal(t.TempDir())
	must(t, e)
	defer disk.Close()
	actor := media.Actor{Type: "user", ID: "test"}
	owner := media.OwnerRef{Type: "user", ID: "test"}
	for _, backend := range []struct {
		name string
		repo media.Repository
	}{{"memory", memory.New()}, {"postgres", pg}} {
		now := time.Date(2026, 12, 20, 1, 1, 0, 999, time.UTC)
		svc, e := media.New(media.Config{Repo: backend.repo, Clock: func() time.Time { return now }, StagingDisk: "private",
			Auth: media.AuthorizerFunc(func(_ context.Context, a media.Actor, _ media.Action, _ media.Target) error {
				if a != actor {
					return media.ErrForbidden
				}
				return nil
			}),
			Owners: media.OwnerResolverFunc(func(_ context.Context, o media.OwnerRef) error {
				if o != owner {
					return media.ErrNotFound
				}
				return nil
			}),
			Scanner: media.ScannerFunc(func(_ context.Context, r io.Reader) error { _, e := io.Copy(io.Discard, r); return e }),
			Disks:   map[string]media.Disk{"private": {Store: disk, AllowPrivate: true, PhysicallyPrivate: true}},
			Slots:   map[string][]media.Slot{"user": {{Name: "docs", Disk: "private", Visibility: media.Private, MaxFiles: 5, MaxBytes: 256, MIMEs: []string{"application/pdf"}}}}})
		must(t, e)
		u, e := svc.BeginMultipart(ctx, actor, media.BeginUpload{Owner: owner, Slot: "docs", Filename: "file.pdf", Size: 16, PartSize: 65536, TTL: time.Minute, SHA256: strings.Repeat("a", 64)})
		must(t, e)
		t.Run(backend.name, func(t *testing.T) {
			for _, delta := range []int{-1, 0, 1} {
				now = u.ExpiresAt.Add(time.Duration(delta))
				count, e := svc.PruneMultipart(ctx, actor, 10)
				must(t, e)
				var state media.UploadState
				must(t, backend.repo.Read(ctx, func(tx media.ReadTx) error { v, e := tx.UploadSession(u.ID); state = v.State; return e }))
				want := media.UploadAborted
				if delta < 0 {
					want = media.UploadReceiving
				}
				if state != want || (count == 1) != (delta == 0) {
					t.Errorf("delta %d ns, pruned %d, persisted %s, want %s", delta, count, state, want)
				}
			}
		})
	}
}
