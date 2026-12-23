package memory_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/database/memory"
)

func TestRepositoryContract(t *testing.T) {
	ctx := context.Background()
	a := media.Asset{ID: "first", Revision: 1}
	u := media.Attachment{ID: "one", AssetID: a.ID, Slot: "logos", Owner: media.OwnerRef{Type: "team", ID: "one"}}
	v := media.Variation{AssetID: a.ID, SourceRevision: 1, Label: "large", Key: "v"}
	o := media.ObjectRecord{Disk: "private", Key: "key"}
	j := media.Job{ID: "job"}
	s := media.UploadSession{ID: "upload", State: media.UploadReceiving, ExpiresAt: time.Unix(1, 0)}
	type op func(media.WriteTx) error
	inserts := map[string]op{
		"asset":      func(tx media.WriteTx) error { return tx.InsertAsset(a) },
		"revision":   func(tx media.WriteTx) error { return tx.InsertRevision(a) },
		"attachment": func(tx media.WriteTx) error { return tx.InsertAttachment(u) },
		"variation":  func(tx media.WriteTx) error { return tx.InsertVariation(v) },
		"object":     func(tx media.WriteTx) error { return tx.InsertObject(o) },
		"job":        func(tx media.WriteTx) error { return tx.InsertJob(j) },
		"session":    func(tx media.WriteTx) error { return tx.InsertUploadSession(s) },
	}
	for name, insert := range inserts {
		t.Run("duplicate/"+name, func(t *testing.T) {
			r := memory.New()
			if e := r.Update(ctx, insert); e != nil {
				t.Fatal(e)
			}
			if e := r.Update(ctx, insert); !errors.Is(e, media.ErrConflict) {
				t.Fatal(e)
			}
		})
		t.Run("rollback/"+name, func(t *testing.T) {
			r := memory.New()
			c, cancel := context.WithCancel(ctx)
			defer cancel()
			if e := r.Update(c, func(tx media.WriteTx) error {
				if e := insert(tx); e != nil {
					return e
				}
				cancel()
				return nil
			}); !errors.Is(e, context.Canceled) {
				t.Fatal(e)
			}
			if e := r.Update(ctx, insert); e != nil {
				t.Fatal("write leaked after rollback", e)
			}
		})
	}
	for name, f := range map[string]op{
		"asset":         func(tx media.WriteTx) error { return tx.SaveAsset(a) },
		"tombstone":     func(tx media.WriteTx) error { return tx.Tombstone(a.ID) },
		"attachment":    func(tx media.WriteTx) error { return tx.SaveAttachment(u) },
		"delete":        func(tx media.WriteTx) error { return tx.DeleteAttachment(u.ID) },
		"object":        func(tx media.WriteTx) error { return tx.SaveObject(o) },
		"job":           func(tx media.WriteTx) error { return tx.SaveJob(j) },
		"session":       func(tx media.WriteTx) error { return tx.SaveUploadSession(s) },
		"job-read":      func(tx media.WriteTx) error { _, e := tx.Job(j.ID); return e },
		"object-read":   func(tx media.WriteTx) error { _, e := tx.Object(o.Disk, o.Key); return e },
		"revision-read": func(tx media.WriteTx) error { _, e := tx.Revision(a.ID, 1); return e },
		"missing-current": func(tx media.WriteTx) error {
			if e := tx.InsertAttachment(u); e != nil {
				return e
			}
			_, e := tx.SlotSources(u.Owner, u.Slot, false)
			return e
		},
		"missing-pin": func(tx media.WriteTx) error {
			x := u
			x.PinnedRevision = 2
			if e := tx.InsertAsset(a); e != nil {
				return e
			}
			if e := tx.InsertAttachment(x); e != nil {
				return e
			}
			_, e := tx.SlotSources(u.Owner, u.Slot, true)
			return e
		},
	} {
		t.Run("missing/"+name, func(t *testing.T) {
			if e := memory.New().Update(ctx, f); !errors.Is(e, media.ErrNotFound) {
				t.Fatal(e)
			}
		})
	}
	t.Run("placement-identity", func(t *testing.T) {
		r := memory.New()
		if e := r.Update(ctx, inserts["attachment"]); e != nil {
			t.Fatal(e)
		}
		x := u
		x.ID = "two"
		if e := r.Update(ctx, func(tx media.WriteTx) error { return tx.InsertAttachment(x) }); !errors.Is(e, media.ErrConflict) {
			t.Fatal(e)
		}
	})
	t.Run("ordering", func(t *testing.T) {
		r := memory.New()
		if e := r.Update(ctx, func(tx media.WriteTx) error {
			for _, insert := range inserts {
				if e := insert(tx); e != nil {
					return e
				}
			}
			b := a
			b.Revision = 2
			if e := tx.InsertRevision(b); e != nil {
				return e
			}
			thumb := v
			thumb.Label = "icon"
			thumb.Key = "small"
			if e := tx.InsertVariation(thumb); e != nil {
				return e
			}
			next := s
			next.ID = "later"
			next.ExpiresAt = time.Unix(2, 0)
			return tx.InsertUploadSession(next)
		}); e != nil {
			t.Fatal(e)
		}
		if e := r.Read(ctx, func(tx media.ReadTx) error {
			rev, e := tx.Revisions(a.ID)
			if e != nil || len(rev) != 2 || rev[0].Revision != 1 {
				t.Fatal("revisions", e)
			}
			rows, e := tx.OwnerAttachments(u.Owner)
			if e != nil || len(rows) != 1 {
				t.Fatal("owner", e)
			}
			vars, e := tx.Variations(a.ID)
			if e != nil || len(vars) != 2 || vars[0].Label != "icon" {
				t.Fatal("variants", e)
			}
			due, e := tx.DueUploads(time.Unix(2, 0), 1)
			if e != nil || len(due) != 1 || due[0].ID != s.ID {
				t.Fatal("sessions", e)
			}
			jobs, e := tx.DueJobs(time.Unix(2, 0), 1)
			if e != nil || len(jobs) != 0 {
				t.Fatal("jobs", e)
			}
			return nil
		}); e != nil {
			t.Fatal(e)
		}
	})
	for _, read := range []bool{false, true} {
		name := "write"
		if read {
			name = "read"
		}
		t.Run("cancel/"+name, func(t *testing.T) {
			r := memory.New()
			c, cancel := context.WithCancel(ctx)
			cancel()
			var e error
			if read {
				e = r.Read(c, func(media.ReadTx) error { t.Fatal("called"); return nil })
			} else {
				e = r.Update(c, inserts["asset"])
			}
			if !errors.Is(e, context.Canceled) {
				t.Fatal(e)
			}
		})
	}
}
