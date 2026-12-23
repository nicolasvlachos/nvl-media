package recovery_test

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
)

func TestQueuedCompletionRechecksWorkerAndUploader(t *testing.T) {
	worker := media.Actor{Type: "system", ID: "worker"}
	allowWorker := false
	allowUser := true
	auth := media.AuthorizerFunc(func(_ context.Context, a media.Actor, op media.Action, tgt media.Target) error {
		switch a {
		case worker:
			if op == media.WorkerAction || op == media.MultipartAction && allowWorker && tgt.Owner == user && tgt.Slot == "documents" {
				return nil
			}
		case actor:
			if op != media.WorkerAction && (op != media.UploadAction || allowUser) {
				return nil
			}
		}
		return media.ErrForbidden
	})
	s, _, _ := setup(t, auth, nil, func(c *media.Config) { c.StagingDisk = "private" })
	v, body, digest := newPDFSession(t, s)
	p := media.Placement{PinRevision: true, Metadata: map[string]string{"category": "contract"}}
	if _, err := s.QueueMultipartCompletion(ctx, actor, v.ID, p); !errors.Is(err, media.ErrConflict) {
		t.Fatalf("queued incomplete upload: %v", err)
	}
	if _, err := s.PutPart(ctx, actor, v.ID, 1, digest, strings.NewReader(body)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.QueueMultipartCompletion(ctx, worker, v.ID, p); !errors.Is(err, media.ErrForbidden) {
		t.Fatalf("wrong uploader: %v", err)
	}
	if _, err := s.QueueMultipartCompletion(ctx, actor, v.ID, media.Placement{Position: -1}); !errors.Is(err, media.ErrInvalid) {
		t.Fatalf("invalid placement: %v", err)
	}
	id, err := s.QueueMultipartCompletion(ctx, actor, v.ID, p)
	if err != nil || !id.Valid() {
		t.Fatalf("enqueue %v", err)
	}
	replay, err := s.QueueMultipartCompletion(ctx, actor, v.ID, p)
	if err != nil || replay != id {
		t.Fatal("enqueue replay created a second job")
	}
	if _, err = s.CompleteMultipart(ctx, actor, v.ID, &p); !errors.Is(err, media.ErrConflict) {
		t.Fatalf("completed reserved upload: %v", err)
	}
	p.Metadata["category"] = "changed"
	if _, err = s.QueueMultipartCompletion(ctx, actor, v.ID, p); !errors.Is(err, media.ErrConflict) {
		t.Fatalf("changed request replaced intent: %v", err)
	}
	check := func(want media.JobState) {
		t.Helper()
		r, e := s.RunNext(ctx, worker)
		if e != nil || !r.Found || r.Job.ID != id || r.Job.State != want {
			t.Fatalf("state %+v %v", r, e)
		}
		rows, e := s.ListSlot(ctx, actor, user, "documents")
		if e != nil || want == media.JobFailed && len(rows) != 0 {
			t.Fatalf("unauthorized publication %+v %v", rows, e)
		}
		if want == media.JobSucceeded && (len(rows) != 1 || rows[0].Metadata["category"] != "contract" || rows[0].PinnedRevision != 1) {
			t.Fatalf("wrong placement %+v", rows)
		}
	}
	check(media.JobFailed)
	if _, err = s.RetryJob(ctx, worker, id); !errors.Is(err, media.ErrForbidden) {
		t.Fatalf("unauthorized worker retry: %v", err)
	}
	allowWorker = true
	if _, err = s.RetryJob(ctx, worker, id); err != nil {
		t.Fatal(err)
	}
	allowUser = false
	check(media.JobFailed)
	allowUser = true
	if _, err = s.RetryJob(ctx, worker, id); err != nil {
		t.Fatal(err)
	}
	check(media.JobSucceeded)
	if r, err := s.RunNext(ctx, worker); err != nil || r.Found {
		t.Fatalf("extra pending job %+v %v", r, err)
	}
}

func TestOutboxRetriesLostPublicationAcknowledgement(t *testing.T) {
	now := time.Now()
	var repo *ambiguousRepo
	s, _, _ := setup(t, nil, nil, func(c *media.Config) {
		repo = &ambiguousRepo{Repository: c.Repo}
		c.Repo = repo
		c.StagingDisk = "private"
		c.Clock = func() time.Time { return now }
	})
	v, body, digest := newPDFSession(t, s)
	if _, e := s.PutPart(ctx, actor, v.ID, 1, digest, strings.NewReader(body)); e != nil {
		t.Fatal(e)
	}
	id, e := s.QueueMultipartCompletion(ctx, actor, v.ID, media.Placement{})
	if e != nil {
		t.Fatal(e)
	}
	repo.failOnAsset = true
	r, e := s.RunNext(ctx, actor)
	if e != nil || r.Job.State != media.JobPending {
		t.Fatalf("lost ack: %+v %v", r, e)
	}
	now = now.Add(time.Minute)
	r, e = s.RunNext(ctx, actor)
	if e != nil || r.Job.State != media.JobSucceeded || r.Job.ID != id {
		t.Fatalf("replay %+v %v", r, e)
	}
	rows, e := s.ListSlot(ctx, actor, user, "documents")
	if e != nil || len(rows) != 1 {
		t.Fatalf("completion published twice: %v %v", rows, e)
	}
}

func TestQueuedCompletionFencesPublicationBeforeSessionLeaseExpires(t *testing.T) {
	now := time.Now()
	worker := media.Actor{Type: "system", ID: "worker"}
	first, scanned := true, 0
	auth := media.AuthorizerFunc(func(_ context.Context, a media.Actor, op media.Action, _ media.Target) error {
		if a == worker && op == media.MultipartAction && first {
			// The worker has claimed the job but has not claimed the session yet.
			first = false
			now = now.Add(500 * time.Millisecond)
		}
		if a == actor || a == worker && (op == media.WorkerAction || op == media.MultipartAction) {
			return nil
		}
		return media.ErrForbidden
	})
	scan := media.ScannerFunc(func(_ context.Context, r io.Reader) error {
		scanned++
		if scanned == 1 {
			now = now.Add(600 * time.Millisecond)
		}
		_, err := io.Copy(io.Discard, r)
		return err
	})
	s, _, _ := setup(t, auth, scan, func(c *media.Config) {
		c.StagingDisk = "private"
		c.Clock = func() time.Time { return now }
		c.WorkLease = time.Second
	})
	v, body, digest := newPDFSession(t, s)
	if _, err := s.PutPart(ctx, actor, v.ID, 1, digest, strings.NewReader(body)); err != nil {
		t.Fatal(err)
	}
	id, err := s.QueueMultipartCompletion(ctx, actor, v.ID, media.Placement{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.RunNext(ctx, worker); !errors.Is(err, media.ErrStale) {
		t.Fatalf("expired worker: %v", err)
	}
	rows, err := s.ListSlot(ctx, actor, user, "documents")
	if err != nil || len(rows) != 0 {
		t.Fatalf("published after job lease expired: %v %v", rows, err)
	}
	r, err := s.RunNext(ctx, worker)
	if err != nil || r.Job.State != media.JobSucceeded || r.Job.Attempts != 2 || scanned != 2 {
		t.Fatalf("reclaim %+v %v scans=%d", r, err, scanned)
	}
	info, err := s.ReadJob(ctx, worker, id)
	if err != nil || info.UploadID != v.ID || info.Kind != media.CompleteUploadJob {
		t.Fatalf("status %+v %v", info, err)
	}
}

func TestQueuedCompletionCannotReviveCancelledSession(t *testing.T) {
	for _, mode := range []string{"aborted", "expired"} {
		t.Run(mode, func(t *testing.T) {
			now := time.Now()
			s, _, _ := setup(t, nil, nil, func(c *media.Config) { c.StagingDisk = "private"; c.Clock = func() time.Time { return now } })
			v, body, digest := newPDFSession(t, s)
			if _, err := s.PutPart(ctx, actor, v.ID, 1, digest, strings.NewReader(body)); err != nil {
				t.Fatal(err)
			}
			id, err := s.QueueMultipartCompletion(ctx, actor, v.ID, media.Placement{})
			if err != nil {
				t.Fatal(err)
			}
			if mode == "expired" {
				now = v.ExpiresAt
			} else if err = s.AbortMultipart(ctx, actor, v.ID); err != nil {
				t.Fatal(err)
			}
			r, err := s.RunNext(ctx, actor)
			if err != nil || r.Job.State != media.JobFailed || r.Job.ID != id {
				t.Fatalf("cancelled job %+v %v", r, err)
			}
			if _, err = s.RetryJob(ctx, actor, id); !errors.Is(err, media.ErrInvalid) {
				t.Fatalf("retry %v", err)
			}
			if _, err = s.QueueMultipartCompletion(ctx, actor, v.ID, media.Placement{}); !errors.Is(err, media.ErrConflict) {
				t.Fatalf("enqueue %v", err)
			}
			rows, err := s.ListSlot(ctx, actor, user, "documents")
			if err != nil || len(rows) != 0 {
				t.Fatal("cancelled upload published")
			}
		})
	}
}
