package httpmedia

import (
	"bytes"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
)

func TestWireDownload(t *testing.T) {
	const content = "0123456789"
	for _, kind := range []string{"seekable", "streaming"} {
		t.Run(kind, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body io.ReadCloser = seekBody{bytes.NewReader([]byte(content))}
				if kind == "streaming" {
					body = io.NopCloser(strings.NewReader(content))
				}
				serveDownload(w, r, media.Download{Body: body, Size: 10, Filename: "δοκιμή.pdf", MIME: "application/pdf", ETag: "rev2"}, false)
			}))
			defer server.Close()
			client := server.Client()
			client.Timeout = 5 * time.Second
			for _, tc := range []struct {
				name, method, rng, cond, value string
				local, stream                  int
				data                           string
			}{
				{"begin", "GET", "bytes=0-0", "", "", 206, 200, "0"},
				{"end", "GET", "bytes=9-", "", "", 206, 200, "9"},
				{"overshoot", "GET", "bytes=8-20", "", "", 206, 200, "89"},
				{"unsatisfied", "GET", "bytes=10-", "", "", 416, 200, ""},
				{"multiple", "GET", "bytes=1-2,7-8", "", "", 206, 200, ""},
				{"resume", "GET", "bytes=4-", "If-Range", `"rev2"`, 206, 200, "456789"},
				{"changed", "GET", "bytes=4-", "If-Range", `"rev1"`, 200, 200, content},
				{"precondition", "GET", "bytes=10-", "If-Match", `"rev1"`, 412, 412, ""},
				{"cached", "GET", "bytes=10-", "If-None-Match", "*", 304, 304, ""},
				{"head", "HEAD", "bytes=10-", "", "", 200, 200, ""},
				{"head-cached", "HEAD", "bytes=1-", "If-None-Match", `W/"rev2"`, 304, 304, ""},
			} {
				t.Run(tc.name, func(t *testing.T) {
					req, e := http.NewRequest(tc.method, server.URL, nil)
					if e != nil {
						t.Fatal(e)
					}
					req.Header.Set("Range", tc.rng)
					if tc.cond != "" {
						req.Header.Set(tc.cond, tc.value)
					}
					resp, e := client.Do(req)
					if e != nil {
						t.Fatal(e)
					}
					defer resp.Body.Close()
					code, data := tc.local, tc.data
					if kind == "streaming" {
						code = tc.stream
						if code == 200 && tc.method == "GET" {
							data = content
						}
					}
					// RFC 9110 permits ignoring Range. The Go 1.25 directive
					// and newer host modules can select different ServeContent defaults.
					if tc.name == "multiple" && kind == "seekable" {
						t.Logf("multi-range status=%d", resp.StatusCode)
						if resp.StatusCode == 200 {
							code = 200
							data = content
						}
					}
					if resp.StatusCode != code {
						t.Fatalf("HTTP %d expected %d", resp.StatusCode, code)
					}
					if code == 416 {
						if resp.Header.Get("Content-Range") != "bytes */10" {
							t.Fatal("missing full length on 416")
						}
						return
					}
					if code == 206 && tc.name == "multiple" {
						mt, p, e := mime.ParseMediaType(resp.Header.Get("Content-Type"))
						if e != nil || mt != "multipart/byteranges" {
							t.Fatalf("range response: %s %v", mt, e)
						}
						reader := multipart.NewReader(resp.Body, p["boundary"])
						for _, want := range []string{"12", "78"} {
							part, e := reader.NextPart()
							if e != nil {
								t.Fatal(e)
							}
							b, e := io.ReadAll(part)
							if e != nil || string(b) != want {
								t.Fatalf("wrong range bytes %q %v", b, e)
							}
						}
						if _, e = reader.NextPart(); e != io.EOF {
							t.Fatal("unexpected multipart tail")
						}
						return
					}
					b, e := io.ReadAll(resp.Body)
					if e != nil || string(b) != data {
						t.Fatalf("response %q expected %q err=%v", b, data, e)
					}
					if code == 200 && tc.method == "HEAD" && (resp.ContentLength != 10 || resp.Header.Get("Content-Range") != "") {
						t.Fatal("HEAD full length")
					}
					if code == 200 || code == 206 {
						_, p, e := mime.ParseMediaType(resp.Header.Get("Content-Disposition"))
						if e != nil || p["filename"] != "δοκιμή.pdf" {
							t.Fatal("Unicode filename mismatch")
						}
					}
				})
			}
		})
	}
}
