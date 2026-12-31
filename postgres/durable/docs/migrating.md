# Migrating from the standalone modules

`postgres/durable` replaces seven standalone modules that were removed from
this repository: `postgres/lock`, `lease`, `idempotent`, `jobs`, `outbox`,
`inbox` and `cache`. Their tagged versions stay on the Go module proxy, so
nothing breaks until you upgrade. This guide maps each one to its
replacement and gives a cut-over plan.

Read this first:

- **Everything is new tables.** The old modules kept their tables in the
  PostgreSQL schema `dbtx` (`dbtx.leases`, `dbtx.jobs`, ...). `durable` keeps
  its own in the schema `durable`. Nothing migrates automatically, and old and
  new code running side by side do **not** see each other's rows. The two
  schemas can live in one database, so you can apply
  [repository/schema.sql](../repository/schema.sql) before you deploy and drop
  the `dbtx.*` objects once you are done.
- **One module, one `*dbtx.DB`.** Each old module had its own `Repository`
  interface and a `repository.New(*sql.DB)` adapter. `durable` has neither:
  every constructor takes a `Config` with the `*dbtx.DB` your repositories use
  and returns `(value, error)`. Constructors never run DDL.
- **One error vocabulary.** Errors are the shared sentinels in
  `github.com/alextanhongpin/dbtx/postgres/durable` (`durable.ErrContended`,
  `ErrNotFound`, `ErrRequestMismatch`, `ErrInFlight`, `ErrNotInTx`, ...), and
  `durable.Permanent` and `durable.RetryAfter` replace each module's own
  versions. Match them with `errors.Is`.
- **PostgreSQL 16+.** The old `jobs`, `outbox` and `inbox` schemas called
  `uuidv7()` (PostgreSQL 18), and old `lease` asked for 17+. `durable` generates
  IDs in Go and needs 16+.

The "after" snippets below are compiled as examples in
[example_migrate_test.go](../example_migrate_test.go). The SQL copy statements
were run against PostgreSQL 16 with both schemas applied (old schemas from the
last commit before removal), and the copied rows were then read back through
the `durable` API (replay, mismatch, job dedup, relay, inbox dedup, lease
tokens).

Contents: [lock → txlock](#lock--txlock) ·
[lease → lease](#lease--lease) · [idempotent → keys](#idempotent--keys) ·
[jobs → jobs](#jobs--jobs) · [outbox → outbox](#outbox--outbox) ·
[inbox → inbox](#inbox--inbox) · [cache → cache](#cache--cache) ·
[Cleaning up](#cleaning-up)

---

## lock → txlock

`github.com/alextanhongpin/dbtx/postgres/lock` →
`github.com/alextanhongpin/dbtx/postgres/durable/txlock`. No schema on either
side: both use transaction-scoped advisory locks.

Before:

```go
err := db.RunInTx(ctx, func(ctx context.Context) error {
    if err := lock.Lock(ctx, "user:123"); err != nil {
        return err
    }
    ok, err := lock.TryLock(ctx, "user:456")
    if err != nil || !ok {
        return err
    }
    return nil
})
```

After:

```go
locker := txlock.New(db) // the *dbtx.DB whose transactions it joins

// Opens a transaction, or joins the one in ctx.
err := locker.WithLock(ctx, "user:123", txlock.Options{Wait: 5 * time.Second},
    func(txCtx context.Context) error { return nil })

// Inside a transaction you already run:
err = db.RunInTx(ctx, func(txCtx context.Context) error {
    if err := locker.Lock(txCtx, txlock.Options{}, txlock.StringKey("user:123")); err != nil {
        return err
    }
    err := locker.TryLock(txCtx, txlock.StringKey("user:456"))
    if errors.Is(err, txlock.ErrContended) {
        return nil // was ok == false
    }
    return err
})
```

| `lock` | `txlock` |
| --- | --- |
| `Lock(ctx, key)` | `Locker.Lock(txCtx, opts, keys...)`, or `WithLock`/`WithKeys` to get a transaction too |
| `TryLock(ctx, key) (bool, error)` | `Locker.TryLock(txCtx, keys...) error`: `ErrContended` instead of `false` |
| `NamedLock`, `NamedTryLock` (by `dbtx` ID) | `txlock.New(db)`: the Locker uses that DB's ID |
| `string` key | `StringKey(s)` (**hash changed**, see below) |
| `int64` key | `Int64Key(n)` (same PostgreSQL lock) |
| `Pair[int32]{a, b}` | `PairKey(a, b)` (same PostgreSQL lock) |
| `Pair[string]{a, b}` | `StringPairKey(a, b)` (**hash changed**) |
| `Hash32`, `Hash64` | no equivalent: hashing happens in SQL |
| `ErrLockOutsideTx` | `txlock.ErrNotInTx` (= `durable.ErrNotInTx`), from `Lock`/`TryLock` only |
| — | `WithLocks`/`TryWithLocks`/`WithKeys`/`TryWithKeys`: several keys, sorted and de-duplicated; `Options.Wait` (a server-side `lock_timeout`) |

Behaviour that changed:

- **The string hash changed.** `lock` hashed strings in Go with FNV-1a
  (`Hash64` for a key, `Hash32` for each half of a `Pair[string]`). `txlock`
  hashes in PostgreSQL with `hashtextextended(key, 0)` (pairs:
  `hashtext(k1), hashtext(k2)`). `"hello world"` locked bigint
  8618312879776256743 before and 6947366892317592103 now, so **old and new
  code taking the same string key do not exclude each other.** `int64` and
  `Pair[int32]` keys lock the same PostgreSQL lock as before.
- **All or nothing.** Every call takes all its keys or none. In a joined
  transaction locking runs in a savepoint: a timeout, contention or error
  releases what that call took and leaves your transaction usable. With the
  old module, a failed `Lock` (say on `lock_timeout`) aborted your
  transaction, and locks taken before a failed `TryLock` stayed held.
- Bound waits with `Options.Wait`, not by cancelling `ctx`: how a cancelled
  statement affects the connection is up to the driver (lib/pq may discard
  it, which ends your transaction).
- Empty string keys are rejected with `durable.ErrInvalidArgument`.
- `int64` keys share the bigint space with hashed string keys; don't mix both
  kinds for unrelated resources (pairs use a separate space).

### Cutting over

For keys that are `int64` or `Pair[int32]`, nothing to do: old and new
instances take the same locks during a rolling deploy.

For string keys, pick one:

1. **Stop then start.** Deploy so no old instance runs while a new one does
   (recreate rather than rolling update). Locks are transaction-scoped, so
   there is no state to carry over.
2. **Bridge release.** Ship a release that takes both the new key and the
   key the old module computed, roll it out completely, then ship the release
   that drops the old key:

   ```go
   // postgres/lock's Hash64, copied into your code for the bridge release.
   func legacyHash64(key string) int64 {
       h := fnv.New64a()
       _, _ = h.Write([]byte(key))
       return int64(h.Sum64())
   }

   err := locker.WithKeys(ctx, []txlock.Key{
       txlock.StringKey(key),              // what txlock uses from now on
       txlock.Int64Key(legacyHash64(key)), // what lock.Lock(ctx, key) took
   }, txlock.Options{}, fn)
   ```

   Old instances hold the FNV lock; bridged instances take both, so each
   excludes the other. For `Pair[string]` keys, add
   `txlock.PairKey(fnv32(a), fnv32(b))` with FNV-1a 32-bit (`fnv.New32a`) in
   the same way. Bridged callers lock their keys in a fixed order, so they
   cannot deadlock each other; an old caller that held other locks while
   waiting could still deadlock with them, as it could before.

---

## lease → lease

`github.com/alextanhongpin/dbtx/postgres/lease` →
`github.com/alextanhongpin/dbtx/postgres/durable/lease`. Table `dbtx.leases` →
`durable.leases`.

The API is the same shape: `New(Config)`, `Acquire`/`TryAcquire`,
`Activity`/`TryActivity`, `RunInFencedTx`/`TryRunInFencedTx`, and a `Lease`
with `Token`, `Done`, `Err`, `Renew`, `Release`, `RunInFencedTx`. `Config` has
the same fields and defaults (`LeaseDuration` 30s, `TransactionTimeout` 2s,
`RequestTimeout` 5s, `CleanupTimeout` 2s, `RetryInterval` 50ms), plus
`Observer` and `Hooks`.

```go
locker, err := lease.New(lease.Config{DB: db, Namespace: "billing"})
err = locker.TryActivity(ctx, "order:123", func(ctx context.Context, l lease.Lease) error {
    var token int64 = l.Token() // was uint64
    return l.RunInFencedTx(ctx, func(txCtx context.Context) error { return nil })
}, lease.WithLeaseDuration(time.Minute))
var outcome *durable.TxOutcomeError // was *lease.TxOutcomeError
```

| `lease` (old) | `durable/lease` |
| --- | --- |
| `LockOption` | `Option` |
| `Lease.Token() uint64` | `Lease.Token() int64` |
| — | `Lease.Key()`, `CheckFenced` (turns a fenced write that matched no row into `ErrStaleToken`) |
| `Config.WithDefaults()`, `Config.Validate()` | unexported; `New` applies and checks them |
| `TxOutcome`, `TxOutcomeError`, `TxCommitted`/`TxRolledBack`/`TxUnknown` | `durable.TxOutcome`, `durable.TxOutcomeError`, `durable.TxCommitted`/... |
| `ErrContended`, `ErrLeaseLost`, `ErrReleased`, `ErrLeaseBusy`, `ErrTxInContext` | same names in `lease`, now aliases of the `durable` errors |
| `ErrInvalidConfig`, `ErrInvalidOption`, `ErrTokenExhausted` | `durable.ErrInvalidConfig`, `durable.ErrInvalidArgument`, `durable.ErrTokenExhausted` |

Behaviour that changed: none that a correct caller relies on. `Activity`
releases the lease and re-raises if `fn` panics, and lease loss is reported to
`Config.Observer`.

### Cutting over

Old and new lockers use different tables, so **they do not exclude each
other**. Fencing tokens also matter: if your resource rows store the token
(`lock_token <= $token` writes), a fresh `durable.leases` row would start
again at token 1 and every fenced write would fail with `ErrStaleToken`.

1. Stop every old holder in the namespace (or all old instances) and wait at
   least `LeaseDuration`.
2. Copy the token history, so new tokens continue above the old ones:

   ```sql
   INSERT INTO durable.leases (namespace, key, token)
   SELECT namespace, key, fencing_token FROM dbtx.leases
   ON CONFLICT (namespace, key) DO UPDATE
   SET token = greatest(durable.leases.token, EXCLUDED.token);
   ```

   Copied rows have no owner, so they can be acquired at once; the next
   acquisition gets the old token + 1. The statement is safe to run again.
3. Start the new instances.

---

## idempotent → keys

`github.com/alextanhongpin/dbtx/postgres/idempotent` →
`github.com/alextanhongpin/dbtx/postgres/durable/keys`. Table
`dbtx.idempotency_keys` → `durable.idempotency_keys` (shared with job keys).

Before:

```go
idem := idempotent.New(repository.New(sqlDB))
idem.Lease, idem.TTL, idem.MaxAttempts = 30*time.Second, 24*time.Hour, 10
res, err := idem.Do(ctx, "idem-123", func(ctx context.Context, p idempotent.Params) (*idempotent.Result, error) {
    if p.Checkpoint.Name == "started" { // ... step 1 ...
        return &idempotent.Result{Checkpoint: &idempotent.Checkpoint{Name: "charged"}}, nil
    }
    return &idempotent.Result{Response: &idempotent.Response{Status: "completed", Data: []byte(`{"id":1}`)}}, nil
}, idempotent.Request{Data: []byte(`{"amount": 100}`)})
```

After:

```go
k, err := keys.New(keys.Config{
    DB:          db,
    InFlightTTL: 30 * time.Second, // was Lease
    Retention:   24 * time.Hour,   // was TTL
    MaxAttempts: 10,
    Backoff:     durable.ExponentialBackoff(time.Second, time.Minute), // was BaseBackoff/MaxBackoff
})
req := keys.Request{Scope: "payments.create", Key: "idem-123", Body: json.RawMessage(`{"amount": 100}`)}
resp, err := k.DoSteps(ctx, req, func(txCtx context.Context, cp keys.Checkpoint) (keys.Result, error) {
    if cp.Name == "" { // ... step 1 ...
        return keys.Result{Checkpoint: &keys.Checkpoint{Name: "charged"}}, nil
    }
    return keys.Result{Response: &keys.Response{Status: 201, Body: json.RawMessage(`{"id": 1}`)}}, nil
})
```

A request with one step uses `k.Do(ctx, req, func(txCtx) (keys.Response, error))`.

| `idempotent` | `keys` |
| --- | --- |
| `New(repo)` + fields `Lease`, `TTL`, `MaxAttempts`, `BaseBackoff`, `MaxBackoff` | `New(Config{DB, InFlightTTL, Retention, MaxAttempts, Backoff})` |
| `Do(ctx, key, fn, req)` with Checkpoint/Response results | `DoSteps(ctx, req, fn)`; single step: `Do` |
| `Request{Data}` | `Request{Scope, Key, Body}`: `Scope` is new and required |
| `Response{Status: "completed"/"failed", Data, Error}` | `Response{Status int, Headers, Body}` (an HTTP-style response) |
| `Checkpoint{Name, Data}` | `Checkpoint{Name, Data}` (first name is `""`, was `"started"`) |
| `Result{Checkpoint, Response}` | `Result{Checkpoint, Response}` |
| a `Response` with `Status: "failed"` | return `durable.Permanent(err)` with a response whose `Status` is non-zero, or `Claim.Fail` |
| `ErrRequestMismatch`, `ErrRequestInFlight` | `durable.ErrRequestMismatch`, `durable.ErrInFlight` |
| `ErrBackoff` | `*keys.BackoffError` (matches `keys.ErrBackoff`), with `RetryAfter` and `LastError` |
| `ErrMaxAttempts` | `keys.ErrExhausted`, marked `durable.Permanent` |
| `ErrClaimed` | `durable.ErrLeaseLost` |
| `ErrInvalidResult`, `ErrTxInContext` | `keys.ErrInvalidResult`, `durable.ErrTxInContext` |
| `Repository.Purge` | `Keys.Purge(ctx, limit)` (call until 0) |
| `Repository`, `Claim`/`Ack`/`Nack`/... | `Begin` + `Claim.Complete`/`Fail`/`Abort`/`Release`/`SaveCheckpoint` for manual control |
| `StatusRetryable` | no status: a key in backoff is `in_flight` with `retry_at` set (`keys.Backoff` state from `Begin`) |

Behaviour that changed:

- Keys are unique per `(Scope, Key)`, not per key. Use one scope per tenant
  and operation.
- An empty body is stored as `{}` (was JSON `null`). Bodies are compared with
  jsonb equality, as before.
- A failure stored with `Fail` replays with a `durable.Permanent` error and
  the stored response, so callers can tell a replayed failure from success.
- `Release` gives the attempt back (for transient errors outside the
  request's control); `Abort` spends it, as a handler error always did.
- The step function runs in its own transaction per step, and the response
  is stored in the same transaction as the last step's writes (as before,
  where each step ran in a savepoint of the row-locking transaction).

### Cutting over

During any overlap, an old and a new instance can each run the same key
once: they record keys in different tables. If that is not acceptable, stop
the old instances before starting the new ones.

Stored responses can be copied so retries after the switch still replay.
Pick the scope your new code passes and the status codes your handlers
returned (there was no HTTP status before), then, after the old instances
have stopped:

```sql
INSERT INTO durable.idempotency_keys
    (scope, key, request, status, response, attempts, last_error, expires_at, created_at, updated_at)
SELECT 'payments.create',                                   -- keys.Request.Scope in the new code
       idempotency_key,
       CASE WHEN request = 'null' THEN '{}' ELSE request END, -- empty bodies were null, are {} now
       status::text,
       jsonb_build_object('status', CASE status WHEN 'completed' THEN 200 ELSE 422 END)
         || CASE WHEN response = 'null' THEN '{}'::jsonb ELSE jsonb_build_object('body', response) END,
       attempts, error, expires_at, created_at, updated_at
FROM dbtx.idempotency_keys
WHERE status IN ('completed', 'failed') AND expires_at > now()
ON CONFLICT (scope, key) DO NOTHING;
```

The `Body` your new code sends must be the same JSON the old code sent as
`Request.Data`, or the copied key answers `ErrRequestMismatch`. Keys that were
`in_progress` or `retryable` are not copied: a new caller runs them from the
start, without the old checkpoint. Let them finish (or exhaust) on the old
instances first if their steps are not safe to repeat.

---

## jobs → jobs

`github.com/alextanhongpin/dbtx/postgres/jobs` →
`github.com/alextanhongpin/dbtx/postgres/durable/jobs`. Tables `dbtx.jobs`,
`dbtx.jobs_archive`, `dbtx.job_keys` → `durable.executions`,
`durable.executions_archive`, keys in `durable.idempotency_keys` (scope
`"jobs"` by default).

The old module had one untyped queue: one `Handler` per `Worker`. `durable`
routes by kind: register the kinds a client may submit and the handler for
each, in named queues. To migrate without rewriting handlers, put everything
under one kind and wrap the old handler:

```go
client, err := jobs.NewClient(jobs.Config{DB: db, Kinds: []string{"legacy"}})
res, err := client.Submit(ctx, jobs.SubmitRequest{
    Kind:    "legacy",
    Key:     "email:42",                         // was SubmitInput.IdempotencyKey
    Payload: json.RawMessage(`{"to": "a@b.c"}`), // was SubmitInput.Request
    RunAt:   time.Now().Add(time.Minute),        // was SubmitInput.Delay
})

worker, err := jobs.NewWorker(jobs.WorkerConfig{DB: db, Concurrency: 4})
err = worker.Register("legacy", func(ctx context.Context, x *jobs.Execution) (jobs.Result, error) {
    out, err := oldHandler(ctx, x.Payload) // job.ID → x.ID, job.FencingToken → x.Token
    if err != nil {
        return jobs.Result{}, err
    }
    return jobs.Done(out), nil
}, jobs.KindOptions{Mode: jobs.ModeActivity})
go (&jobs.Janitor{Client: client, Archive: true}).Run(ctx)
err = worker.Run(ctx)
```

`ModeActivity` matches the old worker: the handler runs outside a transaction
with a heartbeated lease. `ModeTx` instead runs it in a transaction that
commits its writes with the outcome.

| `jobs` (old) | `durable/jobs` |
| --- | --- |
| `NewSubmitter(repo, SubmitConfig)` | `NewClient(Config{DB, Kinds, Queue, KeyRetention, MaxPayloadBytes, MaxKeyLength, RequireTx})` |
| `Submit(ctx, SubmitInput{IdempotencyKey, Request, Delay, MaxAttempts})` | `Client.Submit(ctx, SubmitRequest{Kind, Key, Scope, Payload, RunAt, MaxAttempts, Queue, PayloadVersion})` |
| `SubmitResult{JobID, Status, Response, Error, Created}` | `SubmitResult{ID, Status, Output, Error, Created}` |
| `SubmitConfig.DefaultMaxAttempts` / `MaxAttemptsLimit` | default 10 per request / no limit |
| `SubmitConfig.MaxKeyLength`, `MaxRequestBytes` | `Config.MaxKeyLength`, `MaxPayloadBytes` |
| `NewWorker(repo, handler, WorkerConfig, log)` | `NewWorker(WorkerConfig{DB, ...})` + `Register(kind, handler, KindOptions)` |
| `Handler func(ctx, Job) (json.RawMessage, error)` | `Handler func(ctx, *Execution) (Result, error)`; `jobs.Done(output)`, `jobs.Next(checkpoint, data)` |
| `WorkerConfig.ShutdownGrace` (30s) | `DrainTimeout` (25s) |
| `WorkerConfig.HeartbeatTimeout` | `RequestTimeout` |
| `WorkerConfig.BatchSize` | none: claims fill free slots |
| `WorkerConfig.Backoff func(int32) time.Duration` | `WorkerConfig.Backoff` / `KindOptions.Backoff` (`durable.Backoff`) |
| `DefaultBackoff` (5s doubling to 15m) | `durable.DefaultBackoff` (1s doubling to 1h, up to +25% jitter) |
| `NewJanitor(repo, JanitorConfig, log)` | `&jobs.Janitor{Client, Interval, Retention, Archive, ArchiveRetention}` |
| `JanitorConfig.KeyTTL` (7d) | `Config.KeyRetention` (7d) |
| `JanitorConfig.ReapGrace` (janitor reaps) | `WorkerConfig.ReapGrace` (workers reap; default max(LeaseDuration, FinalizeTimeout)) |
| `Permanent`, `IsPermanent`, `RetryAfter` | `durable.Permanent`, `durable.IsPermanent`, `durable.RetryAfter` |
| `ErrIdempotencyKeyReuse` | `durable.ErrRequestMismatch` |
| `ErrInvalidInput` | `durable.ErrInvalidArgument` (or `durable.ErrInvalidConfig` from constructors) |
| `ErrLeaseLost`, `ErrShutdownTimeout` | `durable.ErrLeaseLost`, `jobs.ErrShutdownTimeout` |
| `ErrInvalidResponse`, `ErrInvalidData`, `ErrNoRows`, `ErrShutdown` | none: invalid JSON is `durable.ErrInvalidArgument` at submit |
| `*slog.Logger` | `WorkerConfig.Observer` |
| statuses `queued`, `running`, `error`, `success`, `failed` | `pending`, `running`, `pending` (with `RunAt` and `LastError`), `succeeded`, `failed`, plus `cancelled` |
| — | `Get`, `GetByKey`, `Cancel`, `Await`, `ListFailed`, `Requeue`, `RequeueFailed`, `Execution.RunStep`, `Finalize`, `KindOptions.Compensate`, `RunOnce` |

Behaviour that changed:

- **Kinds are required.** `Submit` of an unregistered kind fails with
  `durable.ErrUnknownKind`, and a worker only claims kinds it registered.
- **`Key` is optional.** Empty means no deduplication (the old module
  required one). Keys are matched within `Scope` (default `"jobs"`), and the
  stored request is `{"kind", "payload"}`, so the same key with another kind
  is `ErrRequestMismatch`.
- `RunAt` is a time from your clock; the old `Delay` was added on the
  database clock.
- Attempts are counted when claimed, as before, but a job interrupted by
  shutdown is handed back **without** spending its attempt (the old worker
  spent it), and a final attempt whose lease expired is failed by the workers
  after `ReapGrace`, not by the janitor.
- The default backoff is different (above). Set `WorkerConfig.Backoff` to keep
  the old schedule.
- `Submit` joins the transaction in `ctx`; set `RequireTx` to make that
  mandatory.

### Cutting over

Old and new workers claim from different tables, so running both is safe:
each runs only its own jobs. What can go wrong is a key submitted to both
sides during the overlap, which creates two jobs. Plans, from simplest:

- **Drain.** Switch producers to `jobs.Client` (new jobs go to `durable`),
  keep the old workers until `dbtx.jobs` has no `queued`, `running` or
  `error` rows, then stop them. Resubmissions of old keys during the window
  create new jobs; copy the finished jobs (second statement below) at the end
  so later resubmissions are answered.
- **Copy.** Stop old producers and workers, wait `LeaseDuration`, copy waiting
  and finished jobs with the SQL below, start new producers and workers.

The copy uses kind `"legacy"` and queue `"default"`; change both to the kind
you registered. Run it in one transaction, and delete or archive the copied
rows in `dbtx.jobs` so an old worker cannot run them again.

```sql
BEGIN;
-- Waiting jobs (and abandoned ones with attempts left) become pending executions.
WITH src AS (
    SELECT * FROM dbtx.jobs
    WHERE status IN ('queued', 'error')
       OR (status = 'running' AND visible_at <= now() AND attempts < max_attempts)
), ex AS (
    INSERT INTO durable.executions (id, queue, kind, scope, key, payload, status,
        attempts, max_attempts, run_at, last_error, created_at)
    SELECT id, 'default', 'legacy', 'jobs', idempotency_key, request, 'pending',
           attempts, max_attempts, visible_at, error, created_at
    FROM src
    ON CONFLICT (id) DO NOTHING
    RETURNING id, kind, key, payload
)
INSERT INTO durable.idempotency_keys (scope, key, request, status, execution_id, expires_at)
SELECT 'jobs', ex.key, jsonb_build_object('kind', ex.kind, 'payload', ex.payload), 'linked', ex.id,
       k.created_at + interval '7 days'                 -- the old KeyTTL
FROM ex JOIN dbtx.job_keys k ON k.idempotency_key = ex.key
ON CONFLICT (scope, key) DO NOTHING;

-- Finished jobs go to the archive, so resubmitting their keys returns them.
WITH src AS (
    SELECT * FROM dbtx.jobs WHERE status IN ('success', 'failed')
    UNION ALL
    SELECT * FROM dbtx.jobs_archive
), ar AS (
    INSERT INTO durable.executions_archive (id, queue, kind, scope, key, payload, payload_version,
        status, attempts, max_attempts, run_at, token, last_error, output,
        created_at, updated_at, finished_at)
    SELECT id, 'default', 'legacy', 'jobs', idempotency_key, request, 1,
           CASE status WHEN 'success' THEN 'succeeded' ELSE 'failed' END,
           attempts, max_attempts, visible_at, fencing_token, error,
           CASE WHEN status = 'success' THEN response END,
           created_at, updated_at, coalesce(processed_at, updated_at)
    FROM src
    ON CONFLICT (id) DO NOTHING
    RETURNING id, kind, key, payload
)
INSERT INTO durable.idempotency_keys (scope, key, request, status, execution_id, expires_at)
SELECT 'jobs', ar.key, jsonb_build_object('kind', ar.kind, 'payload', ar.payload), 'linked', ar.id,
       k.created_at + interval '7 days'
FROM ar JOIN dbtx.job_keys k ON k.idempotency_key = ar.key
WHERE k.created_at + interval '7 days' > now()
ON CONFLICT (scope, key) DO NOTHING;
COMMIT;
```

Copied jobs keep their IDs, attempts, last error and due time, so
`Client.GetByKey("jobs", key)` and `Submit` with the same key and payload
return them. A job still `running` with a live lease is not copied: stop its
worker and wait for the lease to expire first. Old fencing tokens are not
carried over; if a downstream system rejects stale tokens, it sees new
tokens from `durable.fencing_seq`, which may be smaller.

---

## outbox → outbox

`github.com/alextanhongpin/dbtx/postgres/outbox` →
`github.com/alextanhongpin/dbtx/postgres/durable/outbox`. Table `dbtx.outbox`
→ `durable.outbox_events` (plus `outbox_heads` and `outbox_streams` for
ordered topics).

Before:

```go
ob := outbox.New(repository.New(sqlDB))
_, err := ob.Enqueue(txCtx, outbox.EnqueueParams{
    AggregateType: "order", AggregateID: "o-1", EventType: "order.created", Payload: payload,
})
for {
    err := ob.Dequeue(ctx, 100, func(txCtx context.Context, m *outbox.Message) error { return send(m) })
    if errors.Is(err, outbox.ErrEOQ) { time.Sleep(time.Second) }
}
```

After:

```go
ob, err := outbox.New(outbox.Config{DB: db, Topics: map[string]outbox.TopicConfig{
    "order": {MaxAttempts: 10}, // unordered, like every old message
}})
_, err = ob.Publish(txCtx, outbox.Event{
    Topic: "order", AggregateKey: "o-1", Type: "order.created", Payload: payload,
})
relay, err := outbox.NewRelay(ob, outbox.RelayConfig{
    Handler: func(txCtx context.Context, m outbox.Message) error { return send(m) },
    // or Publisher: outbox.PublisherFunc(func(ctx, msgs) (int, error) {...}) for batches
})
err = relay.Run(ctx)
```

| `outbox` (old) | `durable/outbox` |
| --- | --- |
| `New(repo)` + `RequireTx`, `Backoff`, `Lease` | `New(Config{DB, Topics, AllowNoTx})` + `NewRelay(o, RelayConfig{LeaseDuration, ...})`; backoff per topic |
| `Enqueue(ctx, EnqueueParams)` | `Publish(txCtx, Event)` |
| `AggregateType`, `AggregateID`, `EventType` | `Topic` (registered), `AggregateKey`, `Type` |
| `EnqueueParams.MaxAttempts` (per message) | `TopicConfig.MaxAttempts` (per topic) |
| `EnqueueParams.AvailableAt` | `Event.RunAt` (unordered topics only) |
| `Dequeue(ctx, limit, fn)` in your loop, `ErrEOQ` when empty | `Relay.Run(ctx)` (polls), or `Relay.RunOnce(ctx)` returning how many were published |
| `HandlerFunc(txCtx, *Message)` | `RelayConfig.Handler` (`TxHandler`), or `RelayConfig.Publisher` for a broker |
| `Message{ID uuid, AggregateType, AggregateID, EventType, Payload, Attempts, ...}` | `Message{ID string, Topic, Type, AggregateKey, Seq, Headers, Payload, IsGap, Attempt}` |
| `ErrDeadLetter` from the handler | `durable.Permanent(err)` |
| `Backoff func(*Message) time.Duration` | `TopicConfig.Backoff` (`durable.Backoff`, by attempt) |
| `Count(ctx)` (visible messages) | `Count(ctx, topic) (Counts{Pending, Running, Dead}, error)` |
| `DeadLetters(ctx, int32) []*Message` | `DeadLetters(ctx, topic, int) []DeadEvent` (topic `""` for all; ordered by when events died) |
| `Requeue(ctx, id)` | `Requeue(ctx, id)` |
| `Purge(ctx, StatusDone, before)` | `PurgePublished(ctx, cutoff, limit)` |
| `Purge(ctx, StatusDead, before)` | none yet ([TODO](../TODO.md#parity-gaps-with-the-removed-modules)); `Requeue` or delete dead rows by hand |
| `ErrNotInTx`, `ErrTxInContext`, `ErrNotFound`, `ErrInvalidMaxAttempts`, `ErrLeaseExpired` | `durable.ErrNotInTx`, —, `durable.ErrNotFound`, —, — |
| — | ordered topics (`Ordered: true`, gapless `Seq` per aggregate, `HeadBlock`/`HeadPark`/`HeadStop`), `Headers`, `Stream`, `Resume`, `Skip`, `Replay` |

Behaviour that changed:

- **`Publish` requires a transaction by default** (`durable.ErrNotInTx`). The
  old `Enqueue` committed on its own unless `RequireTx` was set; set
  `AllowNoTx` to keep that.
- Topics must be registered (`durable.ErrUnknownTopic`).
- Handler errors spend an attempt; a shutdown or a failed transaction does
  not. A publish is bounded by `PublishTimeout` (at most half the lease).
- Delivery stays at least once and, on unordered topics, unordered. If you
  need per-aggregate order, use an ordered topic and consume it with
  `inbox.ModeSequenced`.

### Cutting over

Both relays can run at once: the old one drains `dbtx.outbox` while new code
publishes to `durable.outbox_events`. Since old messages were unordered,
consumers already tolerate the interleaving. The simplest plan:

1. Deploy the new code (`Publish` + `Relay`) and keep an old `Dequeue` loop
   running.
2. When `dbtx.outbox` has no `pending` or `processing` rows, stop the old
   loop. Handle `dead` rows with the old `DeadLetters`/`Requeue` first if you
   want them delivered.

If you cannot keep old code running, stop the old relay, wait for its lease,
and copy what was not delivered. Old IDs are kept, so consumers that
deduplicate on the message ID still work. Every topic you copy into must be
registered in the new `Config.Topics`, or no relay claims it:

```sql
INSERT INTO durable.outbox_events (id, topic, type, partition_key, payload,
    attempts, max_attempts, run_at, last_error, created_at)
SELECT id, aggregate_type, event_type, aggregate_id, payload,
       attempts, max_attempts, greatest(available_at, now()), last_error, created_at
FROM dbtx.outbox
WHERE status = 'pending'
ON CONFLICT (id) DO NOTHING;
```

This maps `aggregate_type` to the topic and `aggregate_id` to the partition
hint (`Message.AggregateKey` on unordered topics); adjust the mapping if your
topics are named differently.

---

## inbox → inbox

`github.com/alextanhongpin/dbtx/postgres/inbox` →
`github.com/alextanhongpin/dbtx/postgres/durable/inbox`. Table `dbtx.inbox` →
`durable.inbox_messages` (plus `inbox_streams` and `inbox_pending` for
sequenced streams).

The old inbox was a queue: `Enqueue` stored the message, a `Dequeue` loop
applied it with retries, backoff and dead letters. The new inbox applies a
message in the transaction that records it, or hands it to a job:

```go
in, err := inbox.New(inbox.Config{DB: db, Jobs: client}) // Jobs only for Enqueue
msg := inbox.Message{Source: "payments", MessageID: "m-1", Type: "PaymentCaptured", Payload: payload}

// Apply now; the broker redelivers on error.
res, err := in.Receive(ctx, inbox.ModeDedup, msg, func(txCtx context.Context, m inbox.Message) error {
    return apply(txCtx, m) // the old HandlerFunc body
})

// Or store and forward, with database-owned retries (closest to the old Dequeue loop).
res, jobID, err := in.Enqueue(ctx, msg, jobs.SubmitRequest{Kind: "payment.captured", MaxAttempts: 10})
```

With `Enqueue`, register a handler for the kind on a `jobs.Worker`; the job's
payload is the message payload and its key is `Source:MessageID` in scope
`"inbox"` (a `Source` that contains a colon gets a length prefix; use
`Inbox.Job` to find the job of a message).

| `inbox` (old) | `durable/inbox` |
| --- | --- |
| `New(repo)` + `Backoff`, `Lease`, `Ordered`, `OnError` | `New(Config{DB, Jobs, Observer, MaxAttempts})` |
| `Enqueue(ctx, CreateParams)` + `Dequeue(ctx, limit, fn)` | `Receive(ctx, mode, msg, apply)`, or `Enqueue(ctx, msg, jobs.SubmitRequest)` + a jobs worker |
| `MessageType`, `AggregateID` | `Type`, `AggregateKey` |
| `ErrExists` | `Result` `Duplicate` (no error) |
| `ErrDeadLetter` | with `Enqueue`: `durable.Permanent(err)` from the job handler |
| `MaxAttempts`, `AvailableAt` | with `Enqueue`: `SubmitRequest.MaxAttempts`, `RunAt` |
| `DeadLetters`, `Requeue` | with `Enqueue`: `jobs.Client.ListFailed`, `Requeue`, `RequeueFailed`; `Inbox.Job` finds a message's job |
| `Ordered: true` (one message per aggregate at a time, in arrival order) | none; `ModeSequenced` (producer sequence, e.g. from an ordered outbox) or `ModeVersioned` (newer version wins) |
| `Count` | none; `jobs.Client` for enqueued messages |
| `Purge(ctx, status, before)` | `PurgeMessages(ctx, source, cutoff, limit)` (dedup records) |
| `OnError` | errors are returned by `Receive`; drain failures go to `Observer` |
| — | `Drain`, `Gaps`, `SkipGap`, `Parked`, `Unpark`, `Discard` for sequenced streams |

Behaviour that changed:

- **`Receive` never retries.** If `apply` fails nothing is recorded and the
  error is returned: do not acknowledge the broker. Use `Enqueue` when you
  want the database to own retries.
- Dedup records outlive the work: purge them with `PurgeMessages` only after
  the source has stopped redelivering.
- Sequenced streams are new. `SkipGap` returns `durable.ErrNotFound` when
  nothing is buffered and `durable.ErrInvalidArgument` when the next message
  is already buffered (no gap: use `Drain`, `Unpark` or `Discard`); a
  `*inbox.DrainError` reports a buffered message that failed or is parked.

### Cutting over

The state that matters is which messages were received. Copy the message IDs
so a redelivery of anything the old inbox already took is a `Duplicate`:

1. Stop the old consumers that call `inbox.Enqueue` (leave the `Dequeue`
   workers running).
2. Copy the IDs:

   ```sql
   INSERT INTO durable.inbox_messages (source, message_id, status, received_at)
   SELECT source, message_id,
          CASE status WHEN 'dead' THEN 'skipped' ELSE 'applied' END,
          received_at
   FROM dbtx.inbox
   ON CONFLICT (source, message_id) DO NOTHING;
   ```

   `pending` and `processing` messages are recorded as applied on purpose:
   the old `Dequeue` workers still apply them, and the new inbox must not.
   Dead messages become `skipped`, so a redelivery is still ignored, as it
   was with `ErrExists`.
3. Start the new consumers (`Receive` or `Enqueue`).
4. Stop the old `Dequeue` workers once `dbtx.inbox` has no `pending` or
   `processing` rows. Deal with `dead` rows using the old `DeadLetters` and
   `Requeue` before you drop the table.

If old consumers used `Ordered`, keep the old workers until each aggregate is
drained before new messages of it are applied, or accept that the first new
messages of an aggregate can overtake old ones still queued.

---

## cache → cache

`github.com/alextanhongpin/dbtx/postgres/cache` →
`github.com/alextanhongpin/dbtx/postgres/durable/cache`. Unlogged table
`dbtx.cache` → unlogged `durable.cache`.

Before:

```go
c := cache.New(repository.New(sqlDB), cache.WithPrefix("books:"), cache.WithLease(30*time.Second))
err := c.Store(ctx, "1", book, time.Hour)
b, err := c.Load[Book](ctx, "1") // ErrNotExist when missing
b, loaded, err := c.LoadOrCreate(ctx, "2", func(ctx context.Context, key string) (Book, time.Duration, error) {
    return load(ctx, key), time.Hour, nil
})
```

After:

```go
c, err := cache.New(cache.Config{DB: db, Prefix: "books:"})
err = c.Set(ctx, "1", book, time.Hour, 0)
b, found, err := c.Get[Book](ctx, "1")
b, err = c.GetOrCompute(ctx, "2", cache.Options{TTL: time.Hour, ComputeTTL: 30 * time.Second},
    func(ctx context.Context) (Book, error) { return load(ctx, "2"), nil })
```

| `cache` (old) | `durable/cache` |
| --- | --- |
| `New(repo, WithPrefix(p), WithLease(d))` | `New(Config{DB, Prefix})`; lease is `Options.ComputeTTL` per call |
| `Prefix()` | none |
| `Load[T](ctx, key) (T, error)` | `Get[T](ctx, key) (T, found bool, error)` |
| `Store(ctx, key, v, ttl)` | `Set(ctx, key, v, ttl, staleFor)` |
| `LoadOrCreate(ctx, key, fn) (T, loaded, error)`, fn returns the TTL | `GetOrCompute(ctx, key, Options{TTL, StaleFor, ComputeTTL, OnContention, PollInterval, MaxWait}, fn) (T, error)` |
| `LoadOrStore`, `StoreOnce`, `CompareAndSwap` | same names, with a `staleFor` argument after `ttl` |
| `CompareAndDelete`, `LoadAndDelete`, `Exists`, `TTL` | same names |
| `Expire(ctx, key, ttl)` | `Expire(ctx, key, ttl, staleFor)` |
| `Delete(ctx, key)` | `Delete(ctx, key)`, or `InvalidateTx(txCtx, key)` to require a transaction |
| `Purge(ctx)` | `Purge(ctx, limit)` (call until 0) |
| `NoExpiration` | none: every TTL must be positive |
| `Func(fn, &FuncConfig{Cache, KeyFn})`, fn returns a TTL | `Func(FuncConfig{Cache, Key, Options}, fn)` |
| `Idempotent(fn, &FuncConfig{...})` | `Idempotent(FuncConfig{...}, fn)` |
| `ErrNotExist` | `found == false` from `Get`; `durable.ErrNotFound` elsewhere |
| `ErrConflict`, `ErrExists` | `cache.ErrConflict`, `cache.ErrExists`; `Idempotent` mismatch is `durable.ErrRequestMismatch` |
| `ErrRequestInFlight` | none: callers wait, compute, or get the stale value (below) |
| `ErrNegativeTTL` | `durable.ErrInvalidArgument` (also for a zero TTL) |

Behaviour that changed:

- **No `NoExpiration`.** `Set`, `GetOrCompute`, `Expire`, ... reject a zero
  TTL. Use a long TTL for values that rarely change.
- **Concurrent callers no longer fail.** While one caller computes a key,
  `LoadOrCreate` returned `ErrRequestInFlight` to the others. `GetOrCompute`
  serves the stale value (within `StaleFor`) or, with the default `Wait`,
  polls until the value appears, the computing caller fails, or `MaxWait`
  passes (0: as long as `ctx` allows), then computes itself.
  `OnContention: ComputeAnyway` computes at once. Set `MaxWait` or a `ctx`
  deadline where you relied on failing fast.
- **The TTL is fixed per call**, in `Options.TTL`, instead of returned by the
  compute function.
- **`Delete` is idempotent**: deleting a missing key is not an error. It
  leaves a versioned tombstone so a computation that started before it cannot
  store its stale result; `Purge` removes tombstones.
- Only fresh values count as present for `Exists`, `StoreOnce`,
  `LoadOrStore` and the compare operations; a compute lease does not (the
  old `StoreOnce` returned `ErrExists` and `LoadOrStore` returned
  `ErrRequestInFlight` while a value was being computed).
- `Delete` and the key-value writes join the transaction in `ctx`, so an
  invalidation commits or rolls back with the change that caused it.

### Cutting over

The cache is disposable (both tables are unlogged, so a crash empties them
anyway): there is no data to migrate, and the new cache starts empty. During
a rolling deploy each side has its own cache, so an invalidation by a new
instance does not reach an old instance's copy. If stale reads matter for
that window, delete the key through both caches, or shorten TTLs before the
deploy.

---

## Cleaning up

Once nothing uses the old modules, and you have handled what is left in their
tables (dead letters, unfinished jobs), drop their objects:

```sql
DROP TABLE IF EXISTS dbtx.leases, dbtx.idempotency_keys, dbtx.jobs, dbtx.jobs_archive,
    dbtx.job_keys, dbtx.outbox, dbtx.inbox CASCADE;
DROP VIEW IF EXISTS dbtx.live_cache;
DROP TABLE IF EXISTS dbtx.cache;
DROP FUNCTION IF EXISTS dbtx.acquire_lease, dbtx.renew_lease, dbtx.claim,
    dbtx.create_job, dbtx.touch_updated_at;
DROP TYPE IF EXISTS dbtx.idempotency_key_status, dbtx.job_status, dbtx.outbox_status, dbtx.inbox_status;
DROP SEQUENCE IF EXISTS dbtx.idempotency_fencing_token_seq;
```

Keep the `dbtx` schema itself if anything else of yours lives in it. Remove
the old modules from `go.mod` with `go mod tidy`.
