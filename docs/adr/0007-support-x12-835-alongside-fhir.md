# 7. Support X12 835 alongside FHIR

## Status

Accepted.

## Context

The service was built against HL7 FHIR R4 `ClaimResponse` resources. That is a
clean model and the right target for where healthcare interoperability is
going, but it has one problem as a demonstration of denial management: **no
payer sends it today.**

What an agency actually receives is an **X12 835 Health Care Claim
Payment/Advice** — a flat, delimited EDI file, downloaded from a payer portal or
dropped on an SFTP server. A biller working denials is reading an 835 (or the
human-readable EOB derived from one), not a FHIR bundle.

Supporting only FHIR meant the project modelled the right problem with the wrong
input.

## Decision

Read both. The 835 gets its own parser and transform; everything downstream is
shared.

```
FHIR ClaimResponse ──┐
                     ├──> model.Batch ──> store.SaveBatch ──> worklist
X12 835 remittance ──┘
```

The domain model, the denial catalogue, the storage layer, the worklist queries
and the entire front end are untouched by the addition. The seam was already in
the right place — `model.Batch` — and the model's own doc comment had
anticipated this exact case.

Three entry points, because the file arrives in different ways:

| Entry point | For |
|---|---|
| `POST /api/v1/remittances` | An upload, from the UI or a script |
| `cmd/remit` | A file and a terminal, no database required |
| `internal/edi` | Anything else that wants the parsed structure |

## Consequences

### The parser reads delimiters from the ISA, not from convention

X12 does not fix its delimiters. They are declared by byte offset inside the
ISA segment: element separator at byte 4, component separator at byte 105,
segment terminator at byte 106. Assuming `*` and `~` works until the first
payer who does not use them.

Both fixtures in `internal/edi/testdata` contain the same content, one with
conventional delimiters and one with `|`, `>` and `\`. A test asserts the parsed
result is identical. If that test ever fails, something is assuming asterisks.

### An 835 says nothing about visits, and the schema now admits that

This is the consequence that changed the database.

A remittance carries no visit record — no clock-in, no clock-out, no caregiver
schedule. Before this change the worklist rendered any claim without a linked
visit as **"No times"**, meaning "the caregiver never clocked out". For an
835-sourced claim that is not merely imprecise, it is false, and it would send a
biller chasing a clock-out that was never in scope.

So `claims` gained a `source` column, `WorklistItem` gained `visitLinked`, and
the UI distinguishes three states rather than two:

| State | Meaning |
|---|---|
| Verified | A visit exists and has both times |
| No times | A visit exists and is missing a clock-out — **actionable** |
| Not linked | No visit record exists — the file never carried one |

### Claims gained a direct payer link

A FHIR claim reaches its payer through `Coverage`. An 835 names the payer but
carries no coverage record, so routing through `Coverage` produced "Unknown
payer" on every remittance row while the payer's name sat unused one table over.
`claims.payer_id` is populated only by the 835 path; the worklist coalesces the
two routes.

### Every identifier is namespaced

A payer's claim control number is unique within that payer. An agency's own
control number is unique within the agency. Neither is safe in a column that
also holds FHIR resource ids, so all minted keys carry an `835:` prefix and the
original identifiers are preserved in their own fields (`claims.submitter_id`,
which is also now searchable, because it is the number a biller recognises).

The cost is that the same claim arriving from both sources is stored twice. That
is deliberate: storing a claim twice is a visible, explicable problem, while
silently merging two unrelated claims is neither.

### Adjustments are keyed on the reason code alone

A payer reports the same reason code at claim level and again on each service
line it affected. Those are one denial described at two granularities.

- Summing both **doubles the money** on every worklist row.
- Keying on CARC + RARC **splits one denial into two rows**, because remark
  codes arrive in separate segments (MOA, LQ) and attach to the service-level
  copy but not the claim-level one.

So entries are keyed on the CARC, claim-level amounts are authoritative, and
service-level entries contribute money only for reason codes the claim level did
not mention. Three tests cover this directly; it is the same class of bug as the
FHIR-side amount-merging regression that motivated the CI smoke job.

### It is not a validating parser

A file that violates the implementation guide but still yields readable segments
is read, not rejected. A biller looking at a denial is better served by partial
information than by a schema error. Malformed input surfaces as a `422` with an
explanation, not a `500`.

### What is still missing

- **PLB** (provider-level adjustments) are ignored. They are real money —
  takebacks, interest, penalties — but they sit outside the claim loops and do
  not belong on a claim worklist without a separate model.
- **Reversals** (CLP02 = 22) are stored as ordinary claims rather than being
  matched against the original payment they reverse.
- **837 claim submission** is not read, so the service knows what was paid but
  not what was billed beyond the totals the 835 echoes back.
