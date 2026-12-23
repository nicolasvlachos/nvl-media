package httpmedia

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nicolasvlachos/nvl-media/media"
)

type failingSeeker struct {
	*bytes.Reader
	ends, starts int
	fail         string
}

func (s *failingSeeker) Close() error { return nil }
func (s *failingSeeker) Seek(n int64, whence int) (int64, error) {
	switch whence {
	case io.SeekEnd:
		s.ends++
		if s.ends == 1 && s.fail == "end1" || s.ends == 2 && s.fail == "end2" {
			return 0, io.ErrUnexpectedEOF
		}
	case io.SeekStart:
		s.starts++
		if s.starts == 1 && s.fail == "rewind1" || s.starts == 2 && s.fail == "rewind2" || n > 0 && s.fail == "position" {
			return 0, io.ErrUnexpectedEOF
		}
	}
	return s.Reader.Seek(n, whence)
}
func TestSeekFailures(t *testing.T) {
	for _, method := range []string{"GET", "HEAD"} {
		for _, inline := range []bool{false, true} {
			for _, pos := range []string{"ok", "end1", "rewind1", "end2", "rewind2", "position"} {
				for _, partial := range []bool{false, true} {
					if pos == "position" && (!partial || method == "HEAD") {
						continue
					}
					t.Run(fmt.Sprintf("%s/inline-%t/%s/partial-%t", method, inline, pos, partial), func(t *testing.T) {
						srv := httptest.NewServer(SecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
							body := &failingSeeker{Reader: bytes.NewReader([]byte("abcd")), fail: pos}
							_ = serveDownload(w, r, media.Download{Body: body, Filename: "fixture.png", MIME: "image/png", ETag: "tag", Size: 4}, inline)
						})))
						defer srv.Close()
						req, e := http.NewRequest(method, srv.URL, nil)
						if e != nil {
							t.Fatal(e)
						}
						if partial {
							req.Header.Set("Range", "bytes=1-2")
						}
						res, e := srv.Client().Do(req)
						if e != nil {
							t.Fatal(e)
						}
						defer res.Body.Close()
						got, e := io.ReadAll(res.Body)
						if e != nil {
							t.Fatal(e)
						}
						// A future implementation can also remove redundant seeks entirely.
						if res.StatusCode == 200 || res.StatusCode == 206 {
							code, want := 200, "abcd"
							if partial && method == "GET" {
								code, want = 206, "bc"
							}
							if method == "HEAD" {
								want = ""
							}
							if res.StatusCode != code || string(got) != want || pos == "end1" || pos == "rewind1" || pos == "position" {
								t.Fatal("incorrect successful response")
							}
							return
						}
						fileHeader := res.Header.Get("Content-Disposition") != "" || res.Header.Get("ETag") != ""
						cache := res.Header.Get("Cache-Control") == "private, no-store"
						if res.StatusCode != 503 || fileHeader || !cache {
							t.Fatalf("HTTP %d file-header=%t cache-policy=%t", res.StatusCode, fileHeader, cache)
						}
					})
				}
			}
		}
	}
}
