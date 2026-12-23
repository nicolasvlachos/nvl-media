package memory

import (
	"cmp"
	"github.com/nicolasvlachos/nvl-media/media"
	"slices"
	"strings"
)

func (r readOnly) Library(origins []media.OwnerRef, f media.LibraryFilter, after *media.LibraryPosition) (media.LibraryRows, error) {
	return r.s.Library(origins, f, after)
}

func (s *state) Library(origins []media.OwnerRef, f media.LibraryFilter, after *media.LibraryPosition) (media.LibraryRows, error) {
	if f.Limit < 1 || f.Limit > 100 {
		return media.LibraryRows{}, media.ErrInvalid
	}
	lower := func(text string) string {
		return strings.Map(func(r rune) rune {
			if r >= 'A' && r <= 'Z' {
				return r + 32
			}
			return r
		}, text)
	}
	less := func(a, b media.Asset) int {
		var n int
		switch f.Order {
		case media.LibraryByName:
			n = cmp.Compare(lower(a.Filename), lower(b.Filename))
		case media.LibraryOldest:
			n = a.CreatedAt.Compare(b.CreatedAt)
		case media.LibraryNewest:
			n = b.CreatedAt.Compare(a.CreatedAt)
		}
		if n == 0 {
			n = cmp.Compare(a.ID, b.ID)
		}
		return n
	}
	var boundary media.Asset
	if after != nil {
		boundary = media.Asset{ID: after.ID, Filename: after.Filename, CreatedAt: after.CreatedAt}
	}
	used := map[media.AssetID]bool{}
	if f.Unused {
		for _, u := range s.attachments {
			used[u.AssetID] = true
		}
	}
	var rows []media.Asset
	q := lower(f.Text)
	for _, a := range s.assets {
		if a.Deleted || a.Visibility != media.Public || !a.Reusable || !slices.Contains(origins, a.Origin) || used[a.ID] ||
			f.MIME != "" && a.MIME != f.MIME || f.Tag != "" && !slices.Contains(a.Presentation.Tags, f.Tag) ||
			q != "" && !strings.Contains(lower(a.Filename), q) || !f.From.IsZero() && a.CreatedAt.Before(f.From) ||
			!f.Before.IsZero() && !a.CreatedAt.Before(f.Before) || after != nil && less(a, boundary) <= 0 {
			continue
		}
		rows = append(rows, a)
	}
	slices.SortFunc(rows, less)
	rows = rows[:min(len(rows), f.Limit+1)]
	out := media.LibraryRows{Assets: rows}
	wanted := map[versionKey]bool{}
	for i := range rows {
		rows[i] = rows[i].Clone()
		if i < f.Limit {
			wanted[versionKey{rows[i].ID, rows[i].Revision}] = true
		}
	}
	for _, v := range s.variations {
		if wanted[versionKey{v.AssetID, v.SourceRevision}] {
			out.Variations = append(out.Variations, v)
		}
	}
	slices.SortFunc(out.Variations, func(a, b media.Variation) int {
		return cmp.Or(cmp.Compare(a.Label, b.Label), cmp.Compare(a.AssetID, b.AssetID))
	})
	return out, nil
}
