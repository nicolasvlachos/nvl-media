package uploads_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/nicolasvlachos/nvl-media/media"
)

// An ordinary retry verifies the stored part. The overlapping retry should
// check the same thing after deciding to keep a different writer's object.
type partStore struct {
	media.Store
	duringPut func() error
	winner    string
	mode      string
}

func (d *partStore) Put(c context.Context, k string, r io.Reader, n int64, m string) error {
	if err := d.Store.Put(c, k, r, n, m); err != nil {
		return err
	}
	if d.duringPut == nil {
		return nil
	}
	f := d.duringPut
	d.duringPut = nil
	return f()
}
func (d *partStore) Open(c context.Context, k string) (io.ReadCloser, error) {
	if k == d.winner {
		switch d.mode {
		case "missing":
			return nil, media.ErrNotFound
		case "short":
			return io.NopCloser(strings.NewReader("%PDF-1.7")), nil
		case "changed":
			return io.NopCloser(strings.NewReader("%PDF-1.7\nchunked documEnt\n")), nil
		}
	}
	return d.Store.Open(c, k)
}

func TestPartWinner(t *testing.T) {
	for _, timing := range []string{"sequential", "overlap"} {
		for _, mode := range []string{"intact", "missing", "short", "changed"} {
			t.Run(timing+"/"+mode, func(t *testing.T) {
				d := &partStore{mode: mode}
				var repo media.Repository
				svc, _, _ := setup(t, nil, nil, func(c *media.Config) {
					repo = c.Repo
					c.StagingDisk = "private"
					disk := c.Disks["private"]
					d.Store = disk.Store
					disk.Store = d
					c.Disks["private"] = disk
				})
				v, body, digest := newPDFSession(t, svc)
				put := func() error { _, e := svc.PutPart(ctx, actor, v.ID, 1, digest, strings.NewReader(body)); return e }
				winner := func() error {
					if err := put(); err != nil {
						return err
					}
					return repo.Read(ctx, func(tx media.ReadTx) error {
						u, e := tx.UploadSession(v.ID)
						if e != nil {
							return e
						}
						if len(u.Parts) != 1 {
							return fmt.Errorf("got %d parts", len(u.Parts))
						}
						d.winner = u.Parts[0].Key
						return nil
					})
				}
				if timing == "overlap" {
					d.duringPut = winner
				} else if e := winner(); e != nil {
					t.Fatal(e)
				}
				replay := put()
				if d.winner == "" {
					t.Fatalf("fixture missing part: %v", replay)
				}
				_, finish := svc.CompleteMultipart(ctx, actor, v.ID, nil)
				t.Logf("part replay=%v, completion=%v", replay, finish)
				if mode == "intact" {
					if replay != nil || finish != nil {
						t.Fatal("valid duplicate failed")
					}
					return
				}
				if finish == nil {
					t.Fatal("published despite unavailable part")
				}
				if !errors.Is(replay, media.ErrNotFound) && !errors.Is(replay, media.ErrConflict) {
					t.Fatalf("expected replay to report unusable part, got %v", replay)
				}
			})
		}
	}
}
