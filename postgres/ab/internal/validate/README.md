# validate

## Overview
Identity checks shared by [`ab`](../../README.md) and its [repository](../../repository/README.md), so both layers reject the same IDs. The repository can be called without the `ab` service, so it runs the checks itself.

## Interface
- `ID(kind, value string) error` rejects a blank `value`; `kind` is only used in the message `ab: <kind> ID is required`. `[validate.go:ID]`
- `Subject(experiment, subject string) error` checks the experiment ID first, then the subject ID. `[validate.go:Subject]`

## Invariants
- "Blank" means empty after `strings.TrimSpace`, so Unicode whitespace is rejected too. This is stricter than the `btrim(...) <> ''` checks in the SQL schema, which strip only spaces. `[validate.go:ID]`
- The functions never return a trimmed value. Callers must store and look up the original string, because IDs that differ only in surrounding whitespace are different IDs. `[validate.go:ID]`
- Errors are plain `fmt.Errorf` values with no sentinel, so callers cannot match them with `errors.Is`. `[validate.go:ID]`

## Side Effects
- None

## Verification
This package has no tests of its own. The nearest coverage is `TestValidate` in `ab` (no external services) and the `validation` subtest of `TestRepository` (needs a running Docker daemon). From the repository root:

- Run: `(cd postgres/ab && go test -run TestValidate .)`
- Run: `(cd postgres/ab && go test -run 'TestRepository/validation' ./repository)`
