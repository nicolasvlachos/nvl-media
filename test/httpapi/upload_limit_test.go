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

	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/httpmedia"
)

// A reported maximum must be the size the caller can retry with. It is left
// out when the failure is not about size or the slot's limit is not visible.
func TestUploadLimitDetails(t *testing.T) {
	const slotMax = 1 << 20
	const uploads = "/owners/website/home/slots/logo/uploads"
	raw := func(size int) func(string) *http.Request {
		return func(string) *http.Request {
			return httptest.NewRequest("POST", uploads+"?filename=x.png", strings.NewReader(strings.Repeat("x", size)))
		}
	}
	declared := func(size int64, kind string) func(string) *http.Request {
		return func(string) *http.Request {
			r := httptest.NewRequest("POST", uploads+"?filename=x.png", strings.NewReader("x"))
			if kind != "" {
				r = httptest.NewRequest("POST", uploads, strings.NewReader("x"))
				r.Header.Set("Content-Type", kind)
			}
			r.ContentLength = size
			return r
		}
	}
	chunked := func(next func(string) *http.Request) func(string) *http.Request {
		return func(id string) *http.Request { r := next(id); r.ContentLength = -1; return r }
	}
	form := func(size int, fields ...testFormPart) func(string) *http.Request {
		return func(string) *http.Request {
			return formRequest(t, "POST", uploads, append([]testFormPart{{"file", "x.png", strings.Repeat("x", size)}}, fields...)...)
		}
	}
	source := func(size int64, body string) func(string) *http.Request {
		return func(id string) *http.Request {
			r := httptest.NewRequest("PUT", "/assets/"+id+"/source?filename=x.png&expected_revision=1", strings.NewReader(body))
			r.ContentLength = size
			return r
		}
	}
	begin := func(string) *http.Request {
		r := httptest.NewRequest("POST", "/owners/website/home/slots/logo/multipart", strings.NewReader(fmt.Sprintf(`{"filename":"x.png","size":%d,"part_size":65536,"sha256":"%s","ttl_seconds":60}`, 3<<20, strings.Repeat("a", 64))))
		r.Header.Set("Content-Type", "application/json")
		return r
	}
	const multipartForm = "multipart/form-data; boundary=x"
	for _, tc := range []struct {
		name                   string
		upload, proxy, scanner int64
		hidden                 bool
		request                func(string) *http.Request
		status                 int
		want                   int64
	}{
		{name: "raw above server", request: declared(40<<20, ""), want: slotMax},
		{name: "raw above slot", request: raw(slotMax + 1), want: slotMax},
		{name: "chunked above slot", request: chunked(raw(slotMax + 1)), want: slotMax},
		{name: "form above server", request: declared(40<<20, multipartForm), want: slotMax},
		{name: "form above slot", request: form(slotMax + 1), want: slotMax},
		{name: "server below slot", upload: 1000, request: raw(1001), want: 1000},
		{name: "chunked server below slot", upload: 1000, request: chunked(raw(1001)), want: 1000},
		{name: "form server below slot", upload: 1000, request: form(1001), want: 1000},
		{name: "scanner below slot", scanner: 1000, request: raw(1001), want: 1000},
		{name: "proxy above slot", proxy: 4 << 20, request: declared(5<<20, ""), want: slotMax},
		{name: "proxy below slot", proxy: 200000, request: raw(200001), want: 200000},
		{name: "chunked proxy below slot", proxy: 200000, request: chunked(raw(200001)), want: 200000},
		{name: "form proxy below slot", proxy: 200000, request: form(200001), want: 200000 - 128<<10},
		{name: "resumable above scanner", scanner: 2 << 20, request: begin, status: 400, want: slotMax},
		{name: "source above slot", request: source(slotMax+1, strings.Repeat("x", slotMax+1)), want: slotMax},
		{name: "source above server", request: source(40<<20, "x")},
		{name: "hidden slot", hidden: true, request: declared(40<<20, "")},
		{name: "empty file", request: raw(0)},
		{name: "long form field", request: form(10, testFormPart{"locale", "", strings.Repeat("x", 5000)})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, _ := setup(t, media.AuthorizerFunc(func(_ context.Context, _ media.Actor, op media.Action, target media.Target) error {
				if tc.hidden && op == media.ViewAction {
					return media.ErrForbidden
				}
				return nil
			}), nil, func(c *media.Config) { c.StagingDisk = "private" })
			id := seedLibrary(t, s, website, "one.png")["one.png"]
			h, e := httpmedia.NewClientAPI(httpmedia.APIOptions{Service: s, MaxUploadBytes: tc.upload, FormTempDir: t.TempDir(),
				Actor:    func(*http.Request) (media.Actor, error) { return actor, nil },
				Mutation: func(*http.Request) error { return nil },
			}, httpmedia.ClientOptions{DownloadPath: "/get", ProxyBodyBytes: tc.proxy, ScannerBytes: tc.scanner})
			if e != nil {
				t.Fatal(e)
			}
			r := tc.request(string(id))
			r.Header.Set("X-Media-Errors", "detailed")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			var out struct {
				Field   string
				Details struct {
					Reason   string
					MaxBytes int64 `json:"max_bytes"`
				}
			}
			status := tc.status
			if status == 0 {
				status = 413
			}
			if e = json.Unmarshal(w.Body.Bytes(), &out); e != nil || w.Code != status || out.Details.MaxBytes != tc.want || out.Details.Reason == "" ||
				tc.want > 0 && out.Details.Reason != "too_large" {
				t.Fatalf("got %d %s, want maximum %d", w.Code, w.Body, tc.want)
			}
		})
	}
}

// A full slot is a count limit. It must not look like a file that is too big.
func TestFullSlotHasNoSizeMaximum(t *testing.T) {
	s, _, _ := setup(t, nil, nil)
	if _, e := s.UploadAndAttach(ctx, actor, media.UploadInput{Owner: website, Slot: "logo", Filename: "one.png", Body: picture(t)}, media.Placement{}); e != nil {
		t.Fatal(e)
	}
	h, e := httpmedia.NewClientAPI(httpmedia.APIOptions{Service: s,
		Actor:    func(*http.Request) (media.Actor, error) { return actor, nil },
		Mutation: func(*http.Request) error { return nil },
	}, httpmedia.ClientOptions{DownloadPath: "/get"})
	if e != nil {
		t.Fatal(e)
	}
	body, _ := io.ReadAll(picture(t))
	r := httptest.NewRequest("POST", "/owners/website/home/slots/logo/uploads?filename=two.png", strings.NewReader(string(body)))
	r.Header.Set("X-Media-Errors", "detailed")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 413 || strings.Contains(w.Body.String(), "max_bytes") || strings.Contains(w.Body.String(), "too_large") {
		t.Fatal(w.Code, w.Body)
	}
}
