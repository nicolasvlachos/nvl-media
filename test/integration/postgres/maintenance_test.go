package integration_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/database/memory"
	"github.com/nicolasvlachos/nvl-media/media/database/postgres"
	"github.com/nicolasvlachos/nvl-media/media/storage"
)

// Both repositories must select exactly the same assets for removal.
func TestMaintenanceParity(t *testing.T) {
	c, cfg := isolatedPostgres(t)
	db := stdlib.OpenDB(*cfg)
	defer db.Close()
	pool := postgres.New(db)
	must(t, pool.Migrate(c))
	one, two := media.OwnerRef{Type: "team", ID: "one"}, media.OwnerRef{Type: "team", ID: "two"}
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for name, r := range map[string]media.Repository{"postgres": pool, "memory": memory.New()} {
		t.Run(name, func(t *testing.T) {
			must(t, r.Update(c, func(tx media.WriteTx) error {
				attachments := 0
				attach := func(id media.AssetID, pin media.Revision) error {
					attachments++
					u := media.Attachment{ID: media.AttachmentID(recordID(100 + attachments)), Owner: two, Slot: "file", AssetID: id, Collection: fmt.Sprint("c", attachments), PinnedRevision: pin}
					if pin > 0 {
						u.Pin = &media.PinSnapshot{Filename: "a.png", UpdatedAt: at}
					}
					return tx.InsertAttachment(u)
				}
				// Assets 1 to 7 are unused candidates with one revision. Assets 11
				// to 19 have two, replaced an hour after upload, and stay attached.
				for _, i := range []int{1, 2, 3, 4, 5, 6, 7, 11, 12, 13, 14, 15, 16, 17, 18, 19} {
					a := media.Asset{ID: media.AssetID(recordID(i)), Disk: "disk", Key: fmt.Sprint(i, "-1"), Filename: "a.png", MIME: "image/png", Size: 9, SHA256: strings.Repeat("a", 64), Visibility: media.Private, Origin: one, OriginSlot: "file", Uploader: media.Actor{Type: "user", ID: "one"}, Revision: 1, CreatedAt: at, UpdatedAt: at}
					switch i {
					case 2, 13:
						a.Origin = two
					case 3:
						a.Visibility, a.Reusable = media.Public, true
					case 5:
						a.UpdatedAt = at.Add(time.Microsecond)
					case 6:
						a.Visibility = media.Public
					case 7:
						a.Deleted = true
					}
					if e := tx.InsertAsset(a); e != nil {
						return e
					}
					if e := tx.InsertRevision(a); e != nil {
						return e
					}
					if i == 4 {
						if e := attach(a.ID, 0); e != nil {
							return e
						}
					}
					if i < 10 {
						continue
					}
					variation := media.Variation{AssetID: a.ID, Label: "thumb", Key: fmt.Sprint(i, "-thumb"), MIME: "image/png", SourceRevision: 1, Size: 9, Width: 1, Height: 1}
					if e := tx.InsertVariation(variation); e != nil {
						return e
					}
					original, thumb := media.ObjectLive, media.ObjectRemoved
					confirmed := true
					switch i {
					case 14: // Only the variation is still stored.
						original, thumb = media.ObjectGarbage, media.ObjectLive
					case 15:
						original = media.ObjectProtected
					case 16:
						confirmed = false
					}
					for key, state := range map[string]media.ObjectState{a.Key: original, variation.Key: thumb} {
						if e := tx.InsertObject(media.ObjectRecord{Disk: "disk", Key: key, State: state, CreatedAt: at, NotBefore: at, WriteConfirmed: confirmed}); e != nil {
							return e
						}
					}
					a.Revision, a.Key, a.UpdatedAt = 2, fmt.Sprint(i, "-2"), at.Add(time.Hour)
					if i == 17 {
						a.UpdatedAt = at.Add(2 * time.Hour)
					}
					a.Deleted = i == 18
					if e := tx.SaveAsset(a); e != nil {
						return e
					}
					if e := tx.InsertRevision(a); e != nil {
						return e
					}
					if e := tx.InsertObject(media.ObjectRecord{Disk: "disk", Key: a.Key, State: media.ObjectLive, CreatedAt: at, NotBefore: at, WriteConfirmed: true}); e != nil {
						return e
					}
					if e := attach(a.ID, 0); e != nil {
						return e
					}
					if i == 12 {
						if e := attach(a.ID, 1); e != nil {
							return e
						}
					}
				}
				return nil
			}))
			var none media.OwnerRef
			for _, tc := range []struct {
				name    string
				owner   media.OwnerRef
				before  time.Time
				library bool
				old     bool
				want    string
			}{
				{"unused", none, at.Add(time.Second), false, false, "1 2 5 6 "},
				{"unused library", none, at.Add(time.Second), true, false, "1 2 3 5 6 "},
				{"unused owner", two, at.Add(time.Second), true, false, "2 "},
				{"unused exclusive", none, at, true, false, ""},
				{"unused submicrosecond", none, at.Add(time.Nanosecond), false, false, "1 2 6 "},
				{"unused offset", none, at.Add(time.Microsecond).In(time.FixedZone("x", 7200)), false, false, "1 2 6 "},
				{"revisions", none, at.Add(time.Hour + time.Second), false, true, "11 13 14 19 "},
				{"revisions owner", two, at.Add(time.Hour + time.Second), false, true, "13 "},
				{"revisions exclusive", none, at.Add(time.Hour), false, true, ""},
				{"revisions submicrosecond", none, at.Add(time.Hour + time.Nanosecond), false, true, "11 13 14 19 "},
				{"revisions later", none, at.Add(3 * time.Hour), false, true, "11 13 14 17 19 "},
			} {
				for _, limit := range []int{1, 2, 100} {
					t.Run(fmt.Sprintf("%s/%d", tc.name, limit), func(t *testing.T) {
						must(t, r.Read(c, func(tx media.ReadTx) error {
							store := tx.(media.MaintenanceReader)
							got := ""
							var after media.AssetID
							for {
								var rows []media.Asset
								var e error
								if tc.old {
									rows, e = store.SupersededAssets(tc.owner, tc.before, after, limit)
								} else {
									rows, e = store.UnusedAssets(tc.owner, tc.before, tc.library, after, limit)
								}
								if e != nil {
									return e
								}
								if len(rows) > limit {
									return fmt.Errorf("unbounded result")
								}
								for _, a := range rows {
									for i := range 20 {
										if a.ID == media.AssetID(recordID(i)) {
											got += fmt.Sprint(i, " ")
										}
									}
									after = a.ID
								}
								if len(rows) < limit {
									break
								}
							}
							if got != tc.want {
								return fmt.Errorf("got %q want %q", got, tc.want)
							}
							return nil
						}))
					})
				}
			}
		})
	}
	must(t, pool.Read(c, func(tx media.ReadTx) error {
		if _, e := tx.(media.MaintenanceReader).UnusedAssets(media.OwnerRef{}, at, true, "bad", 1); !errors.Is(e, media.ErrInvalid) {
			return fmt.Errorf("cursor: %v", e)
		}
		return nil
	}))
}

// An attachment racing with cleanup either keeps the file or is refused.
func TestMaintenanceRace(t *testing.T) {
	c, cfg := isolatedPostgres(t)
	db := stdlib.OpenDB(*cfg)
	defer db.Close()
	db.SetMaxOpenConns(8)
	repo := postgres.New(db)
	must(t, repo.Migrate(c))
	store, e := storage.NewLocal(t.TempDir())
	must(t, e)
	defer store.Close()
	actor, owner := media.Actor{Type: "system", ID: "test"}, media.OwnerRef{Type: "team", ID: "one"}
	s, e := media.New(media.Config{
		Repo: repo, TempDir: t.TempDir(),
		Auth:    media.AuthorizerFunc(func(context.Context, media.Actor, media.Action, media.Target) error { return nil }),
		Owners:  media.OwnerResolverFunc(func(context.Context, media.OwnerRef) error { return nil }),
		Scanner: media.ScannerFunc(func(_ context.Context, r io.Reader) error { _, e := io.Copy(io.Discard, r); return e }),
		Disks:   map[string]media.Disk{"private": {Store: store, AllowPrivate: true, PhysicallyPrivate: true}},
		Slots:   map[string][]media.Slot{"team": {{Name: "file", Disk: "private", Visibility: media.Private, MaxBytes: 100, MIMEs: []string{"application/pdf"}}}},
	})
	must(t, e)
	body := func(n int) io.Reader { return strings.NewReader(fmt.Sprintf("%%PDF-1.7\n%d", n)) }
	const files = 24
	assets := make([]media.Asset, files)
	for i := range assets {
		assets[i], e = s.Upload(c, actor, media.UploadInput{Owner: owner, Slot: "file", Filename: "a.pdf", Body: body(i)})
		must(t, e)
		// Every file also has one replaced version.
		assets[i], e = s.ReplaceSource(c, actor, media.ReplaceInput{AssetID: assets[i].ID, ExpectedRevision: 1, Filename: "b.pdf", Body: body(files + i)})
		must(t, e)
	}
	cutoff := time.Now().Add(time.Second)
	attached := make([]error, files)
	reports := make([]media.PruneReport, 2)
	var group sync.WaitGroup
	for i, a := range assets {
		group.Go(func() {
			_, attached[i] = s.Attach(c, actor, media.AttachInput{Owner: owner, Slot: "file", AssetID: a.ID})
		})
	}
	for i := range reports {
		group.Go(func() {
			for {
				r, e := s.PruneUnused(c, actor, media.UnusedFilter{Before: cutoff, Limit: 5})
				if e != nil {
					t.Error(e)
					return
				}
				reports[i].Pruned += r.Pruned
				if r.Next == "" {
					return
				}
			}
		})
	}
	group.Wait()
	kept := 0
	for i, e := range attached {
		if e == nil {
			kept++
		} else if !errors.Is(e, media.ErrNotFound) {
			t.Error(i, e)
		}
	}
	if pruned := reports[0].Pruned + reports[1].Pruned; kept+pruned != files {
		t.Fatalf("kept %d and pruned %d of %d", kept, pruned, files)
	}
	report, e := s.PruneRevisions(c, actor, media.RevisionFilter{Before: cutoff})
	must(t, e)
	if report.Pruned != kept {
		t.Fatal(report, kept)
	}
	for {
		r, e := s.RunNext(c, actor)
		must(t, e)
		if !r.Found {
			break
		}
		if r.Job.State != media.JobSucceeded {
			t.Fatal(r.Job.State)
		}
	}
	if r, e := s.Reconcile(c, actor, 100); e != nil || r.Failed != 0 {
		t.Fatal(r, e)
	}
	for i, a := range assets {
		r, e := store.Open(c, a.Key)
		if e == nil {
			must(t, r.Close())
		}
		if (e == nil) != (attached[i] == nil) {
			t.Error("current file", i, e, attached[i])
		}
	}
	var live int
	must(t, db.QueryRowContext(c, "SELECT count(*) FROM nvl_media_objects WHERE state='live'").Scan(&live))
	if live != kept {
		t.Fatal("live objects", live, kept)
	}
}
