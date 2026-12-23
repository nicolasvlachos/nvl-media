// Package memory supplies a serialized, transactional repository for tests and
// examples. It has no process-crash durability.
package memory

import (
	"context"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
)

type versionKey struct {
	id  media.AssetID
	rev media.Revision
}
type objectKey struct{ disk, key string }
type state struct {
	assets      map[media.AssetID]media.Asset
	attachments map[media.AttachmentID]media.Attachment
	variations  map[string]media.Variation
	versions    map[versionKey]media.Asset
	objects     map[objectKey]media.ObjectRecord
	jobs        map[media.JobID]media.Job
	uploads     map[media.UploadID]media.UploadSession
}

func newState() *state {
	return &state{
		assets: map[media.AssetID]media.Asset{}, attachments: map[media.AttachmentID]media.Attachment{},
		variations: map[string]media.Variation{}, versions: map[versionKey]media.Asset{},
		objects: map[objectKey]media.ObjectRecord{}, jobs: map[media.JobID]media.Job{},
		uploads: map[media.UploadID]media.UploadSession{},
	}
}
func (s *state) clone() *state {
	return &state{assets: maps.Clone(s.assets), attachments: maps.Clone(s.attachments), variations: maps.Clone(s.variations),
		versions: maps.Clone(s.versions), objects: maps.Clone(s.objects), jobs: maps.Clone(s.jobs), uploads: maps.Clone(s.uploads)}
}

type Repository struct {
	mu   sync.RWMutex
	data *state
}

func New() *Repository { return &Repository{data: newState()} }

var _ media.EventTransactions = (*Repository)(nil)

func (r *Repository) Read(ctx context.Context, fn func(media.ReadTx) error) error {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	// The wrapper's dynamic type exposes only read methods.
	return fn(readOnly{r.data})
}
func (r *Repository) Update(ctx context.Context, fn func(media.WriteTx) error) error {
	return r.UpdateWithEvents(ctx, func(_ context.Context, tx media.WriteTx) error { return fn(tx) })
}

// UpdateWithEvents is Update. There is no transaction for the context to carry.
func (r *Repository) UpdateWithEvents(ctx context.Context, fn func(context.Context, media.WriteTx) error) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	next := r.data.clone()
	if err := fn(ctx, next); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	r.data = next
	return nil
}

type readOnly struct{ s *state }

func (r readOnly) Asset(id media.AssetID) (media.Asset, error) { return r.s.Asset(id) }
func (r readOnly) Revision(id media.AssetID, rev media.Revision) (media.Asset, error) {
	return r.s.Revision(id, rev)
}
func (r readOnly) Revisions(id media.AssetID) ([]media.Asset, error) { return r.s.Revisions(id) }
func (r readOnly) Attachment(id media.AttachmentID) (media.Attachment, error) {
	return r.s.Attachment(id)
}
func (r readOnly) OwnerAttachments(o media.OwnerRef) ([]media.Attachment, error) {
	return r.s.OwnerAttachments(o)
}
func (r readOnly) DigestCandidates(d, h string, n int) ([]media.Asset, error) {
	return r.s.DigestCandidates(d, h, n)
}
func (r readOnly) Catalog(a media.AssetID, n int) ([]media.Asset, error) { return r.s.Catalog(a, n) }
func (r readOnly) Usages(id media.AssetID) ([]media.Attachment, error)   { return r.s.Usages(id) }
func (r readOnly) Slot(o media.OwnerRef, name string) ([]media.Attachment, error) {
	return r.s.Slot(o, name)
}
func (r readOnly) SlotSources(o media.OwnerRef, slot string, withMedia bool) (media.SlotSources, error) {
	return r.s.SlotSources(o, slot, withMedia)
}
func (r readOnly) Variations(id media.AssetID) ([]media.Variation, error) { return r.s.Variations(id) }
func (r readOnly) Object(d, k string) (media.ObjectRecord, error)         { return r.s.Object(d, k) }
func (r readOnly) DueObjects(t time.Time, n int) ([]media.ObjectRecord, error) {
	return r.s.DueObjects(t, n)
}
func (r readOnly) Job(id media.JobID) (media.Job, error)           { return r.s.Job(id) }
func (r readOnly) DueJobs(t time.Time, n int) ([]media.Job, error) { return r.s.DueJobs(t, n) }
func (r readOnly) UploadSession(id media.UploadID) (media.UploadSession, error) {
	return r.s.UploadSession(id)
}

func (s *state) Asset(id media.AssetID) (media.Asset, error) {
	a, ok := s.assets[id]
	if !ok {
		return a, media.ErrNotFound
	}
	return a.Clone(), nil
}
func (s *state) Revision(id media.AssetID, rev media.Revision) (media.Asset, error) {
	a, ok := s.versions[versionKey{id, rev}]
	if !ok {
		return a, media.ErrNotFound
	}
	return a.Clone(), nil
}
func (s *state) Revisions(id media.AssetID) ([]media.Asset, error) {
	var out []media.Asset
	for k, a := range s.versions {
		if k.id == id {
			out = append(out, a.Clone())
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Revision < out[j].Revision })
	return out, nil
}
func (s *state) Attachment(id media.AttachmentID) (media.Attachment, error) {
	a, ok := s.attachments[id]
	if !ok {
		return a, media.ErrNotFound
	}
	return a.Clone(), nil
}
func (s *state) attachmentsWhere(match func(media.Attachment) bool) []media.Attachment {
	var out []media.Attachment
	for _, a := range s.attachments {
		if match(a) {
			out = append(out, a.Clone())
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Position == out[j].Position {
			return out[i].ID < out[j].ID
		}
		return out[i].Position < out[j].Position
	})
	return out
}
func (s *state) OwnerAttachments(o media.OwnerRef) ([]media.Attachment, error) {
	return s.attachmentsWhere(func(a media.Attachment) bool { return a.Owner == o }), nil
}
func (s *state) Usages(id media.AssetID) ([]media.Attachment, error) {
	return s.attachmentsWhere(func(a media.Attachment) bool { return a.AssetID == id }), nil
}
func (s *state) Slot(o media.OwnerRef, name string) ([]media.Attachment, error) {
	return s.attachmentsWhere(func(a media.Attachment) bool { return a.Owner == o && a.Slot == name }), nil
}
func (s *state) Variations(id media.AssetID) ([]media.Variation, error) {
	var out []media.Variation
	for _, v := range s.variations {
		if v.AssetID == id {
			out = append(out, v)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].SourceRevision == out[j].SourceRevision {
			return out[i].Label < out[j].Label
		}
		return out[i].SourceRevision < out[j].SourceRevision
	})
	return out, nil
}
func (s *state) assetsWhere(match func(media.Asset) bool, n int) []media.Asset {
	var out []media.Asset
	for _, a := range s.assets {
		if match(a) {
			out = append(out, a.Clone())
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out[:min(n, len(out))]
}
func (s *state) Catalog(after media.AssetID, n int) ([]media.Asset, error) {
	return s.assetsWhere(func(a media.Asset) bool {
		return !a.Deleted && a.Reusable && a.Visibility == media.Public && a.ID > after
	}, n), nil
}
func (s *state) DigestCandidates(d, h string, n int) ([]media.Asset, error) {
	return s.assetsWhere(func(a media.Asset) bool {
		return !a.Deleted && a.Reusable && a.Visibility == media.Public && a.Disk == d && a.SHA256 == h
	}, n), nil
}
func (s *state) InsertAsset(a media.Asset) error {
	if _, ok := s.assets[a.ID]; ok {
		return media.ErrConflict
	}
	s.assets[a.ID] = a.Clone()
	return nil
}
func (s *state) SaveAsset(a media.Asset) error {
	if _, ok := s.assets[a.ID]; !ok {
		return media.ErrNotFound
	}
	s.assets[a.ID] = a.Clone()
	return nil
}
func (s *state) InsertRevision(a media.Asset) error {
	if _, ok := s.versions[versionKey{a.ID, a.Revision}]; ok {
		return media.ErrConflict
	}
	s.versions[versionKey{a.ID, a.Revision}] = a.Clone()
	return nil
}
func (s *state) Tombstone(id media.AssetID) error {
	a, e := s.Asset(id)
	if e != nil {
		return e
	}
	a.Deleted = true
	return s.SaveAsset(a)
}

// Match the composite uniqueness constraint on nvl_media_attachments.
func samePlacement(a, b media.Attachment) bool {
	return a.AssetID == b.AssetID && a.Owner == b.Owner && a.Slot == b.Slot &&
		a.Collection == b.Collection && a.Locale == b.Locale
}

func (s *state) writeAttachment(a media.Attachment) error {
	for id, other := range s.attachments {
		if id != a.ID && samePlacement(a, other) {
			return media.ErrConflict
		}
	}
	s.attachments[a.ID] = a.Clone()
	return nil
}

func (s *state) InsertAttachment(a media.Attachment) error {
	if _, ok := s.attachments[a.ID]; ok {
		return media.ErrConflict
	}
	return s.writeAttachment(a)
}
func (s *state) SaveAttachment(a media.Attachment) error {
	previous, ok := s.attachments[a.ID]
	if !ok {
		return media.ErrNotFound
	}
	// Reordering a slot or updating its metadata keeps the same identity.
	if !samePlacement(previous, a) {
		return s.writeAttachment(a)
	}
	s.attachments[a.ID] = a.Clone()
	return nil
}
func (s *state) DeleteAttachment(id media.AttachmentID) error {
	if _, ok := s.attachments[id]; !ok {
		return media.ErrNotFound
	}
	delete(s.attachments, id)
	return nil
}
func (s *state) InsertVariation(v media.Variation) error {
	for _, x := range s.variations {
		if x.Key == v.Key || x.AssetID == v.AssetID && x.Label == v.Label && x.SourceRevision == v.SourceRevision {
			return media.ErrConflict
		}
	}
	s.variations[v.Key] = v
	return nil
}
func (s *state) Object(d, k string) (media.ObjectRecord, error) {
	v, ok := s.objects[objectKey{d, k}]
	if !ok {
		return v, media.ErrNotFound
	}
	return v, nil
}
func (s *state) DueObjects(t time.Time, n int) ([]media.ObjectRecord, error) {
	var out []media.ObjectRecord
	for _, v := range s.objects {
		if v.WriteConfirmed && (v.State == media.ObjectStaging || v.State == media.ObjectGarbage || v.State == media.ObjectRemoved) && !v.NotBefore.After(t) {
			out = append(out, v)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].NotBefore.Equal(out[j].NotBefore) {
			if out[i].Key == out[j].Key {
				return out[i].Disk < out[j].Disk
			}
			return out[i].Key < out[j].Key
		}
		return out[i].NotBefore.Before(out[j].NotBefore)
	})
	return out[:min(n, len(out))], nil
}
func (s *state) InsertObject(v media.ObjectRecord) error {
	if _, ok := s.objects[objectKey{v.Disk, v.Key}]; ok {
		return media.ErrConflict
	}
	s.objects[objectKey{v.Disk, v.Key}] = v
	return nil
}
func (s *state) SaveObject(v media.ObjectRecord) error {
	if _, ok := s.objects[objectKey{v.Disk, v.Key}]; !ok {
		return media.ErrNotFound
	}
	s.objects[objectKey{v.Disk, v.Key}] = v
	return nil
}
func (s *state) Job(id media.JobID) (media.Job, error) {
	v, ok := s.jobs[id]
	if !ok {
		return v, media.ErrNotFound
	}
	return v, nil
}
func (s *state) DueJobs(t time.Time, n int) ([]media.Job, error) {
	var out []media.Job
	for _, v := range s.jobs {
		if v.State == media.JobPending && !v.RunAt.After(t) || v.State == media.JobRunning && !v.LeaseUntil.After(t) {
			out = append(out, v)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].RunAt.Equal(out[j].RunAt) {
			return out[i].ID < out[j].ID
		}
		return out[i].RunAt.Before(out[j].RunAt)
	})
	return out[:min(n, len(out))], nil
}
func (s *state) HasPendingConversion(id media.AssetID, rev media.Revision, label string) (bool, error) {
	for _, j := range s.jobs {
		if j.Kind == media.GenerateJob && j.AssetID == id && j.Revision == rev && slices.Contains(strings.Split(j.Label, ","), label) && (j.State == media.JobPending || j.State == media.JobRunning) {
			return true, nil
		}
	}
	return false, nil
}
func (s *state) InsertJob(v media.Job) error {
	if _, ok := s.jobs[v.ID]; ok {
		return media.ErrConflict
	}
	s.jobs[v.ID] = v
	return nil
}
func (s *state) SaveJob(v media.Job) error {
	if _, ok := s.jobs[v.ID]; !ok {
		return media.ErrNotFound
	}
	s.jobs[v.ID] = v
	return nil
}
func (s *state) UploadSession(id media.UploadID) (media.UploadSession, error) {
	v, ok := s.uploads[id]
	if !ok {
		return v, media.ErrNotFound
	}
	v.Parts = slices.Clone(v.Parts)
	return v, nil
}
func (s *state) InsertUploadSession(v media.UploadSession) error {
	if _, ok := s.uploads[v.ID]; ok {
		return media.ErrConflict
	}
	v.Parts = slices.Clone(v.Parts)
	s.uploads[v.ID] = v
	return nil
}
func (s *state) SaveUploadSession(v media.UploadSession) error {
	if _, ok := s.uploads[v.ID]; !ok {
		return media.ErrNotFound
	}
	v.Parts = slices.Clone(v.Parts)
	s.uploads[v.ID] = v
	return nil
}
func (r readOnly) DueUploads(t time.Time, n int) ([]media.UploadSession, error) {
	return r.s.DueUploads(t, n)
}
func (s *state) DueUploads(t time.Time, n int) ([]media.UploadSession, error) {
	var out []media.UploadSession
	for _, v := range s.uploads {
		if (v.State == media.UploadReceiving || v.State == media.UploadCompleting && !v.LeaseUntil.After(t)) && !v.ExpiresAt.After(t) {
			v.Parts = slices.Clone(v.Parts)
			out = append(out, v)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ExpiresAt.Equal(out[j].ExpiresAt) {
			return out[i].ID < out[j].ID
		}
		return out[i].ExpiresAt.Before(out[j].ExpiresAt)
	})
	return out[:min(n, len(out))], nil
}

func (s *state) SlotSources(o media.OwnerRef, slot string, withMedia bool) (media.SlotSources, error) {
	var data media.SlotSources
	current := map[media.AssetID]bool{}
	wanted := map[versionKey]bool{}
	for _, u := range s.attachments {
		if u.Owner != o || u.Slot != slot {
			continue
		}
		a, ok := s.assets[u.AssetID]
		if !ok {
			return media.SlotSources{}, media.ErrNotFound
		}
		if !current[a.ID] {
			data.Current = append(data.Current, a.Clone())
			current[a.ID] = true
		}
		if !withMedia {
			continue
		}
		key := versionKey{a.ID, a.Revision}
		if u.PinnedRevision > 0 && u.PinnedRevision != a.Revision {
			key.rev = u.PinnedRevision
			if !wanted[key] {
				v, err := s.Revision(key.id, key.rev)
				if err != nil {
					return media.SlotSources{}, err
				}
				data.Historical = append(data.Historical, v)
			}
		}
		wanted[key] = true
	}
	if !withMedia {
		return data, nil
	}
	for _, v := range s.variations {
		if wanted[versionKey{v.AssetID, v.SourceRevision}] {
			data.Variations = append(data.Variations, v)
		}
	}
	sort.Slice(data.Variations, func(i, j int) bool { return data.Variations[i].Label < data.Variations[j].Label })
	return data, nil
}

func (r readOnly) HasPin(id media.AssetID, rev media.Revision) (bool, error) {
	return r.s.HasPin(id, rev)
}
func (s *state) HasPin(id media.AssetID, rev media.Revision) (bool, error) {
	for _, u := range s.attachments {
		if rev > 0 && u.AssetID == id && u.PinnedRevision == rev {
			return true, nil
		}
	}
	return false, nil
}
