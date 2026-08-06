# 1. Normalize FHIR into relational tables instead of storing documents

**Status:** Accepted · 2026-08

## Context

FHIR resources are JSON documents. The obvious cheap move is to store them as
`jsonb` and query with path expressions, which avoids writing a schema at all.

The questions this service has to answer are relational, though: "denied claims
joined to their visit, their coverage, and their payer, grouped by adjustment
category, ordered by money." Every one of those is a join across resource types.

## Decision

Normalize into ordinary tables (`patients`, `visits`, `claims`,
`claim_responses`, `claim_adjustments`) and keep the FHIR shape only in the
transform layer.

## Consequences

- The interesting queries are readable SQL with real indexes, not `jsonb` path
  gymnastics that nobody can review.
- `denied_claims` can be a view, so "denied" is defined exactly once for the
  worklist, the stats endpoint, and anything built later.
- Unmodeled FHIR elements are dropped. That is the real cost. It is acceptable
  because this service is a claims worklist, not a clinical record — and if a
  field is ever needed, adding it is a migration, not a redesign.
- Swapping the upstream (a different FHIR server, an 837/835 feed, a direct
  export) touches only `internal/fhir`. The storage and API layers never learn
  what FHIR is.
