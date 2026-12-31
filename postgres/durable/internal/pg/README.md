# pg

## Overview

Small PostgreSQL helpers shared by the durable packages and by the
[generated queries](../../repository/postgres/README.md). It runs no queries.

## Interface

- `SQLState` returns the SQLSTATE of any error exposing `SQLState() string`, else `""`; the `Code*` constants name common codes. `[pg.go:SQLState]`
- `Micros` and `Timeout` convert durations for interval arithmetic and for timeout settings. `[pg.go:Micros]`
- `Text` replaces invalid UTF-8 and NUL with U+FFFD. `[pg.go:Text]`
- `NewID` returns a version 7 UUID. `[pg.go:NewID]`
- `JSON` is the type of every generated `jsonb` column, with nil as NULL; `Raw` converts it to `json.RawMessage`. `[pg.go:JSON]`
- `ValidJSON` and `Marshal` prepare values for `jsonb` columns. `[pg.go:Marshal]`
- `InTx` reports whether ctx carries a transaction for the DB or for its pool. `[tx.go:InTx]`

## Invariants

- Pass error messages through `Text` before storing them. PostgreSQL rejects NUL and invalid UTF-8, and a failed write would keep the failure, and so the retry count, from being recorded. `[pg.go:Text]`
- `Micros` drops anything below one microsecond, while `Timeout` never goes below `1ms`: a timeout of 0 would disable the limit in PostgreSQL. `[pg.go:Timeout]`
- A nil `JSON` is SQL NULL, but `Marshal(nil)` returns the JSON text `null`; they are different column values. `[pg.go:JSON.Value]`
- `JSON.Scan` must copy a `[]byte` source, because the driver may reuse the buffer. `[pg.go:JSON.Scan]`
- `Marshal` passes only valid `json.RawMessage` and `[]byte` through unchanged; empty input becomes `null` and invalid JSON is an error. A `JSON` value would be base64-encoded, so convert it with `Raw` first. `[pg.go:Marshal]`
- `ValidJSON` returns the fallback for empty input without checking it, so the fallback must itself be valid JSON. `[pg.go:ValidJSON]`
- `InTx` finds transactions of the DB itself and of a `dbtx.New` DB on the same pool. A transaction started by a `dbtx.NewNamed` DB with another id is not detected. `[tx.go:InTx]`

## Side Effects

- None. `[pg.go:SQLState]`

## Verification

- This package has no tests. Compile check from the repository root: `(cd postgres/durable && go vet ./internal/pg/...)`
- Nearest coverage of `Text`: `(cd postgres/durable && go test ./jobs/... ./outbox/... ./inbox/... ./keys/...)`. Needs PostgreSQL through `DURABLE_TEST_DSN`, or `DATABASE_URL` when that is unset; database tests skip without either.
