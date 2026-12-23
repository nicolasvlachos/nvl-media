package main

import (
	"context"
	"encoding/base64"
	"errors"
	laravel "go.laravel.com"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/nicolasvlachos/nvl-media/media"
)

func TestStarterPermissions(t *testing.T) {
	ours := media.Target{Owner: product, Slot: "gallery", Asset: &media.Asset{Origin: product}}
	other := media.OwnerRef{Type: "product", ID: "other"}
	for _, c := range []struct {
		name    string
		actor   media.Actor
		action  media.Action
		target  media.Target
		allowed bool
	}{
		{"browse", editor, media.LibraryAction, media.Target{Owner: product}, true},
		{"upload", editor, media.UploadAction, ours, true},
		{"preview", editor, media.DownloadAction, ours, true},
		{"use", editor, media.ReuseAction, ours, true},
		{"catalog", editor, media.CatalogAction, media.Target{}, false},
		{"foreign-owner", editor, media.UploadAction, media.Target{Owner: other}, false},
		{"foreign-asset", editor, media.AttachAction, media.Target{Owner: product, Asset: &media.Asset{Origin: other}}, false},
		{"stranger", media.Actor{Type: "user", ID: "guest"}, media.ViewAction, ours, false},
		{"worker", worker, media.WorkerAction, media.Target{}, true},
		{"work", worker, media.ConvertAction, ours, true},
		{"editor-worker", editor, media.WorkerAction, media.Target{}, false},
		{"worker-editor", worker, media.UploadAction, ours, false},
		{"delete", editor, media.DeleteAction, ours, false},
		{"source", editor, media.ReplaceAction, ours, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			err := policy(context.Background(), c.actor, c.action, c.target)
			if c.allowed && err != nil || !c.allowed && !errors.Is(err, media.ErrForbidden) {
				t.Fatal(err)
			}
		})
	}
}

func TestStarterWeb(t *testing.T) {
	t.Setenv("MEDIA_ROOT", t.TempDir())
	t.Setenv("APP_KEY", "base64:"+base64.StdEncoding.EncodeToString(make([]byte, 32)))
	t.Setenv("EDITOR_PASSWORD", "test-editor-example-only")
	t.Setenv("CLAMD_ADDRESS", "127.0.0.1:1")
	t.Setenv("DATABASE_URL", "postgres://starter@127.0.0.1:1/isolated?sslmode=disable")
	t.Setenv("STARTER_HERD", "1")
	err := run(func(app *laravel.App) error {
		request := func(method, path, password, site string, session []*http.Cookie) *httptest.ResponseRecorder {
			r := httptest.NewRequest(method, "https://nvl-media.test"+path, strings.NewReader(url.Values{"password": {password}}.Encode()))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			r.Header.Set("Sec-Fetch-Site", site)
			for _, c := range session {
				r.AddCookie(c)
			}
			w := httptest.NewRecorder()
			app.ServeHTTP(w, r)
			return w
		}
		guest := request("GET", "/", "", "none", nil)
		if guest.Code != 200 || !strings.Contains(guest.Body.String(), "Editor sign in") {
			t.Fatal(guest.Code)
		}
		for _, path := range []string{"/manager/index.html", "/manager/media.mjs"} {
			if w := request("GET", path, "", "same-origin", nil); w.Code != 403 {
				t.Fatalf("guest %s got %d", path, w.Code)
			}
		}
		for _, site := range []string{"same-origin", "cross-site"} {
			if w := request("POST", "/login", "wrong", site, nil); w.Code != 403 {
				t.Fatalf("login %s got %d", site, w.Code)
			}
		}
		w := request("POST", "/login", os.Getenv("EDITOR_PASSWORD"), "same-origin", nil)
		if w.Code/100 != 3 {
			t.Fatalf("login status %d", w.Code)
		}
		cookies := w.Result().Cookies()
		if len(cookies) == 0 {
			t.Fatal("missing session")
		}
		for _, c := range cookies {
			if c.Name == "nvl_starter_session" && (!c.Secure || !c.HttpOnly) {
				t.Fatal("session cookie")
			}
		}
		if w = request("GET", "/", "", "same-origin", cookies); w.Code/100 != 3 {
			t.Fatalf("signed-in redirect %d", w.Code)
		}
		if w = request("GET", "/manager/index.html", "", "same-origin", cookies); w.Code != 200 || !strings.Contains(w.Body.String(), "gallery") {
			t.Fatalf("manager status %d", w.Code)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
func TestStarterConfiguration(t *testing.T) {
	t.Setenv("EDITOR_PASSWORD", "")
	if err := run(func(*laravel.App) error { t.Fatal("missing password accepted"); return nil }); err == nil {
		t.Fatal("missing setup error")
	}
}
