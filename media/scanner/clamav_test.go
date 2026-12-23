package scanner_test

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media/scanner"
)

func TestClamAVProtocol(t *testing.T) {
	for _, tc := range []struct {
		name, reply string
		want        error
	}{
		{"clean", "stream: OK\x00", nil},
		{"infected", "stream: Test-Signature FOUND\x00", scanner.ErrInfected},
		{"error", "stream: INSTREAM size limit exceeded. ERROR\x00", scanner.ErrUnverified},
		{"truncated", "stream: OK", scanner.ErrUnverified},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, e := net.Listen("tcp", "127.0.0.1:0")
			if e != nil {
				t.Fatal(e)
			}
			defer l.Close()
			done := make(chan error, 1)
			go func() {
				conn, e := l.Accept()
				if e != nil {
					done <- e
					return
				}
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
				r := bufio.NewReader(conn)
				cmd, e := r.ReadString(0)
				if e != nil {
					done <- e
					return
				}
				if cmd != "zINSTREAM\x00" {
					done <- errors.New("bad command")
					return
				}
				var b strings.Builder
				for {
					var n uint32
					if e = binary.Read(r, binary.BigEndian, &n); e != nil {
						done <- e
						return
					}
					if n == 0 {
						break
					}
					if n > 32768 {
						done <- errors.New("chunk too large")
						return
					}
					if _, e = io.CopyN(&b, r, int64(n)); e != nil {
						done <- e
						return
					}
				}
				if b.String() != "synthetic file bytes" {
					done <- errors.New("bad bytes")
					return
				}
				_, e = io.WriteString(conn, tc.reply)
				done <- e
			}()
			c := scanner.ClamAV{Network: "tcp", Address: l.Addr().String(), Timeout: 2 * time.Second}
			e = c.Scan(context.Background(), strings.NewReader("synthetic file bytes"))
			if !errors.Is(e, tc.want) {
				t.Fatalf("got %v want %v", e, tc.want)
			}
			if e = <-done; e != nil {
				t.Fatal(e)
			}
		})
	}
}
