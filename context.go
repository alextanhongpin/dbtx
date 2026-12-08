package dbtx

import (
	"context"
)

// ID is the id of a DB created by New.
const ID = "dbtx"

type ctxKey string

// IsNamedTx reports whether ctx carries a transaction of a DB created by
// NewNamed(id, ...).
func IsNamedTx(ctx context.Context, id string) bool {
	_, ok := ctx.Value(ctxKey(id)).(*Tx)
	return ok
}

// NamedValue returns the transaction of a DB created by NewNamed(id, ...).
func NamedValue(ctx context.Context, id string) (DBTX, bool) {
	tx, ok := ctx.Value(ctxKey(id)).(*Tx)
	if !ok {
		return nil, false
	}

	return tx.Tx(), true
}
