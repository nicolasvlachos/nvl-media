package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// Migration is one ordered, forward-only step shared by standalone and Laravel Go applications.
type Migration struct {
	Name    string
	script  string
	indexes int
	journal bool
}

// Migrations returns a fresh plan in deployment order. Do not mix migration owners.
func Migrations() []Migration {
	return []Migration{
		{"2026_12_18_000000_create_nvl_go_media_tables", Schema, 0, false},
		{"2026_12_20_000000_nvl_media_pin_snapshots", UpgradePins, 0, false},
		{"2026_12_20_000001_nvl_media_confirmed_writes", UpgradeConfirmedWrites, 0, false},
		{"2026_12_20_000002_nvl_media_deadlines", UpgradeDeadlines, 3, false},
		{"2026_12_20_000003_nvl_media_journal_precision", UpgradeJournalPrecision, len(deadlineIndexes), true},
		// Ledger five may already have been recorded with an incompatible column.
		{"2026_12_20_000004_nvl_media_journal_constraints", "", len(deadlineIndexes), true},
		{"2026_12_22_000000_nvl_media_placeholders", UpgradePlaceholders, 0, false},
	}
}

type migrationTx interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// Apply runs inside the caller's migration transaction. Roll back on any error.
// The transaction-scoped lock serializes schema changes with media mutations.
func (m Migration) Apply(ctx context.Context, tx migrationTx) error {
	if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(1558467212, 1)"); err != nil {
		return err
	}
	// The deadlines script uses a regexp replacement containing a backslash.
	// Set the parser mode in a separate statement before the server parses it.
	if _, err := tx.ExecContext(ctx, "SET LOCAL standard_conforming_strings = on"); err != nil {
		return err
	}
	// pg_get_expr and pg_get_indexdef honor this session preference.
	if _, err := tx.ExecContext(ctx, "SET LOCAL quote_all_identifiers = off"); err != nil {
		return err
	}
	for _, stmt := range strings.Split(m.script, ";") {
		if strings.TrimSpace(stmt) == "" {
			continue
		}
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("%s: %w", m.Name, err)
		}
	}
	if m.journal {
		if err := ensureJournal(ctx, tx); err != nil {
			return fmt.Errorf("%s: not_before_ns: %w", m.Name, err)
		}
	}
	for _, idx := range deadlineIndexes[:m.indexes] {
		var keys, predicate string
		err := tx.QueryRowContext(ctx, indexDefinition, idx.table, idx.name).Scan(&keys, &predicate)
		if err != nil && err != sql.ErrNoRows {
			return fmt.Errorf("check index %s: %w", idx.name, err)
		}
		if err != nil || canonicalSQL(keys) != canonicalSQL(idx.keys) || canonicalSQL(predicate) != canonicalSQL(idx.predicate) {
			return fmt.Errorf("nvl media: missing or incompatible index %s on %s", idx.name, idx.table)
		}
	}
	return nil
}

// IF NOT EXISTS only checks relation names. Check the owning table, access
// method, key order and partial predicate before committing the ledger entry.
const indexDefinition = `SELECT
  (SELECT string_agg(pg_get_indexdef(i.indexrelid, k, false), ',' ORDER BY k)
     FROM generate_series(1, i.indnkeyatts) AS k),
  pg_get_expr(i.indpred, i.indrelid)
 FROM pg_catalog.pg_index i
 JOIN pg_catalog.pg_class c ON c.oid=i.indexrelid
 JOIN pg_catalog.pg_am am ON am.oid=c.relam
 WHERE i.indrelid=to_regclass($1) AND c.relname=$2 AND am.amname='btree'
   AND i.indisvalid AND i.indisready AND i.indislive AND NOT i.indisunique
   AND i.indpred IS NOT NULL AND i.indnatts=i.indnkeyatts
   AND NOT EXISTS (SELECT FROM unnest(i.indoption) opt WHERE opt<>0)
   AND NOT EXISTS (
     SELECT FROM generate_series(0, i.indnkeyatts-1) AS k
     JOIN pg_catalog.pg_opclass op ON op.oid=i.indclass[k]
     JOIN pg_catalog.pg_attribute key ON key.attrelid=i.indexrelid AND key.attnum=k+1
     LEFT JOIN pg_catalog.pg_attribute src ON src.attrelid=i.indrelid AND src.attnum=i.indkey[k]
     WHERE NOT op.opcdefault OR op.opcmethod<>c.relam OR op.opcintype<>key.atttypid
        OR i.indcollation[k]<>coalesce(src.attcollation,0::oid))`

func canonicalSQL(s string) string {
	return strings.NewReplacer("( ", "(", " )", ")").Replace(strings.Join(strings.Fields(s), " "))
}

// Compare PostgreSQL's parsed expressions, including inferred type casts.
const readyExpr = `CASE (payload ->> 'State'::text)
 WHEN 'receiving'::text THEN expires_at
 WHEN 'completing'::text THEN GREATEST(expires_at, lease_until)
 ELSE NULL::timestamp with time zone END`

var deadlineIndexes = []struct{ name, table, keys, predicate string }{
	{"nvl_media_pending_run", "nvl_media_jobs", "run_at,run_at_ns,id", "(state = 'pending'::text)"},
	{"nvl_media_running_lease", "nvl_media_jobs", "lease_until,lease_until_ns", "(state = 'running'::text)"},
	{"nvl_media_active_expiry", "nvl_media_upload_sessions", "expires_at,expires_at_ns,id", "((payload ->> 'State'::text) = ANY (ARRAY['receiving'::text, 'completing'::text]))"},
	{"nvl_media_confirmed_due", "nvl_media_objects", "not_before,not_before_ns,object_key,disk", "(write_confirmed AND (state = ANY (ARRAY['staging'::text, 'garbage'::text, 'removed'::text])))"},
	{"nvl_media_active_ready", "nvl_media_upload_sessions", "(" + readyExpr + ")", "(" + readyExpr + " IS NOT NULL)"},
}
