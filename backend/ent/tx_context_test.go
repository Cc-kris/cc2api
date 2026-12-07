//go:build unit

package ent

import (
	"context"
	"testing"
)

func TestWithoutTx(t *testing.T) {
	t.Run("no tx returns same context", func(t *testing.T) {
		type ctxKey struct{}
		base := context.WithValue(context.Background(), ctxKey{}, "keep")
		got := WithoutTx(base)
		if got != base {
			t.Fatalf("expected original context when no tx is attached")
		}
		if TxFromContext(got) != nil {
			t.Fatalf("expected nil tx")
		}
	})

	t.Run("strips attached tx while preserving other values", func(t *testing.T) {
		type ctxKey struct{}
		base := context.WithValue(context.Background(), ctxKey{}, "keep")
		txCtx := NewTxContext(base, &Tx{})
		if TxFromContext(txCtx) == nil {
			t.Fatalf("expected tx to be attached")
		}

		detached := WithoutTx(txCtx)
		if TxFromContext(detached) != nil {
			t.Fatalf("expected WithoutTx to strip attached *Tx")
		}
		if detached.Value(ctxKey{}) != "keep" {
			t.Fatalf("expected non-tx context values to be preserved")
		}
		if TxFromContext(txCtx) == nil {
			t.Fatalf("expected original txCtx to remain unchanged")
		}
	})
}
