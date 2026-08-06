# 2. Store cross-resource references twice: raw id and resolved foreign key

**Status:** Accepted · 2026-08

## Context

A FHIR server returns resources page by page and does not guarantee that a
Claim's Patient is in the same result set — or in any result set. A strict
foreign key on ingest would reject perfectly good claims because their patient
happened to be on page 4.

Ordering the fetch by dependency helps but does not solve it: with a page cap,
some referenced resources genuinely never arrive.

## Decision

Every child row carries both `<parent>_fhir_id` (the upstream reference, always
written) and a **nullable** `<parent>_id` foreign key. A `resolve_references()`
pass runs at the end of every ingest and on startup, filling in the FKs by
joining on `fhir_id`.

## Consequences

- Ingest never fails because of arrival order, and a claim whose patient shows
  up in next week's run links itself retroactively with no backfill script.
- Nothing is lost when a reference points outside the fetched set; the raw id is
  still there for a human to chase.
- Reads must tolerate `NULL` parents. Every worklist join is a `LEFT JOIN` with
  a `COALESCE` for exactly this reason.
- The resolve pass is O(rows) per ingest. At this scale that is a few
  milliseconds; at a much larger scale it would need to be scoped to the rows
  touched by the current batch.
