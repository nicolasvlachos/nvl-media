package mediaweb_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nicolasvlachos/nvl-media/media"
	mediaweb "github.com/nicolasvlachos/nvl-media/media/web"
)

func TestManagerBoundary(t *testing.T) {
	o := mediaweb.Options{APIBase: "/media/api", Owner: media.OwnerRef{Type: "team", ID: "one"}, Slot: "gallery"}
	if _, err := mediaweb.Manager(o); err == nil {
		t.Fatal("missing host policy")
	}
	o.Authorize = func(r *http.Request) bool { return r.Header.Get("Admin") == "yes" }
	for _, base := range []string{"//host", "/api/..", "/api/", "/x?y"} {
		bad := o
		bad.APIBase = base
		if _, err := mediaweb.Manager(bad); err == nil {
			t.Error(base)
		}
	}
	h, err := mediaweb.Manager(o)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		path     string
		want     int
		contains string
	}{
		{"/", 200, `data-owner="one"`}, {"/manager.mjs", 200, "listResources"}, {"/manager.css", 200, "@media"}, {"/media.mjs", 200, "searchLibrary"}, {"/transport.mjs", 200, "same-origin"}, {"/view.mjs", 200, "previewURL"}, {"/client.test.mjs", 404, ""}, {"/view.test.mjs", 404, ""}, {"/manager.go", 404, ""}, {"/../", 404, ""},
	} {
		t.Run(test.path, func(t *testing.T) {
			for _, admin := range []bool{false, true} {
				r := httptest.NewRequest("GET", test.path, nil)
				if admin {
					r.Header.Set("Admin", "yes")
				}
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				code := test.want
				if !admin {
					code = 403
				}
				if w.Code != code || admin && !strings.Contains(w.Body.String(), test.contains) || w.Header().Get("Cache-Control") != "private, no-store" {
					t.Fatal(w.Code)
				}
			}
		})
	}
}
