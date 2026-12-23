package uploads_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nicolasvlachos/nvl-media/media"
)

func TestImport(t *testing.T) {
	r := &remote{}
	denied := map[media.Action]bool{}
	auth := media.AuthorizerFunc(func(_ context.Context, a media.Actor, op media.Action, _ media.Target) error {
		if a != actor || denied[op] {
			return media.ErrForbidden
		}
		return nil
	})
	s, _, _ := setup(t, auth, nil, func(c *media.Config) { c.Fetcher = r })
	png := picture(t).String()
	slot := s.For(website).Slot("logo")
	for given, want := range map[string]string{"photo.png": "photo.png", "photo.jpg": "photo.png", "photo": "photo.png", "run.php": "download.png", "a.php.png": "download.png",
		"": "download.png", ".": "download.png", "a/b.png": "download.png", "tab\x00.png": "download.png", ".png": "download.png", strings.Repeat("a", 300): "download.png"} {
		r.Name, r.Body = given, png
		asset, e := s.Import(ctx, actor, media.ImportInput{URL: "https://example.com/a", Upload: media.UploadInput{Owner: website, Slot: "logo"}})
		if e != nil || asset.Asset.Filename != want || asset.Attachment.ID != "" || asset.Asset.MIME != "image/png" {
			t.Fatal(given, asset.Asset.Filename, e)
		}
	}
	r.Name = "photo.png"
	first, e := slot.Import(ctx, actor, "https://example.com/first")
	if e != nil || first.Attachment.ID == "" {
		t.Fatal(e)
	}
	input := media.ImportInput{URL: "https://example.com/next", Upload: media.UploadInput{Owner: website, Slot: "logo", Filename: "chosen.png"}, Placement: &media.Placement{}, Replace: true}
	next, e := s.Import(ctx, actor, input)
	if e != nil || next.Asset.Filename != "chosen.png" {
		t.Fatal(e)
	}
	if rows, e := slot.List(ctx, actor); e != nil || len(rows) != 1 || rows[0].Asset.ID != next.Asset.ID {
		t.Fatal(rows, e)
	}
	if r.Closed != len(r.URLs) {
		t.Fatal("body left open")
	}
	reject := func(name string, in media.ImportInput, want error, connects bool) {
		t.Helper()
		calls, closed := len(r.URLs), r.Closed
		if _, e := s.Import(ctx, actor, in); !errors.Is(e, want) {
			t.Error(name, e)
		}
		if (len(r.URLs) > calls) != connects || r.Err == nil && r.Closed-closed != len(r.URLs)-calls {
			t.Error(name, "wrong network use")
		}
	}
	bad := input
	bad.Upload.Filename = "chosen.jpg"
	reject("explicit name must match", bad, media.ErrInvalid, true)
	r.Size = 2 << 20
	reject("declared size", input, media.SizeError{MaxBytes: 1 << 20}, true)
	r.Size = 0
	r.Body = png + strings.Repeat("x", 1<<20)
	reject("actual size", input, media.ErrLimit, true)
	r.Body = "<html>not an image</html>"
	reject("wrong type", input, media.ErrInvalid, true)
	r.Body, r.CloseErr = png, errors.New("interrupted")
	reject("failed close", input, r.CloseErr, true)
	r.CloseErr, r.Err = nil, media.ErrFetch
	reject("unavailable", input, media.ErrFetch, true)
	r.Err = nil
	bad = input
	bad.URL = ""
	reject("empty URL", bad, media.ErrInvalid, false)
	bad = input
	bad.Upload.Body = strings.NewReader("x")
	reject("body and URL", bad, media.ErrInvalid, false)
	bad = input
	bad.Placement = nil
	reject("replace without placement", bad, media.ErrInvalid, false)
	bad = input
	bad.Upload.Slot = "missing"
	reject("unknown slot", bad, media.ErrNotFound, false)
	for _, op := range []media.Action{media.ImportAction, media.UploadAction} {
		denied[op] = true
		reject(string(op), input, media.ErrForbidden, false)
		delete(denied, op)
	}
	plain, _, _ := setup(t, nil, nil)
	if _, e = plain.Import(ctx, actor, input); !errors.Is(e, media.ErrInvalid) {
		t.Fatal("import without a fetcher", e)
	}
}
