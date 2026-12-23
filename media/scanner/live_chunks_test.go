package scanner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestLiveClamAVChunks(t *testing.T) {
	addr := os.Getenv("NVL_TEST_CLAMD")
	if addr == "" {
		t.Skip("needs disposable clamd")
	}
	scanner := ClamAV{Network: "tcp", Address: addr, MaxBytes: 4 << 20}
	const marker = "NVL_SCAN_TEST_MARKER"
	for _, boundary := range []int{32768, 65536, 1 << 20, 4 << 20} {
		for _, overlap := range []int{0, 1, len(marker) / 2, len(marker) - 1, len(marker)} {
			if boundary == 4<<20 && overlap != len(marker) {
				continue
			}
			t.Run(fmt.Sprintf("edge-%d/prefix-%d", boundary, overlap), func(t *testing.T) {
				prefix := strings.Repeat("x", boundary-overlap)
				if e := scanner.Scan(context.Background(), strings.NewReader(prefix+marker)); !errors.Is(e, ErrInfected) {
					t.Fatalf("marker result %v", e)
				}
				if e := scanner.Scan(context.Background(), strings.NewReader(prefix+strings.Repeat("y", len(marker)))); e != nil {
					t.Fatalf("clean after marker %v", e)
				}
			})
		}
	}
}
