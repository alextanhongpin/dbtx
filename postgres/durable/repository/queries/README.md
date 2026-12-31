# queries

## Overview

Hand-written sqlc input for the durable packages, one file per feature. sqlc
generates [postgres](../postgres/README.md) from these files and `../schema.sql`.

## Interface

- `lease.sql`: shared lease transitions, resource leases, timeouts, database clock and tokens, advisory locks. `[lease.sql:LeaseRenew]`
- `keys.sql`: claim, finish, release, abort and purge idempotency keys. `[keys.sql:BeginKey]`
- `jobs.sql`: submit, claim, checkpoint, steps, finish, cancel, requeue, archive and purge executions. `[jobs.sql:ClaimExecutions]`
- `outbox.sql`: insert, claim, publish, dead-letter, replay and purge events, and manage ordered streams. `[outbox.sql:ClaimUnorderedEvents]`
- `inbox.sql`: record, buffer, drain, park and purge messages, and report gaps. `[inbox.sql:RecordMessage]`
- `schedule.sql`: upsert, pause, resume, delete, pick and advance schedules. `[schedule.sql:NextDueSchedule]`
- `cache.sql`: load, store, compute leases, compare-and-swap, invalidate and purge. `[cache.sql:LoadCacheEntry]`

## Invariants

- Run these only after `lease_lock`, `lease_finish` or `lease_expire` succeeded in the same transaction, because they do not check owner or token: `SetExecutionFinished`, `SaveCheckpoint`, `InsertStep`, `FinishStep`, `FinishAttempt`, `SetKeyResponse`, `SetKeyCheckpoint`, `SetStreamPosition`, `MarkStreamPublished`, `MarkEventGap`. The one exception is an admin skip, which runs `MarkEventGap` and then `ActivateStream` in one transaction to fence out the relay. `[jobs.sql:SaveCheckpoint]` `[outbox.sql:MarkEventGap]`
- Claim queries filter with `now()` so that partial indexes apply, and leave the final check to `durable.lease_grant`. Keep `FOR UPDATE SKIP LOCKED` on the candidates. `[jobs.sql:ClaimExecutions]`
- `ReleaseKey` and `AbortKey` clear ownership without `lease_finish`, so they must keep matching owner, token and `in_flight`. `[keys.sql:AbortKey]`
- `MarkEventsPublished` matches owner but not token, so each claim must use a new owner id. `[outbox.sql:MarkEventsPublished]`
- `ActivateStream` and `RewindStream` must take a new token, which fences out a relay that still holds the stream. `[outbox.sql:RewindStream]`
- `NextHeadSeq` and the event insert must share a transaction, or a rollback would leave a hole in the sequence. `[outbox.sql:NextHeadSeq]`
- `PurgeExecutions` and `PurgeArchivedExecutions` keep rows that an unexpired key still refers to; `ArchiveExecutions` moves them, since keys resolve against the archive too. `[jobs.sql:PurgeExecutions]`
- `PurgeInboxMessages` must keep `buffered` rows. Purging any other row ends deduplication for that message ID. `[inbox.sql:PurgeInboxMessages]`
- Cache invalidation writes a tombstone with a new version, and `StoreComputed` stores only over a lower version, so a token taken before the invalidation cannot overwrite it while the tombstone exists. `PurgeCache` may delete a tombstone once no compute lease is live; if the key is then claimed again, the new row starts at version 0 and an older token can store. `[cache.sql:StoreComputed]` `[cache.sql:PurgeCache]`
- `UpsertSchedule` keeps `next_run_at` while spec and time zone are unchanged, and never changes `paused`. `[schedule.sql:UpsertSchedule]`
- An empty string means no filter only for `topic` in `CountEvents`, `DeadEvents` and `PurgeDeadEvents`, `kind` and `error_contains` in `ListFailedExecutions` and `RequeueFailedExecutions`, and `source` in `ListParked`. Elsewhere it is matched literally. `[outbox.sql:PurgeDeadEvents]`
- NULLs that sqlc cannot type are replaced by sentinels: the zero UUID for no execution and the epoch for no retry time. Callers must map them back. `[keys.sql:BeginKey]`

## Side Effects

- None until executed: the files are read only when sqlc generates code. The queries write to the `durable` tables. `[jobs.sql:InsertExecution]`

## Verification

- Regenerate from the repository root after a change: `go tool sqlc generate -f postgres/durable/repository/sqlc.yaml`
- Then compile: `(cd postgres/durable && go build ./repository/postgres/...)`
- There are no tests here. The feature packages run the queries: `(cd postgres/durable && go test ./...)`. Needs PostgreSQL through `DURABLE_TEST_DSN`, or `DATABASE_URL` when that is unset; database tests skip without either.
