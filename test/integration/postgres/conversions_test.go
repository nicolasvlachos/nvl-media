package integration_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/database/memory"
	"github.com/nicolasvlachos/nvl-media/media/database/postgres"
	"github.com/nicolasvlachos/nvl-media/media/processor"
	"github.com/nicolasvlachos/nvl-media/media/storage"
)

// Both repositories must page, swap and reject in the same way.
func TestConversionRepositoryParity(t *testing.T) {
	c, cfg := isolatedPostgres(t)
	db := stdlib.OpenDB(*cfg)
	defer db.Close()
	pool := postgres.New(db)
	must(t, pool.Migrate(c))
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	id := func(i int) media.AssetID { return media.AssetID(recordID(i)) }
	for name, r := range map[string]media.Repository{"postgres": pool, "memory": memory.New()} {
		t.Run(name, func(t *testing.T) {
			must(t, r.Update(c, func(tx media.WriteTx) error {
				for i := 1; i <= 5; i++ {
					a := media.Asset{ID: id(i), Disk: "disk", Key: fmt.Sprint(i), Filename: "a.png", MIME: "image/png", Size: 9, SHA256: strings.Repeat("a", 64), Visibility: media.Private, Origin: media.OwnerRef{Type: "team", ID: "one"}, OriginSlot: "photo", Uploader: media.Actor{Type: "user", ID: "one"}, Revision: 1, CreatedAt: at, UpdatedAt: at}
					switch i {
					case 2:
						a.Origin.Type = "user"
					case 3:
						a.OriginSlot = "logo"
					case 4:
						a.Deleted = true
					}
					if e := errors.Join(tx.InsertAsset(a), tx.InsertRevision(a)); e != nil {
						return e
					}
				}
				return tx.InsertVariation(media.Variation{AssetID: id(1), Label: "thumb", Key: "old", MIME: "image/png", SourceRevision: 1, Size: 9, Width: 1, Height: 1, Placeholder: "data:x"})
			}))
			for _, q := range []struct {
				kind, slot string
				after      media.AssetID
				limit      int
				want       string
			}{{"", "", "", 9, "[1 2 3 5]"}, {"team", "photo", "", 9, "[1 5]"}, {"team", "photo", id(1), 9, "[5]"}, {"", "", id(1), 2, "[2 3]"}, {"user", "photo", "", 9, "[2]"}, {"none", "photo", "", 9, "[]"}} {
				must(t, r.Read(c, func(tx media.ReadTx) error {
					rows, e := tx.(media.ConversionReader).SlotAssets(q.kind, q.slot, q.after, q.limit)
					got := []int{}
					for _, a := range rows {
						for i := 1; i <= 5; i++ {
							if a.ID == id(i) {
								got = append(got, i)
							}
						}
					}
					if fmt.Sprint(got) != q.want {
						t.Error(q, got)
					}
					return e
				}))
			}
			recipe := media.Conversion{Label: "thumb", Set: "photo", MaxWidth: 8, MaxHeight: 8, Format: media.PNG, Quality: 80, Placeholder: true}
			must(t, r.Update(c, func(tx media.WriteTx) error {
				w := tx.(media.ConversionWriter)
				a, e := tx.Revision(id(1), 1)
				if e != nil {
					return e
				}
				a.Definitions = []media.Conversion{recipe}
				if e = w.SaveRevision(a); e != nil {
					return e
				}
				a.Revision = 2
				for _, e = range []error{w.SaveRevision(a), w.DeleteVariation(id(1), "other", 1), w.DeleteVariation(id(1), "thumb", 2)} {
					if !errors.Is(e, media.ErrNotFound) {
						t.Error(e)
					}
				}
				if e = w.DeleteVariation(id(1), "thumb", 1); e != nil {
					return e
				}
				return tx.InsertVariation(media.Variation{AssetID: id(1), Label: "thumb", Key: "new", MIME: "image/png", SourceRevision: 1, Size: 9, Width: 1, Height: 1})
			}))
			must(t, r.Read(c, func(tx media.ReadTx) error {
				a, e := tx.Revision(id(1), 1)
				rows, e2 := tx.Variations(id(1))
				if len(a.Definitions) != 1 || a.Definitions[0] != recipe || len(rows) != 1 || rows[0].Key != "new" || rows[0].Placeholder != "" {
					t.Error(a.Definitions, rows)
				}
				return errors.Join(e, e2)
			}))
		})
	}
}

// Several workers rebuild the same assets while others read them. Each file
// must keep exactly one usable variation per label throughout.
func TestRebuildRace(t *testing.T) {
	c, cfg := isolatedPostgres(t)
	db := stdlib.OpenDB(*cfg)
	defer db.Close()
	pool := postgres.New(db)
	must(t, pool.Migrate(c))
	store, e := storage.NewLocal(t.TempDir())
	must(t, e)
	defer store.Close()
	actor, owner := media.Actor{Type: "user", ID: "one"}, media.OwnerRef{Type: "team", ID: "one"}
	worker := media.Actor{Type: "system", ID: "worker"}
	service := func(size int) *media.Service {
		slot := media.Slot{Name: "photo", Disk: "disk", Visibility: media.Public, MaxBytes: 1 << 20, MIMEs: []string{"image/png"}, AutoConvert: true,
			Conversions: append(media.Responsive("photo", media.PNG, 80, size, size*2), media.Conversion{Label: "thumb", MaxWidth: size, MaxHeight: size, Format: media.PNG, Quality: 80})}
		s, e := media.New(media.Config{Repo: pool, Auth: media.AllowSignedIn(worker), Owners: media.AnyOwner(), Scanner: media.NoScanning(), Processor: processor.Image{}, TempDir: t.TempDir(),
			Disks: map[string]media.Disk{"disk": {Store: store, AllowPublic: true}}, Slots: map[string][]media.Slot{"team": {slot}}})
		must(t, e)
		return s
	}
	drain := func(s *media.Service) error {
		for {
			r, e := s.RunNext(c, worker)
			if e != nil || !r.Found {
				return e
			}
		}
	}
	var picture bytes.Buffer
	must(t, png.Encode(&picture, image.NewRGBA(image.Rect(0, 0, 64, 32))))
	old, next := service(8), service(12)
	for range 6 {
		_, e = old.For(owner).Slot("photo").Upload(c, actor, "a.png", bytes.NewReader(picture.Bytes()))
		must(t, e)
	}
	must(t, drain(old))
	r, e := next.RebuildConversions(c, worker, media.RebuildFilter{Force: true})
	must(t, e)
	again, e := next.RebuildConversions(c, worker, media.RebuildFilter{Force: true})
	must(t, e)
	if r.Queued != 6 || again.Queued != 6 {
		t.Fatal(r, again)
	}
	var group sync.WaitGroup
	failures := make(chan error, 8)
	stop, cancel := context.WithCancel(c)
	defer cancel()
	for range 3 {
		group.Go(func() { failures <- drain(next) })
	}
	var readers sync.WaitGroup
	readers.Go(func() {
		for stop.Err() == nil {
			rows, e := next.For(owner).Slot("photo").List(c, actor)
			if e != nil {
				failures <- e
				return
			}
			for _, v := range rows {
				thumbs := 0
				for _, x := range v.Variations {
					if x.Label == "thumb" {
						thumbs++
					}
				}
				if thumbs != 1 {
					failures <- fmt.Errorf("%d thumbnails", thumbs)
					return
				}
			}
		}
	})
	group.Wait()
	cancel()
	readers.Wait()
	close(failures)
	for e := range failures {
		must(t, e)
	}
	must(t, drain(next))
	rows, e := next.For(owner).Slot("photo").List(c, actor)
	must(t, e)
	for _, v := range rows {
		labels := map[string]int{}
		for _, x := range v.Variations {
			labels[x.Label] = x.Width
			d, e := next.For(owner).Slot("photo").Open(c, actor, v.Attachment.ID, x.Label)
			must(t, e)
			must(t, d.Body.Close())
		}
		if fmt.Sprint(labels) != "map[photo-12:12 photo-24:24 thumb:12]" || media.Placeholder(v.Variations, "photo") == "" {
			t.Fatal(labels)
		}
	}
	// One original and three variations per file are live; the rest is garbage or removed.
	_, e = next.Reconcile(c, worker, 1000)
	must(t, e)
	var live int
	must(t, db.QueryRowContext(c, "SELECT count(*) FROM nvl_media_objects WHERE state='live'").Scan(&live))
	if live != 24 {
		t.Fatal(live)
	}
}
