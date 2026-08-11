// Package model holds the relational domain the FHIR resources are normalized
// into. It deliberately has no dependency on the fhir package: the storage and
// API layers speak this vocabulary, not FHIR's, so swapping the upstream source
// (a different FHIR server, a flat-file 837/835 feed, a direct DB extract)
// touches only the transform layer.
package model

import "time"

// Patient is the member receiving services.
type Patient struct {
	ID         int64      `json:"id"`
	FHIRID     string     `json:"fhirId"`
	MRN        string     `json:"mrn,omitempty"`
	GivenName  string     `json:"givenName"`
	FamilyName string     `json:"familyName"`
	BirthDate  *time.Time `json:"birthDate,omitempty"`
	Gender     string     `json:"gender,omitempty"`
}

// DisplayName renders "Family, Given" with sane fallbacks.
func (p Patient) DisplayName() string {
	switch {
	case p.FamilyName != "" && p.GivenName != "":
		return p.FamilyName + ", " + p.GivenName
	case p.FamilyName != "":
		return p.FamilyName
	case p.GivenName != "":
		return p.GivenName
	default:
		return p.FHIRID
	}
}

// Practitioner is the caregiver who delivered the visit.
type Practitioner struct {
	ID         int64  `json:"id"`
	FHIRID     string `json:"fhirId"`
	NPI        string `json:"npi,omitempty"`
	GivenName  string `json:"givenName"`
	FamilyName string `json:"familyName"`
}

// Payer is the organization responsible for the claim.
type Payer struct {
	ID     int64  `json:"id"`
	FHIRID string `json:"fhirId"`
	Name   string `json:"name"`
}

// Coverage links a patient to a payer for a period.
type Coverage struct {
	ID           int64      `json:"id"`
	FHIRID       string     `json:"fhirId"`
	PatientFHIR  string     `json:"-"`
	PayerFHIR    string     `json:"-"`
	SubscriberID string     `json:"subscriberId,omitempty"`
	Status       string     `json:"status"`
	PeriodStart  *time.Time `json:"periodStart,omitempty"`
	PeriodEnd    *time.Time `json:"periodEnd,omitempty"`
}

// Visit is a delivered or scheduled unit of service — the EVV record. It is
// sourced from a FHIR Encounter or Appointment.
type Visit struct {
	ID               int64      `json:"id"`
	FHIRID           string     `json:"fhirId"`
	SourceResource   string     `json:"sourceResource"`
	PatientFHIR      string     `json:"-"`
	PractitionerFHIR string     `json:"-"`
	Status           string     `json:"status"`
	ServiceType      string     `json:"serviceType,omitempty"`
	ServiceCode      string     `json:"serviceCode,omitempty"`
	ScheduledStart   *time.Time `json:"scheduledStart,omitempty"`
	ScheduledEnd     *time.Time `json:"scheduledEnd,omitempty"`
	ActualStart      *time.Time `json:"actualStart,omitempty"`
	ActualEnd        *time.Time `json:"actualEnd,omitempty"`
}

// DurationMinutes returns the delivered duration, falling back to the scheduled
// window when actual times are absent. The second return reports whether any
// duration could be derived at all — a visit with neither is exactly the kind of
// record that produces a CARC 16 downstream.
func (v Visit) DurationMinutes() (int, bool) {
	if v.ActualStart != nil && v.ActualEnd != nil {
		return int(v.ActualEnd.Sub(*v.ActualStart).Minutes()), true
	}
	if v.ScheduledStart != nil && v.ScheduledEnd != nil {
		return int(v.ScheduledEnd.Sub(*v.ScheduledStart).Minutes()), true
	}
	return 0, false
}

// HasVerifiedTimes reports whether the visit carries actual clock-in and
// clock-out times. This is the single most useful predictor of a downstream
// visit-data denial.
func (v Visit) HasVerifiedTimes() bool {
	return v.ActualStart != nil && v.ActualEnd != nil
}

// Claim is a submitted request for payment.
type Claim struct {
	ID           int64  `json:"id"`
	FHIRID       string `json:"fhirId"`
	PatientFHIR  string `json:"-"`
	CoverageFHIR string `json:"-"`
	VisitFHIR    string `json:"-"`
	// PayerFHIR names the payer directly. FHIR claims leave it empty and reach
	// the payer through Coverage; an 835 names the payer but carries no
	// coverage record to route through, so without this the worklist would
	// show "Unknown payer" on every remittance-sourced row.
	PayerFHIR string `json:"-"`
	Status    string `json:"status"`
	Use       string `json:"use,omitempty"`
	// Source records which upstream produced this claim: "fhir" or "835".
	// It matters downstream because the two carry different information --
	// an 835 has no visit record at all, so an unlinked visit on an
	// 835-sourced claim means "not available", not "not verified".
	Source string `json:"source,omitempty"`
	// SubmitterID is the agency's own claim control number (CLP01 on an 835).
	// It is what a biller searches by and what a payer's phone rep asks for.
	SubmitterID   string     `json:"submitterId,omitempty"`
	BilledStart   *time.Time `json:"billedStart,omitempty"`
	BilledEnd     *time.Time `json:"billedEnd,omitempty"`
	TotalAmount   float64    `json:"totalAmount"`
	Currency      string     `json:"currency"`
	CreatedAtFHIR *time.Time `json:"createdAt,omitempty"`
}

// ClaimResponse is the payer's adjudication of a claim.
type ClaimResponse struct {
	ID            int64      `json:"id"`
	FHIRID        string     `json:"fhirId"`
	ClaimFHIR     string     `json:"-"`
	Outcome       string     `json:"outcome"`
	Disposition   string     `json:"disposition,omitempty"`
	PaymentAmount float64    `json:"paymentAmount"`
	Currency      string     `json:"currency"`
	AdjudicatedAt *time.Time `json:"adjudicatedAt,omitempty"`
	Adjustments   []Adjustment
}

// Adjustment is one CARC line on a ClaimResponse.
type Adjustment struct {
	ID       int64   `json:"id"`
	CARCCode string  `json:"carcCode"`
	RARCCode string  `json:"rarcCode,omitempty"`
	Amount   float64 `json:"amount"`
	Reason   string  `json:"reason,omitempty"`
}

// Batch is a set of resources to persist together, whatever produced them.
type Batch struct {
	Patients       []Patient
	Practitioners  []Practitioner
	Payers         []Payer
	Coverages      []Coverage
	Visits         []Visit
	Claims         []Claim
	ClaimResponses []ClaimResponse
}

// Len reports the total number of resources in the batch.
func (b Batch) Len() int {
	return len(b.Patients) + len(b.Practitioners) + len(b.Payers) +
		len(b.Coverages) + len(b.Visits) + len(b.Claims) + len(b.ClaimResponses)
}

// Counts returns per-resource-type counts for reporting.
func (b Batch) Counts() map[string]int {
	return map[string]int{
		"Patient":       len(b.Patients),
		"Practitioner":  len(b.Practitioners),
		"Organization":  len(b.Payers),
		"Coverage":      len(b.Coverages),
		"Visit":         len(b.Visits),
		"Claim":         len(b.Claims),
		"ClaimResponse": len(b.ClaimResponses),
	}
}

// WorklistItem is a denied claim as a biller needs to see it: who, how much,
// why, whose problem it is, and what to do next.
type WorklistItem struct {
	ClaimID         int64      `json:"claimId"`
	ClaimFHIRID     string     `json:"claimFhirId"`
	PatientName     string     `json:"patientName"`
	PatientFHIRID   string     `json:"patientFhirId"`
	PayerName       string     `json:"payerName"`
	ServiceDate     *time.Time `json:"serviceDate,omitempty"`
	BilledAmount    float64    `json:"billedAmount"`
	PaidAmount      float64    `json:"paidAmount"`
	DeniedAmount    float64    `json:"deniedAmount"`
	Currency        string     `json:"currency"`
	Outcome         string     `json:"outcome"`
	Disposition     string     `json:"disposition,omitempty"`
	PrimaryCategory string     `json:"primaryCategory"`
	PrimaryOwner    string     `json:"primaryOwner"`
	Recoverable     bool       `json:"recoverable"`
	VisitVerified   bool       `json:"visitVerified"`
	// VisitLinked reports whether a visit record exists at all. An 835 carries
	// no visit data, so false here means "unknown", not "unverified".
	VisitLinked      bool             `json:"visitLinked"`
	ClaimSource      string           `json:"claimSource,omitempty"`
	SubmitterID      string           `json:"submitterId,omitempty"`
	VisitFHIRID      string           `json:"visitFhirId,omitempty"`
	AdjudicatedAt    *time.Time       `json:"adjudicatedAt,omitempty"`
	Reasons          []WorklistReason `json:"reasons"`
	VisitDurationMin *int             `json:"visitDurationMinutes,omitempty"`
}

// WorklistReason is one denial reason enriched with catalogue metadata.
type WorklistReason struct {
	CARCCode        string  `json:"carcCode"`
	RARCCode        string  `json:"rarcCode,omitempty"`
	Description     string  `json:"description"`
	Category        string  `json:"category"`
	CategoryLabel   string  `json:"categoryLabel"`
	Owner           string  `json:"owner"`
	Recoverable     bool    `json:"recoverable"`
	SuggestedAction string  `json:"suggestedAction"`
	Amount          float64 `json:"amount"`
}

// CategoryStat is one row of the dashboard summary.
type CategoryStat struct {
	Category     string  `json:"category"`
	Label        string  `json:"label"`
	ClaimCount   int     `json:"claimCount"`
	DeniedAmount float64 `json:"deniedAmount"`
	Recoverable  float64 `json:"recoverableAmount"`
}

// Stats is the dashboard payload.
type Stats struct {
	TotalClaims        int            `json:"totalClaims"`
	DeniedClaims       int            `json:"deniedClaims"`
	TotalBilled        float64        `json:"totalBilled"`
	TotalPaid          float64        `json:"totalPaid"`
	TotalDenied        float64        `json:"totalDenied"`
	RecoverableDenied  float64        `json:"recoverableDenied"`
	VisitsMissingTimes int            `json:"visitsMissingVerifiedTimes"`
	ByCategory         []CategoryStat `json:"byCategory"`
	GeneratedAt        time.Time      `json:"generatedAt"`
}

// IngestRun records one ingest attempt for auditability.
type IngestRun struct {
	ID         int64      `json:"id"`
	Source     string     `json:"source"`
	StartedAt  time.Time  `json:"startedAt"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
	Status     string     `json:"status"`
	Fetched    int        `json:"resourcesFetched"`
	Upserted   int        `json:"resourcesUpserted"`
	Error      string     `json:"error,omitempty"`
}

// IngestResult is what the ingest endpoint returns.
type IngestResult struct {
	RunID          int64          `json:"runId"`
	Source         string         `json:"source"`
	StartedAt      time.Time      `json:"startedAt"`
	FinishedAt     time.Time      `json:"finishedAt"`
	DurationMillis int64          `json:"durationMillis"`
	Counts         map[string]int `json:"counts"`
	Fetched        int            `json:"resourcesFetched"`
	Upserted       int            `json:"resourcesUpserted"`
	Skipped        []string       `json:"skipped,omitempty"`
}
