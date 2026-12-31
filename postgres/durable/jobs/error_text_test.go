package jobs_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alextanhongpin/dbtx/postgres/durable/jobs"
)

// Regression: a handler error whose text PostgreSQL rejects (NUL or invalid
// UTF-8) is recorded at once in both modes, instead of leaving the execution
// running until its lease expires.
func TestUnstorableErrorTextStillFails(t *testing.T) {
	for _, mode := range []jobs.Mode{jobs.ModeTx, jobs.ModeActivity} {
		t.Run(string(mode), func(t *testing.T) {
			e := newEnv(t, "k")
			w := e.worker(t, jobs.WorkerConfig{})
			if err := w.Register("k", func(context.Context, *jobs.Execution) (jobs.Result, error) {
				return jobs.Result{}, errors.New("remote said: \x00\xff!")
			}, jobs.KindOptions{Mode: mode}); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			res, err := e.client.Submit(ctx, jobs.SubmitRequest{Kind: "k", MaxAttempts: 1})
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan struct{})
			go func() { defer close(done); _ = w.Run(ctx) }()
			j, err := e.client.Await(ctx, res.ID, 20*time.Millisecond)
			cancel()
			<-done
			if err != nil || j.Status != jobs.StatusFailed || j.LastError != "remote said: \uFFFD\uFFFD!" {
				t.Fatalf("%s %q %v", j.Status, j.LastError, err)
			}
		})
	}
}
