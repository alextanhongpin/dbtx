# repository

## Overview

PostgreSQL implementation of `bandit.Repository`. It stores the decision ledger,
feedback and per-arm counters, and serializes work on each run with a row lock.

## Interface

- `New(*sql.DB)` returns a `*Repository`; it does not connect or apply the schema. `[repository.go:New]`
- `Schema` is the embedded DDL, which the application must apply. `[repository.go:Schema]`
- `Repository` embeds `*dbtx.DB`, so `RunInTx`, `RunInSubTx` and `Unwrap` are available on it. `[repository.go:Repository]`
- Writes: `CreateExperiment`, `StartRun`, `Select`, `Observe`, `CloseRun`, `SaveSimulation`. `[repository.go:Repository]`
- Reads: `ListExperiments`, `ListRuns`, `Summary`, `History`, `Trajectory`. `[repository.go:Repository]`

Subdirectories:

- [postgres](./postgres/README.md): generated query code.
- [queries](./queries/README.md): SQL source for that code.

## Invariants

- Lock the run row before changing its counters, sequence, status or feedback, and before any read that must be consistent across them. `Observe` finds the run from the decision, takes the lock, then reads the decision again. `ListRuns` and `History` read without the lock. `[repository.go:Repository.Observe]`, `[repository.go:Repository.History]`
- The lock lasts until the outermost transaction ends. A transaction that touches several runs should lock them in a consistent order to avoid deadlocks. `[repository.go:Repository.Select]`
- `Select` looks up the request key before checking whether the run is closed, so retries still return the original decision after closure. `[repository.go:Repository.Select]`
- A decision insert, its arm's `selections` increment and the run's `sequence` increment belong in one transaction; so do a feedback insert and its counters. `[repository.go:Repository.Select]`, `[repository.go:Repository.Observe]`
- New selections need an open live run with the current `bandit.Version` and fewer than 1,000,000 decisions. `[repository.go:Repository.Select]`
- Repeated identical feedback is a no-op; a different outcome returns `bandit.ErrConflict`. Feedback is accepted after closure. `[repository.go:Repository.Observe]`
- An error returned inside `RunInTx`, including `ErrClosed` and `ErrConflict`, marks a joined outer transaction rollback-only. Wrap the call in `RunInSubTx` to continue. Input checks made before `RunInTx` (experiment validation, `StartRun` mode, `SaveSimulation` completeness) do not mark it. `ListExperiments`, `ListRuns` and `History` do not use `RunInTx`, so `ErrNotExist` from them does not mark it, but a failed SQL statement still aborts the PostgreSQL transaction. `[repository.go:Repository.Observe]`, `[repository.go:Repository.StartRun]`
- Columns take precedence over the JSONB copy of the same value when rows are decoded. `[repository.go:run]`, `[repository.go:decision]`
- `CreateExperiment` always assigns a new ID. Run creation keeps a non-zero caller ID and resets version, sequence and status. `[repository.go:Repository.CreateExperiment]`, `[repository.go:Repository.start]`
- `SaveSimulation` checks that arm order, sequence numbers, feedback and statistics agree before writing the ledger. `[repository.go:Repository.SaveSimulation]`
- `SaveSimulation` uses `pq.CopyInSchema`, so the `*sql.DB` must use the `lib/pq` driver. `[repository.go:Repository.SaveSimulation]`
- Pages are not defaulted or validated here, and a zero limit returns no rows. Call through `bandit.Bandit` to get both checks. `[repository.go:Repository.History]`
- The schema enforces `successes <= observations <= selections`, unique `(run_id, sequence)` and `(run_id, request_key)`, one feedback row per decision, and that a run is closed exactly when `closed_at` is set. `[schema.sql:dbtx.bandit_statistics]`, `[schema.sql:dbtx.bandit_decisions]`, `[schema.sql:dbtx.bandit_feedback]`, `[schema.sql:dbtx.bandit_runs]`
- Composite foreign keys keep a run's statistics on arms of its own experiment, and decisions on arms of their run. `[schema.sql:dbtx.bandit_statistics]`, `[schema.sql:dbtx.bandit_decisions]`
- `schema.sql` uses `IF NOT EXISTS` throughout: re-applying it does not change existing tables, so a column or constraint change needs a separate migration. `[schema.sql:dbtx.bandit_experiments]`

## Side Effects

- Applying `Schema` creates the `dbtx` schema and the tables `bandit_experiments`, `bandit_arms`, `bandit_runs`, `bandit_statistics`, `bandit_decisions` and `bandit_feedback`, plus the index `bandit_runs_experiment` on `bandit_runs`. `[schema.sql:dbtx.bandit_experiments]`
- Writes start a transaction, or join one already in the context for the same `*sql.DB`. `[repository.go:Repository.StartRun]`
- `Summary` and `Trajectory` also take `SELECT ... FOR UPDATE` on the run. They wait for writers, block them, and cannot run in a read-only transaction or on a read replica. `[repository.go:Repository.Summary]`, `[repository.go:Repository.Trajectory]`
- `SaveSimulation` writes decisions and feedback with COPY. `[repository.go:Repository.SaveSimulation]`
- Nothing is ever deleted; there is no retention. `[queries/query.sql:CloseRun]`

## Verification

- Run from the repository root: `(cd postgres/bandit && go test ./repository/...)`
- Needs a running Docker daemon: the tests start a PostgreSQL container through the `testing/dbtest` version pinned in `go.mod`, not the local directory.
