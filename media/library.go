package media

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"regexp"
	"slices"
	"time"
)

// LibraryAction authorizes browsing reusable public assets originating at
// one owner. It does not imply the global CatalogAction or any asset grant.
const LibraryAction Action = "library"

// LibraryOrder selects the sort. Ties use ascending asset ID.
type LibraryOrder string

const (
	LibraryByID   LibraryOrder = "id"
	LibraryByName LibraryOrder = "name"
	LibraryOldest LibraryOrder = "oldest"
	LibraryNewest LibraryOrder = "newest"
)

// LibraryFilter limits a page to matching assets. From is inclusive, Before
// exclusive. Order defaults to LibraryByID. After is LibraryPage.Next from
// the previous page with the same scope, filters and order.
type LibraryFilter struct {
	Text, Tag, MIME string
	Order           LibraryOrder
	From, Before    time.Time
	Unused          bool
	Limit           int
	After           LibraryCursor
}

// LibraryItem is one reusable public asset. Origin and Slot are the scope to
// use with DownloadRequest.Library. Variations belong to Asset.Revision.
type LibraryItem struct {
	Asset      Summary
	Origin     OwnerRef
	Slot       string
	Variations []VariationSummary
}

// LibraryPage has an empty Next on the last page.
type LibraryPage struct {
	Items []LibraryItem
	Next  LibraryCursor
}

// LibraryRows holds matching assets in order and the variations generated
// from their current revisions.
type LibraryRows struct {
	Assets     []Asset
	Variations []Variation
}

// LibraryReader is an optional read-transaction capability. Apply the origin
// and filter predicates before ordering and returning at most Limit+1 assets
// after the given position. Ignore filter.After, which is already decoded.
// Variations are required only for the first Limit assets.
type LibraryReader interface {
	Library(origins []OwnerRef, filter LibraryFilter, after *LibraryPosition) (LibraryRows, error)
}

// SearchLibrary receives the tenant's origin owners from trusted host policy.
// Use a dedicated library owner per tenant to keep the scope bounded.
func (s *Service) SearchLibrary(ctx context.Context, actor Actor, origins []OwnerRef, f LibraryFilter) (LibraryPage, error) {
	if f.Limit == 0 {
		f.Limit = 30
	}
	if len(origins) == 0 {
		return LibraryPage{}, ErrForbidden
	}
	if len(origins) > 256 || f.Limit < 1 || f.Limit > 100 || !f.Order.Valid() ||
		!validText(f.Text, 255) || !validText(f.Tag, 128) || !validText(f.MIME, 128) ||
		!f.Before.IsZero() && !f.From.IsZero() && !f.From.Before(f.Before) {
		return LibraryPage{}, ErrInvalid
	}
	f.Order = f.Order.normal()
	var after *LibraryPosition
	if f.After != "" {
		p, ok := f.After.position(f.Order)
		if !ok {
			return LibraryPage{}, ErrInvalid
		}
		after = &p
	}
	origins = slices.Clone(origins)
	for _, o := range origins {
		if !validOwner(o) {
			return LibraryPage{}, ErrInvalid
		}
		if e := s.owners.Admit(ctx, o); e != nil {
			return LibraryPage{}, e
		}
		if e := s.allow(ctx, actor, LibraryAction, Target{Owner: o}); e != nil {
			return LibraryPage{}, e
		}
		// Filtering on absence is itself a usage query, even for an empty page.
		if f.Unused {
			if e := s.allow(ctx, actor, UsagesAction, Target{Owner: o}); e != nil {
				return LibraryPage{}, e
			}
		}
	}
	page := LibraryPage{Items: []LibraryItem{}}
	err := s.repo.Read(ctx, func(tx ReadTx) error {
		store, ok := tx.(LibraryReader)
		if !ok {
			return ErrInvalid
		}
		check := func(a Asset) error {
			if a.Deleted || !a.Reusable || a.Visibility != Public || !slices.Contains(origins, a.Origin) {
				return ErrNotFound
			}
			target := Target{Owner: a.Origin, Slot: a.OriginSlot, Asset: &a}
			if e := s.allow(ctx, actor, ViewAction, target); e != nil {
				return e
			}
			if f.Unused {
				return s.allow(ctx, actor, UsagesAction, target)
			}
			return nil
		}
		rows, e := store.Library(origins, f, after)
		if e != nil {
			return e
		}
		variants := make(map[sourceRef][]Variation)
		for _, v := range rows.Variations {
			k := sourceRef{v.AssetID, v.SourceRevision}
			variants[k] = append(variants[k], v)
		}
		for i, a := range rows.Assets {
			if e = check(a); e != nil {
				return e
			}
			if i == f.Limit {
				last := rows.Assets[i-1]
				page.Next, e = libraryCursor(f.Order, LibraryPosition{ID: last.ID, Filename: last.Filename, CreatedAt: last.CreatedAt})
				if e != nil {
					return e
				}
				break
			}
			page.Items = append(page.Items, LibraryItem{Asset: a.Summary(), Origin: a.Origin, Slot: a.OriginSlot,
				Variations: summarize(variants[sourceRef{a.ID, a.Revision}], a)})
		}
		return nil
	})
	if err != nil {
		return LibraryPage{}, err
	}
	return page, nil
}

// Summary is safe for presentation after the service has authorized access;
// it deliberately omits the physical disk, key, digest and uploader.
type Summary struct {
	ID           AssetID      `json:"id"`
	Filename     string       `json:"filename"`
	MIME         string       `json:"mime"`
	Size         int64        `json:"size"`
	Visibility   Visibility   `json:"visibility"`
	Revision     Revision     `json:"revision"`
	CreatedAt    time.Time    `json:"created_at"`
	UpdatedAt    time.Time    `json:"updated_at"`
	Presentation Presentation `json:"presentation"`
}

// Summary returns a presentation-safe projection of an already authorized asset.
func (a Asset) Summary() Summary { return summary(a) }

func summary(a Asset) Summary {
	return Summary{ID: a.ID, Filename: a.Filename, MIME: a.MIME, Size: a.Size, Visibility: a.Visibility, Revision: a.Revision, CreatedAt: a.CreatedAt.UTC(), UpdatedAt: a.UpdatedAt.UTC(), Presentation: a.Presentation.Clone()}
}

type CatalogPage struct {
	Assets []Summary `json:"assets"`
	Next   AssetID   `json:"next,omitempty"`
}

var cursorPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// Catalog lists reusable public assets only. CatalogAction is a global grant:
// hosts with tenant-specific catalogs should not grant it before implementing
// a query-scoped tenant filter. Every returned asset also requires ViewAction.
func (s *Service) Catalog(ctx context.Context, actor Actor, after AssetID, limit int) (CatalogPage, error) {
	if limit < 1 || limit > 100 || (after != "" && !cursorPattern.MatchString(string(after))) {
		return CatalogPage{}, ErrInvalid
	}
	if err := s.allow(ctx, actor, CatalogAction, Target{}); err != nil {
		return CatalogPage{}, err
	}
	out := CatalogPage{Assets: []Summary{}}
	err := s.repo.Read(ctx, func(tx ReadTx) error {
		rows, err := tx.Catalog(after, limit+1)
		if err != nil {
			return err
		}
		if len(rows) > limit {
			rows = rows[:limit]
			out.Next = rows[len(rows)-1].ID
		}
		for _, a := range rows {
			if err = s.allow(ctx, actor, ViewAction, Target{Owner: a.Origin, Slot: a.OriginSlot, Asset: &a}); err != nil {
				return err
			}
			out.Assets = append(out.Assets, summary(a))
		}
		return nil
	})
	if err != nil {
		return CatalogPage{}, err
	}
	return out, nil
}

// LibraryCursor is an opaque page boundary returned in LibraryPage.Next. It
// records a sort position, so later changes to that asset cannot move it. It
// grants no access. Clients must not parse or build one.
type LibraryCursor string

// LibraryPosition is the sort position of the last returned asset. Filename
// is set for LibraryByName, CreatedAt for LibraryOldest and LibraryNewest.
type LibraryPosition struct {
	ID        AssetID
	Filename  string
	CreatedAt time.Time
}

type cursorClaims struct {
	Order LibraryOrder `json:"order"`
	ID    AssetID      `json:"id"`
	Name  string       `json:"name,omitempty"`
	At    *time.Time   `json:"at,omitempty"`
}

func (o LibraryOrder) normal() LibraryOrder {
	if o == "" {
		return LibraryByID
	}
	return o
}

// Valid reports whether o is a supported order. Empty selects LibraryByID.
func (o LibraryOrder) Valid() bool {
	switch o.normal() {
	case LibraryByID, LibraryByName, LibraryOldest, LibraryNewest:
		return true
	}
	return false
}

// Valid reports whether the cursor was issued for this order.
func (c LibraryCursor) Valid(order LibraryOrder) bool {
	_, ok := c.position(order)
	return ok
}

func libraryCursor(order LibraryOrder, p LibraryPosition) (LibraryCursor, error) {
	c := cursorClaims{Order: order.normal(), ID: p.ID}
	switch c.Order {
	case LibraryByName:
		c.Name = p.Filename
	case LibraryOldest, LibraryNewest:
		at := p.CreatedAt.UTC()
		c.At = &at
	}
	b, e := json.Marshal(c)
	return LibraryCursor(base64.RawURLEncoding.EncodeToString(b)), e
}

func (c LibraryCursor) position(order LibraryOrder) (LibraryPosition, bool) {
	var claims cursorClaims
	if len(c) == 0 || len(c) > 4096 {
		return LibraryPosition{}, false
	}
	b, e := base64.RawURLEncoding.DecodeString(string(c))
	if e != nil || json.Unmarshal(b, &claims) != nil || claims.Order != order.normal() || !claims.ID.Valid() {
		return LibraryPosition{}, false
	}
	p := LibraryPosition{ID: claims.ID, Filename: claims.Name}
	switch claims.Order {
	case LibraryByName:
		if p.Filename == "" || !validText(p.Filename, 255) {
			return LibraryPosition{}, false
		}
	case LibraryOldest, LibraryNewest:
		if claims.At == nil {
			return LibraryPosition{}, false
		}
		p.CreatedAt = *claims.At
	}
	// Only the exact encoding is accepted, without unknown or unused fields.
	again, e := libraryCursor(order, p)
	return p, e == nil && again == c
}
