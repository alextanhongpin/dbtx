# txlock

## Overview

Serializes work with transaction-scoped PostgreSQL advisory locks, which are
released on commit or rollback. For work that should not hold a transaction
open, use [lease](../lease/README.md). Usage examples are in the
[durable README](../README.md#txlock).

## Interface

- `New` returns a `Locker` for a `*dbtx.DB`. `[txlock.go:New]`
- `WithLock` / `WithLocks` run a function holding one or more string keys; `WithKeys` accepts any key kind. `[txlock.go:Locker.WithKeys]`
- `TryWithLock` / `TryWithLocks` / `TryWithKeys` return `ErrContended` instead of waiting, without calling the function. `[txlock.go:Locker.TryWithKeys]`
- `Lock` / `TryLock` take locks in the transaction already carried by ctx. `[txlock.go:Locker.Lock]`
- `StringKey`, `Int64Key`, `PairKey` and `StringPairKey` build a `Key`. `[txlock.go:Key]`
- `Options.Wait` bounds waiting. `[txlock.go:Options]`
- `ErrContended` and `ErrNotInTx` are the shared `durable` errors. `[txlock.go:ErrContended]`

## Invariants

- `Lock` and `TryLock` require a transaction in ctx that the Locker's DB would join (same pool for `dbtx.New`, same id for `dbtx.NewNamed`), else they return `ErrNotInTx`. `[txlock.go:Locker.Lock]`
- When joining a transaction, the locks last until that transaction ends, not until the function returns. `[txlock.go:Locker.run]`
- Keys must be sorted and de-duplicated before locking. The order holds within one call only; a transaction that makes several calls must order them itself to avoid deadlock. `[txlock.go:Locker.run]`
- `StringKey` and `Int64Key` share the bigint lock space, and the two pair kinds share the two-int4 space. Unrelated resources can collide within a space, but not across the two. `[txlock.go:Key.lockQuery]`
- Changing a hash function or its seed changes which lock a key maps to, so old and new processes would stop excluding each other. `[txlock.go:Key.lockQuery]`
- A zero `Key`, an empty string part, no keys, a nil function, or a `Wait` that is negative or above PostgreSQL's maximum returns `ErrInvalidArgument`. `[txlock.go:Locker.run]`
- `Wait` is set as `lock_timeout`, which applies to each lock statement, so a call with n keys can wait up to about n times `Wait`. Zero sets no timeout and leaves the session's `lock_timeout` in force. `[txlock.go:Locker.lockAll]`
- The previous `lock_timeout` must be restored before the function runs, so its own statements are not bounded by `Wait`. `[txlock.go:Locker.lockAll]`
- Inside a caller's transaction, locking must stay in a savepoint: a failure then releases the locks taken by that call and leaves the transaction usable. `[txlock.go:Locker.inSavepoint]`
- In a joined transaction, bound waiting with `Options.Wait`, not by cancelling ctx: the driver may discard the connection of a cancelled statement, which ends the caller's transaction. `[txlock.go:Options]`
- The savepoint covers only locking. An error from the function is returned without rolling back its writes in a joined transaction. `[txlock.go:Locker.run]`

## Side Effects

- Without a transaction in ctx, `With*` and `TryWith*` begin one, and commit it when the function returns nil. `[txlock.go:Locker.run]`
- Takes `pg_advisory_xact_lock` or `pg_try_advisory_xact_lock` locks, visible to every client of the same database. `[txlock.go:Key.lockQuery]`
- Changes `lock_timeout` for the transaction while waiting with a positive `Wait`. `[txlock.go:Locker.lockAll]`
- Holds a database connection for the whole call. `[txlock.go:Locker.run]`

## Verification

- Run from the repository root: `(cd postgres/durable && go test -race ./txlock/...)`
- Needs PostgreSQL through `DURABLE_TEST_DSN`, or `DATABASE_URL` when that is unset; without either, database tests and examples skip.
