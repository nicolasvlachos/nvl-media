package integration_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/database/postgres"
	"github.com/nicolasvlachos/nvl-media/media/processor"
	"github.com/nicolasvlachos/nvl-media/media/storage"
)

var crashActor = media.Actor{Type: "system", ID: "test"}
var crashOwner = media.OwnerRef{Type: "team", ID: "one"}

func newCrashService(t *testing.T, repo media.Repository, st media.Store, clock func() time.Time, options ...func(*media.Config)) *media.Service {
	cfg := media.Config{Repo: repo, Clock: clock, Auth: media.AuthorizerFunc(func(_ context.Context, a media.Actor, _ media.Action, _ media.Target) error {
		if a != crashActor {
			return media.ErrForbidden
		}
		return nil
	}),
		Owners: media.OwnerResolverFunc(func(_ context.Context, o media.OwnerRef) error {
			if o != crashOwner {
				return media.ErrNotFound
			}
			return nil
		}),
		Scanner: media.ScannerFunc(func(_ context.Context, r io.Reader) error { _, e := io.Copy(io.Discard, r); return e }), Processor: processor.Image{}, TempDir: t.TempDir(),
		Disks: map[string]media.Disk{"pub": {Store: st, AllowPublic: true}},
		Slots: map[string][]media.Slot{"team": {{Name: "logos", Disk: "pub", Visibility: media.Public, Reusable: true, MaxBytes: 1 << 20, MIMEs: []string{"image/png"}, AutoConvert: true, Conversions: []media.Conversion{{Label: "square", MaxWidth: 16, MaxHeight: 16, Format: media.PNG, Quality: 90}}}}}}
	for _, configure := range options {
		configure(&cfg)
	}
	s, e := media.New(cfg)
	must(t, e)
	return s
}

func crashPNG(t *testing.T) []byte {
	var b bytes.Buffer
	must(t, png.Encode(&b, image.NewNRGBA(image.Rect(0, 0, 48, 32))))
	return b.Bytes()
}

func uploadCrashFixture(s *media.Service, c context.Context, raw []byte) (media.Asset, error) {
	return s.Upload(c, crashActor, media.UploadInput{Owner: crashOwner, Slot: "logos", Body: bytes.NewReader(raw), Filename: "a.png"})
}

type stopRepo struct {
	media.Repository
	phase string
	fired bool
	stop  func()
}

type observedTx struct {
	media.WriteTx
	published, confirmed bool
}

func (o *observedTx) InsertAsset(a media.Asset) error {
	o.published = true
	return o.WriteTx.InsertAsset(a)
}

func (o *observedTx) SaveObject(r media.ObjectRecord) error {
	if r.WriteConfirmed && r.State == media.ObjectStaging {
		o.confirmed = true
	}
	return o.WriteTx.SaveObject(r)
}

func (r *stopRepo) Update(c context.Context, fn func(media.WriteTx) error) error {
	return r.Repository.Update(c, func(tx media.WriteTx) error {
		o := &observedTx{WriteTx: tx}
		if e := fn(o); e != nil {
			return e
		}
		if !r.fired && (o.confirmed && r.phase == "confirmation" || o.published && r.phase == "publication") {
			r.fired = true
			r.stop()
		}
		return nil
	})
}

// The cluster is initialized and shut down entirely within this test. Never use a host DSN.
func TestDatabaseCrash(t *testing.T) {
	if os.Getenv("NVL_ENABLE_TEMP_CLUSTER") != "1" {
		t.Skip("opt in to disposable PostgreSQL cluster")
	}
	base, e := os.MkdirTemp("/tmp", "nvl-isolated-")
	must(t, e)
	dir := filepath.Join(base, "data")
	run := func(tool string, args ...string) {
		t.Helper()
		cmd := exec.Command(tool, args...)
		out, e := cmd.CombinedOutput()
		if e != nil {
			t.Fatalf("%s %v %.1800s", tool, e, out)
		}
	}

	running := false
	start := func() {
		run("pg_ctl", "-D", dir, "-o", "-h '' -p 55349 -k "+base, "-l", filepath.Join(base, "postgres.log"), "-w", "start")
		running = true
	}
	stop := func() { run("pg_ctl", "-D", dir, "-m", "immediate", "-w", "stop"); running = false }
	defer func() {
		if running {
			run("pg_ctl", "-D", dir, "-m", "fast", "-w", "stop")
		}
		if _, err := os.Stat(filepath.Join(dir, "postmaster.pid")); os.IsNotExist(err) {
			os.RemoveAll(base)
		}
	}()
	run("initdb", "-D", dir, "-U", "crash", "-A", "trust", "--locale=C", "--encoding=UTF8")
	start()
	c := context.Background()
	cfg, e := pgx.ParseConfig("postgres://crash@/postgres?host=" + base + "&port=55349&sslmode=disable")
	must(t, e)
	db := stdlib.OpenDB(*cfg)
	defer db.Close()
	db.SetMaxIdleConns(0)
	r := postgres.New(db)
	must(t, r.Migrate(c))
	now := time.Now().UTC()
	st, e := storage.NewLocal(t.TempDir())
	must(t, e)
	defer st.Close()
	hook := &stopRepo{Repository: r, stop: stop}
	s := newCrashService(t, hook, st, func() time.Time { return now })
	raw := crashPNG(t)
	expectedQuarantine := 0
	for _, phase := range []string{"confirmation", "publication", "after-commit"} {
		t.Run(phase, func(t *testing.T) {
			hook.phase = phase
			hook.fired = false
			a, e := uploadCrashFixture(s, c, raw)
			if phase == "after-commit" {
				must(t, e)
				stop()
			} else if e == nil || !hook.fired {
				t.Fatal("interruption did not fire", e)
			}
			if _, e := s.Catalog(c, crashActor, "", 10); e == nil {
				t.Error("read succeeded while down")
			}
			start()
			must(t, db.Ping())
			must(t, r.Migrate(c))
			page, e := s.Catalog(c, crashActor, "", 10)
			must(t, e)
			if phase != "after-commit" && len(page.Assets) != 0 {
				t.Fatal("partial publication")
			}
			now = now.Add(2 * time.Hour)
			report, e := s.Reconcile(c, crashActor, 10)
			must(t, e)
			wantRemoved := 0
			if phase == "publication" {
				wantRemoved = 1
			}
			if report.Failed != 0 || report.Removed != wantRemoved {
				t.Fatal(report)
			}
			var unconfirmed int
			must(t, db.QueryRow("SELECT count(*) FROM nvl_media_objects WHERE NOT write_confirmed AND state='staging'").Scan(&unconfirmed))
			if phase == "confirmation" {
				expectedQuarantine++
			}
			if unconfirmed != expectedQuarantine {
				t.Fatal("quarantine", unconfirmed)
			}
			if phase == "after-commit" {
				if len(page.Assets) != 1 || page.Assets[0].ID != a.ID {
					t.Fatal("committed publication lost")
				}
				j, e := s.RunNext(c, crashActor)
				must(t, e)
				if !j.Found || j.Job.State != media.JobSucceeded {
					t.Fatal("queue loss")
				}
				dl, e := s.OpenDownload(c, crashActor, media.DownloadRequest{Owner: crashOwner, Slot: "logos", AssetID: a.ID})
				must(t, e)
				got, e := io.ReadAll(dl.Body)
				must(t, e)
				must(t, dl.Body.Close())
				if !bytes.Equal(got, raw) {
					t.Fatal("changed bytes")
				}
			}
		})
		if !running {
			start()
		}
	}
}

func TestWriterContention(t *testing.T) {
	c, cfg := isolatedPostgres(t)
	store, e := storage.NewLocal(t.TempDir())
	must(t, e)
	defer store.Close()
	const workers = 6
	var hosts []*media.Service
	for range 4 {
		db := stdlib.OpenDB(*cfg)
		db.SetMaxOpenConns(6)
		defer db.Close()
		repo := postgres.New(db)
		must(t, repo.Migrate(c))
		hosts = append(hosts, newCrashService(t, repo, store, time.Now))
	}
	admin := stdlib.OpenDB(*cfg)
	defer admin.Close()
	raw := crashPNG(t)
	const rounds = 40
	var samples []time.Duration
	var mu sync.Mutex
	run := func(fn func(*media.Service, int) error) []error {
		var wg sync.WaitGroup
		results := make([]error, workers)
		gate := make(chan struct{})
		for i := range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-gate
				start := time.Now()
				results[i] = fn(hosts[i%len(hosts)], i)
				mu.Lock()
				samples = append(samples, time.Since(start))
				mu.Unlock()
			}()
		}
		close(gate)
		wg.Wait()
		return results
	}
	started := time.Now()
	var succeeded, obsolete int
	for round := range rounds {
		ids := make([]media.Asset, workers)
		for _, e := range run(func(s *media.Service, i int) error { v, e := uploadCrashFixture(s, c, raw); ids[i] = v; return e }) {
			must(t, e)
		}
		wins := 0
		for _, e := range run(func(s *media.Service, i int) error {
			_, e := s.ReplaceSource(c, crashActor, media.ReplaceInput{AssetID: ids[0].ID, ExpectedRevision: 1, Body: bytes.NewReader(raw), Filename: fmt.Sprintf("next-%d.png", i)})
			return e
		}) {
			if e == nil {
				wins++
			} else if !errors.Is(e, media.ErrStale) {
				t.Fatal("unexpected contention", e)
			}
		}
		if wins != 1 {
			t.Fatalf("round %d winners %d", round, wins)
		}
		seen := map[media.JobID]bool{}
		for _, e := range run(func(s *media.Service, i int) error {
			for {
				r, e := s.RunNext(c, crashActor)
				if e != nil || !r.Found {
					return e
				}
				if r.Job.State != media.JobSucceeded {
					return fmt.Errorf("job state %s", r.Job.State)
				}
				mu.Lock()
				dup := seen[r.Job.ID]
				seen[r.Job.ID] = true
				if r.Job.FailureCode == "obsolete" {
					obsolete++
				} else {
					succeeded++
				}
				mu.Unlock()
				if dup {
					return errors.New("duplicate claim")
				}
			}
		}) {
			must(t, e)
		}
		if len(seen) != workers+1 {
			t.Fatalf("round %d processed %d", round, len(seen))
		}
	}
	if succeeded != rounds*workers || obsolete != rounds {
		t.Fatalf("finished %d obsolete %d", succeeded, obsolete)
	}
	for _, table := range []string{"assets", "variations"} {
		var n int
		must(t, admin.QueryRow("SELECT count(*) FROM nvl_media_"+table).Scan(&n))
		if n != workers*rounds {
			t.Fatalf("%s %d", table, n)
		}
	}
	sort.Slice(samples, func(i, j int) bool { return samples[i] < samples[j] })
	t.Logf("waves=%d uploads=%d replace_winners=%d stale=%d succeeded=%d obsolete=%d wall=%s sample_count=%d p50=%s p95=%s p99=%s", rounds, rounds*workers, rounds, rounds*(workers-1), succeeded, obsolete, time.Since(started), len(samples), samples[len(samples)/2], samples[len(samples)*95/100], samples[len(samples)*99/100])
}
