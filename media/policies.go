package media

import (
	"context"
	"io"
	"slices"
)

// ImportAction authorizes making the server download a file from a URL. It is
// checked in addition to UploadAction.
const ImportAction Action = "import"

type ownerPolicy struct {
	can     func(context.Context, Actor, OwnerRef) error
	catalog bool
	workers []Actor
}

// AllowOwners builds a complete policy from one rule: whether the actor may
// manage an owner's media. Return ErrForbidden to deny. Any other error stops
// the operation and is reported as a failure. The rule runs often, including
// inside transactions, so keep it fast and free of writes.
//
// Reusing or attaching a file from another owner needs access to both owners.
// The global catalog is denied. Only the listed workers may run maintenance,
// and they get no access to uploads or downloads.
func AllowOwners(can func(context.Context, Actor, OwnerRef) error, workers ...Actor) Authorizer {
	return ownerPolicy{can: can, workers: slices.Clone(workers)}
}

// AllowSignedIn lets every authenticated actor manage every owner's media,
// including private files. Use it only when all users trust each other, such
// as in an internal tool. Use AllowOwners when users have separate files.
func AllowSignedIn(workers ...Actor) Authorizer {
	return ownerPolicy{can: func(context.Context, Actor, OwnerRef) error { return nil }, catalog: true, workers: slices.Clone(workers)}
}

func (p ownerPolicy) Authorize(ctx context.Context, a Actor, op Action, t Target) error {
	if !a.Valid() || p.can == nil {
		return ErrForbidden
	}
	if slices.Contains(p.workers, a) {
		switch op {
		case WorkerAction, ReconcileAction, PurgeAction, ConvertAction, MultipartAction, DeleteAction:
			return nil
		}
		return ErrForbidden
	}
	switch op {
	case CatalogAction:
		if p.catalog {
			return nil
		}
		return ErrForbidden
	case UploadAction, AttachAction, ReuseAction, DetachAction, ViewAction, LibraryAction, DownloadAction, UsagesAction, DeleteAction,
		ConvertAction, MetadataAction, ReplaceAction, RelocateAction, PublishAction, SignAction, MultipartAction, ImportAction:
	default:
		return ErrForbidden
	}
	if !t.Owner.Valid() {
		return ErrForbidden
	}
	if err := p.can(ctx, a, t.Owner); err != nil {
		return err
	}
	if t.Asset == nil || t.Asset.Origin == t.Owner {
		return nil
	}
	switch op {
	case ViewAction, DownloadAction, SignAction, DetachAction:
		// Whoever placed a shared file here already had access to both owners.
		return nil
	}
	return p.can(ctx, a, t.Asset.Origin)
}

// AnyOwner skips the check that an owner exists. Media can then be stored for
// a mistyped or deleted ID. Owner types must still have configured slots.
func AnyOwner() OwnerResolver {
	return OwnerResolverFunc(func(context.Context, OwnerRef) error { return nil })
}

type noScanner struct{}

func (noScanner) Scan(context.Context, io.Reader) error { return nil }

// NoScanning turns off virus scanning. File types and sizes are still
// checked. Doctor reports the choice. Do not use it for files from the public.
func NoScanning() Scanner { return noScanner{} }
