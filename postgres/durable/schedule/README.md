# schedule

## Overview

Submits [jobs](../jobs/README.md) on cron or interval schedules stored in
`durable.schedules`. Any number of schedulers can run. Each tick becomes one
job, keyed by schedule name and tick time.

Usage examples are in the [durable README](../README.md#schedule).

## Interface

- `New(Config) (*Scheduler, error)` requires `DB` and `Jobs`. Defaults: `PollInterval` 1s, `MaxCatchUp` 100, `MissedGrace` 1m. `[schedule.go:New]`
- `Scheduler.Register(ctx, Schedule)` creates or updates a schedule by name. `[schedule.go:Scheduler.Register]`
- `Scheduler.Pause`, `Scheduler.Resume` and `Scheduler.Delete` manage a schedule; the first two return `durable.ErrNotFound` for an unknown name. `[schedule.go:Scheduler.Resume]`
- `Scheduler.Run` fires due schedules until `ctx` ends; `Scheduler.RunOnce` handles each due schedule once. `[schedule.go:Scheduler.RunOnce]`
- `Missed` values: `MissedLatest` (default), `MissedAll`, `MissedNone`. `[schedule.go:Missed]`
- `Overlap` values: `OverlapSkip` (default), `OverlapQueue`, `OverlapAllow`. `[schedule.go:Overlap]`
- `Parse(spec, loc)` returns a `Spec` from five cron fields, a descriptor such as `@daily`, or `@every <duration>` of at least 1s. `[spec.go:Parse]`
- `TickKey(name, tick)` is the job key of a tick, in scope `schedule`. `[schedule.go:TickKey]`

## Invariants

- `Config.Jobs` must use a `dbtx.DB` that joins the same transaction as `Config.DB`, or a job and its schedule's progress do not commit together. `[schedule.go:Scheduler.fireOne]`
- `Schedule.Kind` must be registered in the jobs client. `Register` does not check it. `[schedule.go:Scheduler.Register]`
- A failing schedule does not end the pass: `RunOnce` rolls it back, goes on with the other due schedules and returns the joined errors with the number of jobs the others submitted. The failing one stays due and is tried again on every pass until it is fixed, paused or deleted. `[schedule.go:Scheduler.RunOnce]`
- The due row stays locked with `SKIP LOCKED` while its jobs are submitted, so two schedulers do not fire the same tick. `[../repository/queries/schedule.sql:NextDueSchedule]`
- `Register` keeps the next tick unless the spec or time zone changed, and does not unpause a schedule. `[../repository/queries/schedule.sql:UpsertSchedule]`
- `Resume` starts from the next tick after now; ticks during the pause are not submitted. `[schedule.go:Scheduler.Resume]`
- Overlap is checked once per pass against the last recorded execution. `OverlapSkip` drops every tick collected in that pass, `OverlapQueue` leaves the schedule due, and jobs submitted together by `MissedAll` can overlap each other. `[schedule.go:Scheduler.fireOne]`
- With `MissedAll`, at most `MaxCatchUp` ticks are submitted per pass; later passes continue from there. `[schedule.go:Scheduler.fireOne]`
- Due times and ticks use the database clock, not the application's. `[../repository/queries/schedule.sql:LockSchedule]`
- When both day fields are restricted, either may match. Only a literal `*` or `?` counts as unrestricted, so `*/2` is a restriction. `[spec.go:cron.dayMatches]`
- Cron ticks follow wall time in the schedule's zone. A tick whose wall time does not exist because the clocks went forward is skipped; one whose wall time occurs twice fires both times. `[spec.go:Parse]`
- `cron.Next` must move forward on every step. `time.Date` alone does not guarantee that: near a clock change it can return an earlier time, which would make the loop endless. `[spec.go:cron.Next]`

## Side Effects

- Inserts, updates and deletes rows in `durable.schedules`. `[../repository/queries/schedule.sql:AdvanceSchedule]`
- Submits executions and their idempotency keys through `jobs.Client.Submit`. `[schedule.go:Scheduler.fireOne]`
- `Run` polls every `PollInterval` and does not return errors from a pass. `[schedule.go:Scheduler.Run]`
- Calls `Config.Observer` with `EventFailed` for each due schedule that failed in a pass (component `schedule`, the job kind and the schedule name), so a schedule that keeps failing is reported on every pass. Errors after `ctx` ends are not observed. `[schedule.go:Scheduler.RunOnce]`

## Verification

- Run: `(cd postgres/durable && go test ./schedule/...)`
- Needs PostgreSQL through `DURABLE_TEST_DSN`, or `DATABASE_URL` when that is unset (see [durabletest](../durabletest/README.md)). Without either, only the spec parsing test runs, so a pass proves little.
