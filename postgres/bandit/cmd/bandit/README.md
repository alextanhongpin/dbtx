# bandit (command)

## Overview

Command-line entry point for the bandit module. It connects the
[repository](../../repository/README.md) and [dashboard](../../dashboard/README.md)
to a PostgreSQL database. Examples are in the [module README](../../README.md#quick-start).

## Interface

- `bandit init` applies `repository.Schema`. `[main.go:execute]`
- `bandit simulate` creates one experiment per scenario, then stores one run per repetition and policy. Flags: `--scenario`, `--probabilities`, `--horizon`, `--repetitions`, `--seed`, `--policies`, `--epsilon`. `[main.go:execute]`
- `bandit report` prints JSON pages of experiments; `--experiment UUID` lists its runs, and `--run UUID` prints a summary with posterior intervals. `[main.go:execute]`
- `bandit serve` serves the dashboard; `--address` defaults to `127.0.0.1:8080`. `[main.go:execute]`
- `help`, `--help` or no arguments prints usage without a database. `[main.go:execute]`
- `DATABASE_URL` is required by every command, except for help and `<command> -h`. Flag parsing and the `serve` and `simulate` checks run before it is read. `[main.go:execute]`
- Any error is printed to standard error and exits with status 1. `[main.go:main]`

## Invariants

- `serve` must bind to a literal loopback IP; host names, including `localhost`, are rejected. The dashboard has no authentication, so keep this check. `[main.go:execute]`
- The dashboard handler must stay wrapped in `loopbackOnly`, which answers 403 unless the `Host` header is `localhost` or a loopback IP. The bind address alone does not stop DNS rebinding. `[loopback.go:loopbackOnly]`
- Database open and ping errors are replaced with fixed messages so the DSN password is not printed. Do not wrap the original error. `[main.go:execute]`
- `simulate` flags are validated before the database is opened: 1 to 1000 repetitions, no seed overflow, valid scenarios, and distinct known policies. `[main.go:execute]`
- `--probabilities` overrides `--scenario`; `--epsilon` applies only to `epsilon-greedy`. `[main.go:execute]`
- `report` rejects `--run` together with `--experiment`, and invalid UUIDs, but only after connecting to the database. `[main.go:execute]`
- All commands share one flag set, so a flag belonging to another command is accepted and ignored. `[main.go:execute]`

## Side Effects

- Opens a PostgreSQL pool of at most 10 connections and pings it with a 10-second timeout. `[main.go:execute]`
- `init` runs the schema DDL; `simulate` inserts experiments and runs. Each experiment and each repetition commits separately, so an interrupted command leaves earlier ones stored. `[main.go:execute]`
- `serve` listens on a TCP port. On SIGINT or SIGTERM it shuts down gracefully for up to 10 seconds, then closes the server. `[main.go:execute]`
- SIGINT and SIGTERM cancel the context used by every command. `[main.go:main]`

## Verification

- Run from the repository root: `(cd postgres/bandit && go test ./cmd/bandit/...)`
- The tests cover argument validation, credential hiding and the `Host` check. They need no database or Docker, and do not run `init`, `simulate` or `report` against PostgreSQL.
