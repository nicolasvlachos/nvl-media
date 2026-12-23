package processor

import (
	"context"
	"io"
)

// Check between calls. A blocked reader or writer still needs its own
// cancellation mechanism. Preserve the underlying error when one is returned.
type conversionReader struct {
	ctx context.Context
	src io.Reader
}

func (r conversionReader) Read(b []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.src.Read(b)
}

type conversionWriter struct {
	ctx context.Context
	dst io.Writer
}

func (w conversionWriter) Write(b []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := w.dst.Write(b)
	if err == nil {
		err = w.ctx.Err()
	}
	return n, err
}
