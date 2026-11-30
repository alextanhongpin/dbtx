package durabletest

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lib/pq"
)

// ErrInjected is wrapped by every error a fault rule produces.
var ErrInjected = errors.New("durabletest: injected connection failure")

// Point is the driver call a Rule intercepts.
type Point int

const (
	// Statement is an Exec or Query, inside or outside a transaction.
	Statement Point = iota + 1
	// Commit is a transaction's COMMIT.
	Commit
)

// Action is what a firing Rule does to the connection.
type Action int

const (
	// KillBefore drops the connection (TCP reset) before the statement or
	// COMMIT is sent: the server never sees it and rolls back any open
	// transaction.
	KillBefore Action = iota + 1
	// LoseReply lets the server run the statement or COMMIT and receives
	// its reply, then drops the connection and reports an error: the work
	// happened, but the caller cannot know it (FM-7, FM-8).
	LoseReply
)

// Call describes an intercepted driver call.
type Call struct {
	Point Point
	// Query is the statement text. sqlc queries start with
	// "-- name: <Query> :<kind>", so Rule.Match can name a generated query.
	Query string
	// TxQueries holds the statements run so far in the current transaction
	// (for Commit, all of them).
	TxQueries []string
	InTx      bool
}

// Rule selects calls and the fault to inject. A rule fires on the first
// Times matching calls (0 means once, negative means every match).
type Rule struct {
	Point Point
	// Match must occur in the statement (Statement) or in any statement of
	// the transaction being committed (Commit). Empty matches every call.
	Match string
	// Where, when set, must also accept the call.
	Where  func(Call) bool
	Action Action
	Times  int
	// OnFire, when set, runs just before the fault is applied.
	OnFire func(Call)
}

// Armed is a rule installed with Faults.Arm.
type Armed struct {
	rule   Rule
	fired  atomic.Int64
	off    atomic.Bool
	firedC chan struct{}
	once   sync.Once
}

// Fired reports how many times the rule fired.
func (a *Armed) Fired() int { return int(a.fired.Load()) }

// FiredC is closed when the rule first fires.
func (a *Armed) FiredC() <-chan struct{} { return a.firedC }

// Disarm stops the rule from firing again.
func (a *Armed) Disarm() { a.off.Store(true) }

func (a *Armed) matches(c Call) bool {
	r := a.rule
	if a.off.Load() || r.Point != c.Point {
		return false
	}
	if r.Match != "" {
		texts := []string{c.Query}
		if c.Point == Commit {
			texts = c.TxQueries
		}
		if !slices.ContainsFunc(texts, func(q string) bool { return strings.Contains(q, r.Match) }) {
			return false
		}
	}
	return r.Where == nil || r.Where(c)
}

// take reports whether the rule fires for this matching call.
func (a *Armed) take() bool {
	for {
		n := a.fired.Load()
		limit := int64(a.rule.Times)
		if limit == 0 {
			limit = 1
		}
		if limit > 0 && n >= limit {
			return false
		}
		if a.fired.CompareAndSwap(n, n+1) {
			a.once.Do(func() { close(a.firedC) })
			return true
		}
	}
}

// Faults holds the rules of a fault-injecting pool. It is safe for
// concurrent use; rules can be armed and disarmed while the pool is busy.
type Faults struct {
	mu    sync.Mutex
	rules []*Armed
	kills atomic.Int64
}

// Arm installs r and returns a handle to observe or disarm it.
func (f *Faults) Arm(r Rule) *Armed {
	if r.Point == 0 || r.Action == 0 {
		panic("durabletest: Rule needs Point and Action")
	}
	a := &Armed{rule: r, firedC: make(chan struct{})}
	f.mu.Lock()
	f.rules = append(f.rules, a)
	f.mu.Unlock()
	return a
}

// Reset disarms every rule.
func (f *Faults) Reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, a := range f.rules {
		a.Disarm()
	}
	f.rules = nil
}

// Kills reports how many connections the rules have dropped.
func (f *Faults) Kills() int { return int(f.kills.Load()) }

func (f *Faults) fire(c Call) (Action, bool) {
	f.mu.Lock()
	rules := slices.Clone(f.rules)
	f.mu.Unlock()
	for _, a := range rules {
		if a.matches(c) && a.take() {
			if a.rule.OnFire != nil {
				a.rule.OnFire(c)
			}
			return a.rule.Action, true
		}
	}
	return 0, false
}

// NewFaultDB is NewDB with every connection routed through a fault
// injector wrapping lib/pq. With no rule armed it behaves like NewDB.
func NewFaultDB(tb testing.TB) (*sql.DB, *Faults) {
	tb.Helper()
	dsn := NewDSN(tb)
	f := &Faults{}
	db, err := OpenFaultDB(dsn, f)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _ = db.Close() })
	return db, f
}

// OpenFaultDB opens dsn through a fault injector governed by f.
func OpenFaultDB(dsn string, f *Faults) (*sql.DB, error) {
	c, err := pq.NewConnector(dsn)
	if err != nil {
		return nil, err
	}
	c.Dialer(dialer{})
	db := sql.OpenDB(&connector{pq: c, faults: f})
	db.SetMaxOpenConns(20)
	return db, nil
}

type socketKey struct{}

// dialer records the socket of the connection being opened, so a rule can
// reset it. Cancel requests dial with other contexts and are not recorded.
type dialer struct{}

func (dialer) Dial(network, address string) (net.Conn, error) {
	return net.Dial(network, address)
}

func (dialer) DialTimeout(network, address string, timeout time.Duration) (net.Conn, error) {
	return net.DialTimeout(network, address, timeout)
}

func (dialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	var d net.Dialer
	c, err := d.DialContext(ctx, network, address)
	if slot, ok := ctx.Value(socketKey{}).(*net.Conn); ok && err == nil {
		*slot = c
	}
	return c, err
}

type connector struct {
	pq     *pq.Connector
	faults *Faults
}

func (c *connector) Driver() driver.Driver { return c.pq.Driver() }

func (c *connector) Connect(ctx context.Context) (driver.Conn, error) {
	var sock net.Conn
	inner, err := c.pq.Connect(context.WithValue(ctx, socketKey{}, &sock))
	if err != nil {
		return nil, err
	}
	return &conn{inner: inner, sock: sock, faults: c.faults}, nil
}

// conn wraps one lib/pq connection. database/sql uses a connection from one
// goroutine at a time.
type conn struct {
	inner  driver.Conn
	sock   net.Conn
	faults *Faults

	broken    atomic.Bool
	inTx      bool
	txQueries []string
}

// kill resets the socket without a protocol goodbye, as a crash or network
// drop would, and makes the pool discard the connection.
func (c *conn) kill() {
	if c.broken.Swap(true) {
		return
	}
	c.faults.kills.Add(1)
	if tcp, ok := c.sock.(*net.TCPConn); ok {
		_ = tcp.SetLinger(0)
	}
	if c.sock != nil {
		_ = c.sock.Close()
	}
	_ = c.inner.Close()
}

func (c *conn) call(p Point, query string) Call {
	return Call{Point: p, Query: query, TxQueries: slices.Clone(c.txQueries), InTx: c.inTx}
}

func injected(c Call, a Action) error {
	what := "statement"
	if c.Point == Commit {
		what = "COMMIT"
	}
	if a == KillBefore {
		return fmt.Errorf("%w: connection killed before %s was sent", ErrInjected, what)
	}
	return fmt.Errorf("%w: connection lost after the server ran %s", ErrInjected, what)
}

func (c *conn) Prepare(query string) (driver.Stmt, error) {
	return nil, errors.New("durabletest: Prepare is not supported by the fault driver")
}

func (c *conn) Close() error {
	if c.broken.Load() {
		return nil
	}
	return c.inner.Close()
}

func (c *conn) Begin() (driver.Tx, error) {
	return c.BeginTx(context.Background(), driver.TxOptions{})
}

func (c *conn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if c.broken.Load() {
		return nil, driver.ErrBadConn
	}
	tx, err := c.inner.(driver.ConnBeginTx).BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	c.inTx, c.txQueries = true, nil
	return &faultTx{c: c, inner: tx}, nil
}

func (c *conn) statement(query string, run func() error) error {
	if c.broken.Load() {
		return driver.ErrBadConn
	}
	call := c.call(Statement, query)
	if c.inTx {
		c.txQueries = append(c.txQueries, query)
	}
	action, fired := c.faults.fire(call)
	if fired && action == KillBefore {
		c.kill()
		return injected(call, action)
	}
	if err := run(); err != nil {
		return err
	}
	if fired {
		c.kill()
		return injected(call, action)
	}
	return nil
}

func (c *conn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	var res driver.Result
	err := c.statement(query, func() error {
		var err error
		res, err = c.inner.(driver.ExecerContext).ExecContext(ctx, query, args)
		return err
	})
	return res, err
}

func (c *conn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	var rows *bufferedRows
	err := c.statement(query, func() error {
		r, err := c.inner.(driver.QueryerContext).QueryContext(ctx, query, args)
		if err != nil {
			return err
		}
		// Read the whole reply so LoseReply drops it only after the server
		// finished the statement.
		rows, err = buffer(r)
		return err
	})
	if err != nil {
		return nil, err
	}
	return rows, nil
}

func (c *conn) CheckNamedValue(nv *driver.NamedValue) error {
	if ch, ok := c.inner.(driver.NamedValueChecker); ok {
		return ch.CheckNamedValue(nv)
	}
	return driver.ErrSkip
}

func (c *conn) Ping(ctx context.Context) error {
	if c.broken.Load() {
		return driver.ErrBadConn
	}
	return c.inner.(driver.Pinger).Ping(ctx)
}

func (c *conn) ResetSession(ctx context.Context) error {
	if c.broken.Load() {
		return driver.ErrBadConn
	}
	return c.inner.(driver.SessionResetter).ResetSession(ctx)
}

func (c *conn) IsValid() bool {
	return !c.broken.Load() && c.inner.(driver.Validator).IsValid()
}

type faultTx struct {
	c     *conn
	inner driver.Tx
}

func (t *faultTx) Commit() error {
	c := t.c
	defer func() { c.inTx, c.txQueries = false, nil }()
	if c.broken.Load() {
		return driver.ErrBadConn
	}
	call := c.call(Commit, "COMMIT")
	action, fired := c.faults.fire(call)
	if fired && action == KillBefore {
		c.kill()
		return injected(call, action)
	}
	if err := t.inner.Commit(); err != nil {
		return err
	}
	if fired {
		c.kill()
		return injected(call, action)
	}
	return nil
}

func (t *faultTx) Rollback() error {
	c := t.c
	defer func() { c.inTx, c.txQueries = false, nil }()
	if c.broken.Load() {
		return driver.ErrBadConn
	}
	return t.inner.Rollback()
}

// bufferedRows holds a fully read result set.
type bufferedRows struct {
	cols []string
	rows [][]driver.Value
	next int
}

func buffer(r driver.Rows) (*bufferedRows, error) {
	defer r.Close()
	b := &bufferedRows{cols: r.Columns()}
	for {
		dest := make([]driver.Value, len(b.cols))
		err := r.Next(dest)
		if errors.Is(err, io.EOF) {
			return b, nil
		}
		if err != nil {
			return nil, err
		}
		for i, v := range dest {
			if bs, ok := v.([]byte); ok {
				dest[i] = slices.Clone(bs)
			}
		}
		b.rows = append(b.rows, dest)
	}
}

func (b *bufferedRows) Columns() []string { return b.cols }
func (b *bufferedRows) Close() error      { return nil }
func (b *bufferedRows) Next(dest []driver.Value) error {
	if b.next >= len(b.rows) {
		return io.EOF
	}
	copy(dest, b.rows[b.next])
	b.next++
	return nil
}
