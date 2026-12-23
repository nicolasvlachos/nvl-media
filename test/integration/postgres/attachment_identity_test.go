package integration_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/database/memory"
	"github.com/nicolasvlachos/nvl-media/media/database/postgres"
	"github.com/nicolasvlachos/nvl-media/media/storage"
)

// Exercise the repository port directly. Public Sync treats identity changes as
// detach/attach and cannot be used to induce a colliding SaveAttachment.
func TestAttachmentIdentity(t *testing.T) {
	ctx, cfg := isolatedPostgres(t)
	db := stdlib.OpenDB(*cfg)
	defer db.Close()
	pg := postgres.New(db)
	must(t, pg.Migrate(ctx))
	disk, e := storage.NewLocal(t.TempDir())
	must(t, e)
	defer disk.Close()
	for _, be := range []struct {
		name string
		repo media.Repository
	}{{"memory", memory.New()}, {"postgres", pg}} {
		svc := newCrashService(t, be.repo, disk, time.Now)
		for _, field := range []string{"collection", "locale", "asset"} {
			for _, collide := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/collide-%t", be.name, field, collide), func(t *testing.T) {
					a, e := uploadCrashFixture(svc, ctx, crashPNG(t))
					must(t, e)
					in := media.AttachInput{Owner: crashOwner, Slot: "logos", AssetID: a.ID, Collection: "main", Locale: "en"}
					first, e := svc.Attach(ctx, crashActor, in)
					must(t, e)
					switch field {
					case "collection":
						in.Collection = "second"
					case "locale":
						in.Locale = "fr"
					case "asset":
						b, e := uploadCrashFixture(svc, ctx, crashPNG(t))
						must(t, e)
						in.AssetID = b.ID
					}
					second, e := svc.Attach(ctx, crashActor, in)
					must(t, e)
					saved := second
					saved.Position = 2
					if collide {
						saved.AssetID = first.AssetID
						saved.Collection = first.Collection
						saved.Locale = first.Locale
					}
					e = be.repo.Update(ctx, func(tx media.WriteTx) error { return tx.SaveAttachment(saved) })
					if (e == nil) == collide {
						t.Errorf("colliding save=%v returned %v", collide, e)
					}
					must(t, be.repo.Read(ctx, func(tx media.ReadTx) error {
						got, e := tx.Attachment(second.ID)
						if e != nil {
							return e
						}
						want := saved
						if collide {
							want = second
						}
						if got.AssetID != want.AssetID || got.Locale != want.Locale || got.Collection != want.Collection || got.Position != want.Position {
							t.Error("wrong persisted placement after save")
						}
						return nil
					}))
				})
			}
		}
	}
}
