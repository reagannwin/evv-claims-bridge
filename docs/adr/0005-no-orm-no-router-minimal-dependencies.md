# 5. No ORM, no router, and a two-dependency go.mod

**Status:** Accepted · 2026-08

## Context

The conventional Go stack for this shape of service is chi or gin for routing,
sqlc or GORM for data access, testify for assertions, and testcontainers for
integration tests. Each is a reasonable choice. Together they are roughly 40
transitive modules to review, update, and vouch for.

## Decision

- **Routing:** `net/http.ServeMux`. Since Go 1.22 it does method and wildcard
  patterns (`GET /api/v1/worklist/{claimId}`), which is the only reason a router
  was needed here.
- **Database:** `database/sql` with `lib/pq`. The interesting code in this
  service *is* the SQL — the worklist join, the category rollup, the
  `denied_claims` view. An ORM would hide the part worth reviewing.
- **Assertions:** the standard library. Table-driven tests with explicit
  comparisons.
- **Integration tests:** real PostgreSQL and Redis addressed by `TEST_*`
  environment variables, provided by GitHub Actions service containers, rather
  than testcontainers. No Docker daemon needed inside the test process, and the
  same variables work against a local database.

The result is a `go.mod` with two direct dependencies (`lib/pq`, `go-redis`) and
two transitive ones.

## Consequences

- Supply chain and upgrade burden are close to zero, which matters more than
  usual for anything that will eventually sit near PHI.
- `lib/pq` is in maintenance mode. `pgx` has better performance, native type
  support, and its own pooling — but pulls `golang.org/x/crypto`, `x/text` and
  `x/sync`. If connection throughput ever matters, the migration is contained
  entirely within `internal/store` because nothing above it knows the driver
  exists.
- `ServeMux` produces plain-text 404 and 405 bodies with no hook to customize
  them, so a small middleware rewrites those two as JSON. That is the price of
  not taking a router, and it is about thirty lines.
