package integration_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/database/postgres"
	"github.com/nicolasvlachos/nvl-media/media/httpmedia"
	"github.com/nicolasvlachos/nvl-media/media/processor"
	"github.com/nicolasvlachos/nvl-media/media/storage"
)

func isolatedPostgres(t *testing.T) (context.Context, *pgx.ConnConfig) {
	t.Helper()
	dsn := os.Getenv("NVL_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("set NVL_TEST_POSTGRES_DSN to run real PostgreSQL integration")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)
	cfg, e := pgx.ParseConfig(dsn)
	must(t, e)
	admin := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { admin.Close() })
	var rnd [12]byte
	_, e = rand.Read(rnd[:])
	must(t, e)
	schema := "nvl_test_" + hex.EncodeToString(rnd[:])
	_, e = admin.ExecContext(ctx, "CREATE SCHEMA "+schema)
	must(t, e)
	t.Cleanup(func() {
		_, e := admin.ExecContext(context.Background(), "DROP SCHEMA "+schema+" CASCADE")
		if e != nil {
			t.Error(e)
		}
	})
	cfg.RuntimeParams["search_path"] = schema
	return ctx, cfg
}
func TestPostgresLifecycle(t *testing.T) {
	ctx, cfg := isolatedPostgres(t)
	db := stdlib.OpenDB(*cfg)
	defer db.Close()
	db.SetMaxOpenConns(8)
	repo := postgres.New(db)
	must(t, repo.Migrate(ctx))
	must(t, repo.Migrate(ctx))
	pub, e := storage.NewLocal(t.TempDir())
	must(t, e)
	defer pub.Close()
	priv, e := storage.NewLocal(t.TempDir())
	must(t, e)
	defer priv.Close()
	actor := media.Actor{Type: "system", ID: "test"}
	site := media.OwnerRef{Type: "website", ID: "site"}
	invoice := media.OwnerRef{Type: "invoice", ID: "invoice"}
	user := media.OwnerRef{Type: "user", ID: "user"}
	logo := media.Slot{Name: "logo", Disk: "public", Folder: "library/logos", Visibility: media.Public, Reusable: true, MaxFiles: 1, MaxBytes: 1 << 20, MIMEs: []string{"image/png"}, AutoConvert: true, Conversions: []media.Conversion{{Label: "thumb", MaxWidth: 16, MaxHeight: 16, Format: media.PNG, Quality: 90}}}
	docs := media.Slot{Name: "documents", Disk: "private", Folder: "{model_type}/{model_id}/{slot}", Visibility: media.Private, MaxFiles: 2, MaxBytes: 1 << 20, MIMEs: []string{"application/pdf"}}
	c := media.Config{Repo: repo, Auth: media.AuthorizerFunc(func(_ context.Context, a media.Actor, _ media.Action, _ media.Target) error {
		if a != actor {
			return media.ErrForbidden
		}
		return nil
	}), Owners: media.OwnerResolverFunc(func(_ context.Context, o media.OwnerRef) error {
		if o != site && o != invoice && o != user {
			return media.ErrNotFound
		}
		return nil
	}), Scanner: media.ScannerFunc(func(_ context.Context, r io.Reader) error { _, e := io.Copy(io.Discard, r); return e }), Processor: processor.Image{}, StagingDisk: "private", Disks: map[string]media.Disk{"public": {Store: pub, AllowPublic: true}, "private": {Store: priv, AllowPrivate: true, PhysicallyPrivate: true}}, Slots: map[string][]media.Slot{"website": {logo}, "invoice": {logo}, "user": {docs}}, TempDir: t.TempDir()}
	s, e := media.New(c)
	must(t, e)
	imageBytes := func() io.Reader {
		var b bytes.Buffer
		must(t, png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 48, 32))))
		return &b
	}
	out, e := s.UploadAndAttach(ctx, actor, media.UploadInput{Owner: site, Slot: "logo", Filename: "logo.png", Body: imageBytes()}, media.Placement{})
	must(t, e)
	pin, e := s.Attach(ctx, actor, media.AttachInput{Owner: invoice, Slot: "logo", AssetID: out.Asset.ID, PinRevision: true})
	must(t, e)
	// A second service and independent SQL pool must see persisted data.
	db2 := stdlib.OpenDB(*cfg)
	defer db2.Close()
	c.Repo = postgres.New(db2)
	s2, e := media.New(c)
	must(t, e)
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, e := s2.Attach(ctx, actor, media.AttachInput{Owner: invoice, Slot: "logo", AssetID: out.Asset.ID, PinRevision: true})
			errs <- e
		}()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		must(t, e)
	}
	uses, e := s2.Usages(ctx, actor, out.Asset.ID)
	must(t, e)
	if len(uses) != 2 {
		t.Fatalf("usages=%v", uses)
	}
	if e = s2.DeleteUnused(ctx, actor, out.Asset.ID); !errors.Is(e, media.ErrInUse) {
		t.Fatal(e)
	}
	// Delay the first auto-conversion until its source becomes historical.
	_, e = s2.ReplaceSource(ctx, actor, media.ReplaceInput{AssetID: out.Asset.ID, ExpectedRevision: 1, Filename: "new.png", Body: imageBytes()})
	must(t, e)
	result, e := s2.RunNext(ctx, actor)
	must(t, e)
	if !result.Found || result.Job.State != media.JobSucceeded || result.Job.Revision != 1 || result.Job.FailureCode != "" {
		t.Fatalf("job %+v", result)
	}
	jobInfo, e := s.ReadJob(ctx, actor, result.Job.ID)
	must(t, e)
	if jobInfo.State != media.JobSucceeded {
		t.Fatalf("job inspection: %+v", jobInfo)
	}
	d, e := s.OpenDownload(ctx, actor, media.DownloadRequest{Owner: invoice, Slot: "logo", AttachmentID: pin.ID, Label: "thumb"})
	must(t, e)
	d.Body.Close()
	historical, e := s.Generate(ctx, actor, out.Asset.ID, "thumb", 1)
	must(t, e)
	if historical.SourceRevision != 1 {
		t.Fatal("wrong historical variation")
	}
	d, e = s.OpenDownload(ctx, actor, media.DownloadRequest{Owner: invoice, Slot: "logo", AttachmentID: pin.ID})
	must(t, e)
	d.Body.Close()
	if d.Revision != 1 {
		t.Fatal("pin drift")
	}
	placed, e := s2.ListSlotMedia(ctx, actor, invoice, "logo")
	must(t, e)
	if len(placed) != 1 || placed[0].Asset.Revision != 1 || len(placed[0].Variations) != 1 {
		t.Fatalf("invalid pinned list: %+v", placed)
	}
	data := map[string]string{"source": "test"}
	_, e = s.UpdateMetadata(ctx, actor, out.Asset.ID, media.MetadataPatch{Metadata: &data})
	must(t, e)
	read, e := s2.ReadAsset(ctx, actor, out.Asset.ID)
	must(t, e)
	if read.Presentation.Metadata["source"] != "test" {
		t.Fatal("metadata lost")
	}
	page, e := s.Catalog(ctx, actor, "", 10)
	must(t, e)
	if len(page.Assets) != 1 {
		t.Fatalf("catalog: %+v", page)
	}
	pdf := "%PDF-1.7\npostgres integration\n"
	hash := sha256.Sum256([]byte(pdf))
	digest := hex.EncodeToString(hash[:])
	session, e := s.BeginMultipart(ctx, actor, media.BeginUpload{Owner: user, Slot: "documents", Filename: "document.pdf", Size: int64(len(pdf)), PartSize: 64 << 10, SHA256: digest, TTL: time.Hour})
	must(t, e)
	_, e = s2.PutPart(ctx, actor, session.ID, 1, digest, strings.NewReader(pdf))
	must(t, e)
	if _, e = s.CompleteMultipart(ctx, actor, session.ID, &media.Placement{Position: -1}); !errors.Is(e, media.ErrInvalid) {
		t.Fatalf("invalid completion accepted: %v", e)
	}
	status, e := s2.MultipartStatus(ctx, actor, session.ID)
	must(t, e)
	if status.State != media.UploadReceiving {
		t.Fatalf("claim not released across pools: %+v", status)
	}
	place := media.Placement{}
	u, e := s.CompleteMultipart(ctx, actor, session.ID, &place)
	must(t, e)
	u2, e := s2.CompleteMultipart(ctx, actor, session.ID, &place)
	must(t, e)
	if u.Asset.ID != u2.Asset.ID {
		t.Fatal("multipart not idempotent")
	}
	// Browser form publication through one service is visible to an
	// independent pool, including attachment metadata, order and sync.
	spool := t.TempDir()
	handler, e := httpmedia.NewAPI(httpmedia.APIOptions{Service: s, Actor: func(*http.Request) (media.Actor, error) { return actor, nil }, Mutation: func(*http.Request) error { return nil }, MaxUploadBytes: 1024, FormTempDir: spool})
	must(t, e)
	var form bytes.Buffer
	fw := multipart.NewWriter(&form)
	field, e := fw.CreateFormFile("file", "browser.pdf")
	must(t, e)
	browserBytes := "%PDF-1.7\nbrowser upload"
	_, e = io.WriteString(field, browserBytes)
	must(t, e)
	must(t, fw.WriteField("metadata", `{"channel":"browser"}`))
	must(t, fw.Close())
	request := httptest.NewRequest("POST", "/owners/user/user/slots/documents/uploads", &form)
	request.Header.Set("Content-Type", fw.FormDataContentType())
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != 201 {
		t.Fatalf("form: %d %s", response.Code, response.Body)
	}
	var browser struct {
		Asset      media.Summary
		Attachment struct{ ID media.AttachmentID }
	}
	must(t, json.Unmarshal(response.Body.Bytes(), &browser))
	rows, e := s2.ListSlotMedia(ctx, actor, user, "documents")
	must(t, e)
	if len(rows) != 2 {
		t.Fatalf("cross-pool form placement %+v", rows)
	}
	must(t, s2.Reorder(ctx, actor, user, "documents", []media.AttachmentID{browser.Attachment.ID, u.Attachment.ID}))
	rows, e = s.ListSlotMedia(ctx, actor, user, "documents")
	must(t, e)
	if rows[0].Attachment.ID != browser.Attachment.ID || rows[0].Attachment.Metadata["channel"] != "browser" {
		t.Fatalf("persisted form metadata/order %+v", rows)
	}
	d, e = s2.OpenDownload(ctx, actor, media.DownloadRequest{Owner: user, Slot: "documents", AttachmentID: browser.Attachment.ID})
	must(t, e)
	actual, e := io.ReadAll(d.Body)
	d.Body.Close()
	must(t, e)
	if string(actual) != browserBytes {
		t.Fatalf("browser bytes %q", actual)
	}
	synced, e := s.Sync(ctx, actor, user, "documents", []media.AttachInput{{AssetID: browser.Asset.ID, PinRevision: true}})
	must(t, e)
	if len(synced) != 1 || synced[0].ID != browser.Attachment.ID || synced[0].PinnedRevision != 1 {
		t.Fatalf("sync %+v", synced)
	}
	must(t, s2.DetachOwner(ctx, actor, user))
	must(t, s2.DeleteUnused(ctx, actor, browser.Asset.ID))
	must(t, s2.PurgeDeleted(ctx, actor, browser.Asset.ID))
	entries, e := os.ReadDir(spool)
	must(t, e)
	if len(entries) != 0 {
		t.Fatalf("spool leaked: %v", entries)
	}
	dedup, e := s2.Upload(ctx, actor, media.UploadInput{Owner: site, Slot: "logo", Filename: "duplicate.png", Body: imageBytes(), Deduplicate: true})
	must(t, e)
	if dedup.ID != out.Asset.ID {
		t.Fatalf("dedup across pools failed: %s vs %s", dedup.ID, out.Asset.ID)
	}
	replacement, e := s2.UploadAndReplaceSingle(ctx, actor, media.UploadInput{Owner: site, Slot: "logo", Filename: "replacement.png", Body: imageBytes()}, media.Placement{})
	must(t, e)
	if replacement.Attachment.ID == out.Attachment.ID {
		t.Fatal("replacement reused old placement")
	}
	placed, e = s.ListSlotMedia(ctx, actor, site, "logo")
	must(t, e)
	if len(placed) != 1 || placed[0].Asset.ID != replacement.Asset.ID {
		t.Fatalf("replacement not visible across pools: %+v", placed)
	}
	must(t, s.Detach(ctx, actor, invoice, "logo", pin.ID))
	must(t, s2.Detach(ctx, actor, site, "logo", replacement.Attachment.ID))
	must(t, s.DeleteUnused(ctx, actor, out.Asset.ID))
	must(t, s.PurgeDeleted(ctx, actor, out.Asset.ID))
	_, e = s2.ReadAsset(ctx, actor, out.Asset.ID)
	if !errors.Is(e, media.ErrNotFound) {
		t.Fatalf("tombstone visible: %v", e)
	}
	_, e = s.Reconcile(ctx, actor, 100)
	must(t, e)
	var count int
	must(t, db.QueryRowContext(ctx, "SELECT count(*) FROM nvl_media_assets").Scan(&count))
	if count != 4 {
		t.Fatal(count)
	}
}
func must(t *testing.T, e error) {
	t.Helper()
	if e != nil {
		t.Fatal(e)
	}
}
