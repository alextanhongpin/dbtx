package durable_test

// These examples are the "after" snippets of docs/migrating.md, one per
// removed standalone module. Like example_test.go they need a database, so
// they have no Output comment and are only compiled by go test.

import (
	"context"
	"encoding/json"
	"errors"
	"hash/fnv"
	"time"

	"github.com/alextanhongpin/dbtx/postgres/durable"
	"github.com/alextanhongpin/dbtx/postgres/durable/cache"
	"github.com/alextanhongpin/dbtx/postgres/durable/inbox"
	"github.com/alextanhongpin/dbtx/postgres/durable/jobs"
	"github.com/alextanhongpin/dbtx/postgres/durable/keys"
	"github.com/alextanhongpin/dbtx/postgres/durable/lease"
	"github.com/alextanhongpin/dbtx/postgres/durable/outbox"
	"github.com/alextanhongpin/dbtx/postgres/durable/txlock"
)

// postgres/lock: lock.Lock(ctx, "user:123") and lock.TryLock inside RunInTx.
func Example_migrateLock() {
	ctx := context.Background()
	locker := txlock.New(db)

	// WithLock opens a transaction (or joins the one in ctx) and holds the
	// lock until it ends.
	_ = locker.WithLock(ctx, "user:123", txlock.Options{Wait: 5 * time.Second}, func(txCtx context.Context) error {
		return nil // critical section; writes through db.DBTx(txCtx)
	})

	// Inside a transaction you already run, like the old lock.Lock.
	_ = db.RunInTx(ctx, func(txCtx context.Context) error {
		if err := locker.Lock(txCtx, txlock.Options{}, txlock.StringKey("user:123")); err != nil {
			return err
		}
		// TryLock reports contention as an error instead of (false, nil).
		err := locker.TryLock(txCtx, txlock.StringKey("user:456"))
		if errors.Is(err, txlock.ErrContended) {
			return nil // already locked: skip, as on locked == false before
		}
		return err
	})
}

// legacyHash64 is postgres/lock's Hash64: FNV-1a over the key, as int64.
func legacyHash64(key string) int64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(key))
	return int64(h.Sum64())
}

// The bridge release of a rolling deploy: lock the new string key and the
// key the old module computed, so old and new instances exclude each other.
func Example_migrateLockBridge() {
	ctx := context.Background()
	locker := txlock.New(db)
	key := "user:123"
	_ = locker.WithKeys(ctx, []txlock.Key{
		txlock.StringKey(key),              // what txlock uses from now on
		txlock.Int64Key(legacyHash64(key)), // what lock.Lock(ctx, key) took
	}, txlock.Options{}, func(txCtx context.Context) error {
		return nil
	})
}

// postgres/lease: the Locker API is unchanged apart from the shared errors,
// Option instead of LockOption and an int64 Token.
func Example_migrateLease() {
	ctx := context.Background()
	locker, _ := lease.New(lease.Config{DB: db, Namespace: "billing", LeaseDuration: 30 * time.Second})
	err := locker.TryActivity(ctx, "order:123", func(ctx context.Context, l lease.Lease) error {
		var token int64 = l.Token() // was uint64
		_ = token
		return l.RunInFencedTx(ctx, func(txCtx context.Context) error { return nil })
	}, lease.WithLeaseDuration(time.Minute))
	var outcome *durable.TxOutcomeError // was *lease.TxOutcomeError
	switch {
	case errors.Is(err, durable.ErrContended): // was lease.ErrContended
	case errors.As(err, &outcome):
	}
}

// postgres/idempotent: Do with a checkpointing fn becomes keys.DoSteps; a
// single-step fn becomes keys.Do.
func Example_migrateIdempotent() {
	ctx := context.Background()
	k, _ := keys.New(keys.Config{
		DB:          db,
		InFlightTTL: 30 * time.Second, // was Idempotent.Lease
		Retention:   24 * time.Hour,   // was Idempotent.TTL
		MaxAttempts: 10,
		Backoff:     durable.ExponentialBackoff(time.Second, time.Minute), // was BaseBackoff/MaxBackoff
	})
	req := keys.Request{
		Scope: "payments.create", // new: keys are unique per (Scope, Key)
		Key:   "idem-123",
		Body:  json.RawMessage(`{"amount": 100}`), // was idempotent.Request.Data
	}
	resp, err := k.DoSteps(ctx, req, func(txCtx context.Context, cp keys.Checkpoint) (keys.Result, error) {
		switch cp.Name { // "" at the start; the old module started at "started"
		case "":
			// step 1 writes through db.DBTx(txCtx), committed with the checkpoint
			return keys.Result{Checkpoint: &keys.Checkpoint{Name: "charged", Data: json.RawMessage(`{"charge":"ch_1"}`)}}, nil
		default:
			return keys.Result{Response: &keys.Response{Status: 201, Body: json.RawMessage(`{"id": 1}`)}}, nil
		}
	})
	var backoff *keys.BackoffError
	switch {
	case errors.Is(err, durable.ErrRequestMismatch): // was idempotent.ErrRequestMismatch
	case errors.Is(err, durable.ErrInFlight): // was idempotent.ErrRequestInFlight
	case errors.As(err, &backoff): // was idempotent.ErrBackoff; now carries RetryAfter
	case errors.Is(err, keys.ErrExhausted): // was idempotent.ErrMaxAttempts
	}
	_ = resp
}

// legacyJob is the old jobs.Handler signature.
type legacyJob func(ctx context.Context, request json.RawMessage) (json.RawMessage, error)

// postgres/jobs: one queue of untyped jobs becomes a registered kind. The
// old Submitter key becomes SubmitRequest.Key in scope "jobs".
func Example_migrateJobs() {
	ctx := context.Background()
	client, _ := jobs.NewClient(jobs.Config{DB: db, Kinds: []string{"legacy"}})
	res, err := client.Submit(ctx, jobs.SubmitRequest{
		Kind:        "legacy",
		Key:         "email:42",                         // was SubmitInput.IdempotencyKey
		Payload:     json.RawMessage(`{"to": "a@b.c"}`), // was SubmitInput.Request
		RunAt:       time.Now().Add(time.Minute),        // was SubmitInput.Delay
		MaxAttempts: 10,
	})
	if errors.Is(err, durable.ErrRequestMismatch) { // was jobs.ErrIdempotencyKeyReuse
		return
	}
	_ = res.Created

	var old legacyJob // your existing handler body
	worker, _ := jobs.NewWorker(jobs.WorkerConfig{DB: db, Concurrency: 4, LeaseDuration: 30 * time.Second})
	_ = worker.Register("legacy", func(ctx context.Context, x *jobs.Execution) (jobs.Result, error) {
		out, err := old(ctx, x.Payload) // x.ID and x.Token replace job.ID and job.FencingToken
		if err != nil {
			return jobs.Result{}, err // durable.Permanent / durable.RetryAfter replace jobs.Permanent / jobs.RetryAfter
		}
		return jobs.Done(out), nil
	}, jobs.KindOptions{Mode: jobs.ModeActivity})
	go func() { _ = (&jobs.Janitor{Client: client, Archive: true}).Run(ctx) }()
	_ = worker.Run(ctx)
}

// postgres/outbox: Enqueue becomes Publish on a registered topic, and the
// Dequeue loop becomes a Relay with an in-transaction Handler.
func Example_migrateOutbox() {
	ctx := context.Background()
	ob, _ := outbox.New(outbox.Config{DB: db, Topics: map[string]outbox.TopicConfig{
		"order": {MaxAttempts: 10}, // one topic per old AggregateType, unordered like before
	}})
	_ = db.RunInTx(ctx, func(txCtx context.Context) error {
		_, err := ob.Publish(txCtx, outbox.Event{
			Topic:        "order",         // was AggregateType
			AggregateKey: "o-1",           // was AggregateID; a partition hint on unordered topics
			Type:         "order.created", // was EventType
			Payload:      json.RawMessage(`{"id": "o-1"}`),
		})
		return err
	})
	relay, _ := outbox.NewRelay(ob, outbox.RelayConfig{
		Handler: func(txCtx context.Context, m outbox.Message) error {
			// The old HandlerFunc body: writes through db.DBTx(txCtx) commit
			// with the acknowledgement. Return durable.Permanent(err) where
			// you returned outbox.ErrDeadLetter.
			return nil
		},
	})
	_ = relay.Run(ctx)
}

// postgres/inbox: Enqueue + Dequeue becomes Receive (apply now, the broker
// retries) or Enqueue (a job gets attempts, backoff and dead letters).
func Example_migrateInbox() {
	ctx := context.Background()
	client, _ := jobs.NewClient(jobs.Config{DB: db, Kinds: []string{"payment.captured"}})
	in, _ := inbox.New(inbox.Config{DB: db, Jobs: client})
	msg := inbox.Message{Source: "payments", MessageID: "m-1", Type: "PaymentCaptured",
		Payload: json.RawMessage(`{}`)}

	// Apply in the transaction that records the message.
	res, err := in.Receive(ctx, inbox.ModeDedup, msg, func(txCtx context.Context, m inbox.Message) error {
		return nil // the old HandlerFunc body
	})
	if err == nil && res == inbox.Duplicate { // replaces inbox.ErrExists
		return // already applied; acknowledge the broker
	}

	// Or store and forward: the job retries like the old Dequeue loop did.
	_, _, _ = in.Enqueue(ctx, msg, jobs.SubmitRequest{Kind: "payment.captured", MaxAttempts: 10})
}

// postgres/cache: every value has a positive TTL and an optional stale
// window; LoadOrCreate becomes GetOrCompute.
func Example_migrateCache() {
	ctx := context.Background()
	c, _ := cache.New(cache.Config{DB: db, Prefix: "books:"}) // was cache.WithPrefix
	type book struct{ Title string }

	_ = c.Set(ctx, "1", book{"Dune"}, time.Hour, 0) // was Store(ctx, key, v, ttl)
	b, found, err := c.Get[book](ctx, "1")          // was Load; ErrNotExist is now found == false
	_, _, _ = b, found, err

	b, err = c.GetOrCompute(ctx, "2", cache.Options{
		TTL:        time.Hour,        // was the TTL fn returned
		ComputeTTL: 30 * time.Second, // was cache.WithLease
		MaxWait:    2 * time.Second,  // waiters compute themselves after this; before: ErrRequestInFlight
	}, func(ctx context.Context) (book, error) { return book{"Emma"}, nil })

	_ = c.Delete(ctx, "1") // never ErrNotExist now
	_, err = c.TTL(ctx, "1")
	_ = errors.Is(err, durable.ErrNotFound) // was cache.ErrNotExist
}
