# ab

## Overview
Command that serves the [A/B dashboard](../../dashboard/README.md) over HTTP on a loopback address. It reads results through the [PostgreSQL repository](../../repository/README.md), or from fixed sample data in demo mode. For usage examples see [Results dashboard](../../README.md#results-dashboard).

## Interface
- `-addr` (default `127.0.0.1:8092`) is the listen address, in `host:port` form. `[main.go:run]`
- `-dsn` is the PostgreSQL DSN. If it is empty, the `DATABASE_URL` environment variable is used. It is required unless `-demo` is set. `[main.go:run]`
- `-demo` (default `false`) serves sample results for the experiment ID `checkout-v1` and reports any other ID as not found. The DSN is ignored. `[main.go:demoReader.Results]`
- Routes are those of `dashboard.New`; the command adds none. `[main.go:run]`
- Any startup or server error is logged and the process exits with a non-zero status. `[main.go:main]`

## Invariants
- The listen host must be exactly `localhost` or a loopback IP. An empty host (`:8092`) or any other address fails before the database is opened. `[main.go:run]`
- The dashboard handler must stay wrapped in `loopbackOnly`. Binding to loopback alone does not stop DNS rebinding, so requests whose `Host` is not `localhost` (any letter case) or a loopback IP get 403. `[loopback.go:loopbackOnly]`
- With a database, a ping must succeed within 5 seconds before the server starts listening. `[main.go:run]`
- The `-dsn` flag default must stay empty, and DSN parse errors must not be printed: usage output shows flag defaults, and the parse error quotes the DSN with its password. `[main.go:run]`
- The command does not apply `repository.Schema`; the tables must already exist. `[main.go:run]`
- The server sets a 5-second header read timeout and a 60-second idle timeout, but no write timeout. There is no signal handling or graceful shutdown. `[main.go:run]`

## Side Effects
- Listens on a TCP port until the server fails or the process is killed. `[main.go:run]`
- Outside demo mode, opens a PostgreSQL pool and runs read-only queries through `Repository.Results`. `[main.go:run]`
- Logs the dashboard URL and the demo setting to standard error. The DSN is never printed: a DSN that cannot be parsed is reported without its text or the reason. `[main.go:run]` `[main.go:main]`

## Verification
The tests cover the `Host` check and how the DSN is read and kept out of the output. They need no external services. From the repository root:

- Run: `(cd postgres/ab && go test ./cmd/ab)`
