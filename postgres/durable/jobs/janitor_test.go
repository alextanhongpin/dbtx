package jobs_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alextanhongpin/dbtx/postgres/durable"
	"github.com/alextanhongpin/dbtx/postgres/durable/durabletest"
	"github.com/alextanhongpin/dbtx/postgres/durable/jobs"
)

// The janitor reports a failed cleanup and carries on with the others.
func TestJanitorObservesErrors(t *testing.T) {
	e, faults := newFaultEnv(t, "x")
	faults.Arm(durabletest.Rule{Point: durabletest.Statement, Match: "name: PurgeExecutions ", Action: durabletest.KillBefore})
	rec := &recorder{}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error)
	go func() {
		done <- (&jobs.Janitor{Client: e.client, Interval: 10 * time.Millisecond, Observer: rec}).Run(ctx)
	}()
	eventually(t, "the failed purge", func() bool { return len(rec.of(durable.EventFailed)) > 0 })
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	got := rec.of(durable.EventFailed)
	if len(got) != 1 || got[0].Component != "janitor" || got[0].Key != "purge" || !errors.Is(got[0].Err, durabletest.ErrInjected) {
		t.Fatalf("events %+v", got)
	}
}
