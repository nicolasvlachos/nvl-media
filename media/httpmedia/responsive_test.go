package httpmedia_test

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/database/memory"
	"github.com/nicolasvlachos/nvl-media/media/httpmedia"
	"github.com/nicolasvlachos/nvl-media/media/processor"
	"github.com/nicolasvlachos/nvl-media/media/storage"
)

// The client API gives a page everything an <img> needs, and each srcset
// address must open the picture it advertises.
func TestClientResponsiveResources(t *testing.T) {
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	ctx := context.Background()
	user, worker := media.Actor{Type: "user", ID: "one"}, media.Actor{Type: "system", ID: "worker"}
	owner := media.OwnerRef{Type: "post", ID: "one"}
	store, e := storage.NewLocal(t.TempDir())
	must(e)
	defer store.Close()
	s, e := media.New(media.Config{
		Repo: memory.New(), Auth: media.AllowSignedIn(worker), Owners: media.AnyOwner(), Scanner: media.NoScanning(), Processor: processor.Image{},
		Disks: map[string]media.Disk{"disk": {Store: store, AllowPublic: true}},
		Slots: map[string][]media.Slot{"post": {{Name: "hero", Disk: "disk", Visibility: media.Public, Reusable: true, MaxFiles: 1, MaxBytes: 1 << 20, MIMEs: []string{"image/png"}, AutoConvert: true,
			Fallbacks:   map[string]string{"": "/none.png"},
			Conversions: append(media.Responsive("hero", media.PNG, 80, 16, 32), media.Conversion{Label: "square", MaxWidth: 8, MaxHeight: 8, Format: media.PNG, Quality: 80})}}},
	})
	must(e)
	actor := func(*http.Request) (media.Actor, error) { return user, nil }
	api, e := httpmedia.NewClientAPI(httpmedia.APIOptions{Service: s, Actor: actor, Mutation: func(*http.Request) error { return nil }}, httpmedia.ClientOptions{
		DownloadPath: "/media/download",
		Origins:      func(context.Context, media.Actor) ([]media.OwnerRef, error) { return []media.OwnerRef{owner}, nil },
	})
	must(e)
	files := httpmedia.Handler(httpmedia.Options{Service: s, Actor: actor, InlineImages: true})
	var src bytes.Buffer
	must(png.Encode(&src, image.NewRGBA(image.Rect(0, 0, 64, 32))))
	_, e = s.For(owner).Slot("hero").Upload(ctx, user, "a.png", &src)
	must(e)
	get := func(path string, target any) {
		t.Helper()
		w := httptest.NewRecorder()
		api.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 200 {
			t.Fatal(path, w.Code, w.Body)
		}
		must(json.Unmarshal(w.Body.Bytes(), target))
	}
	type item struct {
		Srcsets    map[string]string `json:"srcsets"`
		Variations map[string]struct {
			Set, Placeholder, URL string
		} `json:"variations"`
	}
	var rows []item
	const slot = "/owners/post/one/slots/hero"
	get(slot+"/resources", &rows)
	if len(rows) != 1 || rows[0].Srcsets == nil || len(rows[0].Srcsets) != 0 {
		t.Fatal("not ready", rows)
	}
	for {
		r, e := s.RunNext(ctx, worker)
		must(e)
		if !r.Found {
			break
		}
	}
	get(slot+"/resources", &rows)
	var page struct{ Items []item }
	get("/library", &page)
	if len(page.Items) != 1 {
		t.Fatal(page)
	}
	pattern := regexp.MustCompile(`^(\S+) 16w, (\S+) 32w$`)
	for _, v := range []item{rows[0], page.Items[0]} {
		links := pattern.FindStringSubmatch(v.Srcsets["hero"])
		if len(v.Srcsets) != 1 || links == nil {
			t.Fatal(v.Srcsets)
		}
		if v.Variations["hero-16"].Set != "hero" || !strings.HasPrefix(v.Variations["hero-16"].Placeholder, "data:image/jpeg;base64,") || v.Variations["hero-32"].Placeholder != "" || v.Variations["square"].Set != "" {
			t.Fatal(v.Variations)
		}
		for i, width := range []int{16, 32} {
			w := httptest.NewRecorder()
			files.ServeHTTP(w, httptest.NewRequest("GET", links[i+1], nil))
			im, e := png.DecodeConfig(w.Body)
			if w.Code != 200 || e != nil || im.Width != width {
				t.Fatal(links[i+1], w.Code, im.Width, e)
			}
		}
	}
	var describe struct {
		Fallbacks map[string]string `json:"fallback_urls"`
	}
	get(slot, &describe)
	if describe.Fallbacks[""] != "/none.png" {
		t.Fatal(describe)
	}
}
