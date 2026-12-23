package scanner

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
)

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }
func TestScannerIOFailures(t *testing.T) {
	for _, c := range []struct {
		name    string
		scanner ClamAV
		body    io.Reader
	}{
		{"no-body", ClamAV{Network: "tcp", Address: "127.0.0.1:1"}, nil},
		{"no-address", ClamAV{Network: "tcp"}, strings.NewReader("x")},
		{"unknown-network", ClamAV{Network: "udp", Address: "127.0.0.1:1"}, strings.NewReader("x")},
	} {
		t.Run(c.name, func(t *testing.T) {
			if e := c.scanner.Scan(context.Background(), c.body); !errors.Is(e, media.ErrInvalid) {
				t.Fatal(e)
			}
		})
	}
	for _, name := range []string{"cancelled", "no-progress", "early-error", "late-error", "limit", "cancel-read"} {
		t.Run(name, func(t *testing.T) {
			l, e := net.Listen("tcp", "127.0.0.1:0")
			if e != nil {
				t.Fatal(e)
			}
			done := make(chan struct{})
			go func() {
				defer close(done)
				c, e := l.Accept()
				if e != nil {
					return
				}
				defer c.Close()
				c.SetDeadline(time.Now().Add(4 * time.Second))
				io.Copy(io.Discard, c)
			}()
			defer func() { l.Close(); <-done }()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var src io.Reader = strings.NewReader("abc")
			want := error(context.Canceled)
			switch name {
			case "cancelled":
				cancel()
			case "no-progress":
				src = readerFunc(func([]byte) (int, error) { return 0, nil })
				want = io.ErrNoProgress
			case "early-error":
				src = readerFunc(func([]byte) (int, error) { return 0, io.ErrUnexpectedEOF })
				want = io.ErrUnexpectedEOF
			case "late-error":
				src = readerFunc(func(p []byte) (int, error) { return copy(p, "a"), io.ErrUnexpectedEOF })
				want = io.ErrUnexpectedEOF
			case "limit":
				want = media.ErrLimit
			case "cancel-read":
				src = readerFunc(func(p []byte) (int, error) { cancel(); return copy(p, "a"), nil })
			}
			c := ClamAV{Network: "tcp", Address: l.Addr().String(), MaxBytes: 2}
			if e := c.Scan(ctx, src); !errors.Is(e, want) {
				t.Fatalf("got %v want %v", e, want)
			}
		})
	}
}
