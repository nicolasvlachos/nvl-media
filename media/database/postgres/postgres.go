// Package postgres implements a database/sql PostgreSQL repository.
// The host supplies a registered PostgreSQL driver and *sql.DB.
package postgres

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
)

//go:embed migrations/0001_tables.sql
var Schema string

//go:embed migrations/0002_pin_snapshots.sql
var UpgradePins string

//go:embed migrations/0003_confirmed_writes.sql
var UpgradeConfirmedWrites string

//go:embed migrations/0004_deadlines.sql
var UpgradeDeadlines string

//go:embed migrations/0005_journal_precision.sql
var UpgradeJournalPrecision string

//go:embed migrations/0007_placeholders.sql
var UpgradePlaceholders string

type Repository struct {
	db      *sql.DB
	writers chan struct{}
}

var _ media.EventTransactions = (*Repository)(nil)

func New(db *sql.DB) *Repository { return &Repository{db: db} }

// NewWithWriterLimit bounds standalone mutations waiting for the database
// lock per repository. Waiting callers hold no SQL connection. Enlisted owner
// transactions retain the original database lock and never enter this queue.
func NewWithWriterLimit(db *sql.DB, limit int) (*Repository, error) {
	if db == nil || limit < 1 || limit > 1024 {
		return nil, media.ErrInvalid
	}
	return &Repository{db: db, writers: make(chan struct{}, limit)}, nil
}

// Migrate installs the baseline and applies idempotent upgrades. It does not upgrade the unshipped
// v0.1 prototype. Hosts must choose one migration owner.
func (r *Repository) Migrate(ctx context.Context) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, m := range Migrations() {
		if err = m.Apply(ctx, tx); err != nil {
			return err
		}
	}
	return tx.Commit()
}
func (r *Repository) Read(ctx context.Context, fn func(media.ReadTx) error) error {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = fn(&query{tx, ctx}); err != nil {
		return err
	}
	return tx.Commit()
}

// Update serializes mutation callbacks across application instances using a
// transaction-scoped lock. Never perform storage I/O or call media recursively
// inside callbacks. Storage stages, publish and cleanup have separate phases.
func (r *Repository) Update(ctx context.Context, fn func(media.WriteTx) error) error {
	return r.UpdateWithEvents(ctx, func(_ context.Context, tx media.WriteTx) error { return fn(tx) })
}

// UpdateWithEvents is Update with the transaction available from TxFrom.
func (r *Repository) UpdateWithEvents(ctx context.Context, fn func(context.Context, media.WriteTx) error) error {
	return r.Admit(ctx, func() error {
		tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		if err != nil {
			return err
		}
		defer tx.Rollback()
		inside := context.WithValue(ctx, txKey{}, Transaction(tx))
		if err = inReadCommitted(ctx, tx, func(w media.WriteTx) error { return fn(inside, w) }); err != nil {
			return err
		}
		return tx.Commit()
	})
}

// Admit runs fn once the writer limit allows it. A framework adapter that
// begins its own transaction must do so inside fn.
func (r *Repository) Admit(ctx context.Context, fn func() error) error {
	if r.writers != nil {
		select {
		case r.writers <- struct{}{}:
			defer func() { <-r.writers }()
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return fn()
}

type txKey struct{}

// TxFrom returns the transaction of a media.Config.BeforeCommit hook. Rows
// written through it are committed or undone with the media change. It is for
// this repository only: with Laravel Go, use db.From.
func TxFrom(ctx context.Context) (Transaction, bool) {
	tx, ok := ctx.Value(txKey{}).(Transaction)
	return tx, ok
}

// Transaction is the database/sql surface of an existing PostgreSQL transaction.
// Do not pass an autocommit pool. The caller owns commit and rollback.
type Transaction interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// InTransaction serializes an enlisted callback with all standalone mutations.
// The host must use READ COMMITTED and roll back its transaction or savepoint
// on any error. Taking the lock cannot refresh an older transaction snapshot.
func InTransaction(ctx context.Context, tx Transaction, fn func(media.WriteTx) error) error {
	var isolation string
	if err := tx.QueryRowContext(ctx, "SHOW transaction_isolation").Scan(&isolation); err != nil {
		return err
	}
	if isolation != "read committed" {
		return fmt.Errorf("%w: enlisted media operations require READ COMMITTED", media.ErrConflict)
	}
	return inReadCommitted(ctx, tx, fn)
}

func inReadCommitted(ctx context.Context, tx Transaction, fn func(media.WriteTx) error) error {
	if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(1558467212, 1)"); err != nil {
		return err
	}
	return fn(&query{tx, ctx})
}

type query struct {
	tx  Transaction
	ctx context.Context
}
type scanner interface{ Scan(...any) error }

const assetColumns = "id::text,disk,object_key,filename,mime,size_bytes,sha256,visibility,reusable,origin_type,origin_id,origin_slot,uploader_type,uploader_id,revision,created_at,updated_at,presentation,definitions,deleted"

// Drivers may scan timestamptz in the process zone. Older revision and
// worker snapshots may also contain offsets. Preserve the instant on read.
func assetUTC(a *media.Asset) {
	a.CreatedAt = a.CreatedAt.UTC()
	a.UpdatedAt = a.UpdatedAt.UTC()
}

func scanAsset(row scanner) (media.Asset, error) {
	var a media.Asset
	var visibility string
	var p, d []byte
	err := row.Scan(&a.ID, &a.Disk, &a.Key, &a.Filename, &a.MIME, &a.Size, &a.SHA256, &visibility, &a.Reusable, &a.Origin.Type, &a.Origin.ID, &a.OriginSlot, &a.Uploader.Type, &a.Uploader.ID, &a.Revision, &a.CreatedAt, &a.UpdatedAt, &p, &d, &a.Deleted)
	if errors.Is(err, sql.ErrNoRows) {
		return a, media.ErrNotFound
	}
	if err != nil {
		return a, err
	}
	assetUTC(&a)
	a.Visibility = media.Visibility(visibility)
	if err = json.Unmarshal(p, &a.Presentation); err != nil {
		return a, err
	}
	err = json.Unmarshal(d, &a.Definitions)
	return a, err
}
func (q *query) Asset(id media.AssetID) (media.Asset, error) {
	if !id.Valid() {
		return media.Asset{}, media.ErrNotFound
	}
	return scanAsset(q.tx.QueryRowContext(q.ctx, "SELECT "+assetColumns+" FROM nvl_media_assets WHERE id=$1", id))
}
func (q *query) assets(stmt string, args ...any) ([]media.Asset, error) {
	rows, err := q.tx.QueryContext(q.ctx, stmt, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []media.Asset
	for rows.Next() {
		a, err := scanAsset(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}
func (q *query) Catalog(after media.AssetID, n int) ([]media.Asset, error) {
	if after == "" {
		after = "00000000-0000-0000-0000-000000000000"
	}
	if !after.Valid() {
		return nil, media.ErrInvalid
	}
	return q.assets("SELECT "+assetColumns+" FROM nvl_media_assets WHERE id>$1 AND NOT deleted AND reusable AND visibility='public' ORDER BY id LIMIT $2", after, n)
}
func (q *query) DigestCandidates(d, h string, n int) ([]media.Asset, error) {
	return q.assets("SELECT "+assetColumns+" FROM nvl_media_assets WHERE disk=$1 AND sha256=$2 AND NOT deleted AND reusable AND visibility='public' ORDER BY id LIMIT $3", d, h, n)
}
func jsonText(v any) (string, error) { b, e := json.Marshal(v); return string(b), e }
func decodeRow[T any](row scanner) (T, error) {
	var v T
	var b []byte
	err := row.Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return v, media.ErrNotFound
	}
	if err != nil {
		return v, err
	}
	if err = json.Unmarshal(b, &v); err != nil {
		return v, err
	}
	switch r := any(&v).(type) {
	case *media.Asset:
		assetUTC(r)
	case *media.Job:
		r.RunAt = r.RunAt.UTC()
		r.LeaseUntil = r.LeaseUntil.UTC()
	case *media.UploadSession:
		r.ExpiresAt = r.ExpiresAt.UTC()
		r.LeaseUntil = r.LeaseUntil.UTC()
	}
	return v, nil
}
func decodeRows[T any](rows *sql.Rows) ([]T, error) {
	defer rows.Close()
	var out []T
	for rows.Next() {
		v, e := decodeRow[T](rows)
		if e != nil {
			return nil, e
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
func (q *query) Revision(id media.AssetID, rev media.Revision) (media.Asset, error) {
	return decodeRow[media.Asset](q.tx.QueryRowContext(q.ctx, "SELECT snapshot FROM nvl_media_revisions WHERE asset_id=$1 AND revision=$2", id, rev))
}
func (q *query) Revisions(id media.AssetID) ([]media.Asset, error) {
	rows, e := q.tx.QueryContext(q.ctx, "SELECT snapshot FROM nvl_media_revisions WHERE asset_id=$1 ORDER BY revision", id)
	if e != nil {
		return nil, e
	}
	return decodeRows[media.Asset](rows)
}
func (q *query) InsertRevision(a media.Asset) error {
	body, e := jsonText(a)
	if e != nil {
		return e
	}
	_, e = q.tx.ExecContext(q.ctx, "INSERT INTO nvl_media_revisions(asset_id,revision,snapshot) VALUES($1,$2,$3::jsonb)", a.ID, a.Revision, body)
	return e
}
func assetValues(a media.Asset) ([]any, error) {
	p, e := jsonText(a.Presentation)
	if e != nil {
		return nil, e
	}
	d, e := jsonText(a.Definitions)
	if e != nil {
		return nil, e
	}
	return []any{a.ID, a.Disk, a.Key, a.Filename, a.MIME, a.Size, a.SHA256, string(a.Visibility), a.Reusable, a.Origin.Type, a.Origin.ID, a.OriginSlot, a.Uploader.Type, a.Uploader.ID, a.Revision, a.CreatedAt, a.UpdatedAt, p, d, a.Deleted}, nil
}
func (q *query) InsertAsset(a media.Asset) error {
	args, e := assetValues(a)
	if e != nil {
		return e
	}
	_, e = q.tx.ExecContext(q.ctx, `INSERT INTO nvl_media_assets(id,disk,object_key,filename,mime,size_bytes,sha256,visibility,reusable,origin_type,origin_id,origin_slot,uploader_type,uploader_id,revision,created_at,updated_at,presentation,definitions,deleted)
	VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18::jsonb,$19::jsonb,$20)`, args...)
	return e
}
func (q *query) SaveAsset(a media.Asset) error {
	args, e := assetValues(a)
	if e != nil {
		return e
	}
	return affected(q.tx.ExecContext(q.ctx, `UPDATE nvl_media_assets SET disk=$2,object_key=$3,filename=$4,mime=$5,size_bytes=$6,sha256=$7,visibility=$8,reusable=$9,origin_type=$10,origin_id=$11,origin_slot=$12,uploader_type=$13,uploader_id=$14,revision=$15,created_at=$16,updated_at=$17,presentation=$18::jsonb,definitions=$19::jsonb,deleted=$20 WHERE id=$1`, args...))
}
func (q *query) Tombstone(id media.AssetID) error {
	return affected(q.tx.ExecContext(q.ctx, "UPDATE nvl_media_assets SET deleted=true,updated_at=now() WHERE id=$1", id))
}

const associationColumns = "id::text,asset_id::text,owner_type,owner_id,slot,collection,locale,position,coalesce(pinned_revision,0),metadata,pin_snapshot"

func scanAttachment(row scanner) (media.Attachment, error) {
	var a media.Attachment
	var m, snapshot []byte
	err := row.Scan(&a.ID, &a.AssetID, &a.Owner.Type, &a.Owner.ID, &a.Slot, &a.Collection, &a.Locale, &a.Position, &a.PinnedRevision, &m, &snapshot)
	if errors.Is(err, sql.ErrNoRows) {
		return a, media.ErrNotFound
	}
	if err != nil {
		return a, err
	}
	if snapshot != nil {
		if err = json.Unmarshal(snapshot, &a.Pin); err != nil {
			return a, err
		}
	}
	if a.Pin != nil {
		a.Pin.UpdatedAt = a.Pin.UpdatedAt.UTC()
	}
	err = json.Unmarshal(m, &a.Metadata)
	return a, err
}
func (q *query) Attachment(id media.AttachmentID) (media.Attachment, error) {
	return scanAttachment(q.tx.QueryRowContext(q.ctx, "SELECT "+associationColumns+" FROM nvl_media_attachments WHERE id=$1", id))
}
func (q *query) attachments(stmt string, args ...any) ([]media.Attachment, error) {
	rows, e := q.tx.QueryContext(q.ctx, stmt, args...)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	var out []media.Attachment
	for rows.Next() {
		a, e := scanAttachment(rows)
		if e != nil {
			return nil, e
		}
		out = append(out, a)
	}
	return out, rows.Err()
}
func (q *query) Usages(id media.AssetID) ([]media.Attachment, error) {
	return q.attachments("SELECT "+associationColumns+" FROM nvl_media_attachments WHERE asset_id=$1 ORDER BY id", id)
}
func (q *query) OwnerAttachments(o media.OwnerRef) ([]media.Attachment, error) {
	return q.attachments("SELECT "+associationColumns+" FROM nvl_media_attachments WHERE owner_type=$1 AND owner_id=$2 ORDER BY slot,position,id", o.Type, o.ID)
}
func (q *query) Slot(o media.OwnerRef, n string) ([]media.Attachment, error) {
	return q.attachments("SELECT "+associationColumns+" FROM nvl_media_attachments WHERE owner_type=$1 AND owner_id=$2 AND slot=$3 ORDER BY position,id", o.Type, o.ID, n)
}
func attachmentValues(a media.Attachment) ([]any, error) {
	m, e := jsonText(a.Metadata)
	if e != nil {
		return nil, e
	}
	var snapshot any
	if a.Pin != nil {
		snapshot, e = jsonText(a.Pin)
		if e != nil {
			return nil, e
		}
	}
	return []any{a.ID, a.AssetID, a.Owner.Type, a.Owner.ID, a.Slot, a.Collection, a.Locale, a.Position, a.PinnedRevision, m, snapshot}, nil
}
func (q *query) InsertAttachment(a media.Attachment) error {
	args, e := attachmentValues(a)
	if e != nil {
		return e
	}
	_, e = q.tx.ExecContext(q.ctx, "INSERT INTO nvl_media_attachments(id,asset_id,owner_type,owner_id,slot,collection,locale,position,pinned_revision,metadata,pin_snapshot) VALUES($1,$2,$3,$4,$5,$6,$7,$8,nullif($9::bigint,0),$10::jsonb,$11::jsonb)", args...)
	return e
}
func (q *query) SaveAttachment(a media.Attachment) error {
	args, e := attachmentValues(a)
	if e != nil {
		return e
	}
	return affected(q.tx.ExecContext(q.ctx, "UPDATE nvl_media_attachments SET asset_id=$2,owner_type=$3,owner_id=$4,slot=$5,collection=$6,locale=$7,position=$8,pinned_revision=nullif($9::bigint,0),metadata=$10::jsonb,pin_snapshot=$11::jsonb WHERE id=$1", args...))
}
func (q *query) DeleteAttachment(id media.AttachmentID) error {
	return affected(q.tx.ExecContext(q.ctx, "DELETE FROM nvl_media_attachments WHERE id=$1", id))
}
func (q *query) Variations(id media.AssetID) ([]media.Variation, error) {
	return q.variations("asset_id=$1", id)
}
func (q *query) variations(where string, args ...any) ([]media.Variation, error) {
	rows, e := q.tx.QueryContext(q.ctx, "SELECT asset_id::text,label,object_key,mime,source_revision,size_bytes,width,height,placeholder FROM nvl_media_variations WHERE "+where+" ORDER BY label,source_revision", args...)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	var out []media.Variation
	for rows.Next() {
		var v media.Variation
		if e = rows.Scan(&v.AssetID, &v.Label, &v.Key, &v.MIME, &v.SourceRevision, &v.Size, &v.Width, &v.Height, &v.Placeholder); e != nil {
			return nil, e
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
func (q *query) InsertVariation(v media.Variation) error {
	_, e := q.tx.ExecContext(q.ctx, "INSERT INTO nvl_media_variations(asset_id,label,source_revision,object_key,mime,size_bytes,width,height,placeholder) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)", v.AssetID, v.Label, v.SourceRevision, v.Key, v.MIME, v.Size, v.Width, v.Height, v.Placeholder)
	return e
}

const objectColumns = "disk,object_key,state,created_at,not_before,not_before_ns,attempts,write_confirmed,expected_sha256"

func scanObject(row scanner) (media.ObjectRecord, error) {
	var v media.ObjectRecord
	var ns int
	err := row.Scan(&v.Disk, &v.Key, &v.State, &v.CreatedAt, &v.NotBefore, &ns, &v.Attempts, &v.WriteConfirmed, &v.ExpectedSHA256)
	v.CreatedAt = v.CreatedAt.UTC()
	v.NotBefore = v.NotBefore.UTC().Add(time.Duration(ns))
	if errors.Is(err, sql.ErrNoRows) {
		err = media.ErrNotFound
	}
	return v, err
}
func (q *query) Object(d, k string) (media.ObjectRecord, error) {
	return scanObject(q.tx.QueryRowContext(q.ctx, "SELECT "+objectColumns+" FROM nvl_media_objects WHERE disk=$1 AND object_key=$2", d, k))
}
func (q *query) DueObjects(t time.Time, n int) ([]media.ObjectRecord, error) {
	ts, ns := splitDeadline(t)
	rows, e := q.tx.QueryContext(q.ctx, "SELECT "+objectColumns+" FROM nvl_media_objects WHERE write_confirmed AND state IN ('staging','garbage','removed') AND (not_before,not_before_ns)<=($1,$2) ORDER BY not_before,not_before_ns,object_key,disk LIMIT $3", ts, ns, n)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	var out []media.ObjectRecord
	for rows.Next() {
		v, e := scanObject(rows)
		if e != nil {
			return nil, e
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
func (q *query) InsertObject(v media.ObjectRecord) error {
	ts, ns := splitDeadline(v.NotBefore)
	_, e := q.tx.ExecContext(q.ctx, "INSERT INTO nvl_media_objects(disk,object_key,state,created_at,not_before,not_before_ns,attempts,write_confirmed,expected_sha256) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)", v.Disk, v.Key, v.State, v.CreatedAt, ts, ns, v.Attempts, v.WriteConfirmed, v.ExpectedSHA256)
	return e
}
func (q *query) SaveObject(v media.ObjectRecord) error {
	ts, ns := splitDeadline(v.NotBefore)
	return affected(q.tx.ExecContext(q.ctx, "UPDATE nvl_media_objects SET state=$3,created_at=$4,not_before=$5,not_before_ns=$6,attempts=$7,write_confirmed=$8,expected_sha256=$9 WHERE disk=$1 AND object_key=$2", v.Disk, v.Key, v.State, v.CreatedAt, ts, ns, v.Attempts, v.WriteConfirmed, v.ExpectedSHA256))
}
func (q *query) Job(id media.JobID) (media.Job, error) {
	return decodeRow[media.Job](q.tx.QueryRowContext(q.ctx, "SELECT payload FROM nvl_media_jobs WHERE id=$1", id))
}

// A deadline is a UTC microsecond plus a 0..999 nanosecond remainder.
// Split before calling the driver so either rounding or truncation is safe.
func splitDeadline(t time.Time) (time.Time, int) {
	return t.UTC().Truncate(time.Microsecond), t.Nanosecond() % 1000
}

// A short prefix of the due index chooses a plan, never the result set.
// Sample pending rows too so an empty running queue needs at most 32 reads.
// When the head is cold, bound the lease scan by the indexed minimum and
// current clock. OFFSET 0 isolates that scan from the run-order limit.
const dueJobsSQL = `WITH head AS MATERIALIZED (
    SELECT EXISTS (
        SELECT FROM (SELECT state,lease_until,lease_until_ns FROM nvl_media_jobs
                     WHERE state IN ('pending','running') ORDER BY run_at,lease_until LIMIT 32) first_jobs
        WHERE state='running' AND (lease_until,lease_until_ns) <= ($1,$2)
    ) AS hot
)
SELECT payload FROM (
    (SELECT payload,run_at,run_at_ns,id FROM nvl_media_jobs
     WHERE state='pending' AND (run_at,run_at_ns) <= ($1,$2)
     ORDER BY run_at,run_at_ns,id LIMIT $3)
    UNION ALL
    (SELECT payload,run_at,run_at_ns,id FROM nvl_media_jobs
     WHERE (SELECT hot FROM head)
       AND state='running' AND (lease_until,lease_until_ns) <= ($1,$2)
     ORDER BY run_at,run_at_ns,id LIMIT $3)
    UNION ALL
    (SELECT * FROM (
        SELECT payload,run_at,run_at_ns,id FROM nvl_media_jobs
        WHERE NOT (SELECT hot FROM head)
          AND lease_until BETWEEN (SELECT min(lease_until) FROM nvl_media_jobs WHERE state='running') AND $1
          AND state='running' AND (lease_until,lease_until_ns) <= ($1,$2)
        OFFSET 0
     ) by_lease ORDER BY run_at,run_at_ns,id LIMIT $3)
) AS due ORDER BY run_at,run_at_ns,id LIMIT $3`

func (q *query) DueJobs(t time.Time, n int) ([]media.Job, error) {
	ts, ns := splitDeadline(t)
	rows, e := q.tx.QueryContext(q.ctx, dueJobsSQL, ts, ns, n)
	if e != nil {
		return nil, e
	}
	return decodeRows[media.Job](rows)
}
func (q *query) HasPendingConversion(id media.AssetID, rev media.Revision, label string) (bool, error) {
	var exists bool
	err := q.tx.QueryRowContext(q.ctx, "SELECT EXISTS (SELECT 1 FROM nvl_media_jobs WHERE state IN ('pending','running') AND payload->>'Kind'='generate' AND payload->>'AssetID'=$1 AND payload->>'Revision'=$2 AND (payload->>'Label'=$3 OR $3=ANY(string_to_array(payload->>'Label',','))))", string(id), fmt.Sprint(rev), label).Scan(&exists)
	return exists, err
}
func (q *query) writeJob(stmt string, v media.Job) error {
	body, e := jsonText(v)
	if e != nil {
		return e
	}
	run, rns := splitDeadline(v.RunAt)
	lease, lns := splitDeadline(v.LeaseUntil)
	return affected(q.tx.ExecContext(q.ctx, stmt, v.ID, v.State, run, rns, lease, lns, body))
}
func (q *query) InsertJob(v media.Job) error {
	return q.writeJob(`INSERT INTO nvl_media_jobs(id,state,run_at,run_at_ns,lease_until,lease_until_ns,payload)
 VALUES($1,$2,$3,$4,$5,$6,$7::jsonb)`, v)
}
func (q *query) SaveJob(v media.Job) error {
	return q.writeJob(`UPDATE nvl_media_jobs SET state=$2,run_at=$3,run_at_ns=$4,
 lease_until=$5,lease_until_ns=$6,payload=$7::jsonb WHERE id=$1`, v)
}
func (q *query) UploadSession(id media.UploadID) (media.UploadSession, error) {
	return decodeRow[media.UploadSession](q.tx.QueryRowContext(q.ctx, "SELECT payload FROM nvl_media_upload_sessions WHERE id=$1", id))
}
func (q *query) writeSession(stmt string, v media.UploadSession) error {
	body, e := jsonText(v)
	if e != nil {
		return e
	}
	expires, ens := splitDeadline(v.ExpiresAt)
	lease, lns := splitDeadline(v.LeaseUntil)
	return affected(q.tx.ExecContext(q.ctx, stmt, v.ID, expires, ens, lease, lns, body))
}
func (q *query) InsertUploadSession(v media.UploadSession) error {
	return q.writeSession(`INSERT INTO nvl_media_upload_sessions(id,expires_at,expires_at_ns,lease_until,lease_until_ns,payload)
 VALUES($1,$2,$3,$4,$5,$6::jsonb)`, v)
}
func (q *query) SaveUploadSession(v media.UploadSession) error {
	return q.writeSession(`UPDATE nvl_media_upload_sessions SET expires_at=$2,expires_at_ns=$3,
 lease_until=$4,lease_until_ns=$5,payload=$6::jsonb WHERE id=$1`, v)
}
func affected(r sql.Result, e error) error {
	if e != nil {
		return e
	}
	n, e := r.RowsAffected()
	if e != nil {
		return e
	}
	if n != 1 {
		return media.ErrNotFound
	}
	return nil
}

// Prefer the ordered expiry index if any of the first 32 expired uploads
// qualifies. Otherwise read the eligible set via the readiness expression
// before sorting by expiry. Both paths apply exact nanosecond predicates.
// The sample is advisory and does not impose a cutoff on the eligible tail.
const dueUploadsSQL = `WITH head AS MATERIALIZED (
    SELECT EXISTS (
        SELECT FROM (SELECT payload,lease_until,lease_until_ns FROM nvl_media_upload_sessions
                     WHERE payload->>'State' IN ('receiving','completing')
                       AND (expires_at,expires_at_ns) <= ($1,$2)
                     ORDER BY expires_at,expires_at_ns,id LIMIT 32) first_uploads
        WHERE payload->>'State'='receiving' OR (lease_until,lease_until_ns) <= ($1,$2)
    ) AS hot
)
SELECT payload FROM (
    (SELECT payload,expires_at,expires_at_ns,id FROM nvl_media_upload_sessions
     WHERE (SELECT hot FROM head)
       AND payload->>'State' IN ('receiving','completing')
       AND (expires_at,expires_at_ns) <= ($1,$2)
       AND (payload->>'State'='receiving' OR (lease_until,lease_until_ns) <= ($1,$2))
     ORDER BY expires_at,expires_at_ns,id LIMIT $3)
    UNION ALL
    (SELECT * FROM (
        SELECT payload,expires_at,expires_at_ns,id FROM nvl_media_upload_sessions
        WHERE NOT (SELECT hot FROM head)
          AND (CASE payload->>'State' WHEN 'receiving' THEN expires_at
                  WHEN 'completing' THEN greatest(expires_at,lease_until) END) <= $1
          AND (expires_at,expires_at_ns) <= ($1,$2)
          AND (payload->>'State'='receiving' OR (lease_until,lease_until_ns) <= ($1,$2))
        ORDER BY CASE payload->>'State' WHEN 'receiving' THEN expires_at
                     WHEN 'completing' THEN greatest(expires_at,lease_until) END OFFSET 0
     ) by_readiness ORDER BY expires_at,expires_at_ns,id LIMIT $3)
) AS due ORDER BY expires_at,expires_at_ns,id LIMIT $3`

func (q *query) DueUploads(t time.Time, n int) ([]media.UploadSession, error) {
	ts, ns := splitDeadline(t)
	rows, e := q.tx.QueryContext(q.ctx, dueUploadsSQL, ts, ns, n)
	if e != nil {
		return nil, e
	}
	return decodeRows[media.UploadSession](rows)
}

// SlotSources uses one query for current assets and two more for rich media.
// The caller reads the ordered placements in the same repeatable-read transaction.
func (q *query) SlotSources(o media.OwnerRef, slot string, withMedia bool) (media.SlotSources, error) {
	const scope = "u.owner_type=$1 AND u.owner_id=$2 AND u.slot=$3"
	const effective = `SELECT u.asset_id,COALESCE(u.pinned_revision,a.revision)
 FROM nvl_media_attachments u JOIN nvl_media_assets a ON a.id=u.asset_id WHERE ` + scope
	args := []any{o.Type, o.ID, slot}
	var data media.SlotSources
	var err error
	data.Current, err = q.assets("SELECT "+assetColumns+" FROM nvl_media_assets WHERE id IN (SELECT u.asset_id FROM nvl_media_attachments u WHERE "+scope+")", args...)
	if err != nil {
		return media.SlotSources{}, err
	}
	if !withMedia {
		return data, nil
	}
	rows, err := q.tx.QueryContext(q.ctx, "SELECT snapshot FROM nvl_media_revisions WHERE (asset_id,revision) IN ("+effective+" AND u.pinned_revision<>a.revision)", args...)
	if err != nil {
		return media.SlotSources{}, err
	}
	data.Historical, err = decodeRows[media.Asset](rows)
	if err != nil {
		return media.SlotSources{}, err
	}
	data.Variations, err = q.variations("(asset_id,source_revision) IN ("+effective+")", args...)
	if err != nil {
		return media.SlotSources{}, err
	}
	return data, nil
}

func (q *query) HasPin(id media.AssetID, rev media.Revision) (bool, error) {
	var found bool
	err := q.tx.QueryRowContext(q.ctx, "SELECT EXISTS (SELECT 1 FROM nvl_media_attachments WHERE asset_id=$1 AND pinned_revision=$2)", id, rev).Scan(&found)
	return found, err
}
