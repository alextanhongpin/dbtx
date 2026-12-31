package jobs_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alextanhongpin/dbtx/postgres/durable"
	"github.com/alextanhongpin/dbtx/postgres/durable/jobs"
)

// A requeued execution that fails again with a different error is recorded
// as failed; the first compensation stands and no second one is submitted.
func TestSecondFinalFailureWithOtherErrorIsRecorded(t *testing.T) {
	for _, mode := range []jobs.Mode{jobs.ModeActivity, jobs.ModeTx} {
		t.Run(string(mode), func(t *testing.T) {
			ctx := t.Context()
			e := newEnv(t, "ship", "ship.compensate")
			w := e.worker(t, jobs.WorkerConfig{})
			var calls atomic.Int32
			_ = w.Register("ship", func(context.Context, *jobs.Execution) (jobs.Result, error) {
				return jobs.Result{}, durable.Permanent(fmt.Errorf("error %d", calls.Add(1)))
			}, jobs.KindOptions{Mode: mode, Compensate: true})
			s, _ := e.client.Submit(ctx, jobs.SubmitRequest{Kind: "ship"})
			for want := 1; want <= 2; want++ {
				if _, err := w.RunOnce(ctx); err != nil {
					t.Fatal(err)
				}
				j, _ := e.client.Get(ctx, s.ID)
				if j.Status != jobs.StatusFailed || j.LastError != fmt.Sprintf("error %d", want) {
					t.Fatalf("failure %d: %+v", want, j)
				}
				if n := e.count(t, `SELECT count(*) FROM durable.executions WHERE kind = 'ship.compensate'`); n != 1 {
					t.Fatalf("%d compensations", n)
				}
				if want == 1 {
					if err := e.client.Requeue(ctx, s.ID); err != nil {
						t.Fatal(err)
					}
				}
			}
		})
	}
}

// The reaper fails an expired final attempt whose compensation was already
// submitted with another error, and keeps reaping the others.
func TestReapWithEarlierCompensation(t *testing.T) {
	ctx := t.Context()
	e := newEnv(t, "ship", "ship.compensate")
	w := e.worker(t, jobs.WorkerConfig{ReapGrace: time.Millisecond})
	_ = w.Register("ship", func(context.Context, *jobs.Execution) (jobs.Result, error) {
		return jobs.Result{}, durable.Permanent(errors.New("first error"))
	}, jobs.KindOptions{Compensate: true})
	first, _ := e.client.Submit(ctx, jobs.SubmitRequest{Kind: "ship"})
	if _, err := w.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	other, _ := e.client.Submit(ctx, jobs.SubmitRequest{Kind: "ship"})
	e.exec(t, `UPDATE durable.executions SET status = 'running', finished_at = NULL, attempts = max_attempts,
		last_error = 'second error', owner_id = 'crashed', token = 1, lease_expires_at = now() - interval '1 minute'
		WHERE kind = 'ship'`)
	if _, err := w.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	for _, s := range []jobs.SubmitResult{first, other} {
		if j, _ := e.client.Get(ctx, s.ID); j.Status != jobs.StatusFailed || !strings.Contains(j.LastError, "lease expired") {
			t.Fatalf("%+v", j)
		}
	}
	if n := e.count(t, `SELECT count(*) FROM durable.executions WHERE kind = 'ship.compensate'`); n != 2 {
		t.Fatalf("%d compensations", n)
	}
}
