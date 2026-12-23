package httpmedia

import (
	"bytes"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nicolasvlachos/nvl-media/media"
)

func TestRanges(t *testing.T) {
	const file = "0123456789abcdef"
	for _, source := range []string{"seek", "stream"} {
		for _, disp := range []string{"inline", "attachment"} {
			t.Run(source+"/"+disp, func(t *testing.T) {
				srv := httptest.NewServer(SecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var body io.ReadCloser = io.NopCloser(strings.NewReader(file))
					if source == "seek" {
						body = &failingSeeker{Reader: bytes.NewReader([]byte(file))}
					}
					_ = serveDownload(w, r, media.Download{Body: body, MIME: "image/png", Size: int64(len(file)), ETag: "current", Filename: "fixture.png"}, disp == "inline")
				})))
				defer srv.Close()
				for _, method := range []string{"GET", "HEAD"} {
					for _, tc := range []struct {
						name, rng, cond, value string
						code                   int
						body                   string
					}{
						{"normal", "bytes=1-3", "", "", 206, "123"}, {"mixed-case", "Bytes=1-3", "", "", 206, "123"},
						{"upper-case", "BYTES=1-3", "", "", 206, "123"}, {"other-unit", "items=1-3", "", "", 200, file}, {"other-unit-time", "seconds=1-3", "", "", 200, file},
						{"zero-suffix", "bytes=-0", "", "", 416, ""}, {"padded-zero-suffix", "bytes=-000", "", "", 416, ""},
						{"ordinary-suffix", "bytes=-01", "", "", 206, "f"}, {"clamp", "bytes=14-999", "", "", 206, "ef"},
						{"outside", "bytes=16-", "", "", 416, ""}, {"after", "bytes=101-150", "", "", 416, ""},
						{"two-outside", "bytes=17-18,21-22", "", "", 416, ""}, {"two-parts", "bytes=0-1,12-13", "", "", 206, "01/cd"},
						{"part-miss", "bytes=30-40,1-3", "", "", 206, "123"}, {"multipart-zero", "bytes=0-1,-0", "", "", 206, "01"},
						{"zero-and-miss", "bytes=30-40,-0", "", "", 416, ""},
						{"if-range-stale", "bytes=-0", "If-Range", "\"old\"", 200, file}, {"if-range-weak", "bytes=1-2", "If-Range", "W/\"current\"", 200, file},
						{"if-range-exact", "bytes=1-2", "If-Range", "\"current\"", 206, "12"},
						{"if-none", "bytes=17-", "If-None-Match", "W/\"current\"", 304, ""}, {"if-match", "bytes=1-3", "If-Match", "\"old\"", 412, ""},
						{"date-unknown", "bytes=0-1", "If-Range", "Thu, 01 Jan 1970 00:00:00 GMT", 200, file},
						{"start-padded", "bytes=0003-0006", "", "", 206, "3456"},
						{"any-precondition", "bytes=0-", "If-None-Match", "*", 304, ""},
					} {
						t.Run(method+"/"+tc.name, func(t *testing.T) {
							request, e := http.NewRequest(method, srv.URL, nil)
							if e != nil {
								t.Fatal(e)
							}
							request.Header.Set("Range", tc.rng)
							if tc.cond != "" {
								request.Header.Set(tc.cond, tc.value)
							}
							r, e := srv.Client().Do(request)
							if e != nil {
								t.Fatal(e)
							}
							defer r.Body.Close()
							got, e := io.ReadAll(r.Body)
							if e != nil {
								t.Fatal(e)
							}
							code, want := tc.code, tc.body
							if (source == "stream" || method == "HEAD") && (code == 206 || code == 416) {
								code, want = 200, file
							}
							if method == "HEAD" {
								want = ""
							}
							// HTTP allows the server to ignore a multi-range request.
							if method == "GET" && strings.Contains(tc.rng, ",") && r.StatusCode == 200 {
								if string(got) != file || r.Header.Get("Content-Range") != "" {
									t.Fatal("range set ignored without full representation")
								}
								return
							}
							if r.StatusCode != code {
								t.Fatalf("HTTP %d want %d content-range=%q", r.StatusCode, code, r.Header.Get("Content-Range"))
							}
							if code == 416 {
								if r.Header.Get("Content-Disposition") != "" || r.Header.Get("ETag") != "" || r.Header.Get("Cache-Control") != "private, no-store" {
									t.Error("unsatisfied range retained file metadata or lost cache policy")
								}
								if r.Header.Get("Content-Range") != "bytes */16" {
									t.Errorf("missing unsatisfied length")
								}
								return
							}
							if code == 206 {
								c, params, e := mime.ParseMediaType(r.Header.Get("Content-Type"))
								if e != nil {
									t.Fatal(e)
								}
								expected := strings.Split(want, "/")
								check := func(s, header string) {
									i := strings.Index(file, s)
									if s == "" || i < 0 || header != fmt.Sprintf("bytes %d-%d/16", i, i+len(s)-1) {
										t.Fatalf("invalid range %q for %d bytes", header, len(s))
									}
								}
								if c == "multipart/byteranges" {
									mr := multipart.NewReader(bytes.NewReader(got), params["boundary"])
									var vals []string
									for {
										p, e := mr.NextPart()
										if e == io.EOF {
											break
										}
										if e != nil {
											t.Fatal(e)
										}
										b, e := io.ReadAll(p)
										if e != nil {
											t.Fatal(e)
										}
										check(string(b), p.Header.Get("Content-Range"))
										vals = append(vals, string(b))
									}
									if len(vals) != len(expected) || strings.Join(vals, "/") != want {
										t.Fatal("incorrect range parts")
									}
									return
								}
								check(string(got), r.Header.Get("Content-Range"))
							}
							if string(got) != want {
								t.Fatalf("received %d bytes, expected %d", len(got), len(want))
							}
						})
					}
				}
				t.Run("unsatisfied-policy", func(t *testing.T) {
					r, _ := http.NewRequest("GET", srv.URL, nil)
					r.Header.Set("Range", "bytes=22-")
					res, e := srv.Client().Do(r)
					if e != nil {
						t.Fatal(e)
					}
					defer res.Body.Close()
					if res.Header.Get("Cache-Control") != "private, no-store" {
						t.Fatalf("HTTP %d cache=%q disposition=%t", res.StatusCode, res.Header.Get("Cache-Control"), res.Header.Get("Content-Disposition") != "")
					}
				})
			})
		}
	}
}

func TestZeroSuffixRange(t *testing.T) {
	for _, tc := range []struct{ name, value, want string }{
		{"space", "bytes=- 0", "bytes=16-"},
		{"plus", "bytes=-+0", "bytes=16-"},
		{"tab", "Bytes=-\t000", "bytes=16-"},
		{"valid-last", "bytes=-0, 0-0", "bytes=0-0"},
		{"valid-first", "BYTES=-01,-00", "bytes=-01"},
		{"multiple", "bytes=-0, -0, -0", "bytes=16-"},
		{"middle", "bytes=1-3,-0,10-", "bytes=1-3,10-"},
		{"plus-nonzero", "bytes=-+01", "bytes=-+01"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := byteRange(tc.value, 16); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}
