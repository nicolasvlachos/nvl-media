// Package preflight tests the actual executable and scanner chosen by the operator.
package preflight

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/processor"
	"github.com/nicolasvlachos/nvl-media/media/scanner"
)

func TestWorker(t *testing.T) {
	p := processor.Magick{Executable: os.Getenv("NVL_TEST_MAGICK"), PolicyDir: os.Getenv("NVL_MAGICK_POLICY"), TempDir: t.TempDir()}
	for _, f := range []media.ImageFormat{media.JPEG, media.PNG, media.WebP, media.AVIF} {
		t.Run(string(f), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			if err := p.CheckFormat(ctx, f); err != nil {
				t.Fatalf("%s round trip failed. Check executable, delegates and worker policy", f)
			}
		})
	}
}

func revision(line string) (uint64, error) {
	fields := strings.SplitN(strings.TrimSuffix(line, "\x00"), "/", 3)
	if len(fields) != 3 || !strings.HasPrefix(fields[0], "ClamAV ") || strings.TrimSpace(fields[2]) == "" {
		return 0, fmt.Errorf("no loaded signature database revision")
	}
	n, err := strconv.ParseUint(fields[1], 10, 64)
	if err != nil || n == 0 {
		return 0, fmt.Errorf("invalid signature database revision")
	}
	return n, nil
}

func TestVersionParsing(t *testing.T) {
	for _, tc := range []struct {
		line string
		want uint64
	}{
		{"ClamAV 1.5.0/12345/Mon Dec 21 01:00:00 2026\x00", 12345},
		{"ClamAV 1.5.0\x00", 0}, {"ClamAV 1.5.0/0/unknown\x00", 0}, {"COMMAND UNAVAILABLE\x00", 0},
		{"ClamAV 1.5.0/non-numeric/today\x00", 0}, {"ClamAV 1.5.0/123/\x00", 0},
	} {
		n, err := revision(tc.line)
		if n != tc.want || (err == nil) != (tc.want > 0) {
			t.Fatal("unexpected database revision", n, err)
		}
	}
}

func TestScanner(t *testing.T) {
	minimum, err := strconv.ParseUint(os.Getenv("NVL_MIN_CLAM_DB"), 10, 64)
	if err != nil || minimum == 0 {
		t.Fatal("set NVL_MIN_CLAM_DB to a trusted minimum daily database revision")
	}
	s := scanner.ClamAV{Network: os.Getenv("NVL_CLAM_NETWORK"), Address: os.Getenv("NVL_CLAM_ADDRESS"), Timeout: 10 * time.Second, MaxBytes: 1}
	if (s.Network != "unix" && s.Network != "tcp") || s.Address == "" {
		t.Fatal("set NVL_CLAM_NETWORK and NVL_CLAM_ADDRESS to the worker's trusted clamd")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if err := s.Check(ctx); err != nil {
		t.Fatal("clamd INSTREAM check failed")
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, s.Network, s.Address)
	if err != nil {
		t.Fatal("clamd version connection failed")
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	if conn.SetDeadline(deadline) != nil {
		t.Fatal("could not bound clamd version check")
	}
	if _, err := conn.Write([]byte("zVERSION\x00")); err != nil {
		t.Fatal("clamd VERSION request failed")
	}
	line, err := bufio.NewReaderSize(conn, 512).ReadSlice(0)
	if err != nil {
		t.Fatal("missing or oversized clamd VERSION response")
	}
	loaded, err := revision(string(line))
	if err != nil {
		t.Fatal(err)
	}
	if loaded < minimum {
		t.Fatalf("database revision %d below required %d", loaded, minimum)
	}
	t.Logf("INSTREAM passed with database revision %d", loaded)
}
