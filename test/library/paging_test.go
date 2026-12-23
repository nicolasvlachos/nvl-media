package library_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/httpmedia"
)

func roomyLogo(c *media.Config) {
	for _, kind := range []string{"website", "invoice"} {
		c.Slots[kind][0].MaxFiles = 5
	}
}

// A page boundary stays where it was when the last returned file changes.
func TestLibraryCursorSurvivesChanges(t *testing.T) {
	for name, change := range map[string]func(*media.Service, media.AssetID) error{
		"rename": func(s *media.Service, id media.AssetID) error {
			z := "z.png"
			_, e := s.UpdateMetadata(ctx, actor, id, media.MetadataPatch{Filename: &z})
			return e
		},
		"delete": func(s *media.Service, id media.AssetID) error { return s.DeleteUnused(ctx, actor, id) },
	} {
		t.Run(name, func(t *testing.T) {
			s, _, _ := setup(t, nil, nil)
			ids := seedLibrary(t, s, website, "a.png", "b.png", "c.png", "d.png")
			f := media.LibraryFilter{Order: media.LibraryByName, Limit: 2}
			page, e := s.SearchLibrary(ctx, actor, []media.OwnerRef{website}, f)
			if e != nil || len(page.Items) != 2 || page.Next == "" {
				t.Fatal(page, e)
			}
			if e = change(s, ids["b.png"]); e != nil {
				t.Fatal(e)
			}
			f.After = page.Next
			page, e = s.SearchLibrary(ctx, actor, []media.OwnerRef{website}, f)
			if e != nil || len(page.Items) != 2 || page.Items[0].Asset.Filename != "c.png" || page.Items[1].Asset.Filename != "d.png" {
				t.Fatal(page, e)
			}
		})
	}
}

func TestLibraryCursorWalksEveryOrder(t *testing.T) {
	s, _, _ := setup(t, nil, nil)
	seedLibrary(t, s, website, "b.png", "A.png", "a.png", "c.png", "d.png")
	for _, order := range []media.LibraryOrder{"", media.LibraryByID, media.LibraryByName, media.LibraryOldest, media.LibraryNewest} {
		t.Run(string(order), func(t *testing.T) {
			full, e := s.SearchLibrary(ctx, actor, []media.OwnerRef{website}, media.LibraryFilter{Order: order})
			if e != nil || len(full.Items) != 5 || full.Next != "" {
				t.Fatal(full, e)
			}
			f := media.LibraryFilter{Order: order, Limit: 1}
			for i, want := range full.Items {
				page, e := s.SearchLibrary(ctx, actor, []media.OwnerRef{website}, f)
				if e != nil || len(page.Items) != 1 || page.Items[0].Asset.ID != want.Asset.ID || (page.Next == "") != (i == 4) {
					t.Fatal(i, page, e)
				}
				f.After = page.Next
			}
		})
	}
}

func TestLibraryCursorRejectsForeignValues(t *testing.T) {
	s, _, _ := setup(t, nil, nil)
	ids := seedLibrary(t, s, website, "a.png", "b.png")
	page, e := s.SearchLibrary(ctx, actor, []media.OwnerRef{website}, media.LibraryFilter{Order: media.LibraryByName, Limit: 1})
	if e != nil || page.Next == "" {
		t.Fatal(page, e)
	}
	raw := func(v string) media.LibraryCursor {
		return media.LibraryCursor(base64.RawURLEncoding.EncodeToString([]byte(v)))
	}
	id := string(ids["a.png"])
	for name, f := range map[string]media.LibraryFilter{
		"asset ID":       {Order: media.LibraryByName, After: media.LibraryCursor(id)},
		"other order":    {Order: media.LibraryNewest, After: page.Next},
		"padding":        {Order: media.LibraryByName, After: page.Next + "="},
		"not JSON":       {Order: media.LibraryByName, After: raw("x")},
		"unknown field":  {After: raw(`{"order":"id","id":"` + id + `","disk":"public"}`)},
		"bad ID":         {After: raw(`{"order":"id","id":"nope"}`)},
		"missing name":   {Order: media.LibraryByName, After: raw(`{"order":"name","id":"` + id + `"}`)},
		"missing time":   {Order: media.LibraryOldest, After: raw(`{"order":"oldest","id":"` + id + `"}`)},
		"NUL in name":    {Order: media.LibraryByName, After: raw(`{"order":"name","id":"` + id + `","name":"\u0000"}`)},
		"oversized name": {Order: media.LibraryByName, After: raw(`{"order":"name","id":"` + id + `","name":"` + strings.Repeat("x", 256) + `"}`)},
		"oversized":      {After: media.LibraryCursor(strings.Repeat("a", 5000))},
	} {
		t.Run(name, func(t *testing.T) {
			if r, e := s.SearchLibrary(ctx, actor, []media.OwnerRef{website}, f); !errors.Is(e, media.ErrInvalid) {
				t.Fatal(r, e)
			}
		})
	}
	// A cursor is a position, never a grant. Scope still comes from origins.
	other, e := s.SearchLibrary(ctx, actor, []media.OwnerRef{invoice}, media.LibraryFilter{Order: media.LibraryByName, After: page.Next})
	if e != nil || len(other.Items) != 0 {
		t.Fatal(other, e)
	}
}

func TestLibraryItemsIdentifyOriginAndCurrentVariations(t *testing.T) {
	s, _, _ := setup(t, nil, nil)
	one := seedLibrary(t, s, website, "one.png")["one.png"]
	seedLibrary(t, s, invoice, "two.png")
	search := func() []media.LibraryItem {
		t.Helper()
		page, e := s.SearchLibrary(ctx, actor, []media.OwnerRef{website, invoice}, media.LibraryFilter{Order: media.LibraryByName})
		if e != nil || len(page.Items) != 2 {
			t.Fatal(page, e)
		}
		return page.Items
	}
	items := search()
	if items[0].Origin != website || items[1].Origin != invoice || items[0].Slot != "logo" || len(items[0].Variations) != 0 {
		t.Fatal(items)
	}
	if _, e := s.Generate(ctx, actor, one, "thumb", 1); e != nil {
		t.Fatal(e)
	}
	items = search()
	if len(items[0].Variations) != 1 || items[0].Variations[0].Label != "thumb" || len(items[1].Variations) != 0 {
		t.Fatal(items)
	}
	if _, e := s.ReplaceSource(ctx, actor, media.ReplaceInput{AssetID: one, ExpectedRevision: 1, Filename: "one.png", Body: picture(t)}); e != nil {
		t.Fatal(e)
	}
	if items = search(); items[0].Asset.Revision != 2 || len(items[0].Variations) != 0 {
		t.Fatal("superseded variation listed", items)
	}
}

func TestLibraryDownloadServesCurrentSource(t *testing.T) {
	denied := media.Action("")
	s, _, _ := setup(t, media.AuthorizerFunc(func(_ context.Context, _ media.Actor, op media.Action, _ media.Target) error {
		if op == denied {
			return media.ErrForbidden
		}
		return nil
	}), nil, roomyLogo)
	id := seedLibrary(t, s, website, "one.png")["one.png"]
	slot := s.For(website).Slot("logo")
	pin, e := slot.Attach(ctx, actor, id, media.Placement{PinRevision: true})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = slot.Attach(ctx, actor, id, media.Placement{Locale: "fr"}); e != nil {
		t.Fatal(e)
	}
	if _, e = s.ReplaceSource(ctx, actor, media.ReplaceInput{AssetID: id, ExpectedRevision: 1, Filename: "two.png", Body: picture(t)}); e != nil {
		t.Fatal(e)
	}
	in := media.DownloadRequest{Owner: website, Slot: "logo", AssetID: id, Library: true}
	d, e := s.OpenDownload(ctx, actor, in)
	if e != nil {
		t.Fatal(e)
	}
	_ = d.Body.Close()
	if d.Revision != 2 || d.Filename != "two.png" {
		t.Fatal(d.Revision, d.Filename)
	}
	signer, e := media.NewLinkSigner(s, bytes.Repeat([]byte{7}, 32), "/download", time.Minute)
	if e != nil {
		t.Fatal(e)
	}
	link, e := signer.Issue(ctx, actor, in, time.Minute)
	if e != nil {
		t.Fatal(e)
	}
	u, e := url.Parse(link)
	if e != nil {
		t.Fatal(e)
	}
	if d, e = signer.Open(ctx, u.Query().Get("grant")); e != nil || d.Revision != 2 {
		t.Fatal("signed library link", e)
	}
	_ = d.Body.Close()
	for _, action := range []media.Action{media.LibraryAction, media.DownloadAction} {
		denied = action
		if _, e = signer.Issue(ctx, actor, in, time.Minute); !errors.Is(e, media.ErrForbidden) {
			t.Fatal("signed", action, e)
		}
		if _, e = s.OpenDownload(ctx, actor, in); !errors.Is(e, media.ErrForbidden) {
			t.Fatal(action, e)
		}
	}
	denied = ""
	for name, change := range map[string]func(*media.DownloadRequest){
		"other owner":     func(r *media.DownloadRequest) { r.Owner = invoice },
		"with attachment": func(r *media.DownloadRequest) { r.AttachmentID = pin.ID },
		"private":         func(r *media.DownloadRequest) { r.Owner = user; r.Slot = "documents" },
		"missing variant": func(r *media.DownloadRequest) { r.Label = "thumb" },
	} {
		t.Run(name, func(t *testing.T) {
			r := in
			change(&r)
			if _, e := s.OpenDownload(ctx, actor, r); !errors.Is(e, media.ErrNotFound) && !errors.Is(e, media.ErrInvalid) {
				t.Fatal(e)
			}
		})
	}
	if _, e = s.OpenPublicDownload(ctx, in); !errors.Is(e, media.ErrNotFound) {
		t.Fatal(e)
	}
}

func TestClientLibraryLinks(t *testing.T) {
	s, _, _ := setup(t, nil, nil, roomyLogo)
	id := seedLibrary(t, s, website, "one.png")["one.png"]
	seedLibrary(t, s, invoice, "two.png")
	if _, e := s.Generate(ctx, actor, id, "thumb", 1); e != nil {
		t.Fatal(e)
	}
	// Two placements at the origin must not make the library link ambiguous.
	for _, locale := range []string{"", "fr"} {
		if _, e := s.For(website).Slot("logo").Attach(ctx, actor, id, media.Placement{Locale: locale}); e != nil {
			t.Fatal(e)
		}
	}
	resolve := func(*http.Request) (media.Actor, error) { return actor, nil }
	h, e := httpmedia.NewClientAPI(httpmedia.APIOptions{Service: s, Actor: resolve}, httpmedia.ClientOptions{DownloadPath: "/get",
		Origins: func(context.Context, media.Actor) ([]media.OwnerRef, error) {
			return []media.OwnerRef{website, invoice}, nil
		}})
	if e != nil {
		t.Fatal(e)
	}
	type item struct {
		Asset      media.Summary
		OwnerType  string `json:"owner_type"`
		OwnerID    string `json:"owner_id"`
		Slot, URL  string
		Variations map[string]struct{ URL, Label string }
	}
	load := func(query string) (items []item, next string) {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/library?limit=1&order=name"+query, nil))
		var page struct {
			Items []item
			Next  string
		}
		if e := json.Unmarshal(w.Body.Bytes(), &page); e != nil || w.Code != 200 || len(page.Items) != 1 {
			t.Fatal(w.Code, w.Body)
		}
		return page.Items, page.Next
	}
	first, next := load("")
	second, last := load("&after=" + next)
	if next == "" || last != "" || first[0].OwnerType != "website" || first[0].OwnerID != "home" || first[0].Slot != "logo" || second[0].OwnerType != "invoice" || second[0].Variations == nil {
		t.Fatal(first, second)
	}
	files := httpmedia.Handler(httpmedia.Options{Service: s, Actor: resolve})
	for _, link := range []string{first[0].URL, first[0].Variations["thumb"].URL, second[0].URL} {
		w := httptest.NewRecorder()
		files.ServeHTTP(w, httptest.NewRequest("GET", link, nil))
		if b, _ := io.ReadAll(w.Body); w.Code != 200 || !bytes.HasPrefix(b, []byte("\x89PNG")) {
			t.Fatal(link, w.Code)
		}
	}
	for _, link := range []string{strings.Replace(first[0].URL, "library=1", "library=yes", 1), first[0].URL + "&library=1"} {
		w := httptest.NewRecorder()
		files.ServeHTTP(w, httptest.NewRequest("GET", link, nil))
		if w.Code != 404 {
			t.Fatal(link, w.Code)
		}
	}
	w := httptest.NewRecorder()
	httpmedia.Handler(httpmedia.Options{Service: s, PublicOnly: true}).ServeHTTP(w, httptest.NewRequest("GET", first[0].URL, nil))
	if w.Code != 404 {
		t.Fatal("anonymous library link", w.Code)
	}
}
