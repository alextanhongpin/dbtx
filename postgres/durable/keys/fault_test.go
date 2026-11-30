package keys_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alextanhongpin/dbtx"
	"github.com/alextanhongpin/dbtx/postgres/durable"
	"github.com/alextanhongpin/dbtx/postgres/durable/durabletest"
	"github.com/alextanhongpin/dbtx/postgres/durable/keys"
)

func setupFault(t *testing.T, cfg keys.Config) (*keys.Keys, *dbtx.DB, *durabletest.Faults) {
	t.Helper()
	sqlDB, faults := durabletest.NewFaultDB(t)
	db := dbtx.New(sqlDB)
	cfg.DB = db
	k, err := keys.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.DB().ExecContext(t.Context(), `CREATE TABLE payments (id serial, amount int)`); err != nil {
		t.Fatal(err)
	}
	return k, db, faults
}

// FM-7: the transaction holding the work and the stored response committed,
// but its acknowledgement was lost. Do reports the error; retrying with the
// same key replays the stored response without running the work again.
func TestDoLostCommitAck(t *testing.T) {
	ctx := t.Context()
	k, db, faults := setupFault(t, keys.Config{})
	var calls atomic.Int32
	fn := func(txCtx context.Context) (keys.Response, error) {
		calls.Add(1)
		_, err := db.DBTx(txCtx).ExecContext(txCtx, `INSERT INTO payments (amount) VALUES (10)`)
		return keys.Response{Status: 201, Body: json.RawMessage(`{"id":1}`)}, err
	}
	rule := faults.Arm(durabletest.Rule{Point: durabletest.Commit, Match: "name: SetKeyResponse ", Action: durabletest.LoseReply})
	if _, err := k.Do(ctx, req("k1", `{"amount": 10}`), fn); !errors.Is(err, durabletest.ErrInjected) || rule.Fired() != 1 {
		t.Fatalf("fired=%d err=%v", rule.Fired(), err)
	}
	resp, err := k.Do(ctx, req("k1", `{"amount": 10}`), fn)
	if err != nil || resp.Status != 201 {
		t.Fatalf("replay: %+v %v", resp, err)
	}
	var n int
	_ = db.DB().QueryRowContext(ctx, `SELECT count(*) FROM payments`).Scan(&n)
	if calls.Load() != 1 || n != 1 {
		t.Fatalf("fn ran %d times, %d payments", calls.Load(), n)
	}
}

// FM-8: the in-flight key's heartbeat connections drop. The claim is lost by
// its local deadline, before the key's lease expires; Complete is rejected;
// after expiry a retry acquires the key with a higher token.
func TestClaimHeartbeatConnectionDropped(t *testing.T) {
	ctx := t.Context()
	const ttl = time.Second
	k, db, faults := setupFault(t, keys.Config{InFlightTTL: ttl})
	rule := faults.Arm(durabletest.Rule{Point: durabletest.Statement, Match: "name: LeaseRenew ",
		Where: func(c durabletest.Call) bool { return !c.InTx }, Action: durabletest.KillBefore, Times: -1})
	start := time.Now()
	c, err := k.Begin(ctx, req("k1", `{}`))
	if err != nil || c.State != keys.Acquired {
		t.Fatalf("%+v %v", c, err)
	}
	<-c.Done()
	if elapsed := time.Since(start); elapsed >= ttl || !errors.Is(c.Err(), durable.ErrLeaseLost) || rule.Fired() < 1 {
		t.Fatalf("lost after %v: %v (heartbeats dropped=%d)", elapsed, c.Err(), rule.Fired())
	}
	err = db.RunInTx(ctx, func(txCtx context.Context) error {
		return c.Complete(txCtx, keys.Response{Status: 200})
	})
	if !errors.Is(err, durable.ErrLeaseLost) {
		t.Fatalf("Complete after loss: %v", err)
	}
	rule.Disarm()
	var next *keys.Claim
	deadline := time.Now().Add(10 * time.Second)
	for {
		next, err = k.Begin(ctx, req("k1", `{}`))
		if err != nil {
			t.Fatal(err)
		}
		if next.State == keys.Acquired || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if next.State != keys.Acquired || next.Token <= c.Token {
		t.Fatalf("retry: state=%s token=%d (lost token %d)", next.State, next.Token, c.Token)
	}
	if err := db.RunInTx(ctx, func(txCtx context.Context) error {
		return next.Complete(txCtx, keys.Response{Status: 200})
	}); err != nil {
		t.Fatal(err)
	}
}
