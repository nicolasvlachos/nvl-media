package laravelmedia_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
	"go.laravel.com/db"
)

const notePDF = "%PDF-1.7\nbefore commit"

func TestBeforeCommitJoinsLaravel(t *testing.T) {
	var refuse error
	var s *media.Service
	late := 0
	client, s, actor, owner := postgresApp(t, func(c *media.Config) {
		c.BeforeCommit = func(ctx context.Context, e media.Event) error {
			if _, err := db.Exec(ctx, "INSERT INTO notes (body) VALUES (?)", string(e.Kind)); err != nil {
				return err
			}
			if err := db.AfterCommit(ctx, func(ctx context.Context) error {
				_, err := s.ReadAsset(ctx, e.Actor, e.Asset.ID)
				late++
				return err
			}); err != nil {
				return err
			}
			return refuse
		}
	})
	ctx := client.Context()
	if _, e := db.Exec(ctx, "CREATE TABLE notes (id serial, body text)"); e != nil {
		t.Fatal(e)
	}
	refused := errors.New("refused")
	expect := func(want string, assets, attachments, deferred int) {
		t.Helper()
		var notes string
		var a, u int
		if e := db.From(ctx).QueryRowContext(ctx, "SELECT coalesce((SELECT string_agg(body, ' ' ORDER BY id) FROM notes), ''), (SELECT count(*) FROM nvl_media_assets), (SELECT count(*) FROM nvl_media_attachments)").Scan(&notes, &a, &u); e != nil {
			t.Fatal(e)
		}
		if notes != want || a != assets || u != attachments || late != deferred {
			t.Fatalf("notes %q assets %d attachments %d deferred %d", notes, a, u, late)
		}
	}
	in := func() media.UploadInput {
		return media.UploadInput{Owner: owner, Slot: "documents", Filename: "file.pdf", Body: strings.NewReader(notePDF)}
	}
	refuse = refused
	if _, e := s.Upload(ctx, actor, in()); !errors.Is(e, refused) {
		t.Fatal(e)
	}
	expect("", 0, 0, 0)
	refuse = nil
	// The connection comes from the media service, not from the context.
	a, e := s.Upload(context.Background(), actor, in())
	if e != nil {
		t.Fatal(e)
	}
	expect("asset.added", 1, 0, 1)

	place := media.AttachInput{Owner: owner, Slot: "documents", AssetID: a.ID}
	attach := func(ctx context.Context) error { _, e := s.Attach(ctx, actor, place); return e }
	host := func(result error) error {
		return db.Transaction(ctx, func(ctx context.Context) error {
			if e := attach(ctx); e != nil {
				return e
			}
			return result
		})
	}
	if e := host(refused); !errors.Is(e, refused) {
		t.Fatal(e)
	}
	expect("asset.added", 1, 0, 1)
	// A refused change does not spoil the host transaction.
	refuse = refused
	if e := db.Transaction(ctx, func(ctx context.Context) error {
		if e := attach(ctx); !errors.Is(e, refused) {
			t.Error(e)
		}
		_, e := db.Exec(ctx, "INSERT INTO notes (body) VALUES ('host')")
		return e
	}); e != nil {
		t.Fatal(e)
	}
	if e := attach(ctx); !errors.Is(e, refused) {
		t.Fatal(e)
	}
	refuse = nil
	expect("asset.added host", 1, 0, 1)
	if e := host(nil); e != nil {
		t.Fatal(e)
	}
	expect("asset.added host asset.attached", 1, 1, 2)
	if e := s.DetachOwner(ctx, actor, owner); e != nil {
		t.Fatal(e)
	}
	expect("asset.added host asset.attached asset.detached", 1, 0, 3)
	// Uploads and deletions still need their own transaction.
	e = db.Transaction(ctx, func(ctx context.Context) error { return s.DeleteUnused(ctx, actor, a.ID) })
	if !errors.Is(e, media.ErrConflict) {
		t.Fatal(e)
	}
}

// A queued upload runs in the worker and reports the person who queued it.
func TestBeforeCommitInWorker(t *testing.T) {
	var seen []media.Event
	client, s, actor, owner := postgresApp(t, func(c *media.Config) {
		c.BeforeCommit = func(ctx context.Context, e media.Event) error {
			if !db.InTransaction(ctx) {
				t.Error("outside a transaction")
			}
			seen = append(seen, e)
			return nil
		}
	})
	ctx := client.Context()
	digest := sha256.Sum256([]byte(notePDF))
	hash := hex.EncodeToString(digest[:])
	v, e := s.BeginMultipart(ctx, actor, media.BeginUpload{Owner: owner, Slot: "documents", Filename: "file.pdf", Size: int64(len(notePDF)), PartSize: 65536, SHA256: hash, TTL: time.Hour})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.PutPart(ctx, actor, v.ID, 1, hash, strings.NewReader(notePDF)); e != nil {
		t.Fatal(e)
	}
	if _, e = s.QueueMultipartCompletion(ctx, actor, v.ID, media.Placement{}); e != nil {
		t.Fatal(e)
	}
	if len(seen) != 0 {
		t.Fatal(seen)
	}
	client.Command("nvl:media:drain").AssertSuccessful()
	if len(seen) != 1 || seen[0].Kind != media.EventAdded || seen[0].Attachment == "" || seen[0].Actor != actor {
		t.Fatal(seen)
	}
}
