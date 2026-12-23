package httpmedia

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nicolasvlachos/nvl-media/media"
)

type streamBody struct {
	io.Reader
	closed bool
}

func (s *streamBody) Close() error { s.closed = true; return nil }

type seekBody struct{ *bytes.Reader }

func (seekBody) Close() error { return nil }

func TestStreamingDeliveryDoesNotAdvertiseRanges(t *testing.T) {
	for _, tc := range []struct {
		name, method, rangeHeader, etag string
		status                          int
		want                            string
	}{
		{"full", "GET", "", "", 200, "fixture"},
		{"head", "HEAD", "", "", 200, ""},
		{"range", "GET", "bytes=0-1", "", 200, "fixture"},
		{"conditional", "GET", "", "W/\"tag\"", 304, ""},
		{"wildcard", "GET", "", "*", 304, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := &streamBody{Reader: strings.NewReader("fixture")}
			req := httptest.NewRequest(tc.method, "/", nil)
			if tc.rangeHeader != "" {
				req.Header.Set("Range", tc.rangeHeader)
			}
			if tc.etag != "" {
				req.Header.Set("If-None-Match", tc.etag)
			}
			out := httptest.NewRecorder()
			serveDownload(out, req, media.Download{Body: b, Filename: "image.png", MIME: "image/png", ETag: "tag", Size: 7}, true)
			if out.Code != tc.status || out.Body.String() != tc.want || !b.closed || out.Header().Get("Accept-Ranges") != "" || !strings.HasPrefix(out.Header().Get("Content-Disposition"), "inline") {
				t.Fatalf("streaming result status=%d body=%q headers=%v closed=%t", out.Code, out.Body, out.Header(), b.closed)
			}
		})
	}
}
func TestSeekableSizeMismatchAndHandlerConfiguration(t *testing.T) {
	w := httptest.NewRecorder()
	serveDownload(w, httptest.NewRequest("GET", "/", nil), media.Download{Body: seekBody{bytes.NewReader([]byte("short"))}, Size: 99, MIME: "application/pdf", Filename: "file.pdf"}, true)
	if w.Code != 503 || strings.Contains(w.Body.String(), "short") {
		t.Fatalf("mismatched object served %d %q", w.Code, w.Body)
	}
	h := Handler(Options{})
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", "/", nil))
	if w.Code != 405 || w.Header().Get("Allow") != "GET, HEAD" {
		t.Fatalf("method guard %+v", w)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if w.Code != 503 || w.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("unconfigured handler %+v", w)
	}
}
func TestContextActorAndMiddleware(t *testing.T) {
	actor := media.Actor{Type: "user", ID: "fixture"}
	if _, err := ContextActor(httptest.NewRequest("GET", "/", nil)); !errors.Is(err, media.ErrForbidden) {
		t.Fatal(err)
	}
	called := false
	h := Authenticate(func(*http.Request) (media.Actor, error) { return actor, nil })(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, err := ContextActor(r)
		if err != nil || got != actor {
			t.Fatalf("actor %+v %v", got, err)
		}
		called = true
		w.WriteHeader(204)
	}))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if !called || w.Code != 204 {
		t.Fatalf("context middleware: %d", w.Code)
	}
	called = false
	h = Authenticate(nil)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if called || w.Code != 401 {
		t.Fatal("nil resolver not rejected")
	}
}
