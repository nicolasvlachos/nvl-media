package httpmedia

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
)

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) {
	return 0, errors.New("temporary storage read failure")
}

func TestStreamFailures(t *testing.T) {
	for _, mode := range []string{"complete", "extra", "short", "empty", "early-error", "later-error"} {
		for _, op := range []string{"GET", "HEAD", "cached"} {
			t.Run(mode+"/"+op, func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var src io.Reader = strings.NewReader("abcd")
					switch mode {
					case "extra":
						src = strings.NewReader("abcdef")
					case "short":
						src = strings.NewReader("ab")
					case "empty":
						src = strings.NewReader("")
					case "early-error":
						src = failingReader{}
					case "later-error":
						src = io.MultiReader(strings.NewReader("ab"), failingReader{})
					}
					serveDownload(w, r, media.Download{Body: io.NopCloser(src), MIME: "text/plain", Filename: "file.txt", Size: 4, ETag: "abc"}, false)
				}))
				defer server.Close()
				client := server.Client()
				client.Timeout = 5 * time.Second
				method := op
				if op == "cached" {
					method = "GET"
				}
				req, err := http.NewRequest(method, server.URL, nil)
				if err != nil {
					t.Fatal(err)
				}
				if op == "cached" {
					req.Header.Set("If-None-Match", `"abc"`)
				}
				resp, e := client.Do(req)
				if e != nil {
					t.Fatal(e)
				}
				defer resp.Body.Close()
				data, err := io.ReadAll(resp.Body)
				t.Logf("HTTP %d declared=%d read=%d error=%v", resp.StatusCode, resp.ContentLength, len(data), err)
				switch {
				case op == "cached":
					if resp.StatusCode != 304 || len(data) > 0 || err != nil {
						t.Fatal("unexpected validator response")
					}
				case op == "HEAD":
					if resp.StatusCode != 200 || resp.ContentLength != 4 || len(data) > 0 || err != nil {
						t.Fatal("unexpected metadata response")
					}
				case mode == "empty" || mode == "early-error":
					if resp.StatusCode < 500 || resp.StatusCode > 599 {
						t.Fatal("storage failure before first byte should yield a server error")
					}
				case mode == "later-error" || mode == "short":
					if resp.StatusCode == 200 && !errors.Is(err, io.ErrUnexpectedEOF) {
						t.Fatal("client accepted incomplete response")
					}
				case mode == "complete" || mode == "extra":
					if err != nil || resp.StatusCode != 200 || string(data) != "abcd" {
						t.Fatal("incorrect bounded transfer")
					}
				}
			})
		}
	}
}

func TestStreamFailureBoundary(t *testing.T) {
	for _, tc := range []struct {
		name    string
		n, code int
	}{{"before", 1, 503}, {"after", 32770, 200}} {
		t.Run(tc.name, func(t *testing.T) {
			data := strings.Repeat("x", tc.n)
			body := &streamBody{Reader: io.MultiReader(strings.NewReader(data), failingReader{})}
			w := httptest.NewRecorder()
			err := serveDownload(w, httptest.NewRequest("GET", "/", nil), media.Download{Body: body, MIME: "image/png", Size: 40000, ETag: "abc", Filename: "file.png"}, true)
			if err == nil || w.Code != tc.code || !body.closed {
				t.Fatalf("status %d err %v closed %v", w.Code, err, body.closed)
			}
			if tc.code == 200 {
				if w.Header().Get("Content-Length") != "40000" || w.Body.String() != data {
					t.Fatal("partial output changed or hidden")
				}
			} else if w.Header().Get("ETag") != "" || w.Header().Get("Content-Disposition") != "" || w.Header().Get("Content-Length") != "" {
				t.Fatal("error retained success headers")
			}
		})
	}
}
