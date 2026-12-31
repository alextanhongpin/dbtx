package jobs_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/alextanhongpin/dbtx/postgres/durable/jobs"
)

// Q2: every requeue grants the attempts the execution was submitted with.
func TestRequeueGrantsOriginalAttempts(t *testing.T) {
	for name, requeue := range map[string]func(context.Context, *jobs.Client, jobs.Job) error{
		"one": func(ctx context.Context, c *jobs.Client, j jobs.Job) error { return c.Requeue(ctx, j.ID) },
		"bulk": func(ctx context.Context, c *jobs.Client, j jobs.Job) error {
			n, err := c.RequeueFailed(ctx, jobs.Filter{Kind: j.Kind})
			if err == nil && n != 1 {
				err = fmt.Errorf("requeued %d", n)
			}
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			e := newEnv(t, "bad")
			w := e.worker(t, jobs.WorkerConfig{})
			_ = w.Register("bad", func(context.Context, *jobs.Execution) (jobs.Result, error) {
				return jobs.Result{}, errors.New("still broken")
			}, jobs.KindOptions{})
			s, _ := e.client.Submit(ctx, jobs.SubmitRequest{Kind: "bad", MaxAttempts: 2})
			for round := 1; round <= 4; round++ {
				drain(t, w)
				j, err := e.client.Get(ctx, s.ID)
				if err != nil || j.Status != jobs.StatusFailed || j.Attempts != 2*round {
					t.Fatalf("round %d: status=%s attempts=%d %v", round, j.Status, j.Attempts, err)
				}
				if err := requeue(ctx, e.client, j); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
