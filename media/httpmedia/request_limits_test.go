package httpmedia

import (
	"errors"
	"testing"

	"github.com/nicolasvlachos/nvl-media/media"
)

func TestRequestLimits(t *testing.T) {
	for _, tc := range []struct {
		name      string
		options   APIOptions
		raw, form int64
		invalid   bool
	}{
		{"defaults", APIOptions{}, 32 << 20, (32 << 20) + (128 << 10), false},
		{"larger-json", APIOptions{MaxJSONBytes: 1 << 20, MaxUploadBytes: 1024, MaxFormOverheadBytes: 1024}, 1 << 20, 2048, false},
		{"maximum", APIOptions{MaxUploadBytes: 1 << 30, MaxFormOverheadBytes: 1 << 20}, 1 << 30, (1 << 30) + (1 << 20), false},
		{"negative", APIOptions{MaxJSONBytes: -1}, 0, 0, true},
		{"overflow", APIOptions{MaxUploadBytes: 1<<63 - 1}, 0, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, form, err := tc.options.RequestLimits()
			if tc.invalid {
				if !errors.Is(err, media.ErrInvalid) {
					t.Fatal(err)
				}
				return
			}
			if err != nil || raw != tc.raw+1 || form != tc.form+1 {
				t.Fatalf("outer limits %d %d err=%v", raw, form, err)
			}
		})
	}
}
