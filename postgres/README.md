# postgres

## Overview

Groups the PostgreSQL modules. It has no Go code of its own. Each directory is a
separate Go module with its own `go.mod`, versions and tests.

`ab`, `bandit` and `durable` store state in PostgreSQL and require the root
`dbtx` module, so most of their writes can join a caller's transaction. Some
`durable` calls, such as `keys.Begin` and lease operations, refuse to run inside
one. `dbt`, `jsonb` and `violations` do not depend on `dbtx` and create no tables.

## Subdirectories & Boundaries

- ab: [./ab/README.md](./ab/README.md) - Two-variant experiments with sticky assignment and conversion recording.
- bandit: [./bandit/README.md](./bandit/README.md) - Bandit policies, stored experiments, simulations and a results dashboard.
- dbt: [./dbt/README.md](./dbt/README.md) - Struct-driven PostgreSQL templates and scanning.
- durable: [./durable/README.md](./durable/README.md) - Leases, locks, idempotency keys, jobs, outbox, inbox, scheduler and cache.
- jsonb: [./jsonb/README.md](./jsonb/README.md) - Typed decoding of one JSON or JSONB column per row.
- violations: [./violations/README.md](./violations/README.md) - Predicates for PostgreSQL constraint errors from `lib/pq`.
