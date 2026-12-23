package memory

import (
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
)

func (r readOnly) UnusedAssets(owner media.OwnerRef, before time.Time, library bool, after media.AssetID, n int) ([]media.Asset, error) {
	return r.s.UnusedAssets(owner, before, library, after, n)
}
func (r readOnly) SupersededAssets(owner media.OwnerRef, before time.Time, after media.AssetID, n int) ([]media.Asset, error) {
	return r.s.SupersededAssets(owner, before, after, n)
}

func (s *state) UnusedAssets(owner media.OwnerRef, before time.Time, library bool, after media.AssetID, n int) ([]media.Asset, error) {
	used := map[media.AssetID]bool{}
	for _, u := range s.attachments {
		used[u.AssetID] = true
	}
	return s.assetsWhere(func(a media.Asset) bool {
		return !a.Deleted && !used[a.ID] && a.ID > after && (library || !a.Reusable) &&
			(owner == media.OwnerRef{} || a.Origin == owner) && a.UpdatedAt.Before(before)
	}, n), nil
}

func (s *state) SupersededAssets(owner media.OwnerRef, before time.Time, after media.AssetID, n int) ([]media.Asset, error) {
	pinned := map[versionKey]bool{}
	for _, u := range s.attachments {
		pinned[versionKey{u.AssetID, u.PinnedRevision}] = true
	}
	live := func(disk, key string) bool {
		o := s.objects[objectKey{disk, key}]
		return o.State == media.ObjectLive && o.WriteConfirmed
	}
	eligible := map[media.AssetID]bool{}
	// Only unpinned revisions with an old enough successor can be retired.
	retired := func(k versionKey) bool {
		next, ok := s.versions[versionKey{k.id, k.rev + 1}]
		return ok && !pinned[k] && k.rev < s.assets[k.id].Revision && next.UpdatedAt.Before(before)
	}
	for k, r := range s.versions {
		if live(r.Disk, r.Key) && retired(k) {
			eligible[k.id] = true
		}
	}
	for _, v := range s.variations {
		k := versionKey{v.AssetID, v.SourceRevision}
		if live(s.versions[k].Disk, v.Key) && retired(k) {
			eligible[k.id] = true
		}
	}
	return s.assetsWhere(func(a media.Asset) bool {
		return !a.Deleted && eligible[a.ID] && a.ID > after && (owner == media.OwnerRef{} || a.Origin == owner)
	}, n), nil
}
