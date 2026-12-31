package schedule_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alextanhongpin/dbtx"
	"github.com/alextanhongpin/dbtx/postgres/durable"
	"github.com/alextanhongpin/dbtx/postgres/durable/durabletest"
	"github.com/alextanhongpin/dbtx/postgres/durable/jobs"
	"github.com/alextanhongpin/dbtx/postgres/durable/schedule"
)

// A schedule that fails does not keep later ones from firing; its error is
// returned and observed, and it stays due.
func TestFailingScheduleDoesNotBlockOthers(t *testing.T) {
	ctx := t.Context()
	db := dbtx.New(durabletest.NewDB(t))
	jc, _ := jobs.NewClient(jobs.Config{DB: db, Kinds: []string{"report"}})
	var events []durable.Event
	s, err := schedule.New(schedule.Config{DB: db, Jobs: jc, Observer: durable.ObserverFunc(
		func(_ context.Context, e durable.Event) { events = append(events, e) })})
	if err != nil {
		t.Fatal(err)
	}
	for name, kind := range map[string]string{"bad": "unregistered", "good": "report"} {
		if err := s.Register(ctx, schedule.Schedule{Name: name, Spec: "@every 1h", Kind: kind}); err != nil {
			t.Fatal(err)
		}
	}
	backdate(t, db, "bad", time.Minute) // due first
	backdate(t, db, "good", time.Second)
	n, err := s.RunOnce(ctx)
	if n != 1 || !errors.Is(err, durable.ErrUnknownKind) {
		t.Fatalf("submitted %d, err %v", n, err)
	}
	if got := countJobs(t, db); got != 1 {
		t.Fatalf("%d jobs", got)
	}
	if len(events) != 1 || events[0].Type != durable.EventFailed || events[0].Component != "schedule" ||
		events[0].Kind != "unregistered" || events[0].Key != "bad" || !errors.Is(events[0].Err, durable.ErrUnknownKind) {
		t.Fatalf("events %+v", events)
	}
	// Only the failing one is still due.
	if n, err := s.RunOnce(ctx); n != 0 || !errors.Is(err, durable.ErrUnknownKind) {
		t.Fatalf("second pass: %d %v", n, err)
	}
}

// Jobs submitted before a failure in the same schedule are rolled back and
// not counted.
func TestFailedScheduleCountsNothing(t *testing.T) {
	ctx := t.Context()
	sqlDB, faults := durabletest.NewFaultDB(t)
	db := dbtx.New(sqlDB)
	jc, _ := jobs.NewClient(jobs.Config{DB: db, Kinds: []string{"report"}})
	s, _ := schedule.New(schedule.Config{DB: db, Jobs: jc})
	if err := s.Register(ctx, schedule.Schedule{Name: "a", Spec: "@every 1h", Kind: "report"}); err != nil {
		t.Fatal(err)
	}
	backdate(t, db, "a", time.Second)
	faults.Arm(durabletest.Rule{Point: durabletest.Statement, Match: "name: AdvanceSchedule ", Action: durabletest.KillBefore})
	if n, err := s.RunOnce(ctx); n != 0 || !errors.Is(err, durabletest.ErrInjected) {
		t.Fatalf("submitted %d, err %v", n, err)
	}
	if got := countJobs(t, db); got != 0 {
		t.Fatalf("%d jobs", got)
	}
	if n, err := s.RunOnce(ctx); n != 1 || err != nil {
		t.Fatalf("retry: %d %v", n, err)
	}
}
