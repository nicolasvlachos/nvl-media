// Package scanner provides content scanner adapters.
package scanner

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
)

// ErrInfected distinguishes deliberate content rejection from infrastructure failure.
var ErrInfected = fmt.Errorf("%w: scanner content rejected", media.ErrForbidden)
var ErrUnverified = errors.New("media scanner: unverified response")

// ClamAV uses clamd's INSTREAM protocol. Prefer a local Unix socket; if TCP
// is used, restrict it to a trusted private network. clamd has no TLS/auth.
type ClamAV struct {
	Network, Address string
	Timeout          time.Duration
	MaxBytes         int64
}

var _ media.Scanner = ClamAV{}

// Check exercises INSTREAM with one synthetic byte, including response parsing.
func (c ClamAV) Check(ctx context.Context) error { return c.Scan(ctx, strings.NewReader("x")) }

func (c ClamAV) Scan(ctx context.Context, src io.Reader) error {
	if c.Address == "" || src == nil || (c.Network != "unix" && c.Network != "tcp") {
		return media.ErrInvalid
	}
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	limit := c.MaxBytes
	if limit <= 0 {
		limit = 32 << 20
	}
	work, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	conn, e := (&net.Dialer{}).DialContext(work, c.Network, c.Address)
	if e != nil {
		return e
	}
	defer conn.Close()
	stop := context.AfterFunc(work, func() { conn.Close() })
	defer stop()
	deadline, _ := work.Deadline()
	if e = conn.SetDeadline(deadline); e != nil {
		return e
	}
	w := bufio.NewWriter(conn)
	if _, e = w.WriteString("zINSTREAM\x00"); e != nil {
		return e
	}
	var total int64
	var buf [32 << 10]byte
	for {
		n, err := src.Read(buf[:])
		if n > 0 {
			total += int64(n)
			if total > limit {
				return media.ErrLimit
			}
			if e = binary.Write(w, binary.BigEndian, uint32(n)); e != nil {
				return e
			}
			if _, e = w.Write(buf[:n]); e != nil {
				return e
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrNoProgress
		}
		if e = work.Err(); e != nil {
			return e
		}
	}
	if e = binary.Write(w, binary.BigEndian, uint32(0)); e != nil {
		return e
	}
	if e = w.Flush(); e != nil {
		return e
	}
	reply, e := bufio.NewReader(io.LimitReader(conn, 4096)).ReadString(0)
	if e != nil {
		return fmt.Errorf("%w: %v", ErrUnverified, e)
	}
	reply = strings.TrimSuffix(reply, "\x00")
	if reply == "stream: OK" {
		return nil
	}
	if strings.HasSuffix(reply, " FOUND") {
		return ErrInfected
	}
	return ErrUnverified
}
