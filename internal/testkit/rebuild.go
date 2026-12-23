package testkit

import (
	"context"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
)

func Recipe(label string, size int) media.Conversion {
	return media.Conversion{Label: label, MaxWidth: size, MaxHeight: size, Format: media.PNG, Quality: 85}
}

type RebuildFixture struct {
	*PruneFixture
	Config media.Config
}

func NewRebuild(t *testing.T, auto bool, recipes ...media.Conversion) *RebuildFixture {
	t.Helper()
	f := &RebuildFixture{PruneFixture: &PruneFixture{T: t, Now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), Denied: map[media.Action]bool{}}}
	auth := media.AuthorizerFunc(func(_ context.Context, a media.Actor, op media.Action, target media.Target) error {
		if a != Actor || f.Denied[op] {
			return media.ErrForbidden
		}
		return nil
	})
	f.Service, f.Pub, f.Priv = Setup(t, auth, nil, func(c *media.Config) {
		c.Clock = func() time.Time { return f.Now }
		f.Config = *c
		f.Config.Slots = map[string][]media.Slot{}
	})
	f.Configure(auto, recipes...)
	return f
}

// Configure restarts the service with other recipes over the same data.
func (f *RebuildFixture) Configure(auto bool, recipes ...media.Conversion) {
	f.T.Helper()
	logo := media.Slot{Name: "logo", Disk: "public", Folder: "logos", Visibility: media.Public, Reusable: true, MaxBytes: 1 << 20, MIMEs: []string{"image/png"}, AutoConvert: auto, Conversions: recipes}
	files := media.Slot{Name: "documents", Disk: "private", Visibility: media.Private, MaxBytes: 1 << 20, MIMEs: []string{"application/pdf"}}
	c := f.Config
	c.Slots = map[string][]media.Slot{"website": {logo}, "invoice": {logo}, "user": {files}}
	s, e := media.New(c)
	f.Must(e)
	f.Service = s
}

func (f *RebuildFixture) SeedLogo() media.UploadResult {
	f.T.Helper()
	u, e := f.For(Website).Slot("logo").Upload(Ctx, Actor, "logo.png", Picture(f.T))
	f.Must(e)
	f.Settle()
	return u
}

func (f *RebuildFixture) Rebuild(filter media.RebuildFilter) media.RebuildReport {
	f.T.Helper()
	r, e := f.RebuildConversions(Ctx, Actor, filter)
	f.Must(e)
	return r
}

// sizes maps each generated label to its width.
func (f *RebuildFixture) sizes(o media.OwnerRef) map[string]int {
	f.T.Helper()
	rows, e := f.For(o).Slot("logo").List(Ctx, Actor)
	f.Must(e)
	out := map[string]int{}
	for _, v := range rows[0].Variations {
		out[v.Label] = v.Width
	}
	return out
}

func (f *RebuildFixture) Expect(o media.OwnerRef, want map[string]int) {
	f.T.Helper()
	got := f.sizes(o)
	if len(got) != len(want) {
		f.T.Fatal(got, want)
	}
	for k, v := range want {
		if got[k] != v {
			f.T.Fatal(got, want)
		}
	}
}

func (f *RebuildFixture) Keys(id media.AssetID) map[string]string {
	f.T.Helper()
	out := map[string]string{}
	f.Must(f.Config.Repo.Read(Ctx, func(tx media.ReadTx) error {
		rows, e := tx.Variations(id)
		for _, v := range rows {
			out[v.Label] = v.Key
		}
		return e
	}))
	return out
}

// Slots gives each owner type its own rules over the same data.
func (f *RebuildFixture) Slots(p media.Processor, slots map[string]media.Slot) {
	f.T.Helper()
	c := f.Config
	if p != nil {
		c.Processor = p
	}
	c.Slots = map[string][]media.Slot{}
	for kind, v := range slots {
		v.Name, v.Disk, v.Folder, v.Visibility, v.Reusable, v.MaxBytes = "logo", "public", "logos", media.Public, true, 1<<20
		if v.MIMEs == nil {
			v.MIMEs = []string{"image/png"}
		}
		c.Slots[kind] = []media.Slot{v}
	}
	s, e := media.New(c)
	f.Must(e)
	f.Service = s
}
