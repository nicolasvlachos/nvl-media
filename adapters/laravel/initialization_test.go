package laravelmedia_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	bridge "github.com/nicolasvlachos/nvl-media/adapters/laravel"
	"github.com/nicolasvlachos/nvl-media/media"
	laravel "go.laravel.com"
	"go.laravel.com/laraveltest"
)

func TestInitializationRecovery(t *testing.T) {
	for _, kind := range []string{"temporary", "invalid", "nil-service", "invalid-signer"} {
		t.Run(kind, func(t *testing.T) {
			target := testHost(t, false)
			var calls atomic.Int32
			o := bridge.Options{APIBase: "/api", Actor: func(*http.Request) (media.Actor, error) { return media.Actor{Type: "user", ID: "test"}, nil }, Factory: func(context.Context) (*media.Service, error) {
				n := calls.Add(1)
				switch kind {
				case "temporary":
					if n == 1 {
						return nil, errors.New("private upstream detail")
					}
				case "invalid":
					return nil, media.ErrInvalid
				case "nil-service":
					return nil, nil
				}
				return target, nil
			}}
			if kind == "invalid-signer" {
				o.DownloadRoute = "/download"
				o.Signing = &bridge.SigningOptions{Secret: make([]byte, 32), MaximumTTL: time.Minute, Endpoint: "relative"}
			}
			client := laraveltest.New(t, laravel.Options{Config: laraveltest.Config(), Packages: []laravel.Package{bridge.Configure(o)}})
			for range 2 {
				res := client.WithHeader("Accept", "application/json").Get("/api/assets").AssertStatus(503)
				var body map[string]string
				if res.Header.Get("Content-Type") != "application/json; charset=utf-8" || res.Header.Get("Cache-Control") != "private, no-store" || json.Unmarshal([]byte(res.Body), &body) != nil || len(body) != 1 || body["error"] != "media_unavailable" {
					t.Errorf("503 failed JSON error contract")
				}
			}
			if calls.Load() != 1 {
				t.Fatal("retried without backoff")
			}
			if svc, err := bridge.Resolve(client.Context()); svc != nil || err == nil {
				t.Error("exposed partial initialization")
			}
			time.Sleep(1100 * time.Millisecond)
			var wg sync.WaitGroup
			ctx := client.Context()
			for range 24 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					svc, err := bridge.Resolve(ctx)
					if kind == "temporary" {
						if err != nil || svc != target {
							t.Error("did not recover")
						}
					} else if svc != nil || err == nil {
						t.Error("invalid configuration accepted")
					}
				}()
			}
			wg.Wait()
			want := int32(1)
			if kind == "temporary" {
				want = 2
				client.Get("/api/assets").AssertStatus(200)
			}
			if calls.Load() != want {
				t.Fatalf("factory called %d times, want %d", calls.Load(), want)
			}
		})
	}
}
