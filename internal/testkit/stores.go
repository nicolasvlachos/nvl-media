package testkit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/processor"
)

type SyntheticBytes struct{}

func (SyntheticBytes) Read(p []byte) (int, error) { clear(p); return len(p), nil }

func SyntheticPDF(n int64) io.Reader {
	const prefix = "%PDF-1.6\n"
	return io.MultiReader(strings.NewReader(prefix), io.LimitReader(SyntheticBytes{}, n-int64(len(prefix))))
}

type Remote struct {
	Name, Body string
	Size       int64
	Err        error
	CloseErr   error
	URLs       []string
	Closed     int
}

type remoteBody struct {
	io.Reader
	r *Remote
}

func (b remoteBody) Close() error { b.r.Closed++; return b.r.CloseErr }

func (r *Remote) Fetch(_ context.Context, url string) (media.RemoteFile, error) {
	r.URLs = append(r.URLs, url)
	if r.Err != nil {
		return media.RemoteFile{}, r.Err
	}
	return media.RemoteFile{Body: remoteBody{strings.NewReader(r.Body), r}, Filename: r.Name, Size: r.Size}, nil
}

type ReadInterceptor struct {
	media.Store
	Read func(context.Context, string) (io.ReadCloser, error)
}

func (s *ReadInterceptor) Open(c context.Context, k string) (io.ReadCloser, error) {
	if s.Read != nil {
		return s.Read(c, k)
	}
	return s.Store.Open(c, k)
}

func (s *ReadInterceptor) Install(name string) func(*media.Config) {
	return func(c *media.Config) {
		d := c.Disks[name]
		s.Store = d.Store
		d.Store = s
		c.Disks[name] = d
	}
}

func StageDocument(t *testing.T, s *media.Service) media.UploadID {
	t.Helper()
	v, body, digest := NewPDFSession(t, s)
	if _, err := s.PutPart(Ctx, Actor, v.ID, 1, digest, strings.NewReader(body)); err != nil {
		t.Fatal(err)
	}
	return v.ID
}

type CountedWrites struct {
	media.Store
	Puts int
}

func (s *CountedWrites) Put(ctx context.Context, key string, body io.Reader, n int64, mime string) error {
	s.Puts++
	return s.Store.Put(ctx, key, body, n, mime)
}

func (s *CountedWrites) WatchPrivate(c *media.Config) {
	d := c.Disks["private"]
	s.Store, d.Store = d.Store, s
	c.Disks["private"] = d
}

// Simulate process loss between a successful publish and recording the job
// outcome. Leave the last running lease in the repository for another worker.
type LostJobStatus struct {
	media.Repository
	Drop      bool
	LookupErr error
	Mismatch  bool
}

type lostStatusTx struct {
	media.WriteTx
	parent *LostJobStatus
}

var ErrLostStatus = errors.New("final job status unavailable")

func (r *LostJobStatus) Update(c context.Context, fn func(media.WriteTx) error) error {
	return r.Repository.Update(c, func(tx media.WriteTx) error { return fn(&lostStatusTx{tx, r}) })
}

func (tx *lostStatusTx) UploadSession(id media.UploadID) (media.UploadSession, error) {
	if tx.parent.LookupErr != nil {
		return media.UploadSession{}, tx.parent.LookupErr
	}
	v, err := tx.WriteTx.UploadSession(id)
	if tx.parent.Mismatch {
		v.CompletionJob = ""
	}
	return v, err
}

func (tx *lostStatusTx) SaveJob(j media.Job) error {
	if tx.parent.Drop && j.State == media.JobSucceeded {
		tx.parent.Drop = false
		return ErrLostStatus
	}
	return tx.WriteTx.SaveJob(j)
}

func NewPDFSession(t *testing.T, s *media.Service) (media.SessionInfo, string, string) {
	t.Helper()
	body := "%PDF-1.7\nchunked document\n"
	hash := sha256.Sum256([]byte(body))
	digest := hex.EncodeToString(hash[:])
	session, err := s.BeginMultipart(Ctx, Actor, media.BeginUpload{Owner: User, Slot: "documents", Filename: "test.pdf", Size: int64(len(body)), PartSize: 64 << 10, SHA256: digest, TTL: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	return session, body, digest
}

type BlockingProcessor struct {
	Enter, Release chan struct{}
	calls          atomic.Int32
}

func (p *BlockingProcessor) Convert(ctx context.Context, r io.Reader, w io.Writer, c media.Conversion) (int, int, string, error) {
	if p.calls.Add(1) == 1 {
		close(p.Enter)
		select {
		case <-p.Release:
		case <-ctx.Done():
			return 0, 0, "", ctx.Err()
		}
	}
	return (processor.Image{}).Convert(ctx, r, w, c)
}

// Simulate an independent committed edit while the new object is staged.
type HookStore struct {
	media.Store
	Hook func() error
}

func (d *HookStore) Put(c context.Context, k string, r io.Reader, n int64, m string) error {
	if err := d.Store.Put(c, k, r, n, m); err != nil {
		return err
	}
	if d.Hook != nil {
		return d.Hook()
	}
	return nil
}

func (d *HookStore) Install(c *media.Config) {
	disk := c.Disks["public"]
	d.Store = disk.Store
	disk.Store = d
	c.Disks["public"] = disk
}

type FinalRead struct{ Err error }

func (r *FinalRead) Read(b []byte) (int, error) {
	if r.Err == nil {
		return 0, io.EOF
	}
	e := r.Err
	r.Err = nil
	return copy(b, "%PDF-1.6\nbody"), e
}
