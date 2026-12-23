package httpapi_test

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
)

// OpenAPI nullable is a property of the specific schema. A nullable map
// can be null, while present values must still be strings or objects.
func TestNestedJSON(t *testing.T) {
	for _, v := range []struct {
		name, route, body string
		status            int
	}{
		{"patch-omitted", "patch", `{}`, 200},
		{"patch-null-metadata", "patch", `{"metadata":null}`, 200},
		{"patch-empty-map", "patch", `{"metadata":{}}`, 200},
		{"patch-text", "patch", `{"metadata":{"source":"print"}}`, 200},
		{"patch-null-value", "patch", `{"metadata":{"source":null}}`, 400},
		{"patch-number-value", "patch", `{"metadata":{"source":2}}`, 400},
		{"patch-language", "patch", `{"translations":{"el":{"title":"Εικόνα"}}}`, 200},
		{"patch-null-language", "patch", `{"translations":{"el":null}}`, 400},
		{"patch-null-title", "patch", `{"translations":{"el":{"title":null}}}`, 400},
		{"patch-unexpected-language-field", "patch", `{"translations":{"el":{"text":"title"}}}`, 400},
		{"patch-null-tag", "patch", `{"tags":[null]}`, 400},
		{"patch-bare", "patch", `null`, 400},
		{"complete-null", "complete", `null`, 400},
		{"complete-omitted", "complete", `{}`, 200},
		{"complete-null-placement", "complete", `{"placement":null}`, 200},
		{"complete-pin", "complete", `{"placement":{"pin_revision":true}}`, 200},
		{"complete-null-pin", "complete", `{"placement":{"pin_revision":null}}`, 400},
		{"complete-null-position", "complete", `{"placement":{"position":null}}`, 400},
		{"complete-null-collection", "complete", `{"placement":{"collection":null}}`, 400},
		{"complete-null-locale", "complete", `{"placement":{"locale":null}}`, 400},
		{"complete-null-metadata", "complete", `{"placement":{"metadata":null}}`, 400},
		{"complete-null-value", "complete", `{"placement":{"metadata":{"print":null}}}`, 400},
		{"complete-unexpected", "complete", `{"placement":{"pin":true}}`, 400},
		{"complete-pin-string", "complete", `{"placement":{"pin_revision":"true"}}`, 400},
	} {
		t.Run(v.name, func(t *testing.T) {
			now := time.Now()
			s, _, _ := setup(t, nil, nil, func(c *media.Config) { c.StagingDisk = "private"; c.Clock = func() time.Time { return now } })
			var id media.UploadID
			var a media.Asset
			var method, path string
			if v.route == "patch" {
				a = uploadLogo(t, s)
				method, path = "PATCH", "/assets/"+string(a.ID)
			} else {
				id = stageDocument(t, s)
				method, path = "POST", "/multipart/"+string(id)+"/complete"
			}
			now = now.Add(time.Minute)
			r := httptest.NewRequest(method, path, strings.NewReader(v.body))
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			formAPI(t, s).ServeHTTP(w, r)
			changed := false
			if v.route == "patch" {
				got, e := s.ReadAsset(ctx, actor, a.ID)
				if e != nil {
					t.Fatal(e)
				}
				changed = !got.UpdatedAt.Equal(a.UpdatedAt)
			} else {
				got, e := s.MultipartStatus(ctx, actor, id)
				if e != nil {
					t.Fatal(e)
				}
				changed = got.State != media.UploadReceiving
				rows, e := s.ListSlot(ctx, actor, user, "documents")
				if e != nil {
					t.Fatal(e)
				}
				if v.status != 200 && len(rows) != 0 {
					t.Errorf("created %d placement(s) for invalid input", len(rows))
				}
			}
			if w.Code != v.status || v.status != 200 && changed {
				t.Fatalf("HTTP %d, want %d, changed=%t", w.Code, v.status, changed)
			}
		})
	}
}

func TestPartHeaders(t *testing.T) {
	for _, mode := range []string{"valid", "absent", "wrong", "repeated", "different-first", "different-last"} {
		t.Run(mode, func(t *testing.T) {
			s, _, _ := setup(t, nil, nil, func(c *media.Config) { c.StagingDisk = "private" })
			v, body, digest := newPDFSession(t, s)
			r := httptest.NewRequest("PUT", "/multipart/"+string(v.ID)+"/parts/1", strings.NewReader(body))
			values := map[string][]string{"valid": {digest}, "absent": {}, "wrong": {"wrong"}, "repeated": {digest, digest}, "different-first": {"wrong", digest}, "different-last": {digest, "wrong"}}
			for _, val := range values[mode] {
				r.Header.Add("X-Content-SHA256", val)
			}
			w := httptest.NewRecorder()
			formAPI(t, s).ServeHTTP(w, r)
			got, e := s.MultipartStatus(ctx, actor, v.ID)
			if e != nil {
				t.Fatal(e)
			}
			if mode == "valid" {
				if w.Code != 200 || len(got.Received) != 1 {
					t.Fatal("valid part failed")
				}
				return
			}
			if w.Code != 400 || len(got.Received) != 0 {
				t.Fatalf("part headers: HTTP %d persisted parts=%v", w.Code, got.Received)
			}
		})
	}
}
