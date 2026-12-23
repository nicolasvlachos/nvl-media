package integration_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/database/memory"
	"github.com/nicolasvlachos/nvl-media/media/database/postgres"
)

func TestOriginSearchParity(t *testing.T) {
	c, cfg := isolatedPostgres(t)
	db := stdlib.OpenDB(*cfg)
	defer db.Close()
	pool := postgres.New(db)
	must(t, pool.Migrate(c))
	one := media.OwnerRef{Type: "team", ID: "one"}
	for name, r := range map[string]media.Repository{"postgres": pool, "memory": memory.New()} {
		t.Run(name, func(t *testing.T) {
			start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			must(t, r.Update(c, func(tx media.WriteTx) error {
				for i, n := range []string{"B.png", "a.png", "a.png", "percent%.png", "ignored", "private", "no-reuse", "gone"} {
					a := media.Asset{ID: media.AssetID(recordID(i + 1)), Disk: "pub", Key: fmt.Sprint(i), Filename: n, MIME: "image/png", Size: 9, SHA256: strings.Repeat("a", 64), Visibility: media.Public, Reusable: true, Origin: one, OriginSlot: "logo", Uploader: media.Actor{Type: "user", ID: "one"}, Revision: 1, CreatedAt: start.Add(time.Duration(i) * time.Minute), UpdatedAt: start}
					switch i {
					case 0:
						a.Presentation.Tags = []string{"brand"}
					case 4:
						a.Origin.ID = "two"
					case 5:
						a.Visibility = media.Private
						a.Reusable = false
					case 6:
						a.Reusable = false
					case 7:
						a.Deleted = true
					}
					if e := tx.InsertAsset(a); e != nil {
						return e
					}
					if i == 1 {
						if e := tx.InsertAttachment(media.Attachment{ID: media.AttachmentID(recordID(22)), Owner: one, Slot: "logo", AssetID: a.ID, Collection: "logo"}); e != nil {
							return e
						}
					}
				}
				return nil
			}))
			for _, tc := range []struct {
				name string
				f    media.LibraryFilter
				want string
			}{
				{"name", media.LibraryFilter{Order: "name"}, "2314"}, {"oldest", media.LibraryFilter{Order: "oldest"}, "1234"},
				{"newest", media.LibraryFilter{Order: "newest"}, "4321"}, {"unused", media.LibraryFilter{Unused: true}, "134"},
				{"tag", media.LibraryFilter{Tag: "brand"}, "1"}, {"mime", media.LibraryFilter{MIME: "image/jpeg"}, ""},
				{"time", media.LibraryFilter{From: start.Add(time.Minute), Before: start.Add(3 * time.Minute)}, "23"},
				{"literal", media.LibraryFilter{Text: "%"}, "4"}, {"case", media.LibraryFilter{Text: "b.Pn"}, "1"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					must(t, r.Read(c, func(tx media.ReadTx) error {
						f := tc.f
						f.Limit = 1
						var after *media.LibraryPosition
						got := ""
						for range 9 {
							found, e := tx.(media.LibraryReader).Library([]media.OwnerRef{one}, f, after)
							if e != nil {
								return e
							}
							rows := found.Assets
							if len(rows) > 2 {
								return fmt.Errorf("unbounded result")
							}
							if len(rows) == 0 {
								break
							}
							after = &media.LibraryPosition{ID: rows[0].ID, Filename: rows[0].Filename, CreatedAt: rows[0].CreatedAt}
							for j := 1; j <= 8; j++ {
								if after.ID == media.AssetID(recordID(j)) {
									got += fmt.Sprint(j)
								}
							}
						}
						if got != tc.want {
							return fmt.Errorf("got %s want %s", got, tc.want)
						}
						return nil
					}))
				})
			}
		})
	}
}

// Only variations of the current revision of returned rows are included.
func TestLibraryVariationParity(t *testing.T) {
	c, cfg := isolatedPostgres(t)
	db := stdlib.OpenDB(*cfg)
	defer db.Close()
	pool := postgres.New(db)
	must(t, pool.Migrate(c))
	one := media.OwnerRef{Type: "team", ID: "one"}
	for name, r := range map[string]media.Repository{"postgres": pool, "memory": memory.New()} {
		t.Run(name, func(t *testing.T) {
			at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			must(t, r.Update(c, func(tx media.WriteTx) error {
				for i := 1; i <= 3; i++ {
					a := media.Asset{ID: media.AssetID(recordID(i)), Disk: "pub", Key: fmt.Sprint(i), Filename: "a.png", MIME: "image/png", Size: 9, SHA256: strings.Repeat("a", 64), Visibility: media.Public, Reusable: true, Origin: one, OriginSlot: "logo", Uploader: media.Actor{Type: "user", ID: "one"}, Revision: 1, CreatedAt: at, UpdatedAt: at}
					if e := tx.InsertAsset(a); e != nil {
						return e
					}
					if e := tx.InsertRevision(a); e != nil {
						return e
					}
					for _, label := range []string{"wide", "thumb"} {
						if e := tx.InsertVariation(media.Variation{AssetID: a.ID, Label: label, Key: fmt.Sprint(label, i), MIME: "image/png", SourceRevision: 1, Size: 9, Width: 1, Height: 1}); e != nil {
							return e
						}
					}
					if i == 2 {
						a.Revision = 2
						a.Key = "next"
						if e := tx.InsertRevision(a); e != nil {
							return e
						}
						if e := tx.SaveAsset(a); e != nil {
							return e
						}
					}
				}
				return nil
			}))
			must(t, r.Read(c, func(tx media.ReadTx) error {
				rows, e := tx.(media.LibraryReader).Library([]media.OwnerRef{one}, media.LibraryFilter{Limit: 1}, nil)
				if e != nil {
					return e
				}
				got := ""
				for _, v := range rows.Variations {
					got += v.Label + ":" + string(v.AssetID[len(v.AssetID)-1:]) + " "
				}
				if len(rows.Assets) != 2 || got != "thumb:1 wide:1 " {
					return fmt.Errorf("assets %d variations %q", len(rows.Assets), got)
				}
				return nil
			}))
		})
	}
}

func TestWriterAdmission(t *testing.T) {
	ctx, cfg := isolatedPostgres(t)
	db := stdlib.OpenDB(*cfg)
	defer db.Close()
	db.SetMaxOpenConns(2)
	if _, e := postgres.NewWithWriterLimit(db, 0); !errors.Is(e, media.ErrInvalid) {
		t.Fatal(e)
	}
	r, e := postgres.NewWithWriterLimit(db, 1)
	must(t, e)
	hold := make(chan struct{})
	started := make(chan struct{})
	done := make(chan error, 1)
	go func() { done <- r.Update(ctx, func(media.WriteTx) error { close(started); <-hold; return nil }) }()
	select {
	case <-started:
	case e := <-done:
		t.Fatal(e)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	c, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	before := db.Stats()
	err := r.Update(c, func(media.WriteTx) error { return sql.ErrNoRows })
	after := db.Stats()
	close(hold)
	must(t, <-done)
	if !errors.Is(err, context.DeadlineExceeded) || after.OpenConnections != before.OpenConnections {
		t.Fatal(err, before, after)
	}
	must(t, r.Update(ctx, func(media.WriteTx) error { return nil }))
}
