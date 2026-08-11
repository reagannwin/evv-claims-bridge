-- Claims can now arrive from two upstreams: FHIR ClaimResponses, and X12 835
-- remittance files. They carry different information, and conflating them
-- produces a specific wrong answer in the worklist.
--
-- An 835 has no visit record in it. Without a source column, an 835-sourced
-- claim has a NULL visit_fhir_id, which the worklist would render as "no
-- clock-out" -- telling a biller the caregiver failed to verify a visit when
-- the truth is that a remittance file never contained that information.

ALTER TABLE claims ADD COLUMN IF NOT EXISTS source TEXT NOT NULL DEFAULT 'fhir';
ALTER TABLE claims ADD COLUMN IF NOT EXISTS submitter_id TEXT NOT NULL DEFAULT '';

-- Billers search by their own claim control number far more often than by any
-- other field, and it is the number a payer asks for on the phone.
CREATE INDEX IF NOT EXISTS claims_submitter_id_idx ON claims (submitter_id)
	WHERE submitter_id <> '';

CREATE INDEX IF NOT EXISTS claims_source_idx ON claims (source);

-- A FHIR claim reaches its payer through Coverage. An 835 has no coverage
-- record -- it names the payer and says nothing about the member's policy --
-- so without a direct link the worklist would show "Unknown payer" for every
-- remittance-sourced row, while the payer's name sat unused in the payers
-- table. The column is nullable and unused by the FHIR path.
ALTER TABLE claims ADD COLUMN IF NOT EXISTS payer_fhir_id TEXT NOT NULL DEFAULT '';
ALTER TABLE claims ADD COLUMN IF NOT EXISTS payer_id BIGINT REFERENCES payers (id);
CREATE INDEX IF NOT EXISTS claims_payer_id_idx ON claims (payer_id);

-- The view is the single definition of "denied", so provenance belongs in it
-- rather than in each query that reads it.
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
       GREATEST(c.total_amount - cr.payment_amount, 0)         AS denied_amount,
       -- New columns are appended, never inserted. CREATE OR REPLACE VIEW can
       -- only add columns at the end of the select list: putting these before
       -- denied_amount makes PostgreSQL read the change as renaming that
       -- column, and it refuses with "cannot change name of view column".
       c.source                                                AS claim_source,
       c.submitter_id,
       c.payer_id                                              AS claim_payer_id
FROM claim_responses cr
JOIN claims c ON c.id = cr.claim_id
WHERE cr.outcome IN ('error', 'partial')
   OR cr.payment_amount < c.total_amount
   OR EXISTS (SELECT 1
              FROM claim_adjustments a
              WHERE a.claim_response_id = cr.id
                AND a.amount > 0);
