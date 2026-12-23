package integration_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/database/postgres"
)

// Use a non-UTC driver even on UTC CI runners. The JSON fixtures deliberately
// carry a different offset as they can predate the reader's deployment.
func TestUTCPostgres(t *testing.T) {
	ctx, cfg := isolatedPostgres(t)
	db := stdlib.OpenDB(*cfg, stdlib.OptionAfterConnect(func(_ context.Context, conn *pgx.Conn) error {
		conn.TypeMap().RegisterType(&pgtype.Type{Name: "timestamptz", OID: pgtype.TimestamptzOID, Codec: &pgtype.TimestamptzCodec{ScanLocation: time.FixedZone("reader", -7*3600)}})
		return nil
	}))
	defer db.Close()
	repo := postgres.New(db)
	must(t, repo.Migrate(ctx))
	at := time.Date(2026, 1, 1, 0, 1, 2, 123456000, time.FixedZone("writer", 19800))
	due := at.Add(789 * time.Nanosecond)
	a := media.Asset{ID: media.AssetID(recordID(1)), Disk: "pub", Key: "cover", Filename: "cover.png", MIME: "image/png", Size: 99, SHA256: strings.Repeat("a", 64), Visibility: media.Public, Revision: 1, CreatedAt: at, UpdatedAt: at}
	pin := media.Attachment{ID: media.AttachmentID(recordID(2)), AssetID: a.ID, Owner: media.OwnerRef{Type: "team", ID: "one"}, Slot: "covers", Collection: "covers", PinnedRevision: 1, Pin: &media.PinSnapshot{Filename: a.Filename, UpdatedAt: at}}
	job := media.Job{ID: media.JobID(recordID(3)), State: media.JobRunning, RunAt: due, LeaseUntil: due}
	upload := media.UploadSession{ID: media.UploadID(recordID(4)), State: media.UploadCompleting, ExpiresAt: due, LeaseUntil: due}
	obj := media.ObjectRecord{Disk: "priv", Key: "pending", State: media.ObjectStaging, CreatedAt: at, NotBefore: due}
	must(t, repo.Update(ctx, func(tx media.WriteTx) error {
		if err := tx.InsertAsset(a); err != nil {
			return err
		}
		if err := tx.InsertRevision(a); err != nil {
			return err
		}
		if err := tx.InsertAttachment(pin); err != nil {
			return err
		}
		if err := tx.InsertJob(job); err != nil {
			return err
		}
		if err := tx.InsertUploadSession(upload); err != nil {
			return err
		}
		return tx.InsertObject(obj)
	}))
	check := func(name string, got, want time.Time) {
		t.Helper()
		if got.Location() != time.UTC || !got.Equal(want) {
			t.Errorf("%s = %v, want %v", name, got, want.UTC())
		}
	}
	must(t, repo.Read(ctx, func(tx media.ReadTx) error {
		asset, err := tx.Asset(a.ID)
		if err != nil {
			return err
		}
		check("asset created", asset.CreatedAt, at)
		check("asset updated", asset.UpdatedAt, at)
		rev, err := tx.Revision(a.ID, 1)
		if err != nil {
			return err
		}
		check("revision created", rev.CreatedAt, at)
		check("revision updated", rev.UpdatedAt, at)
		u, err := tx.Attachment(pin.ID)
		if err != nil {
			return err
		}
		check("pin", u.Pin.UpdatedAt, at)
		j, err := tx.Job(job.ID)
		if err != nil {
			return err
		}
		check("job", j.RunAt, due)
		check("job lease", j.LeaseUntil, due)
		v, err := tx.UploadSession(upload.ID)
		if err != nil {
			return err
		}
		check("expiry", v.ExpiresAt, due)
		check("upload lease", v.LeaseUntil, due)
		o, err := tx.Object(obj.Disk, obj.Key)
		if err != nil {
			return err
		}
		check("object", o.CreatedAt, at)
		check("journal deadline", o.NotBefore, due)
		return nil
	}))
}
