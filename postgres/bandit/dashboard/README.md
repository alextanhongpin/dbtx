# dashboard

## Overview

HTTP handler that renders bandit experiments, runs and simulation comparisons.
It reads through a small interface and has no write routes. The
[bandit command](../cmd/bandit/README.md) serves it on a loopback address.

## Interface

- `New(Reader)` returns the `http.Handler`. `[dashboard.go:New]`
- `Reader` is the read side of `*bandit.Bandit`: `ListExperiments`, `ListRuns`, `Summary`, `History`, `Trajectory`. `[dashboard.go:Reader]`

Routes, all GET `[dashboard.go:New]`:

| Route | Response |
| --- | --- |
| `/` | Experiment list |
| `/experiments/{id}` | Runs of an experiment |
| `/runs/{id}` | Run summary and decision history |
| `/runs/{id}/curve` | JSON arms and curve points |
| `/runs/{id}/export.csv` | CSV of every decision |
| `/compare?run=...` | Comparison page, or JSON with `format=json` |
| `/assets/` | Embedded static files |

- List and run pages accept `limit` (1 to 200, default 50) and `offset`. `[dashboard.go:pagination]`
- `assets/charts.js` draws SVG charts from the JSON URL in the `data-url` attribute of `#charts`, and handles the "select all" button on the runs page. `[assets/charts.js:load]`

## Invariants

- Every file in `assets/` is compiled into the binary and served publicly under `/assets/`. Do not put documentation, source maps or private files there. `[dashboard.go:files]`
- The handler has no authentication or `Host` check; the caller must restrict access. `[dashboard.go:New]`
- The content security policy allows only same-origin scripts and styles. Inline scripts, inline styles and CDN files will not load. `[dashboard.go:New]`
- `charts.js` reads Go field names because the structs have no JSON tags: `Arms`, `Points`, `Comparisons`, `Step`, `Reward`, `Rate`, `Regret`, `Allocation`, `Mean`, `Lower`, `Upper`, `Policy.Name`, `Policy.Epsilon` and `Arm.Label`. Renaming one of these in `bandit.Point`, `AggregatePoint`, `Comparison`, `Band`, `PolicyConfig`, `ArmStats` or `Arm`, or in the response structs of `curve` and `compare`, breaks the charts without a compile error. `[assets/charts.js:load]`, `[dashboard.go:dashboard.curve]`, `[dashboard.go:dashboard.compare]`
- User-supplied text in CSV cells must pass through `csvText`, which prefixes an apostrophe to values that start like a formula. `[dashboard.go:csvText]`
- `/compare` accepts 1 to 200 distinct run IDs, all closed simulations; `bandit.Compare` then checks compatibility. `[dashboard.go:dashboard.compare]`
- `ErrInvalid` maps to 400 with its message and `ErrNotExist` to 404. Anything else is a 500 with a fixed message, so database errors are not shown. `[dashboard.go:fail]`
- Charts are sampled to at most 500 points, always including the first and last; the CSV is never sampled. `[dashboard.go:sample]`
- `Summary` and the decision reads are separate calls, so a page for an active live run can combine counters and history from different moments. `[dashboard.go:dashboard.run]`

## Side Effects

- Makes no writes itself. With the PostgreSQL [repository](../repository/README.md), `Summary` and `Trajectory` take the run's row lock, so viewing a run can briefly block `Select` and `Observe` on it. `[dashboard.go:dashboard.run]`, `[../repository/repository.go:Repository.Summary]`
- Curve, export and comparison requests load whole ledgers into memory. The comparison page computes its result twice: once for the HTML and once for the chart JSON. `[dashboard.go:dashboard.compare]`
- Sets `Content-Security-Policy`, `X-Content-Type-Options` and `Cache-Control: no-store` on every response. `[dashboard.go:New]`

## Verification

- Run from the repository root: `(cd postgres/bandit && go test ./dashboard/...)`
- The tests use an in-memory `Reader` and need no database or Docker. `charts.js` has no automated tests.
