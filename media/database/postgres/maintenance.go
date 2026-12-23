package postgres

import (
	"fmt"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
)

// Both queries share the owner scope, cursor and page order.
func (q *query) maintained(where string, owner media.OwnerRef, before time.Time, after media.AssetID, n int) ([]media.Asset, error) {
	if after == "" {
		after = "00000000-0000-0000-0000-000000000000"
	}
	if !after.Valid() || n < 1 {
		return nil, media.ErrInvalid
	}
	args := []any{after, n, ceilMicrosecond(before)}
	stmt := "SELECT " + assetColumns + " FROM nvl_media_assets a WHERE id>$1 AND NOT deleted AND " + where
	if owner != (media.OwnerRef{}) {
		args = append(args, owner.Type, owner.ID)
		stmt += fmt.Sprintf(" AND origin_type=$%d AND origin_id=$%d", len(args)-1, len(args))
	}
	return q.assets(stmt+" ORDER BY id LIMIT $2", args...)
}

func (q *query) UnusedAssets(owner media.OwnerRef, before time.Time, library bool, after media.AssetID, n int) ([]media.Asset, error) {
	where := "updated_at<$3 AND NOT EXISTS (SELECT 1 FROM nvl_media_attachments u WHERE u.asset_id=a.id)"
	if !library {
		where += " AND NOT reusable"
	}
	return q.maintained(where, owner, before, after, n)
}

// Separate EXISTS branches let PostgreSQL use the journal's primary key for
// both the original and its variations.
const superseded = `revision>1 AND EXISTS (
 SELECT 1 FROM nvl_media_revisions r
 JOIN nvl_media_revisions n ON n.asset_id=r.asset_id AND n.revision=r.revision+1
 WHERE r.asset_id=a.id AND r.revision<a.revision AND (n.snapshot->>'UpdatedAt')::timestamptz<$3
 AND NOT EXISTS (SELECT 1 FROM nvl_media_attachments u WHERE u.asset_id=r.asset_id AND u.pinned_revision=r.revision)
 AND (EXISTS (SELECT 1 FROM nvl_media_objects o
   WHERE o.disk=r.snapshot->>'Disk' AND o.object_key=r.snapshot->>'Key' AND o.state='live' AND o.write_confirmed)
  OR EXISTS (SELECT 1 FROM nvl_media_variations v
   JOIN nvl_media_objects o ON o.disk=r.snapshot->>'Disk' AND o.object_key=v.object_key
   WHERE v.asset_id=r.asset_id AND v.source_revision=r.revision AND o.state='live' AND o.write_confirmed)))`

func (q *query) SupersededAssets(owner media.OwnerRef, before time.Time, after media.AssetID, n int) ([]media.Asset, error) {
	return q.maintained(superseded, owner, before, after, n)
}

// Stored asset times have microsecond precision. Round a bound up so that
// comparing against it gives the same result as the exact instant.
func ceilMicrosecond(t time.Time) time.Time {
	if t.Nanosecond()%1000 != 0 {
		t = t.Truncate(time.Microsecond).Add(time.Microsecond)
	}
	return t
}
