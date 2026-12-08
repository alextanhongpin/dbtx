package lease_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"time"

	_ "github.com/lib/pq"

	"github.com/alextanhongpin/dbtx"
	"github.com/alextanhongpin/dbtx/postgres/durable/lease"
	"github.com/alextanhongpin/dbtx/postgres/durable/repository"
)

// Use case: every replica of a service runs the same "close yesterday's
// invoices" loop, but only one may do the work at a time (a leader-only
// cron). Each replica calls TryActivity on the same key: one gets the lease
// and runs, the others get ErrContended and try again on their next tick.
// The lease heartbeats while the work runs and is released when it returns;
// if the holder dies, it expires after LeaseDuration and another replica
// takes over.
//
// The final write runs in RunInFencedTx, which commits only while this
// replica still holds the lease, so a replica that stalled past its lease
// (GC pause, network partition) cannot write after its successor started.
func Example_singletonWorker() {
	ctx := context.Background()
	sqlDB, err := sql.Open("postgres", os.Getenv("DATABASE_URL"))
	if err != nil {
		log.Fatal(err)
	}
	defer sqlDB.Close()
	if _, err := sqlDB.ExecContext(ctx, repository.Schema); err != nil {
		log.Fatal(err)
	}
	if _, err := sqlDB.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS invoice_runs (
		day date PRIMARY KEY, closed_by text NOT NULL)`); err != nil {
		log.Fatal(err)
	}
	atomic := dbtx.New(sqlDB)
	locker, err := lease.New(lease.Config{
		DB:            atomic,
		Namespace:     "cron",           // required; keys are unique per namespace
		LeaseDuration: 30 * time.Second, // heartbeat every 10s while fn runs
	})
	if err != nil {
		log.Fatal(err)
	}

	// One tick of the loop each replica runs, e.g. every minute.
	tick := func(ctx context.Context, replica string, work func()) error {
		return locker.TryActivity(ctx, "close-invoices", func(ctx context.Context, l lease.Lease) error {
			// ctx is cancelled if the lease is lost; long work should watch it.
			work()
			return l.RunInFencedTx(ctx, func(txCtx context.Context) error {
				_, err := atomic.DBTx(txCtx).ExecContext(txCtx,
					`INSERT INTO invoice_runs (day, closed_by) VALUES ('2026-12-07', $1) ON CONFLICT (day) DO NOTHING`, replica)
				return err
			})
		})
	}

	// Replica A is busy closing invoices when replica B's tick fires.
	started, finish := make(chan struct{}), make(chan struct{})
	doneA := make(chan error, 1)
	go func() {
		doneA <- tick(ctx, "replica-a", func() { close(started); <-finish })
	}()
	<-started
	err = tick(ctx, "replica-b", func() {})
	fmt.Println("replica-b while replica-a runs: contended =", errors.Is(err, lease.ErrContended))
	close(finish)
	fmt.Println("replica-a:", <-doneA)

	// The lease was released when A's function returned, so B's next tick runs.
	fmt.Println("replica-b next tick:", tick(ctx, "replica-b", func() {}))

	// Activities hold no transaction while they run, so they refuse to start
	// inside one: the work would block the transaction for its whole length.
	err = atomic.RunInTx(ctx, func(txCtx context.Context) error {
		return tick(txCtx, "replica-c", func() {})
	})
	fmt.Println("inside a transaction:", errors.Is(err, lease.ErrTxInContext))

	var by string
	if err := sqlDB.QueryRowContext(ctx, `SELECT closed_by FROM invoice_runs`).Scan(&by); err != nil {
		log.Fatal(err)
	}
	fmt.Println("closed by:", by)

	// Output:
	// replica-b while replica-a runs: contended = true
	// replica-a: <nil>
	// replica-b next tick: <nil>
	// inside a transaction: true
	// closed by: replica-a
}

// Use case: a worker holds a lease on a report and writes the result to a
// table outside RunInFencedTx (or to another store). A worker that paused past
// its lease may wake up after a successor wrote a newer result; the fencing
// token stops its stale write. Every acquisition gets a larger token; the
// resource row keeps the largest token it has seen and refuses smaller ones.
func ExampleCheckFenced() {
	ctx := context.Background()
	sqlDB, err := sql.Open("postgres", os.Getenv("DATABASE_URL"))
	if err != nil {
		log.Fatal(err)
	}
	defer sqlDB.Close()
	if _, err := sqlDB.ExecContext(ctx, repository.Schema); err != nil {
		log.Fatal(err)
	}
	if _, err := sqlDB.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS fenced_reports (
		id text PRIMARY KEY, body text NOT NULL, lock_token bigint NOT NULL DEFAULT 0);
		INSERT INTO fenced_reports (id, body) VALUES ('weekly', '') ON CONFLICT DO NOTHING`); err != nil {
		log.Fatal(err)
	}
	atomic := dbtx.New(sqlDB)
	locker, err := lease.New(lease.Config{DB: atomic, Namespace: "reports"})
	if err != nil {
		log.Fatal(err)
	}

	write := func(token int64, body string) error {
		return lease.CheckFenced(sqlDB.ExecContext(ctx,
			`UPDATE fenced_reports SET body = $2, lock_token = $3 WHERE id = $1 AND lock_token <= $3`,
			"weekly", body, token))
	}

	// Worker 1 acquires, then stalls; its lease ends (simulated by Release).
	old, err := locker.TryAcquire(ctx, "weekly")
	if err != nil {
		log.Fatal(err)
	}
	if err := old.Release(ctx); err != nil {
		log.Fatal(err)
	}
	// Worker 2 takes over and writes with its newer token.
	cur, err := locker.TryAcquire(ctx, "weekly")
	if err != nil {
		log.Fatal(err)
	}
	defer cur.Release(ctx)
	fmt.Println("newer token:", cur.Token() > old.Token())
	fmt.Println("worker 2 writes:", write(cur.Token(), "v2"))
	// Worker 1 wakes up and tries to write its stale result.
	err = write(old.Token(), "v1")
	fmt.Println("worker 1 writes:", errors.Is(err, lease.ErrStaleToken))

	// Output:
	// newer token: true
	// worker 2 writes: <nil>
	// worker 1 writes: true
}
