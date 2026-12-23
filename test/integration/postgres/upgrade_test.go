package integration_test

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/database/postgres"
)

const installOldSchema = "INSERT INTO nvl_media_objects (disk,object_key,state,created_at,not_before,attempts,write_confirmed) VALUES ('private','before','staging','2025-01-01','2026-01-01 00:00:00.123456+00',0,true)"

func startUpgrade(t *testing.T, era string) (context.Context, *sql.DB) {
	t.Helper()
	ctx, cfg := isolatedPostgres(t)
	db := stdlib.OpenDB(*cfg)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	if era != "fresh" {
		code := postgres.Schema + postgres.UpgradePins + postgres.UpgradeConfirmedWrites
		if era != "step3" {
			code += postgres.UpgradeDeadlines
		}
		_, e := db.ExecContext(ctx, code+";"+installOldSchema)
		must(t, e)
	}
	if era == "step5" {
		_, err := db.ExecContext(ctx, postgres.UpgradeJournalPrecision)
		must(t, err)
	}
	return ctx, db
}

func TestUpgradeConnectionSettings(t *testing.T) {
	for _, era := range []string{"fresh", "step3", "step4", "step5"} {
		for _, setting := range []string{"quote_all_identifiers=on", "quote_all_identifiers=off", "standard_conforming_strings=off", "TimeZone='Pacific/Chatham'", "DateStyle='ISO, DMY'", "extra_float_digits=0", "enable_seqscan=off", "plan_cache_mode=force_generic_plan"} {
			t.Run(era+"/"+strings.Split(setting, "=")[0]+"/"+strings.Split(setting, "=")[1], func(t *testing.T) {
				ctx, db := startUpgrade(t, era)
				_, err := db.ExecContext(ctx, "SET "+setting)
				must(t, err)
				read := func() string {
					var s string
					must(t, db.QueryRowContext(ctx, "SHOW "+strings.Split(setting, "=")[0]).Scan(&s))
					return s
				}
				before := read()
				err = postgres.New(db).Migrate(ctx)
				if before != read() {
					t.Fatal("session setting changed outside migration")
				}
				if err != nil {
					t.Fatalf("healthy schema rejected: %v", err)
				}
				must(t, postgres.New(db).Migrate(ctx))
			})
		}
	}
}

func TestUpgradeExistingColumn(t *testing.T) {
	for _, test := range []struct{ name, decl string }{
		{"empty-null", "smallint"}, {"nullable-zero", "smallint DEFAULT 0"}, {"bad-default", "smallint NOT NULL DEFAULT 999 CHECK(not_before_ns BETWEEN 0 AND 999)"},
		{"without-bounds", "smallint NOT NULL DEFAULT 0"}, {"bad-value", "smallint NOT NULL DEFAULT -1"},
		{"valid", "smallint NOT NULL DEFAULT 0 CHECK(not_before_ns BETWEEN 0 AND 999)"},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, db := startUpgrade(t, "step4")
			_, err := db.ExecContext(ctx, "ALTER TABLE nvl_media_objects ADD COLUMN not_before_ns "+test.decl)
			must(t, err)
			repo := postgres.New(db)
			if err = repo.Migrate(ctx); err != nil {
				if test.name == "valid" {
					t.Fatal(err)
				}
				if !strings.Contains(err.Error(), "not_before_ns") {
					t.Fatal("expected column diagnosis", err)
				}
				return
			}
			when := time.Date(2026, 1, 1, 0, 0, 0, 123456000, time.UTC)
			if test.name == "empty-null" {
				must(t, repo.Update(ctx, func(tx media.WriteTx) error {
					return tx.InsertObject(media.ObjectRecord{Disk: "private", Key: "healthy", NotBefore: when.Add(time.Microsecond), CreatedAt: when, State: media.ObjectStaging, WriteConfirmed: true})
				}))
				must(t, repo.Read(ctx, func(tx media.ReadTx) error {
					rows, err := tx.DueObjects(when.Add(2*time.Microsecond), 2)
					if err != nil {
						t.Errorf("later two-row batch failed: %v", err)
					} else if len(rows) != 2 || rows[0].Key != "before" || rows[1].Key != "healthy" {
						t.Errorf("later batch returned %d rows in unexpected order", len(rows))
					}
					return nil
				}))
			}
			must(t, repo.Read(ctx, func(tx media.ReadTx) error {
				var problems []string
				obj, e := tx.Object("private", "before")
				if e != nil {
					problems = append(problems, "historical row unreadable")
				} else if !obj.NotBefore.Equal(when) {
					problems = append(problems, "historical deadline shifted")
				}
				batch, e := tx.DueObjects(when, 1)
				if e != nil || len(batch) != 1 {
					problems = append(problems, "historical object missing at deadline")
				}
				if len(problems) > 0 {
					return fmt.Errorf("migration reported success: %s", strings.Join(problems, ", "))
				}
				return nil
			}))
			for _, invalid := range []string{"NULL", "-1", "1000"} {
				tx, e := db.BeginTx(ctx, nil)
				must(t, e)
				_, e = tx.ExecContext(ctx, "UPDATE nvl_media_objects SET not_before_ns="+invalid)
				must(t, tx.Rollback())
				if e == nil {
					t.Errorf("migration reported success but remainder %s accepted", invalid)
				}
			}
		})
	}
}

func TestUpgradeIndexMetadata(t *testing.T) {
	for _, k := range []struct{ name, keys string }{
		{"pattern-key", "object_key text_pattern_ops,disk"}, {"pattern-disk", "object_key,disk text_pattern_ops"},
		{"collation-key", "object_key COLLATE \"C\",disk"}, {"collation-disk", "object_key,disk COLLATE \"C\""},
		{"nulls-first", "object_key NULLS FIRST,disk"}, {"incorrect-direction", "object_key,disk DESC"},
		{"extra-include", "object_key,disk) INCLUDE (attempts"}, {"ordinary", "object_key,disk"},
	} {
		t.Run(k.name, func(t *testing.T) {
			ctx, db := startUpgrade(t, "step5")
			_, e := db.ExecContext(ctx, "DROP INDEX nvl_media_confirmed_due;CREATE INDEX nvl_media_confirmed_due ON nvl_media_objects(not_before,not_before_ns,"+k.keys+") WHERE write_confirmed AND state IN ('staging','garbage','removed')")
			must(t, e)
			e = postgres.New(db).Migrate(ctx)
			if k.name == "ordinary" {
				must(t, e)
				return
			}
			if e != nil {
				if !strings.Contains(e.Error(), "nvl_media_confirmed_due") {
					t.Fatal(e)
				}
				return
			}
			_, e = db.ExecContext(ctx, "SET enable_seqscan=off;SET enable_bitmapscan=off")
			must(t, e)
			rows, e := db.QueryContext(ctx, "EXPLAIN (COSTS OFF) SELECT * FROM nvl_media_objects WHERE write_confirmed AND state IN ('staging','garbage','removed') AND (not_before,not_before_ns)<=('2026-01-01',0) ORDER BY not_before,not_before_ns,object_key,disk LIMIT 100")
			must(t, e)
			defer rows.Close()
			var line string
			sort := false
			for rows.Next() {
				must(t, rows.Scan(&line))
				sort = sort || strings.Contains(line, "Sort")
			}
			must(t, rows.Err())
			t.Fatalf("migration accepted different index semantics, ordering needs sort=%v", sort)
		})
	}
}

func TestUpgradeLedgerRollback(t *testing.T) {
	for _, name := range []string{"nvl_media_confirmed_due", "nvl_media_active_ready"} {
		for _, kind := range []string{"view", "table", "index"} {
			t.Run(kind+"/"+name, func(t *testing.T) {
				ctx, db := startUpgrade(t, "step4")
				create := map[string]string{"view": "CREATE VIEW " + name + " AS SELECT 1 AS marker", "table": "CREATE TABLE " + name + " (marker int)", "index": "CREATE INDEX " + name + " ON nvl_media_jobs (id)"}[kind]
				_, e := db.ExecContext(ctx, create)
				must(t, e)
				repo := postgres.New(db)
				if e = repo.Migrate(ctx); e == nil || !strings.Contains(e.Error(), name) {
					t.Fatalf("no named collision: %v", e)
				}
				var count int
				must(t, db.QueryRowContext(ctx, "SELECT count(*) FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='nvl_media_objects' AND column_name='not_before_ns'").Scan(&count))
				if count != 0 {
					t.Fatal("upgrade committed a partial column")
				}
				_, e = db.ExecContext(ctx, "DROP "+kind+" "+name)
				must(t, e)
				must(t, repo.Migrate(ctx))
				must(t, repo.Migrate(ctx))
			})
		}
	}
}
