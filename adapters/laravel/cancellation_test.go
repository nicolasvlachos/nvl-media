package laravelmedia_test

import (
	"context"
	"errors"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	bridge "github.com/nicolasvlachos/nvl-media/adapters/laravel"
	"github.com/nicolasvlachos/nvl-media/media"
	laravel "go.laravel.com"
	"go.laravel.com/laraveltest"
)

func TestCancelledFactoryWaiter(t *testing.T) {
	target := testHost(t, false)
	var calls atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	o := bridge.Options{Factory: func(c context.Context) (*media.Service, error) {
		if calls.Add(1) == 1 {
			close(started)
		}
		select {
		case <-release:
			return target, nil
		case <-c.Done():
			return nil, c.Err()
		}
	}}
	client := laraveltest.New(t, laravel.Options{Config: laraveltest.Config(), Packages: []laravel.Package{bridge.Configure(o)}})
	base := client.Context()
	first := make(chan error, 1)
	go func() { _, e := bridge.Resolve(base); first <- e }()
	select {
	case <-started:
	case err := <-first:
		t.Fatal(err)
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("factory not started")
	}
	c, cancel := context.WithTimeout(base, 50*time.Millisecond)
	defer cancel()
	waiter := make(chan error, 1)
	go func() { _, e := bridge.Resolve(c); waiter <- e }()
	select {
	case err := <-waiter:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("waiting request: %v", err)
		}
	case <-time.After(time.Second):
		t.Error("expired waiter blocked behind factory")
	}
	close(release)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	if svc, err := bridge.Resolve(base); err != nil || svc != target || calls.Load() != 1 {
		t.Fatal("initialization was disturbed", err, calls.Load())
	}
}

func TestCancelledHTTPInitialization(t *testing.T) {
	for _, path := range []string{"/api/assets", "/file", "/public"} {
		t.Run(path[1:], func(t *testing.T) {
			target := testHost(t, false)
			var calls atomic.Int32
			app, err := laravel.New(laravel.Options{Config: laraveltest.Config(), Packages: []laravel.Package{bridge.Configure(bridge.Options{
				APIBase: "/api", DownloadRoute: "/file", PublicDownloadRoute: "/public",
				Factory: func(context.Context) (*media.Service, error) { calls.Add(1); return target, nil },
			})}})
			if err != nil {
				t.Fatal(err)
			}
			defer app.Close()
			c, cancel := context.WithCancel(t.Context())
			cancel()
			w := httptest.NewRecorder()
			app.ServeHTTP(w, httptest.NewRequestWithContext(c, "GET", path, nil))
			if calls.Load() != 0 || w.Code != 503 {
				t.Fatalf("expired request status %d, factory calls %d", w.Code, calls.Load())
			}
			svc, err := bridge.Resolve(app.Context(t.Context()))
			if err != nil || svc != target || calls.Load() != 1 {
				t.Fatal("failed subsequent lookup", err)
			}
		})
	}
}
