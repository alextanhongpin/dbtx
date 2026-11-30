package lease_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alextanhongpin/dbtx"
	"github.com/alextanhongpin/dbtx/postgres/durable"
	"github.com/alextanhongpin/dbtx/postgres/durable/durabletest"
	"github.com/alextanhongpin/dbtx/postgres/durable/lease"
)

// Tests against a real PostgreSQL through the fault-injecting driver: the
// connection is dropped at a chosen statement or COMMIT. fault_test.go
// covers the same edges with a fake driver and a fake clock.

func newFaultLockerDB(t *testing.T, cfg lease.Config) (*lease.Locker, *dbtx.DB, *durabletest.Faults) {
	t.Helper()
	sqlDB, faults := durabletest.NewFaultDB(t)
	cfg.DB = dbtx.New(sqlDB)
	l, db := newLocker(t, cfg)
	return l, db, faults
}

// FM-7: the fenced transaction committed but the acknowledgement was lost.
// RunInFencedTx reports TxUnknown (not TxRolledBack), and re-reading shows
// the write.
func TestFencedTxLostCommitAck(t *testing.T) {
	ctx := t.Context()
	l, db, faults := newFaultLockerDB(t, lease.Config{})
	mustExec(t, db, `CREATE TABLE account (id int PRIMARY KEY, owner text)`)
	mustExec(t, db, `INSERT INTO account (id) VALUES (1)`)
	faults.Arm(durabletest.Rule{Point: durabletest.Commit, Match: "name: LockResourceLease ", Action: durabletest.LoseReply})
	err := l.RunInFencedTx(ctx, "account:1", func(txCtx context.Context, _ lease.Lease) error {
		_, err := db.DBTx(txCtx).ExecContext(txCtx, `UPDATE account SET owner = 'a' WHERE id = 1`)
		return err
	})
	var outcome *durable.TxOutcomeError
	if !errors.As(err, &outcome) || outcome.Outcome != durable.TxUnknown || !errors.Is(err, durabletest.ErrInjected) {
		t.Fatalf("want TxUnknown, got %v", err)
	}
	var owner string
	if err := db.DB().QueryRowContext(ctx, `SELECT owner FROM account WHERE id = 1`).Scan(&owner); err != nil || owner != "a" {
		t.Fatalf("owner = %q, %v", owner, err)
	}
	// The lease was released after the commit, so the key is free again.
	b, err := l.TryAcquire(ctx, "account:1")
	if err != nil {
		t.Fatal(err)
	}
	_ = b.Release(ctx)
}

// FM-8: every heartbeat connection drops, before the renewal is sent or after
// the server applied it. The local deadline is not extended, so the activity
// is cancelled with ErrLeaseLost before the granted lease could expire. With
// a lost reply the server did renew: a successor is still shut out, which is
// why an unacknowledged renewal cannot be trusted either way.
func TestActivityHeartbeatConnectionDropped(t *testing.T) {
	for name, action := range map[string]durabletest.Action{"kill": durabletest.KillBefore, "lost-reply": durabletest.LoseReply} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			const ttl = time.Second
			l, _, faults := newFaultLockerDB(t, lease.Config{LeaseDuration: ttl})
			rule := faults.Arm(durabletest.Rule{Point: durabletest.Statement, Match: "name: RenewResourceLease ",
				Action: action, Times: -1})
			var elapsed time.Duration
			var contended error
			err := l.Activity(ctx, "job", func(ctx context.Context, _ lease.Lease) error {
				start := time.Now()
				<-ctx.Done()
				elapsed = time.Since(start)
				_, contended = l.TryAcquire(context.WithoutCancel(ctx), "job")
				return nil
			})
			if !errors.Is(err, lease.ErrLeaseLost) || rule.Fired() < 1 {
				t.Fatalf("err=%v heartbeats dropped=%d", err, rule.Fired())
			}
			if elapsed >= ttl {
				t.Fatalf("cancelled after %v, not before the %v lease", elapsed, ttl)
			}
			if action == durabletest.LoseReply && !errors.Is(contended, lease.ErrContended) {
				t.Fatalf("lost renewal was not applied by the server: %v", contended)
			}
		})
	}
}

// A single dropped heartbeat is survivable: the next one renews in time.
func TestActivityHeartbeatDroppedOnce(t *testing.T) {
	ctx := t.Context()
	const ttl = 1200 * time.Millisecond
	l, _, faults := newFaultLockerDB(t, lease.Config{LeaseDuration: ttl})
	rule := faults.Arm(durabletest.Rule{Point: durabletest.Statement, Match: "name: RenewResourceLease ",
		Action: durabletest.KillBefore})
	err := l.Activity(ctx, "job", func(ctx context.Context, _ lease.Lease) error {
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-time.After(ttl + ttl/2):
			return nil
		}
	})
	if err != nil || rule.Fired() != 1 {
		t.Fatalf("err=%v fired=%d", err, rule.Fired())
	}
}

// A release whose reply was lost is reported and can be retried; the retry
// is harmless whether or not the first one took effect.
func TestReleaseLostReplyRetried(t *testing.T) {
	ctx := t.Context()
	l, _, faults := newFaultLockerDB(t, lease.Config{})
	a, err := l.TryAcquire(ctx, "k")
	if err != nil {
		t.Fatal(err)
	}
	faults.Arm(durabletest.Rule{Point: durabletest.Statement, Match: "name: ReleaseResourceLease ", Action: durabletest.LoseReply})
	if err := a.Release(ctx); !errors.Is(err, durabletest.ErrInjected) {
		t.Fatal(err)
	}
	b, err := l.TryAcquire(ctx, "k") // the server did release
	if err != nil {
		t.Fatal(err)
	}
	defer b.Release(ctx)
	if err := a.Release(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := l.TryAcquire(ctx, "k"); !errors.Is(err, lease.ErrContended) {
		t.Fatalf("retried release cleared the successor: %v", err)
	}
}
