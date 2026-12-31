# lease

## Overview

Renewable ownership of a named resource, stored in `durable.leases`. An activity
runs long work while the lease is renewed; a fenced transaction runs short
database work that an expired owner cannot enter. Activities can overlap after
a lease expires, so external effects need their own fencing or idempotency.

Usage examples are in the [durable README](../README.md#lease). The local
deadline and heartbeat are in [internal/engine](../internal/engine/README.md).
For locks that last only one transaction, see [txlock](../txlock/README.md).

## Interface

- `New(Config) (*Locker, error)` requires `DB` with an ID and `Namespace`. Defaults: `LeaseDuration` 30s, `TransactionTimeout` 2s, `RequestTimeout` 5s, `CleanupTimeout` 2s, `RetryInterval` 50ms. `[lease.go:Config.withDefaults]`
- `Locker.Acquire` waits through contention; `Locker.TryAcquire` returns `ErrContended`. Both return a `Lease`. `[lease.go:Locker.Acquire]`
- `Lease` has `Key`, `Token`, `Done`, `Err`, `Renew`, `Release` and `RunInFencedTx`. `[lease.go:Lease]`
- `Locker.Activity` and `Locker.TryActivity` acquire, renew while the function runs, and release. `[activity.go:Locker.Activity]`
- `Locker.RunInFencedTx` and `Locker.TryRunInFencedTx` acquire, run one guarded transaction, and release. `[activity.go:Locker.RunInFencedTx]`
- `WithLeaseDuration` overrides the lease duration of one acquisition. `[lease.go:WithLeaseDuration]`
- `CheckFenced` turns a fenced resource write that matched no rows into `ErrStaleToken`. `[lease.go:CheckFenced]`
- `ErrContended`, `ErrLeaseLost`, `ErrReleased`, `ErrLeaseBusy`, `ErrTxInContext` and `ErrStaleToken` are the same values as in package `durable`. `[lease.go:ErrContended]`

## Invariants

- Do not acquire, renew, release or start a fenced transaction from a context that carries a transaction on the same pool; it returns `ErrTxInContext`. `[lease.go:Locker.checkContext]`
- `Acquire` and `TryAcquire` do not renew. Call `Renew` before the local deadline (request start plus five sixths of the lease), or use `Activity`. `[lease.go:Locker.Acquire]` `[../internal/engine/keeper.go:SafeDeadline]`
- Tokens increase per namespace and key. Use the token of your own acquisition, never one looked up later. `[../repository/schema.sql:durable.acquire_lease]`
- Never delete rows from `durable.leases`: they hold the token history. After promoting a replica or restoring a backup, run `durable.advance_fencing()` before work resumes. `[../repository/schema.sql:durable.advance_fencing]`
- A fenced transaction locks the lease row first and runs at READ COMMITTED, so a successor cannot acquire until it ends. `[lease.go:held.RunInFencedTx]`
- The fenced function must finish within `TransactionTimeout`, which also sets the PostgreSQL statement, lock and idle timeouts. `[lease.go:held.RunInFencedTx]`
- Lifecycle calls on one lease do not nest: `Renew`, `Release` or another `RunInFencedTx` during a fenced transaction is rejected. `[../internal/engine/keeper.go:Keeper.BeginOp]`
- Check `TxOutcomeError` before retrying a fenced transaction: `TxUnknown` may have committed, and `TxCommitted` means that only the release failed. `[lease.go:held.RunInFencedTx]` `[activity.go:Locker.runInFencedTx]`
- `Activity` waits for the function to return, even after its context is cancelled. It returns an error if `ctx` ended or the lease was lost, even when the function returned nil. Do not call `Release` inside the function: `Activity` then returns `ErrReleased`. `[activity.go:Locker.activity]`
- Writes outside a fenced transaction should store the token and use the condition `lock_token <= $token`. `[lease.go:CheckFenced]`
- Lease durations are at least 6ms, other durations at least 1ms, and `TransactionTimeout` at most 2147483647ms. `[lease.go:Config.validate]`

## Side Effects

- Inserts and updates rows in `durable.leases`; `Release` clears the owner and keeps the row and its token. `[../repository/queries/lease.sql:ReleaseResourceLease]`
- Acquisition takes a short transaction-level advisory lock. A hash collision can cause brief false contention, never two owners. `[../repository/schema.sql:durable.acquire_lease]`
- Each held lease runs a monitor goroutine until it expires, is lost or is released; activities also run a heartbeat. `[lease.go:Locker.newHeld]` `[activity.go:Locker.activity]`
- A failed or late acquisition is cleaned up with a second statement, even after `ctx` ends, bounded by `CleanupTimeout`. `[lease.go:Locker.cleanupOwner]`
- An activity that loses its lease calls `Observer` with `EventLeaseLost`. `[activity.go:Locker.activity]`

## Verification

- Run: `(cd postgres/durable && go test ./lease/...)`
- Needs PostgreSQL through `DURABLE_TEST_DSN`, or `DATABASE_URL` when that is unset (see [durabletest](../durabletest/README.md)). Without either, database tests and examples skip, so a pass proves little.
