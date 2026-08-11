# evv-claims-bridge

A denial worklist for home- and community-based services (HCBS) claims.

It reads what an agency actually gets paid on — **X12 835 remittance files**
and **HL7 FHIR R4** resources — normalizes both into PostgreSQL, maps payer
adjustment codes to something a biller can act on, and surfaces the result as a
worklist ordered by money.

**Go** backend · **Angular** front end · **PostgreSQL** · **Redis** · **Docker
Compose** · **GitHub Actions**

> **Synthetic data only.** The default upstream is a bundled fixture server that
> generates deterministic fake data from a fixed seed. There is no configuration
> path in this repository that reaches a real clinical system, and no protected
> health information is involved anywhere. See
> [ADR 6](docs/adr/0006-synthetic-data-only.md).

---

## The problem it models

An HCBS agency sends a caregiver to a member's home, records the visit, bills a
payer, and waits. Some claims come back denied with a CARC (Claim Adjustment
Reason Code). On its own a CARC is close to useless at the worklist level —
"16" tells a biller nothing about whether the fix is theirs to make, whether the
money is recoverable, or what to actually do next.

So this service attaches three things to every denial:

| Question | Field |
|---|---|
| What kind of problem is this? | `category` — visit data, authorization, eligibility, timely filing, … |
| Whose problem is it? | `owner` — agency, payer, member, or nobody (write-off) |
| Can the money be recovered? | `recoverable` |

and then sorts by dollars, so the first row on the screen is the most expensive
thing someone can actually fix.

It also tracks the **leading** indicator. A denial is lagging — by the time
CARC 16 comes back the money is 30+ days old. A visit with no clock-out is the
same failure, visible on the day it happens. The dashboard counts those
separately, and the worklist flags every denied claim whose underlying visit
never got verified times.

---

## Quick start

```bash
git clone <your-fork> evv-claims-bridge
cd evv-claims-bridge

docker compose up --build -d          # postgres, redis, fixture FHIR server, API
curl -X POST localhost:8080/api/v1/ingest \
     -H 'Idempotency-Key: first-run' -d '{}'

cd web && npm install && npm start    # http://localhost:4200
```

On Windows, start with **[SETUP-WINDOWS.md](SETUP-WINDOWS.md)** — it covers
installing Go, Node and Docker Desktop from zero.

Without Docker, everything still runs natively; see
[Running without Docker](#running-without-docker).

---

## What you should see

After one ingest against the default 40-patient fixture set:

```
$ curl -s localhost:8080/api/v1/stats | jq '{totalClaims, deniedClaims, totalDenied, recoverableDenied}'
{
  "totalClaims": 129,
  "deniedClaims": 63,
  "totalDenied": 7836.17,
  "recoverableDenied": 4978.92
}
```

```
category                 claims    denied  recoverable
Visit data                   25   3403.45      3403.45
Eligibility                  12   1805.11            0
Authorization                11   1293.12      1293.12
Timely filing                 3    544.84            0
Contractual                   9    277.02            0
```

Same seed, same numbers, every time.

---

## Architecture

```
┌──────────────┐    FHIR R4 search     ┌───────────────────────────────┐
│ FHIR server  │◀──────────────────────│  ingest                       │
│ (fixtures or │   paged, retried,     │   fetch → transform → persist │
│  HAPI R4)    │   page-capped         └──────────────┬────────────────┘
└──────────────┘                                      │ one transaction
                                                      ▼
┌──────────────┐                        ┌───────────────────────────────┐
│  Angular     │  REST + Idempotency-Key│  Go API (net/http)            │
│  dashboard   │◀──────────────────────▶│   worklist · stats · visits   │
│  worklist    │                        └───────┬───────────────┬───────┘
│  visits      │                                │               │
└──────────────┘                        ┌───────▼──────┐  ┌─────▼─────┐
                                        │  PostgreSQL  │  │   Redis   │
                                        │  (of record) │  │ (cache +  │
                                        │              │  │  idempot.)│
                                        └──────────────┘  └───────────┘
```

Layering, outside in: `httpapi` → `ingest` → (`fhir`, `store`, `cache`) →
`model`. Nothing below `httpapi` knows HTTP exists; nothing above `fhir` knows
FHIR exists. That is what makes both halves testable without the other.

### Why the pieces are the way they are

Six short decision records in [`docs/adr/`](docs/adr):

1. [Normalize FHIR into relational tables](docs/adr/0001-normalize-fhir-into-relational-tables.md) — the queries are joins, so the storage should be relational
2. [Store references twice](docs/adr/0002-store-references-twice.md) — resources arrive out of order, so foreign keys resolve after the fact
3. [Denial catalogue in Go, denormalized into SQL](docs/adr/0003-denial-catalogue-in-code-denormalized-in-sql.md) — editable as code, filterable as SQL
4. [Redis is an accelerator, not a dependency](docs/adr/0004-redis-is-an-accelerator-not-a-dependency.md) — losing it slows things down, never changes an answer
5. [No ORM, no router](docs/adr/0005-no-orm-no-router-minimal-dependencies.md) — two direct dependencies total
6. [Synthetic data only](docs/adr/0006-synthetic-data-only.md) — and the UI says so
7. [Support X12 835 alongside FHIR](docs/adr/0007-support-x12-835-alongside-fhir.md) — because no payer sends FHIR today

---

## API

| Method & path | Purpose |
|---|---|
| `GET /healthz` | Liveness |
| `GET /readyz` | Readiness. Database down → 503. Redis down → 200, `"cache":"degraded"` |
| `GET /api/v1/worklist` | Denied claims, biggest dollars first |
| `GET /api/v1/worklist/{claimId}` | One claim with every reason code and next action |
| `GET /api/v1/stats` | Dashboard totals and the category rollup |
| `GET /api/v1/visits` | Visits, with a `missingTimes` filter |
| `GET /api/v1/denial-codes` | The CARC catalogue and its categories |
| `GET /api/v1/ingest/runs` | Recent ingest runs, for auditability |
| `POST /api/v1/ingest` | Pull from the upstream FHIR server |
| `POST /api/v1/remittances` | Upload an X12 835 remittance file |

**Worklist filters:** `category`, `owner`, `recoverable`, `payer`, `q`,
`minAmount`, `limit`, `offset`. They are all URL parameters and the Angular app
keeps them in the address bar, so a filtered view is a shareable link.

```bash
# Authorization denials over $200, recoverable only
curl 'localhost:8080/api/v1/worklist?category=AUTHORIZATION&minAmount=200&recoverable=true'
```

## Remittance files (X12 835)

An 835 is what a payer actually sends. There are three ways in.

**Upload it:**

```bash
curl -X POST 'localhost:8080/api/v1/remittances?label=march.835' \
     -H 'Idempotency-Key: march-upload-1' \
     --data-binary @march.835
```

The body is the file itself — no JSON envelope, no multipart. The
`Idempotency-Key` matters more here than on a FHIR pull: uploading the same
remittance twice is an ordinary human mistake, and without the guard it would
look like the agency was denied twice as much money as it was.

**Or read it from a terminal, with no database at all:**

```bash
go run ./cmd/remit -file march.835
```

```
Remittance 0001 from NORTH STAR HEALTH PLAN
  paid $707.55 by ACH, trace EFT20260301A on 2026-03-01
  4 claims

4 claims need attention · $1605.00 not paid · $1412.55 recoverable

CLAIM      PATIENT         CHARGED  PAID     DENIED   RECOVERABLE
AGY-10003  NGUYEN, TRAN    $907.55  $0.00    $907.55  $907.55
AGY-10001  ALVAREZ, MARIA  $480.00  $0.00    $480.00  $480.00
...

AGY-10001 — ALVAREZ, MARIA (Denied)
  payer claim NSHP2026060001 · service 2026-02-04
  16/N286    Claim/service lacks information or has submission/billing error(s)
             $480.00 · Visit data · agency · recoverable
             → Read the paired RARC for the specific missing element. On HCBS
               claims this is most often visit verification data — check
               clock-in/clock-out capture before resubmitting.
```

`-json` emits the same thing machine-readably; `-all` includes claims that paid
in full; `-min` filters by denied amount.

**Or use the parser directly** — `internal/edi` has no dependency on storage.

### What an 835 cannot tell you

A remittance carries no visit record. Claims from this path therefore show
**"Not linked"** in the visit column, which is a different thing from **"No
times"** — the latter means a visit exists and is missing a clock-out, and is
actionable. Conflating them would send a biller chasing a clock-out that was
never in scope. See [ADR 7](docs/adr/0007-support-x12-835-alongside-fhir.md).

### Idempotency

`POST /api/v1/ingest` accepts an `Idempotency-Key` header:

| Situation | Response |
|---|---|
| First call with a key | Runs, stores the response |
| Same key, same body | `200` with `Idempotent-Replay: true` — replayed, not re-run |
| Same key, still running | `409 in_flight` |
| Same key, **different** body | `422 idempotency_key_reuse` |
| Run failed | Key released, so a retry is allowed immediately |

The last one matters: replaying a stored response for a *different* request
would tell the caller their new request succeeded when it never ran.

### Error shape

Every error is JSON, including the 404 and 405 that `net/http` would otherwise
answer in plain text:

```json
{ "error": "not_found", "message": "No route matches GET /api/v1/nope", "requestId": "7ce8b634eb89e213" }
```

Server errors are deliberately generic. The driver text, the table name and the
connection string stay in the log; the client gets a request id to quote. There
is a test that fails if a database error string reaches the response body.

---

## Data model

```
patients ──┬── coverages ── payers
           │
           ├── visits ─────────────┐
           │    times_verified     │   generated column:
           │    (actual_start AND  │   actual_start IS NOT NULL
           │     actual_end)       │   AND actual_end IS NOT NULL
           │                       │
           └── claims ─────────────┘
                 └── claim_responses
                       └── claim_adjustments (CARC + category/owner/recoverable)

view denied_claims  ← the single definition of "denied"
```

Two details worth knowing:

- **`times_verified` is a generated column**, not application logic. The ingest
  path and the read path cannot disagree about what a verified visit is.
- **`denied_claims` is a view.** The worklist, the stats endpoint, and anything
  added later share one definition: outcome is `error`/`partial`, *or* payment
  is less than billed, *or* there is a positive adjustment line.

---

## Testing

```bash
make test               # unit only — integration tests skip with no database
make test-integration   # everything, against real PostgreSQL and Redis
make test-race          # the same, under -race
make web-test           # Angular, headless Chrome
make check              # what CI runs
```

Integration tests use a real PostgreSQL and a real Redis rather than mocks,
because the parts worth testing *are* the SQL and the Redis semantics. A mocked
driver would assert that the strings we wrote are the strings we wrote. They
skip cleanly when `TEST_DATABASE_URL` / `TEST_REDIS_ADDR` are unset, so
`go test ./...` stays green on a bare machine.

CI runs three jobs: the Go suite with service containers and the race detector,
the Angular suite plus a production build, and an **end-to-end smoke** that
boots the fixture server and the API, runs a real ingest, and asserts the
numbers came out non-zero. That last job exists because of a real bug: a
reason code appearing in both `ClaimResponse.error[]` and an adjudication line
was being deduplicated first-wins, which silently zeroed every reason-level
denial amount while the claim-level totals still looked correct. Unit tests
passed. The smoke test is what would have caught it.

---

## Running without Docker

```bash
# PostgreSQL and Redis however you like — Homebrew, apt, a cloud instance
createdb evv

# Terminal 1 — synthetic FHIR server
cd api && go run ./cmd/fixtureserver -addr :8081 -patients 40

# Terminal 2 — API
cd api
export EVV_DATABASE_URL="postgres://postgres@localhost:5432/evv?sslmode=disable"
export EVV_REDIS_ADDR="localhost:6379"        # or "" to run with no cache at all
export EVV_FHIR_BASE_URL="http://localhost:8081/baseR4"
go run ./cmd/server

# Terminal 3 — front end
cd web && npm install && npm start
```

Migrations run automatically at startup and are idempotent. `go run ./cmd/server
-migrate-only` applies them and exits, for a deploy pipeline that wants
migrations as a separate step.

---

## Configuration

Every value has a working default; nothing must be set to start.

| Variable | Default | Notes |
|---|---|---|
| `EVV_ADDR` | `:8080` | |
| `EVV_DATABASE_URL` | `postgres://postgres:postgres@localhost:5432/evv?sslmode=disable` | |
| `EVV_REDIS_ADDR` | `localhost:6379` | Empty string disables cache and idempotency |
| `EVV_REDIS_DB` | `0` | |
| `EVV_FHIR_BASE_URL` | `https://hapi.fhir.org/baseR4` | Compose overrides this to the fixture server |
| `EVV_FHIR_PAGE_SIZE` | `50` | `_count` on searches |
| `EVV_FHIR_MAX_PAGES` | `10` | Hard ceiling on a single ingest walk |
| `EVV_FHIR_TIMEOUT` | `30s` | Per upstream request |
| `EVV_CACHE_TTL` | `60s` | Derived read models |
| `EVV_IDEMPOTENCY_TTL` | `24h` | How long a response stays replayable |
| `EVV_CORS_ORIGINS` | `http://localhost:4200` | Exact match; no wildcard, no Origin reflection |
| `EVV_LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error` |
| `EVV_SHUTDOWN_GRACE` | `15s` | |

A malformed numeric or duration value falls back to its default rather than
refusing to boot. An unknown `EVV_LOG_LEVEL` is a hard error, because silently
running at the wrong verbosity is worse than failing loudly.

---

## Layout

```
api/
  cmd/server/           the service
  cmd/fixtureserver/    deterministic synthetic FHIR R4 server
  cmd/remit/            read an 835 and print the worklist; no database needed
  internal/
    config/             environment loading and validation
    denial/             CARC catalogue: category, owner, recoverable, next action
    edi/                X12 835 parser and transform to domain
    remit/              835 ingest: parse, transform, persist
    fhir/               R4 subset, search client, transform to domain
    model/              the relational domain
    store/              PostgreSQL, embedded migrations, the worklist queries
    cache/              Redis: caching and idempotency
    ingest/             fetch → transform → persist
    httpapi/            routing, middleware, handlers
web/
  src/app/core/         API client and wire types
  src/app/dashboard/    totals and the category rollup
  src/app/worklist/     the worklist and the claim drill-down
  src/app/visits/       visits and the unverified-times filter
docs/adr/               why things are the way they are
```

## License

MIT — see [LICENSE](LICENSE).
