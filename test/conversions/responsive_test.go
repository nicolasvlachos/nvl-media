package conversions_test

import (
	"bytes"
	"encoding/base64"
	"errors"
	"image"
	"image/jpeg"
	"strings"
	"testing"

	"github.com/nicolasvlachos/nvl-media/media"
)

func TestResponsiveImages(t *testing.T) {
	// The source is 64 pixels wide, so the last two widths give equal files.
	f := newRebuild(t, true, append(media.Responsive("hero", media.PNG, 80, 48, 16, 64, 640), recipe("thumb", 8))...)
	f.SeedLogo()
	rows, e := f.For(website).Slot("logo").List(ctx, actor)
	f.Must(e)
	variations := rows[0].Variations
	if len(variations) != 5 {
		t.Fatal(variations)
	}
	link := func(v media.VariationSummary) (string, error) { return "/i/" + v.Label, nil }
	set, e := media.SrcSet(variations, "hero", link)
	if e != nil || set != "/i/hero-16 16w, /i/hero-48 48w, /i/hero-64 64w" {
		t.Fatal(set, e)
	}
	if set, e = media.SrcSet(variations, "missing", link); e != nil || set != "" {
		t.Fatal(set, e)
	}
	failure := errors.New("no link")
	if _, e = media.SrcSet(variations, "hero", func(media.VariationSummary) (string, error) { return "", failure }); !errors.Is(e, failure) {
		t.Fatal(e)
	}
	if _, e = media.SrcSet(variations, "hero", func(media.VariationSummary) (string, error) { return "/a b", nil }); !errors.Is(e, media.ErrInvalid) {
		t.Fatal(e)
	}
	count := 0
	for _, v := range variations {
		if (v.Set == "hero") != strings.HasPrefix(v.Label, "hero-") {
			t.Fatal(v)
		}
		if v.Placeholder == "" {
			continue
		}
		count++
		raw, ok := strings.CutPrefix(v.Placeholder, "data:image/jpeg;base64,")
		b, e := base64.StdEncoding.DecodeString(raw)
		if !ok || e != nil || len(v.Placeholder) > 4096 {
			t.Fatal(v.Placeholder, e)
		}
		im, e := jpeg.Decode(bytes.NewReader(b))
		if e != nil || im.Bounds() != image.Rect(0, 0, 16, 8) || media.Placeholder(variations, "hero") != v.Placeholder {
			t.Fatal(im, e)
		}
	}
	if count != 1 || media.Placeholder(variations, "thumb") != "" {
		t.Fatal(count)
	}
	page, e := f.SearchLibrary(ctx, actor, []media.OwnerRef{website}, media.LibraryFilter{})
	f.Must(e)
	if set, e = media.SrcSet(page.Items[0].Variations, "hero", link); e != nil || set == "" {
		t.Fatal(set, e)
	}
	// A pin keeps the grouping of its own revision.
	_, e = f.Attach(ctx, actor, media.AttachInput{Owner: invoice, Slot: "logo", AssetID: rows[0].Asset.ID, PinRevision: true})
	f.Must(e)
	_, e = f.ReplaceSource(ctx, actor, media.ReplaceInput{AssetID: rows[0].Asset.ID, ExpectedRevision: 1, Filename: "logo.png", Body: picture(t)})
	f.Must(e)
	rows, e = f.For(invoice).Slot("logo").List(ctx, actor)
	f.Must(e)
	if set, e = media.SrcSet(rows[0].Variations, "hero", link); e != nil || set == "" {
		t.Fatal(set, e)
	}
}

func TestResponsiveRecipesAreValidated(t *testing.T) {
	for name, recipes := range map[string][]media.Conversion{
		"width":     media.Responsive("hero", media.PNG, 80, 5000),
		"zero":      media.Responsive("hero", media.PNG, 80, 0),
		"duplicate": media.Responsive("hero", media.PNG, 80, 100, 100),
		"name":      media.Responsive("he ro", media.PNG, 80, 100),
		"quality":   media.Responsive("hero", media.PNG, 0, 100),
		"set":       {{Label: "a", Set: "b c", MaxWidth: 1, MaxHeight: 1, Format: media.PNG, Quality: 1}},
	} {
		c := media.Config{}
		_, _, _ = setup(t, nil, nil, func(v *media.Config) { c = *v })
		slot := c.Slots["website"][0]
		slot.Conversions = recipes
		c.Slots = map[string][]media.Slot{"website": {slot}}
		if c.Validate() == nil {
			t.Error("accepted", name)
		}
	}
}
