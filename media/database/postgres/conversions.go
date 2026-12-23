package postgres

import "github.com/nicolasvlachos/nvl-media/media"

func (q *query) SlotAssets(kind, slot string, after media.AssetID, n int) ([]media.Asset, error) {
	if after == "" {
		after = "00000000-0000-0000-0000-000000000000"
	}
	if !after.Valid() || n < 1 {
		return nil, media.ErrInvalid
	}
	return q.assets("SELECT "+assetColumns+" FROM nvl_media_assets WHERE id>$1 AND NOT deleted AND ($2='' OR origin_type=$2) AND ($3='' OR origin_slot=$3) ORDER BY id LIMIT $4", after, kind, slot, n)
}

func (q *query) SaveRevision(a media.Asset) error {
	body, e := jsonText(a)
	if e != nil {
		return e
	}
	return affected(q.tx.ExecContext(q.ctx, "UPDATE nvl_media_revisions SET snapshot=$3::jsonb WHERE asset_id=$1 AND revision=$2", a.ID, a.Revision, body))
}

func (q *query) DeleteVariation(id media.AssetID, label string, rev media.Revision) error {
	return affected(q.tx.ExecContext(q.ctx, "DELETE FROM nvl_media_variations WHERE asset_id=$1 AND label=$2 AND source_revision=$3", id, label, rev))
}
