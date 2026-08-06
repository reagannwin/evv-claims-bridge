-- 0001_init: relational model for EVV visits and their downstream claims.
--
-- Two conventions run through this schema:
--
--  1. Every table that originates from a FHIR resource carries `fhir_id`, unique
--     and not null. That is the natural key for upserts; the bigserial `id` is
--     purely internal. Re-running an ingest is therefore idempotent at the row
--     level regardless of what Redis does.
--
--  2. Cross-resource links are stored twice: as the upstream `*_fhir_id` text
--     and as a nullable FK to our own id. Resources arrive in whatever order the
--     upstream server returns them, and a public FHIR server will happily hand
--     you a Claim whose Patient is not in the result set at all. Storing the raw
--     reference means nothing is lost, and resolve_references() fills the FKs in
--     once everything has landed.

CREATE TABLE IF NOT EXISTS patients (
    id          BIGSERIAL PRIMARY KEY,
    fhir_id     TEXT        NOT NULL UNIQUE,
    mrn         TEXT        NOT NULL DEFAULT '',
    given_name  TEXT        NOT NULL DEFAULT '',
    family_name TEXT        NOT NULL DEFAULT '',
    birth_date  DATE,
    gender      TEXT        NOT NULL DEFAULT '',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS practitioners (
    id          BIGSERIAL PRIMARY KEY,
    fhir_id     TEXT        NOT NULL UNIQUE,
    npi         TEXT        NOT NULL DEFAULT '',
    given_name  TEXT        NOT NULL DEFAULT '',
    family_name TEXT        NOT NULL DEFAULT '',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS payers (
    id         BIGSERIAL PRIMARY KEY,
    fhir_id    TEXT        NOT NULL UNIQUE,
    name       TEXT        NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS coverages (
    id              BIGSERIAL PRIMARY KEY,
    fhir_id         TEXT        NOT NULL UNIQUE,
    patient_fhir_id TEXT        NOT NULL DEFAULT '',
    payer_fhir_id   TEXT        NOT NULL DEFAULT '',
    patient_id      BIGINT      REFERENCES patients (id) ON DELETE SET NULL,
    payer_id        BIGINT      REFERENCES payers (id)   ON DELETE SET NULL,
    subscriber_id   TEXT        NOT NULL DEFAULT '',
    status          TEXT        NOT NULL DEFAULT '',
    period_start    TIMESTAMPTZ,
    period_end      TIMESTAMPTZ,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS visits (
    id                   BIGSERIAL PRIMARY KEY,
    fhir_id              TEXT        NOT NULL UNIQUE,
    source_resource      TEXT        NOT NULL DEFAULT '',
    patient_fhir_id      TEXT        NOT NULL DEFAULT '',
    practitioner_fhir_id TEXT        NOT NULL DEFAULT '',
    patient_id           BIGINT      REFERENCES patients (id)      ON DELETE SET NULL,
    practitioner_id      BIGINT      REFERENCES practitioners (id) ON DELETE SET NULL,
    status               TEXT        NOT NULL DEFAULT '',
    service_type         TEXT        NOT NULL DEFAULT '',
    service_code         TEXT        NOT NULL DEFAULT '',
    scheduled_start      TIMESTAMPTZ,
    scheduled_end        TIMESTAMPTZ,
    actual_start         TIMESTAMPTZ,
    actual_end           TIMESTAMPTZ,
    duration_minutes     INTEGER,
    -- Generated, not application-maintained: the definition of "verified" must
    -- not drift between the ingest path and the read path.
    times_verified       BOOLEAN GENERATED ALWAYS AS
                             (actual_start IS NOT NULL AND actual_end IS NOT NULL) STORED,
    created_at           TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at           TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS claims (
    id               BIGSERIAL PRIMARY KEY,
    fhir_id          TEXT        NOT NULL UNIQUE,
    patient_fhir_id  TEXT        NOT NULL DEFAULT '',
    coverage_fhir_id TEXT        NOT NULL DEFAULT '',
    visit_fhir_id    TEXT        NOT NULL DEFAULT '',
    patient_id       BIGINT      REFERENCES patients (id)  ON DELETE SET NULL,
    coverage_id      BIGINT      REFERENCES coverages (id) ON DELETE SET NULL,
    visit_id         BIGINT      REFERENCES visits (id)    ON DELETE SET NULL,
    status           TEXT        NOT NULL DEFAULT '',
    use_code         TEXT        NOT NULL DEFAULT '',
    billed_start     TIMESTAMPTZ,
    billed_end       TIMESTAMPTZ,
    total_amount     NUMERIC(14, 2) NOT NULL DEFAULT 0,
    currency         TEXT        NOT NULL DEFAULT 'USD',
    created_at_fhir  TIMESTAMPTZ,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS claim_responses (
    id             BIGSERIAL PRIMARY KEY,
    fhir_id        TEXT        NOT NULL UNIQUE,
    claim_fhir_id  TEXT        NOT NULL DEFAULT '',
    claim_id       BIGINT      REFERENCES claims (id) ON DELETE SET NULL,
    outcome        TEXT        NOT NULL DEFAULT '',
    disposition    TEXT        NOT NULL DEFAULT '',
    payment_amount NUMERIC(14, 2) NOT NULL DEFAULT 0,
    currency       TEXT        NOT NULL DEFAULT 'USD',
    adjudicated_at TIMESTAMPTZ,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Adjustment lines. category/owner/recoverable are denormalized from the Go
-- catalogue so the worklist can filter and aggregate in SQL rather than pulling
-- every row into the process. refresh_denial_metadata() (called at startup and
-- after each ingest) re-derives them, so editing internal/denial/codes.go is a
-- code change, not a data migration.
CREATE TABLE IF NOT EXISTS claim_adjustments (
    id                BIGSERIAL PRIMARY KEY,
    claim_response_id BIGINT      NOT NULL REFERENCES claim_responses (id) ON DELETE CASCADE,
    carc_code         TEXT        NOT NULL,
    rarc_code         TEXT        NOT NULL DEFAULT '',
    amount            NUMERIC(14, 2) NOT NULL DEFAULT 0,
    reason            TEXT        NOT NULL DEFAULT '',
    category          TEXT        NOT NULL DEFAULT 'OTHER',
    owner             TEXT        NOT NULL DEFAULT 'AGENCY',
    recoverable       BOOLEAN     NOT NULL DEFAULT TRUE,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (claim_response_id, carc_code, rarc_code)
);

CREATE TABLE IF NOT EXISTS ingest_runs (
    id                BIGSERIAL PRIMARY KEY,
    source            TEXT        NOT NULL DEFAULT '',
    started_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    finished_at       TIMESTAMPTZ,
    status            TEXT        NOT NULL DEFAULT 'running',
    resources_fetched INTEGER     NOT NULL DEFAULT 0,
    resources_upserted INTEGER    NOT NULL DEFAULT 0,
    error             TEXT        NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_visits_patient          ON visits (patient_id);
CREATE INDEX IF NOT EXISTS idx_visits_times_verified   ON visits (times_verified);
CREATE INDEX IF NOT EXISTS idx_visits_actual_start     ON visits (actual_start);
CREATE INDEX IF NOT EXISTS idx_claims_patient          ON claims (patient_id);
CREATE INDEX IF NOT EXISTS idx_claims_coverage         ON claims (coverage_id);
CREATE INDEX IF NOT EXISTS idx_claims_visit            ON claims (visit_id);
CREATE INDEX IF NOT EXISTS idx_claim_responses_claim   ON claim_responses (claim_id);
CREATE INDEX IF NOT EXISTS idx_claim_responses_outcome ON claim_responses (outcome);
CREATE INDEX IF NOT EXISTS idx_adjustments_response    ON claim_adjustments (claim_response_id);
CREATE INDEX IF NOT EXISTS idx_adjustments_category    ON claim_adjustments (category);
CREATE INDEX IF NOT EXISTS idx_coverages_patient       ON coverages (patient_id);

-- Denied claims: any adjudication that did not pay in full. Defined once, in
-- the database, so the worklist, the stats endpoint, and any future report
-- cannot disagree about what "denied" means.
CREATE OR REPLACE VIEW denied_claims AS
SELECT cr.id                                                   AS claim_response_id,
       cr.claim_id,
       cr.outcome,
       cr.disposition,
       cr.adjudicated_at,
       cr.payment_amount,
       c.fhir_id                                               AS claim_fhir_id,
       c.total_amount,
       c.currency,
       c.billed_start,
       c.patient_id,
       c.coverage_id,
       c.visit_id,
       GREATEST(c.total_amount - cr.payment_amount, 0)         AS denied_amount
FROM claim_responses cr
JOIN claims c ON c.id = cr.claim_id
WHERE cr.outcome IN ('error', 'partial')
   OR cr.payment_amount < c.total_amount
   OR EXISTS (SELECT 1
              FROM claim_adjustments a
              WHERE a.claim_response_id = cr.id
                AND a.amount > 0);
