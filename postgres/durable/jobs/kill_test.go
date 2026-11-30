package jobs_test

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/alextanhongpin/dbtx"
	"github.com/alextanhongpin/dbtx/postgres/durable/durabletest"
	"github.com/alextanhongpin/dbtx/postgres/durable/jobs"
)

// killChildDSN names the database the child process of
// TestProcessKilledMidStep works on.
const killChildDSN = "DURABLE_JOBS_KILL_CHILD_DSN"

const inStepTwo = "durable: inside step two"

// TestProcessKilledMidStepChild is the worker process that
// TestProcessKilledMidStep kills; it is skipped in normal runs.
func TestProcessKilledMidStepChild(t *testing.T) {
	dsn := os.Getenv(killChildDSN)
	if dsn == "" {
		t.Skip("child process of TestProcessKilledMidStep")
	}
	sqlDB, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	db := dbtx.New(sqlDB)
	w, err := jobs.NewWorker(jobs.WorkerConfig{DB: db, WorkerID: "child", LeaseDuration: 500 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	_ = w.Register("x", stepHandler(db, func(ctx context.Context, step string) {
		if step == "two" {
			// Step two's write is made but not committed; wait to be killed.
			fmt.Println(inStepTwo)
			select {}
		}
	}), jobs.KindOptions{Mode: jobs.ModeTx})
	_, err = w.RunOnce(context.Background())
	t.Fatalf("child was not killed: %v", err)
}

// FM-5: a worker process is killed (SIGKILL) in the middle of a tx-mode step.
// The step's transaction dies with the connection, so its writes roll back.
// After the lease expires another worker resumes from the last checkpoint:
// completed steps are not run again and every step's side effect happens
// exactly once.
func TestProcessKilledMidStep(t *testing.T) {
	ctx := t.Context()
	dsn := durabletest.NewDSN(t)
	sqlDB, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sqlDB.Close() })
	db := dbtx.New(sqlDB)
	c, err := jobs.NewClient(jobs.Config{DB: db, Kinds: []string{"x"}})
	if err != nil {
		t.Fatal(err)
	}
	e := &env{db: db, client: c}
	e.exec(t, `CREATE TABLE effects (id serial, what text)`)
	s, err := c.Submit(ctx, jobs.SubmitRequest{Kind: "x"})
	if err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestProcessKilledMidStepChild$", "-test.count=1")
	cmd.Env = append(os.Environ(), killChildDSN+"="+dsn)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	reached := make(chan struct{})
	go func() {
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			if sc.Text() == inStepTwo {
				close(reached)
			}
		}
	}()
	select {
	case <-reached:
	case <-time.After(30 * time.Second):
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatalf("child never reached step two; stderr:\n%s", stderr.String())
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err == nil {
		t.Fatal("child exited cleanly")
	}

	// Killed mid-step: step one is committed with its checkpoint, step two's
	// write is not.
	if j, _ := c.Get(ctx, s.ID); j.Status != jobs.StatusRunning || j.CheckpointName != "one" || j.Attempts != 1 {
		t.Fatalf("after kill: %+v", j)
	}
	if n := e.count(t, `SELECT count(*) FROM effects WHERE what = 'two'`); n != 0 {
		t.Fatalf("killed step's write survived")
	}

	var mu sync.Mutex
	var ran []string
	w := e.worker(t, jobs.WorkerConfig{WorkerID: "survivor", LeaseDuration: 500 * time.Millisecond})
	_ = w.Register("x", stepHandler(db, func(_ context.Context, step string) {
		mu.Lock()
		ran = append(ran, step)
		mu.Unlock()
	}), jobs.KindOptions{Mode: jobs.ModeTx})
	eventually(t, "resumed execution to succeed", func() bool {
		drain(t, w)
		j, _ := c.Get(ctx, s.ID)
		return j.Status == jobs.StatusSucceeded
	})
	if j, _ := c.Get(ctx, s.ID); j.Attempts != 2 || string(j.Output) != `"done"` {
		t.Fatalf("%+v output=%s", j, j.Output)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(ran, []string{"two", "three"}) {
		t.Fatalf("survivor ran steps %v, want [two three] (resume from checkpoint)", ran)
	}
	assertEffectsOnce(t, e)
}
