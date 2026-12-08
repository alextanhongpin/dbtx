package txlock_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"sync"
	"time"

	_ "github.com/lib/pq"

	"github.com/alextanhongpin/dbtx"
	"github.com/alextanhongpin/dbtx/postgres/durable/repository"
	"github.com/alextanhongpin/dbtx/postgres/durable/txlock"
)

// errInsufficientFunds is a business rule failure, not a lock failure.
var errInsufficientFunds = errors.New("insufficient funds")

// Use case: serialize balance updates per account. "Read the balance, check
// it, write the new balance" races under READ COMMITTED: two concurrent
// withdrawals can both see 100 and both succeed. Taking an advisory lock on
// the account inside the transaction makes the check and the write one step;
// the lock is released when the transaction commits or rolls back.
//
// Transfers lock both accounts. WithLocks sorts the keys, so a transfer
// from A to B and one from B to A cannot deadlock.
func Example_accountBalance() {
	ctx := context.Background()
	sqlDB, err := sql.Open("postgres", os.Getenv("DATABASE_URL"))
	if err != nil {
		log.Fatal(err)
	}
	defer sqlDB.Close()
	if _, err := sqlDB.ExecContext(ctx, repository.Schema); err != nil {
		log.Fatal(err)
	}
	if _, err := sqlDB.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS ledger_accounts (
		id text PRIMARY KEY, balance int NOT NULL);
		INSERT INTO ledger_accounts VALUES ('acc-a', 100), ('acc-b', 100) ON CONFLICT DO NOTHING`); err != nil {
		log.Fatal(err)
	}
	atomic := dbtx.New(sqlDB)
	locks := txlock.New(atomic)

	// debit runs inside the caller's transaction (txCtx) and assumes the
	// account is locked.
	debit := func(txCtx context.Context, id string, amount int) error {
		var balance int
		if err := atomic.DBTx(txCtx).QueryRowContext(txCtx,
			`SELECT balance FROM ledger_accounts WHERE id = $1`, id).Scan(&balance); err != nil {
			return err
		}
		if balance < amount {
			return errInsufficientFunds
		}
		_, err := atomic.DBTx(txCtx).ExecContext(txCtx,
			`UPDATE ledger_accounts SET balance = balance - $2 WHERE id = $1`, id, amount)
		return err
	}
	credit := func(txCtx context.Context, id string, amount int) error {
		_, err := atomic.DBTx(txCtx).ExecContext(txCtx,
			`UPDATE ledger_accounts SET balance = balance + $2 WHERE id = $1`, id, amount)
		return err
	}
	withdraw := func(ctx context.Context, id string, amount int) error {
		// WithLock opens a transaction (or joins the one in ctx) holding the lock.
		return locks.WithLock(ctx, "account:"+id, txlock.Options{Wait: 5 * time.Second},
			func(txCtx context.Context) error { return debit(txCtx, id, amount) })
	}
	transfer := func(ctx context.Context, from, to string, amount int) error {
		return locks.WithLocks(ctx, []string{"account:" + from, "account:" + to}, txlock.Options{Wait: 5 * time.Second},
			func(txCtx context.Context) error {
				if err := debit(txCtx, from, amount); err != nil {
					return err
				}
				return credit(txCtx, to, amount)
			})
	}

	// Twenty concurrent withdrawals of 10 from a balance of 100.
	var (
		wg               sync.WaitGroup
		mu               sync.Mutex
		ok, insufficient int
	)
	for range 20 {
		wg.Go(func() {
			err := withdraw(ctx, "acc-a", 10)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				ok++
			case errors.Is(err, errInsufficientFunds):
				insufficient++
			default: // txlock.ErrContended after Wait, or a database error
				log.Fatal(err)
			}
		})
	}
	wg.Wait()
	fmt.Println("withdrawals succeeded:", ok, "rejected:", insufficient)

	// Opposite transfers at once: no deadlock, and no money created or lost.
	for i := range 20 {
		wg.Go(func() {
			from, to := "acc-a", "acc-b"
			if i%2 == 1 {
				from, to = to, from
			}
			if err := transfer(ctx, from, to, 7); err != nil && !errors.Is(err, errInsufficientFunds) {
				log.Fatal(err)
			}
		})
	}
	wg.Wait()
	var total int
	if err := sqlDB.QueryRowContext(ctx, `SELECT sum(balance) FROM ledger_accounts`).Scan(&total); err != nil {
		log.Fatal(err)
	}
	fmt.Println("total after transfers:", total)

	// Output:
	// withdrawals succeeded: 10 rejected: 10
	// total after transfers: 100
}

// Use case: inside a transaction you already run (for example one that also
// writes an audit row), lock an account only if nobody else holds it, and do
// something else when it is busy. Lock and TryLock join the transaction in
// ctx and run in a savepoint, so a failure to lock leaves the transaction
// usable: there is no dbtx.ErrRollbackOnly to deal with.
func ExampleLocker_TryLock() {
	ctx := context.Background()
	sqlDB, err := sql.Open("postgres", os.Getenv("DATABASE_URL"))
	if err != nil {
		log.Fatal(err)
	}
	defer sqlDB.Close()
	if _, err := sqlDB.ExecContext(ctx, repository.Schema); err != nil {
		log.Fatal(err)
	}
	atomic := dbtx.New(sqlDB)
	locks := txlock.New(atomic)

	// Another request holds account 42 for a moment.
	held, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- locks.WithLock(ctx, "account:42", txlock.Options{}, func(context.Context) error {
			close(held)
			<-release
			return nil
		})
	}()
	<-held

	err = atomic.RunInTx(ctx, func(txCtx context.Context) error {
		err := locks.TryLock(txCtx, txlock.StringKey("account:42"))
		fmt.Println("account:42 busy:", errors.Is(err, txlock.ErrContended))
		// The transaction is still usable after the failed lock.
		var one int
		return atomic.DBTx(txCtx).QueryRowContext(txCtx, `SELECT 1`).Scan(&one)
	})
	fmt.Println("transaction committed:", err == nil)
	close(release)
	if err := <-done; err != nil {
		log.Fatal(err)
	}

	// Lock and TryLock need a transaction; WithLock opens one for you.
	err = locks.Lock(ctx, txlock.Options{}, txlock.StringKey("account:42"))
	fmt.Println("Lock without a transaction:", errors.Is(err, txlock.ErrNotInTx))

	// Output:
	// account:42 busy: true
	// transaction committed: true
	// Lock without a transaction: true
}
