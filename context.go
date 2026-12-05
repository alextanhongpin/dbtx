package dbtx

import (
	"context"
	"database/sql"
)

// ID is the id of a DB created by New. A DB created by NewNamed(ID, ...)
// shares the transaction seen by the deprecated package-level functions.
const ID = "dbtx"

type ctxKey string

type txOptsCtxKey string

// defaultKey holds the latest transaction started by a DB created by New, so
// that the deprecated IsTx and Value keep seeing it. It is never used to join
// a transaction.
type defaultKey struct{}

// WithTxOptions sets the options used by a DB created by New when RunInTx is
// called without options.
//
// Deprecated: pass the options to RunInTx.
func WithTxOptions(ctx context.Context, opts *sql.TxOptions) context.Context {
	return WithNamedTxOptions(ctx, ID, opts)
}

// TxOptions returns the options set by WithTxOptions.
//
// Deprecated: pass the options to RunInTx.
func TxOptions(ctx context.Context) *sql.TxOptions {
	return NamedTxOptions(ctx, ID)
}

// IsTx reports whether ctx carries a transaction of a DB created by New or
// by NewNamed(ID, ...).
//
// Deprecated: use (*DB).IsTx, which only sees the DB's own transaction.
func IsTx(ctx context.Context) bool {
	_, ok := Value(ctx)
	return ok
}

// Value returns the transaction of a DB created by New or by
// NewNamed(ID, ...).
//
// Deprecated: use (*DB).DBTx or (*DB).Tx, which only see the DB's own
// transaction.
func Value(ctx context.Context) (DBTX, bool) {
	if tx, ok := ctx.Value(defaultKey{}).(*Tx); ok {
		return tx.Tx(), true
	}

	return NamedValue(ctx, ID)
}

// WithValue stores tx in ctx under ID.
//
// Deprecated: Tx has no constructor; use the ctx passed to fn by RunInTx.
func WithValue(ctx context.Context, tx *Tx) context.Context {
	return WithNamedValue(ctx, ID, tx)
}

// WithNamedTxOptions sets the options used by the DB with the given id when
// RunInTx is called without options.
//
// Deprecated: pass the options to RunInTx.
func WithNamedTxOptions(ctx context.Context, id string, opts *sql.TxOptions) context.Context {
	return context.WithValue(ctx, txOptsCtxKey(id), opts)
}

// NamedTxOptions returns the options set by WithNamedTxOptions.
//
// Deprecated: pass the options to RunInTx.
func NamedTxOptions(ctx context.Context, id string) *sql.TxOptions {
	v, _ := ctx.Value(txOptsCtxKey(id)).(*sql.TxOptions)
	return v
}

// IsNamedTx reports whether ctx carries a transaction of a DB created by
// NewNamed(id, ...).
func IsNamedTx(ctx context.Context, id string) bool {
	_, ok := ctx.Value(ctxKey(id)).(*Tx)
	return ok
}

// WithNamedValue stores tx in ctx under id.
//
// Deprecated: Tx has no constructor; use the ctx passed to fn by RunInTx.
func WithNamedValue(ctx context.Context, id string, tx *Tx) context.Context {
	return context.WithValue(ctx, ctxKey(id), tx)
}

// NamedValue returns the transaction of a DB created by NewNamed(id, ...).
func NamedValue(ctx context.Context, id string) (DBTX, bool) {
	tx, ok := ctx.Value(ctxKey(id)).(*Tx)
	if !ok {
		return nil, false
	}

	return tx.Tx(), true
}
