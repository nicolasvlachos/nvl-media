package laravelmedia_test

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	bridge "github.com/nicolasvlachos/nvl-media/adapters/laravel"
	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/storage"
	laravel "go.laravel.com"
	"go.laravel.com/db"
	laravelpostgres "go.laravel.com/db/postgres"
	"go.laravel.com/laraveltest"
)

func postgresApp(t *testing.T, configure ...func(*media.Config)) (*laraveltest.Client, *media.Service, media.Actor, media.OwnerRef) {
	t.Helper()
	dsn := os.Getenv("NVL_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("set NVL_TEST_POSTGRES_DSN to run real Laravel PostgreSQL migration test")
	}
	work, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	pg, e := pgx.ParseConfig(dsn)
	if e != nil {
		t.Fatal(e)
	}
	admin := stdlib.OpenDB(*pg)
	var nonce [12]byte
	if _, e = rand.Read(nonce[:]); e != nil {
		t.Fatal(e)
	}
	schema := "nvl_laravel_test_" + hex.EncodeToString(nonce[:])
	if _, e = admin.ExecContext(work, "CREATE SCHEMA "+schema); e != nil {
		admin.Close()
		t.Fatal(e)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, e := admin.ExecContext(ctx, "DROP SCHEMA "+schema+" CASCADE"); e != nil {
			t.Error(e)
		}
		admin.Close()
	})
	store, e := storage.NewLocal(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { store.Close() })
	actor := media.Actor{Type: "system", ID: "test"}
	owner := media.OwnerRef{Type: "user", ID: "test"}
	cfg := laraveltest.Config()
	cfg.Database.URL = dsn
	cfg.Database.Init = []string{"SET search_path TO " + schema}
	mc := media.Config{StagingDisk: "private", Auth: media.AuthorizerFunc(func(_ context.Context, a media.Actor, _ media.Action, _ media.Target) error {
		if a != actor {
			return media.ErrForbidden
		}
		return nil
	}), Owners: media.OwnerResolverFunc(func(_ context.Context, o media.OwnerRef) error {
		if o != owner {
			return media.ErrNotFound
		}
		return nil
	}), Scanner: media.ScannerFunc(func(_ context.Context, r io.Reader) error { _, e := io.Copy(io.Discard, r); return e }), Disks: map[string]media.Disk{"private": {Store: store, AllowPrivate: true, PhysicallyPrivate: true}}, Slots: map[string][]media.Slot{"user": {{Name: "documents", Disk: "private", Folder: "{model_type}/{model_id}/{slot}", Visibility: media.Private, MaxFiles: 1, MaxBytes: 1024, MIMEs: []string{"application/pdf"}}}}}
	for _, f := range configure {
		f(&mc)
	}
	p := bridge.Configure(bridge.Options{Factory: bridge.PostgreSQL(mc), Migrations: true, WorkerActor: &actor})
	client := laraveltest.New(t, laravel.Options{Config: cfg, Drivers: []db.Driver{laravelpostgres.Driver}, Packages: []laravel.Package{p}})
	client.Command("migrate").AssertSuccessful()
	client.Command("migrate").AssertSuccessful()
	svc, e := bridge.Resolve(client.Context())
	if e != nil {
		t.Fatal(e)
	}
	return client, svc, actor, owner
}

func TestLaravelPostgresMigrationAndMedia(t *testing.T) {
	client, svc, actor, owner := postgresApp(t)
	out, e := svc.UploadAndAttach(client.Context(), actor, media.UploadInput{Owner: owner, Slot: "documents", Filename: "file.pdf", Body: strings.NewReader("%PDF-1.7\npostgres bridge")}, media.Placement{})
	if e != nil {
		t.Fatal(e)
	}
	d, e := svc.OpenDownload(client.Context(), actor, media.DownloadRequest{Owner: owner, Slot: "documents", AttachmentID: out.Attachment.ID})
	if e != nil {
		t.Fatal(e)
	}
	defer d.Body.Close()
	b, e := io.ReadAll(d.Body)
	if e != nil || string(b) != "%PDF-1.7\npostgres bridge" {
		t.Fatalf("wrong bytes: %q, %v", b, e)
	}
	client.Command("nvl:media:doctor").AssertSuccessful()
	for _, stmt := range []string{"ALTER TABLE nvl_media_objects RENAME COLUMN write_confirmed TO old_confirmed", "ALTER TABLE nvl_media_objects RENAME COLUMN old_confirmed TO write_confirmed"} {
		if _, e = db.From(client.Context()).ExecContext(client.Context(), stmt); e != nil {
			t.Fatal(e)
		}
		if strings.HasSuffix(stmt, "old_confirmed") {
			client.Command("nvl:media:doctor").AssertFailed().AssertOutputContains("repository: false")
		}
	}
	// A host with only some of the scheduling columns must fail readiness.
	for _, c := range []struct{ table, column string }{
		{"nvl_media_objects", "not_before_ns"},
		{"nvl_media_jobs", "run_at_ns"},
		{"nvl_media_upload_sessions", "lease_until_ns"},
	} {
		rename := func(from, to string) {
			t.Helper()
			if _, err := db.From(client.Context()).ExecContext(client.Context(), "ALTER TABLE "+c.table+" RENAME COLUMN "+from+" TO "+to); err != nil {
				t.Fatal(err)
			}
		}
		rename(c.column, "was_deadline")
		client.Command("nvl:media:doctor").AssertFailed().AssertOutputContains("repository: false")
		rename("was_deadline", c.column)
		client.Command("nvl:media:doctor").AssertSuccessful()
	}
	// Simulate an application started against the previous attachment schema.
	if _, e = db.From(client.Context()).ExecContext(client.Context(), "ALTER TABLE nvl_media_attachments RENAME COLUMN pin_snapshot TO previous_column"); e != nil {
		t.Fatal(e)
	}
	client.Command("nvl:media:doctor").AssertFailed().AssertOutputContains("repository: false")
}

func TestOwnerRollbackGuardsStorageAndEnlistsPlacements(t *testing.T) {
	client, svc, actor, owner := postgresApp(t)
	ctx, cancel := context.WithTimeout(client.Context(), 10*time.Second)
	defer cancel()
	abort := errors.New("host rollback")
	input := func() media.UploadInput {
		return media.UploadInput{Owner: owner, Slot: "documents", Filename: "file.pdf", Body: strings.NewReader("%PDF-1.7\ntransaction")}
	}
	err := db.Transaction(ctx, func(tx context.Context) error {
		if _, e := svc.UploadAndAttach(tx, actor, input(), media.Placement{}); !errors.Is(e, media.ErrConflict) {
			t.Errorf("direct storage mutation inside owner tx: %v", e)
		}
		return abort
	})
	if !errors.Is(err, abort) {
		t.Fatal(err)
	}
	var count int
	err = db.From(ctx).QueryRowContext(ctx, "SELECT (SELECT count(*) FROM nvl_media_assets)+(SELECT count(*) FROM nvl_media_objects)").Scan(&count)
	if err != nil || count != 0 {
		t.Errorf("rollback retained uploads: %d %v", count, err)
	}
	a, err := svc.Upload(ctx, actor, input())
	if err != nil {
		t.Fatal(err)
	}
	attach := func(tx context.Context) error {
		_, e := svc.Attach(tx, actor, media.AttachInput{Owner: owner, Slot: "documents", AssetID: a.ID, PinRevision: true})
		return e
	}
	err = db.Transaction(ctx, func(tx context.Context) error {
		if e := attach(tx); e != nil {
			return e
		}
		rows, e := svc.ListSlotMedia(tx, actor, owner, "documents")
		if e != nil || len(rows) != 1 || rows[0].Asset.ID != a.ID {
			t.Fatalf("missing tx placement %+v %v", rows, e)
		}
		return abort
	})
	if !errors.Is(err, abort) {
		t.Fatal(err)
	}
	rows, err := svc.ListSlot(ctx, actor, owner, "documents")
	if err != nil || len(rows) != 0 {
		t.Fatalf("leaked attachment %+v %v", rows, err)
	}
	if err = db.Transaction(ctx, attach); err != nil {
		t.Fatal(err)
	}
	// A failed Sync first detaches the existing row. The host can catch the
	// failure and still commit. The savepoint must restore the attachment.
	err = db.Transaction(ctx, func(tx context.Context) error {
		_, e := svc.Sync(tx, actor, owner, "documents", []media.AttachInput{{AssetID: media.AssetID("00000000-0000-4000-8000-000000000001")}})
		if !errors.Is(e, media.ErrNotFound) {
			return errors.New("expected missing asset")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	err = db.Transaction(ctx, func(tx context.Context) error {
		if e := svc.DetachOwner(tx, actor, owner); e != nil {
			return e
		}
		return abort
	})
	if !errors.Is(err, abort) {
		t.Fatal(err)
	}
	rows, err = svc.ListSlot(ctx, actor, owner, "documents")
	if err != nil || len(rows) != 1 || rows[0].AssetID != a.ID {
		t.Fatalf("rollback lost placement %+v %v", rows, err)
	}
	if err = db.Transaction(ctx, func(tx context.Context) error { return svc.DetachOwner(tx, actor, owner) }); err != nil {
		t.Fatal(err)
	}
	rows, err = svc.ListSlot(ctx, actor, owner, "documents")
	if err != nil || len(rows) != 0 {
		t.Fatal("detach did not commit")
	}
}

func TestLaravelOutboxRollbackCommitAndReplay(t *testing.T) {
	client, svc, actor, owner := postgresApp(t)
	ctx, cancel := context.WithTimeout(client.Context(), 10*time.Second)
	defer cancel()
	const body = "%PDF-1.7\ntransactional"
	sum := sha256.Sum256([]byte(body))
	hash := hex.EncodeToString(sum[:])
	session, err := svc.BeginMultipart(ctx, actor, media.BeginUpload{Owner: owner, Slot: "documents", Filename: "file.pdf", Size: int64(len(body)), PartSize: 65536, SHA256: hash, TTL: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = svc.PutPart(ctx, actor, session.ID, 1, hash, strings.NewReader(body)); err != nil {
		t.Fatal(err)
	}
	if _, err = db.From(ctx).ExecContext(ctx, "CREATE TABLE owner_changes (id integer primary key)"); err != nil {
		t.Fatal(err)
	}
	var job media.JobID
	queue := func(tx context.Context) error {
		if _, e := db.From(tx).ExecContext(tx, "INSERT INTO owner_changes VALUES (1)"); e != nil {
			return e
		}
		var e error
		job, e = svc.QueueMultipartCompletion(tx, actor, session.ID, media.Placement{PinRevision: true})
		return e
	}
	check := func(host, jobs, assets int) {
		t.Helper()
		var h, j, a int
		if e := db.From(ctx).QueryRowContext(ctx, "SELECT (SELECT count(*) FROM owner_changes),(SELECT count(*) FROM nvl_media_jobs),(SELECT count(*) FROM nvl_media_assets)").Scan(&h, &j, &a); e != nil {
			t.Fatal(e)
		}
		if h != host || j != jobs || a != assets {
			t.Fatalf("edits=%d jobs=%d assets=%d", h, j, a)
		}
	}
	abort := errors.New("host rollback")
	err = db.Transaction(ctx, func(tx context.Context) error {
		if e := queue(tx); e != nil {
			return e
		}
		check(0, 0, 0)
		return abort
	})
	if !errors.Is(err, abort) {
		t.Fatal(err)
	}
	check(0, 0, 0)
	if e := db.Transaction(ctx, queue); e != nil {
		t.Fatal(e)
	}
	check(1, 1, 0)
	err = db.Transaction(ctx, func(tx context.Context) error {
		same, e := svc.QueueMultipartCompletion(tx, actor, session.ID, media.Placement{PinRevision: true})
		if same != job {
			t.Errorf("replayed job = %s want %s", same, job)
		}
		return e
	})
	if err != nil {
		t.Fatal(err)
	}
	client.Command("nvl:media:drain").AssertSuccessful().AssertOutputContains("succeeded=1")
	check(1, 1, 1)
	client.Command("nvl:media:drain").AssertSuccessful().AssertOutputContains("succeeded=0")
	rows, e := svc.ListSlotMedia(ctx, actor, owner, "documents")
	if e != nil || len(rows) != 1 || rows[0].Attachment.PinnedRevision != 1 {
		t.Fatalf("outbox placement %+v %v", rows, e)
	}
}
