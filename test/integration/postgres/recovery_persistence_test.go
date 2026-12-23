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
	"github.com/nicolasvlachos/nvl-media/media/database/postgres"
	"github.com/nicolasvlachos/nvl-media/media/storage"
)

type outageStore struct {
	media.Store
	fail       error
	deletes    int
	afterWrite func() error
}

func (d *outageStore) Put(c context.Context, k string, r io.Reader, n int64, m string) error {
	if d.fail != nil {
		return d.fail
	}
	if e := d.Store.Put(c, k, r, n, m); e != nil {
		return e
	}
	if d.afterWrite != nil {
		return d.afterWrite()
	}
	return nil
}

// Record the deletion intent only. No provider operation.
func (d *outageStore) Delete(context.Context, string) error { d.deletes++; return nil }

func TestJournalAndPublicationPools(t *testing.T) {
	for _, op := range []string{"existing", "concurrent", "replace", "relocate"} {
		for _, interleave := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/interleave-%v", op, interleave), func(t *testing.T) {
				ctx, cfg := isolatedPostgres(t)
				db1, db2 := stdlib.OpenDB(*cfg), stdlib.OpenDB(*cfg)
				defer db1.Close()
				defer db2.Close()
				first, second := postgres.New(db1), postgres.New(db2)
				must(t, first.Migrate(ctx))
				local, e := storage.NewLocal(t.TempDir())
				must(t, e)
				defer local.Close()
				d := &outageStore{Store: local}
				now := time.Now().UTC().Truncate(time.Second)
				owner := media.OwnerRef{Type: "user", ID: "one"}
				actor := media.Actor{Type: "system", ID: "fixture"}
				makeService := func(r media.Repository) *media.Service {
					s, e := media.New(media.Config{Repo: r, Clock: func() time.Time { return now }, StageTTL: 5 * time.Minute,
						Owners: media.OwnerResolverFunc(func(_ context.Context, o media.OwnerRef) error {
							if o != owner {
								return media.ErrNotFound
							}
							return nil
						}),
						Auth: media.AuthorizerFunc(func(_ context.Context, a media.Actor, _ media.Action, _ media.Target) error {
							if a != actor {
								return media.ErrForbidden
							}
							return nil
						}),
						Scanner: media.ScannerFunc(func(_ context.Context, r io.Reader) error { _, e := io.Copy(io.Discard, r); return e }),
						Disks:   map[string]media.Disk{"private": {Store: d, AllowPrivate: true, PhysicallyPrivate: true}},
						Slots:   map[string][]media.Slot{"user": {{Name: "docs", Disk: "private", Visibility: media.Private, MaxFiles: 1, MaxBytes: 256, MIMEs: []string{"application/pdf"}}}}})
					must(t, e)
					return s
				}
				s, other := makeService(first), makeService(second)
				if op == "existing" {
					d.fail = media.ErrObjectExists
				} else if op == "concurrent" {
					d.fail = media.ErrWriteConflict
				}
				if d.fail != nil && interleave {
					// Fail just the transition to protected in this isolated random test schema.
					_, e = db2.ExecContext(ctx, "ALTER TABLE nvl_media_objects ADD CONSTRAINT review_outage CHECK (state <> 'protected')")
					must(t, e)
				}
				a, e := s.Upload(ctx, actor, media.UploadInput{Owner: owner, Slot: "docs", Filename: "file.pdf", Body: strings.NewReader("%PDF-1.7\nfirst")})
				if d.fail != nil {
					if !errors.Is(e, d.fail) {
						t.Fatalf("expected contention, got %v", e)
					}
					if interleave {
						if !strings.Contains(e.Error(), "review_outage") {
							t.Fatalf("expected simulated database failure: %v", e)
						}
						_, e = db2.ExecContext(ctx, "ALTER TABLE nvl_media_objects DROP CONSTRAINT review_outage")
						must(t, e)
					}
					var state string
					must(t, db2.QueryRowContext(ctx, "SELECT state FROM nvl_media_objects").Scan(&state))
					now = now.Add(6 * time.Minute)
					rep, e := other.Reconcile(ctx, actor, 10)
					must(t, e)
					t.Logf("second pool saw %s, delete requests=%d removed=%d", state, d.deletes, rep.Removed)
					if d.deletes != 0 || rep.Removed != 0 {
						t.Fatal("contested key selected for deletion")
					}
					return
				}
				must(t, e)
				now = now.Add(time.Minute)
				var edit media.Summary
				change := func() error {
					now = now.Add(time.Minute)
					v := []string{"approved"}
					var err error
					edit, err = other.UpdateMetadata(ctx, actor, a.ID, media.MetadataPatch{Tags: &v})
					return err
				}
				if interleave {
					d.afterWrite = change
				} else {
					must(t, change())
				}
				if op == "replace" {
					_, e = s.ReplaceSource(ctx, actor, media.ReplaceInput{AssetID: a.ID, ExpectedRevision: 1, Filename: "second.pdf", Body: strings.NewReader("%PDF-1.7\nsecond")})
				} else {
					_, e = s.Relocate(ctx, actor, media.RelocateInput{AssetID: a.ID, ExpectedRevision: 1, Owner: owner, Slot: "docs"})
				}
				must(t, e)
				got, e := other.ReadAsset(ctx, actor, a.ID)
				must(t, e)
				if got.Revision != 2 || !edit.ID.Valid() || strings.Join(got.Presentation.Tags, ",") != "approved" {
					t.Fatal("missing edit")
				}
				t.Logf("second pool sees revision %d with updated_at delta %s", got.Revision, got.UpdatedAt.Sub(edit.UpdatedAt))
				if got.UpdatedAt.Before(edit.UpdatedAt) {
					t.Fatal("persisted modification time moved backwards")
				}
			})
		}
	}
}
