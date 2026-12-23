package media

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/nicolasvlachos/nvl-media/internal/filetype"
)

// Responsive returns one recipe per width, labelled set-width, for use in
// Slot.Conversions. Heights follow the source up to 4096 pixels. A source is
// never enlarged. The smallest width also stores a blurred placeholder.
func Responsive(set string, format ImageFormat, quality int, widths ...int) []Conversion {
	out := make([]Conversion, 0, len(widths))
	for _, w := range widths {
		out = append(out, Conversion{Label: fmt.Sprintf("%s-%d", set, w), Set: set, MaxWidth: w, MaxHeight: 4096, Format: format, Quality: quality, Placeholder: w == slices.Min(widths)})
	}
	return out
}

// SrcSet builds an HTML srcset value from the ready variations of one set,
// narrowest first. It is empty until one is ready. link supplies each URL.
func SrcSet(variations []VariationSummary, set string, link func(VariationSummary) (string, error)) (string, error) {
	var rows []VariationSummary
	for _, v := range variations {
		// A small source gives several recipes the same width.
		if set != "" && v.Set == set && !slices.ContainsFunc(rows, func(r VariationSummary) bool { return r.Width == v.Width }) {
			rows = append(rows, v)
		}
	}
	slices.SortFunc(rows, func(a, b VariationSummary) int { return a.Width - b.Width })
	out := make([]string, 0, len(rows))
	for _, v := range rows {
		u, err := link(v)
		if err != nil {
			return "", err
		}
		if u == "" || strings.ContainsAny(u, " \t\r\n\f") || strings.HasPrefix(u, ",") || strings.HasSuffix(u, ",") {
			return "", ErrInvalid
		}
		out = append(out, fmt.Sprintf("%s %dw", u, v.Width))
	}
	return strings.Join(out, ", "), nil
}

// Placeholder returns the set's tiny JPEG data URI, or "" when none is ready.
func Placeholder(variations []VariationSummary, set string) string {
	for _, v := range variations {
		if set != "" && v.Set == set && v.Placeholder != "" {
			return v.Placeholder
		}
	}
	return ""
}

const maxPlaceholder = 3 << 10

// placeholder shrinks an already rendered variation, which is cheaper than
// decoding the source again.
func (s *Service) placeholder(ctx context.Context, rendered io.Reader, label string) (string, error) {
	var b bytes.Buffer
	_, _, mime, err := s.processor.Convert(ctx, rendered, &boundedConversionWriter{w: &b, remaining: maxPlaceholder}, Conversion{Label: label, MaxWidth: 24, MaxHeight: 24, Format: JPEG, Quality: 40})
	if err != nil {
		return "", fmt.Errorf("placeholder: %w", err)
	}
	if b.Len() == 0 || mime != "image/jpeg" || filetype.DetectMIME(b.Bytes()) != mime {
		return "", ErrConflict
	}
	return "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(b.Bytes()), nil
}

// summarize attaches each variation's set from its revision's own recipes.
func summarize(rows []Variation, source Asset) []VariationSummary {
	out := make([]VariationSummary, 0, len(rows))
	for _, v := range rows {
		if v.AssetID != source.ID || v.SourceRevision != source.Revision {
			continue
		}
		set := ""
		if i := slices.IndexFunc(source.Definitions, func(d Conversion) bool { return d.Label == v.Label }); i >= 0 {
			set = source.Definitions[i].Set
		}
		out = append(out, VariationSummary{v.Label, v.SourceRevision, v.MIME, v.Size, v.Width, v.Height, set, v.Placeholder})
	}
	return out
}
