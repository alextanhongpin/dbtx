package jobs_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alextanhongpin/dbtx"
	"github.com/alextanhongpin/dbtx/postgres/durable"
	"github.com/alextanhongpin/dbtx/postgres/durable/durabletest"
	"github.com/alextanhongpin/dbtx/postgres/durable/jobs"
)

// Fault-driver tests: connections dropped at chosen statements (FM-7, FM-8,
// FM-18). Rules match sqlc query names ("name: X ").

func newFaultEnv(t *testing.T, kinds ...string) (*env, *durabletest.Faults) {
	t.Helper()
	sqlDB, faults := durabletest.NewFaultDB(t)
	db := dbtx.New(sqlDB)
	c, err := jobs.NewClient(jobs.Config{DB: db, Kinds: kinds})
	if err != nil {
		t.Fatal(err)
	}
	return &env{db: db, client: c}, faults
}

// eventually polls cond every 20ms for up to 10s.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func outsideTx(c durabletest.Call) bool { return !c.InTx }

// FM-18: Submit writes the idempotency key and the execution in one
// transaction. Killing the connection between the two statements, or after
// the second ran but before COMMIT, leaves neither row; a retry creates the
// execution. A lost COMMIT acknowledgement (FM-7) leaves both, and the retry
// finds the stored execution instead of creating a second one.
func TestSubmitKilledBetweenStatements(t *testing.T) {
	for _, action := range []durabletest.Action{durabletest.KillBefore, durabletest.LoseReply} {
		t.Run(map[durabletest.Action]string{durabletest.KillBefore: "kill", durabletest.LoseReply: "lost-reply"}[action], func(t *testing.T) {
			ctx := t.Context()
			e, faults := newFaultEnv(t, "email")
			rule := faults.Arm(durabletest.Rule{Point: durabletest.Statement, Match: "name: InsertExecution ", Action: action})
			req := jobs.SubmitRequest{Kind: "email", Key: "k1", Payload: map[string]int{"user": 1}}
			if _, err := e.client.Submit(ctx, req); !errors.Is(err, durabletest.ErrInjected) || rule.Fired() != 1 {
				t.Fatalf("fired=%d err=%v", rule.Fired(), err)
			}
			if n := e.count(t, `SELECT count(*) FROM durable.idempotency_keys`); n != 0 {
				t.Fatalf("key rows = %d", n)
			}
			if n := e.count(t, `SELECT count(*) FROM durable.executions`); n != 0 {
				t.Fatalf("execution rows = %d", n)
			}
			s, err := e.client.Submit(ctx, req)
			if err != nil || !s.Created {
				t.Fatalf("retry: %+v %v", s, err)
			}
		})
	}
	t.Run("lost-commit-ack", func(t *testing.T) {
		ctx := t.Context()
		e, faults := newFaultEnv(t, "email")
		faults.Arm(durabletest.Rule{Point: durabletest.Commit, Match: "name: InsertExecution ", Action: durabletest.LoseReply})
		req := jobs.SubmitRequest{Kind: "email", Key: "k1", Payload: map[string]int{"user": 1}}
		if _, err := e.client.Submit(ctx, req); !errors.Is(err, durabletest.ErrInjected) {
			t.Fatal(err)
		}
		s, err := e.client.Submit(ctx, req)
		if err != nil || s.Created || s.Status != jobs.StatusPending {
			t.Fatalf("retry: %+v %v", s, err)
		}
		if n := e.count(t, `SELECT count(*) FROM durable.executions`); n != 1 {
			t.Fatalf("execution rows = %d", n)
		}
	})
	t.Run("joined-tx", func(t *testing.T) {
		// Joined to the caller's transaction, the kill rolls back the
		// caller's writes too.
		ctx := t.Context()
		e, faults := newFaultEnv(t, "email")
		e.exec(t, `CREATE TABLE orders (id int)`)
		faults.Arm(durabletest.Rule{Point: durabletest.Statement, Match: "name: InsertExecution ", Action: durabletest.KillBefore})
		err := e.db.RunInTx(ctx, func(txCtx context.Context) error {
			if _, err := e.db.DBTx(txCtx).ExecContext(txCtx, `INSERT INTO orders VALUES (1)`); err != nil {
				return err
			}
			_, err := e.client.Submit(txCtx, jobs.SubmitRequest{Kind: "email", Key: "order-1"})
			return err
		})
		if !errors.Is(err, durabletest.ErrInjected) {
			t.Fatal(err)
		}
		if n := e.count(t, `SELECT (SELECT count(*) FROM orders) + (SELECT count(*) FROM durable.executions) + (SELECT count(*) FROM durable.idempotency_keys)`); n != 0 {
			t.Fatalf("rows left = %d", n)
		}
	})
}

// FM-7: the COMMIT that records success is applied but its acknowledgement
// is lost. The execution stays succeeded with its first output, is not run
// again, and a second completion by the same attempt is accepted as a no-op.
func TestCompleteAfterLostCommitAck(t *testing.T) {
	lostAck := durabletest.Rule{Point: durabletest.Commit, Match: "name: SetExecutionFinished ", Action: durabletest.LoseReply}

	t.Run("activity", func(t *testing.T) {
		ctx := t.Context()
		e, faults := newFaultEnv(t, "x")
		w := e.worker(t, jobs.WorkerConfig{})
		var calls atomic.Int32
		_ = w.Register("x", func(context.Context, *jobs.Execution) (jobs.Result, error) {
			calls.Add(1)
			return jobs.Done("ok"), nil
		}, jobs.KindOptions{})
		rule := faults.Arm(lostAck)
		s, _ := e.client.Submit(ctx, jobs.SubmitRequest{Kind: "x"})
		drain(t, w)
		j, _ := e.client.Get(ctx, s.ID)
		if rule.Fired() != 1 || j.Status != jobs.StatusSucceeded || j.Attempts != 1 || string(j.Output) != `"ok"` || calls.Load() != 1 {
			t.Fatalf("fired=%d calls=%d %+v output=%s", rule.Fired(), calls.Load(), j, j.Output)
		}
	})

	t.Run("finalize-then-done", func(t *testing.T) {
		// Finalize reports TxUnknown. Its writes committed once; trying
		// again is fenced out; returning Done afterwards is the idempotent
		// "already succeeded with my token" path and keeps the first output.
		ctx := t.Context()
		e, faults := newFaultEnv(t, "x")
		e.exec(t, `CREATE TABLE effects (id serial, what text)`)
		w := e.worker(t, jobs.WorkerConfig{})
		var first, second error
		_ = w.Register("x", func(ctx context.Context, x *jobs.Execution) (jobs.Result, error) {
			fin := func(txCtx context.Context) (any, error) {
				_, err := e.db.DBTx(txCtx).ExecContext(txCtx, `INSERT INTO effects (what) VALUES ('finalize')`)
				return "finalized", err
			}
			first = x.Finalize(ctx, fin)
			second = x.Finalize(ctx, fin)
			return jobs.Done("done"), nil
		}, jobs.KindOptions{})
		faults.Arm(lostAck)
		s, _ := e.client.Submit(ctx, jobs.SubmitRequest{Kind: "x"})
		drain(t, w)
		var outcome *durable.TxOutcomeError
		if !errors.As(first, &outcome) || outcome.Outcome != durable.TxUnknown || !errors.Is(first, durabletest.ErrInjected) {
			t.Fatalf("first Finalize: %v", first)
		}
		if !errors.As(second, &outcome) || outcome.Outcome != durable.TxRolledBack || !errors.Is(second, durable.ErrLeaseLost) {
			t.Fatalf("second Finalize: %v", second)
		}
		j, _ := e.client.Get(ctx, s.ID)
		if j.Status != jobs.StatusSucceeded || j.Attempts != 1 || string(j.Output) != `"finalized"` {
			t.Fatalf("%+v output=%s", j, j.Output)
		}
		if n := e.count(t, `SELECT count(*) FROM effects`); n != 1 {
			t.Fatalf("effects = %d", n)
		}
	})

	t.Run("tx-mode", func(t *testing.T) {
		// The final step's writes and the completion commit together: once.
		ctx := t.Context()
		e, faults := newFaultEnv(t, "x")
		e.exec(t, `CREATE TABLE effects (id serial, what text)`)
		w := e.worker(t, jobs.WorkerConfig{LeaseDuration: 200 * time.Millisecond})
		_ = w.Register("x", func(ctx context.Context, x *jobs.Execution) (jobs.Result, error) {
			_, err := e.db.DBTx(ctx).ExecContext(ctx, `INSERT INTO effects (what) VALUES ('step')`)
			return jobs.Done("ok"), err
		}, jobs.KindOptions{Mode: jobs.ModeTx})
		faults.Arm(lostAck)
		s, _ := e.client.Submit(ctx, jobs.SubmitRequest{Kind: "x"})
		drain(t, w)
		time.Sleep(300 * time.Millisecond) // past the lease: nothing to reclaim
		drain(t, w)
		j, _ := e.client.Get(ctx, s.ID)
		if j.Status != jobs.StatusSucceeded || j.Attempts != 1 || e.count(t, `SELECT count(*) FROM effects`) != 1 {
			t.Fatalf("%+v effects=%d", j, e.count(t, `SELECT count(*) FROM effects`))
		}
	})
}

// FM-7 on a checkpoint: the tx-mode step that saved the checkpoint committed
// but the worker never heard. The next attempt, after the lease expires,
// resumes from that checkpoint; the step's side effect happened once.
func TestCheckpointAfterLostCommitAck(t *testing.T) {
	ctx := t.Context()
	e, faults := newFaultEnv(t, "x")
	e.exec(t, `CREATE TABLE effects (id serial, what text)`)
	w := e.worker(t, jobs.WorkerConfig{LeaseDuration: 200 * time.Millisecond})
	_ = w.Register("x", stepHandler(e.db, nil), jobs.KindOptions{Mode: jobs.ModeTx})
	rule := faults.Arm(durabletest.Rule{Point: durabletest.Commit, Match: "name: SaveCheckpoint ", Action: durabletest.LoseReply})
	s, _ := e.client.Submit(ctx, jobs.SubmitRequest{Kind: "x"})
	if _, err := w.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if j, _ := e.client.Get(ctx, s.ID); rule.Fired() != 1 || j.Status != jobs.StatusRunning || j.CheckpointName != "one" {
		t.Fatalf("fired=%d %+v", rule.Fired(), j)
	}
	eventually(t, "success", func() bool {
		drain(t, w)
		j, _ := e.client.Get(ctx, s.ID)
		return j.Status == jobs.StatusSucceeded
	})
	j, _ := e.client.Get(ctx, s.ID)
	if j.Attempts != 2 {
		t.Fatalf("%+v", j)
	}
	assertEffectsOnce(t, e)
}

// stepHandler is a three-step tx-mode handler: each step records its side
// effect in the step transaction. inStep, when set, runs inside each step
// after the side effect.
func stepHandler(db *dbtx.DB, inStep func(ctx context.Context, step string)) jobs.Handler {
	return func(ctx context.Context, x *jobs.Execution) (jobs.Result, error) {
		name, _ := x.Checkpoint()
		step := map[string]string{"": "one", "one": "two", "two": "three"}[name]
		if step == "" {
			return jobs.Result{}, durable.Permanent(errors.New("unknown checkpoint " + name))
		}
		if _, err := db.DBTx(ctx).ExecContext(ctx, `INSERT INTO effects (what) VALUES ($1)`, step); err != nil {
			return jobs.Result{}, err
		}
		if inStep != nil {
			inStep(ctx, step)
		}
		if step == "three" {
			return jobs.Done("done"), nil
		}
		return jobs.Next(step, nil), nil
	}
}

func assertEffectsOnce(t *testing.T, e *env) {
	t.Helper()
	rows, err := e.db.DB().QueryContext(t.Context(), `SELECT what FROM effects ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var s string
		_ = rows.Scan(&s)
		got = append(got, s)
	}
	if len(got) != 3 || got[0] != "one" || got[1] != "two" || got[2] != "three" {
		t.Fatalf("effects = %v, want [one two three] once each", got)
	}
}

// FM-8: every heartbeat connection drops, either before the renewal reaches
// the server or after the server applied it. The outcome is unknown, so the
// local deadline is not extended: the handler is cancelled with
// ErrLeaseLost before the lease it was granted could have expired. Once
// connections recover the execution is retried and succeeds.
func TestHeartbeatConnectionDropped(t *testing.T) {
	for _, action := range []durabletest.Action{durabletest.KillBefore, durabletest.LoseReply} {
		t.Run(map[durabletest.Action]string{durabletest.KillBefore: "kill", durabletest.LoseReply: "lost-reply"}[action], func(t *testing.T) {
			ctx := t.Context()
			const ttl = time.Second
			e, faults := newFaultEnv(t, "x")
			w := e.worker(t, jobs.WorkerConfig{LeaseDuration: ttl})
			var (
				cause   atomic.Value
				elapsed atomic.Int64
			)
			_ = w.Register("x", func(ctx context.Context, x *jobs.Execution) (jobs.Result, error) {
				if x.Attempt > 1 {
					return jobs.Done("ok"), nil
				}
				start := time.Now()
				<-ctx.Done()
				elapsed.Store(int64(time.Since(start)))
				cause.Store(context.Cause(ctx))
				return jobs.Result{}, context.Cause(ctx)
			}, jobs.KindOptions{})
			rule := faults.Arm(durabletest.Rule{Point: durabletest.Statement, Match: "name: LeaseRenew ",
				Where: outsideTx, Action: action, Times: -1})
			s, _ := e.client.Submit(ctx, jobs.SubmitRequest{Kind: "x"})
			if _, err := w.RunOnce(ctx); err != nil {
				t.Fatal(err)
			}
			got, _ := cause.Load().(error)
			if !errors.Is(got, durable.ErrLeaseLost) || rule.Fired() < 1 {
				t.Fatalf("cause=%v heartbeats dropped=%d", got, rule.Fired())
			}
			if d := time.Duration(elapsed.Load()); d >= ttl {
				t.Fatalf("handler cancelled after %v, not before the %v lease", d, ttl)
			}
			if action == durabletest.LoseReply {
				// The server did extend the lease; the worker could not know.
				if n := e.count(t, `SELECT count(*) FROM durable.executions WHERE lease_expires_at > now()`); n != 1 {
					t.Fatalf("lost renewal not applied by the server")
				}
			}
			rule.Disarm()
			eventually(t, "retry", func() bool {
				drain(t, w)
				j, _ := e.client.Get(ctx, s.ID)
				return j.Status == jobs.StatusSucceeded
			})
			if j, _ := e.client.Get(ctx, s.ID); j.Attempts != 2 {
				t.Fatalf("%+v", j)
			}
		})
	}
}

// A single dropped heartbeat is survivable: the next one renews before the
// local deadline and the handler runs past the lease length.
func TestHeartbeatConnectionDroppedOnce(t *testing.T) {
	ctx := t.Context()
	const ttl = 1200 * time.Millisecond
	e, faults := newFaultEnv(t, "x")
	w := e.worker(t, jobs.WorkerConfig{LeaseDuration: ttl})
	_ = w.Register("x", func(ctx context.Context, _ *jobs.Execution) (jobs.Result, error) {
		select {
		case <-ctx.Done():
			return jobs.Result{}, context.Cause(ctx)
		case <-time.After(ttl + ttl/2):
			return jobs.Done("ok"), nil
		}
	}, jobs.KindOptions{})
	rule := faults.Arm(durabletest.Rule{Point: durabletest.Statement, Match: "name: LeaseRenew ",
		Where: outsideTx, Action: durabletest.KillBefore})
	s, _ := e.client.Submit(ctx, jobs.SubmitRequest{Kind: "x", MaxAttempts: 1})
	drain(t, w)
	if j, _ := e.client.Get(ctx, s.ID); rule.Fired() != 1 || j.Status != jobs.StatusSucceeded {
		t.Fatalf("fired=%d %+v", rule.Fired(), j)
	}
}
