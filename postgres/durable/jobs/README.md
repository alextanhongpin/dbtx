# jobs

## Overview

Durable executions on `durable.executions`: submitted once per idempotency key,
claimed by workers with fenced leases, retried with backoff and resumable from
checkpoints. `ModeTx` runs each handler call inside a transaction that also
records its outcome. `ModeActivity` runs the handler outside a transaction with
a renewed lease.

Usage examples are in the [durable README](../README.md#jobs). Lease handling
is in [internal/engine](../internal/engine/README.md). [inbox](../inbox/README.md)
and [schedule](../schedule/README.md) submit jobs through this package.

## Interface

- `NewClient(Config) (*Client, error)` requires `DB` and at least one kind. Defaults: queue `default`, `KeyRetention` 7 days, `MaxPayloadBytes` 1 MiB, `MaxKeyLength` 255 bytes. `[client.go:NewClient]`
- `Client.Submit` stores an execution or returns the one already linked to its key. `[client.go:Client.Submit]`
- `Client.Get`, `Client.GetByKey` and `Client.Await` read executions, including archived ones; `Client.Cancel` stops one. `[client.go:Client.Get]` `[client.go:Client.Cancel]`
- Operator calls: `Client.ListFailed`, `Client.Requeue`, `Client.RequeueFailed`, `Client.OldestPayloadVersions`. `[admin.go:Client.Requeue]`
- Cleanup calls: `Client.Purge`, `Client.Archive`, `Client.PurgeArchive`, `Client.PurgeKeys`; `Janitor.Run` repeats them until `ctx` ends. `[admin.go:Janitor.Run]`
- `NewWorker(WorkerConfig)`, `Worker.Register(kind, handler, KindOptions)`, `Worker.Run`, `Worker.RunOnce`, `Worker.Ready`. `[worker.go:Worker.Run]`
- `Handler` returns `Done(output)` to finish or `Next(name, data)` to save a checkpoint and be called again. `[execution.go:Handler]`
- `Execution` gives the handler `Decode`, `Checkpoint`, `DecodeCheckpoint`, `RunStep`, `RemoteKey` and `Finalize`. `[execution.go:Execution]`
- `ErrShutdownTimeout` is returned by `Run` when handlers outlive `DrainTimeout` plus `FinalizeTimeout`. `[worker.go:ErrShutdownTimeout]`

## Invariants

- `Submit` accepts only kinds in `Config.Kinds`, and needs a transaction when `RequireTx` is set. Compensation submissions skip the kind check. `[client.go:Client.Submit]` `[worker.go:Worker.compensate]`
- A resubmitted key matches on kind and payload only. A different queue, run time or attempt limit is ignored; a different kind or payload returns `ErrRequestMismatch`. `[client.go:submit]`
- Claims go through `durable.lease_grant`; renewing, finishing and expiring a lease go through `engine.Row`. Lock the row before writing checkpoints, steps or outcomes: with `locked` or `lockOutcome`, or with `Row.Renew` at the start of a tx-mode step. `[../repository/queries/jobs.sql:ClaimExecutions]` `[execution.go:Execution.locked]` `[worker.go:Worker.processTx]`
- When a handler returns `Done`, success is accepted on an expired lease if owner and token still match under the row lock. `Finalize` and the start of a tx-mode step need an unexpired lease. Retry, failure, cancel and hand-back need one too, unless the transaction already holds the lock. `[worker.go:Worker.complete]` `[execution.go:Execution.Finalize]`
- A success also wins over a pending cancel request; a failure with a cancel request is recorded as cancelled. `[worker.go:Worker.complete]` `[worker.go:Worker.recordFailure]`
- The mode is fixed at the first claim, so changing `KindOptions.Mode` affects only executions that have not started. `[../repository/queries/jobs.sql:StartAttempt]`
- `RunStep` and `Finalize` work only in activity mode. `RunStep` returns `ErrRemoteStepInTx` in tx mode, which fails the execution without a retry. `[execution.go:Execution.RunStep]` `[worker.go:Worker.recordFailure]`
- `RunStep` saves the request before the call and resends the saved request with the same key. Step names must be unique and stable within an execution. `[execution.go:Execution.RunStep]`
- After an error from `Finalize`, check `TxOutcomeError`: `TxUnknown` means the commit may have succeeded. After success, the handler's own result is ignored. `[execution.go:Execution.Finalize]`
- A claim is not cancelled by the worker's context, only by `RequestTimeout`, so shutdown does not lose a committed claim. Keep it that way. `[worker.go:Worker.claimKind]`
- When a claim fails partway, the executions it had already started run anyway, and `RunOnce` returns their number together with the error. The ones granted but not started wait for their lease to expire and lose that attempt. `[worker.go:Worker.claim]` `[worker.go:Worker.claimKind]`
- A tx-mode step that exceeds `StepTimeout` rolls back and waits for its lease to expire. The attempt is spent, its error is not stored and `EventLeaseLost` is observed. `[worker.go:Worker.processTx]`
- Shutdown of `Run` hands unfinished work of both modes back without spending an attempt. Cancelling the context of `RunOnce` has no such rule. `[worker.go:Worker.handBack]` `[worker.go:Worker.RunOnce]`
- Workers reap only kinds they registered, and only after `ReapGrace` (default the larger of `LeaseDuration` and `FinalizeTimeout`). `[worker.go:Worker.reap]`
- Register `Kind+".compensate"` when `Compensate` is set. The compensation key is the execution ID and its payload includes the error. While that key is remembered, another final failure after `Requeue` is recorded but submits no new compensation, whatever its error. `[worker.go:Worker.compensate]`
- Every `Requeue` grants the number of attempts the execution was submitted with: the first one saves it in `requeue_attempts`, and each sets `max_attempts` to `attempts` plus that number. For an execution requeued before migration 0002, the limit it had at the migration counts as the original. Archived executions cannot be requeued. `[../repository/queries/jobs.sql:RequeueExecution]`
- `Purge` and `PurgeArchive` keep an execution while its key is remembered; `Archive` does not wait for the key. `[../repository/queries/jobs.sql:PurgeExecutions]`

## Side Effects

- Writes `durable.executions`, `durable.execution_attempts`, `durable.execution_steps`, `durable.executions_archive` and `durable.idempotency_keys`. `[client.go:submit]` `[admin.go:Client.Archive]`
- `Archive` drops steps and stores attempts as JSON in the archive row. `[../repository/queries/jobs.sql:ArchiveExecutions]`
- `PurgeKeys` deletes expired keys of every scope, including those of package [keys](../keys/README.md). `[admin.go:Client.PurgeKeys]`
- `Worker.Run` polls the database, runs up to `Concurrency` handler goroutines and renews activity leases every third of the lease. `[worker.go:Worker.Run]` `[worker.go:Worker.processActivity]`
- `Janitor.Run` and `Worker.Run` do not return or report database errors; they try again on the next pass. `Janitor.Observer` is never called. `[admin.go:Janitor.Run]` `[worker.go:Worker.Run]`
- Calls `Observer` for success, retry, failure, cancel, hand-back and lost leases, often before the transaction commits. A successful `Finalize` reports `EventSucceeded` twice. `[worker.go:Worker.observe]` `[worker.go:Worker.processActivity]`
- The reaper finishes the execution but leaves its last `execution_attempts` row without an outcome. `[worker.go:Worker.reap]`

## Verification

- Run: `(cd postgres/durable && go test ./jobs/...)`
- Needs PostgreSQL through `DURABLE_TEST_DSN`, or `DATABASE_URL` when that is unset (see [durabletest](../durabletest/README.md)). Without either, database tests and examples skip, so a pass proves little. `kill_test.go` starts the test binary again as a child process.
