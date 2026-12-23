package httpmedia

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/nicolasvlachos/nvl-media/media"
)

type seekStub struct {
	*bytes.Reader
	fail   string
	closed int
}

func (s *seekStub) Close() error { s.closed++; return nil }
func (s *seekStub) Seek(offset int64, whence int) (int64, error) {
	if s.fail == "end" && whence == io.SeekEnd || s.fail == "rewind" && whence == io.SeekStart {
		return 0, io.ErrUnexpectedEOF
	}
	return s.Reader.Seek(offset, whence)
}

func TestPreconditionMatrix(t *testing.T) {
	const tag = `"tag"`
	tests := []struct {
		name, match, none, rng, ifRange string
		code                            int
		body                            string
	}{
		{"no-condition", "", "", "", "", 200, "abcd"},
		{"wildcard", "*", "", "", "", 200, "abcd"},
		{"cached", "", "*", "", "", 304, ""},
		{"precedence", `"no"`, "*", "", "", 412, ""},
		{"weak", "W/" + tag, "", "", "", 412, ""},
		{"strong-last", `W/"tag", "tag"`, "", "", "", 200, "abcd"},
		{"comma-first", `"a,b","tag"`, "", "", "", 200, "abcd"},
		{"tab", `"a,b",` + "\t" + tag, "", "", "", 200, "abcd"},
		{"split-match", `"old"|"tag"`, "", "", "", 200, "abcd"},
		{"split-none", "", `"old"|W/"tag"`, "", "", 304, ""},
		{"case", `"TAG"`, "", "", "", 412, ""},
		{"empty-opaque", `"","tag"`, "", "", "", 200, "abcd"},
		{"empty-entry", `,,"tag",`, "", "", "", 200, "abcd"},
		{"both", tag, "W/" + tag, "bytes=0-1", "", 304, ""},
		{"stale-range", "*", "", "bytes=0-1", `"old"`, 200, "abcd"},
		{"weak-range", "", "", "bytes=0-1", "W/" + tag, 200, "abcd"},
		{"match-range", tag, "", "bytes=1-2", tag, 206, "bc"},
		{"last", "", "", "bytes=-1", "", 206, "d"},
		{"long", "", "", "bytes=2-10", "", 206, "cd"},
		{"first", "", "", "bytes=0-0", "", 206, "a"},
		{"open", "", "", "bytes=1-", "", 206, "bcd"},
		{"outside", "", "", "bytes=4-", "", 416, ""},
		{"invalidated", "W/" + tag, "", "bytes=4-", "", 412, ""},
		{"cache-wins", "", tag, "bytes=4-", "", 304, ""},
	}
	for _, tc := range tests {
		for _, method := range []string{"GET", "HEAD"} {
			for _, kind := range []string{"seek", "stream"} {
				t.Run(fmt.Sprintf("%s/%s/%s", kind, method, tc.name), func(t *testing.T) {
					r := httptest.NewRequest(method, "/", nil)
					for k, v := range map[string]string{"If-Match": tc.match, "If-None-Match": tc.none, "Range": tc.rng, "If-Range": tc.ifRange} {
						if v != "" {
							for _, part := range strings.Split(v, "|") {
								r.Header.Add(k, part)
							}
						}
					}
					before := r.Header.Clone()
					seek := &seekStub{Reader: bytes.NewReader([]byte("abcd"))}
					var body io.ReadCloser = seek
					if kind == "stream" {
						body = io.NopCloser(strings.NewReader("abcd"))
					}
					w := httptest.NewRecorder()
					err := serveDownload(w, r, media.Download{Body: body, Filename: "réel.txt", MIME: "text/plain", ETag: "tag", Size: 4}, false)
					if err != nil {
						t.Fatal(err)
					}
					code, want := tc.code, tc.body
					if (code == 206 || code == 416) && (method == "HEAD" || kind == "stream") {
						code, want = 200, "abcd"
					}
					if method == "HEAD" {
						want = ""
					}
					if w.Code != code || code != 416 && w.Body.String() != want {
						t.Fatalf("status %d size %d want %d size %d", w.Code, w.Body.Len(), code, len(want))
					}
					if code == 200 && w.Header().Get("Content-Length") != "4" {
						t.Fatal("length")
					}
					if code == 206 && w.Header().Get("Content-Range") == "" {
						t.Fatal("missing range")
					}
					if !reflect.DeepEqual(before, r.Header) {
						t.Fatal("request mutated")
					}
					if kind == "seek" && seek.closed != 1 {
						t.Fatal("close")
					}
				})
			}
		}
	}
}

func TestUnavailableHeaders(t *testing.T) {
	for _, tc := range []struct {
		name string
		size int64
	}{{"end", 4}, {"rewind", 4}, {"short", 5}, {"long", 3}, {"stream", 5}} {
		for _, inline := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/inline-%t", tc.name, inline), func(t *testing.T) {
				var body io.ReadCloser = &seekStub{Reader: bytes.NewReader([]byte("abcd")), fail: tc.name}
				if tc.name == "stream" {
					body = io.NopCloser(strings.NewReader("abcd"))
				}
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					_ = serveDownload(w, r, media.Download{Body: body, Filename: "photo.png", MIME: "image/png", ETag: "tag", Size: tc.size}, inline)
				}))
				defer srv.Close()
				res, err := srv.Client().Get(srv.URL)
				if err != nil {
					t.Fatal(err)
				}
				defer res.Body.Close()
				got, err := io.ReadAll(res.Body)
				if err != nil || res.StatusCode != 503 || string(got) != "media unavailable\n" {
					t.Fatal("unexpected response", res.StatusCode, err)
				}
				if res.Header.Get("ETag") != "" || res.Header.Get("Content-Disposition") != "" || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/plain") {
					t.Fatalf("503 retained file headers: %v", res.Header)
				}
			})
		}
	}
}
