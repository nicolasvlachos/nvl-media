package integration_test

import (
	"context"
	"errors"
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

type timedDisk struct {
	media.Store
	afterPut func()
}

func (s timedDisk) Put(ctx context.Context, key string, body io.Reader, n int64, mime string) error {
	err := s.Store.Put(ctx, key, body, n, mime)
	s.afterPut()
	return err
}
func TestJournalDeadlines(t *testing.T) {
	ctx, cfg := isolatedPostgres(t)
	db := stdlib.OpenDB(*cfg)
	defer db.Close()
	db2 := stdlib.OpenDB(*cfg)
	defer db2.Close()
	pg := postgres.New(db)
	must(t, pg.Migrate(ctx))
	mem := memory.New()
	actor := media.Actor{Type: "user", ID: "test"}
	owner := media.OwnerRef{Type: "user", ID: "test"}
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, backend := range []struct {
		name           string
		writer, reader media.Repository
	}{{"memory", mem, mem}, {"postgres", pg, postgres.New(db2)}} {
		t.Run(backend.name, func(t *testing.T) {
			for _, ns := range []int{0, 1, 499, 500, 501, 999, 1000, 999999999} {
				at := base.Add(time.Duration(ns))
				for _, state := range []media.ObjectState{media.ObjectStaging, media.ObjectGarbage, media.ObjectRemoved, media.ObjectProtected, media.ObjectLive} {
					key := fmt.Sprintf("%s-%09d", state, ns)
					v := media.ObjectRecord{State: state, Disk: "private", Key: key, CreatedAt: base.Add(-time.Hour), NotBefore: at, WriteConfirmed: true, ExpectedSHA256: strings.Repeat("a", 64)}
					must(t, backend.writer.Update(ctx, func(tx media.WriteTx) error { return tx.InsertObject(v) }))
					for _, delta := range []int{-1, 0, 1} {
						t.Run(fmt.Sprintf("due/%s/%dns/%+d", state, ns, delta), func(t *testing.T) {
							must(t, backend.reader.Read(ctx, func(tx media.ReadTx) error {
								rows, e := tx.DueObjects(at.Add(time.Duration(delta)), 100)
								if e != nil {
									return e
								}
								found := false
								for _, x := range rows {
									if x.Key == key {
										found = true
									}
								}
								if found != (delta >= 0 && state != media.ObjectProtected && state != media.ObjectLive) {
									return fmt.Errorf("due=%v at deadline %+d ns", found, delta)
								}
								return nil
							}))
						})
					}
				}
				for _, delta := range []int{-1, 0, 1} {
					t.Run(fmt.Sprintf("publish/%dns/%+d", ns, delta), func(t *testing.T) {
						d, e := storage.NewLocal(t.TempDir())
						must(t, e)
						defer d.Close()
						now := at
						disk := timedDisk{d, func() { now = at.Add(time.Second + time.Duration(delta)) }}
						svc, e := media.New(media.Config{Repo: backend.writer, Clock: func() time.Time { return now }, StageTTL: time.Second,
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
							Slots:   map[string][]media.Slot{"user": {{Name: "docs", Disk: "private", Visibility: media.Private, MaxFiles: 50, MaxBytes: 256, MIMEs: []string{"application/pdf"}}}}})
						must(t, e)
						a, e := svc.Upload(ctx, actor, media.UploadInput{Owner: owner, Slot: "docs", Filename: "file.pdf", Body: strings.NewReader("%PDF-1.6 synthetic test")})
						if delta < 0 {
							if e != nil || a.ID == "" {
								t.Fatalf("before deadline: %v", e)
							}
						} else if !errors.Is(e, media.ErrStale) {
							t.Fatalf("expected stale: %v", e)
						}
					})
				}
			}
		})
	}
}
