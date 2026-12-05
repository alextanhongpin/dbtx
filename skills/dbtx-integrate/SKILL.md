---
name: dbtx-integrate
description: Integrate github.com/alextanhongpin/dbtx into a Go application using database/sql, including repository wiring, transaction boundaries, sqlc queries, savepoints, and database tests. Use when adopting dbtx or fixing its integration in a consuming project.
---

# Integrate dbtx

Inspect the consuming project's driver, repository constructors, transaction owner, generated query interfaces, go.mod, and Go toolchain. Preserve its architecture and configuration ownership. Read [references/integration.md](references/integration.md) for wiring examples and testing guidance.

## Resolve the dependency

- Core import: `github.com/alextanhongpin/dbtx`. PostgreSQL utilities and testing helpers have separate go.mod files; add only modules needed by the request.
- Inspect the selected version with `go list -m -json`, `go doc`, or its local source. This checkout declares Go 1.27.0; check compatibility with the consuming toolchain rather than silently upgrading it.
- The semantics below are those of versions that have `dbtx.NewNamed`. Earlier releases (v0.1.0 and before) key every `New` DB on `dbtx.ID`, take options only through `WithTxOptions`, and have no rollback-only marking; check with `go doc github.com/alextanhongpin/dbtx NewNamed` and follow the selected version.
- This checkout has no pgxtx, buntx, or sqlxtx directories. Verify any adapter in the selected release before importing it. Core dbtx accepts `*sql.DB`, not native pgx connections or pools; resolve that compatibility choice before replacing a driver stack.
- Follow the project's version policy. Do not infer the latest release from a README or introduce absolute local-path replacements into a reusable integration.

## Preserve transaction boundaries

Construct dbtx at application wiring time and inject it into participating repositories. Put `RunInTx` around the operation that owns atomicity. Every database call inside the callback must receive its callback context and resolve `DBTx(ctx)` at call time.

`DB()` accesses the pool. `DBTx(ctx)` uses the DB's context transaction, falling back to the pool. `Tx(ctx)` panics with `ErrOutOfTx` when the transaction is absent; use only for an intentional transaction-required contract. `IsTx(ctx)` reports whether the DB's transaction is present. `UnitOfWork` includes `DB`, `DBTx`, `Tx`, `IsTx`, `RunInTx` and `RunInSubTx`; `RunInTx2` and `RunInSubTx2` are typed-result variants on `*dbtx.DB` (generic methods, so they need the Go 1.27 toolchain).

The callback ctx carries a `*sql.Tx`, which runs one statement at a time. Do not use it from several goroutines; run concurrent work outside the transaction or sequentially inside it.

`RunInTx` rolls back when the callback returns an error, panics (the panic is re-raised) or calls `runtime.Goexit` (for example `t.FailNow` or `require` in tests). Let dbtx commit and roll back, and return commit failures.

## Choose how DBs share a transaction

`dbtx.New(db)` keys the transaction on the `*sql.DB` pool: DBs built by `New` over the same pool join each other's transactions; DBs over different pools never do. Multiple databases need no extra configuration. Use `dbtx.NewNamed(id, db)` only to share a transaction by name; DBs with the same id join even across pools. `SetID` is deprecated; migrate it to `NewNamed` at wiring time.

## Nesting, rollback-only and savepoints

Nested `RunInTx` joins the outer transaction; it does not create savepoints or commit. If a nested `RunInTx` returns an error, the transaction becomes rollback-only: the outermost `RunInTx` rolls back and returns `dbtx.ErrRollbackOnly` even if the error was swallowed and the outer callback returned nil. Propagate nested errors, or use `RunInSubTx` for partial recovery.

`RunInSubTx` requires an existing transaction (otherwise `ErrOutOfTx`) and driver savepoint support (PostgreSQL, SQLite and MySQL InnoDB support it). On error it rolls back to the savepoint, also clearing any rollback-only mark set inside it, so handling the error preserves the outer writes; returning it from the outer callback rolls back everything. Savepoint rollback runs even if the callback's ctx expired, and rollback or release errors are joined with the callback's error. Query wrappers see `SAVEPOINT`, `ROLLBACK TO SAVEPOINT` and `RELEASE SAVEPOINT`, but not `BEGIN`, `COMMIT` or `ROLLBACK`.

## Transaction options

Pass options per call: `RunInTx(ctx, fn, &sql.TxOptions{...})`. They apply to that transaction only and take precedence over the deprecated ctx-based `WithTxOptions` and `WithNamedTxOptions`; migrate those. A nested call with stricter options than the outer transaction (read-write inside read-only, or a higher isolation level) does not run its callback and returns `dbtx.ErrIncompatibleTxOptions`. A nested call without options joins any transaction.

Other deprecated API: package-level `IsTx`, `Value`, `TxOptions`, `WithValue`, `WithNamedValue`, and `ErrNotTransaction` (an alias of `ErrOutOfTx`). Prefer the `*dbtx.DB` methods.

## Verify

Test observable commit and rollback across participating repositories, callback context propagation, rollback-only behavior of nested calls, and any savepoint or option behavior introduced. Use real connections for locking and concurrency checks. Run target-project formatting, relevant tests, and vet. Report unavailable database or toolchain checks separately from successful validation.
