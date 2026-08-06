# 4. Redis is an accelerator, not a dependency

**Status:** Accepted · 2026-08

## Context

Redis does two jobs here: caching derived read models (worklist, stats), and
holding idempotency records so a repeated `POST /ingest` replays instead of
re-walking the upstream FHIR server.

Both are valuable. Neither is the system of record.

## Decision

The service starts, serves, and returns correct answers with Redis absent or
unreachable. `EVV_REDIS_ADDR=""` disables it explicitly; a failed connection at
boot logs a warning and continues. Every cache operation degrades to a miss;
every idempotency operation degrades to "just do the work".

`/readyz` reports the cache as `ok`, `degraded`, or `disabled` and returns 200
in all three. Only a database failure makes the service unready.

## Consequences

- A Redis outage costs latency and duplicate ingest work. It does not cost
  availability, and it never changes an answer.
- Idempotency is best-effort. A caller that needs a hard guarantee would need
  the claim recorded in PostgreSQL instead. That is the right trade for an
  endpoint whose worst failure mode is "fetched the same data twice".
- Cache invalidation is a `SCAN` over one prefix after each ingest, and it
  deliberately does **not** clear idempotency keys — those are correctness
  state, not cache.
