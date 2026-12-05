package dbtx

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"sync/atomic"
	"time"
)

var (
	// ErrOutOfTx is returned by RunInSubTx, and the panic value of Tx, when
	// ctx does not carry a transaction.
	ErrOutOfTx = errors.New("dbtx: running outside of transaction boundary")

	// ErrNotTransaction is an alias of ErrOutOfTx.
	//
	// Deprecated: use ErrOutOfTx.
	ErrNotTransaction = ErrOutOfTx

	// ErrRollbackOnly is returned by the outermost RunInTx when a nested
	// RunInTx that joined its transaction returned an error. The
	// transaction is rolled back, even if the outermost fn returned nil.
	ErrRollbackOnly = errors.New("dbtx: transaction was marked rollback-only by a nested RunInTx")

	// ErrIncompatibleTxOptions is returned by a nested RunInTx whose options
	// are stricter than those of the transaction it would join.
	ErrIncompatibleTxOptions = errors.New("dbtx: tx options are incompatible with the outer transaction")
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
	IsTx(ctx context.Context) bool

	RunInTx(ctx context.Context, fn func(txCtx context.Context) error, opts ...*sql.TxOptions) error
	RunInSubTx(ctx context.Context, fn func(txCtx context.Context) error) error
}

// Ensures the struct DB implements the interface.
var _ UnitOfWork = (*DB)(nil)

// poolKey is the context key of the transaction of a DB created by New: DBs
// that share a *sql.DB share the transaction.
type poolKey struct {
	db *sql.DB
}

// DB represents a unit of work.
type DB struct {
	id    string
	key   any  // context key of the transaction.
	named bool // key is ctxKey(id) rather than poolKey.
	db    *sql.DB
	dbtx  DBTX // db wrapped by fns, built once.
	fns   []func(DBTX) DBTX
}

// New returns a DB whose transactions are keyed on the *sql.DB: DBs created
// by New with the same *sql.DB join each other's transactions, and DBs with
// different *sql.DB never do.
//
// The fns wrap the *sql.DB returned by DB(), and every *sql.Tx started by
// RunInTx. They see the queries run by the caller and the SAVEPOINT
// statements of RunInSubTx, but not BEGIN, COMMIT or ROLLBACK.
func New(db *sql.DB, fns ...func(DBTX) DBTX) *DB {
	return &DB{
		id:   ID,
		key:  poolKey{db: db},
		db:   db,
		dbtx: apply(db, fns...),
		fns:  fns,
	}
}

// NewNamed returns a DB whose transactions are keyed on id: DBs created by
// NewNamed with the same id join each other's transactions, even if their
// *sql.DB differ. Use it to share a transaction by name, for example between
// packages that each hold their own DB.
func NewNamed(id string, db *sql.DB, fns ...func(DBTX) DBTX) *DB {
	d := New(db, fns...)
	d.setID(id)
	return d
}

// ID returns the id given to NewNamed, or ID for a DB created by New. It is
// also the id under which WithNamedTxOptions options are looked up.
func (d *DB) ID() string {
	return d.id
}

// SetID keys the DB's transactions on id, as NewNamed does. It is not safe to
// call concurrently with other methods.
//
// Deprecated: use NewNamed.
func (d *DB) SetID(id string) {
	d.setID(id)
}

func (d *DB) setID(id string) {
	d.id = id
	d.key = ctxKey(id)
	d.named = true
}

// DB returns the underlying *sql.DB as DBTX interface, to avoid the caller to
// init a new transaction.
// This also allows wrapping the *sql.DB with other implementations, such as
// recorder.
func (d *DB) DB() DBTX {
	return d.dbtx
}

// DBTx returns the transaction carried by ctx, or DB() if there is none.
func (d *DB) DBTx(ctx context.Context) DBTX {
	if t, ok := d.tx(ctx); ok {
		return t.Tx()
	}

	return d.DB()
}

// Tx returns the transaction carried by ctx. The return type is still a DBTX
// interface to avoid client from calling tx.Commit: only the outermost
// RunInTx commits.
// It panics with ErrOutOfTx if ctx does not carry a transaction.
func (d *DB) Tx(ctx context.Context) DBTX {
	t, ok := d.tx(ctx)
	if !ok {
		panic(ErrOutOfTx)
	}

	return t.Tx()
}

// IsTx reports whether ctx carries a transaction for this DB.
func (d *DB) IsTx(ctx context.Context) bool {
	_, ok := d.tx(ctx)
	return ok
}

// Unwrap returns the underlying *sql.DB.
func (d *DB) Unwrap() *sql.DB {
	return d.db
}

// RunInTx runs fn in a transaction and commits it if fn returns nil.
//
// The transaction is rolled back if fn returns an error, panics, or calls
// runtime.Goexit (for example via t.FailNow).
//
// opts, if given, are the options of the transaction (if several are given,
// the last non-nil one is used). They take precedence over options set on
// ctx with the deprecated WithTxOptions and WithNamedTxOptions.
//
// If ctx already carries a transaction for this DB, fn joins it instead of
// starting a new one, and only the outermost RunInTx commits or rolls back:
//   - If opts are stricter than the outer transaction's (read-write inside a
//     read-only transaction, or a higher isolation level), fn is not called
//     and ErrIncompatibleTxOptions is returned.
//   - If fn returns an error, the transaction is marked rollback-only: the
//     outermost RunInTx rolls back and returns ErrRollbackOnly, even if the
//     error was handled. Use RunInSubTx to recover from an error inside a
//     transaction.
//
// The ctx passed to fn carries the transaction and must not be used from
// several goroutines at once, since a *sql.Tx runs one statement at a time.
func (d *DB) RunInTx(ctx context.Context, fn func(context.Context) error, opts ...*sql.TxOptions) error {
	_, err := d.RunInTx2(ctx, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, fn(ctx)
	}, opts...)
	return err
}

// RunInSubTx runs fn inside a savepoint of the transaction carried by ctx.
// If fn returns an error, the work done by fn is rolled back to the
// savepoint, and so is any rollback-only mark set by a nested RunInTx inside
// fn, so the outer transaction can continue. It returns ErrOutOfTx if ctx
// does not carry a transaction.
//
// Savepoints need driver support: PostgreSQL, SQLite and MySQL (InnoDB)
// support them.
func (d *DB) RunInSubTx(ctx context.Context, fn func(context.Context) error) error {
	_, err := d.RunInSubTx2(ctx, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, fn(ctx)
	})
	return err
}

// RunInTx2 is RunInTx for a fn that returns a value.
func (d *DB) RunInTx2[T any](ctx context.Context, fn func(context.Context) (T, error), opts ...*sql.TxOptions) (T, error) {
	var zero T
	callOpts := lastTxOptions(opts)

	if t, ok := d.tx(ctx); ok {
		if err := t.checkTxOptions(callOpts); err != nil {
			return zero, err
		}

		res, err := fn(ctx)
		if err != nil {
			t.rollbackOnly.Store(true)
			return zero, err
		}
		return res, nil
	}

	txOpts := callOpts
	if txOpts == nil {
		txOpts = NamedTxOptions(ctx, d.id)
	}

	tx, err := d.db.BeginTx(ctx, txOpts)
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

	t := newTx(tx, d.fns, txOpts)
	res, err := fn(d.withTx(ctx, t))
	if err != nil {
		return zero, err
	}

	if t.rollbackOnly.Load() {
		return zero, ErrRollbackOnly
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
	t, ok := d.tx(ctx)
	if !ok {
		return zero, ErrOutOfTx
	}

	sp := t.nextSavepoint()
	dbtx := t.Tx()
	if _, err := dbtx.ExecContext(ctx, "SAVEPOINT "+sp); err != nil {
		return zero, err
	}

	rollbackOnly := t.rollbackOnly.Load()
	rollback := func() error {
		if err := rollbackToSavepoint(ctx, dbtx, sp); err != nil {
			return err
		}
		// The work that marked the tx rollback-only has been undone.
		t.rollbackOnly.Store(rollbackOnly)
		return nil
	}

	// Roll back to the savepoint if fn panics or calls runtime.Goexit.
	done := false
	defer func() {
		if !done {
			_ = rollback()
		}
	}()

	res, err := fn(ctx)
	done = true
	if err != nil {
		if rbErr := rollback(); rbErr != nil {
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

func (d *DB) tx(ctx context.Context) (*Tx, bool) {
	t, ok := ctx.Value(d.key).(*Tx)
	return t, ok
}

func (d *DB) withTx(ctx context.Context, t *Tx) context.Context {
	ctx = context.WithValue(ctx, d.key, t)
	if !d.named {
		// Lets the deprecated package-level IsTx and Value see it.
		ctx = context.WithValue(ctx, defaultKey{}, t)
	}

	return ctx
}

func lastTxOptions(opts []*sql.TxOptions) *sql.TxOptions {
	for i := len(opts) - 1; i >= 0; i-- {
		if opts[i] != nil {
			return opts[i]
		}
	}

	return nil
}

// Tx is the transaction stored in the context by RunInTx.
type Tx struct {
	tx           *sql.Tx
	dbtx         DBTX          // tx wrapped by the DB's fns, built once.
	opts         sql.TxOptions // effective options the tx was started with.
	sp           atomic.Uint64
	rollbackOnly atomic.Bool
}

func newTx(tx *sql.Tx, fns []func(DBTX) DBTX, opts *sql.TxOptions) *Tx {
	t := &Tx{
		tx:   tx,
		dbtx: apply(tx, fns...),
	}
	if opts != nil {
		t.opts = *opts
	}

	return t
}

// Tx returns the wrapped *sql.Tx.
func (t *Tx) Tx() DBTX {
	if t.dbtx == nil {
		return t.tx
	}

	return t.dbtx
}

// Unwrap returns the underlying *sql.Tx.
func (t *Tx) Unwrap() *sql.Tx {
	return t.tx
}

// nextSavepoint returns a savepoint name that is unique within the
// transaction.
func (t *Tx) nextSavepoint() string {
	return "sp_" + strconv.FormatUint(t.sp.Add(1), 10)
}

// checkTxOptions returns ErrIncompatibleTxOptions if opts are stricter than
// the options the transaction was started with.
func (t *Tx) checkTxOptions(opts *sql.TxOptions) error {
	if opts == nil {
		return nil
	}

	if !opts.ReadOnly && t.opts.ReadOnly {
		return fmt.Errorf("%w: read-write inside a read-only transaction", ErrIncompatibleTxOptions)
	}

	if opts.Isolation > t.opts.Isolation {
		return fmt.Errorf("%w: isolation level %s inside %s", ErrIncompatibleTxOptions, opts.Isolation, t.opts.Isolation)
	}

	return nil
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
