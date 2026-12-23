package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
)

// An authenticated request that has already ended must not begin its
// operation, even when its input is malformed or the service is in memory.
func TestExpiredManagementRequests(t *testing.T) {
	raw, e := os.ReadFile("../../docs/laravel-openapi.json")
	if e != nil {
		t.Fatal(e)
	}
	var spec struct {
		Paths map[string]map[string]struct {
			ID string `json:"operationId"`
		}
	}
	if e = json.Unmarshal(raw, &spec); e != nil {
		t.Fatal(e)
	}
	const id = "00000000-0000-4000-8000-000000000001"
	route := strings.NewReplacer(
		"{owner_type}", "website", "{owner_id}", "home", "{slot}", "logo",
		"{number}", "1", "{label}", "thumb", "{attachment}", id, "{asset}", id, "{session}", id,
	)
	seen := map[string]bool{}
	for path, methods := range spec.Paths {
		for method, op := range methods {
			if op.ID == "" || seen[op.ID] {
				t.Fatal("missing or duplicate operation", op.ID)
			}
			seen[op.ID] = true
			for _, mode := range []string{"cancelled", "deadline"} {
				t.Run(op.ID+"/"+mode, func(t *testing.T) {
					entered := false
					s, _, _ := setup(t, nil, nil, func(c *media.Config) { c.Observe = func(media.Observation) { entered = true } })
					h := formAPI(t, s)
					url := route.Replace(path)
					c, cancel := context.WithCancel(t.Context())
					cancel()
					if mode == "deadline" {
						var stop context.CancelFunc
						c, stop = context.WithDeadline(t.Context(), time.Unix(1, 0))
						defer stop()
					}
					body := strings.NewReader("{}")
					r := httptest.NewRequestWithContext(c, strings.ToUpper(method), url, body)
					r.Header.Set("Content-Type", "application/json")
					w := httptest.NewRecorder()
					h.ServeHTTP(w, r)
					var msg map[string]string
					if w.Code != 503 || entered || body.Len() != 2 || json.Unmarshal(w.Body.Bytes(), &msg) != nil || len(msg) != 1 || msg["error"] != "media_unavailable" || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
						t.Fatalf("status %d service=%t remaining=%d", w.Code, entered, body.Len())
					}
				})
			}
		}
	}
	if len(seen) != 21 {
		t.Fatalf("tested %d operations", len(seen))
	}
}
