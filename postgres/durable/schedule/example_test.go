package schedule_test

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"time"

	_ "github.com/lib/pq"

	"github.com/alextanhongpin/dbtx"
	"github.com/alextanhongpin/dbtx/postgres/durable/jobs"
	"github.com/alextanhongpin/dbtx/postgres/durable/repository"
	"github.com/alextanhongpin/dbtx/postgres/durable/schedule"
)

// Use case: build a sales report every morning at 07:00 Singapore time. Every
// replica of the service runs a scheduler (no leader election needed); each
// tick becomes exactly one job, because the job's idempotency key is the
// schedule name plus the tick time. The report itself runs as a normal job,
// with retries, timeouts and the failed list from package jobs.
//
// To run in a second, this example uses "@every 1s"; in production the spec
// would be "0 7 * * *" with TimeZone "Asia/Singapore".
func Example_dailyReport() {
	ctx := context.Background()
	sqlDB, err := sql.Open("postgres", os.Getenv("DATABASE_URL"))
	if err != nil {
		log.Fatal(err)
	}
	defer sqlDB.Close()
	if _, err := sqlDB.ExecContext(ctx, repository.Schema); err != nil {
		log.Fatal(err)
	}
	atomic := dbtx.New(sqlDB)

	// The schedule submits through a jobs client that knows the kind.
	client, err := jobs.NewClient(jobs.Config{DB: atomic, Kinds: []string{"report.sales"}})
	if err != nil {
		log.Fatal(err)
	}
	newScheduler := func() *schedule.Scheduler {
		s, err := schedule.New(schedule.Config{DB: atomic, Jobs: client})
		if err != nil {
			log.Fatal(err)
		}
		return s
	}
	sched := newScheduler()

	// Register on every start-up: it creates or updates the schedule.
	err = sched.Register(ctx, schedule.Schedule{
		Name:     "sales-report.daily",
		Spec:     "@every 1s", // production: "0 7 * * *"
		TimeZone: "Asia/Singapore",
		Kind:     "report.sales",
		Payload:  map[string]string{"format": "csv"},
		Missed:   schedule.MissedLatest, // after downtime, run once for the latest missed tick
		Overlap:  schedule.OverlapSkip,  // skip a tick while the previous report still runs
	})
	if err != nil {
		log.Fatal(err)
	}

	// Three replicas reach the tick at the same moment. Production code
	// calls sched.Run(ctx) in each; RunOnce is one pass.
	time.Sleep(1100 * time.Millisecond)
	var (
		wg        sync.WaitGroup
		mu        sync.Mutex
		submitted int
	)
	for _, s := range []*schedule.Scheduler{sched, newScheduler(), newScheduler()} {
		wg.Go(func() {
			n, err := s.RunOnce(ctx)
			if err != nil {
				log.Fatal(err)
			}
			mu.Lock()
			submitted += n
			mu.Unlock()
		})
	}
	wg.Wait()
	fmt.Println("jobs submitted by three schedulers:", submitted)

	// The worker side: an ordinary job handler.
	worker, err := jobs.NewWorker(jobs.WorkerConfig{DB: atomic})
	if err != nil {
		log.Fatal(err)
	}
	err = worker.Register("report.sales", func(ctx context.Context, x *jobs.Execution) (jobs.Result, error) {
		// x.Key is schedule.TickKey(name, tick): "sales-report.daily@<tick in UTC>",
		// which tells the handler which period to report on.
		name, _, _ := strings.Cut(x.Key, "@")
		fmt.Printf("building %s report (%s)\n", name, x.Payload)
		return jobs.Done(nil), nil
	}, jobs.KindOptions{Mode: jobs.ModeActivity, Timeout: 10 * time.Minute})
	if err != nil {
		log.Fatal(err)
	}
	if _, err := worker.RunOnce(ctx); err != nil { // production: worker.Run(ctx)
		log.Fatal(err)
	}

	// Pause during a migration; Resume continues from the next tick (paused
	// ticks are not caught up). Delete removes the schedule.
	if err := sched.Pause(ctx, "sales-report.daily"); err != nil {
		log.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond)
	n, err := sched.RunOnce(ctx)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("submitted while paused:", n)

	// Output:
	// jobs submitted by three schedulers: 1
	// building sales-report.daily report ({"format": "csv"})
	// submitted while paused: 0
}
