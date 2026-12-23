package recovery_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
)

func TestWorkerRetriesMissingLiveSource(t *testing.T) {
	now := time.Now()
	s, pub, _ := setup(t, nil, nil, func(c *media.Config) { c.Clock = func() time.Time { return now } })
	a := uploadLogo(t, s)
	if _, err := s.QueueConversion(ctx, actor, a.ID, "thumb"); err != nil {
		t.Fatal(err)
	}
	original, err := pub.Open(ctx, a.Key)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(original)
	original.Close()
	if err != nil {
		t.Fatal(err)
	}
	if err = pub.Delete(ctx, a.Key); err != nil {
		t.Fatal(err)
	}
	next, err := s.RunNext(ctx, actor)
	if err != nil || next.Job.State != media.JobPending || next.Job.FailureCode != "retryable_failure" {
		t.Fatalf("missing source marked successful: %+v %v", next, err)
	}
	if err = pub.Put(ctx, a.Key, bytes.NewReader(data), int64(len(data)), a.MIME); err != nil {
		t.Fatal(err)
	}
	now = now.Add(3 * time.Second)
	next, err = s.RunNext(ctx, actor)
	if err != nil || next.Job.State != media.JobSucceeded || next.Job.Attempts != 2 {
		t.Fatalf("retry failed: %+v %v", next, err)
	}
}

func TestWorkerObsoleteRevision(t *testing.T) {
	s, _, _ := setup(t, nil, nil)
	a := uploadLogo(t, s)
	if _, err := s.QueueConversion(ctx, actor, a.ID, "thumb"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReplaceSource(ctx, actor, media.ReplaceInput{AssetID: a.ID, ExpectedRevision: a.Revision, Filename: "new.png", Body: picture(t)}); err != nil {
		t.Fatal(err)
	}
	next, err := s.RunNext(ctx, actor)
	if err != nil || next.Job.State != media.JobSucceeded || next.Job.FailureCode != "obsolete" {
		t.Fatalf("obsolete job: %+v %v", next, err)
	}
}

func TestMultipartRejectedCompletionCanBeCorrected(t *testing.T) {
	s, _, _ := setup(t, nil, nil, func(c *media.Config) { c.StagingDisk = "private" })
	session, body, digest := newPDFSession(t, s)
	if _, err := s.PutPart(ctx, actor, session.ID, 1, digest, strings.NewReader(body)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CompleteMultipart(ctx, actor, session.ID, &media.Placement{Position: -1}); !errors.Is(err, media.ErrInvalid) {
		t.Fatalf("invalid placement: %v", err)
	}
	status, err := s.MultipartStatus(ctx, actor, session.ID)
	if err != nil || status.State != media.UploadReceiving {
		t.Fatalf("failed completion locked session: %+v %v", status, err)
	}
	if _, err := s.CompleteMultipart(ctx, actor, session.ID, &media.Placement{}); err != nil {
		t.Fatal(err)
	}
}
func TestMultipartRetryAfterScannerFailure(t *testing.T) {
	unavailable := true
	s, _, _ := setup(t, nil, media.ScannerFunc(func(_ context.Context, r io.Reader) error {
		if unavailable {
			return errors.New("scanner unavailable")
		}
		_, err := io.Copy(io.Discard, r)
		return err
	}), func(c *media.Config) { c.StagingDisk = "private" })
	session, body, digest := newPDFSession(t, s)
	if _, err := s.PutPart(ctx, actor, session.ID, 1, digest, strings.NewReader(body)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CompleteMultipart(ctx, actor, session.ID, nil); err == nil {
		t.Fatal("scanner failure ignored")
	}
	unavailable = false
	if _, err := s.CompleteMultipart(ctx, actor, session.ID, nil); err != nil {
		t.Fatal(err)
	}
}
func TestMultipartReplayCannotReadRelocatedAsset(t *testing.T) {
	s, _, _ := setup(t, nil, nil, func(c *media.Config) { c.StagingDisk = "private" })
	session, body, digest := newPDFSession(t, s)
	if _, err := s.PutPart(ctx, actor, session.ID, 1, digest, strings.NewReader(body)); err != nil {
		t.Fatal(err)
	}
	result, err := s.CompleteMultipart(ctx, actor, session.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Relocate(ctx, actor, media.RelocateInput{AssetID: result.Asset.ID, ExpectedRevision: result.Asset.Revision, Owner: other, Slot: "documents"}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.CompleteMultipart(ctx, actor, session.ID, nil); !errors.Is(err, media.ErrNotFound) {
		t.Fatalf("relocated result exposed: %v", err)
	}
}
func TestMultipartUploadPermissionRevoked(t *testing.T) {
	revoked := false
	auth := media.AuthorizerFunc(func(_ context.Context, _ media.Actor, op media.Action, _ media.Target) error {
		if revoked && op == media.UploadAction {
			return media.ErrForbidden
		}
		return nil
	})
	s, _, _ := setup(t, auth, nil, func(c *media.Config) { c.StagingDisk = "private" })
	session, body, digest := newPDFSession(t, s)
	revoked = true
	if _, err := s.PutPart(ctx, actor, session.ID, 1, digest, strings.NewReader(body)); !errors.Is(err, media.ErrForbidden) {
		t.Fatalf("revoked uploader accepted: %v", err)
	}
}

func TestMalformedStoreReadAndTypedNilUpload(t *testing.T) {
	var missing *bytes.Reader
	s, _, _ := setup(t, nil, nil)
	if _, err := s.Upload(ctx, actor, media.UploadInput{Owner: website, Slot: "logo", Filename: "logo.png", Body: missing}); !errors.Is(err, media.ErrInvalid) {
		t.Fatalf("typed nil reader: %v", err)
	}
	broken, _, _ := setup(t, nil, nil, func(c *media.Config) {
		d := c.Disks["public"]
		d.Store = nilBodyStore{d.Store}
		c.Disks["public"] = d
	})
	if _, err := broken.Upload(ctx, actor, media.UploadInput{Owner: website, Slot: "logo", Filename: "logo.png", Body: picture(t)}); err == nil {
		t.Fatal("nil storage response accepted")
	}
}

type nilBodyStore struct{ media.Store }

func (s nilBodyStore) Open(context.Context, string) (io.ReadCloser, error) { return nil, nil }

func TestAmbiguousPublicationPreservesLiveObject(t *testing.T) {
	var repo *ambiguousRepo
	now := time.Now()
	s, _, _ := setup(t, nil, nil, func(c *media.Config) {
		repo = &ambiguousRepo{Repository: c.Repo}
		c.Repo = repo
		c.Clock = func() time.Time { return now }
		c.StageTTL = time.Second
		c.WorkLease = time.Second
	})
	repo.failOnAsset = true
	if _, err := s.UploadAndAttach(ctx, actor, media.UploadInput{Owner: website, Slot: "logo", Filename: "logo.png", Body: picture(t)}, media.Placement{}); err == nil {
		t.Fatal("expected lost acknowledgement")
	}
	page, err := s.Catalog(ctx, actor, "", 10)
	if err != nil || len(page.Assets) != 1 {
		t.Fatalf("committed asset missing: %+v %v", page, err)
	}
	now = now.Add(2 * time.Second)
	report, err := s.Reconcile(ctx, actor, 10)
	if err != nil || report.Removed != 0 {
		t.Fatalf("live object swept: %+v %v", report, err)
	}
	body, err := s.OpenDownload(ctx, actor, media.DownloadRequest{Owner: website, Slot: "logo", AssetID: page.Assets[0].ID})
	if err != nil {
		t.Fatal(err)
	}
	body.Body.Close()
}

type ambiguousRepo struct {
	media.Repository
	failOnAsset bool
}
type trackingTx struct {
	media.WriteTx
	published bool
}

func (t *trackingTx) InsertAsset(a media.Asset) error {
	t.published = true
	return t.WriteTx.InsertAsset(a)
}
func (r *ambiguousRepo) Update(ctx context.Context, fn func(media.WriteTx) error) error {
	published := false
	err := r.Repository.Update(ctx, func(tx media.WriteTx) error {
		wrapped := &trackingTx{WriteTx: tx}
		err := fn(wrapped)
		published = wrapped.published
		return err
	})
	if err == nil && published && r.failOnAsset {
		r.failOnAsset = false
		return errors.New("synthetic commit acknowledgement lost")
	}
	return err
}

func TestFailedJobInspectionAndManualRetry(t *testing.T) {
	now := time.Now()
	s, pub, _ := setup(t, nil, nil, func(c *media.Config) { c.Clock = func() time.Time { return now } })
	a := uploadLogo(t, s)
	j, err := s.QueueConversion(ctx, actor, a.ID, "thumb")
	if err != nil {
		t.Fatal(err)
	}
	original, err := pub.Open(ctx, a.Key)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(original)
	original.Close()
	if err != nil {
		t.Fatal(err)
	}
	if err = pub.Delete(ctx, a.Key); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < j.MaxAttempts; i++ {
		next, err := s.RunNext(ctx, actor)
		if err != nil || !next.Found {
			t.Fatalf("claim: %+v %v", next, err)
		}
		now = now.Add(time.Hour)
	}
	info, err := s.ReadJob(ctx, actor, j.ID)
	if err != nil || info.State != media.JobFailed || info.FailureCode != "attempts_exhausted" {
		t.Fatalf("job: %+v %v", info, err)
	}
	guest := media.Actor{Type: "user", ID: "guest"}
	if _, err = s.ReadJob(ctx, guest, j.ID); !errors.Is(err, media.ErrForbidden) {
		t.Fatalf("unauthorized inspection %v", err)
	}
	if _, err = s.RetryJob(ctx, guest, j.ID); !errors.Is(err, media.ErrForbidden) {
		t.Fatalf("unauthorized retry %v", err)
	}
	if err = pub.Put(ctx, a.Key, bytes.NewReader(data), int64(len(data)), a.MIME); err != nil {
		t.Fatal(err)
	}
	info, err = s.RetryJob(ctx, actor, j.ID)
	if err != nil || info.State != media.JobPending || info.Attempts != 0 {
		t.Fatalf("retry: %+v %v", info, err)
	}
	if _, err = s.RetryJob(ctx, actor, j.ID); !errors.Is(err, media.ErrConflict) {
		t.Fatalf("retried active job %v", err)
	}
	next, err := s.RunNext(ctx, actor)
	if err != nil || next.Job.State != media.JobSucceeded {
		t.Fatalf("recovered %+v %v", next, err)
	}
}

func TestExpiredWorkerCannotCompleteNewLease(t *testing.T) {
	var millis atomic.Int64
	millis.Store(time.Now().UnixMilli())
	enter, release := make(chan struct{}), make(chan struct{})
	p := &blockingProcessor{Enter: enter, Release: release}
	s, _, _ := setup(t, nil, nil, func(c *media.Config) {
		c.Clock = func() time.Time { return time.UnixMilli(millis.Load()) }
		c.WorkLease = time.Second
		c.Processor = p
	})
	a := uploadLogo(t, s)
	j, err := s.QueueConversion(ctx, actor, a.ID, "thumb")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := s.RunNext(ctx, actor); done <- err }()
	select {
	case <-enter:
	case <-time.After(5 * time.Second):
		t.Fatal("worker never entered processor")
	}
	millis.Add(2000)
	second, err := s.RunNext(ctx, actor)
	close(release)
	if err != nil || second.Job.State != media.JobSucceeded || second.Job.Attempts != 2 {
		t.Fatalf("new worker %+v %v", second, err)
	}
	if err = <-done; !errors.Is(err, media.ErrStale) {
		t.Fatalf("expired worker completed: %v", err)
	}
	info, err := s.ReadJob(ctx, actor, j.ID)
	if err != nil || info.State != media.JobSucceeded || info.Attempts != 2 {
		t.Fatalf("fenced state changed: %+v %v", info, err)
	}
}

func TestMultipartAmbiguousCommitReplay(t *testing.T) {
	var repo *ambiguousRepo
	s, _, _ := setup(t, nil, nil, func(c *media.Config) {
		repo = &ambiguousRepo{Repository: c.Repo}
		c.Repo = repo
		c.StagingDisk = "private"
	})
	session, body, digest := newPDFSession(t, s)
	if _, err := s.PutPart(ctx, actor, session.ID, 1, digest, strings.NewReader(body)); err != nil {
		t.Fatal(err)
	}
	repo.failOnAsset = true
	place := media.Placement{}
	if _, err := s.CompleteMultipart(ctx, actor, session.ID, &place); err == nil {
		t.Fatal("expected ambiguous commit")
	}
	status, err := s.MultipartStatus(ctx, actor, session.ID)
	if err != nil || status.State != media.UploadFinished || !status.Result.Valid() {
		t.Fatalf("committed claim reset: %+v %v", status, err)
	}
	result, err := s.CompleteMultipart(ctx, actor, session.ID, &place)
	if err != nil || result.Asset.ID != status.Result || !result.Attachment.ID.Valid() {
		t.Fatalf("replay %+v %v", result, err)
	}
	download, err := s.OpenDownload(ctx, actor, media.DownloadRequest{Owner: user, Slot: "documents", AttachmentID: result.Attachment.ID})
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(download.Body)
	download.Body.Close()
	if err != nil || string(got) != body {
		t.Fatalf("replayed bytes %q %v", got, err)
	}
}
