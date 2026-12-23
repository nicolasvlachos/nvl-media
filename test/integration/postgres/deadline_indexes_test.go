package integration_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/database/postgres"
)

// A successful migration must leave a usable index on the intended relation.
// A later deployment should reject a drifted definition without dropping it.
func TestDeadlineIndexDrift(t *testing.T) {
	for _, tc := range []struct{ name, index, ddl string }{
		{"wrong-table", "nvl_media_pending_run", "nvl_media_upload_sessions (expires_at,expires_at_ns,id)"},
		{"wrong-predicate", "nvl_media_running_lease", "nvl_media_jobs (lease_until,lease_until_ns) WHERE state='pending'"},
		{"wrong-order", "nvl_media_active_expiry", "nvl_media_upload_sessions (expires_at,id,expires_at_ns) WHERE payload->>'State' IN ('receiving','completing')"},
		{"descending", "nvl_media_confirmed_due", "nvl_media_objects (not_before DESC,not_before_ns,object_key,disk) WHERE write_confirmed AND state IN ('staging','garbage','removed')"},
		{"different-expression", "nvl_media_active_ready", "nvl_media_upload_sessions (expires_at) WHERE payload->>'State'='receiving'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cfg := isolatedPostgres(t)
			db := stdlib.OpenDB(*cfg)
			defer db.Close()
			repo := postgres.New(db)
			must(t, repo.Migrate(ctx))
			_, err := db.ExecContext(ctx, "DROP INDEX "+tc.index+"; CREATE INDEX "+tc.index+" ON "+tc.ddl)
			must(t, err)
			def := func() string {
				var s string
				must(t, db.QueryRowContext(ctx, "SELECT pg_get_indexdef(to_regclass($1))", tc.index).Scan(&s))
				return s
			}
			before := def()
			if err = repo.Migrate(ctx); err == nil || !strings.Contains(err.Error(), tc.index) {
				t.Fatalf("expected named drift error, got %v", err)
			}
			if def() != before {
				t.Fatal("unexpected change to existing index")
			}
		})
	}
}

func TestJournalPrecisionUpgrade(t *testing.T) {
	ctx, cfg := isolatedPostgres(t)
	db := stdlib.OpenDB(*cfg)
	defer db.Close()
	_, err := db.ExecContext(ctx, postgres.Schema+postgres.UpgradePins+postgres.UpgradeConfirmedWrites+postgres.UpgradeDeadlines)
	must(t, err)
	at := time.Date(2026, 1, 1, 0, 0, 1, 123456000, time.UTC)
	_, err = db.ExecContext(ctx, "INSERT INTO nvl_media_objects(disk,object_key,state,created_at,not_before,attempts,write_confirmed) VALUES('z','same','staging',$1,$1,0,true)", at)
	must(t, err)
	r := postgres.New(db)
	must(t, r.Migrate(ctx))
	must(t, r.Update(ctx, func(tx media.WriteTx) error {
		v, e := tx.Object("z", "same")
		if e != nil {
			return e
		}
		if !v.NotBefore.Equal(at) {
			return fmt.Errorf("changed historical deadline %s", v.NotBefore)
		}
		for _, disk := range []string{"a", "b"} {
			v.Disk = disk
			if disk == "b" {
				v.NotBefore = at.Add(time.Nanosecond)
			}
			if e = tx.InsertObject(v); e != nil {
				return e
			}
		}
		return nil
	}))
	must(t, r.Migrate(ctx))
	must(t, r.Read(ctx, func(tx media.ReadTx) error {
		rows, e := tx.DueObjects(at, 3)
		if e != nil {
			return e
		}
		if len(rows) != 2 || rows[0].Disk != "a" || rows[1].Disk != "z" {
			return fmt.Errorf("unexpected journal selection: %d", len(rows))
		}
		return nil
	}))
}
