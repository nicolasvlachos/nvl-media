package memory

import "github.com/nicolasvlachos/nvl-media/media"

func (r readOnly) SlotAssets(kind, slot string, after media.AssetID, n int) ([]media.Asset, error) {
	return r.s.SlotAssets(kind, slot, after, n)
}

func (s *state) SlotAssets(kind, slot string, after media.AssetID, n int) ([]media.Asset, error) {
	return s.assetsWhere(func(a media.Asset) bool {
		return !a.Deleted && a.ID > after && (kind == "" || a.Origin.Type == kind) && (slot == "" || a.OriginSlot == slot)
	}, n), nil
}

func (s *state) SaveRevision(a media.Asset) error {
	k := versionKey{a.ID, a.Revision}
	if _, ok := s.versions[k]; !ok {
		return media.ErrNotFound
	}
	s.versions[k] = a.Clone()
	return nil
}

func (s *state) DeleteVariation(id media.AssetID, label string, rev media.Revision) error {
	for key, v := range s.variations {
		if v.AssetID == id && v.Label == label && v.SourceRevision == rev {
			delete(s.variations, key)
			return nil
		}
	}
	return media.ErrNotFound
}
