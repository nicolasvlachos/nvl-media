package service_test

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/database/memory"
	"github.com/nicolasvlachos/nvl-media/media/processor"
	"github.com/nicolasvlachos/nvl-media/media/storage"
)

func TestConfigurationRejectsUnsafeOrEmpty(t *testing.T) {
	store, e := storage.NewLocal(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	defer store.Close()
	cfg := func() media.Config {
		return media.Config{Repo: memory.New(), Auth: media.AuthorizerFunc(func(context.Context, media.Actor, media.Action, media.Target) error { return nil }), Owners: media.OwnerResolverFunc(func(context.Context, media.OwnerRef) error { return nil }), Scanner: media.ScannerFunc(func(context.Context, io.Reader) error { return nil }), Disks: map[string]media.Disk{"disk": {Store: store, AllowPrivate: true, PhysicallyPrivate: true}}, Slots: map[string][]media.Slot{"user": {{Name: "docs", Disk: "disk", Visibility: media.Private, MaxBytes: 100, MIMEs: []string{"application/pdf"}}}}}
	}
	for _, tc := range []struct {
		name   string
		mutate func(*media.Config)
	}{
		{"empty disks", func(c *media.Config) { c.Disks = nil }},
		{"invalid stage TTL", func(c *media.Config) { c.StageTTL = time.Millisecond }},
		{"invalid lease", func(c *media.Config) { c.WorkLease = 2 * time.Hour }},
		{"unknown staging disk", func(c *media.Config) { c.StagingDisk = "unknown" }},
		{"private disk not asserted private", func(c *media.Config) { d := c.Disks["disk"]; d.PhysicallyPrivate = false; c.Disks["disk"] = d }},
		{"unsafe prefix", func(c *media.Config) { d := c.Disks["disk"]; d.Prefix = "../unsafe"; c.Disks["disk"] = d }},
		{"anonymous mixed/private disk", func(c *media.Config) { d := c.Disks["disk"]; d.AllowAnonymousRead = true; c.Disks["disk"] = d }},
		{"public base on private disk", func(c *media.Config) {
			d := c.Disks["disk"]
			d.PublicBaseURL = "https://example.test"
			c.Disks["disk"] = d
		}},
		{"provider link without signer", func(c *media.Config) { d := c.Disks["disk"]; d.AllowProviderLinks = true; c.Disks["disk"] = d }},
		{"unsafe owner alias", func(c *media.Config) { c.Slots["bad/alias"] = c.Slots["user"] }},
		{"duplicate slot", func(c *media.Config) { c.Slots["user"] = append(c.Slots["user"], c.Slots["user"][0]) }},
		{"unsafe folder", func(c *media.Config) { c.Slots["user"][0].Folder = "../unsafe" }},
		{"unknown folder placeholder", func(c *media.Config) { c.Slots["user"][0].Folder = "{unknown}" }},
		{"negative file limit", func(c *media.Config) { c.Slots["user"][0].MaxFiles = -1 }},
		{"private reuse", func(c *media.Config) { c.Slots["user"][0].Reusable = true }},
		{"unsupported processor recipe", func(c *media.Config) {
			c.Processor = processor.Image{}
			c.Slots["user"][0].Conversions = []media.Conversion{{Label: "thumb", MaxWidth: 16, MaxHeight: 16, Format: media.WebP, Quality: 80}}
		}},
		{"unsupported conversion input", func(c *media.Config) {
			c.Processor = processor.Image{}
			c.Slots["user"][0].MIMEs = []string{"image/png", "image/heic"}
			c.Slots["user"][0].Conversions = []media.Conversion{{Label: "thumb", MaxWidth: 16, MaxHeight: 16, Format: media.PNG, Quality: 80}}
		}},
		{"empty slots", func(c *media.Config) { c.Slots = nil }},
		{"typed nil authorizer", func(c *media.Config) { c.Auth = media.AuthorizerFunc(nil) }},
		{"typed nil store", func(c *media.Config) { v := c.Disks["disk"]; v.Store = (*storage.Local)(nil); c.Disks["disk"] = v }},
		{"missing processor", func(c *media.Config) {
			c.Slots["user"][0].Conversions = []media.Conversion{{Label: "thumb", MaxWidth: 16, MaxHeight: 16, Format: media.PNG, Quality: 90}}
		}},
		{"auto convert without recipes", func(c *media.Config) { c.Slots["user"][0].AutoConvert = true }},
		{"duplicate MIME", func(c *media.Config) { c.Slots["user"][0].MIMEs = []string{"application/pdf", "application/pdf"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := cfg()
			tc.mutate(&c)
			if _, e := media.New(c); !errors.Is(e, media.ErrInvalid) {
				t.Fatalf("expected invalid, got %v", e)
			}
		})
	}
	if e = cfg().Validate(); e != nil {
		t.Fatal(e)
	}
}
