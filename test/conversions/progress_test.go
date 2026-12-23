package conversions_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/processor"
)

// Simulate losing a final job status write after publication.
// The next worker has conversion rights but cannot reconcile this upload.
func TestQueueProgress(t *testing.T) {
	for _, mode := range []string{"normal", "deferred", "missing-session", "mismatched-session"} {
		t.Run(mode, func(t *testing.T) {
			now := time.Now()
			worker := media.Actor{Type: "system", ID: "conversion"}
			auth := media.AuthorizerFunc(func(_ context.Context, a media.Actor, op media.Action, _ media.Target) error {
				if a == actor || a == worker && (op == media.WorkerAction || op == media.ConvertAction || mode == "normal" && op == media.MultipartAction) {
					return nil
				}
				return media.ErrForbidden
			})
			var repo *lostJobStatus
			var writes countedWrites
			s, _, _ := setup(t, auth, nil, writes.WatchPrivate, func(c *media.Config) {
				repo = &lostJobStatus{Repository: c.Repo, Drop: true}
				c.Repo = repo
				c.Clock = func() time.Time { return now }
				c.WorkLease = time.Second
				c.StagingDisk = "private"
			})
			upload := stageDocument(t, s)
			id, err := s.QueueMultipartCompletion(ctx, actor, upload, media.Placement{})
			if err != nil {
				t.Fatal(err)
			}
			if err = repo.Update(ctx, func(tx media.WriteTx) error {
				j, e := tx.Job(id)
				if e != nil {
					return e
				}
				j.Attempts = j.MaxAttempts - 1
				return tx.SaveJob(j)
			}); err != nil {
				t.Fatal(err)
			}
			if _, err = s.RunNext(ctx, actor); !errors.Is(err, errLostStatus) {
				t.Fatalf("expected failed status update, got %v", err)
			}
			now = now.Add(2 * time.Second)
			a := uploadLogo(t, s)
			j, err := s.QueueConversion(ctx, actor, a.ID, "thumb")
			if err != nil {
				t.Fatal(err)
			}
			before := writes.Puts
			if mode == "missing-session" {
				repo.LookupErr = media.ErrNotFound
			}
			repo.Mismatch = mode == "mismatched-session"
			first, err := s.RunNext(ctx, worker)
			if err != nil || !first.Found || first.Job.ID != id || first.Job.LeaseToken != "" || first.Job.Attempts != first.Job.MaxAttempts {
				t.Fatalf("unexpected recovery result: %+v %v", first, err)
			}
			if mode == "normal" {
				if first.Job.State != media.JobSucceeded {
					t.Fatalf("authorized recovery returned %s", first.Job.State)
				}
			} else if first.Job.State != media.JobPending || first.Job.FailureCode != "recovery_deferred" || !first.Job.RunAt.Equal(now.Add(30*time.Second)) {
				t.Fatalf("unexpected deferred recovery: %+v", first.Job)
			}
			next, err := s.RunNext(ctx, worker)
			if err != nil || !next.Found || next.Job.ID != j.ID || next.Job.State != media.JobSucceeded || next.Job.Attempts != 1 {
				t.Fatalf("unrelated conversion did not run: %+v %v", next, err)
			}
			repo.LookupErr, repo.Mismatch = nil, false
			if r, err := s.RunNext(ctx, actor); err != nil || r.Found {
				t.Fatalf("unexpected claim before recovery due: %+v %v", r, err)
			}
			now = now.Add(30 * time.Second)
			if _, err := s.RunNext(ctx, actor); err != nil {
				t.Fatal(err)
			}
			recovered, err := s.ReadJob(ctx, actor, id)
			if err != nil || recovered.State != media.JobSucceeded || recovered.Attempts != recovered.MaxAttempts || writes.Puts != before {
				t.Fatalf("recovery failed or repeated publication: %+v %v", recovered, err)
			}
		})
	}
}

func TestVariationReadback(t *testing.T) {
	for _, mode := range []string{"intact", "missing", "missing-on-pin", "queued-missing"} {
		t.Run(mode, func(t *testing.T) {
			s, pub, _ := setup(t, nil, nil)
			a := uploadLogo(t, s)
			u, e := s.Attach(ctx, actor, media.AttachInput{Owner: invoice, Slot: "logo", AssetID: a.ID, PinRevision: true})
			if e != nil {
				t.Fatal(e)
			}
			v, e := s.Generate(ctx, actor, a.ID, "thumb", 1)
			if e != nil {
				t.Fatal(e)
			}
			if mode == "missing-on-pin" {
				_, e = s.ReplaceSource(ctx, actor, media.ReplaceInput{AssetID: a.ID, ExpectedRevision: 1, Body: picture(t), Filename: "second.png"})
				if e != nil {
					t.Fatal(e)
				}
			}
			if mode != "intact" {
				if e = pub.Delete(ctx, v.Key); e != nil {
					t.Fatal(e)
				}
			}
			if mode == "queued-missing" {
				job, err := s.QueueConversion(ctx, actor, a.ID, "thumb")
				if err != nil {
					t.Fatal(err)
				}
				result, err := s.RunNext(ctx, actor)
				if err != nil || !result.Found || result.Job.ID != job.ID {
					t.Fatalf("claim %v", err)
				}
				t.Logf("job %s failure code=%q", result.Job.State, result.Job.FailureCode)
				if result.Job.State != media.JobPending || result.Job.FailureCode != "retryable_failure" {
					t.Fatalf("missing object should retry, got %s", result.Job.State)
				}
			} else {
				_, e = s.Generate(ctx, actor, a.ID, "thumb", 1)
				if mode != "intact" && !errors.Is(e, media.ErrNotFound) {
					t.Fatalf("expected missing object, got %v", e)
				}
				if mode == "intact" && e != nil {
					t.Fatal(e)
				}
			}
			d, err := s.OpenDownload(ctx, actor, media.DownloadRequest{Owner: invoice, Slot: "logo", AttachmentID: u.ID, Label: "thumb"})
			if err == nil {
				defer d.Body.Close()
				_, err = io.Copy(io.Discard, d.Body)
			}
			if mode == "intact" && err != nil || mode != "intact" && !errors.Is(err, media.ErrNotFound) {
				t.Fatalf("unexpected variation read result: %v", err)
			}
		})
	}
}

func TestVariationChanged(t *testing.T) {
	for _, mode := range []string{"short", "long", "unreadable"} {
		t.Run(mode, func(t *testing.T) {
			var store readInterceptor
			now := time.Now()
			s, _, _ := setup(t, nil, nil, store.Install("public"), func(c *media.Config) { c.Clock = func() time.Time { return now } })
			a := uploadLogo(t, s)
			v, err := s.Generate(ctx, actor, a.ID, "thumb", 1)
			if err != nil {
				t.Fatal(err)
			}
			unavailable := errors.New("temporarily unavailable")
			store.Read = func(c context.Context, key string) (io.ReadCloser, error) {
				if key != v.Key {
					return store.Store.Open(c, key)
				}
				if mode == "unreadable" {
					return nil, unavailable
				}
				size := v.Size - 1
				if mode == "long" {
					size = v.Size + 1
				}
				return io.NopCloser(bytes.NewReader(make([]byte, size))), nil
			}
			want := media.ErrConflict
			if mode == "unreadable" {
				want = unavailable
			}
			if _, err = s.Generate(ctx, actor, a.ID, "thumb", 1); !errors.Is(err, want) {
				t.Fatalf("got %v, want %v", err, want)
			}
			job, err := s.QueueConversion(ctx, actor, a.ID, "thumb")
			if err != nil {
				t.Fatal(err)
			}
			result, err := s.RunNext(ctx, actor)
			if err != nil || result.Job.ID != job.ID || result.Job.State != media.JobPending {
				t.Fatalf("expected retry, got %+v %v", result, err)
			}
			store.Read = nil
			now = result.Job.RunAt
			result, err = s.RunNext(ctx, actor)
			if err != nil || result.Job.ID != job.ID || result.Job.State != media.JobSucceeded || result.Job.Attempts != 2 {
				t.Fatalf("retry failed: %+v %v", result, err)
			}
			if got, err := s.Generate(ctx, actor, a.ID, "thumb", 1); err != nil || got != v {
				t.Fatalf("retry changed immutable variation: %+v %v", got, err)
			}
		})
	}
}

type conversionBarrier struct {
	processor.Image
	ready   chan struct{}
	release chan struct{}
}

func (p *conversionBarrier) Convert(c context.Context, r io.Reader, w io.Writer, def media.Conversion) (int, int, string, error) {
	select {
	case p.ready <- struct{}{}:
	case <-c.Done():
		return 0, 0, "", c.Err()
	}
	select {
	case <-p.release:
	case <-c.Done():
		return 0, 0, "", c.Err()
	}
	return p.Image.Convert(c, r, w, def)
}
func TestConcurrentVariation(t *testing.T) {
	const workers = 8
	p := &conversionBarrier{ready: make(chan struct{}, workers), release: make(chan struct{})}
	s, _, _ := setup(t, nil, nil, func(c *media.Config) { c.Processor = p })
	a := uploadLogo(t, s)
	c, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	errs := make([]error, workers)
	out := make([]media.Variation, workers)
	for i := range out {
		wg.Add(1)
		go func() { defer wg.Done(); out[i], errs[i] = s.Generate(c, actor, a.ID, "thumb", 1) }()
	}
	for range workers {
		select {
		case <-p.ready:
		case <-c.Done():
			cancel()
			wg.Wait()
			t.Fatal("barrier timeout")
		}
	}
	close(p.release)
	wg.Wait()
	for i, v := range out {
		if errs[i] != nil || v.Key == "" || v.Key != out[0].Key {
			t.Fatalf("worker %d failed or diverged: %v", i, errs[i])
		}
	}
	report, e := s.Reconcile(ctx, actor, 20)
	if e != nil || report.Removed != workers-1 {
		t.Fatalf("cleanup %+v %v", report, e)
	}
	r, m, e := s.Open(ctx, actor, website, "logo", a.ID, "thumb")
	if e != nil {
		t.Fatal(e)
	}
	defer r.Close()
	n, e := io.Copy(io.Discard, r)
	if e != nil || n != out[0].Size || m != "image/png" {
		t.Fatalf("winner read=%d %s %v", n, m, e)
	}
	t.Logf("one readable winner and %d discarded stages", report.Removed)
}

// A second publisher has already staged its own conversion when it discovers
// a winning row. A missing winner must still be reported to that caller.
func TestConcurrentVariationMissingWinner(t *testing.T) {
	p := &conversionBarrier{ready: make(chan struct{}, 2), release: make(chan struct{}, 2)}
	s, pub, _ := setup(t, nil, nil, func(c *media.Config) { c.Processor = p })
	a := uploadLogo(t, s)
	c, cancel := context.WithTimeout(ctx, 10*time.Second)
	var wg sync.WaitGroup
	defer func() { cancel(); wg.Wait() }()
	type result struct {
		v   media.Variation
		err error
	}
	done := make(chan result, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			v, err := s.Generate(c, actor, a.ID, "thumb", 1)
			done <- result{v, err}
		}()
	}
	for range 2 {
		select {
		case <-p.ready:
		case <-c.Done():
			t.Fatal(c.Err())
		}
	}
	p.release <- struct{}{}
	first := <-done
	if first.err != nil {
		t.Fatal(first.err)
	}
	if err := pub.Delete(c, first.v.Key); err != nil {
		t.Fatal(err)
	}
	p.release <- struct{}{}
	if second := <-done; !errors.Is(second.err, media.ErrNotFound) || second.v.Key != "" {
		t.Fatalf("expected missing winner, got %+v", second)
	}
	report, err := s.Reconcile(c, actor, 20)
	if err != nil || report.Removed != 1 {
		t.Fatalf("staged object not reclaimed: %+v %v", report, err)
	}
}
