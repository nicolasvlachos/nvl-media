package native_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image/color"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/database/memory"
	"github.com/nicolasvlachos/nvl-media/media/database/postgres"
	"github.com/nicolasvlachos/nvl-media/media/scanner"
	"github.com/nicolasvlachos/nvl-media/media/storage"
)

func checked(t *testing.T, e error) {
	t.Helper()
	if e != nil {
		t.Fatal(e)
	}
}
func digest(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func mediaRepo(t *testing.T, backend string) media.Repository {
	t.Helper()
	if backend == "memory" {
		return memory.New()
	}
	dsn := os.Getenv("NVL_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Fatal("requires a disposable PostgreSQL database")
	}
	cfg, e := pgx.ParseConfig(dsn)
	checked(t, e)
	admin := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { admin.Close() })
	schema := fmt.Sprintf("nvl_review_%d_%d", os.Getpid(), time.Now().UnixNano())
	_, e = admin.ExecContext(t.Context(), "CREATE SCHEMA "+schema)
	checked(t, e)
	t.Cleanup(func() {
		if _, err := admin.ExecContext(context.Background(), "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error(err)
		}
	})
	cfg.RuntimeParams["search_path"] = schema
	cfg.RuntimeParams["timezone"] = "Pacific/Chatham"
	db := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { db.Close() })
	repo := postgres.New(db)
	checked(t, repo.Migrate(t.Context()))
	return repo
}

func TestMediaRoundTrip(t *testing.T) {
	for _, backend := range []string{"memory", "postgres"} {
		for _, original := range []media.ImageFormat{media.AVIF, media.WebP} {
			for _, path := range []string{"direct", "queued"} {
				for _, format := range []media.ImageFormat{media.PNG, media.JPEG, media.WebP, media.AVIF} {
					t.Run(fmt.Sprintf("%s/%s/%s/%s", backend, original, path, format), func(t *testing.T) {
						ctx := t.Context()
						actor := media.Actor{Type: "test", ID: "editor"}
						owner := media.OwnerRef{Type: "edition", ID: "one"}
						repo := mediaRepo(t, backend)
						p := worker(t)
						store, e := storage.NewLocal(t.TempDir())
						checked(t, e)
						t.Cleanup(func() { store.Close() })
						stage, e := storage.NewLocal(t.TempDir())
						checked(t, e)
						t.Cleanup(func() { stage.Close() })
						now := time.Date(2026, 1, 1, 0, 0, 0, 987654321, time.FixedZone("quarter", 20700))
						slot := media.Slot{Name: "covers", Disk: "art", Visibility: media.Public, Reusable: true, MaxFiles: 3, MaxBytes: 1 << 20, MIMEs: []string{"image/png", "image/jpeg", "image/avif", "image/webp"}, Conversions: []media.Conversion{{Label: "preview", Fit: media.FitCrop, MaxWidth: 17, MaxHeight: 13, Format: format, Quality: 90}}}
						cfg := media.Config{
							Repo: repo, Processor: p, Clock: func() time.Time { return now }, TempDir: t.TempDir(), StagingDisk: "parts",
							Auth: media.AuthorizerFunc(func(_ context.Context, a media.Actor, _ media.Action, _ media.Target) error {
								if a != actor {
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
							Scanner: scanner.ClamAV{Network: "tcp", Address: os.Getenv("NVL_TEST_CLAMD"), Timeout: 10 * time.Second, MaxBytes: 1 << 20},
							Disks:   map[string]media.Disk{"art": {Store: store, AllowPublic: true}, "parts": {Store: stage, AllowPrivate: true, PhysicallyPrivate: true}},
							Slots:   map[string][]media.Slot{"edition": {slot}},
						}
						s, e := media.New(cfg)
						checked(t, e)
						originalName := "cover." + string(original)
						source := render(t, p, bytes.NewReader(solid(t, 31, 23, color.NRGBA{200, 10, 35, 255})), original, media.FitInside, 90, 31, 23, 31, 23)
						placement := media.Placement{Collection: "print", PinRevision: true, Metadata: map[string]string{"locale": "Ελληνικά"}}
						var upload media.UploadResult
						var id media.UploadID
						run := func(jobID media.JobID) {
							t.Helper()
							r, err := s.RunNext(ctx, actor)
							checked(t, err)
							if !r.Found || r.Job.ID != jobID || r.Job.State != media.JobSucceeded || r.Job.Attempts != 1 {
								t.Fatalf("job state=%s code=%s", r.Job.State, r.Job.FailureCode)
							}
						}
						if path == "direct" {
							upload, e = s.UploadAndAttach(ctx, actor, media.UploadInput{Owner: owner, Slot: slot.Name, Filename: originalName, Body: bytes.NewReader(source), ExpectedSHA256: digest(source)}, placement)
							checked(t, e)
						} else {
							session, err := s.BeginMultipart(ctx, actor, media.BeginUpload{Owner: owner, Slot: slot.Name, Filename: originalName, Size: int64(len(source)), PartSize: 65536, SHA256: digest(source), TTL: time.Hour})
							checked(t, err)
							id = session.ID
							for range 2 {
								_, err = s.PutPart(ctx, actor, id, 1, digest(source), bytes.NewReader(source))
								checked(t, err)
							}
							jobID, err := s.QueueMultipartCompletion(ctx, actor, id, placement)
							checked(t, err)
							s, e = media.New(cfg)
							checked(t, e)
							run(jobID)
							upload, e = s.CompleteMultipart(ctx, actor, id, &placement)
							checked(t, e)
						}
						a := upload.Asset
						if a.CreatedAt.Location() != time.UTC || a.CreatedAt.Nanosecond() != 987654000 || a.SHA256 != digest(source) {
							t.Fatal("source precision or digest")
						}
						dynamic, err := s.Attach(ctx, actor, media.AttachInput{Owner: owner, Slot: slot.Name, AssetID: a.ID, Collection: "web"})
						checked(t, err)
						request := func(u media.Attachment, label string) media.DownloadRequest {
							return media.DownloadRequest{Owner: owner, Slot: slot.Name, AttachmentID: u.ID, Label: label}
						}
						read := func(u media.Attachment, label string, rev media.Revision) []byte {
							t.Helper()
							d, err := s.OpenDownload(ctx, actor, request(u, label))
							checked(t, err)
							data, err := io.ReadAll(d.Body)
							checked(t, err)
							checked(t, d.Body.Close())
							if int64(len(data)) != d.Size || d.Revision != rev {
								t.Fatal("download size or revision")
							}
							return data
						}
						pin := upload.Attachment
						first, err := s.QueueConversion(ctx, actor, a.ID, "preview")
						checked(t, err)
						run(first.ID)
						old := read(pin, "preview", 1)
						probe(t, old, format, 17, 13)
						if !bytes.Equal(old, read(dynamic, "preview", 1)) {
							t.Fatal("initial variants differ")
						}
						now = now.Add(999 * time.Nanosecond)
						newSource := solid(t, 29, 25, color.NRGBA{19, 171, 67, 255})
						next, err := s.ReplaceSource(ctx, actor, media.ReplaceInput{AssetID: a.ID, ExpectedRevision: 1, Filename: "next.png", Body: bytes.NewReader(newSource)})
						checked(t, err)
						if next.Revision != 2 || next.UpdatedAt.Location() != time.UTC || !next.UpdatedAt.After(a.CreatedAt) {
							t.Fatal("replacement revision or timestamp")
						}
						if _, err = s.OpenDownload(ctx, actor, request(dynamic, "preview")); !errors.Is(err, media.ErrNotFound) {
							t.Fatalf("premature variation: %v", err)
						}
						_, err = s.Generate(ctx, actor, a.ID, "preview", 2)
						checked(t, err)
						s, e = media.New(cfg)
						checked(t, e)
						if !bytes.Equal(read(pin, "", 1), source) || !bytes.Equal(read(dynamic, "", 2), newSource) || !bytes.Equal(old, read(pin, "preview", 1)) {
							t.Fatal("pin drift")
						}
						latest := read(dynamic, "preview", 2)
						probe(t, latest, format, 17, 13)
						if bytes.Equal(old, latest) {
							t.Fatal("replacement still serves old variation")
						}
						if id != "" {
							replay, err := s.CompleteMultipart(ctx, actor, id, &placement)
							checked(t, err)
							if replay.Asset.Revision != 1 || replay.Asset.SHA256 != a.SHA256 || replay.Attachment.ID != pin.ID {
								t.Fatal("completion replay drift")
							}
						}
						cp, err := s.Copy(ctx, actor, request(pin, "preview"), media.UploadInput{Owner: owner, Slot: slot.Name, ExpectedSHA256: digest(old)}, nil)
						checked(t, err)
						if cp.Asset.SHA256 != digest(old) || !strings.HasPrefix(cp.Asset.Filename, "cover-preview.") {
							t.Fatal("pinned copy drift")
						}
						if err = s.DeleteUnused(ctx, actor, a.ID); !errors.Is(err, media.ErrInUse) {
							t.Fatal("expected in use")
						}
						checked(t, s.ClearSlot(ctx, actor, owner, slot.Name))
						for _, asset := range []media.Asset{a, cp.Asset} {
							checked(t, s.DeleteUnused(ctx, actor, asset.ID))
							r, err := s.RunNext(ctx, actor)
							checked(t, err)
							if !r.Found || r.Job.Kind != media.PurgeJob || r.Job.State != media.JobSucceeded {
								t.Fatal("purge failed")
							}
						}
						report, err := s.Reconcile(ctx, actor, 100)
						checked(t, err)
						if report.Failed != 0 {
							t.Fatal("cleanup failed")
						}
						checked(t, repo.Read(ctx, func(tx media.ReadTx) error {
							for _, asset := range []media.Asset{a, cp.Asset} {
								versions, e := tx.Revisions(asset.ID)
								if e != nil {
									return e
								}
								for _, v := range versions {
									r, e := tx.Object(v.Disk, v.Key)
									if e != nil || r.State != media.ObjectRemoved {
										return fmt.Errorf("original not retired")
									}
								}
								variants, e := tx.Variations(asset.ID)
								if e != nil {
									return e
								}
								for _, v := range variants {
									r, e := tx.Object("art", v.Key)
									if e != nil || r.State != media.ObjectRemoved {
										return fmt.Errorf("variation not retired")
									}
								}
							}
							return nil
						}))
					})
				}
			}
		}
	}
}
