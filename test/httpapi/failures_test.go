package httpapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/httpmedia"
)

func TestHTTPFailures(t *testing.T) {
	s, _, _ := setup(t, nil, nil, func(c *media.Config) { c.StagingDisk = "private" })
	if _, e := httpmedia.NewAPI(httpmedia.APIOptions{}); e == nil {
		t.Fatal("missing dependencies")
	}
	signer, e := media.NewLinkSigner(s, make([]byte, 32), "/d", time.Hour)
	if e != nil {
		t.Fatal(e)
	}
	opts := httpmedia.APIOptions{Service: s, Actor: func(r *http.Request) (media.Actor, error) {
		if r.Header.Get("Fixture-Mode") == "anonymous" {
			return media.Actor{}, nil
		}
		return actor, nil
	}, Mutation: func(r *http.Request) error {
		if r.Header.Get("Fixture-Mode") == "deny" {
			return media.ErrForbidden
		}
		return nil
	}, MaxUploadBytes: 1024, MaxJSONBytes: 256, MaxFormOverheadBytes: 1024}
	unsigned, e := httpmedia.NewAPI(opts)
	if e != nil {
		t.Fatal(e)
	}
	opts.Signer = signer
	h, e := httpmedia.NewAPI(opts)
	if e != nil {
		t.Fatal(e)
	}
	a := uploadLogo(t, s)
	asset := "/assets/" + string(a.ID)
	slot := "/owners/website/" + website.ID + "/slots/logo"
	upload := slot + "/uploads"
	sess := "/multipart/" + user.ID
	check := func(name, m, p, b, mode string, want int) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			r := httptest.NewRequest(m, p, strings.NewReader(b))
			r.Header.Set("Fixture-Mode", mode)
			r.Header.Set("Content-Type", "application/json")
			switch mode {
			case "chunked":
				r.ContentLength = -1
			case "err":
				r.Body = io.NopCloser(&finalRead{Err: io.ErrUnexpectedEOF})
			case "missing":
				r.Body = nil
			case "raw":
				r.Header.Set("Content-Type", "application/octet-stream")
			case "mixed":
				r.Header.Set("Content-Type", "multipart/mixed")
			case "form":
				r.Header.Set("Content-Type", "multipart/form-data; boundary=Z")
			case "duplicate-type":
				r.Header.Add("Content-Type", "application/pdf")
			case "duplicate-digest":
				r.Header["X-Content-Sha256"] = []string{"a", "b"}
			case "duplicate-disposition":
				r.Header["Content-Disposition"] = []string{"a", "b"}
			}
			w := httptest.NewRecorder()
			if mode == "no-signer" {
				unsigned.ServeHTTP(w, r)
			} else {
				h.ServeHTTP(w, r)
			}
			if w.Code != want || !json.Valid(w.Body.Bytes()) {
				t.Errorf("%s %s got %d expected %d: %.125s", m, p, w.Code, want, w.Body.String())
			}
		})
	}
	repl := strings.NewReplacer("{owner_type}", "website", "{owner_id}", website.ID, "{slot}", "logo", "{attachment}", user.ID, "{asset}", string(a.ID), "{session}", user.ID, "{number}", "1", "{label}", "thumb")
	routes := httpmedia.APIEndpoints()
	if len(routes) != 21 {
		t.Fatal(len(routes))
	}
	for i, op := range routes {
		p := repl.Replace(op.Path)
		for _, tc := range []struct {
			name, query, mode string
			status            int
		}{{"unknown", "?extra=1", "", 400}, {"repeat", "?extra=1&extra=2", "", 400}, {"anonymous", "", "anonymous", 401}, {"mutation", "", "deny", 403}} {
			if !op.Mutates && tc.mode == "deny" {
				continue
			}
			check(fmt.Sprintf("%02d-%s", i+1, tc.name), op.Method, p+tc.query, "{}", tc.mode, tc.status)
		}
	}
	for i, q := range []string{"", "?filename=", "?filename=t.png&position=bad", "?filename=t.png&mode=other", "?filename=t.png&deduplicate=null", "?filename=t.png&pin_revision=yes", "?filename=t.png&position=-1", "?filename=t.png&mode=asset&position=0", "?filename=t.png&mode=asset&pin_revision=false", "?filename=" + strings.Repeat("q", 16380)} {
		check(fmt.Sprintf("upload-%02d", i), "POST", upload+q, "bad", "raw", 400)
	}
	for _, mode := range []string{"mixed", "duplicate-type", "duplicate-disposition", "duplicate-digest", "missing"} {
		check("header-"+mode, "POST", upload+"?filename=t.png", "abc", mode, 400)
	}
	check("false-values", "POST", upload+"?filename=t.png&pin_revision=0&deduplicate=false&position=0", picture(t).String(), "raw", 201)
	check("bad-part-name", "POST", upload, "--Z\r\nContent-Disposition: form-data; filename=\"a.png\"\r\n\r\nx\r\n--Z--\r\n", "form", 400)
	check("over-form", "POST", upload, strings.Repeat("x", 2049), "form", 413)
	check("empty-sha", "POST", upload, "--Z\r\nContent-Disposition: form-data; name=\"sha256\"\r\n\r\n\r\n--Z\r\nContent-Disposition: form-data; name=\"file\"; filename=\"t.png\"\r\n\r\nx\r\n--Z--\r\n", "form", 400)
	for _, m := range []string{"POST", "PUT"} {
		check("attachment-json-"+m, m, slot+"/attachments", "{", "", 400)
	}
	check("attach-mode", "POST", slot+"/attachments?replace=2", "{}", "", 400)
	check("sync-item", "PUT", slot+"/attachments", "{\"attachments\":[{}]}", "", 400)
	check("detach-id", "DELETE", slot+"/attachments/bad", "", "", 400)
	check("links-unconfigured", "POST", slot+"/links", "{}", "no-signer", 404)
	for _, route := range []string{"/links", "/multipart"} {
		check("decode-"+route, "POST", slot+route, "{", "", 400)
		for _, ttl := range []int{-1, 0, 1, 59, 60, 299, 300, 301, 3600, 3601, 86400, 86401} {
			b := fmt.Sprintf("{\"ttl_seconds\":%d,\"asset_id\":\"%s\"}", ttl, a.ID)
			want := 400
			if route == "/multipart" {
				b = fmt.Sprintf("{\"ttl_seconds\":%d,\"filename\":\"x.png\",\"size\":32,\"part_size\":65536,\"sha256\":\"%s\"}", ttl, strings.Repeat("a", 64))
				if ttl >= 60 && ttl <= 86400 {
					want = 201
				}
			} else if ttl >= 1 && ttl <= 300 {
				want = 200
			}
			check(fmt.Sprint("ttl", route, "-", ttl), "POST", slot+route, b, "", want)
		}
	}
	for _, m := range []string{"GET", "PATCH", "DELETE"} {
		check("id-"+m, m, "/assets/bad", "{}", "", 400)
	}
	check("usages", "GET", "/assets/bad/usages", "", "", 400)
	check("conversion", "POST", "/assets/bad/conversions/thumb", "{}", "", 400)
	check("source", "PUT", "/assets/bad/source", "", "", 400)
	for i, q := range []string{"", "?filename=x.png", "?filename=x.png&expected_revision=-1", "?filename=x.png&expected_revision=0", "?filename=x.png&expected_revision=bogus"} {
		check(fmt.Sprintf("replace-%d", i), "PUT", asset+"/source"+q, "bad", "raw", 400)
	}
	check("stale", "PUT", asset+"/source?filename=x.png&expected_revision=2", picture(t).String(), "raw", 409)
	check("order-invalid", "PUT", slot+"/order", "{", "", 400)
	check("order-array", "PUT", slot+"/order", "{}", "", 400)
	check("too-large", "PATCH", asset, strings.Repeat("x", 257), "", 413)
	check("too-large-chunked", "PATCH", asset, strings.Repeat("x", 257), "chunked", 413)
	check("eof", "PATCH", asset, "{}", "err", 400)
	check("invalid-type", "PATCH", asset, "{}", "raw", 400)
	check("bad-low", "PATCH", asset, "{\"filename\":\"\\ud800\\u00ff\"}", "", 400)
	for _, suffix := range []string{"", "/attachments", "/media"} {
		check("no-owner"+suffix, "GET", "/owners/website/absent/slots/logo"+suffix, "", "", 404)
	}
	check("no-usages", "GET", "/assets/"+user.ID+"/usages", "", "", 404)
	check("bad-metadata", "PATCH", asset, "{\"filename\":\"a.pdf\"}", "", 400)
	check("bad-grant", "POST", slot+"/links", "{\"ttl_seconds\":60}", "", 400)
	check("bad-start", "POST", slot+"/multipart", "{\"ttl_seconds\":60}", "", 400)
	check("bad-part-id", "PUT", "/multipart/bad/parts/1", "", "", 400)
	check("bad-complete-id", "POST", "/multipart/bad/complete", "{}", "", 400)
	check("unknown-session", "GET", sess, "", "", 404)
	check("unknown-abort", "DELETE", sess, "", "", 404)
	for _, n := range []string{"-1", "0", "10001", "x", "18446744073709551616"} {
		check("part-"+n, "PUT", sess+"/parts/"+n, "", "", 400)
	}
}

type rewindFailure struct{ *strings.Reader }

func (r rewindFailure) Close() error { return nil }
func (r rewindFailure) Seek(n int64, whence int) (int64, error) {
	if whence == io.SeekStart {
		return 0, io.ErrUnexpectedEOF
	}
	return r.Reader.Seek(n, whence)
}

type failingWriter struct {
	*httptest.ResponseRecorder
	err error
}

func (w failingWriter) Write(b []byte) (int, error) { return 0, w.err }
func TestDownloadFailures(t *testing.T) {
	for _, mode := range []string{"query", "no-actor", "empty-grant", "malformed-strong", "malformed-weak", "unterminated", "bad-suffix", "rewind", "no-storage", "source-error", "short-write", "failed-write"} {
		t.Run(mode, func(t *testing.T) {
			var d readInterceptor
			s, _, _ := setup(t, nil, nil, d.Install("public"))
			a := uploadLogo(t, s)
			data := picture(t).String()
			if int64(len(data)) != a.Size {
				t.Fatal("size")
			}
			d.Read = func(c context.Context, k string) (io.ReadCloser, error) {
				switch mode {
				case "no-storage":
					return nil, io.ErrUnexpectedEOF
				case "rewind":
					return rewindFailure{strings.NewReader(data)}, nil
				case "source-error":
					return io.NopCloser(strings.NewReader("")), nil
				}
				return io.NopCloser(strings.NewReader(data)), nil
			}
			var observed error
			opts := httpmedia.Options{Service: s, Actor: func(*http.Request) (media.Actor, error) { return actor, nil }, OnStreamError: func(_ *http.Request, e error) { observed = e }}
			path := "/d?owner_type=website&owner_id=home&slot=logo&asset=" + string(a.ID)
			rec := httptest.NewRecorder()
			var w http.ResponseWriter = rec
			code := 200
			var etag string
			switch mode {
			case "query":
				path += "&foo=x"
				code = 404
			case "no-actor":
				opts.Actor = nil
				code = 401
			case "empty-grant":
				path = "/d?grant="
				code = 404
			case "malformed-strong":
				etag = "xyz"
			case "malformed-weak":
				etag = "W/abc"
			case "unterminated":
				etag = "\"missing"
			case "bad-suffix":
				etag = "\"x\"y"
			case "rewind", "no-storage", "source-error":
				code = 503
			case "short-write":
				w = failingWriter{rec, nil}
			case "failed-write":
				w = failingWriter{rec, io.ErrClosedPipe}
			}
			req := httptest.NewRequest("GET", path, nil)
			if etag != "" {
				req.Header.Set("If-None-Match", etag)
			}
			httpmedia.Handler(opts).ServeHTTP(w, req)
			if rec.Code != code {
				t.Fatal("status", rec.Code, code)
			}
			if mode == "source-error" && observed == nil || mode == "short-write" && observed != io.ErrShortWrite || mode == "failed-write" && observed != io.ErrClosedPipe {
				t.Fatal("stream error", observed)
			}
			if etag != "" && (observed != nil || rec.Body.String() != data) {
				t.Fatal("response changed", observed)
			}
		})
	}
}
