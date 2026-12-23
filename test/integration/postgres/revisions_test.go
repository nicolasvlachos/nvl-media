package integration_test

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/database/postgres"
	"github.com/nicolasvlachos/nvl-media/media/storage"
)

type queryCount struct{ n atomic.Int32 }

func (q *queryCount) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(d.SQL)), "SELECT") || strings.HasPrefix(strings.ToUpper(strings.TrimSpace(d.SQL)), "WITH") {
		q.n.Add(1)
	}
	return ctx
}
func (q *queryCount) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestPostgresBatchedSlotAndPinSnapshots(t *testing.T) {
	ctx, cfg := isolatedPostgres(t)
	q := &queryCount{}
	cfg.Tracer = q
	db := stdlib.OpenDB(*cfg)
	defer db.Close()
	repo := postgres.New(db)
	must(t, repo.Migrate(ctx))
	deny := media.AssetID("")
	actor := media.Actor{Type: "user", ID: "test"}
	owner := media.OwnerRef{Type: "user", ID: "test"}
	store, e := storage.NewLocal(t.TempDir())
	must(t, e)
	defer store.Close()
	c := media.Config{Repo: repo, Auth: media.AuthorizerFunc(func(_ context.Context, a media.Actor, op media.Action, target media.Target) error {
		if a != actor || op == media.ViewAction && target.Attachment != nil && target.Attachment.AssetID == deny {
			return media.ErrForbidden
		}
		return nil
	}), Owners: media.OwnerResolverFunc(func(_ context.Context, o media.OwnerRef) error {
		if o != owner {
			return media.ErrNotFound
		}
		return nil
	}), Scanner: media.ScannerFunc(func(_ context.Context, r io.Reader) error { _, e := io.Copy(io.Discard, r); return e }),
		Disks: map[string]media.Disk{"private": {Store: store, AllowPrivate: true, PhysicallyPrivate: true}},
		Slots: map[string][]media.Slot{"user": {{Name: "docs", Disk: "private", Visibility: media.Private, MaxFiles: 20, MaxBytes: 256, MIMEs: []string{"application/pdf"}}}}}
	s, e := media.New(c)
	must(t, e)
	var ids []media.AssetID
	for i := 0; i < 20; i++ {
		a, e := s.Upload(ctx, actor, media.UploadInput{Owner: owner, Slot: "docs", Filename: "file.pdf", Body: strings.NewReader("%PDF-1.7 old")})
		must(t, e)
		name := "approved.pdf"
		_, e = s.UpdateMetadata(ctx, actor, a.ID, media.MetadataPatch{Filename: &name})
		must(t, e)
		_, e = s.Attach(ctx, actor, media.AttachInput{Owner: owner, Slot: "docs", AssetID: a.ID, Position: i, PinRevision: i < 10})
		must(t, e)
		name = "edited.pdf"
		_, e = s.UpdateMetadata(ctx, actor, a.ID, media.MetadataPatch{Filename: &name})
		must(t, e)
		ids = append(ids, a.ID)
	}
	check := func() {
		t.Helper()
		q.n.Store(0)
		placements, e := s.ListSlot(ctx, actor, owner, "docs")
		must(t, e)
		if count := q.n.Load(); count < 1 || count > 2 || len(placements) != 20 {
			t.Errorf("ListSlot: %d SELECTs for %d documents", count, len(placements))
		}
		q.n.Store(0)
		rows, e := s.ListSlotMedia(ctx, actor, owner, "docs")
		must(t, e)
		if count := q.n.Load(); count < 1 || count > 4 {
			t.Errorf("expected bounded batch, got %d SELECTs", count)
		} else {
			t.Logf("%d SELECTs for %d documents", count, len(rows))
		}
		if len(rows) != 20 {
			t.Fatal(len(rows))
		}
		for i, r := range rows {
			want := "edited.pdf"
			if i < 10 {
				want = "approved.pdf"
			}
			if r.Asset.ID != ids[i] || r.Asset.Revision != 1 || r.Asset.Filename != want || r.Attachment.Position != i {
				t.Errorf("slot item %d: %+v", i, r)
				break
			}
		}
	}
	check()
	for _, id := range ids[:10] {
		_, e := s.ReplaceSource(ctx, actor, media.ReplaceInput{AssetID: id, ExpectedRevision: 1, Filename: "new.pdf", Body: strings.NewReader("%PDF-1.7 new")})
		must(t, e)
	}
	check()
	deny = ids[18]
	if rows, err := s.ListSlot(ctx, actor, owner, "docs"); !errors.Is(err, media.ErrForbidden) || len(rows) != 0 {
		t.Fatalf("ListSlot did not enforce placement policy: %d rows, %v", len(rows), err)
	}
	if rows, err := s.ListSlotMedia(ctx, actor, owner, "docs"); !errors.Is(err, media.ErrForbidden) || len(rows) != 0 {
		t.Fatalf("ListSlotMedia did not enforce placement policy: %d rows, %v", len(rows), err)
	}
}

func TestUpgradeExistingPins(t *testing.T) {
	ctx, cfg := isolatedPostgres(t)
	db := stdlib.OpenDB(*cfg)
	defer db.Close()
	_, e := db.ExecContext(ctx, postgres.Schema)
	must(t, e)
	// Simulate two existing v0.2 placements, one historical and one still current.
	_, e = db.ExecContext(ctx, `
 INSERT INTO nvl_media_assets(id,disk,object_key,filename,mime,size_bytes,sha256,visibility,reusable,origin_type,origin_id,origin_slot,uploader_type,uploader_id,revision,created_at,updated_at)
 VALUES ('00000000-0000-4000-8000-000000000001','pub','old','edited.png','image/png',1,repeat('0',64),'public',true,'site','1','logo','user','1',2,now(),now());
 INSERT INTO nvl_media_revisions SELECT id,n,jsonb_build_object('Filename','original.png','Presentation','{}'::jsonb,'UpdatedAt',updated_at) FROM nvl_media_assets CROSS JOIN generate_series(1,2) n;
 INSERT INTO nvl_media_attachments(id,asset_id,owner_type,owner_id,slot,collection,position,pinned_revision)
 SELECT gen_random_uuid(),asset_id,'invoice',revision::text,'logo','logo',0,revision FROM nvl_media_revisions;`)
	must(t, e)
	repo := postgres.New(db)
	must(t, repo.Migrate(ctx))
	_, e = db.ExecContext(ctx, "UPDATE nvl_media_assets SET filename='later.png'")
	must(t, e)
	must(t, repo.Migrate(ctx))
	var old, current string
	e = db.QueryRowContext(ctx, `SELECT min(pin_snapshot->>'filename') FILTER (WHERE pinned_revision=1),min(pin_snapshot->>'filename') FILTER (WHERE pinned_revision=2) FROM nvl_media_attachments`).Scan(&old, &current)
	must(t, e)
	if old != "original.png" || current != "edited.png" {
		t.Fatalf("upgrade changed pins %s, %s", old, current)
	}
}

func TestJournalUpgradeAndConversionQueue(t *testing.T) {
	ctx, cfg := isolatedPostgres(t)
	db := stdlib.OpenDB(*cfg)
	defer db.Close()
	_, err := db.ExecContext(ctx, postgres.Schema+postgres.UpgradePins)
	must(t, err)
	_, err = db.ExecContext(ctx, "INSERT INTO nvl_media_objects SELECT 'disk',state,state,now(),now(),0 FROM unnest(ARRAY['staging','protected','live','garbage','removed']) AS state")
	must(t, err)
	repo := postgres.New(db)
	must(t, repo.Migrate(ctx))
	must(t, repo.Migrate(ctx))
	must(t, repo.Update(ctx, func(tx media.WriteTx) error {
		for _, k := range []string{"staging", "live", "protected", "garbage", "removed"} {
			o, e := tx.Object("disk", k)
			if e != nil {
				return e
			}
			if (k == "live") != o.WriteConfirmed {
				t.Errorf("unexpected confirmation for %s", k)
			}
		}
		due, e := tx.DueObjects(time.Now().Add(time.Hour), 10)
		if e != nil {
			return e
		}
		if len(due) != 0 {
			t.Error("legacy keys included in sweep")
		}
		job := media.Job{ID: "00000000-0000-4000-8000-000000000001", AssetID: "00000000-0000-4000-8000-000000000002", Kind: media.GenerateJob, Revision: 12, Label: "thumb", State: media.JobPending, RunAt: time.Now(), LeaseUntil: time.Now()}
		if e = tx.InsertJob(job); e != nil {
			return e
		}
		for _, state := range []media.JobState{media.JobPending, media.JobRunning, media.JobSucceeded, media.JobFailed} {
			job.State = state
			if e = tx.SaveJob(job); e != nil {
				return e
			}
			active, e := tx.HasPendingConversion(job.AssetID, job.Revision, job.Label)
			if e != nil {
				return e
			}
			if active != (state == media.JobPending || state == media.JobRunning) {
				t.Errorf("wrong queue state for %s", state)
			}
			if wrong, e := tx.HasPendingConversion(job.AssetID, 1, job.Label); e != nil || wrong {
				t.Errorf("matched another revision %v", e)
			}
		}
		// One job can make several thumbnails.
		job.State, job.Label = media.JobPending, "small,thumb,wide"
		if e = tx.SaveJob(job); e != nil {
			return e
		}
		for label, want := range map[string]bool{"small": true, "thumb": true, "wide": true, "thum": false, "small,thumb": false, "": false} {
			if active, e := tx.HasPendingConversion(job.AssetID, job.Revision, label); e != nil || active != want {
				t.Errorf("label %q: %v %v", label, active, e)
			}
		}
		return nil
	}))
}
