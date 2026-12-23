package media

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"path"
	"strings"
	"time"
)

type DownloadRequest struct {
	Owner        OwnerRef     `json:"owner"`
	Slot         string       `json:"slot"`
	AssetID      AssetID      `json:"asset_id"`
	AttachmentID AttachmentID `json:"attachment_id,omitempty"`
	Label        string       `json:"variation,omitempty"`
	// Library selects the current source of a reusable public asset at its
	// origin Owner and Slot, regardless of placements and pins. It requires
	// AssetID without AttachmentID, and LibraryAction plus DownloadAction.
	Library bool `json:"library,omitempty"`
}

type Download struct {
	Body                 io.ReadCloser
	Filename, MIME, ETag string
	Size                 int64
	Revision             Revision
	Visibility           Visibility
}

type resolvedDownload struct {
	current                   Asset
	version                   Asset
	disk                      Disk
	key, mime, filename, etag string
	size                      int64
	request                   DownloadRequest
	attachment                *Attachment
}

func (s *Service) resolveDownload(ctx context.Context, actor *Actor, in DownloadRequest) (resolvedDownload, error) {
	sl, e := s.owner(ctx, in.Owner, in.Slot)
	if e != nil {
		return resolvedDownload{}, e
	}
	if in.Label != "" && !validToken(in.Label) {
		return resolvedDownload{}, ErrInvalid
	}
	if in.Library {
		if in.AttachmentID != "" {
			return resolvedDownload{}, ErrInvalid
		}
		if actor != nil {
			if e = s.allow(ctx, *actor, LibraryAction, Target{Owner: in.Owner}); e != nil {
				return resolvedDownload{}, e
			}
		}
	}
	var result resolvedDownload
	e = s.repo.Read(ctx, func(tx ReadTx) error {
		var selected *Attachment
		if in.AttachmentID != "" {
			if !in.AttachmentID.Valid() {
				return ErrInvalid
			}
			u, e := tx.Attachment(in.AttachmentID)
			if e != nil {
				return e
			}
			if u.Owner != in.Owner || u.Slot != in.Slot || in.AssetID != "" && u.AssetID != in.AssetID {
				return ErrNotFound
			}
			in.AssetID = u.AssetID
			selected = &u
		}
		if !in.AssetID.Valid() {
			return ErrInvalid
		}
		a, e := tx.Asset(in.AssetID)
		if e != nil {
			return e
		}
		if a.Deleted {
			return ErrNotFound
		}
		if in.Library && (!a.Reusable || a.Visibility != Public || a.Origin != in.Owner || a.OriginSlot != in.Slot) {
			return ErrNotFound
		}
		if selected == nil && !in.Library {
			rows, e := tx.Usages(a.ID)
			if e != nil {
				return e
			}
			for _, u := range rows {
				if u.Owner != in.Owner || u.Slot != in.Slot {
					continue
				}
				if selected != nil {
					return ErrConflict
				}
				copy := u
				selected = &copy
			}
			if selected == nil && (!a.Reusable || a.Origin != in.Owner || a.OriginSlot != in.Slot) {
				return ErrNotFound
			}
		}
		version := a.Clone()
		if selected != nil {
			in.AttachmentID = selected.ID
			if selected.PinnedRevision > 0 && selected.PinnedRevision != a.Revision {
				version, e = tx.Revision(a.ID, selected.PinnedRevision)
				if e != nil {
					return e
				}
			}
			version, e = selected.effective(version, s.types)
			if e != nil {
				return e
			}
		}
		if !compatibleSlot(version, sl) || a.Visibility != version.Visibility {
			return ErrForbidden
		}
		if actor != nil {
			if e = s.allow(ctx, *actor, DownloadAction, Target{Owner: in.Owner, Slot: in.Slot, Asset: &a, Attachment: selected}); e != nil {
				return e
			}
		}
		disk, ok := s.disks[version.Disk]
		if !ok || !permits(disk, version.Visibility) {
			return ErrForbidden
		}
		result = resolvedDownload{current: a, version: version, disk: disk, key: version.Key, mime: version.MIME, filename: version.Filename, etag: version.SHA256, size: version.Size, request: in, attachment: selected}
		if in.Label != "" {
			rows, e := tx.Variations(a.ID)
			if e != nil {
				return e
			}
			found := false
			for _, v := range rows {
				if v.Label == in.Label && v.SourceRevision == version.Revision {
					result.key = v.Key
					result.mime = v.MIME
					result.size = v.Size
					result.etag = string(v.AssetID) + "-" + fmt.Sprint(v.SourceRevision) + "-" + path.Base(v.Key)
					result.filename = strings.TrimSuffix(version.Filename, path.Ext(version.Filename)) + "-" + v.Label + "." + s.types.Extension(v.MIME)
					found = true
					break
				}
			}
			if !found {
				return ErrNotFound
			}
		}
		return nil
	})
	return result, e
}

func openResolved(ctx context.Context, r resolvedDownload) (Download, error) {
	body, e := openObject(ctx, r.disk.Store, r.key)
	if e != nil {
		return Download{}, e
	}
	return Download{Body: body, Filename: r.filename, MIME: r.mime, ETag: r.etag, Size: r.size, Revision: r.version.Revision, Visibility: r.version.Visibility}, nil
}

// OpenPublicDownload is explicitly anonymous public delivery. It is not
// an authentication fallback. The disk must opt in and the request must
// name a currently attached public asset; staged/unattached bytes are hidden.
func (s *Service) OpenPublicDownload(ctx context.Context, in DownloadRequest) (Download, error) {
	if in.AttachmentID == "" {
		return Download{}, ErrNotFound
	}
	r, e := s.resolveDownload(ctx, nil, in)
	if e != nil {
		return Download{}, e
	}
	if !r.disk.AllowAnonymousRead || r.version.Visibility != Public || r.disk.AllowPrivate {
		return Download{}, ErrNotFound
	}
	return openResolved(ctx, r)
}

func (s *Service) OpenDownload(ctx context.Context, actor Actor, in DownloadRequest) (Download, error) {
	r, e := s.resolveDownload(ctx, &actor, in)
	if e != nil {
		return Download{}, e
	}
	return openResolved(ctx, r)
}

// Open is a convenience for callers who do not need headers or an exact placement.
func (s *Service) Open(ctx context.Context, actor Actor, o OwnerRef, slot string, id AssetID, label string) (io.ReadCloser, string, error) {
	r, e := s.OpenDownload(ctx, actor, DownloadRequest{Owner: o, Slot: slot, AssetID: id, Label: label})
	return r.Body, r.MIME, e
}

// ProviderSigner is optional. Provider grants cannot be recalled by this package
// and are disabled unless the disk explicitly opts into them.
type ProviderSigner interface {
	PresignGet(context.Context, string, time.Duration) (string, error)
}

func (s *Service) ProviderURL(ctx context.Context, actor Actor, in DownloadRequest, ttl time.Duration) (string, error) {
	r, e := s.resolveDownload(ctx, &actor, in)
	if e != nil {
		return "", e
	}
	if !r.disk.AllowProviderLinks || ttl < time.Second || ttl > r.disk.maxTTL() {
		return "", ErrForbidden
	}
	if e = s.allow(ctx, actor, SignAction, Target{Owner: in.Owner, Slot: in.Slot, Asset: &r.current, Attachment: r.attachment}); e != nil {
		return "", e
	}
	signer, ok := underlyingStore(r.disk.Store).(ProviderSigner)
	if !ok {
		return "", ErrInvalid
	}
	return signer.PresignGet(ctx, r.key, ttl)
}

func (d Disk) maxTTL() time.Duration {
	if d.MaximumTTL == 0 {
		return 5 * time.Minute
	}
	return d.MaximumTTL
}

func (s *Service) DirectURL(ctx context.Context, actor Actor, in DownloadRequest) (string, error) {
	r, e := s.resolveDownload(ctx, &actor, in)
	if e != nil {
		return "", e
	}
	if r.version.Visibility != Public || r.disk.PublicBaseURL == "" {
		return "", ErrForbidden
	}
	u, e := url.Parse(r.disk.PublicBaseURL)
	if e != nil {
		return "", ErrInvalid
	}
	return u.JoinPath(strings.Split(r.key, "/")...).String(), nil
}
