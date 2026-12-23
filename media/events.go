package media

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"
)

type EventKind string

const (
	EventAdded            EventKind = "asset.added"
	EventReplaced         EventKind = "asset.replaced"
	EventDeleted          EventKind = "asset.deleted"
	EventConverted        EventKind = "conversion.ready"
	EventConversionFailed EventKind = "conversion.failed"
	// Only BeforeCommit receives these two, because a host transaction can
	// still undo the change after the operation returns.
	EventAttached EventKind = "asset.attached"
	EventDetached EventKind = "asset.detached"
)

// Event describes a change. Owner and Slot are the upload's destination for
// EventAdded, the placement for EventAttached and EventDetached, and the
// asset's origin for every other kind.
type Event struct {
	Kind  EventKind
	At    time.Time
	Actor Actor
	Owner OwnerRef
	Slot  string
	Asset Summary
	// Attachment is set for a placement, and for an upload that was also
	// attached. Such an upload is one EventAdded, without an EventAttached.
	Attachment AttachmentID
	// Reused is set when deduplication selected an existing asset.
	Reused bool
	// Label names the conversion. It is empty when a rebuild failed.
	Label string
}

// emit runs after the commit. A handler cannot undo the change, so its panics
// are contained and the operation still reports success.
func (s *Service) emit(ctx context.Context, e Event) {
	if s.onEvent == nil {
		return
	}
	defer func() { _ = recover() }()
	e.At = s.now()
	s.onEvent(context.WithoutCancel(ctx), e)
}

// hookKey marks the context of a running BeforeCommit hook.
type hookKey struct{}

// beforeCommitTx must be the last step of a change, inside its transaction.
func (s *Service) beforeCommitTx(ctx context.Context, e Event) error {
	if s.beforeCommit == nil {
		return nil
	}
	e.At = s.now()
	// Work that the hook defers until after the commit may use the service.
	var running atomic.Bool
	running.Store(true)
	defer running.Store(false)
	return s.beforeCommit(context.WithValue(ctx, hookKey{}, &running), e)
}

func placementEvent(kind EventKind, actor Actor, a Asset, u Attachment) Event {
	return Event{Kind: kind, Actor: actor, Owner: u.Owner, Slot: u.Slot, Asset: a.Summary(), Attachment: u.ID}
}

// hookedRepository refuses calls from inside a BeforeCommit hook, which would
// otherwise wait forever for the lock that its own transaction holds.
type hookedRepository struct{ Repository }

func (r hookedRepository) enter(ctx context.Context) error {
	if running, ok := ctx.Value(hookKey{}).(*atomic.Bool); ok && running.Load() {
		return fmt.Errorf("%w: a BeforeCommit hook cannot call the media service", ErrConflict)
	}
	return nil
}

func (r hookedRepository) Read(ctx context.Context, fn func(ReadTx) error) error {
	if err := r.enter(ctx); err != nil {
		return err
	}
	return r.Repository.Read(ctx, fn)
}

func (r hookedRepository) Update(ctx context.Context, fn func(WriteTx) error) error {
	if err := r.enter(ctx); err != nil {
		return err
	}
	return r.Repository.Update(ctx, fn)
}

func (r hookedRepository) UpdateWithEvents(ctx context.Context, fn func(context.Context, WriteTx) error) error {
	if err := r.enter(ctx); err != nil {
		return err
	}
	return r.Repository.(EventTransactions).UpdateWithEvents(ctx, fn)
}

func (r hookedRepository) UpdateOwner(ctx context.Context, fn func(context.Context, WriteTx) error) error {
	if err := r.enter(ctx); err != nil {
		return err
	}
	if o, ok := r.Repository.(OwnerTransactions); ok {
		return o.UpdateOwner(ctx, fn)
	}
	return r.Repository.(EventTransactions).UpdateWithEvents(ctx, fn)
}

func assetEvent(kind EventKind, actor Actor, a Asset, label string) Event {
	return Event{Kind: kind, Actor: actor, Owner: a.Origin, Slot: a.OriginSlot, Asset: a.Summary(), Label: label}
}

// conversionFailed reports only final failures, not attempts that will retry.
func (s *Service) conversionFailed(ctx context.Context, actor Actor, j Job) {
	if s.onEvent == nil || j.Kind != GenerateJob || j.State != JobFailed {
		return
	}
	var a Asset
	labels := j.labels()
	err := s.repo.Read(ctx, func(tx ReadTx) error {
		var err error
		if a, err = tx.Revision(j.AssetID, j.Revision); err != nil || len(labels) == 1 {
			return err
		}
		// Report only the thumbnails that this job could not make.
		missing, err := missingRecipes(tx, a, labels)
		labels = nil
		for _, def := range missing {
			labels = append(labels, def.Label)
		}
		return err
	})
	if err != nil {
		return
	}
	for _, label := range labels {
		s.emit(ctx, assetEvent(EventConversionFailed, actor, a, label))
	}
}
