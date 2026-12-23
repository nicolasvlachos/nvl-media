package r2

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
)

// Each run has an independent random prefix, guarded by the shipped controller.
func TestPathStyles(t *testing.T) {
	for _, kind := range []string{"pub", "priv"} {
		t.Run(kind, func(t *testing.T) {
			st, e := newLimited(kind, false)
			if e != nil {
				t.Fatal(safeErr(e))
			}
			alt, e := newLimited(kind, true)
			if e != nil {
				t.Fatal(safeErr(e))
			}
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
			defer cancel()
			names := []string{"A.txt", "a.txt", "name.txt", "name.txt.", "a b.txt", "a+b.txt", "a%20b.txt", "nest/雪🚲.txt"}
			var wanted []string
			for i, s := range names {
				key := st.prefix + "/coexist/" + s
				b := []byte(fmt.Sprintf("synthetic-value-%02d", i))
				t.Run(fmt.Sprintf("put-%02d", i), func(t *testing.T) {
					if err := st.Put(ctx, key, bytes.NewReader(b), int64(len(b)), "text/plain"); err != nil {
						t.Fatal(safeErr(err))
					}
				})
				wanted = append(wanted, key)
			}
			t.Run("list-distinct", func(t *testing.T) {
				keys, e := alt.objects(ctx)
				other := slices.Clone(wanted)
				slices.Sort(other)
				slices.Sort(keys)
				if e != nil || !slices.Equal(keys, other) {
					t.Fatalf("listed %d of %d: %s", len(keys), len(wanted), safeErr(e))
				}
			})
			for i, k := range wanted {
				b := []byte(fmt.Sprintf("synthetic-value-%02d", i))
				t.Run(fmt.Sprintf("read-alt-%02d", i), func(t *testing.T) {
					if err := read(alt, ctx, k, b); err != nil {
						t.Fatal(safeErr(err))
					}
				})
				t.Run(fmt.Sprintf("conflict-alt-%02d", i), func(t *testing.T) {
					err := alt.Put(ctx, k, bytes.NewReader([]byte("other")), 5, "text/plain")
					if !errors.Is(err, media.ErrObjectExists) || read(st, ctx, k, b) != nil {
						t.Fatal(safeErr(err))
					}
				})
				t.Run(fmt.Sprintf("signed-alt-%02d", i), func(t *testing.T) {
					u, err := alt.PresignGet(ctx, k, 30*time.Second)
					if err != nil {
						t.Fatal(safeErr(err))
					}
					code, ok := get(alt, ctx, u, "bytes=-2", b[len(b)-2:], 206)
					if !ok {
						t.Fatalf("suffix response %d", code)
					}
				})
			}
			key := wanted[0]
			raw := []byte("synthetic-value-00")
			for _, span := range []struct {
				name, h string
				want    []byte
				status  int
			}{
				{"first", "bytes=0-0", raw[:1], 206}, {"last", "bytes=17-", raw[17:], 206}, {"end-clamp", "bytes=15-99", raw[15:], 206},
				{"whole", "bytes=0-", raw, 206}, {"past-end", "bytes=18-", nil, 416},
			} {
				t.Run("range-"+span.name, func(t *testing.T) {
					url, err := st.PresignGet(ctx, key, 30*time.Second)
					if err != nil {
						t.Fatal(safeErr(err))
					}
					req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
					if err != nil {
						t.Fatal("request")
					}
					req.Header.Set("Range", span.h)
					res, err := webClient().Do(req)
					if err != nil {
						t.Fatal(safeErr(err))
					}
					defer res.Body.Close()
					b, err := io.ReadAll(io.LimitReader(res.Body, 32768))
					if err != nil || res.StatusCode != span.status {
						t.Fatalf("HTTP %d", res.StatusCode)
					}
					if span.status == 206 && (!bytes.Equal(b, span.want) || res.ContentLength != int64(len(span.want)) || res.Header.Get("Content-Range") == "") {
						t.Fatal("incorrect range response")
					}
					if span.status == 416 && bytes.Contains(b, raw) {
						t.Fatal("unexpected object response")
					}
				})
			}
			for i, k := range wanted {
				t.Run(fmt.Sprintf("delete-alt-%02d", i), func(t *testing.T) {
					if err := alt.Delete(ctx, k); err != nil {
						t.Fatal(safeErr(err))
					}
					r, err := st.Open(ctx, k)
					if r != nil {
						r.Close()
					}
					if !errors.Is(err, media.ErrNotFound) {
						t.Fatal(safeErr(err))
					}
				})
			}
			t.Run("empty", func(t *testing.T) {
				keys, err := st.objects(ctx)
				if err != nil || len(keys) != 0 {
					t.Fatal("nonempty")
				}
			})
		})
	}
}
