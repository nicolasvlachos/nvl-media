package httpapi_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
)

func TestReplayNormalization(t *testing.T) {
	for _, mode := range []string{"sync", "queue", "queue-to-sync"} {
		for _, change := range []string{"same", "empty-map", "default-collection", "defaults", "position", "locale", "metadata", "pin", "other-collection", "map-order"} {
			t.Run(mode+"/"+change, func(t *testing.T) {
				s, _, _ := setup(t, nil, nil, func(c *media.Config) { c.StagingDisk = "private" })
				id := stageDocument(t, s)
				first := media.Placement{}
				second := media.Placement{}
				same := true
				switch change {
				case "empty-map":
					second.Metadata = map[string]string{}
				case "default-collection":
					second.Collection = "documents"
				case "defaults":
					second.Collection = "documents"
					second.Metadata = map[string]string{}
				case "position":
					second.Position = 1
					same = false
				case "locale":
					second.Locale = "de"
					same = false
				case "metadata":
					second.Metadata = map[string]string{"label": "ok"}
					same = false
				case "pin":
					second.PinRevision = true
					same = false
				case "other-collection":
					second.Collection = "other"
					same = false
				case "map-order":
					first.Metadata = map[string]string{"z": "1", "a": "2"}
					second.Metadata = map[string]string{"a": "2", "z": "1"}
				}
				var id1 media.AttachmentID
				var err error
				if mode == "sync" {
					r, e := s.CompleteMultipart(ctx, actor, id, &first)
					if e != nil {
						t.Fatal(e)
					}
					id1 = r.Attachment.ID
				} else {
					j, e := s.QueueMultipartCompletion(ctx, actor, id, first)
					if e != nil {
						t.Fatal(e)
					}
					got, e := s.RunNext(ctx, actor)
					if e != nil || got.Job.ID != j || got.Job.State != media.JobSucceeded {
						t.Fatal("queue fixture", e)
					}
					if mode == "queue" {
						next, e := s.QueueMultipartCompletion(ctx, actor, id, second)
						err = e
						if e == nil && next != j {
							t.Fatal("two jobs")
						}
					}
				}
				if mode != "queue" {
					r, e := s.CompleteMultipart(ctx, actor, id, &second)
					err = e
					if e == nil && mode == "sync" && r.Attachment.ID != id1 {
						t.Fatal("two results")
					}
				}
				rows, e := s.ListSlot(ctx, actor, user, "documents")
				if e != nil || len(rows) != 1 {
					t.Fatal("attachment count changed", e)
				}
				if same && err != nil || !same && !errors.Is(err, media.ErrConflict) {
					t.Fatalf("same effective request=%v, replay=%v", same, err)
				}
			})
		}
	}
}

// A committed multipart operation may be retried after a later edit.
// Does the result still describe the file committed by that operation?
func TestReplayAfterEdit(t *testing.T) {
	for _, pin := range []bool{false, true} {
		for _, change := range []string{"none", "rename", "replace", "detached", "expired"} {
			t.Run(fmt.Sprintf("pin-%v/%s", pin, change), func(t *testing.T) {
				now := time.Now()
				s, _, _ := setup(t, nil, nil, func(c *media.Config) { c.StagingDisk = "private"; c.Clock = func() time.Time { return now } })
				id := stageDocument(t, s)
				p := media.Placement{PinRevision: pin}
				first, e := s.CompleteMultipart(ctx, actor, id, &p)
				if e != nil {
					t.Fatal(e)
				}
				switch change {
				case "rename":
					name := "another.pdf"
					_, e = s.UpdateMetadata(ctx, actor, first.Asset.ID, media.MetadataPatch{Filename: &name})
				case "replace":
					_, e = s.ReplaceSource(ctx, actor, media.ReplaceInput{AssetID: first.Asset.ID, ExpectedRevision: 1, Body: strings.NewReader("%PDF-1.6\nchanged"), Filename: "second.pdf"})
				case "detached":
					e = s.Detach(ctx, actor, user, "documents", first.Attachment.ID)
				case "expired":
					now = now.Add(48 * time.Hour)
				}
				if e != nil {
					t.Fatal(e)
				}
				next, e := s.CompleteMultipart(ctx, actor, id, &p)
				if change == "detached" {
					if !errors.Is(e, media.ErrNotFound) {
						t.Fatalf("expected detached result, got %v", e)
					}
					return
				}
				if e != nil {
					t.Fatal(e)
				}
				if next.Asset.ID != first.Asset.ID || next.Attachment.ID != first.Attachment.ID {
					t.Fatal("changed identity")
				}
				if next.Asset.SHA256 != first.Asset.SHA256 || next.Asset.Revision != first.Asset.Revision {
					t.Fatalf("success reported later revision %v for original completion", next.Asset.Revision)
				}
			})
		}
	}
}

func TestPatchMembers(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       int
	}{
		{"literal-null", `{"metadata":{"x":"null"}}`, 200},
		{"valid-unicode", `{"metadata":{"x":"Αθήνα"}}`, 200},
		{"escaped-key", `{"metad\u0061ta":{"x":"ok"}}`, 200},
		{"escaped-null", `{"metad\u0061ta":null}`, 200},
		{"null-member", `{"metadata":{"a":null}}`, 400},
		{"multiple-documents", `{"tags":[]} {}`, 400},
		{"duplicate-tags", `{"tags":["a"],"tags":["b"]}`, 400},
		{"duplicate-name", `{"filename":"before.png","filename":"after.png"}`, 400},
		{"duplicate-map-value", `{"metadata":{"x":"old","x":"new"}}`, 400},
		{"duplicate-map-escape", `{"metadata":{"x":"old","\u0078":"new"}}`, 400},
		{"duplicate-alias", `{"tags":["a"],"Tags":["b"]}`, 400},
		{"duplicate-translation", `{"translations":{"el":{"title":"a","title":"b"}}}`, 400},
		{"duplicate-null", `{"tags":["a"],"tags":null}`, 400},
		{"unpaired-surrogate", `{"metadata":{"label":"\ud800"}}`, 400},
		{"surrogate-pair", `{"metadata":{"label":"\ud83c\udf31"}}`, 200},
		{"unicode-replacement", `{"metadata":{"label":"�"}}`, 200},
		{"invalid-utf8", "{\"metadata\":{\"label\":\"\xff\"}}", 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now()
			s, _, _ := setup(t, nil, nil, func(c *media.Config) { c.Clock = func() time.Time { return now } })
			a := uploadLogo(t, s)
			now = now.Add(time.Hour)
			r := httptest.NewRequest("PATCH", "/assets/"+string(a.ID), strings.NewReader(tc.body))
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			formAPI(t, s).ServeHTTP(w, r)
			current, e := s.ReadAsset(ctx, actor, a.ID)
			if e != nil {
				t.Fatal(e)
			}
			changed := !current.UpdatedAt.Equal(a.UpdatedAt)
			if tc.want != w.Code || tc.want == 400 && changed {
				t.Fatalf("HTTP %d, want %d, saved=%v", w.Code, tc.want, changed)
			}
		})
	}
}

// The journal must distinguish confirmed writes from a lost acknowledgement
// both when expiry passes inside Put and when the sweep is delayed.
func TestSweepDuringPut(t *testing.T) {
	for _, result := range []string{"success", "lost", "conflict", "exists"} {
		for _, offset := range []int{59, 60, 61} {
			t.Run(fmt.Sprintf("%s/%ds", result, offset), func(t *testing.T) {
				now := time.Now()
				var s *media.Service
				var d hookStore
				s, _, _ = setup(t, nil, nil, d.Install, func(c *media.Config) { c.Clock = func() time.Time { return now }; c.StageTTL = time.Minute })
				called := false
				d.Hook = func() error {
					called = true
					now = now.Add(time.Duration(offset) * time.Second)
					rep, e := s.Reconcile(context.Background(), actor, 2)
					if e != nil || rep.Examined != 0 {
						t.Fatal("unconfirmed reservation swept", e)
					}
					switch result {
					case "lost":
						return errors.New("unacknowledged")
					case "conflict":
						return media.ErrWriteConflict
					case "exists":
						return media.ErrObjectExists
					}
					return nil
				}
				_, e := s.Upload(ctx, actor, media.UploadInput{Owner: website, Slot: "logo", Filename: "file.png", Body: picture(t)})
				if !called || (e == nil) != (result == "success" && offset < 60) {
					t.Fatalf("unexpected publication %v", e)
				}
				now = now.Add(2 * time.Hour)
				rep, e := s.Reconcile(ctx, actor, 2)
				if e != nil || rep.Failed != 0 || (rep.Removed == 1) != (result == "success" && offset >= 60) {
					t.Fatalf("wrong sweep %+v %v", rep, e)
				}
			})
		}
	}
}

func TestLegacyCompletionDefaults(t *testing.T) {
	for _, queued := range []bool{false, true} {
		t.Run(fmt.Sprintf("queued-%t", queued), func(t *testing.T) {
			var repo media.Repository
			s, _, _ := setup(t, nil, nil, func(c *media.Config) { c.StagingDisk = "private"; repo = c.Repo })
			id := stageDocument(t, s)
			p := media.Placement{Collection: "documents", Metadata: map[string]string{}}
			var job media.JobID
			if queued {
				var err error
				job, err = s.QueueMultipartCompletion(ctx, actor, id, p)
				if err != nil {
					t.Fatal(err)
				}
				if r, err := s.RunNext(ctx, actor); err != nil || r.Job.State != media.JobSucceeded {
					t.Fatal(r, err)
				}
			} else if _, err := s.CompleteMultipart(ctx, actor, id, &p); err != nil {
				t.Fatal(err)
			}
			// Simulate the original serialized placement and completion hash.
			legacy, err := json.Marshal(p)
			if err != nil {
				t.Fatal(err)
			}
			if err = repo.Update(ctx, func(tx media.WriteTx) error {
				v, err := tx.UploadSession(id)
				if err != nil {
					return err
				}
				v.CompletionHash = fmt.Sprintf("%x", sha256.Sum256(legacy))
				if queued {
					v.QueuedPlacement = string(legacy)
				}
				return tx.SaveUploadSession(v)
			}); err != nil {
				t.Fatal(err)
			}
			if queued {
				if other, err := s.QueueMultipartCompletion(ctx, actor, id, media.Placement{}); err != nil || other != job {
					t.Fatal("lost reservation", err)
				}
			}
			if _, err = s.CompleteMultipart(ctx, actor, id, &media.Placement{}); err != nil {
				t.Fatal(err)
			}
			if _, err = s.CompleteMultipart(ctx, actor, id, nil); !errors.Is(err, media.ErrConflict) {
				t.Fatal("missing placement accepted", err)
			}
		})
	}
}

func TestReplayChecksHistoricalAccess(t *testing.T) {
	deny := media.Revision(0)
	auth := media.AuthorizerFunc(func(_ context.Context, _ media.Actor, act media.Action, target media.Target) error {
		if act == media.ViewAction && target.Asset != nil && target.Asset.Revision == deny {
			return media.ErrForbidden
		}
		return nil
	})
	s, _, _ := setup(t, auth, nil, func(c *media.Config) { c.StagingDisk = "private" })
	id := stageDocument(t, s)
	first, e := s.CompleteMultipart(ctx, actor, id, nil)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.ReplaceSource(ctx, actor, media.ReplaceInput{AssetID: first.Asset.ID, ExpectedRevision: 1, Body: strings.NewReader("%PDF-1.6\nnew"), Filename: "second.pdf"}); e != nil {
		t.Fatal(e)
	}
	for _, rev := range []media.Revision{1, 2} {
		deny = rev
		if got, err := s.CompleteMultipart(ctx, actor, id, nil); !errors.Is(err, media.ErrForbidden) || got.Asset.ID != "" {
			t.Errorf("revision %d access check: result present=%t err=%v", rev, got.Asset.ID != "", err)
		}
	}
}

func TestFormMemberIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, field, value string
		want               int
	}{
		{"metadata-case-sensitive", "metadata", `{"Code":"A","code":"B"}`, 201},
		{"metadata-escaped", "metadata", `{"code":"A","\u0063ode":"B"}`, 400},
		{"presentation-alias", "presentation", `{"tags":[],"Tags":[]}`, 400},
		{"unpaired-low", "metadata", `{"code":"\udc00"}`, 400},
		{"literal-backslash", "metadata", `{"code":"\\udc00"}`, 201},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, _ := setup(t, nil, nil)
			r := formRequest(t, "POST", "/owners/user/"+user.ID+"/slots/documents/uploads", testFormPart{tc.field, "", tc.value}, testFormPart{"file", "test.pdf", "%PDF-1.7\nbody"})
			w := httptest.NewRecorder()
			formAPI(t, s).ServeHTTP(w, r)
			if w.Code != tc.want {
				t.Fatalf("got %d want %d", w.Code, tc.want)
			}
		})
	}
}
