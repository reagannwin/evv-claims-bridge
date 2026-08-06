package fhir

import (
	"encoding/json"
	"strings"

	"github.com/reagannguyen/evv-claims-bridge/api/internal/denial"
	"github.com/reagannguyen/evv-claims-bridge/api/internal/model"
)

// Bundle of transform helpers: FHIR resource -> relational domain model.
//
// Every function here is total: it never returns an error for a semantically
// odd-but-parseable resource, because dropping one visit out of a page because
// its serviceType was missing is worse than storing it with an empty
// serviceType. Structurally invalid JSON is the only failure, and that is
// reported by the caller.

// Known adjudication category codes that carry a denial/adjustment amount.
// HAPI's synthetic data and most real payers use these.
var deniedAdjudicationCategories = map[string]bool{
	"denied":      true,
	"adjustment":  true,
	"noncovered":  true,
	"non-covered": true,
	"deductible":  true,
	"copay":       true,
	"coinsurance": true,
	"contractual": true,
	"patientpay":  true,
	"patient-pay": true,
}

// TransformPatient maps a FHIR Patient.
func TransformPatient(raw json.RawMessage) (model.Patient, bool) {
	var p Patient
	if err := json.Unmarshal(raw, &p); err != nil || p.ID == "" {
		return model.Patient{}, false
	}
	given, family := splitName(p.Name)
	return model.Patient{
		FHIRID:     p.ID,
		MRN:        identifierValue(p.Identifier, "MR", "mrn", "medical record"),
		GivenName:  given,
		FamilyName: family,
		BirthDate:  p.BirthDate.Ptr(),
		Gender:     strings.ToLower(strings.TrimSpace(p.Gender)),
	}, true
}

// TransformPractitioner maps a FHIR Practitioner.
func TransformPractitioner(raw json.RawMessage) (model.Practitioner, bool) {
	var p Practitioner
	if err := json.Unmarshal(raw, &p); err != nil || p.ID == "" {
		return model.Practitioner{}, false
	}
	given, family := splitName(p.Name)
	return model.Practitioner{
		FHIRID:     p.ID,
		NPI:        identifierValue(p.Identifier, "NPI", "npi"),
		GivenName:  given,
		FamilyName: family,
	}, true
}

// TransformOrganization maps a FHIR Organization to a payer.
func TransformOrganization(raw json.RawMessage) (model.Payer, bool) {
	var o Organization
	if err := json.Unmarshal(raw, &o); err != nil || o.ID == "" {
		return model.Payer{}, false
	}
	name := strings.TrimSpace(o.Name)
	if name == "" {
		name = "Organization/" + o.ID
	}
	return model.Payer{FHIRID: o.ID, Name: name}, true
}

// TransformEncounter maps a FHIR Encounter to a delivered visit.
//
// Encounter.period is treated as the *actual* service window: an Encounter in
// FHIR represents care that happened, which is the closest analogue to a
// verified EVV visit.
func TransformEncounter(raw json.RawMessage) (model.Visit, bool) {
	var e Encounter
	if err := json.Unmarshal(raw, &e); err != nil || e.ID == "" {
		return model.Visit{}, false
	}
	v := model.Visit{
		FHIRID:         e.ID,
		SourceResource: "Encounter",
		PatientFHIR:    e.Subject.ID(),
		Status:         strings.ToLower(strings.TrimSpace(e.Status)),
		ServiceType:    e.ServiceType.Label(),
		ServiceCode:    e.ServiceType.FirstCode(),
		ActualStart:    e.Period.Start.Ptr(),
		ActualEnd:      e.Period.End.Ptr(),
	}
	if v.ServiceType == "" && len(e.Type) > 0 {
		v.ServiceType = e.Type[0].Label()
		v.ServiceCode = e.Type[0].FirstCode()
	}
	for _, p := range e.Participant {
		if id := p.Individual.ID(); id != "" {
			v.PractitionerFHIR = id
			break
		}
	}
	return v, true
}

// TransformAppointment maps a FHIR Appointment to a scheduled visit.
func TransformAppointment(raw json.RawMessage) (model.Visit, bool) {
	var a Appointment
	if err := json.Unmarshal(raw, &a); err != nil || a.ID == "" {
		return model.Visit{}, false
	}
	v := model.Visit{
		FHIRID:         a.ID,
		SourceResource: "Appointment",
		Status:         strings.ToLower(strings.TrimSpace(a.Status)),
		ScheduledStart: a.Start.Ptr(),
		ScheduledEnd:   a.End.Ptr(),
	}
	if len(a.ServiceType) > 0 {
		v.ServiceType = a.ServiceType[0].Label()
		v.ServiceCode = a.ServiceType[0].FirstCode()
	} else {
		v.ServiceType = a.AppointmentType.Label()
		v.ServiceCode = a.AppointmentType.FirstCode()
	}
	for _, p := range a.Participant {
		ref := p.Actor.Reference
		switch {
		case strings.HasPrefix(ref, "Patient/") && v.PatientFHIR == "":
			v.PatientFHIR = p.Actor.ID()
		case strings.HasPrefix(ref, "Practitioner/") && v.PractitionerFHIR == "":
			v.PractitionerFHIR = p.Actor.ID()
		}
	}
	return v, true
}

// TransformCoverage maps a FHIR Coverage.
func TransformCoverage(raw json.RawMessage) (model.Coverage, bool) {
	var c Coverage
	if err := json.Unmarshal(raw, &c); err != nil || c.ID == "" {
		return model.Coverage{}, false
	}
	cov := model.Coverage{
		FHIRID:       c.ID,
		PatientFHIR:  c.Beneficiary.ID(),
		SubscriberID: strings.TrimSpace(c.SubscriberID),
		Status:       strings.ToLower(strings.TrimSpace(c.Status)),
		PeriodStart:  c.Period.Start.Ptr(),
		PeriodEnd:    c.Period.End.Ptr(),
	}
	if len(c.Payor) > 0 {
		cov.PayerFHIR = c.Payor[0].ID()
	}
	return cov, true
}

// TransformClaim maps a FHIR Claim.
//
// Total is preferred when present; otherwise item nets are summed, because
// synthetic generators are inconsistent about populating Claim.total.
func TransformClaim(raw json.RawMessage) (model.Claim, bool) {
	var c Claim
	if err := json.Unmarshal(raw, &c); err != nil || c.ID == "" {
		return model.Claim{}, false
	}
	cl := model.Claim{
		FHIRID:        c.ID,
		PatientFHIR:   c.Patient.ID(),
		Status:        strings.ToLower(strings.TrimSpace(c.Status)),
		Use:           strings.ToLower(strings.TrimSpace(c.Use)),
		BilledStart:   c.BillablePrd.Start.Ptr(),
		BilledEnd:     c.BillablePrd.End.Ptr(),
		TotalAmount:   c.Total.Value,
		Currency:      defaultCurrency(c.Total.Currency),
		CreatedAtFHIR: c.Created.Ptr(),
	}
	for _, ins := range c.Insurance {
		if id := ins.Coverage.ID(); id != "" {
			cl.CoverageFHIR = id
			if ins.Focal {
				break
			}
		}
	}
	var itemSum float64
	for _, it := range c.Item {
		itemSum += it.Net.Value
		if cl.VisitFHIR == "" {
			for _, enc := range it.Encounter {
				if id := enc.ID(); id != "" {
					cl.VisitFHIR = id
					break
				}
			}
		}
		if cl.Currency == "USD" && it.Net.Currency != "" {
			cl.Currency = defaultCurrency(it.Net.Currency)
		}
	}
	if cl.TotalAmount == 0 && itemSum > 0 {
		cl.TotalAmount = itemSum
	}
	return cl, true
}

// TransformClaimResponse maps a FHIR ClaimResponse and its adjustment lines.
//
// Denial reasons are collected from two places, because payers and synthetic
// generators disagree about where they belong: ClaimResponse.error[].code and
// item[].adjudication[] entries whose category marks them as a denial or
// adjustment. Both are normalized into model.Adjustment.
func TransformClaimResponse(raw json.RawMessage) (model.ClaimResponse, bool) {
	var r ClaimResponse
	if err := json.Unmarshal(raw, &r); err != nil || r.ID == "" {
		return model.ClaimResponse{}, false
	}
	cr := model.ClaimResponse{
		FHIRID:        r.ID,
		ClaimFHIR:     r.Request.ID(),
		Outcome:       strings.ToLower(strings.TrimSpace(r.Outcome)),
		Disposition:   strings.TrimSpace(r.Disposition),
		PaymentAmount: r.Payment.Amount.Value,
		Currency:      defaultCurrency(r.Payment.Amount.Currency),
	}
	if t := r.Payment.Date.Ptr(); t != nil {
		cr.AdjudicatedAt = t
	} else {
		cr.AdjudicatedAt = r.Created.Ptr()
	}
	if len(r.ProcessNote) > 0 && cr.Disposition == "" {
		cr.Disposition = strings.TrimSpace(r.ProcessNote[0].Text)
	}

	// The same reason code routinely appears in both places: once in error[]
	// with no amount, and once in an adjudication line carrying the money.
	// Merging rather than first-wins matters — dropping the later occurrence
	// silently zeroes the denied amount for that reason, which then reads on
	// the dashboard as "denied, but it cost nothing".
	index := map[string]int{}
	add := func(carc, rarc, reason string, amount float64) {
		carc = denial.Normalize(carc)
		if carc == "" {
			return
		}
		rarc = denial.Normalize(rarc)
		key := carc + "|" + rarc
		if i, ok := index[key]; ok {
			if amount > cr.Adjustments[i].Amount {
				cr.Adjustments[i].Amount = amount
			}
			if cr.Adjustments[i].Reason == "" {
				cr.Adjustments[i].Reason = reason
			}
			return
		}
		index[key] = len(cr.Adjustments)
		cr.Adjustments = append(cr.Adjustments, model.Adjustment{
			CARCCode: carc,
			RARCCode: rarc,
			Amount:   amount,
			Reason:   reason,
		})
	}

	for _, e := range r.Error {
		add(e.Code.FirstCode(), "", e.Code.Label(), 0)
	}
	for _, it := range r.Item {
		for _, adj := range it.Adjudication {
			cat := strings.ToLower(adj.Category.FirstCode())
			if cat == "" {
				cat = strings.ToLower(adj.Category.Text)
			}
			if !deniedAdjudicationCategories[cat] {
				continue
			}
			amount := adj.Amount.Value
			if amount == 0 {
				amount = adj.Value
			}
			code := adj.Reason.FirstCode()
			if code == "" {
				// No CARC on the line: synthesize from the category so the
				// amount is still attributed rather than silently lost.
				code = categoryFallbackCARC(cat)
			}
			add(code, "", adj.Reason.Label(), amount)
		}
	}
	return cr, true
}

// categoryFallbackCARC maps an adjudication category with no reason code onto
// the closest CARC, so amounts are never orphaned.
func categoryFallbackCARC(category string) string {
	switch category {
	case "deductible":
		return "1"
	case "coinsurance":
		return "2"
	case "copay", "patientpay", "patient-pay":
		return "3"
	case "noncovered", "non-covered":
		return "96"
	case "contractual":
		return "45"
	case "denied":
		return "16"
	default:
		return ""
	}
}

func defaultCurrency(c string) string {
	if c = strings.ToUpper(strings.TrimSpace(c)); c != "" {
		return c
	}
	return "USD"
}

func splitName(names []HumanName) (given, family string) {
	if len(names) == 0 {
		return "", ""
	}
	n := names[0]
	// Prefer an official name when one is present.
	for _, c := range names {
		if strings.EqualFold(c.Use, "official") {
			n = c
			break
		}
	}
	family = strings.TrimSpace(n.Family)
	if len(n.Given) > 0 {
		given = strings.TrimSpace(n.Given[0])
	}
	if given == "" && family == "" && strings.TrimSpace(n.Text) != "" {
		parts := strings.Fields(n.Text)
		if len(parts) == 1 {
			family = parts[0]
		} else if len(parts) > 1 {
			given = parts[0]
			family = strings.Join(parts[1:], " ")
		}
	}
	return given, family
}

// identifierValue returns the first identifier whose type code or type text
// matches any of the supplied hints, falling back to the first identifier with
// a value at all.
func identifierValue(ids []Identifier, hints ...string) string {
	for _, id := range ids {
		code := strings.ToLower(id.Type.FirstCode())
		text := strings.ToLower(id.Type.Text)
		for _, h := range hints {
			h = strings.ToLower(h)
			if (code != "" && code == h) || (text != "" && strings.Contains(text, h)) {
				if v := strings.TrimSpace(id.Value); v != "" {
					return v
				}
			}
		}
	}
	for _, id := range ids {
		if v := strings.TrimSpace(id.Value); v != "" {
			return v
		}
	}
	return ""
}
