# inbox

## Overview

Applies incoming messages once. `Receive` runs the apply function in the same
transaction that records the message. Out-of-order sequenced messages are
buffered and applied in order by a drain. `Enqueue` hands a message to
[jobs](../jobs/README.md) instead of applying it.

Usage examples are in the [durable README](../README.md#inbox). Ordered topics
of [outbox](../outbox/README.md) produce the sequence numbers `ModeSequenced`
expects.

## Interface

- `New(Config) (*Inbox, error)` requires `DB`. `Jobs` is needed only by `Enqueue` and `Job`; `MaxAttempts` defaults to 10. `[inbox.go:New]`
- `Inbox.Receive(ctx, mode, msg, apply)` returns `Applied`, `Duplicate`, `Buffered` or `GapSkipped`. `[inbox.go:Inbox.Receive]`
- `Mode` values: `ModeDedup` (per source and message ID), `ModeSequenced` (per source and aggregate, only `last+1` is applied), `ModeVersioned` (only newer versions are applied). `[inbox.go:Mode]`
- `Inbox.Enqueue` records a message and submits a job in one transaction, and returns `Enqueued` with the job ID, or `Duplicate` with a zero ID; `Inbox.Job` finds that job. `[inbox.go:Inbox.Enqueue]`
- `Inbox.Drain` applies buffered messages that are next in line. `[inbox.go:Inbox.Drain]`
- Gap tools: `Inbox.Gaps` lists waiting streams, `Inbox.SkipGap` moves past missing messages. `[inbox.go:Inbox.SkipGap]`
- Parked-message tools: `Inbox.Parked`, `Inbox.Unpark` (retry), `Inbox.Discard` (skip). `[inbox.go:Inbox.Discard]`
- `DrainError` describes the message a drain stopped at; it matches `ErrParked` when that message is parked. `[inbox.go:DrainError]`
- `Inbox.PurgeMessages` deletes old dedup records of one source; `limit <= 0` means 1000. `[inbox.go:Inbox.PurgeMessages]`

## Invariants

- Acknowledge the broker only when `Receive` returns a nil error. On an error the returned `Result` has no meaning. `[inbox.go:Inbox.Receive]`
- `apply` must write through the `txCtx` it is given, or its effects do not commit with the inbox record. `[inbox.go:ApplyFunc]`
- `Source` and `MessageID` are required and must be stable across redeliveries. Sequenced messages also need `AggregateKey` and `Seq >= 1`; versioned ones need `AggregateKey`. `[inbox.go:Inbox.validate]`
- Sequenced and versioned modes decide duplicates by `Seq` or `Version`, not by `MessageID`. An equal version is a duplicate. `[inbox.go:Inbox.receiveVersioned]`
- Sequenced and versioned calls lock the `inbox_streams` row before anything else, so one stream is processed by one transaction at a time. `drainLocked` requires that lock. `[inbox.go:Inbox.lockStream]`
- `IsGap` skips `apply` in dedup and sequenced modes only; versioned mode ignores it. `[inbox.go:Inbox.receiveVersioned]`
- A drain applies each message in a savepoint and stops at the first failure or parked message, which keeps the stream in order. Earlier messages stay applied, unless `ctx` was cancelled or a database error occurred, which rolls back the whole call. `[inbox.go:Inbox.drainLocked]`
- `Receive` does not return a drain failure, because the message it was given was applied. `Drain`, `SkipGap`, `Unpark` and `Discard` return it as `*DrainError` after committing. If they joined a transaction in `ctx`, nothing is committed yet: commit it despite the `*DrainError`, or the recorded attempt and the applied messages are lost. `[inbox.go:Inbox.drainTx]`
- A buffered message is parked when its failed attempts reach `MaxAttempts`. A cancelled context does not count as an attempt. `[../repository/queries/inbox.sql:RecordBufferedFailure]` `[inbox.go:Inbox.drainLocked]`
- `Receive` does not check the buffer for the message it is given. If seq `last+1` is already buffered (its drain failed) and is redelivered, it is applied directly and its buffered row stays. `Gaps` then keeps listing the stream, and `SkipGap` on it applies that old message again and moves the stream position backwards. Before calling `SkipGap`, check that `Gap.NextBuffered` is greater than `Gap.LastApplied`. `[inbox.go:Inbox.receiveSequenced]` `[inbox.go:Inbox.SkipGap]`
- `Discard` accepts only seq `last+1`. `SkipGap` rejects a stream whose next message is already buffered. `[inbox.go:Inbox.Discard]` `[inbox.go:Inbox.SkipGap]`
- `Config.Jobs` must use a `dbtx.DB` that joins the same transaction as `Config.DB`, or the record and the job do not commit together. `[inbox.go:Inbox.Enqueue]`
- `Enqueue` overwrites the request's `Scope` and `Key` with `inbox` and `Source:MessageID`; the message payload is used only when `req.Payload` is nil. `[inbox.go:Inbox.Enqueue]`
- Keep dedup records longer than the source may redeliver. Stream positions and buffered messages are never purged. `[inbox.go:Inbox.PurgeMessages]`

## Side Effects

- Writes `durable.inbox_messages`, `durable.inbox_streams` and `durable.inbox_pending`, and joins a transaction in `ctx`. `[inbox.go:Inbox.record]` `[../repository/queries/inbox.sql:BufferMessage]`
- `Enqueue` also writes the job and its idempotency key through `jobs.Client.Submit`. `[inbox.go:Inbox.Enqueue]`
- Calls `Config.Observer` with `EventInboxGap`, `EventStreamBlocked` and `EventStreamParked` inside the transaction, before it commits. `[inbox.go:Inbox.recordFailure]`
- Starts no background work: drains run only inside a call. `[inbox.go:Inbox.Drain]`

## Verification

- Run: `(cd postgres/durable && go test ./inbox/...)`
- Needs PostgreSQL through `DURABLE_TEST_DSN`, or `DATABASE_URL` when that is unset (see [durabletest](../durabletest/README.md)). Without either, database tests and examples skip, so a pass proves little.
