package edi

import (
	"strings"
	"testing"

	"github.com/reagannguyen/evv-claims-bridge/api/internal/model"
)

func transformSample(t *testing.T) model.Batch {
	t.Helper()
	rems, err := ParseString(load(t, "sample.835"))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return Transform(rems)
}

func claimByID(t *testing.T, b model.Batch, submitter string) (model.Claim, model.ClaimResponse) {
	t.Helper()
	for _, c := range b.Claims {
		if c.SubmitterID != submitter {
			continue
		}
		for _, r := range b.ClaimResponses {
			if r.ClaimFHIR == c.FHIRID {
				return c, r
			}
		}
		t.Fatalf("claim %s has no response", submitter)
	}
	t.Fatalf("claim %s not found", submitter)
	return model.Claim{}, model.ClaimResponse{}
}

func TestTransformProducesOneClaimPerCLP(t *testing.T) {
	b := transformSample(t)
	if len(b.Claims) != 4 {
		t.Fatalf("got %d claims, want 4", len(b.Claims))
	}
	if len(b.ClaimResponses) != 4 {
		t.Fatalf("got %d responses, want 4", len(b.ClaimResponses))
	}
	if len(b.Payers) != 1 {
		t.Fatalf("got %d payers, want 1", len(b.Payers))
	}
	if b.Payers[0].Name != "NORTH STAR HEALTH PLAN" {
		t.Errorf("payer name = %q", b.Payers[0].Name)
	}
	// Four distinct members, and one caregiver who appears on two claims.
	if len(b.Patients) != 4 {
		t.Errorf("got %d patients, want 4", len(b.Patients))
	}
	if len(b.Practitioners) != 1 {
		t.Errorf("got %d practitioners, want 1 deduplicated", len(b.Practitioners))
	}
}

// Every identifier an 835 supplies is only unique within one payer or one
// agency. Dropping them unnamespaced into the same column as FHIR resource ids
// would let an unrelated claim overwrite a real one.
func TestTransformNamespacesIdentifiers(t *testing.T) {
	b := transformSample(t)
	for _, c := range b.Claims {
		if !strings.HasPrefix(c.FHIRID, "835:claim:") {
			t.Errorf("claim id %q is not namespaced", c.FHIRID)
		}
	}
	for _, p := range b.Patients {
		if !strings.HasPrefix(p.FHIRID, "835:patient:") {
			t.Errorf("patient id %q is not namespaced", p.FHIRID)
		}
	}
	for _, p := range b.Payers {
		if !strings.HasPrefix(p.FHIRID, "835:payer:") {
			t.Errorf("payer id %q is not namespaced", p.FHIRID)
		}
	}
	for _, r := range b.ClaimResponses {
		if !strings.HasPrefix(r.FHIRID, "835:cr:") {
			t.Errorf("response id %q is not namespaced", r.FHIRID)
		}
	}
}

// A remittance contains no visit record and no coverage. Leaving these blank is
// the honest answer; inventing a link would tell a biller the caregiver failed
// to clock out when the file never said anything of the kind.
func TestTransformLeavesVisitAndCoverageUnlinked(t *testing.T) {
	b := transformSample(t)
	for _, c := range b.Claims {
		if c.VisitFHIR != "" {
			t.Errorf("claim %s has a visit link it cannot have: %q", c.SubmitterID, c.VisitFHIR)
		}
		if c.CoverageFHIR != "" {
			t.Errorf("claim %s has a coverage link it cannot have: %q", c.SubmitterID, c.CoverageFHIR)
		}
		if c.Source != SourceName {
			t.Errorf("claim %s source = %q, want %q", c.SubmitterID, c.Source, SourceName)
		}
	}
	if len(b.Visits) != 0 {
		t.Errorf("got %d visits, want none — an 835 has no visit data", len(b.Visits))
	}
	if len(b.Coverages) != 0 {
		t.Errorf("got %d coverages, want none", len(b.Coverages))
	}
}

func TestTransformPreservesSubmitterID(t *testing.T) {
	b := transformSample(t)
	c, _ := claimByID(t, b, "AGY-10002")
	if c.SubmitterID != "AGY-10002" {
		t.Errorf("submitter id = %q", c.SubmitterID)
	}
	if c.TotalAmount != 600 {
		t.Errorf("total = %v, want 600", c.TotalAmount)
	}
}

// The regression this whole design is arranged around: a payer reports the same
// reason code at claim level and again on each service line it affected. Those
// are one denial described twice, so the worklist must show the claim-level
// figure, not the sum.
func TestTransformDoesNotDoubleCountServiceLineAdjustments(t *testing.T) {
	b := transformSample(t)

	tests := []struct {
		submitter string
		carc      string
		want      float64
	}{
		// Claim-level 480 restated once on its single service line.
		{"AGY-10001", "16", 480.00},
		// Claim-level 907.55 restated across two service lines (507.55 + 400).
		{"AGY-10003", "197", 907.55},
		// Claim-level 70 restated on the service line.
		{"AGY-10002", "45", 70.00},
	}

	for _, tc := range tests {
		t.Run(tc.submitter+"/"+tc.carc, func(t *testing.T) {
			_, resp := claimByID(t, b, tc.submitter)
			var found bool
			for _, a := range resp.Adjustments {
				if a.CARCCode != tc.carc {
					continue
				}
				found = true
				if a.Amount != tc.want {
					t.Errorf("CARC %s = %v, want %v (claim level, not summed with service lines)",
						tc.carc, a.Amount, tc.want)
				}
			}
			if !found {
				t.Fatalf("CARC %s missing from %+v", tc.carc, resp.Adjustments)
			}
		})
	}
}

// Each reason code should appear exactly once per claim, whatever combination
// of remark codes arrived with it.
func TestTransformEmitsOneRowPerReasonCode(t *testing.T) {
	b := transformSample(t)
	for _, r := range b.ClaimResponses {
		seen := map[string]int{}
		for _, a := range r.Adjustments {
			seen[a.CARCCode]++
		}
		for code, n := range seen {
			if n > 1 {
				t.Errorf("response %s has CARC %s %d times, want once", r.FHIRID, code, n)
			}
		}
	}
}

// A remark code explains the reason code it accompanies. It arrives in a
// separate segment, so the transform has to associate them.
func TestTransformAttachesRemarkCodes(t *testing.T) {
	b := transformSample(t)

	_, resp := claimByID(t, b, "AGY-10001")
	var got string
	for _, a := range resp.Adjustments {
		if a.CARCCode == "16" {
			got = a.RARCCode
		}
	}
	if got != "N286" {
		t.Errorf("CARC 16 RARC = %q, want N286", got)
	}

	// Claim 3 carries two remark codes on the MOA; the first is used.
	_, resp3 := claimByID(t, b, "AGY-10003")
	for _, a := range resp3.Adjustments {
		if a.CARCCode == "197" && a.RARCCode != "N130" {
			t.Errorf("CARC 197 RARC = %q, want N130", a.RARCCode)
		}
	}
}

// The adjustment group answers "who eats this" before the reason code explains
// why, and a biller reads it first.
func TestTransformCarriesTheAdjustmentGroup(t *testing.T) {
	b := transformSample(t)
	_, resp := claimByID(t, b, "AGY-10002")

	want := map[string]string{
		"45": "Contractual obligation",
		"3":  "Patient responsibility",
	}
	for _, a := range resp.Adjustments {
		if w, ok := want[a.CARCCode]; ok && a.Reason != w {
			t.Errorf("CARC %s reason = %q, want %q", a.CARCCode, a.Reason, w)
		}
	}
}

func TestTransformMapsOutcome(t *testing.T) {
	b := transformSample(t)
	tests := map[string]string{
		"AGY-10001": "error",   // CLP02 = 4, denied
		"AGY-10002": "partial", // paid 505 of 600
		"AGY-10003": "error",   // CLP02 = 4
		"AGY-10004": "partial", // paid 202.55 of 325
	}
	for submitter, want := range tests {
		_, resp := claimByID(t, b, submitter)
		if resp.Outcome != want {
			t.Errorf("%s outcome = %q, want %q", submitter, resp.Outcome, want)
		}
	}
}

// A biller on the phone with a payer is asked for the payer's own claim number
// and the check number. Both belong where they can be read at a glance.
func TestTransformDispositionCarriesTheNumbersAPayerAsksFor(t *testing.T) {
	b := transformSample(t)
	_, resp := claimByID(t, b, "AGY-10001")
	for _, want := range []string{"Denied", "Medicaid", "NSHP2026060001", "EFT20260301A"} {
		if !strings.Contains(resp.Disposition, want) {
			t.Errorf("disposition %q is missing %q", resp.Disposition, want)
		}
	}
}

func TestTransformDates(t *testing.T) {
	b := transformSample(t)
	c, resp := claimByID(t, b, "AGY-10003")
	if c.BilledStart == nil || c.BilledStart.Format("2006-01-02") != "2026-02-10" {
		t.Errorf("billed start = %v, want 2026-02-10", c.BilledStart)
	}
	if c.BilledEnd == nil || c.BilledEnd.Format("2006-01-02") != "2026-02-12" {
		t.Errorf("billed end = %v, want 2026-02-12", c.BilledEnd)
	}
	if resp.AdjudicatedAt == nil || resp.AdjudicatedAt.Format("2006-01-02") != "2026-03-01" {
		t.Errorf("adjudicated = %v, want the remittance payment date", resp.AdjudicatedAt)
	}
}

func TestPatientKeyFallsBack(t *testing.T) {
	tests := []struct {
		name  string
		claim Claim
		want  string
	}{
		{"member id preferred", Claim{PatientID: "MBR 001", PatientName: PersonName{Last: "DOE"}}, "835:patient:MBR-001"},
		{"name when no member id", Claim{PatientName: PersonName{Last: "DOE", First: "JANE"}}, "835:patient:DOE-JANE"},
		{"submitter id as last resort", Claim{SubmitterID: "AGY-9"}, "835:patient:AGY-9"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := patientKey(tc.claim); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// Two spellings of one identifier must not become two claims.
func TestSlugNormalizes(t *testing.T) {
	tests := []struct{ in, want string }{
		{"AGY-10001", "AGY-10001"},
		{"agy 10001", "AGY-10001"},
		{"  AGY_10001 ", "AGY-10001"},
		{"AGY//10001", "AGY-10001"},
		{"", ""},
	}
	for _, tc := range tests {
		if got := slug(tc.in); got != tc.want {
			t.Errorf("slug(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// A claim with no identifier at all still carries money, so it must not be
// silently dropped.
func TestClaimKeyNeverEmpty(t *testing.T) {
	c := Claim{Charged: 125.50, PatientID: "MBR9"}
	got := claimKey(c)
	if got == "" || got == idPrefix+"claim:" {
		t.Fatalf("claim key = %q, want a stable minted key", got)
	}
	if claimKey(c) != got {
		t.Error("claim key is not stable across calls")
	}
}

func TestTransformEmptyInput(t *testing.T) {
	b := Transform(nil)
	if b.Len() != 0 {
		t.Errorf("empty input produced %d resources", b.Len())
	}
}
