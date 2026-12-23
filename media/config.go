package media

import (
	"context"
	"fmt"
	"io"
	"maps"
	"net/url"
	"regexp"
	"strings"
	"time"
)

var token = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)

func validToken(s string) bool { return token.MatchString(s) }

func validOwner(o OwnerRef) bool { return validToken(o.Type) && validToken(o.ID) }

type Disk struct {
	Store        Store
	Prefix       string
	AllowPublic  bool
	AllowPrivate bool
	// AllowAnonymousRead allows application-mediated public delivery only.
	// It never bypasses private visibility.
	AllowAnonymousRead bool
	// PhysicallyPrivate is a host assertion, not a bucket inspection.
	PhysicallyPrivate  bool
	PublicBaseURL      string
	AllowProviderLinks bool
	MaximumTTL         time.Duration
}

type Slot struct {
	Name        string
	Disk        string
	Folder      string // literal relative path, or {model_type}/{model_id}/{slot}
	Visibility  Visibility
	Reusable    bool
	MaxFiles    int // 0 means unlimited
	MaxBytes    int64
	MIMEs       []string
	Conversions []Conversion
	AutoConvert bool
	Accept      func(context.Context, FileInfo, io.Reader) error
	// Fallbacks maps a conversion label to a placeholder picture, for use
	// while a slot is empty or the conversion is not ready. The "" entry
	// covers the original and any label without its own. Each is an HTTPS URL
	// or a path starting with "/". See SlotHandle.URL.
	Fallbacks map[string]string
}

// FileType registers a format that the built-in types do not cover. A slot
// must still list its MIME. Browsers always download registered types.
type FileType struct {
	MIME string
	// Extensions are lowercase and have no dot. New objects use the first.
	Extensions []string
	// Match confirms the format from the first 512 bytes or fewer. It only
	// runs when the filename has one of the extensions.
	Match func(header []byte) bool
}

type Config struct {
	// Observe is optional. It must be concurrency-safe, non-blocking and must
	// not call back into the service. Panics from the exporter are isolated.
	Observe   func(Observation)
	Disks     map[string]Disk
	Slots     map[string][]Slot
	Repo      Repository
	Auth      Authorizer
	Owners    OwnerResolver
	Scanner   Scanner
	Processor Processor
	TempDir   string
	Clock     func() time.Time
	StageTTL  time.Duration
	// ThumbnailGrace is how long a rebuild keeps replaced thumbnails, because
	// pages and caches may still link to them. It defaults to 24 hours. Use a
	// longer period than your CDN caches them.
	ThumbnailGrace time.Duration
	WorkLease      time.Duration
	StagingDisk    string
	// Types adds formats to the built-in ones.
	Types []FileType
	// OnEvent is optional. It runs after each change commits and before the
	// operation returns, so it must be quick and safe for concurrent use. An
	// event is lost if the process stops first. Do not rely on it for billing
	// or other work that must happen exactly once.
	OnEvent func(context.Context, Event)
	// BeforeCommit is optional. It runs inside the transaction of each upload,
	// replacement, deletion, attachment and detachment, and an error undoes
	// that change. Use its context to store a row together with the change.
	// Media holds its write lock meanwhile, so do nothing slow, and do not call
	// the service: it returns ErrConflict. Unlike OnEvent, it is not told about
	// conversions, a panic is not contained, and Repo must implement
	// EventTransactions.
	BeforeCommit func(context.Context, Event) error
	// Fetcher enables Import.
	Fetcher Fetcher
}

func safePath(p string) bool {
	if p == "" {
		return true
	}
	for _, part := range strings.Split(p, "/") {
		if !validToken(part) {
			return false
		}
	}
	return true
}

func folder(s Slot, o OwnerRef) (string, error) {
	p := strings.NewReplacer("{model_type}", o.Type, "{model_id}", o.ID, "{slot}", s.Name).Replace(s.Folder)
	if !safePath(p) {
		return "", fmt.Errorf("%w: folder template or owner", ErrInvalid)
	}
	return p, nil
}

func permits(d Disk, v Visibility) bool {
	return v == Public && d.AllowPublic || v == Private && d.AllowPrivate && d.PhysicallyPrivate
}

func allowed(s Slot, m string, size int64) bool {
	if size <= 0 || size > s.MaxBytes {
		return false
	}
	for _, v := range s.MIMEs {
		if m == v {
			return true
		}
	}
	return false
}

func validFallback(link string) bool {
	u, err := url.Parse(link)
	if err != nil || len(link) > 2048 || strings.ContainsAny(link, " \\\"'<>") || u.User != nil || u.Opaque != "" {
		return false
	}
	return u.Scheme == "https" && u.Hostname() != "" || u.Scheme == "" && u.Host == "" && strings.HasPrefix(link, "/") && !strings.HasPrefix(link, "//")
}

func isImage(m string) bool { return strings.HasPrefix(m, "image/") }

func (s *Service) convertible(mime string) bool {
	if isImage(mime) {
		return true
	}
	p, ok := s.processor.(SourceProcessor)
	return ok && p.SupportsSource(mime)
}

// SlotDescription exposes only the upload and relationship constraints, never
// physical disks, path templates, callbacks or infrastructure credentials.
type SlotDescription struct {
	Name             string     `json:"name"`
	Visibility       Visibility `json:"visibility"`
	Reusable         bool       `json:"reusable"`
	MaxFiles         int        `json:"max_files"`
	MaxBytes         int64      `json:"max_bytes"`
	MIMEs            []string   `json:"mimes"`
	ConversionLabels []string   `json:"conversion_labels"`
	// ConversionMIMEs lists the accepted types that can have thumbnails.
	ConversionMIMEs []string `json:"conversion_mimes"`
	AutoConvert     bool     `json:"auto_convert"`
	Multipart       bool     `json:"multipart"`
	// FallbackURLs are keyed by conversion label. The "" key is the default.
	FallbackURLs map[string]string `json:"fallback_urls,omitempty"`
}

func (s *Service) DescribeSlot(ctx context.Context, actor Actor, o OwnerRef, slot string) (SlotDescription, error) {
	sl, e := s.owner(ctx, o, slot)
	if e != nil {
		return SlotDescription{}, e
	}
	if e = s.allow(ctx, actor, ViewAction, Target{Owner: o, Slot: slot}); e != nil {
		return SlotDescription{}, e
	}
	d := SlotDescription{Name: sl.Name, Visibility: sl.Visibility, Reusable: sl.Reusable, MaxFiles: sl.MaxFiles, MaxBytes: sl.MaxBytes, MIMEs: append([]string(nil), sl.MIMEs...), ConversionLabels: []string{}, ConversionMIMEs: []string{}, AutoConvert: sl.AutoConvert, Multipart: s.stagingDisk != "", FallbackURLs: maps.Clone(sl.Fallbacks)}
	for _, c := range sl.Conversions {
		d.ConversionLabels = append(d.ConversionLabels, c.Label)
	}
	for _, mime := range sl.MIMEs {
		if len(sl.Conversions) > 0 && s.convertible(mime) {
			d.ConversionMIMEs = append(d.ConversionMIMEs, mime)
		}
	}
	return d, nil
}

// Validate checks configuration without connecting to external services.
func (c Config) Validate() error { _, err := New(c); return err }
