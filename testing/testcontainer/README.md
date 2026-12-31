# PostgreSQL test containers

Low-level Docker lifecycle helper for PostgreSQL. Most tests should use
[dbtest](../dbtest/README.md), which adds SQL clients and `t.Cleanup` handling.

## Requirements and installation

Requires Go 1.24.2+, a running Docker daemon (`docker info`), and network access
for the initial image pull. Ports are dynamically assigned; no local database
or Compose service is needed.

```bash
go get github.com/alextanhongpin/dbtx/testing/testcontainer github.com/lib/pq
```

## Complete example

Save this as `container_test.go` in a new application module
(`go mod init example.com/container-example`) after installing dependencies:

```go
package example_test

import (
	"database/sql"
	"testing"
	"time"

	"github.com/alextanhongpin/dbtx/testing/testcontainer"
	_ "github.com/lib/pq"
)

func TestPostgres(t *testing.T) {
	result, err := testcontainer.Run("postgres:17.4", 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := result.Stop(); err != nil {
			t.Error(err)
		}
	})
	db, err := sql.Open("postgres", result.DSN)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRowContext(t.Context(), "SELECT 1").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("got %d", n)
	}
}
```

Run `go test -v -count=1 ./...`; expect `TestPostgres` to pass. Apply your
application schema through the returned DSN before using application queries.

`Run(image, expiry)` returns `*RunResult` with `DSN` and `Stop func() error`.
It waits for readiness and sets container expiry as a safety limit. The caller
owns cleanup after a successful start. This helper starts PostgreSQL with a
test user/database and local testing credentials; use it for disposable tests.

## Interface

- `Run(image string, expiry time.Duration) (*RunResult, error)`: starts PostgreSQL and waits until `pg_isready` succeeds, for up to 120 seconds. `[postgres.go:Run]`
- `RunResult`: `DSN` for the `test` database and `Stop`, which force-removes the container and its volumes. `[postgres.go:RunResult]`

## Invariants

- The caller must call `Stop` after a successful `Run`. `[postgres.go:Run]`
- Set `expiry` longer than the test run. An expired container is killed and auto-removed, and `Stop` then returns an error. `[postgres.go:Run]`
- After an error, the container may still be running: `Run` does not remove it. If the readiness wait failed, the expiry still applies; if the earlier exec step failed, no expiry has been set. `[postgres.go:Run]`
- The image is split at its first `:`, and `latest` is used if there is none. Registry hosts with a port and digest references are not parsed correctly. `[postgres.go:Run]`
- The image must be compatible with the official `postgres` image: it needs the `POSTGRES_*` variables, `postgres` and `pg_isready`. `[postgres.go:Run]`
- `Run` requires its `postgres -c fsync=off ...` exec to exit with code 1. That exec is a separate process, so the server itself keeps the image's durability settings. `[postgres.go:Run]`
- Keep the port bound to `127.0.0.1`: the password is fixed and public. `[postgres.go:Run]`
- Other modules use the version pinned in their own `go.mod`, not this directory, so a change here needs a release and a version update to reach them. `[go.mod:module]`

## Side Effects

- Pulls the image if absent, then starts a Docker container with a random loopback port. `[postgres.go:Run]`
- Executes `postgres` and `pg_isready` inside the container. `[postgres.go:Run]`
- Asks Docker to stop the container after `expiry`; errors from that request are ignored. `[postgres.go:Run]`

## Verify the module

From the repository root:

```bash
cd testing/testcontainer
go test ./...
go vet ./...
```

There are currently no module test files, so these checks only compile/analyze
code. The complete example above exercises Docker startup and connectivity.
