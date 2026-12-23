package media

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/nicolasvlachos/nvl-media/internal/filetype"
)

// FileInfo is derived from bytes read by the trusted service, not request MIME.
type FileInfo struct {
	Filename, MIME, SHA256 string
	Size                   int64
}

type UploadInput struct {
	Owner           OwnerRef
	Slot, Filename  string
	Body            io.Reader
	Presentation    Presentation
	Deduplicate     bool
	SkipConversions bool
	ExpectedSHA256  string
	ExpectedSize    int64
}

type preparedFile struct {
	file *os.File
	info FileInfo
	ext  string
}

func (p *preparedFile) close() { p.file.Close(); os.Remove(p.file.Name()) }

func validDigest(v string) bool {
	if len(v) != 64 || v != strings.ToLower(v) {
		return false
	}
	_, e := hex.DecodeString(v)
	return e == nil
}

func (s *Service) prepare(ctx context.Context, sl Slot, in UploadInput, opts uploadOptions) (result *preparedFile, err error) {
	if nilDependency(in.Body) || !filetype.ValidFilename(in.Filename) || in.ExpectedSize < 0 || in.ExpectedSHA256 != "" && !validDigest(in.ExpectedSHA256) {
		return nil, ErrInvalid
	}
	if err = validatePresentation(in.Presentation); err != nil {
		return nil, err
	}
	f, err := os.CreateTemp(s.tempDir, "nvl-media-*")
	if err != nil {
		return nil, err
	}
	defer func() {
		if result == nil {
			f.Close()
			os.Remove(f.Name())
		}
	}()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(contextReader{ctx, in.Body}, sl.MaxBytes+1))
	if err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, ErrLimit
	}
	if n > sl.MaxBytes {
		return nil, SizeError{sl.MaxBytes}
	}
	digest := hex.EncodeToString(h.Sum(nil))
	if in.ExpectedSize != 0 && in.ExpectedSize != n || in.ExpectedSHA256 != "" && in.ExpectedSHA256 != digest {
		return nil, ErrConflict
	}
	name := in.Filename
	if opts.mime != "" && filetype.NameExtension(name) == "" {
		name += "." + s.types.Extension(opts.mime)
	}
	mime, err := s.types.Detect(name, f, n)
	if err != nil {
		return nil, err
	}
	if opts.rename && allowed(sl, mime, n) {
		in.Filename = s.types.FitName(in.Filename, mime)
	}
	if !allowed(sl, mime, n) || !s.types.ValidName(in.Filename, mime) {
		return nil, fmt.Errorf("%w: unsupported bytes or mismatched extension (%s)", ErrInvalid, mime)
	}
	info := FileInfo{in.Filename, mime, digest, n}
	if _, err = f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	if sl.Accept != nil {
		if err = sl.Accept(ctx, info, contextReader{ctx, f}); err != nil {
			return nil, err
		}
		if _, err = f.Seek(0, io.SeekStart); err != nil {
			return nil, err
		}
	}
	scanStart := time.Now()
	err = s.scanner.Scan(ctx, contextReader{ctx, f})
	s.observe.emit(scanStart, Observation{Operation: "scan", Bytes: n}, err)
	if err != nil {
		return nil, err
	}
	if _, err = f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	return &preparedFile{f, info, s.types.Extension(mime)}, nil
}

func (s *Service) Upload(ctx context.Context, actor Actor, in UploadInput) (Asset, error) {
	a, _, err := s.upload(ctx, actor, in, nil, uploadOptions{})
	return a, err
}

type UploadResult struct {
	Asset      Asset
	Attachment Attachment
}

type Placement struct {
	Collection, Locale string
	Position           int
	PinRevision        bool
	Metadata           map[string]string
}

// UploadAndAttach publishes the new object and association in one repository
// transaction. A failed placement leaves only a journaled stage for recovery.
func (s *Service) UploadAndAttach(ctx context.Context, actor Actor, in UploadInput, placement Placement) (UploadResult, error) {
	a, u, e := s.upload(ctx, actor, in, &placement, uploadOptions{})
	return UploadResult{a, u}, e
}

// UploadAndReplaceSingle atomically uploads and replaces the placement in a
// single-file slot. Former assets remain in the library until explicitly deleted.
func (s *Service) UploadAndReplaceSingle(ctx context.Context, actor Actor, in UploadInput, placement Placement) (UploadResult, error) {
	a, u, e := s.upload(ctx, actor, in, &placement, uploadOptions{replace: true})
	return UploadResult{a, u}, e
}

type uploadOptions struct {
	replace  bool
	complete *completionClaim
	// Copy and Import transfer ownership. Public upload readers belong to the caller.
	source io.Closer
	// rename allows the detected type to correct a name chosen by a server.
	rename bool
	// mime is the known type of stored bytes, whose filename may have lost the
	// extension that identified them.
	mime string
}

func (s *Service) upload(ctx context.Context, actor Actor, in UploadInput, place *Placement, opts uploadOptions) (result Asset, _ Attachment, resultErr error) {
	if s.observe != nil {
		start := time.Now()
		defer func() { s.observe.emit(start, Observation{Operation: "upload", Bytes: result.Size}, resultErr) }()
	}
	if opts.source != nil {
		defer func() {
			if opts.source != nil {
				_ = opts.source.Close()
			}
		}()
	}
	replace, complete := opts.replace, opts.complete
	sl, e := s.owner(ctx, in.Owner, in.Slot)
	if e != nil {
		return Asset{}, Attachment{}, e
	}
	if e = s.allow(ctx, actor, UploadAction, Target{Owner: in.Owner, Slot: in.Slot}); e != nil {
		return Asset{}, Attachment{}, e
	}
	if replace && (place == nil || sl.MaxFiles != 1) {
		return Asset{}, Attachment{}, ErrInvalid
	}
	if in.Deduplicate && (!sl.Reusable || sl.Visibility != Public || sl.Accept != nil) {
		return Asset{}, Attachment{}, ErrInvalid
	}
	p, e := s.prepare(ctx, sl, in, opts)
	if e != nil {
		return Asset{}, Attachment{}, e
	}
	defer p.close()
	// Check the source before any storage write, deduplication or publication.
	if opts.source != nil {
		err := opts.source.Close()
		opts.source = nil
		if err != nil {
			return Asset{}, Attachment{}, err
		}
	}
	id, e := uuid()
	if e != nil {
		return Asset{}, Attachment{}, e
	}
	dir, e := folder(sl, in.Owner)
	if e != nil {
		return Asset{}, Attachment{}, e
	}
	d := s.disks[sl.Disk]
	now := s.now().Truncate(time.Microsecond)
	a := Asset{ID: AssetID(id), Disk: sl.Disk, Key: path.Join(d.Prefix, dir, id+"."+p.ext), Filename: p.info.Filename, MIME: p.info.MIME, Size: p.info.Size, SHA256: p.info.SHA256, Visibility: sl.Visibility, Reusable: sl.Reusable, Origin: in.Owner, OriginSlot: in.Slot, Uploader: actor, Revision: 1, CreatedAt: now, UpdatedAt: now, Presentation: in.Presentation.Clone(), Definitions: slices.Clone(sl.Conversions)}
	var candidates []Asset
	if in.Deduplicate {
		e = s.repo.Read(ctx, func(tx ReadTx) error {
			var err error
			candidates, err = tx.DigestCandidates(a.Disk, a.SHA256, 50)
			return err
		})
		if e != nil {
			return Asset{}, Attachment{}, e
		}
		for _, c := range candidates {
			if !compatibleDigest(c, a) || s.allow(ctx, actor, ReuseAction, Target{Owner: in.Owner, Slot: in.Slot, Asset: &c}) != nil {
				continue
			}
			if verifyObject(ctx, d.Store, c.Key, c.Size, c.SHA256) != nil {
				continue
			}
			var checked replaySource
			if replace {
				checked, e = s.verifyReplay(ctx, actor, c, sl, attachInput(in, c.ID, *place))
				if e != nil {
					return Asset{}, Attachment{}, e
				}
			}
			var reused Asset
			var attachment Attachment
			added := func(v Asset) Event {
				return Event{Kind: EventAdded, Actor: actor, Owner: in.Owner, Slot: in.Slot, Asset: v.Summary(), Attachment: attachment.ID, Reused: true}
			}
			e = s.updateWithEvents(ctx, func(ctx context.Context, tx WriteTx) error {
				cur, err := tx.Asset(c.ID)
				if err != nil {
					return err
				}
				if !compatibleDigest(cur, a) || cur.Revision != c.Revision || cur.Key != c.Key {
					return ErrStale
				}
				if err = s.owners.Admit(ctx, in.Owner); err != nil {
					return err
				}
				if err = s.allow(ctx, actor, UploadAction, Target{Owner: in.Owner, Slot: in.Slot}); err != nil {
					return err
				}
				if err = s.allow(ctx, actor, ReuseAction, Target{Owner: in.Owner, Slot: in.Slot, Asset: &cur}); err != nil {
					return err
				}
				if checked.revision != 0 {
					u, err := tx.Attachment(checked.attachment)
					if errors.Is(err, ErrNotFound) {
						return ErrStale
					}
					if err != nil {
						return err
					}
					if u.AssetID != cur.ID || u.PinnedRevision != checked.revision || u.Owner != in.Owner || u.Slot != in.Slot {
						return ErrStale
					}
				}
				effective := cur
				if place != nil {
					attachment, err = s.attachTx(ctx, tx, actor, sl, attachInput(in, cur.ID, *place), replace, true)
					if err != nil {
						return err
					}
					// An explicit byte replacement cannot succeed by replaying
					// a pin that still serves a different historical source.
					if attachment.PinnedRevision != 0 && attachment.PinnedRevision != cur.Revision {
						pinned, err := tx.Revision(cur.ID, attachment.PinnedRevision)
						if err != nil {
							return err
						}
						effective = pinned
						if replace && (checked.attachment != attachment.ID || checked.key != pinned.Key || checked.revision != attachment.PinnedRevision || !sameSourceBytes(pinned, cur)) {
							return ErrConflict
						}
					}
				}
				if err = s.enqueueMissingConversions(tx, effective, sl, in.SkipConversions); err != nil {
					return err
				}
				reused = cur.Clone()
				if err = s.finishUploadSession(ctx, tx, complete, cur.ID, attachment.ID); err != nil {
					return err
				}
				return s.beforeCommitTx(ctx, added(reused))
			})
			if e == nil {
				s.emit(ctx, added(reused))
				return reused, attachment.Clone(), nil
			}
			return Asset{}, Attachment{}, e
		}
	}
	if e = s.stageWrite(ctx, a.Disk, a.Key, p.file, a.Size, a.MIME, a.SHA256); e != nil {
		return Asset{}, Attachment{}, e
	}
	var attachment Attachment
	added := func(v Asset) Event {
		return Event{Kind: EventAdded, Actor: actor, Owner: in.Owner, Slot: in.Slot, Asset: v.Summary(), Attachment: attachment.ID}
	}
	e = s.updateWithEvents(ctx, func(ctx context.Context, tx WriteTx) error {
		if err := s.owners.Admit(ctx, in.Owner); err != nil {
			return err
		}
		if err := s.allow(ctx, actor, UploadAction, Target{Owner: in.Owner, Slot: in.Slot}); err != nil {
			return err
		}
		if err := s.publishObject(tx, a.Disk, a.Key); err != nil {
			return err
		}
		if err := tx.InsertAsset(a); err != nil {
			return err
		}
		if err := tx.InsertRevision(a); err != nil {
			return err
		}
		if err := s.enqueueConversions(tx, a, sl, in.SkipConversions); err != nil {
			return err
		}
		if place != nil {
			var err error
			attachment, err = s.attachTx(ctx, tx, actor, sl, attachInput(in, a.ID, *place), replace, true)
			if err != nil {
				return err
			}
		}
		if err := s.finishUploadSession(ctx, tx, complete, a.ID, attachment.ID); err != nil {
			return err
		}
		return s.beforeCommitTx(ctx, added(a))
	})
	if e != nil {
		return Asset{}, Attachment{}, fmt.Errorf("publish asset; stage retained for reconciliation: %w", e)
	}
	s.emit(ctx, added(a))
	return a.Clone(), attachment.Clone(), nil
}

func attachInput(in UploadInput, id AssetID, p Placement) AttachInput {
	return AttachInput{Owner: in.Owner, Slot: in.Slot, AssetID: id, Collection: p.Collection, Locale: p.Locale, Position: p.Position, PinRevision: p.PinRevision, Metadata: p.Metadata}
}

type replaySource struct {
	attachment AttachmentID
	key        string
	revision   Revision
}

func sameSourceBytes(pinned, current Asset) bool {
	return pinned.ID == current.ID && !pinned.Deleted && pinned.Disk == current.Disk && pinned.Visibility == current.Visibility && pinned.Origin == current.Origin && pinned.OriginSlot == current.OriginSlot && pinned.SHA256 == current.SHA256 && pinned.Size == current.Size && pinned.MIME == current.MIME
}

// verifyReplay checks the actual object served by an existing pin. The write
// transaction repeats placement authorization and checks this identity again.
func (s *Service) verifyReplay(ctx context.Context, actor Actor, c Asset, sl Slot, in AttachInput) (replaySource, error) {
	var result replaySource
	if err := validatePlacement(&in, sl, true); err != nil {
		return result, err
	}
	err := s.repo.Read(ctx, func(tx ReadTx) error {
		rows, err := tx.Slot(in.Owner, in.Slot)
		if err != nil {
			return err
		}
		for _, u := range rows {
			if u.AssetID != c.ID || u.Collection != in.Collection || u.Locale != in.Locale || u.PinnedRevision == 0 || u.PinnedRevision == c.Revision {
				continue
			}
			target := Target{Owner: in.Owner, Slot: in.Slot, Asset: &c, Attachment: &u}
			if err = s.allow(ctx, actor, AttachAction, target); err != nil {
				return err
			}
			if err = s.allow(ctx, actor, ReuseAction, target); err != nil {
				return err
			}
			pinned, err := tx.Revision(c.ID, u.PinnedRevision)
			if err != nil {
				return err
			}
			if pinned.Revision != u.PinnedRevision || !sameSourceBytes(pinned, c) {
				return ErrConflict
			}
			result = replaySource{u.ID, pinned.Key, u.PinnedRevision}
			break
		}
		return nil
	})
	if err == nil && result.revision != 0 {
		err = verifyObject(ctx, s.disks[c.Disk].Store, result.key, c.Size, c.SHA256)
	}
	return result, err
}

func compatibleDigest(a, b Asset) bool {
	return !a.Deleted && a.Reusable && a.Visibility == Public && a.Disk == b.Disk && a.SHA256 == b.SHA256 && a.MIME == b.MIME && a.Size == b.Size && slices.Equal(a.Definitions, b.Definitions)
}

func verifyObject(ctx context.Context, store Store, key string, size int64, digest string) error {
	h := sha256.New()
	if err := readExactObject(ctx, store, key, size, h); err != nil {
		return err
	}
	if hex.EncodeToString(h.Sum(nil)) != digest {
		return ErrConflict
	}
	return nil
}

func readExactObject(ctx context.Context, store Store, key string, size int64, dst io.Writer) error {
	r, e := openObject(ctx, store, key)
	if e != nil {
		return e
	}
	n, e := io.Copy(dst, io.LimitReader(contextReader{ctx, r}, size+1))
	closeErr := r.Close()
	if e != nil {
		return e
	}
	if n != size {
		return ErrConflict
	}
	return closeErr
}
