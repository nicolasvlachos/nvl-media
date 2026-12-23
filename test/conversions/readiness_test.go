package conversions_test

import (
	"context"
	"errors"
	"io"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/processor"
)

type testCodecProbe struct {
	processor.Image
	checked []media.ImageFormat
}

func (p *testCodecProbe) ValidateConversion(media.Conversion) error { return nil }
func (p *testCodecProbe) ValidateInput(string) error                { return nil }
func (p *testCodecProbe) CheckFormat(ctx context.Context, format media.ImageFormat) error {
	p.checked = append(p.checked, format)
	if format == media.AVIF {
		return errors.New("fixture codec unavailable")
	}
	return nil
}

func TestDoctorChecksOnlyConfiguredConversionFormats(t *testing.T) {
	p := &testCodecProbe{}
	s, _, _ := setup(t, nil, nil, func(c *media.Config) {
		c.Processor = p
		c.Slots["website"][0].MIMEs = []string{"image/png", "image/webp"}
		c.Slots["website"][0].Conversions[0].Format = media.AVIF
		c.Slots["user"][0].MIMEs = append(c.Slots["user"][0].MIMEs, "image/jpeg")
	})
	if len(p.checked) > 0 {
		t.Fatal("configuration performed external I/O")
	}
	if _, err := s.Doctor(ctx, media.Actor{Type: "user", ID: "other"}); !errors.Is(err, media.ErrForbidden) || len(p.checked) > 0 {
		t.Fatal("probe without permission")
	}
	checks, err := s.Doctor(ctx, actor)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(p.checked, []media.ImageFormat{media.AVIF, media.PNG, media.WebP}) {
		t.Fatalf("unexpected checks %v", p.checked)
	}
	failed := []string{}
	for _, check := range checks {
		if !check.Passed {
			failed = append(failed, check.Name)
		}
	}
	if !reflect.DeepEqual(failed, []string{"processor.avif"}) {
		t.Fatalf("unexpected failures %v", failed)
	}
}

func TestDoctorMagickCodecReadiness(t *testing.T) {
	for _, tc := range []struct {
		name, exe string
		ready     bool
	}{
		{"missing", t.TempDir() + "/missing-magick", false},
		{"available", os.Getenv("NVL_TEST_MAGICK"), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.exe == "" {
				t.Skip("set NVL_TEST_MAGICK to test actual worker codecs")
			}
			magick := processor.Magick{Executable: tc.exe, TempDir: t.TempDir(), PolicyDir: os.Getenv("NVL_MAGICK_POLICY")}
			s, _, _ := setup(t, nil, nil, func(c *media.Config) {
				c.Processor = magick
				c.Slots["website"][0].Conversions[0].Format = media.AVIF
			})
			checks, err := s.Doctor(ctx, actor)
			if err != nil {
				t.Fatal(err)
			}
			for _, check := range checks {
				if check.Name == "processor.avif" {
					if check.Passed != tc.ready {
						t.Fatalf("AVIF readiness got %t want %t", check.Passed, tc.ready)
					}
					return
				}
			}
			t.Fatal("missing AVIF check")
		})
	}
}

func TestMagickAVIFDelivery(t *testing.T) {
	exe := os.Getenv("NVL_TEST_MAGICK")
	if exe == "" {
		t.Skip("set NVL_TEST_MAGICK to test actual worker codecs")
	}
	magick := processor.Magick{Executable: exe, TempDir: t.TempDir(), PolicyDir: os.Getenv("NVL_MAGICK_POLICY")}
	s, _, _ := setup(t, nil, nil, func(c *media.Config) {
		c.Processor = magick
		c.Slots["website"][0].Conversions[0].Format = media.AVIF
	})
	a := uploadLogo(t, s)
	u := attach(t, s, website, "logo", a.ID)
	if _, err := s.Generate(ctx, actor, a.ID, "thumb", a.Revision); err != nil {
		t.Fatal(err)
	}
	d, err := s.OpenDownload(ctx, actor, media.DownloadRequest{Owner: website, Slot: "logo", AttachmentID: u.ID, Label: "thumb"})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Body.Close()
	if d.MIME != "image/avif" || d.Size <= 0 {
		t.Fatalf("unexpected delivery type %q or size %d", d.MIME, d.Size)
	}
	w, h, mime, err := magick.Convert(ctx, d.Body, io.Discard, media.Conversion{MaxWidth: 16, MaxHeight: 16, Format: media.PNG, Quality: 85})
	if err != nil || w != 16 || h != 8 || mime != "image/png" {
		t.Fatalf("delivered AVIF decoded as %dx%d %q: %v", w, h, mime, err)
	}
}

// A worker configuration outage must not permanently reject a valid recipe.
func TestWorkerPolicyRecovery(t *testing.T) {
	exe := os.Getenv("NVL_TEST_MAGICK")
	if exe == "" {
		t.Skip("set NVL_TEST_MAGICK for worker recovery")
	}
	now := time.Now().UTC()
	var cfg media.Config
	s, _, _ := setup(t, nil, nil, func(c *media.Config) {
		c.Clock = func() time.Time { return now }
		c.Processor = processor.Magick{Executable: exe, TempDir: t.TempDir(), PolicyDir: t.TempDir()}
		cfg = *c
	})
	a := uploadLogo(t, s)
	job, err := s.QueueConversion(ctx, actor, a.ID, "thumb")
	if err != nil {
		t.Fatal(err)
	}
	failed, err := s.RunNext(ctx, actor)
	if err != nil || !failed.Found || failed.Job.ID != job.ID || failed.Job.State != media.JobPending || failed.Job.FailureCode != "retryable_failure" || failed.Job.Attempts != 1 {
		t.Fatalf("unavailable worker policy: state=%s code=%q err=%v", failed.Job.State, failed.Job.FailureCode, err)
	}
	// Restart over the same repository and store with the working policy.
	cfg.Processor = processor.Magick{Executable: exe, TempDir: t.TempDir(), PolicyDir: os.Getenv("NVL_MAGICK_POLICY")}
	restored, err := media.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	now = failed.Job.RunAt
	result, err := restored.RunNext(ctx, actor)
	if err != nil || !result.Found || result.Job.ID != job.ID || result.Job.State != media.JobSucceeded || result.Job.Attempts != 2 {
		t.Fatalf("after recovery: state=%s err=%v", result.Job.State, err)
	}
	if next, err := restored.RunNext(ctx, actor); err != nil || next.Found {
		t.Fatal("unexpected extra job", err)
	}
}

type sampleChecker struct {
	testCodecProbe
	samples []string
}

func (p *sampleChecker) CheckSource(_ context.Context, mime string) error {
	p.samples = append(p.samples, mime)
	return nil
}

// GIF and HEIC can be read but not written, so Doctor uses samples instead
// of trying to encode them.
func TestDoctorChecksInputOnlyFormats(t *testing.T) {
	p := &sampleChecker{}
	s, _, _ := setup(t, nil, nil, func(c *media.Config) {
		c.Processor = p
		c.Slots["website"][0].MIMEs = []string{"image/jpeg", "image/gif", "image/heic"}
		c.Slots["website"][0].Conversions[0].Format = media.WebP
	})
	checks, err := s.Doctor(ctx, actor)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range checks {
		if !c.Passed {
			t.Fatal(c)
		}
	}
	if !reflect.DeepEqual(p.checked, []media.ImageFormat{media.JPEG, media.PNG, media.WebP}) || !reflect.DeepEqual(p.samples, []string{"image/gif", "image/heic"}) {
		t.Fatal(p.checked, p.samples)
	}
}
