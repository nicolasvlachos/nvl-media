package delivery_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/url"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
)

// Grant lifetime at ordinary subsecond issue times using the documented
// Issue and Open calls only. No encoded grant is logged or modified.
func TestGrantLifetime(t *testing.T) {
	base := time.Date(2026, 12, 31, 23, 59, 59, 0, time.UTC)
	now := base
	s, _, _ := setup(t, nil, nil, func(c *media.Config) { c.Clock = func() time.Time { return now } })
	a := uploadLogo(t, s)
	placed := attach(t, s, website, "logo", a.ID)
	signer, err := media.NewLinkSigner(s, bytes.Repeat([]byte{7}, 32), "/download", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	input := media.DownloadRequest{Owner: website, Slot: "logo", AttachmentID: placed.ID}
	for _, ttl := range []time.Duration{time.Second, 1500 * time.Millisecond, 15 * time.Second, time.Minute} {
		for _, ns := range []int{0, 1, 125000000, 500000000, 990000000, 999999999} {
			started := base.Add(time.Duration(ns))
			now = started
			link, err := signer.Issue(ctx, actor, input, ttl)
			if err != nil {
				t.Fatal(err)
			}
			u, err := url.Parse(link)
			if err != nil {
				t.Fatal("invalid issued URL")
			}
			for _, test := range []struct {
				name  string
				delay time.Duration
			}{{"immediate", 0}, {"half", ttl / 2}, {"before", ttl - 1}, {"at", ttl}, {"after", ttl + 1}} {
				t.Run(fmt.Sprintf("%v/start%d/%s", ttl, ns, test.name), func(t *testing.T) {
					now = started.Add(test.delay)
					d, e := signer.Open(ctx, u.Query().Get("grant"))
					if e == nil {
						n, readErr := io.Copy(io.Discard, d.Body)
						if errors.Join(readErr, d.Body.Close()) != nil || n != a.Size {
							t.Fatal("wrong download")
						}
					}
					if test.delay < ttl && e != nil {
						t.Fatalf("download rejected %s before requested expiry", ttl-test.delay)
					}
					if test.delay >= ttl && !errors.Is(e, media.ErrForbidden) {
						t.Fatal("expiry not enforced")
					}
				})
			}
		}
	}
}
