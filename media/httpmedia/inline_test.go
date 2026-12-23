package httpmedia_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/database/memory"
	"github.com/nicolasvlachos/nvl-media/media/httpmedia"
	"github.com/nicolasvlachos/nvl-media/media/storage"
)

func TestInlineTypes(t *testing.T) {
	ctx := context.Background()
	user := media.Actor{Type: "user", ID: "1"}
	owner := media.OwnerRef{Type: "post", ID: "1"}
	disk, e := storage.NewLocal(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	s, e := media.New(media.Config{Repo: memory.New(), Auth: media.AllowSignedIn(), Owners: media.AnyOwner(), Scanner: media.NoScanning(),
		Disks: map[string]media.Disk{"disk": {Store: disk, AllowPublic: true}},
		Slots: map[string][]media.Slot{"post": {{Name: "files", Disk: "disk", Visibility: media.Public, MaxBytes: 1 << 20, MIMEs: []string{"application/pdf", "image/gif", "image/heic", "text/plain"}}}}})
	if e != nil {
		t.Fatal(e)
	}
	for name, body := range map[string]string{"page.pdf": "%PDF-1.7 synthetic", "anim.gif": "GIF89a synthetic", "photo.heic": "\x00\x00\x00\x18ftypheic\x00\x00\x00\x00mif1heic", "note.txt": "words"} {
		u, e := s.For(owner).Slot("files").Upload(ctx, user, name, strings.NewReader(body))
		if e != nil {
			t.Fatal(name, e)
		}
		target := "/?" + url.Values{"owner_type": {"post"}, "owner_id": {"1"}, "slot": {"files"}, "attachment": {string(u.Attachment.ID)}}.Encode()
		for _, o := range []httpmedia.Options{{}, {InlineImages: true}, {InlinePDFs: true}, {InlineImages: true, InlinePDFs: true}} {
			images, pdfs := o.InlineImages, o.InlinePDFs
			o.Service, o.Actor = s, func(*http.Request) (media.Actor, error) { return user, nil }
			w := httptest.NewRecorder()
			httpmedia.Handler(o).ServeHTTP(w, httptest.NewRequest("GET", target, nil))
			disposition := "attachment"
			if name == "anim.gif" && images || name == "page.pdf" && pdfs {
				disposition = "inline"
			}
			if h := w.Header(); w.Code != 200 || !strings.HasPrefix(h.Get("Content-Disposition"), disposition+";") || h.Get("Content-Security-Policy") != "default-src 'none'; sandbox" || h.Get("X-Content-Type-Options") != "nosniff" {
				t.Error(name, images, pdfs, w.Code, h)
			}
		}
	}
}
