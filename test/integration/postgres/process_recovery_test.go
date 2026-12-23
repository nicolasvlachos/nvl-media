package integration_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/database/postgres"
	"github.com/nicolasvlachos/nvl-media/media/storage"
)

// Exit only in the re-executed worker. No defers, rollback or clean shutdown.
const interruptedExit = 73

type interruptWrite struct{}

func (interruptWrite) Write([]byte) (int, error) {
	os.Exit(interruptedExit)
	return 0, io.ErrClosedPipe
}

type interruptProcessor struct{ media.Processor }

func (p interruptProcessor) Convert(c context.Context, r io.Reader, _ io.Writer, v media.Conversion) (int, int, string, error) {
	return p.Processor.Convert(c, r, interruptWrite{}, v)
}

type interruptStore struct{ media.Store }

func (s interruptStore) Put(c context.Context, key string, src io.Reader, n int64, mime string) error {
	if err := s.Store.Put(c, key, src, n, mime); err != nil {
		return err
	}
	os.Exit(interruptedExit)
	return nil
}

type interruptPublication struct {
	media.Repository
	phase string
}
type variationTx struct {
	media.WriteTx
	published bool
}

func (t *variationTx) InsertVariation(v media.Variation) error {
	err := t.WriteTx.InsertVariation(v)
	t.published = err == nil
	return err
}
func (r interruptPublication) Update(c context.Context, fn func(media.WriteTx) error) error {
	var published bool
	err := r.Repository.Update(c, func(tx media.WriteTx) error {
		v := &variationTx{WriteTx: tx}
		if err := fn(v); err != nil {
			return err
		}
		published = v.published
		if published && r.phase == "before-commit" {
			os.Exit(interruptedExit)
		}
		return nil
	})
	if err == nil && published && r.phase == "after-commit" {
		os.Exit(interruptedExit)
	}
	return err
}

func workerChild(t *testing.T, phase string) {
	cfg, err := pgx.ParseConfig(os.Getenv("NVL_TEST_POSTGRES_DSN"))
	must(t, err)
	schema := os.Getenv("NVL_CHILD_SCHEMA")
	if len(schema) != len("nvl_test_")+24 || schema[:9] != "nvl_test_" {
		t.Fatal("missing test schema")
	}
	cfg.RuntimeParams["search_path"] = schema
	db := stdlib.OpenDB(*cfg)
	defer db.Close()
	root, err := storage.NewLocal(os.Getenv("NVL_CHILD_ROOT"))
	must(t, err)
	defer root.Close()
	repo := interruptPublication{postgres.New(db), phase}
	var store media.Store = root
	if phase == "put" {
		store = interruptStore{root}
	}
	svc := newCrashService(t, repo, store, time.Now, func(c *media.Config) {
		if phase == "convert" {
			c.Processor = interruptProcessor{c.Processor}
		}
	})
	_, err = svc.RunNext(t.Context(), crashActor)
	t.Fatal("worker missed interruption", err)
}

func TestWorkerInterruption(t *testing.T) {
	if phase := os.Getenv("NVL_CHILD_PHASE"); phase != "" {
		workerChild(t, phase)
		return
	}
	rounds := 1
	if os.Getenv("NVL_TEST_STRESS") == "1" {
		rounds = 25
	}
	for _, phase := range []string{"convert", "put", "before-commit", "after-commit"} {
		for i := range rounds {
			t.Run(fmt.Sprintf("%s/%02d", phase, i), func(t *testing.T) {
				c, cfg := isolatedPostgres(t)
				db := stdlib.OpenDB(*cfg)
				defer db.Close()
				repo := postgres.New(db)
				must(t, repo.Migrate(c))
				dir := t.TempDir()
				root, err := storage.NewLocal(dir)
				must(t, err)
				defer root.Close()
				now := time.Now().UTC()
				svc := newCrashService(t, repo, root, func() time.Time { return now })
				raw := crashPNG(t)
				asset, err := uploadCrashFixture(svc, c, raw)
				must(t, err)
				bin, err := os.Executable()
				must(t, err)
				cmd := exec.CommandContext(c, bin, "-test.run=^TestWorkerInterruption$")
				cmd.Env = append(os.Environ(), "NVL_CHILD_PHASE="+phase, "NVL_CHILD_SCHEMA="+cfg.RuntimeParams["search_path"], "NVL_CHILD_ROOT="+dir, "TMPDIR="+t.TempDir())
				out, err := cmd.CombinedOutput()
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != interruptedExit {
					t.Fatalf("child %v %.300s", err, out)
				}
				var running int
				must(t, db.QueryRowContext(c, "SELECT count(*) FROM nvl_media_jobs WHERE state='running'").Scan(&running))
				if running != 1 {
					t.Fatal("claim was lost")
				}
				if x, e := svc.RunNext(c, crashActor); e != nil || x.Found {
					t.Fatal("early reclaim", e)
				}
				now = now.Add(2 * time.Hour)
				x, e := svc.RunNext(c, crashActor)
				must(t, e)
				if !x.Found || x.Job.State != media.JobSucceeded || x.Job.Attempts != 2 {
					t.Fatal("recovery", x.Job.State, x.Job.Attempts)
				}
				if y, e := svc.RunNext(c, crashActor); e != nil || y.Found {
					t.Fatal("extra job", e)
				}
				report, e := svc.Reconcile(c, crashActor, 10)
				must(t, e)
				want := 0
				if phase == "before-commit" {
					want = 1
				}
				if report.Failed != 0 || report.Removed != want {
					t.Fatal("incorrect cleanup", report)
				}
				must(t, repo.Read(c, func(tx media.ReadTx) error {
					vs, err := tx.Variations(asset.ID)
					if err != nil {
						return err
					}
					if len(vs) != 1 {
						return fmt.Errorf("published %d variations", len(vs))
					}
					return nil
				}))
				for _, label := range []string{"", "square"} {
					d, e := svc.OpenDownload(c, crashActor, media.DownloadRequest{Owner: crashOwner, Slot: "logos", AssetID: asset.ID, Label: label})
					must(t, e)
					b, e := io.ReadAll(d.Body)
					must(t, e)
					must(t, d.Body.Close())
					if label == "" && !bytes.Equal(raw, b) {
						t.Fatal("original changed")
					}
					im, e := png.Decode(bytes.NewReader(b))
					must(t, e)
					if label != "" && (im.Bounds().Dx() != 16 || im.Bounds().Dy() != 11) {
						t.Fatal("bad geometry", im.Bounds())
					}
				}
				files := 0
				must(t, filepath.WalkDir(dir, func(_ string, d os.DirEntry, e error) error {
					if e == nil && !d.IsDir() {
						files++
					}
					return e
				}))
				n := 2
				if phase == "put" {
					n++
				} // uncertain write must stay quarantined
				if files != n {
					t.Fatalf("found %d objects, want %d", files, n)
				}
			})
		}
	}
}
