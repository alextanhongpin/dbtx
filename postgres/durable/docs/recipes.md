# Recipes: integrating durable

This guide is for adopting durable without reading its source. Each recipe
covers one common problem: which package to use, a snippet to copy, what you
can rely on, and the mistakes people usually make.

Every recipe also exists as a runnable Go example that `go test` checks
against PostgreSQL when `DURABLE_TEST_DSN` is set. The examples show the full
program (setup, the business write, the worker side, error handling and
shutdown) and appear on pkg.go.dev under each package:

| Recipe | Example |
| --- | --- |
| [Run work after a commit](#run-work-after-a-commit-jobs) | [`jobs/example_test.go`](../jobs/example_test.go): `Example_welcomeEmail`, `Example_retriesAndErrors` |
| [Publish events to a broker](#publish-events-to-a-broker-outbox) | [`outbox/example_test.go`](../outbox/example_test.go): `Example_orderEvents`, `Example_inProcessHandler` |
| [Handle webhooks and messages once](#handle-webhooks-and-messages-once-inbox) | [`inbox/example_test.go`](../inbox/example_test.go): `Example_paymentWebhook`, `Example_orderedConsumer`, `ExampleInbox_Enqueue` |
| [Idempotent HTTP endpoints](#idempotent-http-endpoints-keys) | [`keys/example_payments_test.go`](../keys/example_payments_test.go): `Example_idempotentPayments` |
| [One worker at a time](#one-worker-at-a-time-lease) | [`lease/example_test.go`](../lease/example_test.go): `Example_singletonWorker`, `ExampleCheckFenced` |
| [Cache an expensive call](#cache-an-expensive-call-cache) | [`cache/example_test.go`](../cache/example_test.go): `Example_shippingQuote`, `ExampleFunc` |
| [Recurring jobs](#recurring-jobs-schedule) | [`schedule/example_test.go`](../schedule/example_test.go): `Example_dailyReport` |
| [Serialize updates to a row](#serialize-updates-to-a-row-txlock) | [`txlock/example_test.go`](../txlock/example_test.go): `Example_accountBalance`, `ExampleLocker_TryLock` |

## Which package do I need?

| You want to... | Use |
| --- | --- |
| Do something slow or remote (email, API call) after your transaction commits, with retries | `jobs` |
| Tell other services that something happened, without losing or inventing events | `outbox` |
| Handle a webhook or broker message once, even when it is delivered twice | `inbox` |
| Make `POST` endpoints safe to retry with an `Idempotency-Key` header | `keys` |
| Make sure only one instance runs a loop or holds a resource | `lease` |
| Avoid calling a slow or metered API on every request | `cache` |
| Run a job every night or every 15 minutes, with many replicas running | `schedule` |
| Stop two transactions from updating the same account at once | `txlock` |

Rules of thumb:

- The answer to an HTTP request depends on the work: `keys`. The work can
  happen after the response: `jobs`.
- Another service must react: `outbox` (and `inbox` on the receiving side).
  Only your own service reacts: `jobs`, or an outbox relay with a `Handler`.
- The protected work is a short database transaction: `txlock`. It takes
  seconds or minutes, or calls other systems: `lease`.

## Setup (once per process)

```go
import (
    "database/sql"

    _ "github.com/lib/pq" // any database/sql PostgreSQL driver

    "github.com/alextanhongpin/dbtx"
    "github.com/alextanhongpin/dbtx/postgres/durable/repository"
)

sqlDB, err := sql.Open("postgres", os.Getenv("DATABASE_URL"))
// Apply the schema through your migration tool (repository.Migrations is an
// embed.FS), or directly. Applying it twice is safe; constructors never run DDL.
_, err = sqlDB.ExecContext(ctx, repository.Schema)
atomic := dbtx.New(sqlDB) // pass this same *dbtx.DB to your repositories and to durable
```

Your own queries go through `atomic.DBTx(ctx)`. Inside
`atomic.RunInTx(ctx, func(txCtx context.Context) error {...})` they use the
transaction, and so does every durable call given `txCtx`. That is how a job,
an event or a stored response commits with your business change.

### Transaction rules that apply to every package

- **A failed durable call inside your transaction loses the transaction.**
  Durable calls that write through `RunInTx` mark your transaction
  rollback-only when they fail. Even if you ignore the error, your outer
  `RunInTx` rolls back and returns `dbtx.ErrRollbackOnly`. To handle the error
  and still commit, wrap the call in `atomic.RunInSubTx`:

  ```go
  err := atomic.RunInTx(ctx, func(txCtx context.Context) error {
      err := atomic.RunInSubTx(txCtx, func(txCtx context.Context) error {
          _, err := client.Submit(txCtx, req)
          return err
      })
      if err != nil && !errors.Is(err, durable.ErrRequestMismatch) {
          return err
      }
      return saveOrder(txCtx) // still commits
  })
  ```

  `txlock.Lock` and `TryLock` are the exception: they already use a savepoint.

- **Some calls must not run inside a transaction** and return
  `durable.ErrTxInContext` if they do: `keys.Do`, `DoSteps` and `Begin` (the
  claim must be visible to concurrent retries at once), and `lease` activities
  and acquisitions (they hold no transaction while your work runs). Call them
  with a plain `ctx`; they open their own transactions for your writes.

- **Some calls require a transaction** and return `durable.ErrNotInTx`
  without one: `outbox.Publish` (unless `Config.AllowNoTx`), `jobs.Submit`
  with `Config.RequireTx`, `cache.InvalidateTx`, `txlock.Lock`/`TryLock`.

- Use one `*sql.DB` pool. `dbtx.New` DBs on the same pool share
  transactions; a DB on a different pool never joins them (use
  `dbtx.NewNamed` if you really need two pools).

### Handler errors

Wherever durable retries your code (job handlers, outbox handlers and
publishers), the error you return decides what happens next:

| Return | Effect |
| --- | --- |
| `nil` | Success |
| `durable.Permanent(err)` | Fail now, no more attempts (bad input, 4xx from an API) |
| `durable.RetryAfter(err, d)` | Retry no sooner than `d` (honour a `Retry-After` header) |
| any other error | Retry with exponential backoff and jitter until `MaxAttempts` |

Match library errors with `errors.Is`; the sentinels are in package
`durable` (see the [README](../README.md#errors)).

## Run work after a commit (jobs)

**Use case:** send a welcome email after signup. The email must go out if and
only if the user row committed, and never twice.

```go
client, _ := jobs.NewClient(jobs.Config{DB: atomic, Kinds: []string{"email.welcome"}, RequireTx: true})

// In the signup handler: the user row and the job commit together.
err := atomic.RunInTx(ctx, func(txCtx context.Context) error {
    if err := users.Insert(txCtx, u); err != nil {
        return err
    }
    _, err := client.Submit(txCtx, jobs.SubmitRequest{
        Kind: "email.welcome", Key: fmt.Sprintf("welcome:%d", u.ID), Payload: u,
    })
    return err
})

// In the worker process:
worker, _ := jobs.NewWorker(jobs.WorkerConfig{DB: atomic})
_ = worker.Register("email.welcome", func(ctx context.Context, x *jobs.Execution) (jobs.Result, error) {
    var u User
    if err := x.Decode(&u); err != nil {
        return jobs.Result{}, durable.Permanent(err)
    }
    _, err := x.RunStep(ctx, "send",
        func(ctx context.Context) (string, error) { return u.Email, nil },
        func(ctx context.Context, idempotencyKey string, to string) (string, error) {
            return mailer.Send(ctx, idempotencyKey, to) // pass the key to the provider
        })
    if err != nil {
        return jobs.Result{}, err
    }
    return jobs.Done(nil), nil
}, jobs.KindOptions{Mode: jobs.ModeActivity, Timeout: time.Minute})

runCtx, stop := context.WithCancel(ctx)
go worker.Run(runCtx)
// On SIGTERM: stop(), then wait for Run to return (it drains for up to 25s).
go (&jobs.Janitor{Client: client, Archive: true}).Run(ctx) // cleanup
```

**Guarantees**

- A job exists if and only if the transaction that submitted it committed.
- The same `Key` (within `Scope`) is accepted once for `Config.KeyRetention`
  (7 days): a resubmission returns the existing job (`Created == false`).
- The handler runs at least once. Each `RunStep` sends the same request with
  the same idempotency key on every attempt and, once its response is saved,
  is not called again. So a remote API that honours idempotency keys sees the
  effect once.
- `ModeTx` handlers run inside a transaction that also records the result, so
  purely local work (database writes) happens exactly once.

**Pitfalls**

- Register every kind in `Config.Kinds`, or `Submit` returns
  `ErrUnknownKind`; a worker only runs kinds it registered.
- Reusing a key with a different payload returns `ErrRequestMismatch`, and in
  a transaction that loses the transaction (see `RunInSubTx` above).
- Code outside `RunStep` re-runs on every attempt. Keep side effects in steps
  or in `x.Finalize`.
- `RunStep` is for `ModeActivity`. `ModeTx` returns `ErrRemoteStepInTx`
  because a remote call must not run while a transaction is open.
- Handlers must respect `ctx`: on shutdown, work that ignores cancellation
  past `DrainTimeout` makes `Run` return `ErrShutdownTimeout`.
- Without `Submit` in your transaction, there is no guarantee: submitting
  after commit can be lost by a crash, submitting before can run for a
  rolled-back row. Set `RequireTx: true` to make that an error.
- Failed jobs stay failed: watch `client.ListFailed` and use `Requeue`.

## Publish events to a broker (outbox)

**Use case:** publish `OrderPlaced` and `OrderPaid` to Kafka/NATS/SNS
reliably. Calling the broker after commit loses events on a crash; calling it
before announces orders that roll back.

```go
ob, _ := outbox.New(outbox.Config{DB: atomic, Topics: map[string]outbox.TopicConfig{
    "order.events": {Ordered: true}, // gapless Seq per AggregateKey
}})

err := atomic.RunInTx(ctx, func(txCtx context.Context) error {
    if err := orders.Insert(txCtx, o); err != nil {
        return err
    }
    _, err := ob.Publish(txCtx, outbox.Event{
        Topic: "order.events", Type: "order.placed", AggregateKey: "order:" + o.ID, Payload: o,
    })
    return err
})

// In one or more relay processes:
relay, _ := outbox.NewRelay(ob, outbox.RelayConfig{
    Publisher: outbox.PublisherFunc(func(ctx context.Context, msgs []outbox.Message) (int, error) {
        for i, m := range msgs {
            if err := broker.Send(ctx, m.Topic, m.AggregateKey, m.ID, m.Payload); err != nil {
                return i, err // the first i were accepted; the rest are retried
            }
        }
        return len(msgs), nil
    }),
})
go relay.Run(ctx)
```

To consume events inside the same service instead of a broker (update a read
model, a search table), pass `Handler` instead of `Publisher`: its writes
through `ctx` commit with the acknowledgement.

**Guarantees**

- An event is stored if and only if its transaction committed.
- Delivery is at least once: after a crash between publishing and recording,
  the event is sent again. `Message.ID` is stable across resends.
- On ordered topics, each aggregate's events get `Seq` 1, 2, 3... in commit
  order and are published one stream at a time, in order.
- A failing unordered event is retried with backoff up to `MaxAttempts` (10),
  then becomes a dead letter (`DeadLetters`, `Requeue`, `PurgeDead`).

**Pitfalls**

- Consumers must deduplicate (on `Message.ID`, or `AggregateKey` + `Seq`).
  Use `inbox` for that.
- Ordered topics need `AggregateKey` (`ErrAggregateRequired`). Keep
  aggregates small (one order, one account): a failing head blocks only its
  own stream, but it does block it (`HeadBlock`, the default). Choose
  `HeadPark` to skip it with a gap marker, and watch `Stream`/`Resume`.
- Return exactly how many messages, from the start of `msgs`, the broker
  accepted. Overstating it marks unsent events as published, and they are
  never retried.
- Nothing is deleted automatically: call `PurgePublished` and `PurgeDead`
  periodically.
- `Publish` outside a transaction is `ErrNotInTx`. Do not "fix" it with
  `AllowNoTx` unless the event really has no business write.

## Handle webhooks and messages once (inbox)

**Use case:** a payment provider sends `payment.succeeded` webhooks at least
once. Marking the invoice paid twice double-counts.

```go
ib, _ := inbox.New(inbox.Config{DB: atomic})

func webhook(w http.ResponseWriter, r *http.Request) {
    body, evt := verifySignature(r) // provider-specific
    _, err := ib.Receive(r.Context(), inbox.ModeDedup, inbox.Message{
        Source: "stripe", MessageID: evt.ID, Type: evt.Type, Payload: body,
    }, func(txCtx context.Context, msg inbox.Message) error {
        return invoices.MarkPaid(txCtx, evt.Invoice, evt.Amount) // through atomic.DBTx(txCtx)
    })
    if err != nil {
        http.Error(w, "retry", http.StatusInternalServerError) // provider redelivers
        return
    }
    w.WriteHeader(http.StatusOK) // Applied or Duplicate
}
```

Modes:

- `ModeDedup`: once per `Source` + `MessageID`. Webhooks, unordered topics.
- `ModeSequenced`: messages from an ordered outbox (`AggregateKey`, `Seq`).
  Applies only the next `Seq`, buffers early ones and applies them when the
  gap fills, ignores old ones. Pass `IsGap` through from `outbox.Message`.
- `ModeVersioned`: third-party sources with a version or timestamp; only a
  newer `Version` per `AggregateKey` is applied.
- `Enqueue` (needs `Config.Jobs`): store the message and submit a job in one
  transaction, then acknowledge at once. Use it when handling is slow or
  needs database-owned retries.

**Guarantees**

- The apply function's writes and the inbox record commit together: a
  message is applied once, even if delivered many times.
- If apply fails, nothing is recorded and the error is returned, so the
  sender retries. `Receive` itself never retries.

**Pitfalls**

- `MessageID` must be the sender's stable event ID, not a broker delivery
  tag or a fresh UUID, or every redelivery looks new.
- Side effects outside `txCtx` (HTTP calls, emails) are not covered; submit a
  job from apply, or use `Enqueue`.
- Acknowledge only when `err == nil`.
- Dedup records grow forever unless you call `PurgeMessages`; keep them
  longer than the sender's redelivery window.
- Sequenced streams can wait forever for a lost message: monitor `Gaps` and
  resolve with `SkipGap`; failing buffered messages are parked (`Parked`,
  `Unpark`, `Discard`).

## Idempotent HTTP endpoints (keys)

**Use case:** `POST /payments` with an `Idempotency-Key` header. Clients retry
on timeouts; there must be one payment and every retry gets the same answer.

```go
k, _ := keys.New(keys.Config{DB: atomic})

resp, err := k.Do(r.Context(), keys.Request{
    Scope: tenantID + ":payments.create", Key: r.Header.Get("Idempotency-Key"), Body: body,
}, func(txCtx context.Context) (keys.Response, error) {
    id, err := payments.Insert(txCtx, req) // commits with the stored response
    if err != nil {
        return keys.Response{}, err
    }
    return keys.Response{Status: 201, Body: mustJSON(map[string]any{"id": id})}, nil
})
switch {
case errors.Is(err, durable.ErrRequestMismatch): // 422: key reused with another body
case errors.Is(err, durable.ErrInFlight):        // 409: a duplicate is running now
case errors.Is(err, keys.ErrBackoff):            // 503 + Retry-After (errors.As *keys.BackoffError)
case errors.Is(err, keys.ErrExhausted):          // 500: MaxAttempts failed attempts
case err != nil:                                 // 500: this attempt failed; the client may retry
default:
    w.WriteHeader(resp.Status)
    w.Write(resp.Body)
}
```

To store a final business failure (card declined) so retries replay it
instead of trying again, return a response with a status together with
`durable.Permanent(err)`.

For requests with several steps that must each commit (reserve stock, then
charge, then create the order), use `DoSteps`: a retry resumes after the last
finished step.

**Guarantees**

- The function runs to success at most once per `Scope` + `Key` within
  `Retention` (24h); its writes commit atomically with the stored response.
- Retries with an equal body (compared as JSON) get the stored response.
- A crashed attempt is detected when its lease expires, and counts as an
  attempt.

**Pitfalls**

- `Do` must not run inside your transaction (`ErrTxInContext`); it opens one
  and gives you `txCtx`.
- Include the tenant or user in `Scope`, or two customers' keys collide.
- Bodies must be JSON. The replayed body is equal as JSON, not byte for byte.
- Calls to other systems inside the function are not rolled back with it.
  Pass an idempotency key derived from the request key to them, or move them
  to a job.
- Call `Purge` periodically.

## One worker at a time (lease)

**Use case:** every replica runs the same "close yesterday's invoices" loop,
but only one should do the work at a time (leader-only cron, singleton
consumer).

```go
locker, _ := lease.New(lease.Config{DB: atomic, Namespace: "cron"})

for range time.Tick(time.Minute) {
    err := locker.TryActivity(ctx, "close-invoices", func(ctx context.Context, l lease.Lease) error {
        // Heartbeats every LeaseDuration/3; ctx is cancelled if the lease is lost.
        result, err := closeInvoices(ctx)
        if err != nil {
            return err
        }
        return l.RunInFencedTx(ctx, func(txCtx context.Context) error {
            return saveRun(txCtx, result) // commits only while the lease is held
        })
    })
    if errors.Is(err, durable.ErrContended) {
        continue // another replica has it
    }
}
```

Use `Activity` to wait for the lease instead of skipping, and
`Locker.RunInFencedTx` for a short guarded transaction without long work.

**Guarantees**

- At most one holder can commit inside `RunInFencedTx` at a time.
- Each acquisition gets a larger fencing token (`l.Token()`).
- If the holder dies, the lease expires after `LeaseDuration` (30s) and
  another replica takes over.

**Pitfalls**

- Work outside `RunInFencedTx` can overlap with a successor's after a lease
  expires (a long GC pause, a partition). Writes to other tables or systems
  must carry the token: keep a `lock_token` column, write
  `... WHERE lock_token <= $token` and wrap the result in `lease.CheckFenced`
  to get `ErrStaleToken`.
- Watch `ctx` in long work; it is cancelled when the lease is lost.
- Not inside a transaction (`ErrTxInContext`).
- `Acquire`/`TryAcquire` do not heartbeat: call `Renew` yourself, then
  `Release`. Prefer `Activity`.
- For locking during one short transaction, `txlock` is simpler.

## Cache an expensive call (cache)

**Use case:** a product page shows a shipping quote from a slow, metered
carrier API. All replicas share one cache, and twenty simultaneous misses
should call the carrier once.

```go
c, _ := cache.New(cache.Config{DB: atomic, Prefix: "shipping:"})

q, err := c.GetOrCompute(ctx, "sku-1:SG",
    cache.Options{TTL: 10 * time.Minute, StaleFor: time.Hour},
    func(ctx context.Context) (Quote, error) { return carrier.Quote(ctx, "sku-1", "SG") })

// When the data behind it changes, invalidate in the same transaction.
err = atomic.RunInTx(ctx, func(txCtx context.Context) error {
    if err := warehouses.Move(txCtx, ...); err != nil {
        return err
    }
    return c.InvalidateTx(txCtx, "sku-1:SG")
})
```

`cache.Func` wraps a function so callers keep calling it like the original;
`cache.Idempotent` also refuses a cached response for a different request.

**Guarantees**

- One caller computes a missing or stale key at a time; others wait for its
  value (or get the stale value within `StaleFor`).
- Writes are versioned: a slow computation never overwrites a newer value or
  a later invalidation.
- `InvalidateTx` takes effect only if the transaction commits.

**Pitfalls**

- The table is UNLOGGED: a database crash empties it and replicas do not
  have it. Never store anything you cannot recompute.
- Values are JSON: unexported fields are lost, so cache plain structs.
- `TTL` is required. Without `StaleFor`, callers wait while one recomputes.
- Call `Purge` periodically.

## Recurring jobs (schedule)

**Use case:** build a sales report every day at 07:00 Singapore time, with
several replicas running and no leader election.

```go
client, _ := jobs.NewClient(jobs.Config{DB: atomic, Kinds: []string{"report.sales"}})
sched, _ := schedule.New(schedule.Config{DB: atomic, Jobs: client})

// On every start-up (creates or updates):
_ = sched.Register(ctx, schedule.Schedule{
    Name: "sales-report.daily", Spec: "0 7 * * *", TimeZone: "Asia/Singapore",
    Kind: "report.sales",
})
go sched.Run(ctx) // in every replica

// And a normal jobs worker for "report.sales". x.Key is
// schedule.TickKey(name, tick), "sales-report.daily@<tick in UTC>".
```

`Spec` is a five-field cron expression, `@daily`-style descriptors, or
`@every 15m` (at least 1s).

**Guarantees**

- Each tick becomes exactly one job, however many schedulers run.
- The job gets everything from `jobs`: retries, timeouts, failed list.
- After downtime, `MissedLatest` (default) runs only the latest missed tick;
  `MissedAll` catches up, `MissedNone` skips.
- `OverlapSkip` (default) drops a tick while the previous job is unfinished.

**Pitfalls**

- `Kind` must be in the jobs client's `Kinds`, and some worker must register
  it, or ticks pile up as pending jobs.
- Set `TimeZone`; the default is UTC.
- Ticks during `Pause` are not caught up after `Resume`.
- Removing a schedule from your code does not delete it: call `Delete`.

## Serialize updates to a row (txlock)

**Use case:** "read balance, check, write" for one account. Under READ
COMMITTED two concurrent withdrawals can both see 100 and both succeed.

```go
locks := txlock.New(atomic)

err := locks.WithLock(ctx, "account:"+id, txlock.Options{Wait: 5 * time.Second},
    func(txCtx context.Context) error {
        bal, err := accounts.Balance(txCtx, id)
        if err != nil {
            return err
        }
        if bal < amount {
            return ErrInsufficientFunds
        }
        return accounts.Debit(txCtx, id, amount)
    })

// Transfers: lock both. Keys are sorted, so A->B and B->A cannot deadlock.
err = locks.WithLocks(ctx, []string{"account:" + from, "account:" + to}, txlock.Options{}, transferFn)
```

Inside a transaction you already run, use
`locks.Lock(txCtx, opts, txlock.StringKey(...))` or `TryLock`.

**Guarantees**

- Two transactions holding the same key never overlap; the lock is released
  when the transaction commits or rolls back.
- `WithLock(s)` joins a transaction already in `ctx`.
- A failed `Lock`/`TryLock` (timeout, contention) leaves your transaction
  usable.

**Pitfalls**

- Everyone who touches the account must take the same lock. Advisory locks
  do not stop code that skips them.
- Bound waits with `Options.Wait`, not by cancelling `ctx` (the driver may
  discard the connection and your transaction with it).
- Hold locks briefly: no remote calls inside. For long work, use `lease`.
- Do not mix `Int64Key` and string keys for unrelated resources; they share
  one number space and can collide.
- `Lock`/`TryLock` without a transaction return `ErrNotInTx`.

## Testing your integration

`durabletest.NewDB(t)` gives each test a fresh database with the schema
applied (skipping the test when `DURABLE_TEST_DSN` is unset), and
`durabletest.Recorder` is an in-memory outbox publisher.

The examples in this module run under `go test` through
`durabletest.Main`, which you can reuse for your own runnable examples:

```go
func TestMain(m *testing.M) { os.Exit(durabletest.Main(m)) }
```

With `DURABLE_TEST_DSN` set, it creates an empty database for the test
binary and points `DATABASE_URL` at it; without, it skips `Example*`
functions so `go test` still passes.

```bash
DURABLE_TEST_DSN='postgres://user:pass@127.0.0.1:5432/postgres?sslmode=disable' go test ./...
```
