package dbtx

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"sync/atomic"
	"time"
)

var (
	ErrOutOfTx        = errors.New("dbtx: running outside of transaction boundary")
	ErrNotTransaction = errors.New("dbtx: underlying type is not a transaction")
)

// DBTX represents the common db operations for both *sql.DB and *sql.Tx.
type DBTX interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	PrepareContext(ctx context.Context, query string) (*sql.Stmt, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// UnitOfWork represents the database UnitOfWork operations in a transactions.
type UnitOfWork interface {
	DB() DBTX
	DBTx(ctx context.Context) DBTX
	Tx(ctx context.Context) DBTX

	RunInTx(ctx context.Context, fn func(txCtx context.Context) error) error
}

// Ensures the struct DB implements the interface.
var _ UnitOfWork = (*DB)(nil)

// DB represents a unit of work.
type DB struct {
	id   string
	db   *sql.DB
	dbtx DBTX // db wrapped by fns, built once.
	fns  []func(DBTX) DBTX
}

// New returns a pointer to DB.
// The fns wrap the *sql.DB returned by DB(), and every *sql.Tx started by
// RunInTx. They see the queries run by the caller and the SAVEPOINT
// statements of RunInSubTx, but not BEGIN, COMMIT or ROLLBACK.
func New(db *sql.DB, fns ...func(DBTX) DBTX) *DB {
	return &DB{
		id:   ID,
		db:   db,
		dbtx: apply(db, fns...),
		fns:  fns,
	}
}

func (d *DB) ID() string {
	return d.id
}

func (d *DB) SetID(id string) {
	d.id = id
}

// DB returns the underlying *sql.DB as DBTX interface, to avoid the caller to
// init a new transaction.
// This also allows wrapping the *sql.DB with other implementations, such as
// recorder.
func (d *DB) DB() DBTX {
	return d.dbtx
}

// DBTx returns the DBTX from the context, which can be either *sql.DB or
// *sql.Tx.
// Returns the UnitOfWork underlying type if the context is empty.
func (d *DB) DBTx(ctx context.Context) DBTX {
	if tx, ok := NamedValue(ctx, d.id); ok {
		return tx
	}

	return d.DB()
}

// Tx returns the *sql.Tx from context. The return type is still a DBTX
// interface to avoid client from calling tx.Commit.
// When dealing with nested transaction, only the parent of the transaction can
// commit the transaction.
func (d *DB) Tx(ctx context.Context) DBTX {
	tx, ok := NamedValue(ctx, d.id)
	if !ok {
		panic(ErrNotTransaction)
	}

	return tx
}

// RunInTx runs fn in a transaction and commits it if fn returns nil.
//
// If ctx already carries a transaction for this DB (that is, RunInTx is
// called from inside another RunInTx), fn joins that transaction instead of
// starting a new one: only the outermost call commits or rolls back.
//
// The transaction is rolled back if fn returns an error, panics, or calls
// runtime.Goexit (for example via t.FailNow).
func (d *DB) RunInTx(ctx context.Context, fn func(context.Context) error) error {
	_, err := d.RunInTx2(ctx, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, fn(ctx)
	})
	return err
}

// RunInSubTx runs fn inside a savepoint of the transaction carried by ctx.
// If fn returns an error, the work done by fn is rolled back to the
// savepoint and the outer transaction can continue. It returns ErrOutOfTx if
// ctx does not carry a transaction.
func (d *DB) RunInSubTx(ctx context.Context, fn func(context.Context) error) error {
	_, err := d.RunInSubTx2(ctx, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, fn(ctx)
	})
	return err
}

// RunInTx2 is RunInTx for a fn that returns a value.
func (d *DB) RunInTx2[T any](ctx context.Context, fn func(context.Context) (T, error)) (T, error) {
	var zero T
	if IsNamedTx(ctx, d.id) {
		res, err := fn(ctx)
		if err != nil {
			return zero, err
		}
		return res, nil
	}

	tx, err := d.db.BeginTx(ctx, NamedTxOptions(ctx, d.id))
	if err != nil {
		return zero, err
	}

	// Roll back on error, panic and runtime.Goexit alike.
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()

	res, err := fn(WithNamedValue(ctx, d.id, newTx(tx, d.fns)))
	if err != nil {
		return zero, err
	}

	committed = true
	if err := tx.Commit(); err != nil {
		return zero, err
	}

	return res, nil
}

// RunInSubTx2 is RunInSubTx for a fn that returns a value.
func (d *DB) RunInSubTx2[T any](ctx context.Context, fn func(context.Context) (T, error)) (T, error) {
	var zero T
	t, ok := namedTx(ctx, d.id)
	if !ok {
		return zero, ErrOutOfTx
	}

	sp := t.nextSavepoint()
	dbtx := t.Tx()
	if _, err := dbtx.ExecContext(ctx, "SAVEPOINT "+sp); err != nil {
		return zero, err
	}

	// Roll back to the savepoint if fn panics or calls runtime.Goexit.
	done := false
	defer func() {
		if !done {
			_ = rollbackToSavepoint(ctx, dbtx, sp)
		}
	}()

	res, err := fn(ctx)
	done = true
	if err != nil {
		if rbErr := rollbackToSavepoint(ctx, dbtx, sp); rbErr != nil {
			return zero, errors.Join(err, rbErr)
		}
		return zero, err
	}

	if _, err := dbtx.ExecContext(context.WithoutCancel(ctx), "RELEASE SAVEPOINT "+sp); err != nil {
		return zero, err
	}

	return res, nil
}

// rollbackToSavepoint undoes the work done since the savepoint and releases
// it. It ignores ctx cancellation, so that a sub transaction whose ctx has
// expired is still rolled back.
// The savepoint is only released if the rollback succeeded, otherwise the
// release would keep the work that should have been undone.
func rollbackToSavepoint(ctx context.Context, dbtx DBTX, sp string) error {
	ctx = context.WithoutCancel(ctx)
	if _, err := dbtx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT "+sp); err != nil {
		return err
	}
	_, err := dbtx.ExecContext(ctx, "RELEASE SAVEPOINT "+sp)
	return err
}

func (d *DB) Unwrap() *sql.DB {
	return d.db
}

func (d *DB) IsTx(ctx context.Context) bool {
	return IsNamedTx(ctx, d.id)
}

// Tx is the transaction stored in the context by RunInTx.
type Tx struct {
	tx   *sql.Tx
	dbtx DBTX // tx wrapped by the DB's fns, built once.
	sp   atomic.Uint64
}

func newTx(tx *sql.Tx, fns []func(DBTX) DBTX) *Tx {
	return &Tx{
		tx:   tx,
		dbtx: apply(tx, fns...),
	}
}

// Tx returns the wrapped *sql.Tx.
func (t *Tx) Tx() DBTX {
	if t.dbtx == nil {
		return t.tx
	}

	return t.dbtx
}

// nextSavepoint returns a savepoint name that is unique within the
// transaction.
func (t *Tx) nextSavepoint() string {
	return "sp_" + strconv.FormatUint(t.sp.Add(1), 10)
}

func (t *Tx) Unwrap() *sql.Tx {
	return t.tx
}

func apply(dbtx DBTX, fns ...func(DBTX) DBTX) DBTX {
	for _, fn := range fns {
		dbtx = fn(dbtx)
	}

	return dbtx
}

func SetDefaults(db *sql.DB) {
	// https://www.alexedwards.net/blog/configuring-sqldb
	db.SetMaxOpenConns(25)
	db.SetMaxIdleConns(25)
	db.SetConnMaxLifetime(1 * time.Hour)
	db.SetConnMaxIdleTime(5 * time.Minute)
}
