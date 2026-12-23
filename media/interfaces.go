package media

import (
	"context"
	"io"
	"time"
)

type Authorizer interface {
	Authorize(context.Context, Actor, Action, Target) error
}

type AuthorizerFunc func(context.Context, Actor, Action, Target) error

func (f AuthorizerFunc) Authorize(c context.Context, a Actor, op Action, t Target) error {
	return f(c, a, op, t)
}

// OwnerResolver must confirm a stable alias and ID exist and belong to the host's scope.
type OwnerResolver interface {
	Admit(context.Context, OwnerRef) error
}

type OwnerResolverFunc func(context.Context, OwnerRef) error

func (f OwnerResolverFunc) Admit(c context.Context, o OwnerRef) error { return f(c, o) }

// Scanner returns nil only for content it has accepted.
type Scanner interface {
	Scan(context.Context, io.Reader) error
}

// ScannerChecker optionally verifies the configured scanner in Doctor.
type ScannerChecker interface{ Check(context.Context) error }

type ScannerFunc func(context.Context, io.Reader) error

func (f ScannerFunc) Scan(c context.Context, r io.Reader) error { return f(c, r) }

// Store.Put must exclusively create a new key, never overwrite existing bytes.
// Delete must be idempotent. A private disk must not expose keys publicly.
// A successful Open transfers ownership of the reader to the caller. A store
// may report a final verification error from Close even after returning EOF.
// Operations publishing new objects from a store reader require both a
// successful read and a successful close before publishing.
type Store interface {
	Put(context.Context, string, io.Reader, int64, string) error
	Open(context.Context, string) (io.ReadCloser, error)
	Delete(context.Context, string) error
}

// ReadTx and WriteTx are valid only during the repository callback.
type ReadTx interface {
	Asset(AssetID) (Asset, error)
	Revision(AssetID, Revision) (Asset, error)
	Revisions(AssetID) ([]Asset, error)
	Attachment(AttachmentID) (Attachment, error)
	OwnerAttachments(OwnerRef) ([]Attachment, error)
	DigestCandidates(disk, digest string, limit int) ([]Asset, error)
	Object(disk, key string) (ObjectRecord, error)
	DueObjects(now time.Time, limit int) ([]ObjectRecord, error)
	Job(JobID) (Job, error)
	DueJobs(now time.Time, limit int) ([]Job, error)
	UploadSession(UploadID) (UploadSession, error)
	DueUploads(time.Time, int) ([]UploadSession, error)
	Catalog(afterID AssetID, limit int) ([]Asset, error)
	Usages(AssetID) ([]Attachment, error)
	HasPin(AssetID, Revision) (bool, error)
	Slot(OwnerRef, string) ([]Attachment, error)
	// SlotSources always returns current assets. Include effective historical
	// revisions and variations only when withMedia is true.
	SlotSources(owner OwnerRef, slot string, withMedia bool) (SlotSources, error)
	Variations(AssetID) ([]Variation, error)
}

type WriteTx interface {
	ReadTx
	InsertAsset(Asset) error
	SaveAsset(Asset) error
	InsertRevision(Asset) error
	SaveAttachment(Attachment) error
	InsertObject(ObjectRecord) error
	SaveObject(ObjectRecord) error
	// HasPendingConversion includes pending and running jobs for this recipe. A
	// job label can list several recipes, separated by commas.
	HasPendingConversion(AssetID, Revision, string) (bool, error)
	InsertJob(Job) error
	SaveJob(Job) error
	InsertUploadSession(UploadSession) error
	SaveUploadSession(UploadSession) error
	Tombstone(AssetID) error
	InsertAttachment(Attachment) error
	DeleteAttachment(AttachmentID) error
	InsertVariation(Variation) error
}

// Update must serialize competing mutation callbacks and roll back on error.
// A commit error may be ambiguous: do not delete objects on this signal.
type Repository interface {
	Read(context.Context, func(ReadTx) error) error
	Update(context.Context, func(WriteTx) error) error
}

// OwnerTransactions is an optional host capability for relational changes.
// It must provide the same serialization and rollback guarantees as Update.
type OwnerTransactions interface {
	UpdateOwner(context.Context, func(context.Context, WriteTx) error) error
}

// EventTransactions is an optional repository capability, which
// Config.BeforeCommit requires. UpdateWithEvents has the guarantees of Update,
// and gives the callback a context through which it can join the transaction.
type EventTransactions interface {
	UpdateWithEvents(context.Context, func(context.Context, WriteTx) error) error
}

type Processor interface {
	Convert(context.Context, io.Reader, io.Writer, Conversion) (width, height int, mime string, err error)
}

// ConversionValidator is an optional processor capability, checked at service
// construction to catch unsupported output recipes before jobs are queued.
type ConversionValidator interface{ ValidateConversion(Conversion) error }

// ConversionInputValidator lets a processor reject unsupported image inputs
// at configuration time. Non-image uploads never enqueue image conversions.
type ConversionInputValidator interface{ ValidateInput(mime string) error }

// SourceProcessor is an optional processor capability for sources that are not
// images, such as videos and PDFs. Without it only images are converted.
type SourceProcessor interface{ SupportsSource(mime string) bool }

// SourcePreparer is an optional processor capability. Prepare writes one
// picture from which every given recipe can be rendered, such as a still from
// a video, so that a job extracts it once. It reports false when the recipes
// should read src themselves.
type SourcePreparer interface {
	Prepare(ctx context.Context, src io.Reader, dst io.Writer, recipes []Conversion) (bool, error)
}

// SourceChecker is an optional processor readiness probe. Doctor checks each
// configured source type that recipes cannot produce, such as a video, a PDF,
// GIF or HEIC. It returns nil for a type that needs no external tool.
type SourceChecker interface {
	CheckSource(ctx context.Context, mime string) error
}

// FormatChecker is an optional processor readiness probe. Doctor checks
// each configured conversion input and output format once per invocation.
type FormatChecker interface {
	CheckFormat(context.Context, ImageFormat) error
}

// StorageChecker is an optional non-mutating readiness capability for Doctor.
type StorageChecker interface{ Check(context.Context) error }
