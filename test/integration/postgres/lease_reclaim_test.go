package integration_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/database/memory"
	"github.com/nicolasvlachos/nvl-media/media/database/postgres"
	"github.com/nicolasvlachos/nvl-media/media/storage"
)

type blockedStore struct {
	media.Store
	once             sync.Once
	entered, release chan struct{}
}

func (s *blockedStore) Open(c context.Context, key string) (io.ReadCloser, error) {
	s.once.Do(func() {
		close(s.entered)
		select {
		case <-s.release:
		case <-c.Done():
		}
	})
	return s.Store.Open(c, key)
}

func TestLeaseReclaim(t *testing.T) {
	for _, name := range []string{"memory", "postgres"} {
		for _, ns := range []int{0, 999} {
			for _, delta := range []int{-1000, -1, 0, 1, 1000} {
				t.Run(fmt.Sprintf("%s/%dns/delta%+d", name, ns, delta), func(t *testing.T) {
					ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
					defer cancel()
					var first media.Repository = memory.New()
					second := first
					if name == "postgres" {
						_, config := isolatedPostgres(t)
						one, two := stdlib.OpenDB(*config), stdlib.OpenDB(*config)
						defer one.Close()
						defer two.Close()
						pg := postgres.New(one)
						must(t, pg.Migrate(ctx))
						first, second = pg, postgres.New(two)
					}
					disk, e := storage.NewLocal(t.TempDir())
					must(t, e)
					defer disk.Close()
					st := &blockedStore{Store: disk, entered: make(chan struct{}), release: make(chan struct{})}
					start := time.Date(2026, 12, 20, 1, 1, 0, ns, time.UTC)
					now := start
					clock := func() time.Time { return now }
					owner := newCrashService(t, first, st, clock)
					competitor := newCrashService(t, second, disk, clock)
					a, e := uploadCrashFixture(competitor, ctx, crashPNG(t))
					must(t, e)
					type answer struct {
						result media.WorkerResult
						err    error
					}
					done := make(chan answer, 1)
					go func() { w, e := owner.RunNext(ctx, crashActor); done <- answer{w, e} }()
					select {
					case <-st.entered:
					case v := <-done:
						t.Fatalf("first worker failed to open: %v", v.err)
					case <-ctx.Done():
						t.Fatal(ctx.Err())
					}
					now = start.Add(5*time.Minute + time.Duration(delta))
					w, e := competitor.RunNext(ctx, crashActor)
					close(st.release)
					v := <-done
					must(t, e)
					if w.Found != (delta >= 0) {
						t.Fatalf("second worker took job=%t, attempt=%d, first worker error=%v, delta=%dns", w.Found, w.Job.Attempts, v.err, delta)
					}
					if !w.Found {
						must(t, v.err)
						if v.result.Job.State != media.JobSucceeded {
							t.Fatal(v.result.Job.State)
						}
					} else if w.Job.State != media.JobSucceeded || !errors.Is(v.err, media.ErrStale) {
						t.Fatalf("second state %s first err %v", w.Job.State, v.err)
					}
					must(t, first.Read(ctx, func(tx media.ReadTx) error {
						rows, e := tx.Variations(a.ID)
						if e == nil && len(rows) != 1 {
							t.Errorf("%d variations", len(rows))
						}
						return e
					}))
				})
			}
		}
	}
}
