package jobs_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alextanhongpin/dbtx/postgres/durable"
	"github.com/alextanhongpin/dbtx/postgres/durable/jobs"
)

// claimWhenExpired runs w.RunOnce until it claims something (the previous
// lease expired), in the background. The returned channel closes when that
// run finishes.
func claimWhenExpired(t *testing.T, w *jobs.Worker) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			n, err := w.RunOnce(context.Background())
			if err != nil {
				t.Error(err)
				return
			}
			if n > 0 {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Error("successor never claimed")
	}()
	return done
}

// FM-4 (activity mode): worker A loses its lease (heartbeats starved) and a
// successor B claims the execution. A's handler ignores the cancellation
// and keeps going: its Finalize, remote step and completion (or checkpoint)
// are all rejected, the worker waits for the handler to return, and B's
// result is the one kept.
func TestIgnoringHandlerCannotWriteAfterLoss(t *testing.T) {
	for _, final := range []string{"done", "checkpoint"} {
		t.Run(final, func(t *testing.T) {
			ctx := t.Context()
			e := newEnv(t, "x")
			e.exec(t, `CREATE TABLE effects (id serial, what text)`)
			const ttl = 300 * time.Millisecond
			a := e.worker(t, jobs.WorkerConfig{WorkerID: "A", LeaseDuration: ttl,
				Hooks: &durable.Hooks{BeforeHeartbeat: func(ctx context.Context, _ string) { <-ctx.Done() }}})
			b := e.worker(t, jobs.WorkerConfig{WorkerID: "B", LeaseDuration: ttl})

			lost, proceed, returned := make(chan error, 1), make(chan struct{}), make(chan struct{})
			var finalizeErr, stepErr error
			var remoteCalls atomic.Int32
			_ = a.Register("x", func(ctx context.Context, x *jobs.Execution) (jobs.Result, error) {
				defer close(returned)
				<-ctx.Done()
				lost <- context.Cause(ctx)
				<-proceed // ignores cancellation: keeps working after the loss
				stale := context.WithoutCancel(ctx)
				finalizeErr = x.Finalize(stale, func(txCtx context.Context) (any, error) {
					_, err := e.db.DBTx(txCtx).ExecContext(txCtx, `INSERT INTO effects (what) VALUES ('A finalize')`)
					return "A", err
				})
				_, stepErr = x.RunStep(stale, "charge",
					func(context.Context) (int, error) { return 1, nil },
					func(context.Context, string, int) (int, error) { remoteCalls.Add(1); return 1, nil })
				if final == "checkpoint" {
					return jobs.Next("A-checkpoint", nil), nil
				}
				return jobs.Done("A"), nil
			}, jobs.KindOptions{})
			bStarted, bHold := make(chan struct{}), make(chan struct{})
			_ = b.Register("x", func(ctx context.Context, x *jobs.Execution) (jobs.Result, error) {
				close(bStarted)
				<-bHold
				return jobs.Done("B"), nil
			}, jobs.KindOptions{})

			s, _ := e.client.Submit(ctx, jobs.SubmitRequest{Kind: "x"})
			aDone := make(chan struct{})
			go func() { defer close(aDone); _, _ = a.RunOnce(ctx) }()
			if cause := <-lost; !errors.Is(cause, durable.ErrLeaseLost) {
				t.Fatalf("cause = %v", cause)
			}
			bDone := claimWhenExpired(t, b)
			<-bStarted // B holds the lease with a higher token
			select {
			case <-aDone:
				t.Fatal("worker A returned while its handler was still running")
			default:
			}
			close(proceed)
			<-returned
			<-aDone
			close(bHold)
			<-bDone

			if !errors.Is(finalizeErr, durable.ErrLeaseLost) {
				t.Fatalf("stale Finalize: %v", finalizeErr)
			}
			if !errors.Is(stepErr, durable.ErrLeaseLost) || remoteCalls.Load() != 0 {
				t.Fatalf("stale RunStep: %v remote calls=%d", stepErr, remoteCalls.Load())
			}
			j, _ := e.client.Get(ctx, s.ID)
			if j.Status != jobs.StatusSucceeded || string(j.Output) != `"B"` || j.Attempts != 2 || j.CheckpointName != "" {
				t.Fatalf("%+v output=%s", j, j.Output)
			}
			if n := e.count(t, `SELECT (SELECT count(*) FROM effects) + (SELECT count(*) FROM durable.execution_steps)`); n != 0 {
				t.Fatalf("stale attempt wrote %d rows", n)
			}
		})
	}
}

// FM-4 (tx mode): a step handler that ignores cancellation cannot hold the
// execution past StepTimeout. The step transaction is rolled back at the
// deadline, releasing the row so a successor can claim it once the lease
// expires; the stale handler's later writes and its completion fail.
func TestTxModeIgnoringHandlerRolledBack(t *testing.T) {
	ctx := t.Context()
	e := newEnv(t, "x")
	e.exec(t, `CREATE TABLE effects (id serial, what text)`)
	a := e.worker(t, jobs.WorkerConfig{WorkerID: "A", LeaseDuration: 300 * time.Millisecond, StepTimeout: 200 * time.Millisecond})
	b := e.worker(t, jobs.WorkerConfig{WorkerID: "B", LeaseDuration: 300 * time.Millisecond})
	blocked, proceed := make(chan struct{}), make(chan struct{})
	var lateErr error
	_ = a.Register("x", func(ctx context.Context, x *jobs.Execution) (jobs.Result, error) {
		q := e.db.DBTx(ctx)
		if _, err := q.ExecContext(ctx, `INSERT INTO effects (what) VALUES ('A before')`); err != nil {
			return jobs.Result{}, err
		}
		close(blocked)
		<-proceed // ignores the step deadline
		_, lateErr = q.ExecContext(context.WithoutCancel(ctx), `INSERT INTO effects (what) VALUES ('A after')`)
		return jobs.Done("A"), nil
	}, jobs.KindOptions{Mode: jobs.ModeTx})
	_ = b.Register("x", func(ctx context.Context, x *jobs.Execution) (jobs.Result, error) {
		_, err := e.db.DBTx(ctx).ExecContext(ctx, `INSERT INTO effects (what) VALUES ('B')`)
		return jobs.Done("B"), err
	}, jobs.KindOptions{Mode: jobs.ModeTx})

	s, _ := e.client.Submit(ctx, jobs.SubmitRequest{Kind: "x"})
	aDone := make(chan struct{})
	go func() { defer close(aDone); _, _ = a.RunOnce(ctx) }()
	<-blocked
	<-claimWhenExpired(t, b) // B ran to completion while A's handler is stuck
	select {
	case <-aDone:
		t.Fatal("worker A returned while its handler was still running")
	default:
	}
	close(proceed)
	<-aDone
	if lateErr == nil {
		t.Fatal("stale handler wrote after its step was rolled back")
	}
	j, _ := e.client.Get(ctx, s.ID)
	if j.Status != jobs.StatusSucceeded || string(j.Output) != `"B"` || j.Attempts != 2 {
		t.Fatalf("%+v output=%s", j, j.Output)
	}
	var what string
	if err := e.db.DB().QueryRowContext(ctx, `SELECT string_agg(what, ',') FROM effects`).Scan(&what); err != nil || what != "B" {
		t.Fatalf("effects = %q, %v", what, err)
	}
}
