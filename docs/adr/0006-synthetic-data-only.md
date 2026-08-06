# 6. Synthetic data only, and say so in the interface

**Status:** Accepted · 2026-08

## Context

This project models home- and community-based services claims: visits, members,
payers, and adjudications. That is the exact shape of protected health
information. It is a portfolio and learning project, and it will be cloned,
demoed, and screenshotted.

## Decision

- The default upstream is a **bundled fixture server** that generates
  deterministic synthetic data from a fixed seed. No network, no shared test
  server, no chance of anything real.
- The optional alternative is the public HAPI FHIR test server, which is itself
  synthetic and public.
- There is no configuration path in this repository that points at a real
  clinical system, and no credential handling for one.
- The header of every screen carries a "Synthetic data only" badge, and a unit
  test asserts it is present so it cannot quietly disappear in a refactor.

## Consequences

- The demo is reproducible: same seed, same dataset, same numbers in a
  screenshot a month later.
- Anyone reading the repository knows within one screen that no PHI is involved,
  without having to audit the ingest path to find out.
- If this design were ever adapted for real data, the changes required are
  large and obvious — authentication, transport security, audit logging, access
  control, a signed BAA — rather than a config value. That is deliberate: the
  gap should be a wall, not a toggle.
