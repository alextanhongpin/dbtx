# internal

## Overview

Compares a Go value with decoded JSON and lists the keys that differ. The parent
[jsonb](../README.md) package uses it to log column mismatches; it takes no part
in decoding.

## Interface

- `CompareStructAndMap(s, m any) Difference`: `s` is a struct, a slice, or a pointer to one; `m` is the result of `json.Unmarshal` into `any`. `[reflect.go:CompareStructAndMap]`
- `Difference`: `MissingInMap` holds struct fields absent from the JSON, `ExtraInMap` holds JSON keys absent from the struct. Nested paths look like `user.name` and `users[0].name`. `[reflect.go:Difference]`
- `(Difference).Different() bool`: true if either list has an entry. `[reflect.go:Difference.Different]`

## Invariants

- Only key presence is compared, never value types. A nested value of the wrong JSON type is skipped without a report. `[reflect.go:compareRecursive]`
- A root struct needs a `map[string]any` and a root slice needs a `[]any`; otherwise one placeholder entry goes in `MissingInMap`. Any other root kind gives an empty result. `[reflect.go:CompareStructAndMap]`
- The walk follows the Go value, not its type. Nil pointers are not entered, and an empty slice reports nothing, whatever the JSON holds. The parent package passes a zero value, so only the root struct and structs nested by value are compared. `[reflect.go:compareSlice]`
- When the JSON array is longer than a non-empty slice of structs, every key of the additional elements is reported as extra. `[reflect.go:compareSlice]`
- Unexported fields are ignored. A field with no `json` tag is matched by its snake_case name, which differs from `encoding/json`. `[reflect.go:compareRecursive]`
- Fields tagged `json:"-"` are still compared, by snake_case name; a tag with options but no name, such as `json:",omitempty"`, is compared as an empty key; embedded structs are treated as one named field. These cases report differences that decoding does not have. `[reflect.go:compareRecursive]`
- `ExtraInMap` follows Go map iteration, so its order is not stable. `[reflect.go:compareRecursive]`

## Side Effects

- None

## Verification

- Run from the repository root: `(cd postgres/jsonb && go vet ./internal)`
- This directory has no tests. The nearest covering command is `(cd postgres/jsonb && go test -count=1 ./...)`, which needs a running Docker daemon. Those tests run the comparison but do not assert its result.
