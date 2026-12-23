package scanner

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
)

func TestLiveClamAV(t *testing.T) {
	address := os.Getenv("NVL_TEST_CLAMD")
	if address == "" {
		t.Skip("requires disposable clamd")
	}
	scanner := ClamAV{Network: "tcp", Address: address, MaxBytes: 4 << 20, Timeout: 15 * time.Second}
	t.Run("readiness", func(t *testing.T) {
		if err := scanner.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
	})
	marker := "NVL_SCAN_TEST_MARKER"
	for _, tc := range []struct {
		name, body string
		want       error
	}{
		{"small", "%PDF-1.6 clean", nil}, {"limit", strings.Repeat("x", 4<<20), nil}, {"overflow", strings.Repeat("x", 4<<20+1), media.ErrLimit}, {"empty", "", nil},
		{"marker", marker, ErrInfected}, {"cross-chunk", strings.Repeat("q", 32762) + marker, ErrInfected}, {"clean-after", strings.Repeat("r", 65536), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := scanner.Scan(context.Background(), strings.NewReader(tc.body))
			if !errors.Is(e, tc.want) {
				t.Fatalf("got %v want %v", e, tc.want)
			}
		})
	}
}
