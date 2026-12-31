package jobs_test

import (
	"context"
	"slices"
	"sync"
	"testing"

	"github.com/alextanhongpin/dbtx/postgres/durable"
	"github.com/alextanhongpin/dbtx/postgres/durable/jobs"
)

type recorder struct {
	mu  sync.Mutex
	all []durable.Event
}

func (r *recorder) Observe(_ context.Context, e durable.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.all = append(r.all, e)
}

func (r *recorder) of(t durable.EventType) []durable.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(r.all), func(e durable.Event) bool { return e.Type != t })
}

// Finalize reports one success, like Done.
func TestFinalizeObservedOnce(t *testing.T) {
	ctx := t.Context()
	e := newEnv(t, "pay")
	rec := &recorder{}
	w := e.worker(t, jobs.WorkerConfig{Observer: rec})
	_ = w.Register("pay", func(ctx context.Context, x *jobs.Execution) (jobs.Result, error) {
		return jobs.Result{}, x.Finalize(ctx, func(context.Context) (any, error) { return "paid", nil })
	}, jobs.KindOptions{})
	s, _ := e.client.Submit(ctx, jobs.SubmitRequest{Kind: "pay"})
	drain(t, w)
	if got := rec.of(durable.EventSucceeded); len(got) != 1 || got[0].Key != s.ID.String() {
		t.Fatalf("succeeded events: %+v", got)
	}
}
