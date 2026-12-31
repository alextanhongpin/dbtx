package jobs_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alextanhongpin/dbtx/postgres/durable/durabletest"
	"github.com/alextanhongpin/dbtx/postgres/durable/jobs"
)

// A claim that fails partway still runs the executions it started, reports
// the error, and does not leak the kind's concurrency.
func TestPartlyFailedClaimRunsStartedJobs(t *testing.T) {
	ctx := t.Context()
	e, faults := newFaultEnv(t, "x")
	w := e.worker(t, jobs.WorkerConfig{Concurrency: 2, LeaseDuration: 200 * time.Millisecond})
	var ran atomic.Int32
	_ = w.Register("x", func(context.Context, *jobs.Execution) (jobs.Result, error) {
		ran.Add(1)
		return jobs.Done(nil), nil
	}, jobs.KindOptions{Concurrency: 2})
	for range 2 {
		if _, err := e.client.Submit(ctx, jobs.SubmitRequest{Kind: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	var starts atomic.Int32
	faults.Arm(durabletest.Rule{Point: durabletest.Statement, Match: "name: StartAttempt ",
		Where: func(durabletest.Call) bool { return starts.Add(1) == 2 }, Action: durabletest.KillBefore})
	n, err := w.RunOnce(ctx)
	if !errors.Is(err, durabletest.ErrInjected) || n != 1 || ran.Load() != 1 {
		t.Fatalf("n=%d ran=%d err=%v", n, ran.Load(), err)
	}
	if n := e.count(t, `SELECT count(*) FROM durable.executions WHERE status = 'succeeded' AND attempts = 1`); n != 1 {
		t.Fatalf("%d succeeded", n)
	}
	// The other one runs once its lease expires.
	eventually(t, "the second execution", func() bool {
		if _, err := w.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
		return ran.Load() == 2
	})
}
