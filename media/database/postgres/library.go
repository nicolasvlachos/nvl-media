package postgres

import (
	"fmt"

	"github.com/nicolasvlachos/nvl-media/media"
)

// Library applies tenant membership and all filters before the page boundary.
// The order expressions are fixed constants. User text is always a parameter.
func (q *query) Library(origins []media.OwnerRef, f media.LibraryFilter, after *media.LibraryPosition) (media.LibraryRows, error) {
	if f.Limit < 1 || f.Limit > 100 {
		return media.LibraryRows{}, media.ErrInvalid
	}
	encoded, e := jsonText(origins)
	if e != nil {
		return media.LibraryRows{}, e
	}
	args := []any{encoded, f.Limit + 1}
	bind := func(v any) string { args = append(args, v); return fmt.Sprintf("$%d", len(args)) }
	const fold = ",'ABCDEFGHIJKLMNOPQRSTUVWXYZ','abcdefghijklmnopqrstuvwxyz') COLLATE \"C\""
	const name = "translate(filename" + fold
	sql := "SELECT " + assetColumns + ` FROM nvl_media_assets a WHERE NOT deleted AND reusable AND visibility='public'
 AND (origin_type,origin_id) IN (SELECT "Type","ID" FROM jsonb_to_recordset($1::jsonb) AS scope("Type" text,"ID" text))`
	if f.Text != "" {
		sql += " AND strpos(" + name + ",translate(" + bind(f.Text) + "::text" + fold + ")>0"
	}
	if f.MIME != "" {
		sql += " AND mime=" + bind(f.MIME)
	}
	if f.Tag != "" {
		sql += " AND presentation->'tags' ? " + bind(f.Tag)
	}
	if f.Unused {
		sql += " AND NOT EXISTS (SELECT 1 FROM nvl_media_attachments u WHERE u.asset_id=a.id)"
	}
	if !f.From.IsZero() {
		sql += " AND created_at >= " + bind(ceilMicrosecond(f.From))
	}
	if !f.Before.IsZero() {
		sql += " AND created_at < " + bind(ceilMicrosecond(f.Before))
	}
	order := "a.id"
	switch f.Order {
	case media.LibraryByName:
		order = name + ",a.id"
		if after != nil {
			sql += " AND (" + name + ",a.id)>(translate(" + bind(after.Filename) + "::text" + fold + "," + bind(after.ID) + "::uuid)"
		}
	case media.LibraryNewest, media.LibraryOldest:
		order = "created_at,a.id"
		op := ">"
		if f.Order == media.LibraryNewest {
			op = "<"
			order = "created_at DESC,a.id"
		}
		if after != nil {
			at := bind(after.CreatedAt)
			sql += " AND (created_at" + op + at + " OR (created_at=" + at + " AND a.id>" + bind(after.ID) + "))"
		}
	default:
		if after != nil {
			sql += " AND a.id>" + bind(after.ID)
		}
	}
	var out media.LibraryRows
	if out.Assets, e = q.assets(sql+" ORDER BY "+order+" LIMIT $2", args...); e != nil || len(out.Assets) == 0 {
		return out, e
	}
	type source struct {
		ID       media.AssetID  `json:"id"`
		Revision media.Revision `json:"revision"`
	}
	var sources []source
	for _, a := range out.Assets[:min(len(out.Assets), f.Limit)] {
		sources = append(sources, source{a.ID, a.Revision})
	}
	if encoded, e = jsonText(sources); e != nil {
		return media.LibraryRows{}, e
	}
	out.Variations, e = q.variations("(asset_id,source_revision) IN (SELECT id,revision FROM jsonb_to_recordset($1::jsonb) AS page(id uuid,revision bigint))", encoded)
	if e != nil {
		return media.LibraryRows{}, e
	}
	return out, nil
}
