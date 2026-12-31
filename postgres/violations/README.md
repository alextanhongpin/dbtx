# PostgreSQL constraint errors

Helpers for inspecting PostgreSQL SQLSTATE codes from `github.com/lib/pq`.
Wrapped errors are supported through `errors.As`; errors from other drivers
(such as pgx) are not recognized as `*pq.Error`.

## Install and use

Requires Go 1.27+.

```bash
go get github.com/alextanhongpin/dbtx/postgres/violations
```

Save this complete example as `main.go` in a new application module
(`go mod init example.com/violations-example`) after installing the dependency:

```go
package main

import (
	"fmt"
	"github.com/alextanhongpin/dbtx/postgres/violations"
	"github.com/lib/pq"
)

func main() {
	err := fmt.Errorf("insert user: %w", &pq.Error{Code: "23505"})
	fmt.Println(violations.IsUnique(err))
}
```

Run `go run .`; expected output is `true`. No database is needed for this
example. In an application, pass the error returned by a SQL statement.

`As(err)` returns `(*pq.Error, bool)`, giving access to `Constraint`, `Table`,
and `Detail`. `IsCode(err, code)` tests a specific code. Helpers include
`IsUnique`, `IsForeignKey`, `IsNotNull`, `IsCheck`, `IsExclusion`,
`IsRestrict`, and `IsIntegrityConstraint`. They compare exact codes;
`IsIntegrityConstraint` checks `23000`, not every code in SQLSTATE class 23.
`IsTriggerException` checks `P0001`, the default code of PL/pgSQL
`RAISE EXCEPTION`; use `IsCode` for exceptions raised with another `ERRCODE`.

## Interface

- SQLSTATE constants: `IntegrityConstraint`, `Restrict`, `NotNull`, `ForeignKey`, `Unique`, `Check`, `Exclusion`, `TriggerException`. `[violations.go:IntegrityConstraint]`
- `As(err) (*pq.Error, bool)`: finds the first `*pq.Error` in the error tree, including joined errors. `[violations.go:As]`
- `IsCode(err, code) bool`: compares one SQLSTATE. `[violations.go:IsCode]`
- One predicate per constant, such as `IsUnique` and `IsForeignKey`; see [Install and use](#install-and-use). `[violations.go:IsUnique]`

## Invariants

- Only `*pq.Error` is recognised. A nil error or an error from another driver gives `nil, false` from `As` and `false` from every predicate. `[violations.go:As]`
- Wrap errors with `%w` or `errors.Join`; formatting with `%v` drops the `*pq.Error` and every check returns false. `[violations.go:As]`
- Codes match exactly, never by class, so each predicate must match its own constant and no other. `[violations.go:IsCode]`
- `IsTriggerException` does not prove a trigger raised the error: functions and `DO` blocks use the same default code. `[violations.go:IsTriggerException]`

## Side Effects

- None

## Verify the module

From the repository root:

```bash
cd postgres/violations
go test ./...
go vet ./...
```

No Docker or migrations are required.
