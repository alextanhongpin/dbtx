# internal

## Overview

Code shared by the [durable](../README.md) feature packages and not importable
from outside that module. This directory has no Go files of its own.

## Subdirectories & Boundaries

- engine: [engine](./engine/README.md) - local lease tracking, heartbeats and supervision (`Keeper`), and fenced transitions of a held row (`Row`).
- pg: [pg](./pg/README.md) - SQLSTATE lookup, nullable JSON, duration and text conversion, and transaction detection.

`engine` imports `pg`, the root `durable` package and the
[generated queries](../repository/postgres/README.md). `pg` imports only the
standard library and `dbtx`. The generated queries import `pg`, so `pg` must not
import them or `engine`.

## Verification

- Run from the repository root: `(cd postgres/durable && go test ./internal/...)`
- The only tests are in `engine`. They need PostgreSQL through `DURABLE_TEST_DSN`, or `DATABASE_URL` when that is unset and skip without either.
