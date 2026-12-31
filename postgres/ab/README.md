# ab

PostgreSQL storage for two-variant A/B experiments with a binary conversion metric.
Each experiment has immutable control and treatment names. Subjects receive stable
50/50 hash assignments, and each subject contributes at most one conversion.

```go
package example

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/alextanhongpin/dbtx/postgres/ab"
	"github.com/alextanhongpin/dbtx/postgres/ab/repository"
)

// runExperiment demonstrates the API lifecycle. In an application, exposure,
// conversion, and the planned analysis horizon occur at separate times.
func runExperiment(ctx context.Context, db *sql.DB) (ab.Interpretation, error) {
	// Apply repository.Schema through migrations before calling this function.
	experiments := ab.New(repository.New(db))
	if err := experiments.Create(ctx, ab.Experiment{ID: "checkout-v1", Control: "original", Treatment: "simplified"}); err != nil {
		return ab.Interpretation{}, err
	}
	assignment, err := experiments.Assign(ctx, "checkout-v1", "user-123")
	if err != nil {
		return ab.Interpretation{}, err
	}
	fmt.Printf("Show variant %s to user-123\n", assignment.Variant)
	// When this exposed subject converts:
	if err := experiments.Record(ctx, "checkout-v1", "user-123"); err != nil {
		return ab.Interpretation{}, err
	}
	// At the prespecified end of the experiment:
	if err := experiments.Close(ctx, "checkout-v1"); err != nil {
		return ab.Interpretation{}, err
	}
	results, err := experiments.Results(ctx, "checkout-v1")
	if err != nil {
		return ab.Interpretation{}, err
	}
	return ab.Interpret(results, 0) // Zero selects 95% confidence.
}
```

The lifecycle example is compiled and exercised by the [repository tests](repository/example_test.go).
Exposure, conversion, and closure happen at separate times in an application; this
one-subject example demonstrates the calls and returns `insufficient_data`.

## Persistence contracts

- Service and repository calls reject blank experiment and subject IDs, including
  whitespace-only IDs. Valid identities are stored exactly without normalization.
  Repository errors include the operation and preserve the underlying error for
  `errors.Is` and `errors.As`.
- `Create` returns `ErrExists` for an existing ID. Use a fresh ID to change variants
  or start another experiment. Creation timestamps are assigned by PostgreSQL.
- `Assign` stores enrollment and returns the stored assignment on retries. Use one
  stable subject ID per independent experimental unit. Do not assign on conversion
  alone: the denominator must include exposed subjects who did not convert.
- `Record` returns `ErrNotAssigned` before enrollment. It marks conversion once;
  retries preserve the first timestamp. Define the conversion and observation window
  in the application. No revenue, event counts, or multiple metrics are supported.
- `Close` freezes new assignments and conversions. Existing assignments remain
  readable; already recorded conversions can be retried after closure. Closure is
  idempotent and coordinates with writes through database row locks.
- `Results` aggregates both variants in one database snapshot. An active experiment's
  results are provisional. Shared locks allow different subjects to be recorded
  concurrently. PostgreSQL isolation/serialization errors are returned to callers.
- The repository joins the caller's `dbtx` transaction when the caller's DB is a
  `dbtx.New` on the same `*sql.DB` pool, so use that pool for atomic business
  writes and conversion recording. A failed `Assign` or `Record` inside the caller's
  transaction marks it rollback-only: the outer `RunInTx` returns
  `dbtx.ErrRollbackOnly`; use `RunInSubTx` to handle the error and still commit.
  Closure becomes visible to other transactions on commit. Assignment and recording
  hold their experiment locks until the caller's transaction ends. Avoid upgrading
  shared locks by closing an experiment inside transactions that also enroll or
  record subjects concurrently: PostgreSQL can detect a deadlock. Deadlock and
  serialization errors are returned without automatic retries; the caller must
  decide whether to retry the whole transaction.
  The constructor does not apply schema or close the pool. Schema requires two tables
  under `dbtx`; assignment identities are retained for the experiment's lifetime.

## Interpretation

`Interpret` returns conversion rates, treatment-minus-control absolute difference,
relative lift (nil for a zero control rate), and a two-sided confidence interval.
Positive lift favors treatment; higher conversion is assumed better. The conclusion
is `treatment_better`, `control_better`, or `inconclusive` according to whether the
interval lies above zero, below zero, or contains zero. Inconclusive does not establish
that the variants are equivalent.

The interval uses the [unpooled normal approximation documented by NIST](https://www.itl.nist.gov/div898/software/dataplot/refman1/auxillar/diffprop.htm).
Each arm must contain at least ten conversions and ten nonconversions; otherwise
`insufficient_data` is returned with no interval. Rates are in proportion units,
so 0.02 means two percentage points and relative lift 0.2 means twenty percent.

Plan sample size, exposure eligibility, and analysis time before starting. The
method assumes independent randomized subjects at a fixed analysis horizon. It
provides no sequential testing, sample-ratio mismatch detection, multiple-testing
adjustment, power analysis, or causal protection against biased enrollment. Do not
stop an experiment merely because a repeatedly checked interval excludes zero.

## Verification

Run `go test -race ./...` and `go vet ./...` from this module. Repository tests use
the shared Docker-backed `dbtest` utility with PostgreSQL and cover persistence,
exact per-variant counts, concurrent duplicate enrollment/recording, both closure
lock orderings, transaction rollback, validation, and error propagation.

## Results dashboard

Run the read-only UI from this module:

```bash
go run ./cmd/ab -demo
# Open http://127.0.0.1:8092/?experiment=checkout-v1
```

Demo mode uses labeled sample results and never connects to PostgreSQL. To view
stored experiments, apply the existing schema through your migrations, then run:

```bash
DATABASE_URL='postgres://john:123456@127.0.0.1:5432/dev?sslmode=disable' go run ./cmd/ab
```

Enter your experiment ID. The view shows counts, conversion rates, relative lift,
and the treatment-minus-control confidence interval. Select 90%, 95%, or 99%
confidence; active experiments are marked provisional. Missing denominators and
insufficient samples display unavailable metrics rather than fabricated intervals.
The command binds to loopback only, rejects requests whose `Host` is not localhost
or a loopback IP (against DNS rebinding), and performs no migrations or data writes.

Embed the dashboard in an existing application with `dashboard.New(repo)` (import
`github.com/alextanhongpin/dbtx/postgres/ab/dashboard`). It accepts only a `Results`
reader and owns no database resources. Mount it at `/` or use `http.StripPrefix`
with a trailing-slash mount; place it behind your application's access controls
when sharing private results. Assets are embedded; no frontend build is needed.

## Interface

- `New(repo Repository) *AB` builds the service; its methods are `Create`, `Load`, `Assign`, `Record`, `Close` and `Results`. Their behaviour is described in [Persistence contracts](#persistence-contracts). `[ab.go:AB]`
- `Repository` is the storage interface. Its `Assign` also takes the variant, which the service chooses. `[ab.go:Repository]`
- `Experiment.Validate()` checks the ID and requires two distinct, nonblank variant names. `[ab.go:Experiment.Validate]`
- `Interpret(results, confidence)` returns an `Interpretation`; see [Interpretation](#interpretation). `[ab.go:Interpret]`
- `ErrNotExist`, `ErrExists`, `ErrClosed` and `ErrNotAssigned` are the sentinel errors. Match them with `errors.Is`. `[ab.go:ErrNotExist]`

Subdirectories:

- [repository](./repository/README.md): PostgreSQL storage and the schema.
- [dashboard](./dashboard/README.md): embeddable read-only results page.
- [cmd](./cmd/README.md): the dashboard server command.
- [internal](./internal/README.md): shared ID validation.

## Invariants

- The assignment hash must not change while experiments are running. It is SHA-256 over the experiment and subject IDs, each prefixed with its length as 8 big-endian bytes; the lowest bit of the first hash byte selects control (0) or treatment (1). `[ab.go:AB.Assign]`
- The hash only proposes a variant. Show the variant in the returned `Assignment`, because a stored assignment takes precedence. `[ab.go:AB.Assign]`
- A custom `Repository` must keep experiments immutable, assignments sticky and conversions idempotent, and must serialize `Close` with `Assign` and `Record`. The service does not check this. `[ab.go:Repository]`
- `AB` is safe for concurrent use only if its repository is. `[ab.go:AB]`
- `Interpret` accepts a confidence strictly between 0 and 1, or 0 for 0.95. It rejects negative counts and conversions above subjects. `[ab.go:Interpret]`
- Check `RelativeLift`, `Lower` and `Upper` for nil before use. `Lower` and `Upper` are nil exactly when the conclusion is `insufficient_data`. `RelativeLift` is nil when the control rate is zero or treatment has no subjects. `[ab.go:Interpret]`
- `ControlRate`, `TreatmentRate` and `Difference` are not pointers: an arm without subjects has rate 0, so check the counts before showing them. `[ab.go:Interpret]`

## Side Effects

- `Create`, `Assign`, `Record` and `Close` write through the repository; `Load` and `Results` read. The service itself holds no state and starts no goroutines. `[ab.go:AB]`
- `Assign` makes two repository calls, `Load` and then `Assign`. An unknown experiment fails in `Load`. `[ab.go:AB.Assign]`
- `Interpret` is a pure calculation with no I/O. `[ab.go:Interpret]`
