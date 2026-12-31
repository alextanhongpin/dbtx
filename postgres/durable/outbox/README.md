# outbox

## Overview

Stores events in the caller's transaction and relays them at least once.
Unordered topics publish events independently. Ordered topics give each
aggregate a gapless sequence and publish one stream at a time. A `Relay` sends
batches to a `Publisher`, or runs a `TxHandler` in the transaction that marks
the event published.

Usage examples are in the [durable README](../README.md#outbox). Consumers can
use [inbox](../inbox/README.md) to drop duplicates and restore order.

## Interface

- `New(Config) (*Outbox, error)` requires `DB` and at least one topic. `TopicConfig` defaults: 10 attempts, batch size 100, `HeadBlock`, `AdvancePerEvent`, `durable.DefaultBackoff`. `[outbox.go:New]`
- `Outbox.Publish(ctx, Event)` stores an event and returns its ID and `Seq`. `[outbox.go:Outbox.Publish]`
- `NewRelay(o, RelayConfig)`, `Relay.Run` and `Relay.RunOnce` deliver events. `[relay.go:NewRelay]`
- `Publisher.Publish` returns how many messages, from the start of the batch, were accepted; `PublisherFunc` adapts a function. `[outbox.go:Publisher]`
- `TxHandler` handles one `Message` inside the acknowledging transaction. `[relay.go:TxHandler]`
- Stream tools: `Outbox.Stream`, `Outbox.Resume`, `Outbox.Skip`, `Outbox.Replay`. `[admin.go:Outbox.Stream]`
- Dead-letter tools for unordered events: `Outbox.DeadLetters`, `Outbox.Requeue`, `Outbox.PurgeDead`. `[admin.go:Outbox.DeadLetters]`
- `Outbox.PurgePublished` deletes old published events; `Outbox.Count` returns pending, running and dead totals, not published ones. `[admin.go:Outbox.PurgePublished]`

## Invariants

- `Publish` needs a transaction in `ctx` unless `AllowNoTx` is set, and rejects unregistered topics. `[outbox.go:Outbox.Publish]`
- Ordered topics need an `AggregateKey`. Producers of one aggregate wait for each other until commit, so sequence order is commit order. `[../repository/queries/outbox.sql:NextHeadSeq]`
- `RunAt` applies to unordered events only; ordered topics ignore it. `[outbox.go:Outbox.Publish]`
- Never delete an unpublished ordered event: the relay expects seq `last+1` and will not pass a hole. Use `Skip`, which publishes a gap marker instead. `[relay.go:Relay.drainStream]` `[admin.go:Outbox.Skip]`
- Consumers must handle duplicates, using `Message.ID` or `(AggregateKey, Seq)`, and gap markers (`IsGap`, type `GapType`, payload `null`). `[outbox.go:Message]`
- Set exactly one of `RelayConfig.Publisher` and `RelayConfig.Handler`. A handler must write through its `ctx` to commit with the acknowledgement. `[relay.go:NewRelay]`
- Unordered events are claimed for all topics at once and their lease is not renewed. `PublishTimeout` is capped at half of `LeaseDuration` per call. After the first call of a claim, another one starts only while a full `PublishTimeout` would still leave a quarter of the lease; the events not reached go back without spending an attempt and keep their place in the queue. `[relay.go:Relay.hasTime]` `[relay.go:Relay.returnUntried]`
- This holds only if a `Publisher` or `Handler` returns when its `ctx` ends. One that runs on past the lease keeps the events behind it claimed: they lose the attempt spent at the claim, and on their last attempt another relay marks them dead untried. Slow handlers handle fewer events per claim; a smaller `BatchSize` avoids claiming events only to return them. `[relay.go:Relay.handleUnordered]`
- With a `Publisher`, only the first rejected message of a batch spends an attempt; later ones are returned unspent. With a `Handler`, each unordered event that fails spends its own attempt and the batch continues. Shutdown spends none. `[relay.go:Relay.runUnordered]` `[relay.go:Relay.handleUnordered]`
- Stream writes lock the stream's lease first, so a relay that lost the stream changes nothing. `[relay.go:Relay.locked]`
- A head that uses up `MaxAttempts`, or fails with `durable.Permanent`, follows `OnHeadFailure`: `HeadBlock` and `HeadStop` stop the stream until `Resume`, `HeadPark` turns the event into a gap marker. A failing gap marker is never parked again: under `HeadPark` it blocks the stream. `[relay.go:Relay.headFailed]`
- `MaxAttempts` is stored with each unordered event at publish time; ordered streams use the relay's current `TopicConfig`. `[outbox.go:Outbox.Publish]` `[relay.go:Relay.headFailed]`
- `AdvancePerBatch` affects only a `Publisher`; a handler always advances per event. `[relay.go:Relay.handleStream]`
- `Replay` checks only that `fromSeq` itself is retained, and it does not reactivate a blocked or stopped stream. `[admin.go:Outbox.Replay]` `[../repository/queries/outbox.sql:RewindStream]`

## Side Effects

- Writes `durable.outbox_events`, `durable.outbox_heads` and `durable.outbox_streams`. `[../repository/queries/outbox.sql:InsertOrderedEvent]`
- `Relay.Run` polls every `PollInterval`, creates missing stream rows and drains up to `Concurrency` streams in parallel, each with a heartbeat. `[relay.go:Relay.runStreams]`
- `Relay.Run` does not return or report errors from a pass; use `RunOnce` to see them. `[relay.go:Relay.Run]`
- Outcome writes run even after `ctx` ends, bounded by `RecordTimeout`. `[relay.go:Relay.recordCtx]`
- `Resume`, `Skip` and `Replay` issue a new token, which fences out a relay holding the stream. `[../repository/queries/outbox.sql:ActivateStream]`
- Calls `Observer` for retries, failures, lost leases and blocked or parked streams. An event that dies because its last lease expired is marked dead without an observation. `[relay.go:Relay.failEvent]` `[relay.go:Relay.runUnordered]`
- No automatic retention: call `PurgePublished` and `PurgeDead` periodically. `[admin.go:Outbox.PurgeDead]`

## Verification

- Run: `(cd postgres/durable && go test ./outbox/...)`
- Needs PostgreSQL through `DURABLE_TEST_DSN`, or `DATABASE_URL` when that is unset (see [durabletest](../durabletest/README.md)). Without either, database tests and examples skip, so a pass proves little.
