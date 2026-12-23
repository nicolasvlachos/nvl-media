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

// Exercise Issue and Open across epoch, leap-day, second, and offset changes.
func TestGrantClock(t *testing.T) {
	var now time.Time
	now = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s, _, _ := setup(t, nil, nil, func(c *media.Config) { c.Clock = func() time.Time { return now } })
	a := uploadLogo(t, s)
	placed := attach(t, s, website, "logo", a.ID)
	signer, err := media.NewLinkSigner(s, bytes.Repeat([]byte{9}, 32), "/download", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	in := media.DownloadRequest{Owner: website, Slot: "logo", AttachmentID: placed.ID}
	for _, clock := range []string{
		"1969-12-31T23:59:58.999999999Z", "1970-01-01T00:00:00Z", "2000-02-29T23:59:59.000000001+05:45",
		"2026-03-29T01:59:59.5+01:00", "2026-10-25T02:59:59.000000999+02:00", "2038-01-19T03:14:07.999999Z",
		"2100-02-28T23:59:59.999999500-09:30", "2262-04-11T23:47:16.854775807Z"} {
		start, e := time.Parse(time.RFC3339Nano, clock)
		if e != nil {
			t.Fatal(e)
		}
		for _, ttl := range []time.Duration{time.Second, time.Second + 1, 2*time.Second - 1, time.Minute - 1, time.Minute} {
			now = start
			u, e := signer.Issue(ctx, actor, in, ttl)
			if e != nil {
				t.Fatal("issue failed")
			}
			link, e := url.Parse(u)
			if e != nil {
				t.Fatal("url parse")
			}
			for _, delay := range []time.Duration{0, ttl / 2, ttl - 1, ttl, ttl + 1} {
				t.Run(fmt.Sprintf("%s/%s/%s", clock, ttl, delay), func(t *testing.T) {
					now = start.Add(delay).In(time.FixedZone("other", 14*3600))
					d, e := signer.Open(ctx, link.Query().Get("grant"))
					if e == nil {
						n, readErr := io.Copy(io.Discard, d.Body)
						if errors.Join(readErr, d.Body.Close()) != nil || n != a.Size {
							t.Fatal("incomplete download")
						}
					}
					if delay < ttl && e != nil || delay >= ttl && !errors.Is(e, media.ErrForbidden) {
						t.Fatal("incorrect deadline")
					}
				})
			}
		}
	}
}
