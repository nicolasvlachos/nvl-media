package media

import (
	"errors"
	"fmt"
	"regexp"
	"time"
)

var (
	ErrNotFound     = errors.New("media: not found")
	ErrForbidden    = errors.New("media: forbidden")
	ErrInvalid      = errors.New("media: invalid input")
	ErrConflict     = errors.New("media: conflict")
	ErrInUse        = errors.New("media: asset in use")
	ErrLimit        = errors.New("media: slot or upload limit exceeded")
	ErrObjectExists = errors.New("media: storage key already exists")
	// ErrWriteConflict signals a retryable provider conflict. A retry must
	// replay the input in a new journaled stage with a fresh exclusive key.
	ErrWriteConflict = errors.New("media: concurrent storage write")
	ErrStale         = errors.New("media: stale source revision")
	// ErrFetch reports that a remote file could not be downloaded.
	ErrFetch = errors.New("media: remote file unavailable")
)

// SizeError reports a file larger than its slot allows. It matches ErrLimit,
// which also covers other limits such as a full slot.
type SizeError struct{ MaxBytes int64 }

func (e SizeError) Error() string {
	return fmt.Sprintf("%v: maximum %d bytes", ErrLimit, e.MaxBytes)
}

func (SizeError) Unwrap() error { return ErrLimit }

type Visibility string

const (
	Public  Visibility = "public"
	Private Visibility = "private"
)

type OwnerRef struct{ Type, ID string }

type Owner interface{ MediaOwner() OwnerRef }

func (r OwnerRef) MediaOwner() OwnerRef { return r }

func (r OwnerRef) Valid() bool { return validOwner(r) }

// Actor is supplied by the trusted host after authentication, never decoded from an upload body.
type Actor struct{ Type, ID string }

func (a Actor) Valid() bool { return validToken(a.Type) && validToken(a.ID) }

type Asset struct {
	ID           AssetID
	Disk         string
	Key          string
	Filename     string
	MIME         string
	Size         int64
	SHA256       string
	Visibility   Visibility
	Reusable     bool
	Origin       OwnerRef
	OriginSlot   string
	Uploader     Actor
	Revision     Revision
	CreatedAt    time.Time
	UpdatedAt    time.Time
	Presentation Presentation
	Definitions  []Conversion
	Deleted      bool
}

// PinSnapshot freezes the display fields that can change within a source revision.
type PinSnapshot struct {
	Filename     string       `json:"filename"`
	Presentation Presentation `json:"presentation"`
	UpdatedAt    time.Time    `json:"updated_at"`
}

type Attachment struct {
	ID             AttachmentID
	AssetID        AssetID
	Owner          OwnerRef
	Slot           string
	Locale         string
	Position       int
	Collection     string
	PinnedRevision Revision
	Pin            *PinSnapshot `json:"-"`
	Metadata       map[string]string
}

type Variation struct {
	AssetID          AssetID
	Label, Key, MIME string
	SourceRevision   Revision
	Size             int64
	Width, Height    int
	// Placeholder is a small JPEG data URI, or empty.
	Placeholder string
}

type Action string

const (
	UploadAction   Action = "upload"
	AttachAction   Action = "attach"
	ReuseAction    Action = "reuse"
	DetachAction   Action = "detach"
	ViewAction     Action = "view"
	CatalogAction  Action = "catalog"
	DownloadAction Action = "download"
	UsagesAction   Action = "usages"
	DeleteAction   Action = "delete"
	PurgeAction    Action = "purge"
	ConvertAction  Action = "convert"
	MetadataAction Action = "metadata"
	ReplaceAction  Action = "replace"
	RelocateAction Action = "relocate"
	// PublishAction is additionally required when moving private content to a public slot.
	PublishAction   Action = "publish"
	SignAction      Action = "sign"
	WorkerAction    Action = "worker"
	ReconcileAction Action = "reconcile"
	MultipartAction Action = "multipart"
)

// Target is a canonical persisted asset/owner reference, not client-supplied model fields.
type Target struct {
	Owner      OwnerRef
	Slot       string
	Asset      *Asset
	Attachment *Attachment
}

type Conversion struct {
	Label               string
	MaxWidth, MaxHeight int
	Format              ImageFormat
	Fit                 Fit
	Quality             int
	// Set groups recipes that show the same picture at different widths.
	Set string `json:",omitempty"`
	// Placeholder also stores a tiny preview to show while the image loads.
	Placeholder bool `json:",omitempty"`
}

// Distinct identifiers prevent an attachment ID from accidentally selecting an asset.
type AssetID string

type AttachmentID string

type JobID string

type UploadID string

type Revision int64

var idPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func (id AssetID) Valid() bool { return idPattern.MatchString(string(id)) }

func (id AttachmentID) Valid() bool { return idPattern.MatchString(string(id)) }

func (id JobID) Valid() bool { return idPattern.MatchString(string(id)) }

func (id UploadID) Valid() bool { return idPattern.MatchString(string(id)) }

func ParseAssetID(raw string) (AssetID, error) {
	id := AssetID(raw)
	if !id.Valid() {
		return "", fmt.Errorf("%w: asset id", ErrInvalid)
	}
	return id, nil
}

func ParseAttachmentID(raw string) (AttachmentID, error) {
	id := AttachmentID(raw)
	if !id.Valid() {
		return "", fmt.Errorf("%w: attachment id", ErrInvalid)
	}
	return id, nil
}

type Lifecycle string

const (
	Available Lifecycle = "available"
	Deleted   Lifecycle = "deleted"
)

// Lifecycle reports the persisted lifecycle of an asset. Staged bytes are not assets.
func (a Asset) Lifecycle() Lifecycle {
	if a.Deleted {
		return Deleted
	}
	return Available
}

type ImageFormat string

const (
	JPEG ImageFormat = "jpeg"
	PNG  ImageFormat = "png"
	WebP ImageFormat = "webp"
	AVIF ImageFormat = "avif"
)

type Fit string

const (
	FitInside Fit = "inside"
	FitCrop   Fit = "crop"
)

// ParseJobID validates a durable job identifier.
func ParseJobID(raw string) (JobID, error) {
	id := JobID(raw)
	if !id.Valid() {
		return "", fmt.Errorf("%w: job id", ErrInvalid)
	}
	return id, nil
}

// ParseUploadID validates a resumable upload session identifier.
func ParseUploadID(raw string) (UploadID, error) {
	id := UploadID(raw)
	if !id.Valid() {
		return "", fmt.Errorf("%w: upload id", ErrInvalid)
	}
	return id, nil
}

type ObjectState string

const (
	ObjectStaging   ObjectState = "staging"
	ObjectLive      ObjectState = "live"
	ObjectGarbage   ObjectState = "garbage"
	ObjectRemoved   ObjectState = "removed"
	ObjectProtected ObjectState = "protected"
)

// ObjectRecord reserves a key before I/O. WriteConfirmed records a successful
// exclusive Put. Unconfirmed keys may belong to another writer and must never
// be published or automatically deleted.
type ObjectRecord struct {
	Disk, Key            string
	State                ObjectState
	CreatedAt, NotBefore time.Time
	Attempts             int
	WriteConfirmed       bool
	ExpectedSHA256       string // Empty on rows migrated before confirmed writes.
}

type JobKind string

const (
	CompleteUploadJob JobKind = "complete_upload"
	GenerateJob       JobKind = "generate"
	PurgeJob          JobKind = "purge"
)

type JobState string

const (
	JobPending   JobState = "pending"
	JobRunning   JobState = "running"
	JobSucceeded JobState = "succeeded"
	JobFailed    JobState = "failed"
)

type Job struct {
	ID       JobID
	Kind     JobKind
	State    JobState
	AssetID  AssetID
	UploadID UploadID
	Revision Revision
	// Label is one recipe, or several separated by commas when one job makes
	// all thumbnails of an upload.
	Label string
	// Force applies to a GenerateJob without a label, which rebuilds the asset.
	Force                 bool `json:",omitempty"`
	Attempts, MaxAttempts int
	VerificationFailures  int `json:"VerificationFailures,omitempty"`
	RunAt, LeaseUntil     time.Time
	LeaseToken            string
	FailureCode           string
}

type UploadState string

const (
	UploadReceiving  UploadState = "receiving"
	UploadCompleting UploadState = "completing"
	UploadFinished   UploadState = "finished"
	UploadAborted    UploadState = "aborted"
)

type UploadPart struct {
	Number int
	Key    string
	Size   int64
	SHA256 string
}

type UploadSession struct {
	CompletionHash        string
	CompletionJob         JobID
	QueuedPlacement       string
	ResultAttachment      AttachmentID
	ID                    UploadID
	Actor                 Actor
	Owner                 OwnerRef
	Slot, Disk, Filename  string
	Size, PartSize        int64
	SHA256                string
	Parts                 []UploadPart
	State                 UploadState
	ExpiresAt, LeaseUntil time.Time
	LeaseToken            string
	Result                AssetID
}
