# engine

## Overview

The lease runtime behind `lease`, `keys`, `jobs` and `outbox`. `Keeper` tracks
one lease in memory: a conservative deadline, heartbeats and a single terminal
cause. `Row` performs the fenced database transitions through the
`durable.lease_*` functions in the [schema](../../repository/README.md). `lease`
uses only `Keeper`, because its table has separate functions.

## Interface

- `NewKeeper` starts tracking a lease from the time the acquiring request was sent; `SafeDeadline` computes the same local deadline. `[keeper.go:NewKeeper]`
- `RenewFunc` renews in the database: `ok=false` means the lease is lost, an error means the result is unknown. `[keeper.go:RenewFunc]`
- `Keeper.Err`, `Done` and `TTL` report state; `Lose` and `Close` end the lease locally. `[keeper.go:Keeper.Err]`
- `Keeper.Renew` renews once. `BeginOp`, `RenewLocked` and `EndOp` are its parts, for callers that combine renewal with other work. `[keeper.go:Keeper.Renew]`
- `Keeper.Protect` and `Unprotect` replace the deadline while a transaction holds the lease row. `[keeper.go:Keeper.Protect]`
- `Keeper.Run` sends heartbeats; `Supervise` runs a function with heartbeats and cancels its context on loss; `CancelWork` cancels that context without ending the lease. `[keeper.go:Keeper.Supervise]`
- `Row` identifies a held row and offers `Renew`, `Lock`, `Finish` and `Expire`. `[row.go:Row]`
- `Finish` describes the closing status, delay, error and attempt change; `Ptr` builds its optional fields. `[row.go:Finish]`

## Invariants

- `sent` must be taken before the acquiring request is issued. The local deadline is `sent + TTL - TTL/6`, so it falls before the database expiry. `[keeper.go:SafeDeadline]`
- The first terminal cause is final. A renewal that succeeds after the lease became terminal must not revive it. `[keeper.go:Keeper.terminalLocked]`
- A renewal error leaves the existing deadline in place; only `ok=false` or the deadline itself ends the lease. `[keeper.go:Keeper.RenewLocked]`
- Every successful `BeginOp` needs exactly one `EndOp`. A user operation may wait for a heartbeat, but overlapping user operations return `ErrLeaseBusy`, because waiting could deadlock a reentrant call. `[keeper.go:Keeper.BeginOp]`
- `EndOp` requests an immediate renewal only after a user operation. Doing so after a heartbeat would make heartbeats run without a pause. `[keeper.go:Keeper.EndOp]`
- Call `Protect` only while the transaction holds the lease row lock, and always follow it with `Unprotect`. `[keeper.go:Keeper.Protect]`
- Cancelling the work context, by `CancelWork` or through the parent context, also stops heartbeats. Work that continues afterwards has only the time left on the current lease. `[keeper.go:Keeper.Supervise]`
- `Supervise` waits for `fn` even if `fn` ignores cancellation, and does not recover panics; callers must recover inside `fn`. `[keeper.go:Keeper.Supervise]`
- Each keeper needs a `Close` or another terminal cause; until then its monitor goroutine keeps running. Do not call `Close` while holding the keeper's lock. `[keeper.go:Keeper.monitor]`
- In a transaction that writes feature columns, call `Row.Lock`, `Finish` or `Expire` first, and stop if it returns false. `[row.go:Row.Lock]`
- `RequireUnexpired=false` accepts an expired lease whose owner and token still match, meaning nobody reclaimed the row. Use it while holding the row lock. The outbox relay also uses it without a lock when it returns or fails an event or releases a stream. `[row.go:Finish]`
- In `Finish`, a nil `Delay` keeps `run_at`, a nil `LastError` keeps `last_error`, and a pointer to `""` clears it. `[row.go:Row.Finish]`
- `Row.Table` is cast to `regclass` and must name a table with the lease columns. `durable.lease_contract` lists missing ones. `[row.go:Row]`

## Side Effects

- `NewKeeper` starts one goroutine that runs until the lease is terminal. `[keeper.go:NewKeeper]`
- `Run` calls the renew function about every TTL/3, each call bounded by the current deadline and by `min(requestTimeout, TTL/3)`. `[keeper.go:Keeper.Run]`
- `Supervise` starts two more goroutines and joins them before returning. `[keeper.go:Keeper.Supervise]`
- `Row` methods update or lock one row through the given queries; they join a transaction only if the queries were built on it. `[row.go:Row.Finish]`

## Verification

- Run from the repository root: `(cd postgres/durable && go test ./internal/engine/...)`
- Needs PostgreSQL through `DURABLE_TEST_DSN`, or `DATABASE_URL` when that is unset; both tests skip without either. They cover `Row` and the lease functions only.
- `Keeper` has no tests of its own. Use `(cd postgres/durable && go test -race ./lease/... ./jobs/... ./keys/... ./outbox/...)`, with the same database.
