# queries

## Overview

SQL source for the generated [postgres](../postgres/README.md) package. sqlc reads
this directory together with `../schema.sql`, as set in `../sqlc.yaml`.

## Interface

- Experiments and arms: `CreateExperiment`, `CreateArm`, `Experiment`, `Experiments`. `[query.sql:CreateExperiment]`
- Runs: `CreateRun`, `Run`, `LockRun`, `Runs`, `Advance`, `CloseRun`, `FinishSimulation`. `[query.sql:CreateRun]`
- Per-arm counters: `CreateStatistics`, `Statistics`, `SelectArm`, `ObserveArm`, `SaveStatistics`. `[query.sql:Statistics]`
- Decisions and feedback: `CreateDecision`, `Decision`, `DecisionByKey`, `History`, `Trajectory`, `CreateFeedback`. `[query.sql:CreateDecision]`

## Invariants

- Each `-- name:` comment sets a generated Go method, so renaming one requires a change in the [repository](../README.md). `[query.sql:LockRun]`
- `LockRun` must keep `FOR UPDATE`; per-run serialization depends on it. `[query.sql:LockRun]`
- `Statistics` must stay ordered by arm `ordinal`: policy choices are indexes into this result. `[query.sql:Statistics]`
- `History` and `Trajectory` must stay ordered by `sequence`. `[query.sql:History]`, `[query.sql:Trajectory]`
- `CloseRun` keeps the first `closed_at` when repeated. `[query.sql:CloseRun]`
- `ObserveArm` adds `reward` to `successes`; the caller passes 0 or 1. `[query.sql:ObserveArm]`
- `Trajectory` leaves out `diagnostics`, so full-ledger reads do not load the per-decision snapshots. `[query.sql:Trajectory]`

## Side Effects

- The statements insert into, update and lock rows of the `dbtx.bandit_*` tables. None deletes rows. `[query.sql:LockRun]`

## Verification

- After editing, regenerate from the repository root with `make -C postgres/bandit sqlc`.
- There are no tests here. The nearest coverage, which needs a running Docker daemon, is: `(cd postgres/bandit && go test ./repository/...)`
