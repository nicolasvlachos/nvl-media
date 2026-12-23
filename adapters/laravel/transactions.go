package laravelmedia

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/database/postgres"
	"go.laravel.com/db"
)

type ownerRepository struct {
	*postgres.Repository
	pool *sql.DB
	// conn and events are for BeforeCommit, whose hook must find the
	// transaction in its context.
	conn   *db.DB
	events bool
}

var (
	_ media.OwnerTransactions = (*ownerRepository)(nil)
	_ media.EventTransactions = (*ownerRepository)(nil)
)

// Storage writes need a separately committed journal record. Refuse them
// before any object write to prevent an independent commit inside a host transaction.
func (r *ownerRepository) Update(ctx context.Context, fn func(media.WriteTx) error) error {
	if db.InTransaction(ctx) {
		return fmt.Errorf("%w: this operation requires an independent media transaction", media.ErrConflict)
	}
	return r.Repository.Update(ctx, fn)
}

// UpdateWithEvents runs the change in a Laravel transaction on media's own
// connection, whichever one ctx had selected.
func (r *ownerRepository) UpdateWithEvents(ctx context.Context, fn func(context.Context, media.WriteTx) error) error {
	if db.InTransaction(ctx) {
		return fmt.Errorf("%w: this operation requires an independent media transaction", media.ErrConflict)
	}
	return r.Admit(ctx, func() error {
		return db.Transaction(r.conn.Context(ctx), func(ctx context.Context) error {
			tx := db.From(ctx)
			if _, err := tx.ExecContext(ctx, "SET TRANSACTION ISOLATION LEVEL READ COMMITTED"); err != nil {
				return err
			}
			return postgres.InTransaction(ctx, tx, func(w media.WriteTx) error { return fn(ctx, w) })
		})
	})
}

func (r *ownerRepository) UpdateOwner(ctx context.Context, fn func(context.Context, media.WriteTx) error) error {
	if !db.InTransaction(ctx) {
		if r.events {
			return r.UpdateWithEvents(ctx, fn)
		}
		return r.Repository.Update(ctx, func(tx media.WriteTx) error { return fn(ctx, tx) })
	}
	if db.From(ctx).Pool() != r.pool {
		return fmt.Errorf("%w: different owner database", media.ErrConflict)
	}
	// The savepoint preserves all-or-nothing changes even if the host handles
	// a failed Sync and proceeds to commit other updates.
	return db.Transaction(ctx, func(child context.Context) error {
		return postgres.InTransaction(child, db.From(child), func(tx media.WriteTx) error {
			return fn(child, tx)
		})
	})
}

func (r *ownerRepository) Read(ctx context.Context, fn func(media.ReadTx) error) error {
	if !db.InTransaction(ctx) {
		return r.Repository.Read(ctx, fn)
	}
	if db.From(ctx).Pool() != r.pool {
		return fmt.Errorf("%w: different owner database", media.ErrConflict)
	}
	// A host transaction must use READ COMMITTED. Hold the same serialization
	// lock across the read to see its own writes and a consistent slot.
	return postgres.InTransaction(ctx, db.From(ctx), func(tx media.WriteTx) error { return fn(tx) })
}
