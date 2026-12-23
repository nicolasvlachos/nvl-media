package media

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"maps"
	"net/url"
	"reflect"
	"time"

	"github.com/nicolasvlachos/nvl-media/internal/filetype"
)

type Service struct {
	observe      observer
	repo         Repository
	auth         Authorizer
	owners       OwnerResolver
	scanner      Scanner
	processor    Processor
	tempDir      string
	disks        map[string]Disk
	slots        map[string]map[string]Slot
	clock        func() time.Time
	stageTTL     time.Duration
	grace        time.Duration
	workLease    time.Duration
	stagingDisk  string
	types        filetype.Set
	onEvent      func(context.Context, Event)
	beforeCommit func(context.Context, Event) error
	fetcher      Fetcher
}

func New(c Config) (*Service, error) {
	if nilDependency(c.Repo) || nilDependency(c.Auth) || nilDependency(c.Owners) || nilDependency(c.Scanner) {
		return nil, fmt.Errorf("%w: repository, authorization, owner admission and scanner required", ErrInvalid)
	}
	if len(c.Disks) == 0 || len(c.Slots) == 0 {
		return nil, fmt.Errorf("%w: at least one disk and owner slot required", ErrInvalid)
	}
	if nilDependency(c.Processor) {
		c.Processor = nil
	}
	s := &Service{repo: c.Repo, auth: c.Auth, owners: c.Owners, scanner: c.Scanner, processor: c.Processor, tempDir: c.TempDir, disks: map[string]Disk{}, slots: map[string]map[string]Slot{}}
	custom := make([]filetype.Type, len(c.Types))
	for i, v := range c.Types {
		custom[i] = filetype.Type(v)
	}
	var err error
	if s.types, err = filetype.New(custom); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	s.onEvent = c.OnEvent
	if c.BeforeCommit != nil {
		if _, ok := c.Repo.(EventTransactions); !ok {
			return nil, fmt.Errorf("%w: BeforeCommit requires a repository with EventTransactions", ErrInvalid)
		}
		s.beforeCommit = c.BeforeCommit
		s.repo = hookedRepository{c.Repo}
	}
	if !nilDependency(c.Fetcher) {
		s.fetcher = c.Fetcher
	}
	s.clock = c.Clock
	if s.clock == nil {
		s.clock = time.Now
	}
	s.stageTTL = c.StageTTL
	if s.stageTTL == 0 {
		s.stageTTL = time.Hour
	}
	s.grace = c.ThumbnailGrace
	if s.grace == 0 {
		s.grace = 24 * time.Hour
	}
	s.workLease = c.WorkLease
	if s.workLease == 0 {
		s.workLease = 5 * time.Minute
	}
	if s.grace < 0 || s.stageTTL < time.Second || s.stageTTL > 24*time.Hour || s.workLease < time.Second || s.workLease > time.Hour {
		return nil, ErrInvalid
	}
	for k, d := range c.Disks {
		if !validToken(k) || nilDependency(d.Store) || !safePath(d.Prefix) || (!d.AllowPublic && !d.AllowPrivate) || (d.AllowPrivate && !d.PhysicallyPrivate) {
			return nil, fmt.Errorf("%w: disk %q", ErrInvalid, k)
		}
		if d.AllowAnonymousRead && (!d.AllowPublic || d.AllowPrivate) {
			return nil, fmt.Errorf("%w: anonymous reads require a public-only disk %q", ErrInvalid, k)
		}
		if d.PublicBaseURL != "" {
			u, e := url.Parse(d.PublicBaseURL)
			if e != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Opaque != "" || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" || !d.AllowPublic || d.AllowPrivate {
				return nil, ErrInvalid
			}
		}
		if d.MaximumTTL < 0 || d.MaximumTTL > time.Hour {
			return nil, ErrInvalid
		}
		if d.AllowProviderLinks {
			if _, ok := d.Store.(ProviderSigner); !ok {
				return nil, ErrInvalid
			}
		}
		s.disks[k] = d
	}
	if c.StagingDisk != "" {
		d, ok := s.disks[c.StagingDisk]
		if !ok || !d.PhysicallyPrivate || !d.AllowPrivate || d.AllowPublic || d.PublicBaseURL != "" || d.AllowProviderLinks {
			return nil, ErrInvalid
		}
		s.stagingDisk = c.StagingDisk
	}
	for kind, slots := range c.Slots {
		if !validToken(kind) || len(slots) == 0 {
			return nil, ErrInvalid
		}
		s.slots[kind] = map[string]Slot{}
		for _, sl := range slots {
			d, ok := s.disks[sl.Disk]
			if !ok || !validToken(sl.Name) || !permits(d, sl.Visibility) || (sl.Visibility == Private && sl.Reusable) || sl.MaxFiles < 0 || sl.MaxBytes <= 0 || sl.MaxBytes > 1<<30 || len(sl.MIMEs) == 0 {
				return nil, fmt.Errorf("%w: slot %q", ErrInvalid, sl.Name)
			}
			if _, err := folder(sl, OwnerRef{kind, "example"}); err != nil {
				return nil, err
			}
			if _, ok := s.slots[kind][sl.Name]; ok {
				return nil, fmt.Errorf("%w: duplicate slot", ErrInvalid)
			}
			mimes := map[string]bool{}
			for _, m := range sl.MIMEs {
				if s.types.Extension(m) == "" || mimes[m] {
					return nil, fmt.Errorf("%w: unsupported MIME %q", ErrInvalid, m)
				}
				if len(sl.Conversions) > 0 && isImage(m) {
					if v, ok := s.processor.(ConversionInputValidator); ok && v.ValidateInput(m) != nil {
						return nil, fmt.Errorf("%w: processor cannot convert %s in %s/%s", ErrInvalid, m, kind, sl.Name)
					}
				}
				mimes[m] = true
			}
			if sl.AutoConvert && len(sl.Conversions) == 0 {
				return nil, fmt.Errorf("%w: auto conversion without recipes in %s/%s", ErrInvalid, kind, sl.Name)
			}
			if len(sl.Conversions) > 0 && s.processor == nil {
				return nil, fmt.Errorf("%w: processor required for conversions in %s/%s", ErrInvalid, kind, sl.Name)
			}
			seen := map[string]bool{}
			for _, v := range sl.Conversions {
				if !validConversion(v) || seen[v.Label] {
					return nil, fmt.Errorf("%w: conversion", ErrInvalid)
				}
				if s, ok := s.processor.(ConversionValidator); ok {
					if err := s.ValidateConversion(v); err != nil {
						return nil, fmt.Errorf("%w: conversion %s/%s/%s: %v", ErrInvalid, kind, sl.Name, v.Label, err)
					}
				}
				seen[v.Label] = true
			}
			for label, link := range sl.Fallbacks {
				if label != "" && !seen[label] || !validFallback(link) {
					return nil, fmt.Errorf("%w: fallback %q in %s/%s", ErrInvalid, label, kind, sl.Name)
				}
			}
			sl.Fallbacks = maps.Clone(sl.Fallbacks)
			sl.MIMEs = append([]string(nil), sl.MIMEs...)
			sl.Conversions = append([]Conversion(nil), sl.Conversions...)
			s.slots[kind][sl.Name] = sl
		}
	}
	if c.Observe != nil {
		s.observe = c.Observe
		s.repo = measuredRepository{s.repo, s.observe}
		for name, d := range s.disks {
			d.Store = measuredStore{d.Store, s.observe}
			s.disks[name] = d
		}
	}
	return s, nil
}

// A Go interface containing a typed nil is not a usable dependency.
func nilDependency(v any) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Map, reflect.Slice, reflect.Chan, reflect.Func:
		return rv.IsNil()
	}
	return false
}

func (s *Service) owner(ctx context.Context, o OwnerRef, slot string) (Slot, error) {
	if !validOwner(o) || !validToken(slot) {
		return Slot{}, ErrInvalid
	}
	sl, ok := s.slots[o.Type][slot]
	if !ok {
		return Slot{}, ErrNotFound
	}
	if err := s.owners.Admit(ctx, o); err != nil {
		return Slot{}, err
	}
	return sl, nil
}

func (s *Service) allow(ctx context.Context, a Actor, op Action, t Target) error {
	if !a.Valid() {
		return ErrForbidden
	}
	if t.Asset != nil {
		copy := t.Asset.Clone()
		t.Asset = &copy
	}
	if t.Attachment != nil {
		c := t.Attachment.Clone()
		t.Attachment = &c
	}
	return s.auth.Authorize(ctx, a, op, t)
}

func uuid() (string, error) {
	var bytes [16]byte
	if _, err := rand.Read(bytes[:]); err != nil {
		return "", err
	}
	bytes[6] = (bytes[6] & 15) | 64
	bytes[8] = (bytes[8] & 63) | 128
	h := hex.EncodeToString(bytes[:])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:], nil
}

type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}

// openObject rejects malformed adapter responses before the service consumes a
// reader. Keep infrastructure errors distinct from missing published assets.
func openObject(ctx context.Context, store Store, key string) (io.ReadCloser, error) {
	body, err := store.Open(ctx, key)
	if err != nil {
		if !nilDependency(body) {
			_ = body.Close()
		}
		return nil, err
	}
	if nilDependency(body) {
		return nil, fmt.Errorf("storage adapter returned no body")
	}
	return body, nil
}

func (s *Service) Detach(ctx context.Context, actor Actor, o OwnerRef, slot string, attachmentID AttachmentID) error {
	if _, err := s.owner(ctx, o, slot); err != nil {
		return err
	}
	return s.updateOwner(ctx, func(ctx context.Context, tx WriteTx) error {
		items, err := tx.Slot(o, slot)
		if err != nil {
			return err
		}
		for _, u := range items {
			if u.ID == attachmentID {
				return s.detachTx(ctx, tx, actor, u)
			}
		}
		return ErrNotFound
	})
}

func (s *Service) Usages(ctx context.Context, actor Actor, id AssetID) ([]Attachment, error) {
	var out []Attachment
	err := s.repo.Read(ctx, func(tx ReadTx) error {
		a, err := tx.Asset(id)
		if err != nil {
			return err
		}
		if a.Deleted {
			return ErrNotFound
		}
		if err = s.allow(ctx, actor, UsagesAction, Target{Owner: a.Origin, Slot: a.OriginSlot, Asset: &a}); err != nil {
			return err
		}
		out, err = tx.Usages(id)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Service) ListSlot(ctx context.Context, actor Actor, o OwnerRef, slot string) ([]Attachment, error) {
	if _, err := s.owner(ctx, o, slot); err != nil {
		return nil, err
	}
	rows, _, _, err := s.readSlot(ctx, actor, o, slot, false)
	return rows, err
}

// updateOwner permits relational placement changes and publication
// intents to participate in a host transaction. Pass the savepoint context
// through to owner and policy checks, which may use the host database.
func (s *Service) updateOwner(ctx context.Context, fn func(context.Context, WriteTx) error) error {
	if r, ok := s.repo.(OwnerTransactions); ok {
		return r.UpdateOwner(ctx, fn)
	}
	return s.repo.Update(ctx, func(tx WriteTx) error { return fn(ctx, tx) })
}

// updateWithEvents is for a change that BeforeCommit must hear about and that
// cannot join a host transaction.
func (s *Service) updateWithEvents(ctx context.Context, fn func(context.Context, WriteTx) error) error {
	if r, ok := s.repo.(EventTransactions); ok && s.beforeCommit != nil {
		return r.UpdateWithEvents(ctx, fn)
	}
	return s.repo.Update(ctx, func(tx WriteTx) error { return fn(ctx, tx) })
}
