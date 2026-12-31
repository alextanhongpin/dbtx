# repository

## Overview

The PostgreSQL schema of the durable module, embedded for use by applications
and tests, and the input and output of its sqlc queries. `schema.sql` defines
the `durable` schema: tables, indexes and the functions that grant, renew, lock,
finish and expire leases. Requires PostgreSQL 16+.

## Interface

- `Schema` is the text of `schema.sql`. `[schema.go:Schema]`
- `Migrations` is an `embed.FS` with the files under `migrations/`. `[schema.go:Migrations]`
- Generic lease functions for any table with the lease columns: `lease_grant`, `lease_renew`, `lease_lock`, `lease_finish`, `lease_expire`, and `lease_contract` to list missing columns. `[schema.sql:durable.lease_grant]`
- Resource lease functions on `durable.leases`: `acquire_lease` returns a token, or 0 when contended; `renew_lease` returns false when lost. `[schema.sql:durable.acquire_lease]`
- `begin_key` claims an idempotency key and returns one of eight outcomes; `claim_unordered_events` claims outbox events with a limit per topic. `[schema.sql:durable.begin_key]`
- `set_local_timeouts` bounds the current transaction; `advance_fencing` moves the token sequence and all resource lease tokens forward after a failover or restore. `[schema.sql:durable.advance_fencing]`
- Tables: `leases`, `idempotency_keys`, `executions` with `execution_steps`, `execution_attempts` and `executions_archive`, `outbox_events` / `outbox_heads` / `outbox_streams`, `inbox_messages` / `inbox_streams` / `inbox_pending`, `schedules`, `cache`. `[schema.sql:durable.executions]`
- `sqlc.yaml` configures generation from `queries/` into `postgres/`. `[sqlc.yaml:sql]`
- [migrations](./migrations/README.md): numbered migration files. `[schema.go:Migrations]`
- [queries](./queries/README.md): sqlc input, one file per feature. `[sqlc.yaml:queries]`
- [postgres](./postgres/README.md): generated Go code. `[sqlc.yaml:out]`

## Invariants

- `schema.sql` must stay safe to apply repeatedly. `CREATE TABLE IF NOT EXISTS` does not change an existing table, so table changes also need a migration for installed databases. `[schema.sql:durable]`
- After changing `schema.sql`, copy it over `migrations/0001_init.sql` and regenerate the queries. A test compares the two files. A table or function change also needs a new numbered migration for installed databases. `[schema_test.go:TestInitMigrationMatchesSchema]`
- Never reset `durable.fencing_seq` and never delete rows from `durable.leases`: both keep fencing tokens increasing. `[schema.sql:durable.fencing_seq]`
- Run `advance_fencing` after promoting a replica or restoring a backup, before workers resume. It advances `fencing_seq` and the token of every row in `durable.leases`, so current resource lease holders are fenced out. Held executions, keys, events and streams keep their token until they are claimed again, so stop their workers first. `[schema.sql:durable.advance_fencing]`
- Lease expiry must be evaluated with `clock_timestamp()` after the row is locked; `now()` is fixed at transaction start, so time spent waiting would not count. The generic `lease_*` functions check it inside the locking statement, so a wait on an unchanged row may not be counted; owner and token still fence out a successor. `[schema.sql:durable.renew_lease]` `[schema.sql:durable.lease_renew]`
- `lease_grant` rechecks status, `run_at` and ownership, so callers may select candidates loosely, but only with `FOR UPDATE SKIP LOCKED`. When it counts attempts, it skips rows that reached `max_attempts`. `[schema.sql:durable.lease_grant]`
- `p_require_unexpired=false` skips only the expiry check; owner, token and status must still match. Use it while holding the row lock; the outbox relay (returning or failing an event, releasing a stream) and job completion also rely on it to accept an expired lease nobody reclaimed. `[schema.sql:durable.lease_finish]`
- A NULL lease or expiry time means no lease. `[schema.sql:durable.leases]`
- `begin_key` reuses an expired row with a new token and cleared response, attempts and checkpoint. This applies even if its holder still has a live lease, so retention should exceed the longest request. `[schema.sql:durable.begin_key]`
- An outbox event has an `aggregate_key` exactly when it has a `seq`, and `(topic, aggregate_key, seq)` is unique. `[schema.sql:durable.outbox_events]`
- Status columns are text with `CHECK` constraints; adding a status means changing the constraint in a migration. `[schema.sql:durable.executions]`
- Keep `SET jit = off` on `claim_unordered_events`: without it the planner overestimates the cost and compiles every claim. `[schema.sql:durable.claim_unordered_events]`

## Side Effects

- The Go package only embeds files; importing it runs no DDL. `[schema.go:Schema]`
- Applying the schema creates the `durable` schema and its objects, replaces its functions, and drops the old index `executions_pending_idx`. `[schema.sql:executions_claim_idx]`
- `durable.cache` is `UNLOGGED`: it is emptied after a crash and not replicated. `[schema.sql:durable.cache]`
- Deleting an execution also deletes its steps and attempts. `[schema.sql:durable.execution_steps]`

## Verification

- Run from the repository root: `(cd postgres/durable && go test ./repository/...)`. The upgrade test needs PostgreSQL, like the ones below.
- Lease functions and reapplying the schema: `(cd postgres/durable && go test ./internal/engine/... ./inbox/...)`. Needs PostgreSQL through `DURABLE_TEST_DSN`, or `DATABASE_URL` when that is unset; database tests skip without either.
