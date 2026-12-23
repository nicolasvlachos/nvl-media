package integration_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/database/postgres"
)

func TestTxFrom(t *testing.T) {
	c, cfg := isolatedPostgres(t)
	db := stdlib.OpenDB(*cfg)
	defer db.Close()
	r, e := postgres.NewWithWriterLimit(db, 1)
	must(t, e)
	must(t, r.Migrate(c))
	_, e = db.ExecContext(c, "CREATE TABLE notes (body text)")
	must(t, e)
	if _, ok := postgres.TxFrom(c); ok {
		t.Fatal("transaction outside a hook")
	}
	write := func(result error) error {
		return r.UpdateWithEvents(c, func(c context.Context, _ media.WriteTx) error {
			tx, ok := postgres.TxFrom(c)
			if !ok {
				t.Fatal("no transaction")
			}
			if _, e := tx.ExecContext(c, "INSERT INTO notes VALUES ('one')"); e != nil {
				return e
			}
			return result
		})
	}
	refused := errors.New("refused")
	for want, result := range []error{refused, nil} {
		if e := write(result); !errors.Is(e, result) {
			t.Fatal(e)
		}
		var n int
		must(t, db.QueryRowContext(c, "SELECT count(*) FROM notes").Scan(&n))
		if n != want {
			t.Fatal(n, want)
		}
	}
}
