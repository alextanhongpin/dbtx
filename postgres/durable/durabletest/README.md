# durabletest

## Overview

Test helpers for code built on [durable](../README.md): an isolated PostgreSQL
database per test with the schema applied, a driver that drops connections at
chosen statements, a gate for pausing hooks, and a recording outbox publisher.
Import it from tests only. It registers the `lib/pq` driver and links `testing`.

## Interface

- `DSN` returns `DURABLE_TEST_DSN`, or `DATABASE_URL` when that is unset, or `""`. `[durabletest.go:DSN]`
- `NewDB` returns a pool of at most 20 connections on a fresh database; `NewDSN` returns the DSN instead, for tests that open their own pools. `[durabletest.go:NewDB]`
- `Main` runs a package's tests from `TestMain` and gives runnable examples an empty database through `DATABASE_URL`. `[durabletest.go:Main]`
- `Gate` (`NewGate`, `Wait`, `Reached`, `Open`) blocks callers at one point until opened. `[durabletest.go:Gate]`
- `NewFaultDB` is `NewDB` through the fault driver; `OpenFaultDB` does the same for an existing DSN. `[fault.go:NewFaultDB]`
- `Faults` arms, resets and counts rules. A `Rule` picks a `Point` (`Statement`, `Commit`), a match and an `Action`: `KillBefore` drops the connection before sending, `LoseReply` drops it after the server has answered. `Where` filters on the `Call`, and `OnFire` runs just before the fault. If the server rejects the statement or COMMIT, a `LoseReply` rule still counts as fired, but the server's error is returned and the connection is kept. `[fault.go:Rule]` `[fault.go:conn.statement]`
- `Armed` observes or disarms one rule through `Fired`, `FiredC` and `Disarm`. `[fault.go:Armed]`
- `ErrInjected` is wrapped by every connection failure a rule injects. `[fault.go:ErrInjected]`
- `Recorder` is an in-memory `outbox.Publisher` that keeps every accepted message, duplicates included. See [outbox](../outbox/README.md). `[publisher.go:Recorder]`

## Invariants

- The DSN must be a URL, not `key=value` pairs: the database name is replaced through `net/url`. Its user must be allowed to `CREATE DATABASE`. `[durabletest.go:NewDSN]`
- Without a DSN, database tests skip and `Main` adds `^Example` to `-test.skip`, so a passing run does not show that database tests ran. `[durabletest.go:Main]`
- `Main` must set `DURABLE_TEST_DSN` to the admin DSN before it replaces `DATABASE_URL`, or tests would create databases from the example DSN. `[durabletest.go:Main]`
- Examples must apply the schema themselves: `Main` creates an empty database, while `NewDB` and `NewDSN` apply `repository.Schema`. `[durabletest.go:createDatabase]`
- A rule needs both `Point` and `Action`, otherwise `Arm` panics. `Times` 0 means once and a negative value means every match. `[fault.go:Faults.Arm]`
- Only the first matching rule that can still fire applies to a call; rules are tried in the order they were armed. `[fault.go:Faults.fire]`
- For `Commit`, `Match` is compared with the statements of the transaction, not with `COMMIT`. `[fault.go:Rule]`
- After a fault, the connection must keep reporting itself as broken, so `database/sql` discards it instead of reusing it. `[fault.go:conn.IsValid]`
- The fault driver does not support `Prepare`, and it reads each result set fully into memory before returning rows. `[fault.go:conn.QueryContext]`
- `Recorder.Fail` runs while the recorder's lock is held, so it must not call `Messages` or `Publish`. Set it before publishing starts. `[publisher.go:Recorder.Publish]`

## Side Effects

- Creates `durable_test_*` databases and drops them `WITH (FORCE)` in test cleanup, closing remaining connections. Drop errors are ignored, so a failed drop leaves the database behind. `[durabletest.go:NewDSN]`
- `Main` creates and drops one `durable_example_*` database per test binary and changes `DURABLE_TEST_DSN` and `DATABASE_URL` in the process environment. `[durabletest.go:Main]`
- A firing rule closes the TCP socket with linger 0, which sends a reset to the server. `[fault.go:conn.kill]`

## Verification

- Run from the repository root: `(cd postgres/durable && go test ./durabletest/...)`
- Needs PostgreSQL 16+ through `DURABLE_TEST_DSN`, or `DATABASE_URL` when that is unset; without a DSN the fault driver test skips.
