# cache

## Overview

Typed JSON cache on the UNLOGGED table `durable.cache`. When a value is missing
or stale, one caller computes it under a renewed compute lease while others get
the stale value or wait. Writes carry a version from `durable.fencing_seq`.
Contents are disposable: a database crash empties the table.

Usage examples are in the [durable README](../README.md#cache). The SQL is
described in [repository/queries](../repository/queries/README.md).

## Interface

- `New(Config) (*Cache, error)` requires `DB`; `Prefix` is prepended to every key. `[cache.go:New]`
- `Cache.GetOrCompute[T]` returns a fresh value or computes it with `fn`; `Options` sets `TTL` (required), `StaleFor`, `ComputeTTL` (30s), `OnContention` (`Wait`), `PollInterval` (50ms) and `MaxWait` (no limit). `[cache.go:Cache.GetOrCompute]`
- `Contention` values: `Wait` polls until the value appears or the lease ends; `ComputeAnyway` computes at once without a lease. `[cache.go:Contention]`
- `Cache.Get[T]` and `Cache.Set[T]` read a fresh value and store unconditionally. `[cache.go:Cache.Get]` `[cache.go:Cache.Set]`
- `Cache.Delete`, and `Cache.InvalidateTx`, which returns `durable.ErrNotInTx` without a transaction. `[cache.go:Cache.InvalidateTx]`
- `Cache.Purge(ctx, limit)` deletes expired rows and tombstones; `limit <= 0` means 1000. `[cache.go:Cache.Purge]`
- Inspection: `Cache.Exists`, `Cache.TTL`, `Cache.Expire`. `[kv.go:Cache.Expire]`
- Conditional operations: `Cache.StoreOnce`, `Cache.LoadOrStore`, `Cache.CompareAndSwap`, `Cache.CompareAndDelete`, `Cache.LoadAndDelete`; errors are `ErrExists`, `ErrConflict` and `durable.ErrNotFound`. `[kv.go:ErrConflict]`
- `Func` memoizes a function through `GetOrCompute` and reports `loaded`; `Idempotent` also stores the request and returns `durable.ErrRequestMismatch` for a different one. Both take a `FuncConfig`. `[func.go:Func]` `[func.go:Idempotent]`

## Invariants

- Only a fresh value counts as present. Stale values, tombstones and rows that hold only a compute lease do not. `[kv.go:Cache.Exists]`
- Every value write takes a new version; `Expire` keeps the version. A computed value is stored only if its token is greater than the row's version. `[../repository/queries/cache.sql:StoreComputed]`
- A computation gets its token before `fn` runs, with the compute lease or without it (`ComputeAnyway`, or after `MaxWait`), so a later `Set` or `Delete` wins. Both take the token after locking the key's row, so they wait for an uncommitted write or invalidation of that key. `[cache.go:Cache.GetOrCompute]` `[../repository/queries/cache.sql:ComputeToken]`
- `Delete` updates an existing row to a tombstone. If the key has no row it writes nothing, so it does not block a computation that starts before the deleting transaction commits. `[../repository/queries/cache.sql:InvalidateCacheEntry]`
- Reads and key-value writes join a transaction in `ctx`, but the compute lease and the computed store always use the pool. Do not call `GetOrCompute` in a transaction that already deleted the same key: the claim waits for that transaction's own row lock until `ctx` ends. `fn` gets the same `ctx`, so it can also cache data that the transaction later rolls back. `[cache.go:Cache.claim]` `[cache.go:Cache.store]`
- `TTL` must be positive and `StaleFor` non-negative, otherwise `durable.ErrInvalidArgument`. `[kv.go:checkTTL]`
- The caller that wins the compute lease runs `fn` synchronously and gets `fn`'s error, even while a stale value exists. `[cache.go:Cache.GetOrCompute]`
- The compute lease is renewed every `ComputeTTL/3` (at least 10ms apart) and released if `fn` fails or panics, or if the store fails. `[cache.go:Cache.keepCompute]`
- `CompareAndSwap` and `CompareAndDelete` compare with `jsonb` equality; `Idempotent` compares canonical JSON and keeps integer digits. `[../repository/queries/cache.sql:CompareAndSwapCacheEntry]` `[func.go:jsonNorm]`
- `Func` and `Idempotent` check their config on each call, not when they are built. `[func.go:FuncConfig.validate]`

## Side Effects

- Inserts, updates and deletes rows in `durable.cache`, and advances `durable.fencing_seq`. `[../repository/queries/cache.sql:SetCacheEntry]`
- `GetOrCompute` starts one renewal goroutine while `fn` runs under a lease and waits for it before returning. `[cache.go:Cache.keepCompute]`
- With `Wait`, callers poll the database every `PollInterval`. `[cache.go:Cache.GetOrCompute]`
- No background cleanup: rows stay until `Purge` is called. `[cache.go:Cache.Purge]`

## Verification

- Run: `(cd postgres/durable && go test ./cache/...)`
- Needs PostgreSQL through `DURABLE_TEST_DSN`, or `DATABASE_URL` when that is unset (see [durabletest](../durabletest/README.md)). Without either, database tests and examples skip, so a pass proves little.
