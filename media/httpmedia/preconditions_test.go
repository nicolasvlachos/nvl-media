package httpmedia

import (
	"bytes"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nicolasvlachos/nvl-media/media"
)

// RFC 9110 sections 13.1.1, 13.1.2, 13.2.2, 14.2. Use real local
// ServeContent and a non-seekable reader with the same ETag and bytes.
func TestDownloadConditions(t *testing.T) {
	for _, kind := range []string{"local", "stream"} {
		for _, tc := range []struct {
			name, method, match, none, byteRange, ifRange string
			status                                        int
			body                                          string
		}{
			{"current", "GET", `"v2"`, "", "", "", 200, "fixture"},
			{"wildcard", "GET", "*", "", "", "", 200, "fixture"},
			{"tags", "GET", `"with,comma", W/"old", "v2"`, "", "", "", 200, "fixture"},
			{"tags-weak", "GET", `"with,comma", W/"v2"`, "", "", "", 412, ""},
			{"weak-cache", "HEAD", `"v2"`, `"a,b", W/"v2"`, "", "", 304, ""},
			{"stale", "GET", `"v1"`, "", "", "", 412, ""},
			{"weak", "GET", `W/"v2"`, "", "", "", 412, ""},
			{"head-stale", "HEAD", `"v1"`, "", "", "", 412, ""},
			{"precedence", "GET", `"v1"`, `"v2"`, "", "", 412, ""},
			{"cached", "GET", "", `W/"v2"`, "", "", 304, ""},
			{"head-range", "HEAD", "", "", "bytes=1-3", "", 200, ""},
			{"changed-range", "GET", "", "", "bytes=1-3", `"v1"`, 200, "fixture"},
			{"suffix", "GET", "", "", "bytes=-3", "", 206, "ure"},
		} {
			t.Run(kind+"/"+tc.name, func(t *testing.T) {
				var r io.ReadCloser
				if kind == "local" {
					r = seekBody{bytes.NewReader([]byte("fixture"))}
				} else {
					r = &streamBody{Reader: strings.NewReader("fixture")}
				}
				req := httptest.NewRequest(tc.method, "/", nil)
				for k, v := range map[string]string{"If-Match": tc.match, "If-None-Match": tc.none, "Range": tc.byteRange, "If-Range": tc.ifRange} {
					if v != "" {
						req.Header.Set(k, v)
					}
				}
				out := httptest.NewRecorder()
				serveDownload(out, req, media.Download{Body: r, ETag: "v2", Size: 7, Filename: "receipt.pdf", MIME: "application/pdf"}, false)
				status, body := tc.status, tc.body
				if tc.name == "suffix" && kind == "stream" {
					status, body = 200, "fixture"
				}
				if out.Code != status || out.Body.String() != body {
					t.Errorf("status=%d bytes=%d want status=%d bytes=%d", out.Code, out.Body.Len(), status, len(body))
				}
				if tc.name == "head-range" && (out.Header().Get("Content-Length") != "7" || req.Header.Get("Range") != "bytes=1-3") {
					t.Error("lost length or mutated request")
				}
				if tc.name == "head-range" && out.Header().Get("Content-Range") != "" {
					t.Error("HEAD included Content-Range")
				}
				if stream, ok := r.(*streamBody); ok && !stream.closed {
					t.Fatal("stream left open")
				}
			})
		}
	}
}

func TestRepeatedEntityTagHeaders(t *testing.T) {
	for _, name := range []string{"If-Match", "If-None-Match"} {
		for _, kind := range []string{"local", "stream"} {
			t.Run(kind+"/"+name, func(t *testing.T) {
				req := httptest.NewRequest("GET", "/", nil)
				req.Header.Add(name, `"older"`)
				req.Header.Add(name, `"v2"`)
				out := httptest.NewRecorder()
				var body io.ReadCloser = seekBody{bytes.NewReader([]byte("fixture"))}
				if kind == "stream" {
					body = &streamBody{Reader: strings.NewReader("fixture")}
				}
				serveDownload(out, req, media.Download{Body: body, ETag: "v2", Size: 7, Filename: "receipt.pdf", MIME: "application/pdf"}, false)
				want := 200
				if name == "If-None-Match" {
					want = 304
				}
				if out.Code != want || len(req.Header.Values(name)) != 2 {
					t.Fatalf("status=%d original headers=%v", out.Code, req.Header)
				}
			})
		}
	}
}
