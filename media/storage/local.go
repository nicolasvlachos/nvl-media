// Package storage implements storage adapters for NVL Media.
package storage

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"math"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/nicolasvlachos/nvl-media/media"
)

// Local confines file operations to an application-controlled root using
// os.Root. Keep the directory out of untrusted OS users' control.
type Local struct{ root *os.Root }

func NewLocal(dir string) (*Local, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, media.ErrInvalid
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	r, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	return &Local{r}, nil
}
func (l *Local) Close() error { return l.root.Close() }

var _ media.Store = (*Local)(nil)

func keyName(key string) (string, error) {
	if key == "." || !fs.ValidPath(key) || strings.ContainsAny(key, "\\:\x00") {
		return "", media.ErrInvalid
	}
	return filepath.FromSlash(key), nil
}
func (l *Local) Put(ctx context.Context, key string, src io.Reader, n int64, _ string) error {
	name, err := keyName(key)
	if err != nil {
		return err
	}
	if src == nil || n < 0 || n == math.MaxInt64 {
		return media.ErrInvalid
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if err = l.root.MkdirAll(filepath.FromSlash(path.Dir(key)), 0700); err != nil {
		return err
	}
	f, err := l.root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if errors.Is(err, fs.ErrExist) {
		return errors.Join(media.ErrObjectExists, err)
	}
	if err != nil {
		return err
	}
	written, copyErr := io.Copy(f, io.LimitReader(reader{ctx, src}, n+1))
	if copyErr == nil && written != n {
		copyErr = media.ErrConflict
	}
	syncErr := f.Sync()
	closeErr := f.Close()
	if err = errors.Join(copyErr, syncErr, closeErr); err != nil {
		return errors.Join(err, l.root.Remove(name))
	}
	return nil
}
func (l *Local) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	name, err := keyName(key)
	if err != nil {
		return nil, err
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	f, err := l.root.Open(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errors.Join(media.ErrNotFound, err)
	}
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		f.Close()
		if err != nil {
			return nil, err
		}
		return nil, media.ErrInvalid
	}
	return f, nil
}
func (l *Local) Delete(ctx context.Context, key string) error {
	name, err := keyName(key)
	if err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	err = l.root.Remove(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

type reader struct {
	ctx context.Context
	r   io.Reader
}

func (r reader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}

// Check verifies the root handle can still stat its directory. This is a
// non-mutating readiness check, not a disk-capacity or write guarantee.
func (l *Local) Check(ctx context.Context) error {
	if e := ctx.Err(); e != nil {
		return e
	}
	info, e := l.root.Stat(".")
	if e != nil {
		return e
	}
	if !info.IsDir() {
		return media.ErrInvalid
	}
	return nil
}
