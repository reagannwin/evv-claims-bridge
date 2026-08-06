package fhir

import (
	"encoding/json"
	"testing"
	"time"
)

func TestTransformPatient(t *testing.T) {
	raw := json.RawMessage(`{
		"resourceType":"Patient","id":"p1",
		"identifier":[
			{"type":{"coding":[{"code":"SB"}]},"value":"SSN-ignored"},
			{"type":{"coding":[{"code":"MR"}]},"value":"MRN-9001"}
		],
		"name":[{"use":"nickname","family":"Nick","given":["Nicky"]},
		        {"use":"official","family":"Alvarez","given":["Maria","J"]}],
		"gender":"FEMALE","birthDate":"1954-07-02"}`)

	got, ok := TransformPatient(raw)
	if !ok {
		t.Fatal("TransformPatient returned ok=false")
	}
	if got.FHIRID != "p1" {
		t.Errorf("FHIRID = %q", got.FHIRID)
	}
	if got.FamilyName != "Alvarez" || got.GivenName != "Maria" {
		t.Errorf("name = %q %q, want the official name preferred over the nickname", got.GivenName, got.FamilyName)
	}
	if got.MRN != "MRN-9001" {
		t.Errorf("MRN = %q, want the MR-typed identifier, not the first one", got.MRN)
	}
	if got.Gender != "female" {
		t.Errorf("Gender = %q, want lowercased", got.Gender)
	}
	if got.BirthDate == nil || !got.BirthDate.Equal(time.Date(1954, 7, 2, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("BirthDate = %v", got.BirthDate)
	}
	if got.DisplayName() != "Alvarez, Maria" {
		t.Errorf("DisplayName() = %q", got.DisplayName())
	}
}

func TestTransformPatientRejectsUnusable(t *testing.T) {
	for _, raw := range []string{`not json`, `{"resourceType":"Patient"}`, `{}`} {
		if _, ok := TransformPatient(json.RawMessage(raw)); ok {
			t.Errorf("TransformPatient(%s) = ok, want false — a resource with no id cannot be upserted", raw)
		}
	}
}

func TestTransformPatientFallsBackToNameText(t *testing.T) {
	got, ok := TransformPatient(json.RawMessage(`{"id":"p2","name":[{"text":"Jordan Vega"}]}`))
	if !ok {
		t.Fatal("ok=false")
	}
	if got.GivenName != "Jordan" || got.FamilyName != "Vega" {
		t.Errorf("got %q %q, want Jordan / Vega parsed from name.text", got.GivenName, got.FamilyName)
	}
}

// An Encounter carries actual service times: it describes care that happened.
// This is the distinction the whole visit-verification story rests on.
func TestTransformEncounterProducesVerifiedTimes(t *testing.T) {
	raw := json.RawMessage(`{
		"resourceType":"Encounter","id":"e1","status":"FINISHED",
		"serviceType":{"coding":[{"code":"T1019","display":"Personal care services"}]},
		"subject":{"reference":"Patient/p1"},
		"period":{"start":"2026-03-04T09:00:00Z","end":"2026-03-04T11:30:00Z"},
		"participant":[{"individual":{"reference":"Practitioner/pr1"}}]}`)

	v, ok := TransformEncounter(raw)
	if !ok {
		t.Fatal("ok=false")
	}
	if v.SourceResource != "Encounter" {
		t.Errorf("SourceResource = %q", v.SourceResource)
	}
	if v.PatientFHIR != "p1" || v.PractitionerFHIR != "pr1" {
		t.Errorf("refs = %q / %q", v.PatientFHIR, v.PractitionerFHIR)
	}
	if v.Status != "finished" {
		t.Errorf("Status = %q, want lowercased", v.Status)
	}
	if v.ServiceCode != "T1019" || v.ServiceType != "Personal care services" {
		t.Errorf("service = %q / %q", v.ServiceCode, v.ServiceType)
	}
	if !v.HasVerifiedTimes() {
		t.Error("HasVerifiedTimes() = false; an Encounter with a period is the verified case")
	}
	if d, ok := v.DurationMinutes(); !ok || d != 150 {
		t.Errorf("DurationMinutes() = %d, %v, want 150, true", d, ok)
	}
}

func TestTransformEncounterFallsBackToType(t *testing.T) {
	v, ok := TransformEncounter(json.RawMessage(`{
		"id":"e2","type":[{"text":"Home health visit","coding":[{"code":"S9123"}]}],
		"subject":{"reference":"Patient/p1"}}`))
	if !ok {
		t.Fatal("ok=false")
	}
	if v.ServiceType != "Home health visit" || v.ServiceCode != "S9123" {
		t.Errorf("fallback to type[] failed: %q / %q", v.ServiceType, v.ServiceCode)
	}
	if v.HasVerifiedTimes() {
		t.Error("HasVerifiedTimes() = true with no period")
	}
	if _, ok := v.DurationMinutes(); ok {
		t.Error("DurationMinutes() reported a duration with no times at all")
	}
}

// An Appointment is scheduled, not delivered: its times must land in the
// scheduled columns so it is correctly counted as unverified.
func TestTransformAppointmentIsScheduledNotVerified(t *testing.T) {
	raw := json.RawMessage(`{
		"resourceType":"Appointment","id":"a1","status":"booked",
		"serviceType":[{"text":"Homemaker"}],
		"start":"2026-03-05T13:00:00Z","end":"2026-03-05T14:00:00Z",
		"participant":[
			{"actor":{"reference":"Practitioner/pr9"}},
			{"actor":{"reference":"Patient/p3"}},
			{"actor":{"reference":"Location/l1"}}]}`)

	v, ok := TransformAppointment(raw)
	if !ok {
		t.Fatal("ok=false")
	}
	if v.SourceResource != "Appointment" {
		t.Errorf("SourceResource = %q", v.SourceResource)
	}
	if v.PatientFHIR != "p3" || v.PractitionerFHIR != "pr9" {
		t.Errorf("participants resolved to %q / %q; the Location must be ignored", v.PatientFHIR, v.PractitionerFHIR)
	}
	if v.HasVerifiedTimes() {
		t.Error("an Appointment must never count as having verified times")
	}
	if v.ScheduledStart == nil || v.ScheduledEnd == nil {
		t.Fatal("scheduled window not populated")
	}
	if d, ok := v.DurationMinutes(); !ok || d != 60 {
		t.Errorf("DurationMinutes() = %d, %v, want 60 from the scheduled window", d, ok)
	}
}

func TestTransformCoverage(t *testing.T) {
	v, ok := TransformCoverage(json.RawMessage(`{
		"id":"c1","status":"ACTIVE","subscriberId":"SUB-1",
		"beneficiary":{"reference":"Patient/p1"},
		"payor":[{"reference":"Organization/org1"},{"reference":"Organization/org2"}],
		"period":{"start":"2026-01-01","end":"2026-12-31"}}`))
	if !ok {
		t.Fatal("ok=false")
	}
	if v.PatientFHIR != "p1" || v.PayerFHIR != "org1" {
		t.Errorf("refs = %q / %q, want the first payor", v.PatientFHIR, v.PayerFHIR)
	}
	if v.Status != "active" {
		t.Errorf("Status = %q", v.Status)
	}
}

func TestTransformClaim(t *testing.T) {
	t.Run("uses total when present and prefers the focal coverage", func(t *testing.T) {
		c, ok := TransformClaim(json.RawMessage(`{
			"id":"cl1","status":"active","use":"CLAIM",
			"patient":{"reference":"Patient/p1"},
			"billablePeriod":{"start":"2026-03-01","end":"2026-03-31"},
			"insurance":[
				{"sequence":1,"focal":false,"coverage":{"reference":"Coverage/cov-secondary"}},
				{"sequence":2,"focal":true,"coverage":{"reference":"Coverage/cov-primary"}}],
			"item":[{"sequence":1,"net":{"value":100,"currency":"USD"},
			         "encounter":[{"reference":"Encounter/e1"}]}],
			"total":{"value":420.50,"currency":"USD"}}`))
		if !ok {
			t.Fatal("ok=false")
		}
		if c.TotalAmount != 420.50 {
			t.Errorf("TotalAmount = %v, want the explicit total", c.TotalAmount)
		}
		if c.CoverageFHIR != "cov-primary" {
			t.Errorf("CoverageFHIR = %q, want the focal coverage", c.CoverageFHIR)
		}
		if c.VisitFHIR != "e1" {
			t.Errorf("VisitFHIR = %q, want the item's encounter reference", c.VisitFHIR)
		}
		if c.Use != "claim" {
			t.Errorf("Use = %q, want lowercased", c.Use)
		}
	})

	// Synthetic generators frequently omit Claim.total. Falling back to the sum
	// of item nets is what keeps billed amounts from all reading as zero, which
	// would make every denial look like it cost nothing.
	t.Run("sums item nets when total is absent", func(t *testing.T) {
		c, ok := TransformClaim(json.RawMessage(`{
			"id":"cl2","patient":{"reference":"Patient/p1"},
			"item":[{"net":{"value":60.25}},{"net":{"value":39.75}}]}`))
		if !ok {
			t.Fatal("ok=false")
		}
		if c.TotalAmount != 100.00 {
			t.Errorf("TotalAmount = %v, want 100 summed from items", c.TotalAmount)
		}
		if c.Currency != "USD" {
			t.Errorf("Currency = %q, want the USD default", c.Currency)
		}
	})
}

func TestTransformClaimResponseCollectsBothReasonSources(t *testing.T) {
	raw := json.RawMessage(`{
		"resourceType":"ClaimResponse","id":"cr1","outcome":"ERROR",
		"request":{"reference":"Claim/cl1"},
		"disposition":"Denied for missing information",
		"payment":{"amount":{"value":0,"currency":"USD"},"date":"2026-04-01"},
		"error":[{"code":{"coding":[{"code":"197"}],"text":"No authorization on file"}}],
		"item":[{"itemSequence":1,"adjudication":[
			{"category":{"coding":[{"code":"benefit"}]},"amount":{"value":0}},
			{"category":{"coding":[{"code":"denied"}]},"reason":{"coding":[{"code":"16"}]},"amount":{"value":250.00}},
			{"category":{"coding":[{"code":"deductible"}]},"amount":{"value":25.00}}]}]}`)

	cr, ok := TransformClaimResponse(raw)
	if !ok {
		t.Fatal("ok=false")
	}
	if cr.ClaimFHIR != "cl1" {
		t.Errorf("ClaimFHIR = %q", cr.ClaimFHIR)
	}
	if cr.Outcome != "error" {
		t.Errorf("Outcome = %q, want lowercased", cr.Outcome)
	}
	if cr.AdjudicatedAt == nil {
		t.Error("AdjudicatedAt is nil; payment.date should have supplied it")
	}

	byCode := map[string]float64{}
	for _, a := range cr.Adjustments {
		byCode[a.CARCCode] = a.Amount
	}
	if _, ok := byCode["197"]; !ok {
		t.Error("missing CARC 197 from ClaimResponse.error")
	}
	if got := byCode["16"]; got != 250.00 {
		t.Errorf("CARC 16 amount = %v, want 250 from the denied adjudication line", got)
	}
	// A deductible line with no reason code must still be attributed rather
	// than dropped — that money is real and belongs on the worklist.
	if got := byCode["1"]; got != 25.00 {
		t.Errorf("deductible fell back to CARC %v; want CARC 1 with 25.00, got map %v", got, byCode)
	}
	// "benefit" is a paid line, not an adjustment. Counting it would inflate
	// denied totals.
	if len(cr.Adjustments) != 3 {
		t.Errorf("got %d adjustments, want 3 — the 'benefit' line must not be counted: %#v",
			len(cr.Adjustments), cr.Adjustments)
	}
}

// Regression: the same CARC appearing in both error[] (no amount) and an
// adjudication line (with the amount) must merge to one entry carrying the
// money. Taking the first occurrence silently zeroed every denial amount.
func TestTransformClaimResponseMergesAmountAcrossSources(t *testing.T) {
	cr, ok := TransformClaimResponse(json.RawMessage(`{
		"id":"cr-merge","request":{"reference":"Claim/cl1"},"outcome":"error",
		"error":[{"code":{"coding":[{"code":"29"}]}}],
		"item":[{"adjudication":[
			{"category":{"coding":[{"code":"denied"}]},"reason":{"coding":[{"code":"29"}]},
			 "amount":{"value":261.53,"currency":"USD"}}]}]}`))
	if !ok {
		t.Fatal("ok=false")
	}
	if len(cr.Adjustments) != 1 {
		t.Fatalf("got %d adjustments, want 1 merged entry: %#v", len(cr.Adjustments), cr.Adjustments)
	}
	if cr.Adjustments[0].Amount != 261.53 {
		t.Errorf("Amount = %v, want 261.53 — the amount-bearing occurrence must win",
			cr.Adjustments[0].Amount)
	}
}

func TestTransformClaimResponseDeduplicatesReasons(t *testing.T) {
	cr, ok := TransformClaimResponse(json.RawMessage(`{
		"id":"cr2","request":{"reference":"Claim/cl1"},
		"error":[{"code":{"coding":[{"code":"16"}]}},{"code":{"coding":[{"code":"16"}]}}],
		"item":[{"adjudication":[
			{"category":{"coding":[{"code":"denied"}]},"reason":{"coding":[{"code":"16"}]},"amount":{"value":10}}]}]}`))
	if !ok {
		t.Fatal("ok=false")
	}
	if len(cr.Adjustments) != 1 {
		t.Errorf("got %d adjustments, want 1 after dedupe: %#v", len(cr.Adjustments), cr.Adjustments)
	}
}

func TestTransformClaimResponseFallsBackToCreatedAndProcessNote(t *testing.T) {
	cr, ok := TransformClaimResponse(json.RawMessage(`{
		"id":"cr3","request":{"reference":"Claim/cl9"},"created":"2026-05-06",
		"processNote":[{"text":"Adjudicated per contract"}]}`))
	if !ok {
		t.Fatal("ok=false")
	}
	if cr.AdjudicatedAt == nil {
		t.Error("AdjudicatedAt should fall back to created when payment.date is absent")
	}
	if cr.Disposition != "Adjudicated per contract" {
		t.Errorf("Disposition = %q, want the process note fallback", cr.Disposition)
	}
}

func TestTransformOrganizationNamesUnnamedPayers(t *testing.T) {
	p, ok := TransformOrganization(json.RawMessage(`{"id":"org7"}`))
	if !ok {
		t.Fatal("ok=false")
	}
	if p.Name != "Organization/org7" {
		t.Errorf("Name = %q, want a synthesized label so the UI never shows a blank payer", p.Name)
	}
}

func TestTransformPractitionerPrefersNPI(t *testing.T) {
	p, ok := TransformPractitioner(json.RawMessage(`{
		"id":"pr1",
		"identifier":[{"type":{"text":"State license"},"value":"LIC-1"},
		              {"type":{"coding":[{"code":"NPI"}]},"value":"1234567890"}],
		"name":[{"family":"Okafor","given":["Ada"]}]}`))
	if !ok {
		t.Fatal("ok=false")
	}
	if p.NPI != "1234567890" {
		t.Errorf("NPI = %q, want the NPI-typed identifier", p.NPI)
	}
}
