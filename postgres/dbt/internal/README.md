# internal

## Overview
Helpers used only by [`dbt`](../README.md): reflection that maps struct fields to columns, and a wrapper around the PostgreSQL parser. See [Struct mapping](../README.md#struct-mapping) for the user-facing tag rules.

## Interface
- `Field` describes one column: `Name` (may be dotted, such as `author.name`), `Alias` (dots replaced by underscores) and `Index` (the reflection path). `[fields.go:Field]`
- `Field.Get(v)` reads the field from a struct value and returns nil if the path crosses a nil embedded pointer. `[fields.go:Field.Get]`
- `Field.Ptr(v)` returns a scan destination and allocates nil embedded pointers on the way. `[fields.go:Field.Ptr]`
- `IsLeaf(t)` reports whether a type is a single column: any non-struct, `time.Time`, or a struct that implements `sql.Scanner` or `driver.Valuer`. `[fields.go:IsLeaf]`
- `FieldsOf(t)` returns the column fields of a struct type, or nil for a leaf type. One pointer level is dereferenced. `[fields.go:FieldsOf]`
- `ParseQuery(q)` checks SQL with `pg_query_go` and returns the deparsed form. `[pgquery.go:ParseQuery]`

## Invariants
- `Alias` must be unique within a struct, because it is both the result column name and the `@param` name. A clash such as `a.b` and `a_b` is an error. `[fields.go:checkDuplicates]`
- The slice from `FieldsOf` is shared through a cache. Callers must not modify it or the `Index` slices. `[fields.go:FieldsOf]`
- `Field.Get` needs a struct value; `Field.Ptr` needs an addressable one. Both panic otherwise. `[fields.go:Field.Ptr]`
- The `db` tag is read before `json`, and the first tag found is used alone, even if it has no name. `[fields.go:parseTag]`
- Unexported fields are skipped, except embedded struct values, whose exported fields are still used. Unexported embedded pointers are skipped because reflection cannot allocate them. `[fields.go:collect]`
- Recursive embedding and `inline` or `flatten` on a non-struct or leaf type are errors. `[fields.go:collect]`
- The leaf check includes promoted methods. A struct that gets `Scan` or `Value` from an embedded field is treated as one column, and its other fields are not mapped. `[fields.go:IsLeaf]`
- `ParseQuery` expects positional `$n` parameters; `dbt` must rewrite `@name` placeholders first. `[pgquery.go:ParseQuery]`

## Side Effects
- `FieldsOf` stores its result, including errors, in a process-wide cache that is never cleared. `[fields.go:cache]`
- `Field.Ptr` changes the struct it is given by allocating nil embedded pointers. `[fields.go:Field.Ptr]`
- `ParseQuery` calls C code through cgo. `[pgquery.go:ParseQuery]`

## Verification
Tests cover the field mapping and need no external services, but building needs cgo and a C compiler. `ParseQuery` is covered only through the parent package's tests. From the repository root:

- Run: `(cd postgres/dbt && go test ./internal)`
