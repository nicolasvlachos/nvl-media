package postgres

import (
	"context"
	"fmt"
)

// Check the column on the same relation the repository resolves in search_path.
// Require a validated constraint, not just a matching constraint name. Doctor
// can run with quoted identifiers and in a read-only transaction.
const journalDefinition = `SELECT
 a.atttypid='pg_catalog.int2'::regtype AND a.attgenerated='' AND a.attidentity='',
 a.attnotnull, coalesce(pg_get_expr(d.adbin,d.adrelid),''),
 EXISTS (
   SELECT FROM pg_catalog.pg_constraint c
   WHERE c.conrelid=a.attrelid AND c.contype='c' AND c.convalidated
     AND c.conkey=ARRAY[a.attnum]
     AND replace(pg_get_expr(c.conbin,c.conrelid),'"not_before_ns"','not_before_ns')
         = '((not_before_ns >= 0) AND (not_before_ns <= 999))'
 )
 FROM pg_catalog.pg_attribute a
 LEFT JOIN pg_catalog.pg_attrdef d ON d.adrelid=a.attrelid AND d.adnum=a.attnum
 WHERE a.attrelid='nvl_media_objects'::regclass
   AND a.attname='not_before_ns' AND NOT a.attisdropped`

type journalColumn struct {
	notNull, bounded bool
	defaultExpr      string
}

func inspectJournal(ctx context.Context, tx migrationTx) (journalColumn, error) {
	var col journalColumn
	var plainSmallint bool
	err := tx.QueryRowContext(ctx, journalDefinition).Scan(&plainSmallint, &col.notNull, &col.defaultExpr, &col.bounded)
	if err != nil {
		return col, err
	}
	if !plainSmallint || (col.defaultExpr != "" && col.defaultExpr != "0") {
		return col, fmt.Errorf("expected a plain smallint with default 0, verify historical deadlines before retrying")
	}
	return col, nil
}

func (q *query) CheckJournalSchema() error {
	col, err := inspectJournal(q.ctx, q.tx)
	if err != nil {
		return fmt.Errorf("not_before_ns: %w", err)
	}
	if !col.notNull || !col.bounded || col.defaultExpr != "0" {
		return fmt.Errorf("not_before_ns requires NOT NULL, DEFAULT 0 and a validated range of 0..999")
	}
	return nil
}

// Run in both the precision step and the forward repair. NULL is the missing
// historical remainder. Never rewrite a recorded number or clamp invalid data.
func ensureJournal(ctx context.Context, tx migrationTx) error {
	col, err := inspectJournal(ctx, tx)
	if err != nil {
		return err
	}
	if !col.notNull {
		if _, err := tx.ExecContext(ctx, "UPDATE nvl_media_objects SET not_before_ns=0 WHERE not_before_ns IS NULL"); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "ALTER TABLE nvl_media_objects ALTER COLUMN not_before_ns SET NOT NULL"); err != nil {
			return err
		}
	}
	if col.defaultExpr == "" {
		if _, err := tx.ExecContext(ctx, "ALTER TABLE nvl_media_objects ALTER COLUMN not_before_ns SET DEFAULT 0"); err != nil {
			return err
		}
	}
	if !col.bounded {
		_, err = tx.ExecContext(ctx, `ALTER TABLE nvl_media_objects ADD CONSTRAINT nvl_media_not_before_ns_bounds CHECK (not_before_ns BETWEEN 0 AND 999)`)
	}
	return err
}
