# 3. Keep the denial catalogue in Go, denormalize it into SQL

**Status:** Accepted · 2026-08

## Context

A CARC code on its own is not actionable. The catalogue that turns "16" into
"visit data, agency's problem, recoverable, here is what to do" has to live
somewhere.

In Go it is easy to read, review, and test. But then the worklist cannot filter
or aggregate by category in SQL, so pagination would have to happen in the
process — pull every denial, categorize, then slice. That does not survive
growth.

In SQL as a lookup table it filters efficiently, but every catalogue edit
becomes a data migration and a code review of a `.sql` file.

## Decision

Both. The catalogue is Go (`internal/denial`). Its derived fields — `category`,
`owner`, `recoverable` — are denormalized onto `claim_adjustments` at write
time, so SQL can filter and roll up. A `refresh_denial_metadata()` pass
re-derives those columns from the Go catalogue on every ingest **and on
startup**.

## Consequences

- Editing `internal/denial/codes.go` is a normal code change. The next deploy
  self-heals the stored rows; no migration, no backfill script.
- The denormalized columns are a cache of a pure function, and are treated as
  such: never authoritative, always rebuildable.
- There is a window between a catalogue edit and the refresh where SQL
  aggregates use stale categories. Since the refresh runs at boot, that window
  is "the deploy", which is acceptable.
- Descriptions and suggested actions are deliberately *not* denormalized — they
  are attached at read time, so wording changes need no refresh at all.
