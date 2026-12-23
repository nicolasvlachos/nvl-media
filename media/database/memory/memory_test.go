package memory

import (
	"context"
	"errors"
	"github.com/nicolasvlachos/nvl-media/media"
	"testing"
)

func TestTransactionRollback(t *testing.T) {
	r := New()
	ctx := context.Background()
	injected := errors.New("fail")
	err := r.Update(ctx, func(tx media.WriteTx) error {
		if err := tx.InsertAsset(media.Asset{ID: "test"}); err != nil {
			return err
		}
		return injected
	})
	if !errors.Is(err, injected) {
		t.Fatal(err)
	}
	err = r.Read(ctx, func(tx media.ReadTx) error { _, err := tx.Asset("test"); return err })
	if !errors.Is(err, media.ErrNotFound) {
		t.Fatalf("rollback failed: %v", err)
	}
}
