package conversions_test

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/database/memory"
	"github.com/nicolasvlachos/nvl-media/media/processor"
	"github.com/nicolasvlachos/nvl-media/media/storage"
)

// onceProcessor prepares one picture for a whole job and records the work.
type onceProcessor struct {
	processor.Image
	prepared [][]string
	rendered []string
	fail     map[string]error
	during   func(label string)
}

func (p *onceProcessor) Prepare(_ context.Context, src io.Reader, dst io.Writer, recipes []media.Conversion) (bool, error) {
	labels := []string{}
	for _, c := range recipes {
		labels = append(labels, c.Label)
	}
	p.prepared = append(p.prepared, labels)
	_, e := io.Copy(dst, src)
	return true, e
}
func (p *onceProcessor) Convert(ctx context.Context, src io.Reader, dst io.Writer, c media.Conversion) (int, int, string, error) {
	p.rendered = append(p.rendered, c.Label)
	if p.during != nil {
		p.during(c.Label)
	}
	if e := p.fail[c.Label]; e != nil {
		return 0, 0, "", e
	}
	return p.Image.Convert(ctx, src, dst, c)
}

// reads counts how often a stored object is opened.
type reads struct {
	media.Store
	opened map[string]int
}

func (s reads) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	s.opened[key]++
	return s.Store.Open(ctx, key)
}

type jobFixture struct {
	*testing.T
	*media.Service
	p      *onceProcessor
	now    time.Time
	opened map[string]int
	failed []string
	config media.Config
}

var allowAll = media.AuthorizerFunc(func(context.Context, media.Actor, media.Action, media.Target) error { return nil })

func newJobs(t *testing.T, recipes ...media.Conversion) *jobFixture {
	t.Helper()
	f := &jobFixture{T: t, p: &onceProcessor{fail: map[string]error{}}, now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), opened: map[string]int{}}
	disk, e := storage.NewLocal(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	slot := media.Slot{Name: "photo", Disk: "disk", Visibility: media.Public, Reusable: true, MaxBytes: 1 << 20, MIMEs: []string{"image/png"}, AutoConvert: true, Conversions: recipes}
	f.config = media.Config{Repo: memory.New(), Auth: allowAll, Owners: media.AnyOwner(), Scanner: media.NoScanning(), Processor: f.p,
		Clock: func() time.Time { return f.now }, Disks: map[string]media.Disk{"disk": {Store: reads{disk, f.opened}, AllowPublic: true}},
		Slots: map[string][]media.Slot{"website": {slot}, "invoice": {slot}},
		OnEvent: func(_ context.Context, v media.Event) {
			if v.Kind == media.EventConversionFailed {
				f.failed = append(f.failed, v.Label)
			}
		}}
	f.restart()
	return f
}
func (f *jobFixture) restart() {
	f.Helper()
	s, e := media.New(f.config)
	if e != nil {
		f.Fatal(e)
	}
	f.Service = s
}
func (f *jobFixture) upload() media.UploadResult {
	f.Helper()
	u, e := f.For(website).Slot("photo").Upload(ctx, actor, "photo.png", picture(f.T))
	if e != nil {
		f.Fatal(e)
	}
	return u
}
func (f *jobFixture) run() media.WorkerResult {
	f.Helper()
	r, e := f.RunNext(ctx, actor)
	if e != nil {
		f.Fatal(e)
	}
	return r
}
func (f *jobFixture) labels() []string {
	f.Helper()
	rows, e := f.For(website).Slot("photo").List(ctx, actor)
	if e != nil {
		f.Fatal(e)
	}
	out := []string{}
	for _, v := range rows[0].Variations {
		out = append(out, v.Label)
	}
	slices.Sort(out)
	return out
}
func (f *jobFixture) equal(got, want any) {
	f.Helper()
	if fmt.Sprint(got) != fmt.Sprint(want) {
		f.Fatalf("got %v, want %v", got, want)
	}
}

func TestUploadQueuesOneJobForAllThumbnails(t *testing.T) {
	f := newJobs(t, recipe("a", 8), recipe("b", 16), recipe("c", 24))
	u := f.upload()
	clear(f.opened)
	r := f.run()
	f.equal([]any{r.Job.State, r.Job.Label}, []any{media.JobSucceeded, "a,b,c"})
	f.equal(f.labels(), []string{"a", "b", "c"})
	f.equal(f.p.prepared, [][]string{{"a", "b", "c"}})
	f.equal(f.opened[u.Asset.Key], 1)
	if r = f.run(); r.Found {
		t.Fatal("another job", r.Job)
	}
	// A single recipe needs no shared picture.
	f = newJobs(t, recipe("a", 8))
	f.upload()
	f.equal(f.run().Job.Label, "a")
	f.equal(len(f.p.prepared), 0)
}

func TestFailedThumbnailDoesNotBlockTheOthers(t *testing.T) {
	f := newJobs(t, recipe("a", 8), recipe("b", 16), recipe("c", 24))
	f.p.fail["a"], f.p.fail["b"] = errors.New("tool crashed"), errors.New("tool crashed")
	f.upload()
	r := f.run()
	f.equal([]any{r.Job.State, r.Job.FailureCode}, []any{media.JobPending, "retryable_failure"})
	f.equal(f.labels(), []string{"c"})
	f.now, f.p.rendered = f.now.Add(time.Hour), nil
	delete(f.p.fail, "b")
	f.equal(f.run().Job.State, media.JobPending)
	f.equal(f.p.rendered, []string{"a", "b"})
	for range 3 {
		f.equal(len(f.failed), 0)
		f.now = f.now.Add(time.Hour)
		r = f.run()
	}
	f.equal([]any{r.Job.State, r.Job.FailureCode}, []any{media.JobFailed, "attempts_exhausted"})
	f.equal(f.failed, []string{"a"})
	f.equal(f.labels(), []string{"b", "c"})
	// An operator can retry it after repairing the tool.
	delete(f.p.fail, "a")
	if _, e := f.RetryJob(ctx, actor, r.Job.ID); e != nil {
		t.Fatal(e)
	}
	f.equal(f.run().Job.State, media.JobSucceeded)
	f.equal(f.labels(), []string{"a", "b", "c"})
}

// A rejected recipe is final, but a temporary failure beside it is not.
func TestRejectedThumbnailKeepsRetryingTheOthers(t *testing.T) {
	f := newJobs(t, recipe("a", 8), recipe("b", 16))
	f.p.fail["a"], f.p.fail["b"] = media.ErrInvalid, errors.New("tool crashed")
	f.upload()
	f.equal(f.run().Job.State, media.JobPending)
	delete(f.p.fail, "b")
	f.now = f.now.Add(time.Hour)
	r := f.run()
	f.equal([]any{r.Job.State, r.Job.FailureCode}, []any{media.JobFailed, "operation_rejected"})
	f.equal(f.labels(), []string{"b"})
	f.equal(f.failed, []string{"a"})
}

func TestReuseWaitsForTheSharedJob(t *testing.T) {
	f := newJobs(t, recipe("a", 8), recipe("b", 16))
	u := f.upload()
	other := media.OwnerRef{Type: "website", ID: "other"}
	again, e := f.UploadAndAttach(ctx, actor, media.UploadInput{Owner: other, Slot: "photo", Filename: "photo.png", Body: picture(t), Deduplicate: true}, media.Placement{})
	if e != nil || again.Asset.ID != u.Asset.ID {
		t.Fatal("not reused", e)
	}
	f.equal(f.run().Job.Label, "a,b")
	if r := f.run(); r.Found {
		t.Fatal("duplicate job", r.Job)
	}
}

func TestSharedJobSkipsRemovedRecipes(t *testing.T) {
	f := newJobs(t, recipe("a", 8), recipe("b", 16))
	f.upload()
	for i := range f.config.Slots["website"] {
		f.config.Slots["website"][i].Conversions = []media.Conversion{recipe("b", 16)}
	}
	f.restart()
	if _, e := f.RebuildConversions(ctx, actor, media.RebuildFilter{}); e != nil {
		t.Fatal(e)
	}
	for range 2 {
		f.equal(f.run().Job.State, media.JobSucceeded)
	}
	f.equal(f.labels(), []string{"b"})
	f.equal(f.failed, []string{})
}

// The source was replaced while the first thumbnail was being made.
func TestSharedJobStopsForReplacedSource(t *testing.T) {
	f := newJobs(t, recipe("a", 8), recipe("b", 16), recipe("c", 24))
	u := f.upload()
	f.p.during = func(label string) {
		if label != "a" {
			return
		}
		f.p.during = nil
		if _, e := f.ReplaceSource(ctx, actor, media.ReplaceInput{AssetID: u.Asset.ID, ExpectedRevision: 1, Filename: "new.png", Body: strings.NewReader(largerPicture(t))}); e != nil {
			t.Fatal(e)
		}
	}
	r := f.run()
	f.equal([]any{r.Job.State, r.Job.FailureCode}, []any{media.JobSucceeded, "obsolete"})
	f.equal(f.p.rendered, []string{"a"})
	f.equal(f.run().Job.State, media.JobSucceeded)
	f.equal(f.labels(), []string{"a", "b", "c"})
}

// The worker published everything, but stopped before it saved the status.
func TestSharedJobConfirmedAfterLostStatus(t *testing.T) {
	f := newJobs(t, recipe("a", 8), recipe("b", 16))
	f.p.fail["b"] = errors.New("tool crashed")
	f.upload()
	for range 4 {
		f.run()
		f.now = f.now.Add(time.Hour)
	}
	delete(f.p.fail, "b")
	f.p.during = func(string) { f.now = f.now.Add(time.Hour) }
	if _, e := f.RunNext(ctx, actor); !errors.Is(e, media.ErrStale) {
		t.Fatal(e)
	}
	r := f.run()
	f.equal([]any{r.Job.State, r.Job.FailureCode}, []any{media.JobSucceeded, ""})
	f.equal(f.failed, []string{})
}

func TestLongLabelsAreSplitBetweenJobs(t *testing.T) {
	recipes := []media.Conversion{}
	for i := range 30 {
		recipes = append(recipes, recipe(fmt.Sprintf("%s%02d", strings.Repeat("x", 60), i), 8))
	}
	f := newJobs(t, recipes...)
	f.upload()
	jobs := 0
	for r := f.run(); r.Found; r = f.run() {
		if len(r.Job.Label) > 1000 {
			t.Fatal(len(r.Job.Label))
		}
		jobs++
	}
	f.equal(jobs, 2)
	f.equal(len(f.labels()), 30)
}

func largerPicture(t *testing.T) string {
	t.Helper()
	var b strings.Builder
	if e := png.Encode(&b, image.NewGray(image.Rect(0, 0, 80, 40))); e != nil {
		t.Fatal(e)
	}
	return b.String()
}
