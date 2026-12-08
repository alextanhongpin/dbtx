package inbox_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"time"

	_ "github.com/lib/pq"

	"github.com/alextanhongpin/dbtx"
	"github.com/alextanhongpin/dbtx/postgres/durable/inbox"
	"github.com/alextanhongpin/dbtx/postgres/durable/jobs"
	"github.com/alextanhongpin/dbtx/postgres/durable/repository"
)

// Use case: a payment provider (Stripe, Adyen, ...) sends webhooks at least
// once, so the same "payment.succeeded" event can arrive twice, or arrive
// while your first attempt to handle it is failing. Receive with ModeDedup
// records the event ID in the same transaction as your effect (marking the
// invoice paid), so a redelivery is recognised and not applied again.
//
// Answer the provider 2xx whenever Receive returns a nil error (Applied or
// Duplicate); answer 5xx on an error so the provider redelivers. A failed
// apply records nothing.
func Example_paymentWebhook() {
	ctx := context.Background()
	sqlDB, err := sql.Open("postgres", os.Getenv("DATABASE_URL"))
	if err != nil {
		log.Fatal(err)
	}
	defer sqlDB.Close()
	if _, err := sqlDB.ExecContext(ctx, repository.Schema); err != nil {
		log.Fatal(err)
	}
	if _, err := sqlDB.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS billing_invoices (
		id text PRIMARY KEY, paid_cents int NOT NULL DEFAULT 0);
		INSERT INTO billing_invoices (id) VALUES ('inv_1') ON CONFLICT DO NOTHING`); err != nil {
		log.Fatal(err)
	}
	atomic := dbtx.New(sqlDB)
	ib, err := inbox.New(inbox.Config{DB: atomic})
	if err != nil {
		log.Fatal(err)
	}

	type paymentSucceeded struct {
		Invoice string `json:"invoice"`
		Amount  int    `json:"amount"`
	}
	dbDown := true // the first delivery hits a failing dependency

	// The webhook handler body, after verifying the provider's signature.
	handle := func(ctx context.Context, eventID string, body []byte) (inbox.Result, error) {
		return ib.Receive(ctx, inbox.ModeDedup, inbox.Message{
			Source:    "stripe", // namespace of MessageID
			MessageID: eventID,  // the provider's event ID, stable across deliveries
			Type:      "payment.succeeded",
			Payload:   body,
		}, func(txCtx context.Context, msg inbox.Message) error {
			var p paymentSucceeded
			if err := json.Unmarshal(msg.Payload, &p); err != nil {
				return err
			}
			if dbDown {
				dbDown = false
				return errors.New("ledger unavailable")
			}
			// Not idempotent on its own: adding twice would double-count.
			_, err := atomic.DBTx(txCtx).ExecContext(txCtx,
				`UPDATE billing_invoices SET paid_cents = paid_cents + $2 WHERE id = $1`, p.Invoice, p.Amount)
			return err
		})
	}

	body := []byte(`{"invoice": "inv_1", "amount": 4200}`)
	for range 3 { // the provider delivers evt_1 three times
		res, err := handle(ctx, "evt_1", body)
		if err != nil {
			fmt.Println("delivery: 500,", err) // nothing recorded; the provider retries
			continue
		}
		fmt.Println("delivery: 200,", res)
	}

	var paid int
	if err := sqlDB.QueryRowContext(ctx, `SELECT paid_cents FROM billing_invoices WHERE id = 'inv_1'`).Scan(&paid); err != nil {
		log.Fatal(err)
	}
	fmt.Println("paid cents:", paid)

	// Keep dedup records longer than the provider may redeliver (days).
	_, _ = ib.PurgeMessages(ctx, "stripe", time.Now().Add(-30*24*time.Hour), 1000)

	// Output:
	// delivery: 500, ledger unavailable
	// delivery: 200, applied
	// delivery: 200, duplicate
	// paid cents: 4200
}

// Use case: another service publishes account events on an ordered outbox
// topic (see package outbox) and this service keeps a balance projection.
// The broker may redeliver and reorder, but the projection must apply each
// event once and in order. ModeSequenced applies only the next Seq of each
// AggregateKey, buffers early ones and applies them once the gap fills, and
// drops older ones as duplicates.
func Example_orderedConsumer() {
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
	ib, err := inbox.New(inbox.Config{DB: atomic})
	if err != nil {
		log.Fatal(err)
	}

	apply := func(txCtx context.Context, msg inbox.Message) error {
		// Update the projection through atomic.DBTx(txCtx).
		fmt.Printf("  applied seq %d: %s\n", msg.Seq, msg.Type)
		return nil
	}
	// In a real consumer these fields come from outbox.Message:
	// MessageID: m.ID, AggregateKey: m.AggregateKey, Seq: m.Seq, IsGap: m.IsGap.
	deliveries := []inbox.Message{
		{MessageID: "e2", Seq: 2, Type: "account.debited"}, // arrives early
		{MessageID: "e1", Seq: 1, Type: "account.opened"},
		{MessageID: "e1", Seq: 1, Type: "account.opened"}, // redelivered
		{MessageID: "e3", Seq: 3, Type: "account.credited"},
	}
	for _, m := range deliveries {
		m.Source, m.AggregateKey = "accounts-service", "account:7"
		res, err := ib.Receive(ctx, inbox.ModeSequenced, m, apply)
		if err != nil {
			log.Fatal(err) // do not acknowledge; the broker redelivers
		}
		fmt.Printf("seq %d: %s\n", m.Seq, res)
	}

	// Operations: streams stuck waiting for a missing Seq.
	gaps, err := ib.Gaps(ctx, time.Minute)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("gaps older than a minute:", len(gaps)) // resolve with SkipGap if it never comes

	// Output:
	// seq 2: buffered
	//   applied seq 1: account.opened
	//   applied seq 2: account.debited
	// seq 1: applied
	// seq 1: duplicate
	//   applied seq 3: account.credited
	// seq 3: applied
	// gaps older than a minute: 0
}

// Use case: the webhook must be answered within a few seconds, but handling
// it (generating and emailing a receipt) is slow and may fail. Enqueue stores
// the message and submits a job for it in one transaction, so the provider
// can be acknowledged at once; the job then gets the jobs package's retries,
// backoff and failed list. Duplicates are not enqueued twice.
func ExampleInbox_Enqueue() {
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
	client, err := jobs.NewClient(jobs.Config{DB: atomic, Kinds: []string{"receipt.send"}})
	if err != nil {
		log.Fatal(err)
	}
	ib, err := inbox.New(inbox.Config{DB: atomic, Jobs: client})
	if err != nil {
		log.Fatal(err)
	}

	msg := inbox.Message{Source: "stripe", MessageID: "evt_9", Type: "charge.succeeded",
		Payload: json.RawMessage(`{"charge": "ch_9"}`)}
	for range 2 {
		res, jobID, err := ib.Enqueue(ctx, msg, jobs.SubmitRequest{Kind: "receipt.send", Payload: msg.Payload})
		if err != nil {
			log.Fatal(err) // answer 5xx
		}
		fmt.Println("webhook:", res, "new job:", jobID != [16]byte{})
	}

	worker, err := jobs.NewWorker(jobs.WorkerConfig{DB: atomic})
	if err != nil {
		log.Fatal(err)
	}
	_ = worker.Register("receipt.send", func(ctx context.Context, x *jobs.Execution) (jobs.Result, error) {
		fmt.Println("sending receipt for", string(x.Payload))
		return jobs.Done(nil), nil
	}, jobs.KindOptions{})
	if _, err := worker.RunOnce(ctx); err != nil { // production: worker.Run(ctx)
		log.Fatal(err)
	}
	job, err := ib.Job(ctx, "stripe", "evt_9")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("job:", job.Status)

	// Output:
	// webhook: enqueued new job: true
	// webhook: duplicate new job: false
	// sending receipt for {"charge": "ch_9"}
	// job: succeeded
}
