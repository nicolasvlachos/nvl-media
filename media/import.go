package media

import (
	"context"
	"io"
	"time"

	"github.com/nicolasvlachos/nvl-media/internal/filetype"
)

// RemoteFile is an open download. Filename is a suggestion from the server
// and Size its declared length. Either may be empty.
type RemoteFile struct {
	Body     io.ReadCloser
	Filename string
	Size     int64
}

// Fetcher downloads a user-supplied URL. It must refuse internal addresses.
// Use fetch.New unless the application already has a hardened client.
type Fetcher interface {
	Fetch(ctx context.Context, url string) (RemoteFile, error)
}

// ImportInput adds a file from a URL. Leave Upload.Body empty. Without an
// Upload.Filename the name comes from the server and gets the extension of
// the detected type. A nil Placement stores the file without attaching it.
type ImportInput struct {
	URL       string
	Upload    UploadInput
	Placement *Placement
	// Replace swaps the file of a single-file slot.
	Replace bool
}

// Import downloads a file and stores it like an upload, with the same type,
// size and virus checks. It requires Config.Fetcher, and ImportAction as well
// as UploadAction. Both are checked before any connection is made.
func (s *Service) Import(ctx context.Context, actor Actor, in ImportInput) (UploadResult, error) {
	up := in.Upload
	sl, err := s.owner(ctx, up.Owner, up.Slot)
	if err != nil {
		return UploadResult{}, err
	}
	for _, op := range []Action{UploadAction, ImportAction} {
		if err = s.allow(ctx, actor, op, Target{Owner: up.Owner, Slot: up.Slot}); err != nil {
			return UploadResult{}, err
		}
	}
	if s.fetcher == nil || in.URL == "" || !validText(in.URL, 4096) || !nilDependency(up.Body) || in.Replace && in.Placement == nil {
		return UploadResult{}, ErrInvalid
	}
	start := time.Now()
	f, err := s.fetcher.Fetch(ctx, in.URL)
	s.observe.emit(start, Observation{Operation: "fetch"}, err)
	if err != nil {
		return UploadResult{}, err
	}
	if nilDependency(f.Body) {
		return UploadResult{}, ErrFetch
	}
	if f.Size > sl.MaxBytes {
		_ = f.Body.Close()
		return UploadResult{}, SizeError{sl.MaxBytes}
	}
	up.Body = f.Body
	opts := uploadOptions{replace: in.Replace, source: f.Body}
	if up.Filename == "" {
		opts.rename = true
		if up.Filename = f.Filename; !filetype.ValidFilename(up.Filename) {
			up.Filename = "download"
		}
	}
	a, u, err := s.upload(ctx, actor, up, in.Placement, opts)
	return UploadResult{a, u}, err
}
