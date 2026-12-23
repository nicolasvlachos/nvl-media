// Package restore exercises a quiescent PostgreSQL and local object snapshot.
// The launcher creates an isolated socket-only cluster and two fresh databases.
package restore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/database/postgres"
	"github.com/nicolasvlachos/nvl-media/media/processor"
	"github.com/nicolasvlachos/nvl-media/media/storage"
)

var (
	actor   = media.Actor{Type: "system", ID: "restore"}
	site    = media.OwnerRef{Type: "site", ID: "home"}
	invoice = media.OwnerRef{Type: "invoice", ID: "one"}
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func openService(t *testing.T, ctx context.Context, dbName, root string) (*media.Service, *sql.DB, func()) {
	t.Helper()
	cfg, err := pgx.ParseConfig("sslmode=disable dbname=" + dbName)
	must(t, err)
	if cfg.Host != os.Getenv("NVL_RESTORE_SOCKET") || !strings.HasPrefix(cfg.Host, "/tmp/nvl-restore.") || cfg.User != "nvl_drill" || len(cfg.Fallbacks) != 0 {
		t.Fatal("use make restore-drill")
	}
	db := stdlib.OpenDB(*cfg)
	repo := postgres.New(db)
	// Do not repair a partial restore before validating it.
	if dbName == "source_media" {
		must(t, repo.Migrate(ctx))
	}
	pub, err := storage.NewLocal(filepath.Join(root, "public"))
	must(t, err)
	priv, err := storage.NewLocal(filepath.Join(root, "private"))
	must(t, err)
	closeAll := func() { must(t, pub.Close()); must(t, priv.Close()); must(t, db.Close()) }
	logo := media.Slot{Name: "logo", Disk: "public", Visibility: media.Public, Reusable: true, MaxFiles: 1, MaxBytes: 1 << 20, MIMEs: []string{"image/png"}, Conversions: []media.Conversion{{Label: "thumb", MaxWidth: 12, MaxHeight: 12, Format: media.PNG, Quality: 90}}}
	docs := media.Slot{Name: "docs", Disk: "private", Visibility: media.Private, MaxFiles: 2, MaxBytes: 1 << 20, MIMEs: []string{"application/pdf"}}
	svc, err := media.New(media.Config{
		Repo: repo, TempDir: t.TempDir(), Processor: processor.Image{}, StagingDisk: "private",
		Disks: map[string]media.Disk{"public": {Store: pub, AllowPublic: true}, "private": {Store: priv, AllowPrivate: true, PhysicallyPrivate: true}},
		Slots: map[string][]media.Slot{"site": {logo}, "invoice": {logo, docs}},
		Auth: media.AuthorizerFunc(func(_ context.Context, a media.Actor, _ media.Action, _ media.Target) error {
			if a != actor {
				return media.ErrForbidden
			}
			return nil
		}),
		Owners: media.OwnerResolverFunc(func(_ context.Context, o media.OwnerRef) error {
			if o != site && o != invoice {
				return media.ErrNotFound
			}
			return nil
		}),
		Scanner: media.ScannerFunc(func(_ context.Context, r io.Reader) error { _, err := io.Copy(io.Discard, r); return err }),
	})
	must(t, err)
	return svc, db, closeAll
}

func inventory(t *testing.T, root string) map[string][32]byte {
	t.Helper()
	sums := map[string][32]byte{}
	must(t, filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("unexpected file type")
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		sums[rel] = sha256.Sum256(data)
		return nil
	}))
	return sums
}

func TestCoordinatedRestore(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	dir := t.TempDir()
	objects := filepath.Join(dir, "objects")
	svc, db, stop := openService(t, ctx, "source_media", objects)
	var images [2][]byte
	for i := range images {
		im := image.NewRGBA(image.Rect(0, 0, 32, 24))
		im.Set(0, 0, color.RGBA{R: uint8(64 + i*128), A: 255})
		var b bytes.Buffer
		must(t, png.Encode(&b, im))
		images[i] = b.Bytes()
	}
	a, err := svc.UploadAndAttach(ctx, actor, media.UploadInput{Owner: site, Slot: "logo", Filename: "first.png", Body: bytes.NewReader(images[0])}, media.Placement{})
	must(t, err)
	pin, err := svc.Attach(ctx, actor, media.AttachInput{Owner: invoice, Slot: "logo", AssetID: a.Asset.ID, PinRevision: true})
	must(t, err)
	_, err = svc.Generate(ctx, actor, a.Asset.ID, "thumb", 1)
	must(t, err)
	_, err = svc.ReplaceSource(ctx, actor, media.ReplaceInput{AssetID: a.Asset.ID, ExpectedRevision: 1, Filename: "second.png", Body: bytes.NewReader(images[1])})
	must(t, err)
	job, err := svc.QueueConversion(ctx, actor, a.Asset.ID, "thumb")
	must(t, err)
	stage := func(body string) media.UploadID {
		hash := fmt.Sprintf("%x", sha256.Sum256([]byte(body)))
		u, err := svc.BeginMultipart(ctx, actor, media.BeginUpload{Owner: invoice, Slot: "docs", Filename: "file.pdf", Size: int64(len(body)), PartSize: 64 << 10, SHA256: hash, TTL: time.Hour})
		must(t, err)
		_, err = svc.PutPart(ctx, actor, u.ID, 1, hash, strings.NewReader(body))
		must(t, err)
		return u.ID
	}
	done := stage("%PDF-1.6\nfinished\n")
	placed, err := svc.CompleteMultipart(ctx, actor, done, &media.Placement{})
	must(t, err)
	pending := stage("%PDF-1.6\npending\n")
	download := func(t *testing.T, service *media.Service, req media.DownloadRequest, rev media.Revision) []byte {
		d, err := service.OpenDownload(ctx, actor, req)
		must(t, err)
		b, err := io.ReadAll(d.Body)
		must(t, err)
		must(t, d.Body.Close())
		if d.Revision != rev || int64(len(b)) != d.Size {
			t.Fatal("revision or length mismatch")
		}
		return b
	}
	thumb := media.DownloadRequest{Owner: invoice, Slot: "logo", AttachmentID: pin.ID, Label: "thumb"}
	originalThumb := download(t, svc, thumb, 1)
	counts := func(t *testing.T, db *sql.DB) map[string]int {
		result := map[string]int{}
		for _, table := range []string{"assets", "revisions", "attachments", "variations", "objects", "upload_sessions", "jobs"} {
			var n int
			must(t, db.QueryRowContext(ctx, "SELECT count(*) FROM nvl_media_"+table).Scan(&n))
			if n == 0 {
				t.Fatal("empty table", table)
			}
			result[table] = n
		}
		return result
	}
	originalCounts := counts(t, db)
	stop()
	// The only writer is now closed. Snapshot and restore both halves independently.
	command := func(name string, args ...string) {
		cmd := exec.CommandContext(ctx, name, args...)
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v %.200s", name, err, b)
		}
	}
	dump := filepath.Join(dir, "media.dump")
	command("pg_dump", "--format=custom", "--file", dump, "source_media")
	sums := inventory(t, objects)
	snapshot := filepath.Join(dir, "backup")
	must(t, os.CopyFS(snapshot, os.DirFS(objects)))
	must(t, os.Rename(objects, objects+"-offline"))
	started := time.Now()
	command("pg_restore", "--exit-on-error", "--single-transaction", "--dbname=restored_media", dump)
	restored := filepath.Join(dir, "restored")
	must(t, os.CopyFS(restored, os.DirFS(snapshot)))
	if len(sums) < 5 || !maps.Equal(sums, inventory(t, restored)) {
		t.Fatal("object inventory mismatch")
	}
	service, db, stop := openService(t, ctx, "restored_media", restored)
	defer stop()
	if !maps.Equal(originalCounts, counts(t, db)) {
		t.Fatal("incomplete relational restore")
	}
	checks, err := service.Doctor(ctx, actor)
	must(t, err)
	for _, c := range checks {
		if !c.Passed {
			t.Fatal("failed readiness", c.Name)
		}
	}
	t.Logf("verified seven tables and %d files in %v", len(sums), time.Since(started))
	t.Run("pins-and-dynamic", func(t *testing.T) {
		original := thumb
		original.Label = ""
		current := media.DownloadRequest{Owner: site, Slot: "logo", AttachmentID: a.Attachment.ID}
		if !bytes.Equal(download(t, service, original, 1), images[0]) || !bytes.Equal(download(t, service, current, 2), images[1]) || !bytes.Equal(download(t, service, thumb, 1), originalThumb) {
			t.Fatal("download mismatch")
		}
	})
	t.Run("completion-replay", func(t *testing.T) {
		replay, err := service.CompleteMultipart(ctx, actor, done, &media.Placement{})
		must(t, err)
		if replay.Asset.ID != placed.Asset.ID || replay.Attachment.ID != placed.Attachment.ID || !maps.Equal(originalCounts, counts(t, db)) {
			t.Fatal("replay changed state")
		}
	})
	t.Run("resume-private-upload", func(t *testing.T) {
		result, err := service.CompleteMultipart(ctx, actor, pending, &media.Placement{})
		must(t, err)
		data := download(t, service, media.DownloadRequest{Owner: invoice, Slot: "docs", AttachmentID: result.Attachment.ID}, 1)
		if string(data) != "%PDF-1.6\npending\n" {
			t.Fatal("wrong staged bytes")
		}
	})
	t.Run("resume-worker", func(t *testing.T) {
		status, err := service.ReadJob(ctx, actor, job.ID)
		must(t, err)
		if status.State != media.JobPending {
			t.Fatal("lost pending job")
		}
		result, err := service.RunNext(ctx, actor)
		must(t, err)
		if !result.Found || result.Job.ID != job.ID || result.Job.State != media.JobSucceeded {
			t.Fatal("restored job failed")
		}
		download(t, service, media.DownloadRequest{Owner: site, Slot: "logo", AttachmentID: a.Attachment.ID, Label: "thumb"}, 2)
	})
}
