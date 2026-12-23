package media

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"
)

// Translation holds presentation metadata only. It never contains storage paths.
type Translation struct {
	Title       string `json:"title,omitempty"`
	Alt         string `json:"alt,omitempty"`
	Caption     string `json:"caption,omitempty"`
	Description string `json:"description,omitempty"`
}

type Presentation struct {
	Tags         []string               `json:"tags,omitempty"`
	Metadata     map[string]string      `json:"metadata,omitempty"`
	Translations map[string]Translation `json:"translations,omitempty"`
}

func (p Presentation) Clone() Presentation {
	return Presentation{
		Tags:         slices.Clone(p.Tags),
		Metadata:     maps.Clone(p.Metadata),
		Translations: maps.Clone(p.Translations),
	}
}

func (a Asset) Clone() Asset {
	a.Presentation = a.Presentation.Clone()
	a.Definitions = slices.Clone(a.Definitions)
	return a
}

func (a Attachment) Clone() Attachment {
	if a.Pin != nil {
		pin := *a.Pin
		pin.Presentation = pin.Presentation.Clone()
		a.Pin = &pin
	}
	a.Metadata = maps.Clone(a.Metadata)
	return a
}

func validText(v string, n int) bool {
	return utf8.ValidString(v) && len(v) <= n && !strings.ContainsRune(v, 0)
}

func validatePresentation(p Presentation) error {
	if len(p.Tags) > 100 || len(p.Metadata) > 100 || len(p.Translations) > 100 {
		return ErrLimit
	}
	seen := map[string]bool{}
	for _, x := range p.Tags {
		if strings.TrimSpace(x) != x || x == "" || !validText(x, 128) || seen[x] {
			return ErrInvalid
		}
		seen[x] = true
	}
	for k, v := range p.Metadata {
		if !validToken(k) || !validText(v, 4096) {
			return fmt.Errorf("%w: metadata", ErrInvalid)
		}
	}
	for locale, t := range p.Translations {
		if !validToken(locale) || !validText(t.Title, 512) || !validText(t.Alt, 1024) || !validText(t.Caption, 4096) || !validText(t.Description, 16000) {
			return fmt.Errorf("%w: translation", ErrInvalid)
		}
	}
	return nil
}

// MetadataPatch distinguishes omitted fields from replacement with empty data.
type MetadataPatch struct {
	Filename     *string                 `json:"filename,omitempty"`
	Tags         *[]string               `json:"tags,omitempty"`
	Metadata     *map[string]string      `json:"metadata,omitempty"`
	Translations *map[string]Translation `json:"translations,omitempty"`
}
