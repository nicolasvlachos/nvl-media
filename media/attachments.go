package media

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/nicolasvlachos/nvl-media/internal/filetype"
)

type AttachInput struct {
	Owner                    OwnerRef
	Slot, Collection, Locale string
	AssetID                  AssetID
	Position                 int
	PinRevision              bool
	Metadata                 map[string]string
}

func (s *Service) Attach(ctx context.Context, actor Actor, in AttachInput) (Attachment, error) {
	return s.attach(ctx, actor, in, false)
}

func (s *Service) ReplaceSingle(ctx context.Context, actor Actor, in AttachInput) (Attachment, error) {
	return s.attach(ctx, actor, in, true)
}

func (s *Service) attach(ctx context.Context, actor Actor, in AttachInput, replace bool) (Attachment, error) {
	sl, e := s.owner(ctx, in.Owner, in.Slot)
	if e != nil {
		return Attachment{}, e
	}
	var a Attachment
	e = s.updateOwner(ctx, func(ctx context.Context, tx WriteTx) error {
		var err error
		a, err = s.attachTx(ctx, tx, actor, sl, in, replace, false)
		return err
	})
	if e != nil {
		return Attachment{}, e
	}
	return a.Clone(), nil
}

func validatePlacement(in *AttachInput, sl Slot, replace bool) error {
	if !in.AssetID.Valid() || replace && sl.MaxFiles != 1 {
		return ErrInvalid
	}
	return validatePlacementFields(in)
}

func validatePlacementFields(in *AttachInput) error {
	if in.Collection == "" {
		in.Collection = in.Slot
	}
	if !validToken(in.Collection) || in.Position < 0 || in.Position > 2147483647 || in.Locale != "" && !validToken(in.Locale) {
		return ErrInvalid
	}
	return validatePresentation(Presentation{Metadata: in.Metadata})
}

func compatibleSlot(a Asset, sl Slot) bool {
	return a.Visibility == sl.Visibility && a.Disk == sl.Disk && a.Reusable == sl.Reusable && allowed(sl, a.MIME, a.Size)
}

func (u *Attachment) pin(a Asset) {
	u.PinnedRevision = a.Revision
	u.Pin = &PinSnapshot{Filename: a.Filename, Presentation: a.Presentation.Clone(), UpdatedAt: a.UpdatedAt.UTC()}
}

func (u Attachment) effective(v Asset, types filetype.Set) (Asset, error) {
	if v.ID != u.AssetID {
		return Asset{}, ErrConflict
	}
	if u.PinnedRevision == 0 {
		return v, nil
	}
	if u.Pin == nil || v.Revision != u.PinnedRevision || !types.ValidName(u.Pin.Filename, v.MIME) {
		return Asset{}, ErrConflict
	}
	v.Filename = u.Pin.Filename
	v.Presentation = u.Pin.Presentation.Clone()
	v.UpdatedAt = u.Pin.UpdatedAt
	return v, nil
}

// attachTx reports a new placement to BeforeCommit unless it is part of an
// upload, which reports itself.
func (s *Service) attachTx(ctx context.Context, tx WriteTx, actor Actor, sl Slot, in AttachInput, replace, upload bool) (Attachment, error) {
	if e := validatePlacement(&in, sl, replace); e != nil {
		return Attachment{}, e
	}
	if e := s.owners.Admit(ctx, in.Owner); e != nil {
		return Attachment{}, e
	}
	a, e := tx.Asset(in.AssetID)
	if e != nil {
		return Attachment{}, e
	}
	if a.Deleted {
		return Attachment{}, ErrNotFound
	}
	target := Target{Owner: in.Owner, Slot: in.Slot, Asset: &a}
	if e = s.allow(ctx, actor, AttachAction, target); e != nil {
		return Attachment{}, e
	}
	uses, e := tx.Usages(a.ID)
	if e != nil {
		return Attachment{}, e
	}
	var existing *Attachment
	for i := range uses {
		u := &uses[i]
		if u.Owner == in.Owner && u.Slot == in.Slot && u.Collection == in.Collection && u.Locale == in.Locale {
			existing = u
			break
		}
	}
	// Policy receives the current canonical asset. Compatibility for an
	// existing pin belongs to its frozen source, including its original recipes.
	source := a
	if existing != nil && existing.PinnedRevision > 0 {
		if existing.PinnedRevision != a.Revision {
			source, e = tx.Revision(a.ID, existing.PinnedRevision)
			if e != nil {
				return Attachment{}, e
			}
			if source.Deleted || source.Origin != a.Origin || source.OriginSlot != a.OriginSlot || source.Visibility != a.Visibility || source.Disk != a.Disk || source.Reusable != a.Reusable {
				return Attachment{}, ErrConflict
			}
		}
		source, e = existing.effective(source, s.types)
		if e != nil {
			return Attachment{}, e
		}
	}
	if !compatibleSlot(source, sl) {
		return Attachment{}, ErrConflict
	}
	// Custom callback admission is tied to the ingestion slot, not a client
	// assertion. Cross-slot reuse must re-ingest into the destination.
	if sl.Accept != nil && (a.Origin != in.Owner || a.OriginSlot != in.Slot) {
		return Attachment{}, ErrForbidden
	}
	if a.Reusable {
		if e = s.allow(ctx, actor, ReuseAction, target); e != nil {
			return Attachment{}, e
		}
		// Different slot conversions must not silently overwrite shared labels.
		for _, v := range sl.Conversions {
			found := false
			for _, d := range source.Definitions {
				if d.Label == v.Label && d == v {
					found = true
					break
				}
			}
			if !found {
				return Attachment{}, fmt.Errorf("%w: conversion definition %s", ErrConflict, v.Label)
			}
		}
	} else if a.Origin != in.Owner || a.OriginSlot != in.Slot {
		return Attachment{}, ErrForbidden
	}
	if existing != nil {
		target.Attachment = existing
		if e = s.allow(ctx, actor, AttachAction, target); e != nil {
			return Attachment{}, e
		}
		if a.Reusable {
			if e = s.allow(ctx, actor, ReuseAction, target); e != nil {
				return Attachment{}, e
			}
		}
		if in.PinRevision && existing.PinnedRevision == 0 {
			existing.pin(a)
			if e = tx.SaveAttachment(*existing); e != nil {
				return Attachment{}, e
			}
		}
		return *existing, nil
	}
	if !a.Reusable && len(uses) > 0 {
		return Attachment{}, ErrInUse
	}
	rows, e := tx.Slot(in.Owner, in.Slot)
	if e != nil {
		return Attachment{}, e
	}
	if replace {
		for _, u := range rows {
			if e = s.detachTx(ctx, tx, actor, u); e != nil {
				return Attachment{}, e
			}
		}
	} else if sl.MaxFiles > 0 && len(rows) >= sl.MaxFiles {
		return Attachment{}, ErrLimit
	}
	id, e := uuid()
	if e != nil {
		return Attachment{}, e
	}
	u := Attachment{ID: AttachmentID(id), AssetID: a.ID, Owner: in.Owner, Slot: in.Slot, Collection: in.Collection, Locale: in.Locale, Position: in.Position, Metadata: maps.Clone(in.Metadata)}
	if in.PinRevision {
		u.pin(a)
	}
	if e = tx.InsertAttachment(u); e != nil || upload {
		return u, e
	}
	return u, s.beforeCommitTx(ctx, placementEvent(EventAttached, actor, a, u))
}

func (s *Service) detachTx(ctx context.Context, tx WriteTx, actor Actor, u Attachment) error {
	a, e := tx.Asset(u.AssetID)
	if e != nil {
		return e
	}
	if e = s.allow(ctx, actor, DetachAction, Target{Owner: u.Owner, Slot: u.Slot, Asset: &a, Attachment: &u}); e != nil {
		return e
	}
	if e = tx.DeleteAttachment(u.ID); e != nil {
		return e
	}
	uses, e := tx.Usages(a.ID)
	if e != nil {
		return e
	}
	if len(uses) == 0 {
		// Losing the last use starts the grace period for PruneUnused.
		a.UpdatedAt = s.modificationTime(a.UpdatedAt)
		if e = tx.SaveAsset(a); e != nil {
			return e
		}
	}
	return s.beforeCommitTx(ctx, placementEvent(EventDetached, actor, a, u))
}

// Sync atomically replaces the requested owner slot placements, retaining
// existing association IDs when their placement identities match. Absent assets
// are detached, not silently deleted.
func (s *Service) Sync(ctx context.Context, actor Actor, o OwnerRef, slot string, placements []AttachInput) ([]Attachment, error) {
	sl, e := s.owner(ctx, o, slot)
	if e != nil {
		return nil, e
	}
	if len(placements) > 1000 || sl.MaxFiles > 0 && len(placements) > sl.MaxFiles {
		return nil, ErrLimit
	}
	placements = slices.Clone(placements)
	requested := map[string]bool{}
	for i := range placements {
		placements[i].Owner = o
		placements[i].Slot = slot
		if e = validatePlacement(&placements[i], sl, false); e != nil {
			return nil, e
		}
		key := placementKey(placements[i].AssetID, placements[i].Collection, placements[i].Locale)
		if requested[key] {
			return nil, ErrConflict
		}
		requested[key] = true
	}
	var out []Attachment
	e = s.updateOwner(ctx, func(ctx context.Context, tx WriteTx) error {
		rows, e := tx.Slot(o, slot)
		if e != nil {
			return e
		}
		if len(rows) == 0 && len(placements) == 0 {
			return s.allow(ctx, actor, DetachAction, Target{Owner: o, Slot: slot})
		}
		for _, u := range rows {
			if !requested[placementKey(u.AssetID, u.Collection, u.Locale)] {
				if e = s.detachTx(ctx, tx, actor, u); e != nil {
					return e
				}
			}
		}
		for _, in := range placements {
			u, e := s.attachTx(ctx, tx, actor, sl, in, false, false)
			if e != nil {
				return e
			}
			a, e := tx.Asset(u.AssetID)
			if e != nil {
				return e
			}
			if e = s.allow(ctx, actor, AttachAction, Target{Owner: o, Slot: slot, Asset: &a, Attachment: &u}); e != nil {
				return e
			}
			u.Position = in.Position
			u.Metadata = maps.Clone(in.Metadata)
			// A historical pin may only be removed by explicit detach/attach.
			if e = tx.SaveAttachment(u); e != nil {
				return e
			}
			out = append(out, u.Clone())
		}
		return nil
	})
	if e != nil {
		return nil, e
	}
	return out, nil
}

func placementKey(id AssetID, collection, locale string) string {
	return string(id) + "\x00" + collection + "\x00" + locale
}

func (s *Service) ClearSlot(ctx context.Context, actor Actor, o OwnerRef, slot string) error {
	_, e := s.Sync(ctx, actor, o, slot, nil)
	return e
}

// DetachOwner removes usages across slots when the host performs a permanent
// owner deletion. Call before deleting the canonical owner record.
func (s *Service) DetachOwner(ctx context.Context, actor Actor, o OwnerRef) error {
	if !validOwner(o) {
		return ErrInvalid
	}
	if e := s.owners.Admit(ctx, o); e != nil {
		return e
	}
	return s.updateOwner(ctx, func(ctx context.Context, tx WriteTx) error {
		rows, e := tx.OwnerAttachments(o)
		if e != nil {
			return e
		}
		if len(rows) == 0 {
			return s.allow(ctx, actor, DetachAction, Target{Owner: o})
		}
		for _, u := range rows {
			if e = s.detachTx(ctx, tx, actor, u); e != nil {
				return e
			}
		}
		return nil
	})
}

func (s *Service) Reorder(ctx context.Context, actor Actor, o OwnerRef, slot string, ids []AttachmentID) error {
	if _, e := s.owner(ctx, o, slot); e != nil {
		return e
	}
	return s.updateOwner(ctx, func(ctx context.Context, tx WriteTx) error {
		rows, e := tx.Slot(o, slot)
		if e != nil {
			return e
		}
		if len(rows) == 0 && len(ids) == 0 {
			return s.allow(ctx, actor, AttachAction, Target{Owner: o, Slot: slot})
		}
		if len(rows) != len(ids) {
			return ErrConflict
		}
		byID := map[AttachmentID]Attachment{}
		for _, u := range rows {
			byID[u.ID] = u
		}
		for i, id := range ids {
			u, ok := byID[id]
			if !ok {
				return ErrInvalid
			}
			delete(byID, id)
			a, e := tx.Asset(u.AssetID)
			if e != nil {
				return e
			}
			if e = s.allow(ctx, actor, AttachAction, Target{Owner: o, Slot: slot, Asset: &a, Attachment: &u}); e != nil {
				return e
			}
			u.Position = i
			if e = tx.SaveAttachment(u); e != nil {
				return e
			}
		}
		return nil
	})
}
