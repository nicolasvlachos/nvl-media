package library_test

import (
	"bytes"
	"context"
	"errors"
	"image/png"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/httpmedia"
	"github.com/nicolasvlachos/nvl-media/media/storage"
)

// Public and private slots on separate disks keep their originals and
// thumbnails apart through delivery, relocation and cleanup.
func TestMixedDisks(t *testing.T) {
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	dirs, disks := map[string]string{}, map[string]media.Disk{}
	for name, d := range map[string]media.Disk{
		"cdn":     {AllowPublic: true, AllowAnonymousRead: true, PublicBaseURL: "https://cdn.example.test"},
		"members": {AllowPublic: true},
		"files":   {AllowPrivate: true, PhysicallyPrivate: true},
		"scans":   {AllowPrivate: true, PhysicallyPrivate: true},
	} {
		dirs[name] = t.TempDir()
		store, e := storage.NewLocal(dirs[name])
		must(e)
		defer store.Close()
		d.Store = store
		disks[name] = d
	}
	expect := func(step string, want map[string]int) {
		t.Helper()
		got := map[string]int{}
		for name, dir := range dirs {
			must(filepath.WalkDir(dir, func(_ string, e fs.DirEntry, err error) error {
				if err == nil && !e.IsDir() {
					got[name]++
				}
				return err
			}))
		}
		if !maps.Equal(got, want) {
			t.Fatalf("%s: files %v, want %v", step, got, want)
		}
	}
	publish := false
	auth := media.AuthorizerFunc(func(_ context.Context, a media.Actor, op media.Action, target media.Target) error {
		if op == media.PublishAction && !publish || a != actor && (target.Owner.Type != a.Type || target.Owner.ID != a.ID) {
			return media.ErrForbidden
		}
		return nil
	})
	slot := func(name, disk string, v media.Visibility) media.Slot {
		return media.Slot{Name: name, Disk: disk, Visibility: v, Reusable: v == media.Public, MaxFiles: 9, MaxBytes: 1 << 20, MIMEs: []string{"image/png"},
			Conversions: []media.Conversion{{Label: "thumb", MaxWidth: 16, MaxHeight: 16, Format: media.PNG, Quality: 85}}}
	}
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s, _, _ := setup(t, auth, nil, func(c *media.Config) {
		c.Clock = func() time.Time { return now }
		c.Disks = disks
		c.Slots = map[string][]media.Slot{
			"website": {slot("logo", "cdn", media.Public), slot("banner", "members", media.Public)},
			"user":    {slot("avatar", "files", media.Private), slot("scan", "scans", media.Private)},
		}
	})
	type item struct {
		owner      media.OwnerRef
		slot, disk string
		media.UploadResult
	}
	items := []*item{{owner: website, slot: "logo", disk: "cdn"}, {owner: website, slot: "banner", disk: "members"}, {owner: user, slot: "avatar", disk: "files"}, {owner: user, slot: "scan", disk: "scans"}}
	for _, it := range items {
		r, e := s.UploadAndAttach(ctx, actor, media.UploadInput{Owner: it.owner, Slot: it.slot, Filename: "x.png", Body: picture(t)}, media.Placement{})
		must(e)
		it.UploadResult = r
		_, e = s.Generate(ctx, actor, r.Asset.ID, "thumb", 1)
		must(e)
	}
	expect("upload", map[string]int{"cdn": 2, "members": 2, "files": 2, "scans": 2})

	as := func(who media.Actor) http.Handler {
		return httpmedia.Handler(httpmedia.Options{Service: s, Actor: func(*http.Request) (media.Actor, error) { return who, nil }})
	}
	anonymous := httpmedia.Handler(httpmedia.Options{Service: s, PublicOnly: true})
	for _, it := range items {
		for label, width := range map[string]int{"": 64, "thumb": 16} {
			get := func(h http.Handler, o media.OwnerRef) *httptest.ResponseRecorder {
				q := url.Values{"owner_type": {o.Type}, "owner_id": {o.ID}, "slot": {it.slot}, "attachment": {string(it.Attachment.ID)}}
				if label != "" {
					q.Set("variation", label)
				}
				w := httptest.NewRecorder()
				h.ServeHTTP(w, httptest.NewRequest("GET", "/get?"+q.Encode(), nil))
				return w
			}
			w := get(as(actor), it.owner)
			if img, e := png.Decode(bytes.NewReader(w.Body.Bytes())); w.Code != 200 || e != nil || img.Bounds().Dx() != width {
				t.Fatal(it.disk, label, w.Code, e)
			}
			for name, check := range map[string]struct {
				h    http.Handler
				o    media.OwnerRef
				open bool
			}{
				"owner":       {as(media.Actor{Type: "user", ID: user.ID}), it.owner, it.owner == user},
				"stranger":    {as(media.Actor{Type: "user", ID: "other"}), it.owner, false},
				"wrong scope": {as(actor), other, false},
				"anonymous":   {anonymous, it.owner, it.disk == "cdn"},
			} {
				if code := get(check.h, check.o).Code; (code == 200) != check.open {
					t.Error(it.disk, label, name, code)
				}
			}
		}
		_, e := s.DirectURL(ctx, actor, media.DownloadRequest{Owner: it.owner, Slot: it.slot, AttachmentID: it.Attachment.ID})
		if (e == nil) != (it.disk == "cdn") {
			t.Error("direct URL", it.disk, e)
		}
	}
	for _, in := range []media.AttachInput{{Owner: website, Slot: "banner", AssetID: items[0].Asset.ID}, {Owner: website, Slot: "logo", AssetID: items[2].Asset.ID}, {Owner: user, Slot: "scan", AssetID: items[2].Asset.ID}} {
		if _, e := s.Attach(ctx, actor, in); e == nil {
			t.Error("attached across disks", in.Slot)
		}
	}

	// Replacement keeps history on its own disk until it is pruned there.
	for _, it := range items {
		_, e := s.ReplaceSource(ctx, actor, media.ReplaceInput{AssetID: it.Asset.ID, ExpectedRevision: 1, Filename: "y.png", Body: picture(t)})
		must(e)
	}
	now = now.Add(time.Hour)
	reconcile := func() {
		t.Helper()
		r, e := s.Reconcile(ctx, actor, 100)
		must(e)
		if r.Failed != 0 {
			t.Fatal(r)
		}
	}
	reconcile()
	expect("replace", map[string]int{"cdn": 3, "members": 3, "files": 3, "scans": 3})
	if r, e := s.PruneRevisions(ctx, actor, media.RevisionFilter{Before: now}); e != nil || r.Pruned != 4 {
		t.Fatal(r, e)
	}
	reconcile()
	expect("prune revisions", map[string]int{"cdn": 1, "members": 1, "files": 1, "scans": 1})

	avatar := items[2]
	must(s.Detach(ctx, actor, user, "avatar", avatar.Attachment.ID))
	move := media.RelocateInput{AssetID: avatar.Asset.ID, ExpectedRevision: 2, Owner: user, Slot: "scan"}
	_, e := s.Relocate(ctx, actor, move)
	must(e)
	reconcile()
	expect("private move", map[string]int{"cdn": 1, "members": 1, "scans": 2})
	move = media.RelocateInput{AssetID: avatar.Asset.ID, ExpectedRevision: 3, Owner: website, Slot: "logo"}
	if _, e = s.Relocate(ctx, actor, move); !errors.Is(e, media.ErrForbidden) {
		t.Fatal("published without the grant", e)
	}
	publish = true
	_, e = s.Relocate(ctx, actor, move)
	must(e)
	reconcile()
	expect("publish", map[string]int{"cdn": 2, "members": 1, "scans": 1})

	must(s.DetachOwner(ctx, actor, website))
	must(s.DetachOwner(ctx, actor, user))
	now = now.Add(time.Hour)
	if r, e := s.PruneUnused(ctx, actor, media.UnusedFilter{Before: now, IncludeLibrary: true}); e != nil || r.Pruned != 4 {
		t.Fatal(r, e)
	}
	for range 4 {
		_, e = s.RunNext(ctx, actor)
		must(e)
	}
	expect("prune unused", map[string]int{})
}
