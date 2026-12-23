package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/httpmedia"
)

func TestClientContract(t *testing.T) {
	s, _, _ := setup(t, nil, nil)
	slot := s.For(website).Slot("logo")
	u, e := slot.Upload(ctx, actor, "a.png", picture(t))
	if e != nil {
		t.Fatal(e)
	}
	job, e := s.QueueConversion(ctx, actor, u.Asset.ID, "thumb")
	if e != nil {
		t.Fatal(e)
	}
	base := "/owners/website/home/slots/logo"
	o := httpmedia.APIOptions{Service: s, Actor: func(r *http.Request) (media.Actor, error) {
		if r.Header.Get("Anon") != "" {
			return media.Actor{}, media.ErrForbidden
		}
		return actor, nil
	}, Mutation: func(*http.Request) error { return nil }}
	client := httpmedia.ClientOptions{DownloadPath: "/get", ProxyBodyBytes: 300000, ScannerBytes: 200000, Origins: func(_ context.Context, a media.Actor) ([]media.OwnerRef, error) {
		if a != actor {
			t.Fatal(a)
		}
		return []media.OwnerRef{website}, nil
	}}
	for _, p := range []string{"", "//host", "/a/..", "/a?token", "https://host/"} {
		c := client
		c.DownloadPath = p
		if _, e := httpmedia.NewClientAPI(o, c); e == nil {
			t.Errorf("path %q", p)
		}
	}
	h, e := httpmedia.NewClientAPI(o, client)
	if e != nil {
		t.Fatal(e)
	}
	get := func(path string, status int, detailed, anon bool) string {
		t.Helper()
		r := httptest.NewRequest("GET", path, nil)
		if detailed {
			r.Header.Set("X-Media-Errors", "detailed")
		}
		if anon {
			r.Header.Set("Anon", "yes")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
		return w.Body.String()
	}
	for _, path := range []string{base + "/limits", base + "/resources", "/library", base + "/attachments/x/conversions/y"} {
		get(path, 401, false, true)
	}
	if b := get(base+"/limits", 200, false, false); !strings.Contains(b, `"max_raw_bytes":200000`) || !strings.Contains(b, `"max_form_file_bytes":168928`) || !strings.Contains(b, `"max_multipart_bytes":0`) {
		t.Fatal(b)
	}
	for _, q := range []string{"limit=0", "limit=101", "order=x", "unused=no", "after=bogus", "from=x", "before=x", "limit=2&limit=1", "origin=invoice", "from=2030-01-01T00:00:00Z&before=2020-01-01T00:00:00Z"} {
		if b := get("/library?"+q, 400, false, false); strings.TrimSpace(b) != `{"error":"invalid_request"}` {
			t.Fatal(b)
		}
	}
	if b := get("/library?limit=-1", 400, true, false); !strings.Contains(b, `"field":"limit"`) || !strings.Contains(b, `"details"`) {
		t.Fatal(b)
	}
	if b := get("/library?q=a.PNG&limit=1&order=name", 200, false, false); !strings.Contains(b, string(u.Asset.ID)) {
		t.Fatal(b)
	}
	status := base + "/attachments/" + string(u.Attachment.ID) + "/conversions/" + string(job.ID)
	if b := get(status, 200, false, false); !strings.Contains(b, `"state":"pending"`) {
		t.Fatal(b)
	}
	get(strings.Replace(status, "website/home", "invoice/2026-001", 1), 404, false, false)
	if _, e = s.RunNext(ctx, actor); e != nil {
		t.Fatal(e)
	}
	if b := get(status, 200, false, false); !strings.Contains(b, `"state":"ready"`) {
		t.Fatal(b)
	}
	var rows []struct {
		URL        string
		Variations map[string]struct{ URL string }
	}
	body := get(base+"/resources", 200, false, false)
	if json.Unmarshal([]byte(body), &rows) != nil || len(rows) != 1 || len(rows[0].Variations) != 1 || strings.Contains(body, "storage_key") {
		t.Fatal(body)
	}
	for _, path := range []string{rows[0].URL, rows[0].Variations["thumb"].URL} {
		if !strings.HasPrefix(path, "/get?") || !strings.Contains(path, "attachment="+string(u.Attachment.ID)) {
			t.Fatal(path)
		}
		w := httptest.NewRecorder()
		httpmedia.Handler(httpmedia.Options{Service: s, Actor: o.Actor}).ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 200 || w.Body.Len() == 0 {
			t.Fatal(w.Code)
		}
	}
	r := httptest.NewRequest("POST", base+"/uploads?filename=x.png", strings.NewReader(strings.Repeat("x", 200001)))
	r.Header.Set("X-Media-Errors", "detailed")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 413 || !strings.Contains(w.Body.String(), `"max_bytes":200000`) {
		t.Fatal(w.Code, w.Body)
	}
	client.Origins = nil
	h, _ = httpmedia.NewClientAPI(o, client)
	get("/library", 403, false, false)
	h, _ = httpmedia.NewAPI(o)
	get("/library", 404, false, false)
	if b := get(base+"?foo=1", 400, true, false); strings.TrimSpace(b) != `{"error":"invalid_request"}` {
		t.Fatal(b)
	}
}

func TestClientDetailedFields(t *testing.T) {
	s, _, _ := setup(t, nil, nil)
	o := httpmedia.APIOptions{Service: s, Actor: func(*http.Request) (media.Actor, error) { return actor, nil }, Mutation: func(*http.Request) error { return nil }}
	client := httpmedia.ClientOptions{DownloadPath: "/get", ProxyBodyBytes: 150000, ScannerBytes: 100000}
	h, err := httpmedia.NewClientAPI(o, client)
	if err != nil {
		t.Fatal(err)
	}
	const base = "/owners/website/home/slots/logo"
	for _, tc := range []struct {
		path, body, field string
		code              int
	}{
		{"/uploads", "x", "filename", 400}, {"/uploads?filename=x.png&mode=private", "x", "mode", 400}, {"/uploads?filename=x.png&pin_revision=x", "x", "pin_revision", 400}, {"/uploads?filename=x.png&deduplicate=x", "x", "deduplicate", 400}, {"/uploads?filename=x.png&position=x", "x", "position", 400},
		{"/multipart", `{"ttl_seconds":1}`, "ttl_seconds", 400}, {"/multipart", `{"ttl_seconds":60,"size":100001}`, "size", 400},
		{"/uploads?filename=a.png", strings.Repeat("x", 150001), "body", 413},
	} {
		t.Run(tc.field, func(t *testing.T) {
			w := httptest.NewRecorder()
			r := httptest.NewRequest("POST", base+tc.path, strings.NewReader(tc.body))
			if tc.path == "/multipart" {
				r.Header.Set("Content-Type", "application/json")
			}
			r.Header.Set("X-Media-Errors", "detailed")
			h.ServeHTTP(w, r)
			var out struct {
				Field   string
				Details struct{ Reason string }
			}
			if json.Unmarshal(w.Body.Bytes(), &out) != nil || w.Code != tc.code || out.Field != tc.field || out.Details.Reason == "" {
				t.Fatal(w.Code, w.Body)
			}
		})
	}
}

func TestClientReadConstraints(t *testing.T) {
	s, _, _ := setup(t, nil, nil, func(c *media.Config) { c.StagingDisk = "private" })
	const slot = "/owners/website/home/slots/logo"
	o := httpmedia.APIOptions{Service: s, Actor: func(*http.Request) (media.Actor, error) { return actor, nil }}
	for _, tc := range []struct {
		name                                   string
		proxy, scanner, raw, form, total, part int64
	}{
		{"default", 0, 0, 1 << 20, 1 << 20, 1 << 20, 16 << 20},
		{"proxy", 262144, 0, 262144, 131072, 1 << 20, 262144},
		{"scanner", 0, 131072, 131072, 131072, 131072, 131072},
		{"proxy-tiny", 10240, 0, 10240, 0, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := httpmedia.ClientOptions{DownloadPath: "/bytes", ProxyBodyBytes: tc.proxy, ScannerBytes: tc.scanner}
			h, e := httpmedia.NewClientAPI(o, c)
			if e != nil {
				t.Fatal(e)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest("GET", slot+"/limits", nil))
			var response map[string]json.RawMessage
			if e = json.Unmarshal(w.Body.Bytes(), &response); e != nil {
				t.Fatal(e)
			}
			for key, want := range map[string]int64{"max_raw_bytes": tc.raw, "max_form_file_bytes": tc.form, "max_multipart_bytes": tc.total, "max_part_bytes": tc.part} {
				var got int64
				if json.Unmarshal(response[key], &got) != nil || got != want {
					t.Fatalf("%s = %d, want %d", key, got, want)
				}
			}
		})
	}
	c := httpmedia.ClientOptions{DownloadPath: "/bytes", Origins: func(context.Context, media.Actor) ([]media.OwnerRef, error) { return nil, media.ErrForbidden }}
	h, e := httpmedia.NewClientAPI(o, c)
	if e != nil {
		t.Fatal(e)
	}
	for path, status := range map[string]int{slot + "/limits?x": 400, slot + "/resources?x": 400, slot + "/attachments/x/conversions/y?x": 400, slot + "/attachments/x/conversions/y": 400, "/library": 403, "/owners/website/unknown/slots/logo/resources": 404, "/owners/website/unknown/slots/logo/limits": 404} {
		t.Run(path, func(t *testing.T) {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
			if w.Code != status {
				t.Fatal(w.Code)
			}
		})
	}
}
