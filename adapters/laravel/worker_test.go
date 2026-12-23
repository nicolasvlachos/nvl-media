package laravelmedia_test

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"io"
	"path/filepath"
	"testing"
	"time"

	bridge "github.com/nicolasvlachos/nvl-media/adapters/laravel"
	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/database/memory"
	"github.com/nicolasvlachos/nvl-media/media/processor"
	"github.com/nicolasvlachos/nvl-media/media/storage"
	laravel "go.laravel.com"
	"go.laravel.com/laraveltest"
)

func TestDoctorRejectsUnavailableWorkerCodec(t *testing.T) {
	store, err := storage.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	worker := media.Actor{Type: "system", ID: "doctor"}
	exe := filepath.Join(t.TempDir(), "missing-magick")
	s, err := media.New(media.Config{
		Repo: memory.New(), Processor: processor.Magick{Executable: exe, TempDir: t.TempDir()},
		Auth: media.AuthorizerFunc(func(_ context.Context, a media.Actor, op media.Action, _ media.Target) error {
			if a == worker && op == media.WorkerAction {
				return nil
			}
			return media.ErrForbidden
		}),
		Owners:  media.OwnerResolverFunc(func(context.Context, media.OwnerRef) error { return media.ErrForbidden }),
		Scanner: media.ScannerFunc(func(context.Context, io.Reader) error { return media.ErrForbidden }),
		Disks:   map[string]media.Disk{"private": {Store: store, AllowPrivate: true, PhysicallyPrivate: true}},
		Slots:   map[string][]media.Slot{"user": {{Name: "photos", Disk: "private", Visibility: media.Private, MaxBytes: 1 << 20, MIMEs: []string{"image/png"}, Conversions: []media.Conversion{{Label: "thumb", Format: media.AVIF, MaxWidth: 16, MaxHeight: 16, Quality: 85}}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	app := bridge.Configure(bridge.Options{Service: s, WorkerActor: &worker})
	client := laraveltest.New(t, laravel.Options{Config: laraveltest.Config(), Packages: []laravel.Package{app}})
	client.Command("nvl:media:doctor").AssertFailed().AssertOutputContains("processor.avif: false").AssertOutputMissing(exe)
}

func TestDrainReportsDurableOutcomes(t *testing.T) {
	store, err := storage.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	worker := media.Actor{Type: "system", ID: "test"}
	owner := media.OwnerRef{Type: "user", ID: "test"}
	now := time.Now()
	deny := false
	s, err := media.New(media.Config{
		Clock: func() time.Time { return now }, Repo: memory.New(), Processor: processor.Image{},
		Auth: media.AuthorizerFunc(func(_ context.Context, a media.Actor, op media.Action, _ media.Target) error {
			if a != worker || deny && op == media.ConvertAction {
				return media.ErrForbidden
			}
			return nil
		}),
		Owners: media.OwnerResolverFunc(func(_ context.Context, o media.OwnerRef) error {
			if o != owner {
				return media.ErrNotFound
			}
			return nil
		}),
		Scanner: media.ScannerFunc(func(_ context.Context, r io.Reader) error { _, err := io.Copy(io.Discard, r); return err }),
		Disks:   map[string]media.Disk{"private": {Store: store, AllowPrivate: true, PhysicallyPrivate: true}},
		Slots:   map[string][]media.Slot{"user": {{Name: "photos", Disk: "private", Visibility: media.Private, MaxBytes: 1 << 20, MIMEs: []string{"image/png"}, Conversions: []media.Conversion{{Label: "thumb", Format: media.PNG, MaxWidth: 16, MaxHeight: 16, Quality: 85}}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	app := bridge.Configure(bridge.Options{Service: s, WorkerActor: &worker, ScheduleWorker: true})
	client := laraveltest.New(t, laravel.Options{Config: laraveltest.Config(), Packages: []laravel.Package{app}})
	client.Command("schedule:list").AssertSuccessful().AssertOutputContains("nvl:media:drain").AssertOutputContains("nvl:media:reconcile")
	ctx := client.Context()
	pngBytes := func() io.Reader {
		var b bytes.Buffer
		if err := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 20, 20))); err != nil {
			t.Fatal(err)
		}
		return &b
	}
	mkJob := func() (media.Asset, media.Job) {
		t.Helper()
		a, err := s.Upload(ctx, worker, media.UploadInput{Owner: owner, Slot: "photos", Filename: "file.png", Body: pngBytes()})
		if err != nil {
			t.Fatal(err)
		}
		j, err := s.QueueConversion(ctx, worker, a.ID, "thumb")
		if err != nil {
			t.Fatal(err)
		}
		return a, j
	}
	missing, job := mkJob()
	if err = store.Delete(ctx, missing.Key); err != nil {
		t.Fatal(err)
	}
	for i := 1; i < job.MaxAttempts; i++ {
		client.Command("nvl:media:drain").AssertSuccessful().AssertOutputContains("retrying=1")
		now = now.Add(time.Hour)
	}
	stale, _ := mkJob()
	if _, err = s.ReplaceSource(ctx, worker, media.ReplaceInput{AssetID: stale.ID, ExpectedRevision: 1, Filename: "new.png", Body: pngBytes()}); err != nil {
		t.Fatal(err)
	}
	_, good := mkJob()
	client.Command("nvl:media:drain").AssertFailed().AssertOutputContains("succeeded=1").AssertOutputContains("failed=1").AssertOutputContains("obsolete=1").AssertOutputMissing(missing.Key)
	for id, want := range map[media.JobID]media.JobState{good.ID: media.JobSucceeded, job.ID: media.JobFailed} {
		got, err := s.ReadJob(ctx, worker, id)
		if err != nil || got.State != want {
			t.Fatalf("durable state %+v %v", got, err)
		}
	}
	client.Command("nvl:media:drain").AssertSuccessful().AssertOutputContains("failed=0")
	mkJob()
	deny = true
	if err = (bridge.DrainJob{}).Handle(ctx); err == nil {
		t.Fatal("terminal failure swallowed by wake-up job")
	}
}
