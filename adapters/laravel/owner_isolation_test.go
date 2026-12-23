package laravelmedia_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
	"go.laravel.com/db"
)

// The owner reads an ordinary row first. Another connection then attaches
// a file. The owner transaction must not exceed the one-document slot.
func TestOwnerSnapshots(t *testing.T) {
	for _, isolation := range []string{"READ COMMITTED", "REPEATABLE READ", "SERIALIZABLE"} {
		for _, op := range []string{"attach", "replace"} {
			t.Run(isolation+"/"+op, func(t *testing.T) {
				client, s, a, o := postgresApp(t)
				ctx, cancel := context.WithTimeout(client.Context(), 10*time.Second)
				defer cancel()
				file := func(name string) media.Asset {
					v, err := s.Upload(ctx, a, media.UploadInput{Owner: o, Slot: "documents", Filename: name + ".pdf", Body: strings.NewReader("%PDF-1.7\n" + name)})
					if err != nil {
						t.Fatal(err)
					}
					return v
				}
				one, two := file("first"), file("second")
				input := func(v media.Asset) media.AttachInput {
					return media.AttachInput{Owner: o, Slot: "documents", AssetID: v.ID}
				}
				err := db.Transaction(ctx, func(tx context.Context) error {
					if _, e := db.From(tx).ExecContext(tx, "SET TRANSACTION ISOLATION LEVEL "+isolation); e != nil {
						return e
					}
					var n int
					if e := db.From(tx).QueryRowContext(tx, "SELECT count(*) FROM nvl_media_assets").Scan(&n); e != nil {
						return e
					}
					if n != 2 {
						return fmt.Errorf("expected 2 source files, got %d", n)
					}
					// ctx selects an independent connection, tx selects the owner's transaction.
					if _, e := s.Attach(ctx, a, input(one)); e != nil {
						return fmt.Errorf("second connection: %w", e)
					}
					if op == "attach" {
						_, e := s.Attach(tx, a, input(two))
						return e
					}
					_, e := s.ReplaceSingle(tx, a, input(two))
					return e
				})
				var want error
				if isolation != "READ COMMITTED" {
					want = media.ErrConflict
				} else if op == "attach" {
					want = media.ErrLimit
				}
				if !errors.Is(err, want) {
					t.Fatalf("got %v, want %v", err, want)
				}
				rows, e := s.ListSlot(ctx, a, o, "documents")
				if e != nil {
					t.Fatal(e)
				}
				t.Logf("operation error=%v, final attachment count=%d", err, len(rows))
				if len(rows) != 1 {
					t.Fatalf("MaxFiles=1, committed %d attachments", len(rows))
				}
				if err == nil && (op != "replace" || rows[0].AssetID != two.ID) {
					t.Fatal("unexpected success")
				}
				if err != nil && rows[0].AssetID != one.ID {
					t.Fatal("first placement was lost")
				}
			})
		}
	}
}

func TestOwnerReadIsolation(t *testing.T) {
	client, s, a, o := postgresApp(t)
	ctx, cancel := context.WithTimeout(client.Context(), 10*time.Second)
	defer cancel()
	err := db.Transaction(ctx, func(tx context.Context) error {
		if _, e := db.From(tx).ExecContext(tx, "SET TRANSACTION ISOLATION LEVEL REPEATABLE READ"); e != nil {
			return e
		}
		_, e := s.ListSlot(tx, a, o, "documents")
		return e
	})
	if !errors.Is(err, media.ErrConflict) {
		t.Fatalf("expected isolation conflict, got %v", err)
	}
}

func TestOwnerSavepointLock(t *testing.T) {
	client, s, a, o := postgresApp(t)
	ctx, cancel := context.WithTimeout(client.Context(), 10*time.Second)
	defer cancel()
	observer, e := db.From(ctx).Writer().Pool().Conn(ctx)
	if e != nil {
		t.Fatal(e)
	}
	defer observer.Close()
	e = db.Transaction(ctx, func(tx context.Context) error {
		_, err := s.Attach(tx, a, media.AttachInput{Owner: o, Slot: "documents", AssetID: media.AssetID("00000000-0000-4000-8000-000000000001")})
		if !errors.Is(err, media.ErrNotFound) {
			return fmt.Errorf("expected missing file, got %v", err)
		}
		var ok bool
		if e := observer.QueryRowContext(ctx, "SELECT pg_try_advisory_xact_lock(1558467212,1)").Scan(&ok); e != nil {
			return e
		}
		if !ok {
			return errors.New("rolled back savepoint retained media lock")
		}
		return nil
	})
	if e != nil {
		t.Fatal(e)
	}
}

func TestOwnerReplay(t *testing.T) {
	for _, mode := range []string{"before-worker", "after-worker", "changed-placement", "rollback-outer"} {
		t.Run(mode, func(t *testing.T) {
			client, s, a, o := postgresApp(t)
			ctx, cancel := context.WithTimeout(client.Context(), 10*time.Second)
			defer cancel()
			body := "%PDF-1.7\nσυνημμένο"
			hash := sha256.Sum256([]byte(body))
			digest := hex.EncodeToString(hash[:])
			session, e := s.BeginMultipart(ctx, a, media.BeginUpload{Owner: o, Slot: "documents", Filename: "αρχείο.pdf", Size: int64(len(body)), PartSize: 65536, TTL: time.Hour, SHA256: digest})
			if e != nil {
				t.Fatal(e)
			}
			if _, e = s.PutPart(ctx, a, session.ID, 1, digest, strings.NewReader(body)); e != nil {
				t.Fatal(e)
			}
			p := media.Placement{PinRevision: true, Position: 2147483647, Metadata: map[string]string{"title": "Προσφορά <A&B>", "section": "one"}}
			var first media.JobID
			rollback := errors.New("cancel owner transaction")
			e = db.Transaction(ctx, func(tx context.Context) error {
				err := db.Transaction(tx, func(child context.Context) error {
					var err error
					first, err = s.QueueMultipartCompletion(child, a, session.ID, p)
					return err
				})
				if err != nil {
					return err
				}
				if mode == "rollback-outer" {
					return rollback
				}
				return nil
			})
			if mode == "rollback-outer" {
				if !errors.Is(e, rollback) {
					t.Fatal(e)
				}
				if _, e = s.ReadJob(ctx, a, first); !errors.Is(e, media.ErrNotFound) {
					t.Fatalf("job survived rollback: %v", e)
				}
			} else if e != nil {
				t.Fatal(e)
			}
			if mode == "after-worker" {
				client.Command("nvl:media:drain").AssertSuccessful().AssertOutputContains("succeeded=1")
			}
			p.Metadata = map[string]string{"section": "one", "title": "Προσφορά <A&B>"}
			if mode == "changed-placement" {
				p.Metadata["section"] = "two"
			}
			second, e := s.QueueMultipartCompletion(ctx, a, session.ID, p)
			if mode == "changed-placement" {
				if !errors.Is(e, media.ErrConflict) {
					t.Fatalf("expected conflict: %v", e)
				}
			} else {
				if e != nil {
					t.Fatal(e)
				}
				if (first == second) != (mode != "rollback-outer") {
					t.Fatal("wrong job identity on replay")
				}
			}
			if mode != "after-worker" {
				client.Command("nvl:media:drain").AssertSuccessful().AssertOutputContains("succeeded=1")
			}
			rows, e := s.ListSlotMedia(ctx, a, o, "documents")
			if e != nil || len(rows) != 1 || rows[0].Asset.Filename != "αρχείο.pdf" || rows[0].Attachment.Position != 2147483647 || rows[0].Attachment.Metadata["section"] != "one" || rows[0].Attachment.Metadata["title"] != "Προσφορά <A&B>" {
				t.Fatalf("incorrect published attachment, count=%d err=%v", len(rows), e)
			}
		})
	}
}
