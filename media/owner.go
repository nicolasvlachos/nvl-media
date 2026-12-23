package media

import (
	"context"
	"io"
	"slices"
)

// OwnerHandle holds a value copy of the owner's identity. Every operation
// still requires a trusted actor and runs the underlying service policies.
type OwnerHandle struct {
	s     *Service
	owner OwnerRef
}

// For captures an owner reference, including models implementing MediaOwner.
// Invalid owners are rejected by the operation, before any storage work.
func (s *Service) For(o Owner) OwnerHandle {
	var ref OwnerRef
	if !nilDependency(o) {
		ref = o.MediaOwner()
	}
	return OwnerHandle{s, ref}
}

// SlotHandle scopes common operations to a single owner and slot.
type SlotHandle struct {
	s     *Service
	owner OwnerRef
	name  string
}

func (h OwnerHandle) Slot(name string) SlotHandle { return SlotHandle{h.s, h.owner, name} }

func (h SlotHandle) Describe(ctx context.Context, a Actor) (SlotDescription, error) {
	return h.s.DescribeSlot(ctx, a, h.owner, h.name)
}

func (h SlotHandle) List(ctx context.Context, a Actor) ([]PlacedMedia, error) {
	return h.s.ListSlotMedia(ctx, a, h.owner, h.name)
}

func (h SlotHandle) Upload(ctx context.Context, a Actor, filename string, body io.Reader) (UploadResult, error) {
	return h.s.UploadAndAttach(ctx, a, UploadInput{Owner: h.owner, Slot: h.name, Filename: filename, Body: body}, Placement{})
}

// Replace swaps this single-file placement. The previous asset remains intact.
func (h SlotHandle) Replace(ctx context.Context, a Actor, filename string, body io.Reader) (UploadResult, error) {
	return h.s.UploadAndReplaceSingle(ctx, a, UploadInput{Owner: h.owner, Slot: h.name, Filename: filename, Body: body}, Placement{})
}

func (h SlotHandle) Attach(ctx context.Context, a Actor, id AssetID, p Placement) (Attachment, error) {
	return h.s.Attach(ctx, a, AttachInput{Owner: h.owner, Slot: h.name, AssetID: id, Collection: p.Collection, Locale: p.Locale, Position: p.Position, PinRevision: p.PinRevision, Metadata: p.Metadata})
}

func (h SlotHandle) Detach(ctx context.Context, a Actor, id AttachmentID) error {
	return h.s.Detach(ctx, a, h.owner, h.name, id)
}

func (h SlotHandle) Open(ctx context.Context, a Actor, id AttachmentID, label string) (Download, error) {
	return h.s.OpenDownload(ctx, a, DownloadRequest{Owner: h.owner, Slot: h.name, AttachmentID: id, Label: label})
}

// Import downloads url into the slot. See Service.Import.
func (h SlotHandle) Import(ctx context.Context, a Actor, url string) (UploadResult, error) {
	return h.s.Import(ctx, a, ImportInput{URL: url, Upload: UploadInput{Owner: h.owner, Slot: h.name}, Placement: &Placement{}})
}

// URL links the slot's first file, or one of its conversions. link is often
// Service.DirectURL. While there is nothing to show it returns the matching
// fallback, or ErrNotFound without one. Denied access is still an error.
func (h SlotHandle) URL(ctx context.Context, a Actor, label string, link func(context.Context, Actor, DownloadRequest) (string, error)) (string, error) {
	if link == nil {
		return "", ErrInvalid
	}
	rows, err := h.List(ctx, a)
	if err != nil {
		return "", err
	}
	if len(rows) > 0 && (label == "" || slices.ContainsFunc(rows[0].Variations, func(v VariationSummary) bool { return v.Label == label })) {
		return link(ctx, a, DownloadRequest{Owner: h.owner, Slot: h.name, AttachmentID: rows[0].Attachment.ID, Label: label})
	}
	fallbacks := h.s.slots[h.owner.Type][h.name].Fallbacks
	if v := fallbacks[label]; v != "" {
		return v, nil
	}
	if v := fallbacks[""]; v != "" {
		return v, nil
	}
	return "", ErrNotFound
}

// ConversionState is the progress of a conversion as seen from a placement.
type ConversionState string

const (
	ConversionPending    ConversionState = "pending"
	ConversionProcessing ConversionState = "processing"
	ConversionReady      ConversionState = "ready"
	ConversionFailed     ConversionState = "failed"
	ConversionObsolete   ConversionState = "obsolete"
)

// ConversionStatus exposes only the state of a conversion for one placement.
type ConversionStatus struct {
	Label    string          `json:"label"`
	Revision Revision        `json:"revision"`
	State    ConversionState `json:"state"`
}

// Conversion resolves an explicitly queued job without exposing worker data.
// An old job may still be ready for a pin while obsolete for a dynamic use.
func (h SlotHandle) Conversion(ctx context.Context, a Actor, id AttachmentID, job JobID) (ConversionStatus, error) {
	var out ConversionStatus
	if !id.Valid() || !job.Valid() {
		return out, ErrInvalid
	}
	if _, err := h.s.owner(ctx, h.owner, h.name); err != nil {
		return out, err
	}
	scope := Target{Owner: h.owner, Slot: h.name}
	if e := h.s.allow(ctx, a, ViewAction, scope); e != nil {
		return out, e
	}
	e := h.s.repo.Read(ctx, func(tx ReadTx) error {
		u, e := tx.Attachment(id)
		if e != nil {
			return e
		}
		if u.Owner != h.owner || u.Slot != h.name {
			return ErrNotFound
		}
		asset, e := tx.Asset(u.AssetID)
		if e != nil {
			return e
		}
		if asset.Deleted {
			return ErrNotFound
		}
		scope.Attachment = &u
		scope.Asset = &asset
		if e = h.s.allow(ctx, a, ViewAction, scope); e != nil {
			return e
		}
		j, e := tx.Job(job)
		if e != nil {
			return e
		}
		if j.Kind != GenerateJob || j.Label == "" || j.AssetID != asset.ID {
			return ErrNotFound
		}
		rev := asset.Revision
		if u.PinnedRevision != 0 {
			rev = u.PinnedRevision
			if j.Revision != rev {
				return ErrNotFound
			}
		}
		var state ConversionState
		switch {
		case j.Revision != rev || j.FailureCode == "obsolete":
			state = ConversionObsolete
		case j.State == JobPending:
			state = ConversionPending
		case j.State == JobRunning:
			state = ConversionProcessing
		case j.State == JobFailed:
			state = ConversionFailed
		case j.State == JobSucceeded:
			vs, err := tx.Variations(asset.ID)
			if err != nil {
				return err
			}
			for _, v := range vs {
				if v.Label == j.Label && v.SourceRevision == rev {
					state = ConversionReady
					break
				}
			}
		}
		if state == "" {
			return ErrConflict
		}
		out = ConversionStatus{Label: j.Label, Revision: j.Revision, State: state}
		return nil
	})
	if e != nil {
		return ConversionStatus{}, e
	}
	return out, nil
}

// VariationSummary contains display metadata, not object keys.
type VariationSummary struct {
	Label          string   `json:"label"`
	SourceRevision Revision `json:"source_revision"`
	MIME           string   `json:"mime"`
	Size           int64    `json:"size"`
	Width          int      `json:"width"`
	Height         int      `json:"height"`
	// Set names the responsive group. See SrcSet.
	Set         string `json:"set,omitempty"`
	Placeholder string `json:"placeholder,omitempty"`
}

// PlacedMedia combines an association with its authorized effective source
// and generated variations. Historical pins display historical bytes/metadata.
type PlacedMedia struct {
	Attachment Attachment
	Asset      Summary
	Variations []VariationSummary
}

// SlotSources batches only the current assets, historical pins and effective
// variations referenced by one slot, in the same snapshot as its placements.
type SlotSources struct {
	Current    []Asset
	Historical []Asset
	Variations []Variation
}

type sourceRef struct {
	id       AssetID
	revision Revision
}

// readSlot authorizes every placement against the current canonical asset,
// including those whose presentation comes from an older revision.
func (s *Service) readSlot(ctx context.Context, actor Actor, o OwnerRef, slot string, withMedia bool) ([]Attachment, map[AssetID]Asset, SlotSources, error) {
	var rows []Attachment
	var current map[AssetID]Asset
	var sources SlotSources
	err := s.repo.Read(ctx, func(tx ReadTx) error {
		if err := s.allow(ctx, actor, ViewAction, Target{Owner: o, Slot: slot}); err != nil {
			return err
		}
		var err error
		rows, err = tx.Slot(o, slot)
		if err != nil || len(rows) == 0 {
			return err
		}
		sources, err = tx.SlotSources(o, slot, withMedia)
		if err != nil {
			return err
		}
		current = make(map[AssetID]Asset, len(sources.Current))
		for _, a := range sources.Current {
			current[a.ID] = a
		}
		for _, u := range rows {
			a, ok := current[u.AssetID]
			if !ok || a.Deleted || u.Owner != o || u.Slot != slot {
				return ErrConflict
			}
			if err = s.allow(ctx, actor, ViewAction, Target{Owner: o, Slot: slot, Asset: &a, Attachment: &u}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, nil, SlotSources{}, err
	}
	return rows, current, sources, nil
}

// ListSlotMedia is a single repository snapshot for UI/resource composition.
// It authorizes the target owner and every canonical placement. A user who
// can view an invoice need not receive a global grant on the logo's origin.
func (s *Service) ListSlotMedia(ctx context.Context, actor Actor, o OwnerRef, slot string) ([]PlacedMedia, error) {
	sl, e := s.owner(ctx, o, slot)
	if e != nil {
		return nil, e
	}
	rows, current, sources, e := s.readSlot(ctx, actor, o, slot, true)
	if e != nil {
		return nil, e
	}
	out := make([]PlacedMedia, 0, len(rows))
	historical := make(map[sourceRef]Asset, len(sources.Historical))
	variants := make(map[sourceRef][]Variation)
	for _, a := range sources.Historical {
		historical[sourceRef{a.ID, a.Revision}] = a
	}
	for _, v := range sources.Variations {
		k := sourceRef{v.AssetID, v.SourceRevision}
		variants[k] = append(variants[k], v)
	}
	for _, u := range rows {
		a := current[u.AssetID]
		var ok bool
		v := a
		if u.PinnedRevision > 0 && u.PinnedRevision != a.Revision {
			v, ok = historical[sourceRef{a.ID, u.PinnedRevision}]
			if !ok {
				return nil, ErrConflict
			}
		}
		v, e = u.effective(v, s.types)
		if e != nil {
			return nil, e
		}
		if !compatibleSlot(v, sl) || a.Visibility != v.Visibility {
			return nil, ErrForbidden
		}
		vs := summarize(variants[sourceRef{a.ID, v.Revision}], v)
		out = append(out, PlacedMedia{u.Clone(), v.Summary(), vs})
	}
	return out, nil
}
