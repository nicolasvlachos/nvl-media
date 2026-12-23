package laravelmedia_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/database/postgres"
	"go.laravel.com/db"
)

func TestNestedRollbackAndWorkerRace(t *testing.T) {
	client, svc, actor, owner := postgresApp(t)
	ctx, cancel := context.WithTimeout(client.Context(), 15*time.Second)
	defer cancel()
	const body = "%PDF-1.7\nreview"
	digest := sha256.Sum256([]byte(body))
	hash := hex.EncodeToString(digest[:])
	v, err := svc.BeginMultipart(ctx, actor, media.BeginUpload{Owner: owner, Slot: "documents", Filename: "file.pdf", Size: int64(len(body)), PartSize: 65536, SHA256: hash, TTL: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = svc.PutPart(ctx, actor, v.ID, 1, hash, strings.NewReader(body)); err != nil {
		t.Fatal(err)
	}
	queue := func(tx context.Context) (media.JobID, error) {
		return svc.QueueMultipartCompletion(tx, actor, v.ID, media.Placement{PinRevision: true})
	}
	rollback := errors.New("discard inner work")
	var rolled media.JobID
	err = db.Transaction(ctx, func(tx context.Context) error {
		e := db.Transaction(tx, func(child context.Context) error {
			var err error
			rolled, err = queue(child)
			if err != nil {
				return err
			}
			return rollback
		})
		if !errors.Is(e, rollback) {
			return fmt.Errorf("unexpected result: %v", e)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = svc.ReadJob(ctx, actor, rolled); !errors.Is(err, media.ErrNotFound) {
		t.Fatalf("inner rollback left a job: %v", err)
	}
	var id media.JobID
	err = db.Transaction(ctx, func(tx context.Context) error {
		var err error
		id, err = queue(tx)
		return err
	})
	if err != nil || !id.Valid() || id == rolled {
		t.Fatalf("reservation replay %v", err)
	}
	const n = 6
	var wg sync.WaitGroup
	results := make([]media.WorkerResult, n)
	errs := make([]error, n)
	for i := range results {
		wg.Add(1)
		go func() { defer wg.Done(); results[i], errs[i] = svc.RunNext(ctx, actor) }()
	}
	wg.Wait()
	won := 0
	for i, r := range results {
		if errs[i] != nil {
			t.Fatal(errs[i])
		}
		if r.Found {
			won++
			if r.Job.ID != id || r.Job.State != media.JobSucceeded {
				t.Fatalf("unexpected result %v", r.Job.State)
			}
		}
	}
	rows, err := svc.ListSlotMedia(ctx, actor, owner, "documents")
	if err != nil || won != 1 || len(rows) != 1 || rows[0].Attachment.PinnedRevision != 1 {
		t.Fatalf("winners=%d rows=%d err=%v", won, len(rows), err)
	}
}

// Characterize lock scope only. No timing target for production is implied.
func TestOwnerReadLockScope(t *testing.T) {
	client, svc, actor, owner := postgresApp(t)
	ctx, cancel := context.WithTimeout(client.Context(), 10*time.Second)
	defer cancel()
	pool := db.From(ctx).Writer().Pool()
	other, err := pool.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	// Reserve an independent connection up front. Observe the actual lock,
	// without guessing whether a sleeping goroutine got scheduled.
	try := func() (bool, error) {
		var got bool
		err := other.QueryRowContext(ctx, "SELECT pg_try_advisory_xact_lock(1558467212, 1)").Scan(&got)
		return got, err
	}
	if free, e := try(); e != nil || !free {
		t.Fatalf("fixture lock busy at start: %v", e)
	}
	err = db.Transaction(ctx, func(tx context.Context) error {
		if _, e := svc.ListSlotMedia(tx, actor, owner, "documents"); e != nil {
			return e
		}
		if free, e := try(); e != nil || free {
			return fmt.Errorf("unexpected lock state after read free=%v err=%v", free, e)
		}
		t.Log("transaction-scoped read holds the database-wide media lock")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if free, e := try(); e != nil || !free {
		t.Fatalf("lock not released: %v", e)
	}
	if err = postgres.New(pool).Update(ctx, func(media.WriteTx) error { return nil }); err != nil {
		t.Fatal(err)
	}
}
