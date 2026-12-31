# keys

## Overview

Idempotency for synchronous requests. `Begin` claims a `(scope, key)` pair with
a renewed lease; the first caller does the work and stores a response that
later callers with the same request receive. Every claim counts as an attempt,
and failed attempts can wait for a backoff or exhaust the key.

Usage examples are in the [durable README](../README.md#keys). The lease keeper
is in [internal/engine](../internal/engine/README.md).

## Interface

- `New(Config) (*Keys, error)` requires `DB`. Defaults: `InFlightTTL` 30s, `Retention` 24h, `RequestTimeout` 5s, `MaxAttempts` 10, no backoff. `[keys.go:New]`
- `Keys.Do` runs a function in a transaction that also stores its response, or replays the stored one. `[keys.go:Keys.Do]`
- `Keys.DoSteps` runs steps that commit one at a time and resumes from the last checkpoint. Each step returns a `Result` with exactly one of `Checkpoint` or `Response`. `[keys.go:Keys.DoSteps]`
- `Keys.Begin` returns a `Claim` whose `State` is `Acquired`, `InFlight`, `Backoff`, `Completed`, `Failed`, `Exhausted` or `Linked`. `[keys.go:State]`
- An acquired claim ends with `Claim.Complete`, `Claim.Fail`, `Claim.Abort` or `Claim.Release`; `Claim.SaveCheckpoint` keeps it held, and `Claim.Done` and `Claim.Err` report its loss. `[keys.go:Claim]`
- `Derive(parts...)` builds an unambiguous key from business identifiers. `[keys.go:Derive]`
- `Keys.Purge(ctx, limit)` deletes expired keys; `limit <= 0` means 1000. `[keys.go:Keys.Purge]`
- Errors: `BackoffError` (matches `ErrBackoff`), `ErrExhausted` and `ErrInvalidResult`, besides the shared `durable` errors. `[keys.go:BackoffError]`

## Invariants

- `Begin`, `Do` and `DoSteps` must not run inside a transaction on the same pool; they return `ErrTxInContext`. `[keys.go:Keys.Begin]`
- `Complete` and `SaveCheckpoint` must run inside the transaction that holds the work; without one they return `ErrNotInTx`. `Fail` joins a transaction if there is one. `[keys.go:Claim.finish]` `[keys.go:Claim.SaveCheckpoint]`
- `Scope` and `Key` are required. `Body` must be JSON, is compared as `jsonb`, and defaults to `{}`. `[keys.go:Keys.Begin]`
- `Complete`, `Fail` and `SaveCheckpoint` lock the row and check owner, token and expiry first, so a lost claim gets `ErrLeaseLost` and its transaction must roll back. The SQL behind `Abort` and `Release` checks only owner and token, and changes nothing if another caller took the claim over. `[keys.go:Claim.finish]` `[keys.go:Claim.abort]`
- The heartbeat stops when a finishing call starts. If the transaction around `Complete` then rolls back, call `Abort` or `Release`, or the key stays in flight until its lease expires. `[keys.go:Claim.Complete]`
- Keep `Retention` longer than the longest request. The retention clock starts at the first claim and heartbeats do not extend it; an expired key is claimed again even while its lease is live. `[../repository/schema.sql:durable.begin_key]`
- Only `Release` gives an attempt back. A crash, panic, error or cancelled context spends one. `[keys.go:Claim.Release]` `[keys.go:Keys.DoSteps]`
- A `durable.Permanent` error is stored and replayed only with a response whose `Status` is not zero. Otherwise it counts as a failed attempt that may run again. `[keys.go:Keys.DoSteps]`
- A replayed stored failure returns the response together with a permanent error. `[keys.go:Keys.DoSteps]`
- `durable.RetryAfter` overrides `Config.Backoff` for the next attempt. `[keys.go:Claim.abort]`
- Use non-empty checkpoint names: an empty name means that no step has finished. `[keys.go:Checkpoint]`
- Keys linked to an execution by package [jobs](../jobs/README.md) share this table; `Do` returns `ErrRequestMismatch` for them. `[keys.go:Keys.DoSteps]`

## Side Effects

- Inserts, updates and deletes rows in `durable.idempotency_keys`, and advances `durable.fencing_seq`. `[../repository/queries/keys.sql:BeginKey]`
- `Release` deletes a key that has no other attempt and no checkpoint. `[../repository/queries/keys.sql:ReleaseKey]`
- An acquired claim runs heartbeat and monitor goroutines until it is finished or lost. Cancelling the `ctx` given to `Begin` does not stop them, so always finish a claim, or its key stays in flight while the process lives. `[keys.go:Keys.Begin]`
- `Abort` and `Release` still write after `ctx` is cancelled, bounded by `RequestTimeout`. `[keys.go:Claim.abort]`
- `Purge` deletes expired keys of every scope, including job keys, but none with a live lease. `[../repository/queries/keys.sql:PurgeKeys]`
- Calls `Config.Observer` with `EventLeaseLost` when a claim is lost. `[keys.go:Keys.Begin]`

## Verification

- Run: `(cd postgres/durable && go test ./keys/...)`
- Needs PostgreSQL through `DURABLE_TEST_DSN`, or `DATABASE_URL` when that is unset (see [durabletest](../durabletest/README.md)). Without either, database tests and examples skip, so a pass proves little.
