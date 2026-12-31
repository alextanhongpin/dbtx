# migrations

## Overview

Numbered SQL migrations for tools that read an `fs.FS`, exported as
`Migrations` by the [repository](../README.md) package. `0001_init.sql` is a
copy of the current `../schema.sql`; see the repository contract for the
objects it defines. Later files bring databases installed before a change up to
date, and change nothing on a database created from the current schema.

## Interface

- `0001_init.sql` creates the whole `durable` schema. `[0001_init.sql:durable]`
- `0002_requeue_attempts.sql` adds `durable.executions.requeue_attempts`. Apply it before deploying code that requeues or reads executions with this version. `[0002_requeue_attempts.sql:requeue_attempts]`

## Invariants

- `0001_init.sql` must match `../schema.sql`: tests and sqlc use the schema file, while applications may install from this one. `TestInitMigrationMatchesSchema` compares them. `[../schema_test.go:TestInitMigrationMatchesSchema]`
- Files must match `*.sql` to be embedded. `[../schema.go:Migrations]`
- Migrations must apply cleanly on top of the current schema; `TestMigrationsApply` runs them all on a database that already has it. `[../../inbox/failures_test.go:TestMigrationsApply]`
- The files are plain SQL with no markers for a migration tool and no down migrations. Function bodies contain semicolons inside `$$` quotes, so a tool must not split statements on every semicolon. `[0001_init.sql:durable.acquire_lease]`

## Side Effects

- Creates tables, indexes, a sequence and functions in the `durable` schema, and drops the old index `executions_pending_idx`. `[0001_init.sql:executions_claim_idx]`

## Verification

- Run from the repository root: `(cd postgres/durable && go test -run TestMigrationsApply ./inbox/...)`. Needs PostgreSQL through `DURABLE_TEST_DSN`, or `DATABASE_URL` when that is unset; skips without either.
- Upgrade of an older database, and the copy check: `(cd postgres/durable && go test ./repository/...)`.
- Compare the copies: `cmp postgres/durable/repository/schema.sql postgres/durable/repository/migrations/0001_init.sql`
