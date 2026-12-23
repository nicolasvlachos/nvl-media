package testkit

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/httpmedia"
)

type ResponseAttachment struct {
	ID             media.AttachmentID `json:"id"`
	AssetID        media.AssetID      `json:"asset_id"`
	Position       int                `json:"position"`
	PinnedRevision media.Revision     `json:"pinned_revision"`
	Metadata       map[string]string  `json:"metadata"`
}

func ParseResponse[T any](t *testing.T, w *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		t.Fatalf("invalid response: %s (%v)", w.Body, err)
	}
	return v
}

func FormAPI(t *testing.T, s *media.Service, configure ...func(*httpmedia.APIOptions)) http.Handler {
	t.Helper()
	o := httpmedia.APIOptions{Service: s, Actor: func(*http.Request) (media.Actor, error) { return Actor, nil }, Mutation: func(*http.Request) error { return nil }}
	for _, fn := range configure {
		fn(&o)
	}
	h, err := httpmedia.NewAPI(o)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func ServeRequest(t *testing.T, h http.Handler, r *http.Request, status int) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != status {
		t.Fatalf("%s %s: expected %d; got %d: %s", r.Method, r.URL, status, w.Code, w.Body.String())
	}
	return w
}
