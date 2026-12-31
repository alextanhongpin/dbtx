# repository

## Overview
PostgreSQL implementation of `ab.Repository`, built on `database/sql` and `dbtx`. It stores experiments and assignments in two tables and uses row locks to order enrollment and conversion against closure. Applications normally wrap it with [`ab.New`](../README.md), which picks the variant for each subject.

## Interface
- `Schema` is the embedded DDL for the `dbtx` schema and the tables `dbtx.ab_experiments` and `dbtx.ab_assignments`. `[repository.go:Schema]`
- `New(db *sql.DB) *Repository` wraps a pool. `Repository` embeds `*dbtx.DB`, so `RunInTx`, `RunInSubTx` and `DBTx` are available on it. `[repository.go:New]`
- `Create(ctx, e)` inserts an experiment and returns `ab.ErrExists` if the ID is taken. Only the ID and variant names are stored; `CreatedAt` and `ClosedAt` on the input are ignored. `[repository.go:Repository.Create]`
- `Load(ctx, id)` returns one experiment or `ab.ErrNotExist`. `[repository.go:Repository.Load]`
- `Assign(ctx, id, subject, variant)` returns the stored assignment, or creates one with `variant`. For a new subject it returns `ab.ErrClosed` after closure and an error for a name that is neither variant. `[repository.go:Repository.Assign]`
- `Record(ctx, id, subject)` marks a conversion once. It returns `ab.ErrNotAssigned` for an unknown subject and `ab.ErrClosed` for a first conversion after closure. `[repository.go:Repository.Record]`
- `Close(ctx, id)` sets `closed_at` once; repeated calls succeed and keep the first timestamp. `[repository.go:Repository.Close]`
- `Results(ctx, id)` returns the experiment and the subject and conversion counts of both arms. `[repository.go:Repository.Results]`
- `Assign`, `Record`, `Close` and `Results` also return `ab.ErrNotExist` for an unknown experiment. `[repository.go:notExist]`

## Invariants
- Apply `Schema` before use; `New` does not. Its `CREATE TABLE` statements have no `IF NOT EXISTS`, so it can run only once per database. `[schema.sql:dbtx.ab_experiments]`
- `Assign` and `Record` must take the experiment row's `FOR SHARE` lock before they read `closed_at` or the assignment. This lets different subjects proceed together but conflicts with the row lock of `Close`, so no write can slip in after closure. `[repository.go:Repository.lock]`
- Do not call `Close` in a transaction that already called `Assign` or `Record` for the same experiment while others do the same. Upgrading the shared lock can deadlock. Deadlock and serialization errors are returned without a retry. `[repository.go:Repository.lock]`
- An existing assignment is returned before the closed and variant checks, so retries succeed after closure and ignore the `variant` argument. `[repository.go:Repository.Assign]`
- Conversions already recorded are accepted again after closure and keep their first timestamp. `[repository.go:Repository.Record]`
- Every statement must go through `DBTx(ctx)`. That is how calls join a transaction started by any `dbtx.New` on the same `*sql.DB`; transactions of `dbtx.NewNamed` or another pool are not joined. `[repository.go:New]`
- Inside a caller's transaction, an error from the transactional part of `Assign` or `Record` (including `ab.ErrClosed`, `ab.ErrNotAssigned` and `ab.ErrNotExist`) marks it rollback-only. Use `RunInSubTx` to recover. Blank-ID errors are returned earlier and do not mark it. `[repository.go:Repository.Assign]`
- Both arms must be counted in one statement so that they come from the same snapshot. `[repository.go:Repository.Results]`
- No SQL constraint ties `ab_assignments.variant` to the experiment's names. Rows written by other code with another name are left out of `Results`, and changing a variant name would drop its existing rows from the counts. `[schema.sql:dbtx.ab_assignments]`
- `(experiment_id, subject_id)` is the primary key, and assignments reference their experiment without `ON DELETE CASCADE`, so an experiment with assignments cannot be deleted first. `[schema.sql:dbtx.ab_assignments]`
- Errors are wrapped as `ab repository <operation>: ...` with `%w`; match them with `errors.Is` or `errors.As`, not `==`. `[repository.go:wrap]`

## Side Effects
- `Create` and `Close` each run one write on `dbtx.ab_experiments`, in the caller's transaction or on their own. `[repository.go:Repository.Create]`
- `Assign` and `Record` start a transaction, or join the caller's, and write to `dbtx.ab_assignments`. Their shared lock is held until that transaction ends. `[repository.go:Repository.Record]`
- `Load` and `Results` only read. `[repository.go:Repository.Results]`
- Timestamps come from PostgreSQL's `clock_timestamp()`, not from the Go process. `[schema.sql:dbtx.ab_experiments]`
- The repository never closes the pool. `[repository.go:New]`

## Verification
The command uses the race detector, so it needs `CGO_ENABLED=1` and a C compiler. `TestRepository` starts a PostgreSQL container through `dbtest`, so it also needs a running Docker daemon. From the repository root:

- Run: `(cd postgres/ab && go test -race ./repository)`
