package media

import (
	"context"
	"fmt"
	"io"
	"path"
	"slices"
	"time"
)

func (s *Service) modificationTime(previous time.Time) time.Time {
	now := s.now().Truncate(time.Microsecond)
	if now.Before(previous) {
		return previous
	}
	return now
}

func (s *Service) ReadAsset(ctx context.Context, actor Actor, id AssetID) (Summary, error) {
	var out Summary
	e := s.repo.Read(ctx, func(tx ReadTx) error {
		a, e := tx.Asset(id)
		if e != nil {
			return e
		}
		if a.Deleted {
			return ErrNotFound
		}
		if e = s.allow(ctx, actor, ViewAction, Target{Owner: a.Origin, Slot: a.OriginSlot, Asset: &a}); e != nil {
			return e
		}
		out = summary(a)
		return nil
	})
	return out, e
}

func (s *Service) UpdateMetadata(ctx context.Context, actor Actor, id AssetID, p MetadataPatch) (Summary, error) {
	var out Summary
	e := s.repo.Update(ctx, func(tx WriteTx) error {
		a, e := tx.Asset(id)
		if e != nil {
			return e
		}
		if a.Deleted {
			return ErrNotFound
		}
		if e = s.allow(ctx, actor, MetadataAction, Target{Owner: a.Origin, Slot: a.OriginSlot, Asset: &a}); e != nil {
			return e
		}
		if p.Filename != nil {
			if !s.types.ValidName(*p.Filename, a.MIME) {
				return ErrInvalid
			}
			a.Filename = *p.Filename
		}
		if p.Tags != nil {
			a.Presentation.Tags = *p.Tags
		}
		if p.Metadata != nil {
			a.Presentation.Metadata = *p.Metadata
		}
		if p.Translations != nil {
			a.Presentation.Translations = *p.Translations
		}
		if e = validatePresentation(a.Presentation); e != nil {
			return e
		}
		a.UpdatedAt = s.modificationTime(a.UpdatedAt)
		if e = tx.SaveAsset(a.Clone()); e != nil {
			return e
		}
		out = summary(a)
		return nil
	})
	return out, e
}

type ReplaceInput struct {
	AssetID          AssetID
	ExpectedRevision Revision
	Filename         string
	Body             io.Reader
	SkipConversions  bool
	ExpectedSize     int64
	ExpectedSHA256   string
}

// ReplaceSource publishes a new immutable source revision. Dynamic references
// follow it. Pinned associations keep the old version and its variations.
func (s *Service) ReplaceSource(ctx context.Context, actor Actor, in ReplaceInput) (Asset, error) {
	var prior Asset
	err := s.repo.Read(ctx, func(tx ReadTx) error {
		var e error
		prior, e = tx.Asset(in.AssetID)
		if e != nil {
			return e
		}
		if prior.Deleted {
			return ErrNotFound
		}
		if prior.Revision != in.ExpectedRevision {
			return ErrStale
		}
		return s.allow(ctx, actor, ReplaceAction, Target{Owner: prior.Origin, Slot: prior.OriginSlot, Asset: &prior})
	})
	if err != nil {
		return Asset{}, err
	}
	sl, err := s.owner(ctx, prior.Origin, prior.OriginSlot)
	if err != nil {
		return Asset{}, err
	}
	if !compatibleSlot(prior, sl) {
		return Asset{}, ErrConflict
	}
	p, err := s.prepare(ctx, sl, UploadInput{Owner: prior.Origin, Slot: prior.OriginSlot, Filename: in.Filename, Body: in.Body, ExpectedSize: in.ExpectedSize, ExpectedSHA256: in.ExpectedSHA256}, uploadOptions{})
	if err != nil {
		return Asset{}, err
	}
	defer p.close()
	a := prior.Clone()
	a.Revision++
	a.Filename = p.info.Filename
	a.Size = p.info.Size
	a.MIME = p.info.MIME
	a.SHA256 = p.info.SHA256
	// Keep the revision's conversion definitions deterministic even if slot
	// config changed since its original upload.
	a.Definitions = slices.Clone(sl.Conversions)
	key, err := uuid()
	if err != nil {
		return Asset{}, err
	}
	a.Key = path.Join(path.Dir(prior.Key), key+"."+p.ext)
	if err = s.stageWrite(ctx, a.Disk, a.Key, p.file, a.Size, a.MIME, a.SHA256); err != nil {
		return Asset{}, err
	}
	err = s.updateWithEvents(ctx, func(ctx context.Context, tx WriteTx) error {
		cur, e := tx.Asset(prior.ID)
		if e != nil {
			return e
		}
		if cur.Deleted || cur.Revision != prior.Revision || cur.Key != prior.Key {
			return ErrStale
		}
		if e = s.allow(ctx, actor, ReplaceAction, Target{Owner: cur.Origin, Slot: cur.OriginSlot, Asset: &cur}); e != nil {
			return e
		}
		uses, e := tx.Usages(cur.ID)
		if e != nil {
			return e
		}
		// Only dynamic consumers follow this revision. Build a fresh union
		// without mutating registered slot configuration or enqueueing twice.
		automatic := sl
		if !sl.AutoConvert {
			automatic.Conversions = nil
		}
		for _, u := range uses {
			if u.PinnedRevision > 0 {
				continue
			}
			currentSlot, ok := s.slots[u.Owner.Type][u.Slot]
			if !ok || !compatibleSlot(a, currentSlot) {
				return ErrConflict
			}
			if currentSlot.Accept != nil && (u.Owner != a.Origin || u.Slot != a.OriginSlot) {
				return ErrConflict
			}
			for _, d := range currentSlot.Conversions {
				if !slices.Contains(a.Definitions, d) {
					return ErrConflict
				}
				if !sl.AutoConvert && currentSlot.AutoConvert && !slices.Contains(automatic.Conversions, d) {
					automatic.AutoConvert = true
					automatic.Conversions = append(automatic.Conversions, d)
				}
			}
		}
		a.Presentation = cur.Presentation.Clone()
		a.UpdatedAt = s.modificationTime(cur.UpdatedAt)
		if e = s.publishObject(tx, a.Disk, a.Key); e != nil {
			return e
		}
		if e = tx.SaveAsset(a); e != nil {
			return e
		}
		if e = tx.InsertRevision(a); e != nil {
			return e
		}
		if e = s.enqueueConversions(tx, a, automatic, in.SkipConversions); e != nil {
			return e
		}
		return s.beforeCommitTx(ctx, assetEvent(EventReplaced, actor, a, ""))
	})
	if err != nil {
		return Asset{}, fmt.Errorf("replace source: %w", err)
	}
	s.emit(ctx, assetEvent(EventReplaced, actor, a, ""))
	return a.Clone(), nil
}

// Copy re-ingests authorized bytes through the destination slot rules. It is
// the safe way to move from reusable public assets to a private exclusive slot.
func (s *Service) Copy(ctx context.Context, actor Actor, source DownloadRequest, destination UploadInput, placement *Placement) (UploadResult, error) {
	resolved, e := s.resolveDownload(ctx, &actor, source)
	if e != nil {
		return UploadResult{}, e
	}
	sl, e := s.owner(ctx, destination.Owner, destination.Slot)
	if e != nil {
		return UploadResult{}, e
	}
	if resolved.version.Visibility == Private && sl.Visibility == Public {
		if e = s.allow(ctx, actor, PublishAction, Target{Owner: destination.Owner, Slot: destination.Slot, Asset: &resolved.current, Attachment: resolved.attachment}); e != nil {
			return UploadResult{}, e
		}
	}
	// Bind ingestion to the selected original or derivative, including pins.
	if destination.ExpectedSize < 0 || destination.ExpectedSHA256 != "" && !validDigest(destination.ExpectedSHA256) {
		return UploadResult{}, ErrInvalid
	}
	if destination.ExpectedSize != 0 && destination.ExpectedSize != resolved.size {
		return UploadResult{}, ErrConflict
	}
	destination.ExpectedSize = resolved.size
	digest := resolved.version.SHA256
	if source.Label != "" {
		e = s.repo.Read(ctx, func(tx ReadTx) error {
			var err error
			digest, err = variationDigest(tx, resolved.version.Disk, resolved.key)
			return err
		})
		if e != nil {
			return UploadResult{}, e
		}
	}
	if digest != "" {
		if destination.ExpectedSHA256 != "" && destination.ExpectedSHA256 != digest {
			return UploadResult{}, ErrConflict
		}
		destination.ExpectedSHA256 = digest
	}
	r, e := openResolved(ctx, resolved)
	if e != nil {
		return UploadResult{}, e
	}
	destination.Body = r.Body
	if destination.Filename == "" {
		destination.Filename = r.Filename
	}
	a, u, e := s.upload(ctx, actor, destination, placement, uploadOptions{source: r.Body, mime: r.MIME})
	return UploadResult{Asset: a, Attachment: u}, e
}

func (s *Service) DeleteUnused(ctx context.Context, actor Actor, id AssetID) error {
	var deleted *Asset
	err := s.updateWithEvents(ctx, func(ctx context.Context, tx WriteTx) error {
		deleted = nil
		a, e := tx.Asset(id)
		if e != nil {
			return e
		}
		if e = s.allow(ctx, actor, DeleteAction, Target{Owner: a.Origin, Slot: a.OriginSlot, Asset: &a}); e != nil {
			return e
		}
		if a.Deleted {
			return nil
		}
		deleted = &a
		if e = s.deleteTx(tx, a); e != nil {
			return e
		}
		return s.beforeCommitTx(ctx, assetEvent(EventDeleted, actor, a, ""))
	})
	if err == nil && deleted != nil {
		s.emit(ctx, assetEvent(EventDeleted, actor, *deleted, ""))
	}
	return err
}

// deleteTx requires a prior DeleteAction check on the same asset.
func (s *Service) deleteTx(tx WriteTx, a Asset) error {
	rows, e := tx.Usages(a.ID)
	if e != nil {
		return e
	}
	if len(rows) > 0 {
		return ErrInUse
	}
	if e = tx.Tombstone(a.ID); e != nil {
		return e
	}
	_, e = s.enqueue(tx, PurgeJob, a, "")
	return e
}

// Both purge and recovery must account for the complete revision history,
// including variations on a disk used before relocation.
func eachPurgeKey(tx ReadTx, a Asset, visit func(string, string) error) error {
	revs, err := tx.Revisions(a.ID)
	if err != nil {
		return err
	}
	if len(revs) == 0 {
		return ErrConflict
	}
	disks := make(map[Revision]string, len(revs))
	for _, r := range revs {
		if r.ID != a.ID || r.Disk == "" || r.Key == "" {
			return ErrConflict
		}
		disks[r.Revision] = r.Disk
		if err = visit(r.Disk, r.Key); err != nil {
			return err
		}
	}
	if disks[a.Revision] != a.Disk {
		return ErrConflict
	}
	vs, err := tx.Variations(a.ID)
	if err != nil {
		return err
	}
	for _, v := range vs {
		d := disks[v.SourceRevision]
		if d == "" || v.AssetID != a.ID {
			return ErrConflict
		}
		if err = visit(d, v.Key); err != nil {
			return err
		}
	}
	return nil
}

// PurgeDeleted marks each revision and variation garbage transactionally, then
// removes it outside the transaction. Reconcile can complete a failed purge.
func (s *Service) PurgeDeleted(ctx context.Context, actor Actor, id AssetID) error {
	var objects []ObjectRecord
	e := s.repo.Update(ctx, func(tx WriteTx) error {
		a, e := tx.Asset(id)
		if e != nil {
			return e
		}
		if !a.Deleted {
			return ErrConflict
		}
		if e = s.allow(ctx, actor, PurgeAction, Target{Owner: a.Origin, Slot: a.OriginSlot, Asset: &a}); e != nil {
			return e
		}
		return eachPurgeKey(tx, a, func(disk, key string) error {
			if e := s.markGarbage(tx, disk, key); e != nil {
				return e
			}
			v, e := tx.Object(disk, key)
			if e != nil {
				return e
			}
			objects = append(objects, v)
			return nil
		})
	})
	if e != nil {
		return e
	}
	for _, v := range objects {
		if e = s.removeGarbage(ctx, v); e != nil {
			return e
		}
	}
	return nil
}

// RelocateInput moves an unused asset into a registered destination slot. The
// previous keys become garbage only after the new verified source is committed.
// To relocate an in-use asset, explicitly copy it and rebind its associations.
type RelocateInput struct {
	AssetID          AssetID
	ExpectedRevision Revision
	Owner            OwnerRef
	Slot             string
}

func (s *Service) Relocate(ctx context.Context, actor Actor, in RelocateInput) (Asset, error) {
	destination, e := s.owner(ctx, in.Owner, in.Slot)
	if e != nil {
		return Asset{}, e
	}
	var a Asset
	e = s.repo.Read(ctx, func(tx ReadTx) error {
		var err error
		a, err = tx.Asset(in.AssetID)
		if err != nil {
			return err
		}
		if a.Deleted {
			return ErrNotFound
		}
		if a.Revision != in.ExpectedRevision {
			return ErrStale
		}
		if e = s.allow(ctx, actor, RelocateAction, Target{Owner: a.Origin, Slot: a.OriginSlot, Asset: &a}); e != nil {
			return e
		}
		uses, e := tx.Usages(a.ID)
		if e != nil {
			return e
		}
		if len(uses) > 0 {
			return ErrInUse
		}
		return nil
	})
	if e != nil {
		return Asset{}, e
	}
	if e = s.allow(ctx, actor, UploadAction, Target{Owner: in.Owner, Slot: in.Slot}); e != nil {
		return Asset{}, e
	}
	if a.Visibility == Private && destination.Visibility == Public {
		if e = s.allow(ctx, actor, PublishAction, Target{Owner: in.Owner, Slot: in.Slot, Asset: &a}); e != nil {
			return Asset{}, e
		}
	}
	// The relocation grant includes authority to read the old object; the
	// destination performs the same byte, MIME, acceptor and scanner checks.
	oldDisk, ok := s.disks[a.Disk]
	if !ok || !permits(oldDisk, a.Visibility) {
		return Asset{}, ErrForbidden
	}
	r, e := openObject(ctx, oldDisk.Store, a.Key)
	if e != nil {
		return Asset{}, e
	}
	p, e := s.prepare(ctx, destination, UploadInput{Owner: in.Owner, Slot: in.Slot, Filename: a.Filename, Body: r, ExpectedSize: a.Size, ExpectedSHA256: a.SHA256}, uploadOptions{mime: a.MIME})
	closeErr := r.Close()
	if e != nil {
		return Asset{}, e
	}
	defer p.close()
	if closeErr != nil {
		return Asset{}, closeErr
	}
	key, e := uuid()
	if e != nil {
		return Asset{}, e
	}
	dir, e := folder(destination, in.Owner)
	if e != nil {
		return Asset{}, e
	}
	next := a.Clone()
	next.Disk = destination.Disk
	next.Key = path.Join(s.disks[next.Disk].Prefix, dir, key+"."+p.ext)
	next.Visibility = destination.Visibility
	next.Reusable = destination.Reusable
	next.Origin = in.Owner
	next.OriginSlot = in.Slot
	next.Revision++
	next.Definitions = slices.Clone(destination.Conversions)
	if e = s.stageWrite(ctx, next.Disk, next.Key, p.file, next.Size, next.MIME, next.SHA256); e != nil {
		return Asset{}, e
	}
	e = s.repo.Update(ctx, func(tx WriteTx) error {
		cur, e := tx.Asset(a.ID)
		if e != nil {
			return e
		}
		if cur.Deleted || cur.Revision != a.Revision || cur.Key != a.Key {
			return ErrStale
		}
		if e = s.allow(ctx, actor, RelocateAction, Target{Owner: cur.Origin, Slot: cur.OriginSlot, Asset: &cur}); e != nil {
			return e
		}
		if e = s.owners.Admit(ctx, in.Owner); e != nil {
			return e
		}
		if e = s.allow(ctx, actor, UploadAction, Target{Owner: in.Owner, Slot: in.Slot}); e != nil {
			return e
		}
		if cur.Visibility == Private && destination.Visibility == Public {
			if e = s.allow(ctx, actor, PublishAction, Target{Owner: in.Owner, Slot: in.Slot, Asset: &cur}); e != nil {
				return e
			}
		}
		uses, e := tx.Usages(a.ID)
		if e != nil {
			return e
		}
		if len(uses) > 0 {
			return ErrInUse
		}
		// Metadata edits don't advance the source revision. An acceptor may
		// have made its decision using the previous name outside this lock.
		if cur.Filename != a.Filename && destination.Accept != nil {
			return ErrStale
		}
		versions, e := tx.Revisions(a.ID)
		if e != nil {
			return e
		}
		disks := map[Revision]string{}
		for _, v := range versions {
			disks[v.Revision] = v.Disk
			if e = s.markGarbage(tx, v.Disk, v.Key); e != nil {
				return e
			}
		}
		variants, e := tx.Variations(a.ID)
		if e != nil {
			return e
		}
		for _, v := range variants {
			if e = s.markGarbage(tx, disks[v.SourceRevision], v.Key); e != nil {
				return e
			}
		}
		next.Filename = cur.Filename
		next.Presentation = cur.Presentation.Clone()
		next.UpdatedAt = s.modificationTime(cur.UpdatedAt)
		if e = s.publishObject(tx, next.Disk, next.Key); e != nil {
			return e
		}
		if e = tx.SaveAsset(next); e != nil {
			return e
		}
		if e = tx.InsertRevision(next); e != nil {
			return e
		}
		return s.enqueueConversions(tx, next, destination, false)
	})
	if e != nil {
		return Asset{}, e
	}
	return next.Clone(), nil
}
