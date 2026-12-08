package jobs_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"time"

	_ "github.com/lib/pq"

	"github.com/alextanhongpin/dbtx"
	"github.com/alextanhongpin/dbtx/postgres/durable"
	"github.com/alextanhongpin/dbtx/postgres/durable/jobs"
	"github.com/alextanhongpin/dbtx/postgres/durable/repository"
)

// Use case: send a welcome email after signup. The job is submitted in the
// same transaction as the user row, so there is never a user without an
// email job, or an email for a signup that rolled back. The email provider
// takes an idempotency key, so RunStep makes a retried attempt resend the
// same request with the same key instead of sending a second email.
//
// The example runs the whole lifecycle: setup, the signup transaction, a
// retried signup request, the worker, waiting for the result, and shutdown.
func Example_welcomeEmail() {
	ctx := context.Background()

	// Setup, once per process. Apply repository.Schema through your
	// migrations; applying it twice is safe.
	sqlDB, err := sql.Open("postgres", os.Getenv("DATABASE_URL"))
	if err != nil {
		log.Fatal(err)
	}
	defer sqlDB.Close()
	if _, err := sqlDB.ExecContext(ctx, repository.Schema); err != nil {
		log.Fatal(err)
	}
	if _, err := sqlDB.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS signup_users (
		id bigint PRIMARY KEY, email text NOT NULL)`); err != nil {
		log.Fatal(err)
	}
	atomic := dbtx.New(sqlDB) // the same *dbtx.DB your repositories use

	client, err := jobs.NewClient(jobs.Config{
		DB:        atomic,
		Kinds:     []string{"email.welcome"}, // anything else is ErrUnknownKind
		RequireTx: true,                      // Submit outside a transaction is ErrNotInTx
	})
	if err != nil {
		log.Fatal(err)
	}

	type welcome struct {
		UserID int64  `json:"user_id"`
		Email  string `json:"email"`
	}

	// The business write: the user row and the job commit together.
	signup := func(ctx context.Context, id int64, email string) (jobs.SubmitResult, error) {
		var res jobs.SubmitResult
		err := atomic.RunInTx(ctx, func(txCtx context.Context) error {
			if _, err := atomic.DBTx(txCtx).ExecContext(txCtx,
				`INSERT INTO signup_users (id, email) VALUES ($1, $2) ON CONFLICT (id) DO NOTHING`, id, email); err != nil {
				return err
			}
			var err error
			res, err = client.Submit(txCtx, jobs.SubmitRequest{
				Kind:    "email.welcome",
				Key:     fmt.Sprintf("welcome:%d", id), // one welcome email per user
				Payload: welcome{UserID: id, Email: email},
			})
			return err
		})
		return res, err
	}

	first, err := signup(ctx, 1, "ada@example.com")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("signup: job created:", first.Created)

	// The client timed out and retried the signup: same key, same payload,
	// so the existing job is returned and no second email is queued.
	again, err := signup(ctx, 1, "ada@example.com")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("retried signup: job created:", again.Created, "same job:", again.ID == first.ID)

	// The worker side, usually a separate process with the same setup.
	worker, err := jobs.NewWorker(jobs.WorkerConfig{
		DB:           atomic,
		PollInterval: 50 * time.Millisecond, // default 1s
	})
	if err != nil {
		log.Fatal(err)
	}
	err = worker.Register("email.welcome", func(ctx context.Context, x *jobs.Execution) (jobs.Result, error) {
		var w welcome
		if err := x.Decode(&w); err != nil {
			return jobs.Result{}, durable.Permanent(err) // a bad payload never gets better
		}
		// The request is saved before the call; every attempt sends it with
		// the same idempotency key (<execution id>:send), and once the
		// response is saved, later attempts return it without calling.
		msgID, err := x.RunStep(ctx, "send",
			func(ctx context.Context) (string, error) { return w.Email, nil },
			func(ctx context.Context, idempotencyKey string, to string) (string, error) {
				fmt.Println("email provider: welcome email to", to)
				return "msg_1", nil // e.g. mailer.Send(ctx, idempotencyKey, to, ...)
			})
		if err != nil {
			return jobs.Result{}, err // retried with backoff, up to MaxAttempts (10)
		}
		return jobs.Done(map[string]string{"message_id": msgID}), nil
	}, jobs.KindOptions{Mode: jobs.ModeActivity, Timeout: time.Minute})
	if err != nil {
		log.Fatal(err)
	}

	runCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- worker.Run(runCtx) }()

	// Await is optional: callers can also poll Get or GetByKey later.
	job, err := client.Await(ctx, first.ID, 50*time.Millisecond)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("job:", job.Status, string(job.Output))

	// Shutdown: stop claiming, let in-flight work finish (DrainTimeout),
	// hand unfinished activity work back without spending an attempt.
	stop()
	if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
		log.Fatal(err)
	}

	// Output:
	// signup: job created: true
	// retried signup: job created: false same job: true
	// email provider: welcome email to ada@example.com
	// job: succeeded {"message_id": "msg_1"}
}

// Use case: sync a new customer to a CRM that rate-limits and sometimes
// rejects records. The handler tells the worker how to treat each error:
// durable.RetryAfter honours the CRM's Retry-After, durable.Permanent fails at
// once, and any other error is retried with exponential backoff.
//
// It also shows the transaction rules around Submit: an error from a durable
// call inside your transaction marks it rollback-only, so handle such errors
// inside RunInSubTx when the rest of the transaction must still commit.
func Example_retriesAndErrors() {
	ctx := context.Background()
	sqlDB, err := sql.Open("postgres", os.Getenv("DATABASE_URL"))
	if err != nil {
		log.Fatal(err)
	}
	defer sqlDB.Close()
	if _, err := sqlDB.ExecContext(ctx, repository.Schema); err != nil {
		log.Fatal(err)
	}
	if _, err := sqlDB.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS crm_customers (
		id bigint PRIMARY KEY, name text NOT NULL)`); err != nil {
		log.Fatal(err)
	}
	atomic := dbtx.New(sqlDB)
	client, err := jobs.NewClient(jobs.Config{DB: atomic, Kinds: []string{"crm.sync"}})
	if err != nil {
		log.Fatal(err)
	}

	type customer struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	}
	create := func(ctx context.Context, c customer) (jobs.SubmitResult, error) {
		return atomic.RunInTx2(ctx, func(txCtx context.Context) (jobs.SubmitResult, error) {
			if _, err := atomic.DBTx(txCtx).ExecContext(txCtx,
				`INSERT INTO crm_customers (id, name) VALUES ($1, $2) ON CONFLICT (id) DO NOTHING`, c.ID, c.Name); err != nil {
				return jobs.SubmitResult{}, err
			}
			return client.Submit(txCtx, jobs.SubmitRequest{
				Kind: "crm.sync", Key: fmt.Sprintf("crm:%d", c.ID), Payload: c, MaxAttempts: 5,
			})
		})
	}
	ok, err := create(ctx, customer{ID: 1, Name: "Ada"})
	if err != nil {
		log.Fatal(err)
	}
	bad, err := create(ctx, customer{ID: 2, Name: ""})
	if err != nil {
		log.Fatal(err)
	}

	// Same key, different payload: ErrRequestMismatch. Inside a transaction
	// the failed Submit marks it rollback-only, even if you ignore the error.
	err = atomic.RunInTx(ctx, func(txCtx context.Context) error {
		_, err := client.Submit(txCtx, jobs.SubmitRequest{Kind: "crm.sync", Key: "crm:1", Payload: customer{ID: 1, Name: "Eve"}})
		fmt.Println("resubmit with another payload:", errors.Is(err, durable.ErrRequestMismatch))
		return nil // the error is "handled", but the transaction is lost
	})
	fmt.Println("outer transaction:", errors.Is(err, dbtx.ErrRollbackOnly))

	// RunInSubTx rolls back to a savepoint, so the rest still commits.
	err = atomic.RunInTx(ctx, func(txCtx context.Context) error {
		err := atomic.RunInSubTx(txCtx, func(txCtx context.Context) error {
			_, err := client.Submit(txCtx, jobs.SubmitRequest{Kind: "crm.sync", Key: "crm:1", Payload: customer{ID: 1, Name: "Eve"}})
			return err
		})
		if !errors.Is(err, durable.ErrRequestMismatch) {
			return err
		}
		_, err = atomic.DBTx(txCtx).ExecContext(txCtx, `UPDATE crm_customers SET name = 'Eve' WHERE id = 1`)
		return err
	})
	fmt.Println("with RunInSubTx:", err)

	errRateLimited := errors.New("crm: 429 too many requests")
	worker, err := jobs.NewWorker(jobs.WorkerConfig{DB: atomic, PollInterval: 20 * time.Millisecond})
	if err != nil {
		log.Fatal(err)
	}
	err = worker.Register("crm.sync", func(ctx context.Context, x *jobs.Execution) (jobs.Result, error) {
		var c customer
		if err := x.Decode(&c); err != nil {
			return jobs.Result{}, durable.Permanent(err)
		}
		if c.Name == "" {
			// Validation errors never succeed on retry.
			return jobs.Result{}, durable.Permanent(errors.New("crm: 422 name is required"))
		}
		if x.Attempt == 1 {
			// The CRM answered 429 with Retry-After: 50ms (seconds in practice).
			return jobs.Result{}, durable.RetryAfter(errRateLimited, 50*time.Millisecond)
		}
		return jobs.Done(map[string]string{"crm_id": "crm_42"}), nil
	}, jobs.KindOptions{Mode: jobs.ModeActivity, Concurrency: 1})
	if err != nil {
		log.Fatal(err)
	}

	runCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- worker.Run(runCtx) }()
	for _, id := range []jobs.SubmitResult{ok, bad} {
		job, err := client.Await(ctx, id.ID, 20*time.Millisecond)
		if err != nil {
			log.Fatal(err)
		}
		detail := string(job.Output) // the value given to jobs.Done
		if job.Status == jobs.StatusFailed {
			detail = job.LastError
		}
		fmt.Printf("%s: %s after %d attempt(s): %s\n", job.Key, job.Status, job.Attempts, detail)
	}
	stop()
	<-done

	// Operators list failed executions and requeue them once the cause is fixed.
	failed, err := client.ListFailed(ctx, jobs.Filter{Kind: "crm.sync"})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("failed jobs:", len(failed)) // then client.Requeue(ctx, failed[0].ID)

	// Output:
	// resubmit with another payload: true
	// outer transaction: true
	// with RunInSubTx: <nil>
	// crm:1: succeeded after 2 attempt(s): {"crm_id": "crm_42"}
	// crm:2: failed after 1 attempt(s): crm: 422 name is required
	// failed jobs: 1
}
