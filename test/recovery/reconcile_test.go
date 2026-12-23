package recovery_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
)

type unavailableDeletes struct {
	media.Store
	failures int
}

func (s *unavailableDeletes) Delete(c context.Context, key string) error {
	if s.failures > 0 {
		s.failures--
		return errors.New("provider temporarily unavailable")
	}
	return s.Store.Delete(c, key)
}

func TestReconcileOutcomes(t *testing.T) {
	for failures, want := range []string{"ok", "partial", "failed"} {
		t.Run(want, func(t *testing.T) {
			now := time.Now()
			var observed []media.Observation
			svc, _, _ := setup(t, nil, nil, func(c *media.Config) {
				c.StagingDisk = "private"
				c.Clock = func() time.Time { return now }
				c.WorkLease = time.Second
				d := c.Disks["private"]
				d.Store = &unavailableDeletes{d.Store, failures}
				c.Disks["private"] = d
				c.Observe = func(o media.Observation) {
					if o.Operation == "reconcile" {
						observed = append(observed, o)
					}
				}
			})
			data := []byte("%PDF-1.7\n")
			hash := fmt.Sprintf("%x", sha256.Sum256(data))
			for range 2 {
				u, err := svc.BeginMultipart(ctx, actor, media.BeginUpload{Owner: user, Slot: "documents", Filename: "file.pdf", Size: int64(len(data)), PartSize: 65536, SHA256: hash, TTL: time.Minute})
				if err != nil {
					t.Fatal(err)
				}
				if _, err = svc.PutPart(ctx, actor, u.ID, 1, hash, bytes.NewReader(data)); err != nil {
					t.Fatal(err)
				}
				if err = svc.AbortMultipart(ctx, actor, u.ID); err != nil {
					t.Fatal(err)
				}
			}
			report, err := svc.Reconcile(ctx, actor, 10)
			if err != nil || report.Examined != 2 || report.Removed != 2-failures || report.Failed != failures {
				t.Fatal(report, err)
			}
			if len(observed) != 1 || observed[0].Outcome != want || observed[0].Failed != failures || observed[0].Removed != report.Removed || observed[0].Examined != 2 {
				t.Errorf("inaccurate outcome: %+v", observed)
			}
			now = now.Add(2 * time.Second)
			retry, err := svc.Reconcile(ctx, actor, 10)
			if err != nil || retry.Removed != failures || retry.Failed != 0 || len(observed) != 2 || observed[1].Outcome != "ok" {
				t.Fatal(retry, observed, err)
			}
		})
	}
}
