package r2

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
)

// Run through the disposable prefix controller. These checks use only
// the keys created in this test and no more than one live object per bucket.
func TestConditionalWrites(t *testing.T) {
	for _, scope := range []string{"pub", "priv"} {
		t.Run(scope, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 6*time.Minute)
			defer cancel()
			first, e := newLimited(scope, false)
			if e != nil {
				t.Fatal(safeErr(e))
			}
			second, e := newLimited(scope, true)
			if e != nil {
				t.Fatal(safeErr(e))
			}
			t.Run("readiness", func(t *testing.T) {
				if e := first.Check(ctx); e != nil {
					t.Fatal(safeErr(e))
				}
			})
			for idx, n := range []int{2, 4095, 4096, 4097, 131071, 131073} {
				if idx%2 == 1 {
					first, second = second, first
				}
				key := first.prefix + fmt.Sprintf("/r8/π-%d+copy.bin", n)
				data := make([]byte, n)
				for i := range data {
					data[i] = byte((i*37 + i/97) % 251)
				}
				t.Run(fmt.Sprintf("size-%d", n), func(t *testing.T) {
					t.Run("create", func(t *testing.T) {
						if e := first.Put(ctx, key, bytes.NewReader(data), int64(n), "application/octet-stream"); e != nil {
							t.Fatal(safeErr(e))
						}
					})
					t.Run("list-other-style", func(t *testing.T) {
						keys, e := second.objects(ctx)
						if e != nil || !slices.Equal(keys, []string{key}) {
							t.Fatalf("listed %d, %s", len(keys), safeErr(e))
						}
					})
					t.Run("read-prefix-and-close", func(t *testing.T) {
						stream, e := second.Open(ctx, key)
						if e != nil {
							t.Fatal(safeErr(e))
						}
						buf := make([]byte, min(n-1, 4096))
						_, e = io.ReadFull(stream, buf)
						if e = errors.Join(e, stream.Close()); e != nil || !bytes.Equal(buf, data[:len(buf)]) {
							t.Fatalf("partial read %s", safeErr(e))
						}
					})
					t.Run("conditional-different-length", func(t *testing.T) {
						e := second.Put(ctx, key, bytes.NewReader([]byte{9}), 1, "application/octet-stream")
						if !errors.Is(e, media.ErrObjectExists) {
							t.Fatal(safeErr(e))
						}
					})
					t.Run("reopen-intact", func(t *testing.T) {
						if e := read(first, ctx, key, data); e != nil {
							t.Fatal(safeErr(e))
						}
					})
					for _, span := range []struct {
						name, rangeHeader string
						from, to          int
					}{
						{"center", fmt.Sprintf("bytes=%d-%d", n/2-1, n/2), n/2 - 1, n/2 + 1},
						{"prefix", fmt.Sprintf("bytes=0-%d", min(4096, n)-1), 0, min(4096, n)},
						{"suffix", fmt.Sprintf("bytes=-%d", min(n, 4096)), n - min(n, 4096), n},
					} {
						t.Run(span.name, func(t *testing.T) {
							u, e := second.PresignGet(ctx, key, 45*time.Second)
							if e != nil {
								t.Fatal(safeErr(e))
							}
							if code, ok := get(second, ctx, u, span.rangeHeader, data[span.from:span.to], 206); !ok {
								t.Fatalf("range response HTTP %d", code)
							}
						})
					}
					t.Run("delete-other-style", func(t *testing.T) {
						if e := second.Delete(ctx, key); e != nil {
							t.Fatal(safeErr(e))
						}
					})
					t.Run("list-after-delete", func(t *testing.T) {
						keys, e := first.objects(ctx)
						if e != nil || len(keys) != 0 {
							t.Fatalf("listed %d, %s", len(keys), safeErr(e))
						}
					})
				})
			}
		})
	}
}
