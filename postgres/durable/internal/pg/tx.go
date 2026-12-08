package pg

import (
	"context"

	"github.com/alextanhongpin/dbtx"
)

// InTx reports whether ctx carries a transaction that db would join, or a
// transaction of a dbtx.New DB on the same *sql.DB pool. The second check
// matters when db was created by dbtx.NewNamed: its own key differs from the
// pool key used by dbtx.New, but a caller transaction on the same pool still
// means the operation is running inside a transaction.
func InTx(ctx context.Context, db *dbtx.DB) bool {
	return db.IsTx(ctx) || dbtx.New(db.Unwrap()).IsTx(ctx)
}
