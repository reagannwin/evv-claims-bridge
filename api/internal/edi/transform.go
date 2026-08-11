package edi

import (
	"fmt"
	"strings"
	"time"

	"github.com/reagannguyen/evv-claims-bridge/api/internal/denial"
	"github.com/reagannguyen/evv-claims-bridge/api/internal/model"
)

// SourceName identifies claims that arrived from an 835 rather than from FHIR.
const SourceName = "835"

// idPrefix namespaces every identifier this transform mints.
//
// A payer's claim control number is only unique within that payer, and an
// agency's own control number is only unique within the agency. Neither is safe
// to drop into a column that also holds FHIR resource ids: a collision would
// silently merge two unrelated claims, which is a far worse failure than
// storing the same claim twice. Everything is therefore namespaced, and the
// original identifiers are preserved in their own fields.
const idPrefix = "835:"

// Transform converts parsed remittances into the shared domain model.
//
// What an 835 cannot tell you is as important as what it can. There is no
// visit record in a remittance — no clock-in, no clock-out, no caregiver
// schedule — so claims from this path have no linked visit, and the worklist
// must show that as "not linked" rather than as an unverified visit. Coverage
// is likewise absent: an 835 names the payer but not the member's policy.
func Transform(rems []Remittance) model.Batch {
	var b model.Batch

	seenPayer := map[string]bool{}
	seenPatient := map[string]bool{}
	seenProvider := map[string]bool{}
	seenClaim := map[string]bool{}

	for _, rem := range rems {
		payerID := payerKey(rem.Payer)
		if payerID != "" && !seenPayer[payerID] {
			seenPayer[payerID] = true
			b.Payers = append(b.Payers, model.Payer{
				FHIRID: payerID,
				Name:   orFallback(rem.Payer.Name, "Unknown payer"),
			})
		}

		for _, c := range rem.Claims {
			patientID := patientKey(c)
			if patientID != "" && !seenPatient[patientID] {
				seenPatient[patientID] = true
				b.Patients = append(b.Patients, model.Patient{
					FHIRID:     patientID,
					MRN:        c.PatientID,
					GivenName:  c.PatientName.First,
					FamilyName: c.PatientName.Last,
				})
			}

			if c.RenderingNPI != "" && !seenProvider[c.RenderingNPI] {
				seenProvider[c.RenderingNPI] = true
				b.Practitioners = append(b.Practitioners, model.Practitioner{
					FHIRID:     idPrefix + "provider:" + c.RenderingNPI,
					NPI:        c.RenderingNPI,
					GivenName:  c.RenderingName.First,
					FamilyName: c.RenderingName.Last,
				})
			}

			claimID := claimKey(c)
			if seenClaim[claimID] {
				// The same claim appearing twice in one interchange is a payer
				// quirk, not an error. Last one wins, matching the upsert.
				continue
			}
			seenClaim[claimID] = true

			serviceDate := claimServiceDate(c)

			b.Claims = append(b.Claims, model.Claim{
				FHIRID:        claimID,
				PatientFHIR:   patientID,
				CoverageFHIR:  "", // an 835 does not carry the member's policy
				VisitFHIR:     "", // and carries no visit record at all
				PayerFHIR:     payerID,
				Status:        "active",
				Use:           "claim",
				Source:        SourceName,
				SubmitterID:   c.SubmitterID,
				BilledStart:   c.StatementStart,
				BilledEnd:     c.StatementEnd,
				TotalAmount:   c.Charged,
				Currency:      "USD",
				CreatedAtFHIR: serviceDate,
			})

			b.ClaimResponses = append(b.ClaimResponses, model.ClaimResponse{
				FHIRID:        idPrefix + "cr:" + strings.TrimPrefix(claimID, idPrefix+"claim:"),
				ClaimFHIR:     claimID,
				Outcome:       Outcome(c.StatusCode, c.Charged, c.Paid),
				Disposition:   disposition(rem, c),
				PaymentAmount: c.Paid,
				Currency:      "USD",
				AdjudicatedAt: adjudicationDate(rem, c),
				Adjustments:   mergeAdjustments(c),
			})
		}
	}

	return b
}

// mergeAdjustments flattens claim-level and service-level CAS entries and
// merges duplicates.
//
// The same reason code legitimately appears more than once on a claim: once at
// claim level and again on each service line it affected. Those are the same
// denial reported at two granularities, so the amounts are summed rather than
// deduplicated — dropping one would understate the money, and keeping both
// separately would double-count it in the worklist.
func mergeAdjustments(c Claim) []model.Adjustment {
	index := map[string]int{} // CARC -> position in out
	var out []model.Adjustment

	claimRemark := first(c.RemarkCodes)

	// Entries are keyed on the CARC alone, not on CARC+RARC. An 835 does not
	// bind remark codes to individual adjustments -- MOA and LQ sit beside the
	// CAS segments rather than inside them -- so the same reason code arrives
	// once bare at claim level and once carrying a remark at service level.
	// Keying on the pair would split one denial into two worklist rows, one of
	// them showing no money.
	upsert := func(carc, rarc, reason string, amount float64, countAmount bool) {
		carc = denial.Normalize(carc)
		if carc == "" {
			return
		}
		i, ok := index[carc]
		if !ok {
			i = len(out)
			index[carc] = i
			out = append(out, model.Adjustment{CARCCode: carc})
		}
		if out[i].RARCCode == "" {
			out[i].RARCCode = denial.Normalize(rarc)
		}
		if out[i].Reason == "" {
			out[i].Reason = reason
		}
		if countAmount {
			out[i].Amount += amount
		}
	}

	// Claim-level adjustments are authoritative for the money.
	atClaimLevel := map[string]bool{}
	for _, a := range c.Adjustments {
		atClaimLevel[denial.Normalize(a.ReasonCode)] = true
	}
	for _, a := range c.Adjustments {
		upsert(a.ReasonCode, claimRemark, groupReason(a.GroupCode), a.Amount, true)
	}

	// Service-level adjustments add remark codes and any reason the claim
	// level did not already report. Their amounts only count in that second
	// case: a payer restates the same denial at both granularities, so summing
	// both would double the money on every worklist row.
	for _, s := range c.Services {
		lineRemark := first(s.RemarkCodes)
		if lineRemark == "" {
			lineRemark = claimRemark
		}
		for _, a := range s.Adjustments {
			carc := denial.Normalize(a.ReasonCode)
			upsert(a.ReasonCode, lineRemark, groupReason(a.GroupCode), a.Amount, !atClaimLevel[carc])
		}
	}

	return out
}

// groupReason turns CAS01 into words. It answers "who eats this" independently
// of the reason code, and a biller reads it first.
func groupReason(group string) string {
	switch strings.ToUpper(group) {
	case "CO":
		return "Contractual obligation"
	case "PR":
		return "Patient responsibility"
	case "OA":
		return "Other adjustment"
	case "PI":
		return "Payer initiated reduction"
	case "CR":
		return "Correction or reversal"
	case "":
		return ""
	default:
		return group
	}
}

func disposition(rem Remittance, c Claim) string {
	parts := []string{StatusDescription(c.StatusCode)}
	if name := FilingIndicatorName(c.FilingIndicator); name != "" {
		parts = append(parts, name)
	}
	if c.PayerControlNumber != "" {
		parts = append(parts, "payer claim "+c.PayerControlNumber)
	}
	if rem.TraceNumber != "" {
		parts = append(parts, "remit "+rem.TraceNumber)
	}
	return strings.Join(parts, " · ")
}

// adjudicationDate prefers the payment date on the remittance, falling back to
// the production date and then to the end of the claim's statement period.
func adjudicationDate(rem Remittance, c Claim) *time.Time {
	switch {
	case rem.PaymentDate != nil:
		return rem.PaymentDate
	case rem.ProductionDate != nil:
		return rem.ProductionDate
	default:
		return c.StatementEnd
	}
}

// claimServiceDate is the earliest date the claim covers, used as the claim's
// created date so the worklist can show "service date" for 835-sourced rows.
func claimServiceDate(c Claim) *time.Time {
	if c.StatementStart != nil {
		return c.StatementStart
	}
	var earliest *time.Time
	for _, s := range c.Services {
		if s.ServiceDate == nil {
			continue
		}
		if earliest == nil || s.ServiceDate.Before(*earliest) {
			earliest = s.ServiceDate
		}
	}
	if earliest != nil {
		return earliest
	}
	return c.StatementEnd
}

func payerKey(p Party) string {
	switch {
	case p.ID != "":
		return idPrefix + "payer:" + slug(p.ID)
	case p.Name != "":
		return idPrefix + "payer:" + slug(p.Name)
	default:
		return idPrefix + "payer:unknown"
	}
}

func patientKey(c Claim) string {
	switch {
	case c.PatientID != "":
		return idPrefix + "patient:" + slug(c.PatientID)
	case !c.PatientName.Empty():
		// No member id on the claim. Falling back to the name keeps the row
		// usable, at the cost of merging two members who share a name — which
		// is why the member id is preferred whenever the payer sends one.
		return idPrefix + "patient:" + slug(c.PatientName.Display())
	default:
		return idPrefix + "patient:" + slug(c.SubmitterID)
	}
}

func claimKey(c Claim) string {
	base := c.SubmitterID
	if base == "" {
		base = c.PayerControlNumber
	}
	if base == "" {
		// Nothing identifies this claim. Rather than drop it, mint a stable key
		// from what is there so the money still reaches the worklist.
		base = fmt.Sprintf("anon-%s-%.2f", c.PatientID, c.Charged)
	}
	return idPrefix + "claim:" + slug(base)
}

// slug normalizes an identifier for use in a key column: trimmed, uppercased,
// and with separator characters collapsed so "ABC 123" and "abc-123" do not
// become two different claims.
func slug(s string) string {
	s = strings.TrimSpace(strings.ToUpper(s))
	var b strings.Builder
	lastDash := false
	for _, r := range s {
		switch {
		case r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			b.WriteRune(r)
			lastDash = false
		default:
			if !lastDash && b.Len() > 0 {
				b.WriteByte('-')
				lastDash = true
			}
		}
	}
	return strings.Trim(b.String(), "-")
}

func orFallback(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}
