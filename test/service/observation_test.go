package service_test

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
)

type probeScanner struct{ media.Scanner }

func (probeScanner) Check(context.Context) error { return errors.New("private scanner detail") }

func TestObservation(t *testing.T) {
	t.Run("lifecycle", func(t *testing.T) {
		events := make(map[string]media.Observation)
		s, _, _ := setup(t, nil, nil, func(c *media.Config) {
			c.Observe = func(o media.Observation) { events[o.Operation+"/"+o.Outcome] = o }
		})
		a := uploadLogo(t, s)
		if _, err := s.QueueConversion(ctx, actor, a.ID, "thumb"); err != nil {
			t.Fatal(err)
		}
		if r, err := s.RunNext(ctx, actor); err != nil || !r.Found || r.Job.State != media.JobSucceeded {
			t.Fatal(r, err)
		}
		if _, err := s.RunNext(ctx, actor); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Generate(ctx, actor, a.ID, "thumb", a.Revision); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Reconcile(ctx, actor, 10); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Upload(ctx, actor, media.UploadInput{}); err == nil {
			t.Fatal("missing error")
		}
		for _, key := range []string{"scan/ok", "upload/ok", "storage.put/ok", "storage.open/ok", "repository.read/ok", "repository.update/ok", "job/succeeded", "job/idle", "conversion/ok", "conversion.cached/ok", "reconcile/ok"} {
			if o, ok := events[key]; !ok || o.Duration < 0 || o.Entry > o.Duration {
				t.Errorf("%s: %+v", key, o)
			}
		}
		if events["scan/ok"].Bytes != a.Size || events["upload/ok"].Bytes != a.Size || events["conversion/ok"].Bytes <= 0 {
			t.Error("wrong byte counts")
		}
	})
	t.Run("isolated-observer", func(t *testing.T) {
		calls := 0
		s, _, _ := setup(t, nil, nil, func(c *media.Config) {
			c.Observe = func(media.Observation) { calls++; panic("failed exporter") }
			d := c.Disks["public"]
			d.AllowProviderLinks = true
			d.Store = &signingStore{Store: d.Store}
			c.Disks["public"] = d
		})
		a := uploadLogo(t, s)
		u := attach(t, s, website, "logo", a.ID)
		if _, err := s.ProviderURL(ctx, actor, media.DownloadRequest{Owner: website, Slot: "logo", AttachmentID: u.ID}, time.Minute); err != nil || calls == 0 {
			t.Fatal(calls, err)
		}
	})
	t.Run("failed-scan", func(t *testing.T) {
		var failed int
		failure := errors.New("private scanner detail")
		s, _, _ := setup(t, nil, probeScanner{media.ScannerFunc(func(context.Context, io.Reader) error { return failure })}, func(c *media.Config) {
			c.Observe = func(o media.Observation) {
				if o.Outcome == "error" && (o.Operation == "scan" || o.Operation == "upload") {
					failed++
				}
			}
		})
		_, err := s.Upload(ctx, actor, media.UploadInput{Owner: website, Slot: "logo", Filename: "logo.png", Body: picture(t)})
		if !errors.Is(err, failure) || failed != 2 {
			t.Fatal(err, failed)
		}
		checks, err := s.Doctor(ctx, actor)
		if err != nil {
			t.Fatal(err)
		}
		seen := 0
		for _, c := range checks {
			if strings.Contains(c.Detail, "private scanner detail") {
				t.Fatal("raw detail")
			}
			if c.Name == "scanner.readiness" && !c.Passed || strings.HasPrefix(c.Name, "storage.") && c.Passed {
				seen++
			}
		}
		if seen != 3 {
			t.Fatal(checks)
		}
	})
}
