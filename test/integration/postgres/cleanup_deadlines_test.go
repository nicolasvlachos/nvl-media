package integration_test

import (
	"context"
	"crypto/sha256"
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

func TestCleanupDeadlines(t *testing.T) {
	ctx, cfg := isolatedPostgres(t)
	db := stdlib.OpenDB(*cfg)
	defer db.Close()
	db2 := stdlib.OpenDB(*cfg)
	defer db2.Close()
	first, second := postgres.New(db), postgres.New(db2)
	must(t, first.Migrate(ctx))
	actor := media.Actor{Type: "system", ID: "test"}
	owner := media.OwnerRef{Type: "user", ID: "test"}
	for _, name := range []string{"memory", "postgres"} {
		for _, op := range []string{"insert", "save"} {
			for _, ns := range []int{0, 1, 501, 999} {
				for _, delta := range []int{-1, 0, 1} {
					t.Run(fmt.Sprintf("%s/%s/%dns/%+d", name, op, ns, delta), func(t *testing.T) {
						mem := memory.New()
						var writer, reader media.Repository = mem, mem
						if name == "postgres" {
							_, err := db.ExecContext(ctx, "TRUNCATE nvl_media_objects")
							must(t, err)
							writer, reader = first, second
						}
						d, e := storage.NewLocal(t.TempDir())
						must(t, e)
						defer d.Close()
						key := "test/confirm.pdf"
						body := "%PDF-1.6 synthetic file"
						must(t, d.Put(ctx, key, strings.NewReader(body), int64(len(body)), "application/pdf"))
						at := time.Date(2026, 1, 1, 0, 0, 0, ns, time.UTC)
						now := at.Add(time.Duration(delta))
						record := media.ObjectRecord{State: media.ObjectStaging, Disk: "private", Key: key, CreatedAt: at.Add(-time.Hour), NotBefore: at, WriteConfirmed: true, ExpectedSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(body)))}
						must(t, writer.Update(ctx, func(tx media.WriteTx) error {
							if op == "insert" {
								return tx.InsertObject(record)
							}
							v := record
							v.WriteConfirmed = false
							v.NotBefore = at.Add(time.Hour)
							if e := tx.InsertObject(v); e != nil {
								return e
							}
							return tx.SaveObject(record)
						}))
						svc, e := media.New(media.Config{Repo: reader, Clock: func() time.Time { return now },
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
							Disks:   map[string]media.Disk{"private": {Store: d, AllowPrivate: true, PhysicallyPrivate: true}},
							Slots:   map[string][]media.Slot{"user": {{Name: "docs", Disk: "private", Visibility: media.Private, MaxFiles: 1, MaxBytes: 256, MIMEs: []string{"application/pdf"}}}}})
						must(t, e)
						report, e := svc.Reconcile(ctx, actor, 1)
						must(t, e)
						f, e := d.Open(ctx, key)
						if f != nil {
							defer f.Close()
						}
						var current media.ObjectRecord
						must(t, writer.Read(ctx, func(tx media.ReadTx) error { var err error; current, err = tx.Object("private", key); return err }))
						if delta < 0 {
							if e != nil || report.Examined != 0 || current.State != media.ObjectStaging {
								t.Fatalf("before deadline removed=%d state=%s missing=%t", report.Removed, current.State, errors.Is(e, media.ErrNotFound))
							}
						} else if !errors.Is(e, media.ErrNotFound) || report.Removed != 1 || current.State != media.ObjectRemoved {
							t.Fatalf("at or after deadline removed=%d state=%s", report.Removed, current.State)
						}
					})
				}
			}
		}
	}
}
