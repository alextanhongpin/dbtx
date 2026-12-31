# SQLite engine

Opens a SQLite `*sql.DB` using the pure Go `modernc.org/sqlite` driver and
registers a `json_containment` SQL function. This module requires Go 1.26.5+.

## Install and run

In a new application directory:

```bash
go mod init example.com/sqlite-example
go get github.com/alextanhongpin/dbtx/engine/sqlite
```

Save as `main.go`:

```go
package main

import (
	"fmt"
	"github.com/alextanhongpin/dbtx/engine/sqlite"
	"log"
)

func main() {
	db, err := sqlite.New("example.db")
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()
	var matches bool
	err = db.QueryRow(`SELECT json_containment(?, ?)`,
		`{"name":"Alice","active":true}`, `{"active":true}`).Scan(&matches)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(matches)
}
```

Run `go run .`; expected output is `true`. The process creates `example.db` in
its working directory; the parent directory must exist and be writable. No
Docker, PostgreSQL, or package schema migration is needed. You can pass the
pool to `dbtx.New(db)` after installing the root module, which requires Go 1.27+.

## Connection behavior

`New` pings the database and configures WAL, foreign keys, a five-second busy
timeout, `synchronous=NORMAL`, and one open/idle connection. It appends its own
DSN options, so pass a database path rather than a DSN with query parameters.
The pool limit avoids competing writers; use the transaction connection for
queries inside a transaction rather than opening another query on the pool.

`json_containment` accepts JSON **objects**, checking that every key/value in
the second object equals the corresponding value in the first. Nested values
are compared by equality, not recursive PostgreSQL-style containment. NULL
arguments return false; invalid JSON returns an error, as does an argument that
is not TEXT or BLOB. The sqlite-vec extension is registered automatically.

## Interface

- `New(path string) (*sql.DB, error)`: opens and pings a pool; see [Connection behavior](#connection-behavior). On a failed ping it closes the pool and returns an error. `[sqlite.go:New]`
- SQL function `json_containment(superset, subset)`: available on every connection opened by the `modernc.org/sqlite` driver in the process, not only those from `New`. `[sqlite.go:init]`

## Invariants

- Pass a path without a `?`: `New` appends `?` and its own DSN options, and the driver splits at the first `?`.
- An empty path opens a temporary database, as in SQLite itself, and is passed to the driver as `file:` so that the options still apply. It cannot use WAL, so its journal mode stays `delete`. `[sqlite.go:New]`
- The pool holds one connection. A pool query made while a transaction or an unclosed `*sql.Rows` holds it blocks until the connection is released or the context ends. `[sqlite.go:New]`
- The connection is recycled after 1 hour, or 2 minutes idle. State that lives on a connection (extra pragmas, temporary tables, a `:memory:` or temporary database) is lost then. `[sqlite.go:New]`
- Read-write transactions take the write lock at `BEGIN` (`_txlock=immediate`). `[sqlite.go:New]`
- `time.Time` arguments are stored as integer Unix nanoseconds. Integers are read back as times (UTC) only from columns declared `DATE`, `DATETIME` or `TIMESTAMP`; an expression such as `MAX(created_at)` returns the raw integer. Other writers to the same file must use the same format. `[sqlite.go:New]`
- `json_containment` compares only top-level keys, by deep equality; numbers are decoded as `float64`, so integers beyond 2^53 can compare equal when they differ. `[sqlite.go:jsonContainment]`
- SQL NULL gives false, but the JSON text `null` decodes to an empty object: as the subset it matches any object. `[sqlite.go:init]`
- Argument types other than TEXT and BLOB must return an error, not panic; a panic would leave the connection locked. `[sqlite.go:unmarshalArg]`
- No other code in the process may register a function named `json_containment` on this driver. If it registers first, importing this package panics; if it registers later, its own registration fails. `[sqlite.go:init]`

## Side Effects

- Importing the package registers `json_containment` and the sqlite-vec extension on the process-wide driver. `[sqlite.go:init]`
- For a non-empty path, `New` opens the database file, creating it if absent, and switches it to WAL mode, which adds `-wal` and `-shm` files next to it. `[sqlite.go:New]`

## Verify the module

From the repository root:

```bash
cd engine/sqlite
go test ./...
go vet ./...
```

The tests use a temporary database file; no Docker is required.
