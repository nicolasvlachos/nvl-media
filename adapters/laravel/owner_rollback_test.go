package laravelmedia_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
	"go.laravel.com/db"
)

func TestOwnerIsolationRollback(t *testing.T) {
	for _, level := range []string{"READ COMMITTED", "READ UNCOMMITTED", "REPEATABLE READ", "SERIALIZABLE"} {
		for _, op := range []string{"list", "sync", "clear", "reorder", "detach-owner", "replace"} {
			t.Run(level+"/"+op, func(t *testing.T) {
				client, svc, actor, o := postgresApp(t)
				c, cancel := context.WithTimeout(client.Context(), 10*time.Second)
				defer cancel()
				file := func(name string) media.Asset {
					a, e := svc.Upload(c, actor, media.UploadInput{Owner: o, Slot: "documents", Filename: name + ".pdf", Body: strings.NewReader("%PDF-1.7\n" + name)})
					if e != nil {
						t.Fatal(e)
					}
					return a
				}
				a, b := file("first"), file("second")
				in := func(a media.Asset) media.AttachInput {
					return media.AttachInput{Owner: o, Slot: "documents", AssetID: a.ID, PinRevision: true}
				}
				u, e := svc.Attach(c, actor, in(a))
				if e != nil {
					t.Fatal(e)
				}
				cancelOwner := errors.New("deliberate rollback")
				err := db.Transaction(c, func(tx context.Context) error {
					if _, e := db.From(tx).ExecContext(tx, "SET TRANSACTION ISOLATION LEVEL "+level); e != nil {
						return e
					}
					var n int
					if e := db.From(tx).QueryRowContext(tx, "SELECT count(*) FROM nvl_media_attachments").Scan(&n); e != nil {
						return e
					}
					if n != 1 {
						return fmt.Errorf("starting count %d", n)
					}
					var opErr error
					switch op {
					case "list":
						_, opErr = svc.ListSlotMedia(tx, actor, o, "documents")
					case "sync":
						_, opErr = svc.Sync(tx, actor, o, "documents", []media.AttachInput{in(b)})
					case "clear":
						opErr = svc.ClearSlot(tx, actor, o, "documents")
					case "reorder":
						opErr = svc.Reorder(tx, actor, o, "documents", []media.AttachmentID{u.ID})
					case "detach-owner":
						opErr = svc.DetachOwner(tx, actor, o)
					case "replace":
						_, opErr = svc.ReplaceSingle(tx, actor, in(b))
					}
					if level == "READ COMMITTED" {
						if opErr != nil {
							return opErr
						}
						rows, e := svc.ListSlot(tx, actor, o, "documents")
						if e != nil {
							return e
						}
						switch op {
						case "sync", "replace":
							if len(rows) != 1 || rows[0].AssetID != b.ID {
								return errors.New("uncommitted replacement invisible")
							}
						case "clear", "detach-owner":
							if len(rows) != 0 {
								return errors.New("uncommitted removal invisible")
							}
						default:
							if len(rows) != 1 || rows[0].ID != u.ID {
								return errors.New("original invisible")
							}
						}
					} else if !errors.Is(opErr, media.ErrConflict) {
						return fmt.Errorf("expected isolation conflict, got %v", opErr)
					}
					if e := db.From(tx).QueryRowContext(tx, "SELECT 1").Scan(&n); e != nil {
						return fmt.Errorf("host transaction unusable: %w", e)
					}
					return cancelOwner
				})
				if !errors.Is(err, cancelOwner) {
					t.Fatal(err)
				}
				rows, e := svc.ListSlotMedia(c, actor, o, "documents")
				if e != nil || len(rows) != 1 || rows[0].Attachment.ID != u.ID || rows[0].Asset.ID != a.ID || rows[0].Attachment.PinnedRevision != 1 {
					t.Fatalf("outer rollback did not preserve original placement: %v", e)
				}
			})
		}
	}
}
