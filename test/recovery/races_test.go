package recovery_test

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/jpeg"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
)

// A database commit is authoritative even when the last reply is lost.
func TestLastAttemptCommitted(t *testing.T) {
	now := time.Now()
	var repo *ambiguousRepo
	var writes countedWrites
	calls := 0
	scanner := media.ScannerFunc(func(_ context.Context, r io.Reader) error {
		calls++
		if calls <= 4 {
			return errors.New("temporary scanner outage")
		}
		_, err := io.Copy(io.Discard, r)
		return err
	})
	s, _, _ := setup(t, nil, scanner, writes.WatchPrivate, func(c *media.Config) {
		repo = &ambiguousRepo{Repository: c.Repo}
		c.Repo = repo
		c.StagingDisk = "private"
		c.Clock = func() time.Time { return now }
	})
	id := stageDocument(t, s)
	j, err := s.QueueMultipartCompletion(ctx, actor, id, media.Placement{PinRevision: true})
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 5; i++ {
		if i == 5 {
			repo.failOnAsset = true
		}
		got, err := s.RunNext(ctx, actor)
		if err != nil || !got.Found || got.Job.ID != j || got.Job.Attempts != i {
			t.Fatalf("attempt %d: %+v %v", i, got, err)
		}
		if i < 5 && got.Job.State != media.JobPending {
			t.Fatalf("unexpected state %s", got.Job.State)
		}
		now = now.Add(time.Minute)
	}
	status, err := s.MultipartStatus(ctx, actor, id)
	if err != nil || status.State != media.UploadFinished || !status.Result.Valid() {
		t.Fatalf("upload status=%+v err=%v", status, err)
	}
	items, err := s.ListSlot(ctx, actor, user, "documents")
	if err != nil || len(items) != 1 || items[0].AssetID != status.Result {
		t.Fatal("expected exactly one attached result")
	}
	info, err := s.ReadJob(ctx, actor, j)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("session=%s placements=%d job=%s failure=%s attempts=%d", status.State, len(items), info.State, info.FailureCode, info.Attempts)
	if info.State != media.JobSucceeded || info.FailureCode != "" || calls != 5 {
		t.Fatalf("published upload reported as %s after %d scans", info.State, calls)
	}
	if _, err = s.RetryJob(ctx, actor, j); !errors.Is(err, media.ErrConflict) {
		t.Fatal("retried a committed job")
	}
	if next, err := s.RunNext(ctx, actor); err != nil || next.Found {
		t.Fatal("duplicate completion")
	}
	if writes.Puts != 2 {
		t.Fatalf("want one staged part and one published object, got %d writes", writes.Puts)
	}
}

func TestConcurrentOutbox(t *testing.T) {
	s, _, _ := setup(t, nil, nil, func(c *media.Config) { c.StagingDisk = "private" })
	id := stageDocument(t, s)
	const n = 12
	var wg sync.WaitGroup
	ids := make([]media.JobID, n)
	errs := make([]error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ids[i], errs[i] = s.QueueMultipartCompletion(ctx, actor, id, media.Placement{Metadata: map[string]string{"a": "1", "b": "2"}})
		}(i)
	}
	wg.Wait()
	for i := range ids {
		if errs[i] != nil || !ids[i].Valid() || ids[i] != ids[0] {
			t.Fatalf("reservation %d err=%v", i, errs[i])
		}
	}
	results := make([]media.WorkerResult, n)
	for i := range results {
		wg.Add(1)
		go func(i int) { defer wg.Done(); results[i], errs[i] = s.RunNext(ctx, actor) }(i)
	}
	wg.Wait()
	winners := 0
	for i, r := range results {
		if errs[i] != nil {
			t.Fatal(errs[i])
		}
		if r.Found {
			winners++
			if r.Job.ID != ids[0] || r.Job.State != media.JobSucceeded {
				t.Fatal("wrong job")
			}
		}
	}
	rows, err := s.ListSlot(ctx, actor, user, "documents")
	if winners != 1 || err != nil || len(rows) != 1 {
		t.Fatalf("winners=%d placements=%d err=%v", winners, len(rows), err)
	}
}

func TestParallelSourceEdits(t *testing.T) {
	s, _, _ := setup(t, nil, nil)
	a := uploadLogo(t, s)
	if _, err := s.Attach(ctx, actor, media.AttachInput{AssetID: a.ID, Owner: invoice, Slot: "logo", PinRevision: true}); err != nil {
		t.Fatal(err)
	}
	b := picture(t).Bytes()
	const n = 10
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		go func() {
			_, err := s.ReplaceSource(ctx, actor, media.ReplaceInput{AssetID: a.ID, ExpectedRevision: 1, Body: bytes.NewReader(b), Filename: "r2.png"})
			errs <- err
		}()
	}
	ok := 0
	for i := 0; i < n; i++ {
		if err := <-errs; err == nil {
			ok++
		} else if !errors.Is(err, media.ErrStale) {
			t.Fatal(err)
		}
	}
	v, err := s.ListSlotMedia(ctx, actor, invoice, "logo")
	if ok != 1 || err != nil || len(v) != 1 || v[0].Asset.Revision != 1 || v[0].Asset.Filename != "logo.png" {
		t.Fatalf("winners=%d pin=%+v %v", ok, v, err)
	}
}

func TestMetadataDuringReplacement(t *testing.T) {
	started, finish := make(chan struct{}), make(chan struct{})
	calls := 0
	scanner := media.ScannerFunc(func(c context.Context, r io.Reader) error {
		calls++
		if calls == 2 {
			close(started)
			select {
			case <-finish:
			case <-c.Done():
				return c.Err()
			}
		}
		_, err := io.Copy(io.Discard, r)
		return err
	})
	s, _, _ := setup(t, nil, scanner)
	a := uploadLogo(t, s)
	body := picture(t)
	w, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := s.ReplaceSource(w, actor, media.ReplaceInput{AssetID: a.ID, ExpectedRevision: 1, Body: body, Filename: "latest.png"})
		done <- err
	}()
	select {
	case <-started:
	case <-w.Done():
		t.Fatal("scanner never started")
	}
	metadata := map[string]string{"title": "edited during conversion"}
	_, err := s.UpdateMetadata(ctx, actor, a.ID, media.MetadataPatch{Metadata: &metadata})
	close(finish)
	if err != nil {
		t.Fatal(err)
	}
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	current, err := s.ReadAsset(ctx, actor, a.ID)
	if err != nil || current.Revision != 2 || current.Presentation.Metadata["title"] != metadata["title"] {
		t.Fatal("concurrent update lost")
	}
}

func TestLateRetryOfExistingPin(t *testing.T) {
	// Website accepts PNG and JPEG, invoice accepts PNG only. The invoice
	// remains attached to a valid PNG after the dynamic source changes.
	deny := media.Action("")
	auth := media.AuthorizerFunc(func(_ context.Context, a media.Actor, op media.Action, tgt media.Target) error {
		if a != actor || op == deny && tgt.Attachment != nil && tgt.Attachment.PinnedRevision == 1 {
			return media.ErrForbidden
		}
		return nil
	})
	s, _, _ := setup(t, auth, nil, func(c *media.Config) {
		c.Slots["website"][0].MIMEs = []string{"image/png", "image/jpeg"}
	})
	a := uploadLogo(t, s)
	in := media.AttachInput{Owner: invoice, Slot: "logo", AssetID: a.ID, PinRevision: true}
	pin, err := s.Attach(ctx, actor, in)
	if err != nil {
		t.Fatal(err)
	}
	var jpg bytes.Buffer
	if err = jpeg.Encode(&jpg, image.NewRGBA(image.Rect(0, 0, 20, 20)), nil); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ReplaceSource(ctx, actor, media.ReplaceInput{AssetID: a.ID, ExpectedRevision: 1, Filename: "second.jpg", Body: &jpg}); err != nil {
		t.Fatal(err)
	}
	rows, err := s.ListSlotMedia(ctx, actor, invoice, "logo")
	if err != nil || len(rows) != 1 || rows[0].Asset.MIME != "image/png" || rows[0].Asset.Revision != 1 {
		t.Fatal("old pin unreadable")
	}
	for _, method := range []string{"Attach", "ReplaceSingle", "Sync"} {
		t.Run(method, func(t *testing.T) {
			replay := func() (media.Attachment, error) {
				switch method {
				case "Attach":
					return s.Attach(ctx, actor, in)
				case "ReplaceSingle":
					return s.ReplaceSingle(ctx, actor, in)
				default:
					rows, e := s.Sync(ctx, actor, invoice, "logo", []media.AttachInput{in})
					if e != nil {
						return media.Attachment{}, e
					}
					if len(rows) != 1 {
						t.Fatal("expected one pin")
					}
					return rows[0], nil
				}
			}
			deny = ""
			again, e := replay()
			if e != nil || again.ID != pin.ID || again.PinnedRevision != 1 || again.Pin == nil || again.Pin.Filename != "logo.png" {
				t.Errorf("replay changed PNG pin after JPEG replacement: %v", e)
			}
			for _, op := range []media.Action{media.AttachAction, media.ReuseAction} {
				deny = op
				if _, e = replay(); !errors.Is(e, media.ErrForbidden) {
					t.Errorf("revoked %s for this pin returned %v", op, e)
				}
			}
			deny = ""
		})
	}
	in.Collection = "different"
	if _, err = s.ReplaceSingle(ctx, actor, in); !errors.Is(err, media.ErrConflict) {
		t.Fatalf("new placement accepted incompatible JPEG: %v", err)
	}
	rows, err = s.ListSlotMedia(ctx, actor, invoice, "logo")
	if err != nil || len(rows) != 1 || rows[0].Attachment.ID != pin.ID || rows[0].Asset.MIME != "image/png" {
		t.Fatal("original pin lost")
	}
}

func TestFinalLeaseReclaim(t *testing.T) {
	for _, mode := range []string{"published", "unfinished"} {
		t.Run(mode, func(t *testing.T) {
			now := time.Now()
			worker := media.Actor{Type: "system", ID: "processor"}
			allowed := true
			var repo *lostJobStatus
			var writes countedWrites
			auth := media.AuthorizerFunc(func(_ context.Context, a media.Actor, op media.Action, _ media.Target) error {
				if a == actor || a == worker && (op == media.WorkerAction || op == media.MultipartAction && allowed) {
					return nil
				}
				return media.ErrForbidden
			})
			s, _, _ := setup(t, auth, nil, writes.WatchPrivate, func(c *media.Config) {
				repo = &lostJobStatus{Repository: c.Repo, Drop: true}
				c.Repo = repo
				c.Clock = func() time.Time { return now }
				c.WorkLease = time.Second
				c.StagingDisk = "private"
			})
			id := stageDocument(t, s)
			j, err := s.QueueMultipartCompletion(ctx, actor, id, media.Placement{})
			if err != nil {
				t.Fatal(err)
			}
			// Model a final attempt with the same lease and session data as a real claim.
			err = repo.Update(ctx, func(tx media.WriteTx) error {
				job, e := tx.Job(j)
				if e != nil {
					return e
				}
				job.Attempts = job.MaxAttempts - 1
				if mode == "unfinished" {
					job.Attempts++
					job.State = media.JobRunning
					job.LeaseUntil = now.Add(time.Second)
					job.LeaseToken = "expired"
				}
				return tx.SaveJob(job)
			})
			if err != nil {
				t.Fatal(err)
			}
			want := media.JobFailed
			if mode == "published" {
				want = media.JobSucceeded
				if _, err = s.RunNext(ctx, worker); !errors.Is(err, errLostStatus) {
					t.Fatalf("expected lost status, got %v", err)
				}
			}
			now = now.Add(2 * time.Hour)
			if mode == "published" {
				repo.LookupErr = errors.New("session lookup unavailable")
				if _, err = s.RunNext(ctx, worker); !errors.Is(err, repo.LookupErr) {
					t.Fatalf("failed session lookup: %v", err)
				}
				repo.LookupErr = nil
				repo.Mismatch = true
				if _, err = s.RunNext(ctx, worker); !errors.Is(err, media.ErrConflict) {
					t.Fatalf("unrelated session: %v", err)
				}
				repo.Mismatch = false
				allowed = false
				if _, err = s.RunNext(ctx, worker); !errors.Is(err, media.ErrForbidden) {
					t.Errorf("recovery without multipart permission: %v", err)
				}
				allowed = true
			}
			r, err := s.RunNext(ctx, worker)
			if err != nil || !r.Found || r.Job.ID != j || r.Job.State != want || r.Job.Attempts != r.Job.MaxAttempts || r.Job.LeaseToken != "" {
				t.Fatalf("reclaim: %+v %v", r, err)
			}
			if mode == "unfinished" && r.Job.FailureCode != "attempts_exhausted" {
				t.Fatalf("unexpected failure %q", r.Job.FailureCode)
			}
			if mode == "published" && r.Job.FailureCode != "" {
				t.Fatal("failure on completed session")
			}
			if mode == "published" && writes.Puts != 2 || mode == "unfinished" && writes.Puts != 1 {
				t.Fatalf("unexpected writes after reclaim: %d", writes.Puts)
			}
		})
	}
}
