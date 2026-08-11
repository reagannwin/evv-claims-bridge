package edi

import (
	"strconv"
	"strings"
	"time"
)

// Remittance is one 835 transaction set: a payment, the payer who made it, the
// payee who received it, and the claims it settles.
type Remittance struct {
	// ControlNumber is ST02, unique within the interchange. It is the closest
	// thing an 835 has to a natural identifier for the file.
	ControlNumber string
	// TraceNumber is TRN02 — the check or EFT number. This is what a biller
	// quotes when calling a payer, so it is worth carrying through.
	TraceNumber    string
	PaymentMethod  string
	PaymentAmount  float64
	PaymentDate    *time.Time
	ProductionDate *time.Time

	Payer Party
	Payee Party

	Claims []Claim
}

// Party is a payer or payee as identified in an N1 loop.
type Party struct {
	Name string
	// ID is the identification code from N104 (an NPI for a payee, a payer ID
	// for a payer). Empty is common and not an error.
	ID     string
	IDQual string
}

// Claim is one CLP loop: the payer's disposition of a single submitted claim.
type Claim struct {
	// SubmitterID is CLP01, the patient control number the agency put on the
	// claim. It is the join key back to the agency's own records.
	SubmitterID string
	// StatusCode is CLP02. See StatusDescription for the mapping.
	StatusCode            string
	Charged               float64
	Paid                  float64
	PatientResponsibility float64
	// FilingIndicator is CLP06 (MC = Medicaid, MB = Medicare Part B, ...).
	FilingIndicator string
	// PayerControlNumber is CLP07, the payer's own claim number. This is the
	// number a payer's phone rep will ask for.
	PayerControlNumber string

	PatientName   PersonName
	PatientID     string
	RenderingName PersonName
	RenderingNPI  string

	StatementStart *time.Time
	StatementEnd   *time.Time

	// Adjustments are claim-level CAS entries.
	Adjustments []Adjustment
	// RemarkCodes are claim-level RARCs from MOA/MIA.
	RemarkCodes []string
	// Services are the SVC lines, each with their own adjustments.
	Services []Service
}

// Service is one SVC line within a claim.
type Service struct {
	ProcedureCode string
	Modifiers     []string
	Charged       float64
	Paid          float64
	RevenueCode   string
	UnitsPaid     float64
	ServiceDate   *time.Time
	Adjustments   []Adjustment
	RemarkCodes   []string
}

// Adjustment is one reason/amount pair from a CAS segment.
//
// A single CAS segment can carry up to six of these. They are flattened here
// because the group code applies to all of them and nothing downstream cares
// which physical segment a reason arrived on.
type Adjustment struct {
	// GroupCode is CAS01: CO, PR, OA, PI or CR. It answers "who eats this"
	// before the reason code answers "why".
	GroupCode string
	// ReasonCode is the CARC.
	ReasonCode string
	Amount     float64
	Quantity   float64
	// RemarkCode is a RARC associated with the same claim or service line. The
	// 835 does not bind RARCs to individual CAS entries, so this is an
	// association, not a strict pairing.
	RemarkCode string
}

// PersonName is a name as it appears in an NM1 segment.
type PersonName struct {
	Last  string
	First string
}

// Display renders "Last, First" with fallbacks.
func (n PersonName) Display() string {
	switch {
	case n.Last != "" && n.First != "":
		return n.Last + ", " + n.First
	case n.Last != "":
		return n.Last
	default:
		return n.First
	}
}

// Empty reports whether no name was present.
func (n PersonName) Empty() bool { return n.Last == "" && n.First == "" }

// TotalAdjusted sums every adjustment on the claim, including its service
// lines. This is the money that did not get paid, whatever the reason.
func (c Claim) TotalAdjusted() float64 {
	var t float64
	for _, a := range c.Adjustments {
		t += a.Amount
	}
	for _, s := range c.Services {
		for _, a := range s.Adjustments {
			t += a.Amount
		}
	}
	return t
}

// AllAdjustments returns claim-level and service-level adjustments together,
// with service-line remark codes carried onto the entries they accompany.
func (c Claim) AllAdjustments() []Adjustment {
	out := make([]Adjustment, 0, len(c.Adjustments))
	claimRemark := first(c.RemarkCodes)
	for _, a := range c.Adjustments {
		if a.RemarkCode == "" {
			a.RemarkCode = claimRemark
		}
		out = append(out, a)
	}
	for _, s := range c.Services {
		lineRemark := first(s.RemarkCodes)
		if lineRemark == "" {
			lineRemark = claimRemark
		}
		for _, a := range s.Adjustments {
			if a.RemarkCode == "" {
				a.RemarkCode = lineRemark
			}
			out = append(out, a)
		}
	}
	return out
}

func first(s []string) string {
	if len(s) == 0 {
		return ""
	}
	return s[0]
}

// Denied reports whether this claim needs a biller's attention: the payer
// either denied it outright or paid less than was charged.
func (c Claim) Denied() bool {
	return c.StatusCode == "4" || c.Paid < c.Charged
}

// StatusDescription renders CLP02 in words. Unknown codes are returned as-is
// rather than guessed at, because a wrong status is worse than an opaque one.
func StatusDescription(code string) string {
	switch code {
	case "1":
		return "Processed as primary"
	case "2":
		return "Processed as secondary"
	case "3":
		return "Processed as tertiary"
	case "4":
		return "Denied"
	case "19":
		return "Processed as primary, forwarded"
	case "20":
		return "Processed as secondary, forwarded"
	case "21":
		return "Processed as tertiary, forwarded"
	case "22":
		return "Reversal of previous payment"
	case "23":
		return "Not our claim, forwarded"
	case "25":
		return "Predetermination pricing only"
	default:
		if code == "" {
			return "Unknown"
		}
		return "Status " + code
	}
}

// Outcome maps CLP02 onto the vocabulary the rest of the system already uses
// for FHIR ClaimResponse.outcome, so a worklist row looks the same whichever
// source it came from.
func Outcome(statusCode string, charged, paid float64) string {
	switch statusCode {
	case "4", "22":
		return "error"
	case "25":
		return "queued"
	}
	switch {
	case paid <= 0 && charged > 0:
		return "error"
	case paid < charged:
		return "partial"
	default:
		return "complete"
	}
}

// FilingIndicatorName expands CLP06. Only the codes an HCBS agency routinely
// sees are named; anything else is returned unchanged.
func FilingIndicatorName(code string) string {
	switch strings.ToUpper(code) {
	case "MC":
		return "Medicaid"
	case "MA":
		return "Medicare Part A"
	case "MB":
		return "Medicare Part B"
	case "HM":
		return "HMO"
	case "CI":
		return "Commercial insurance"
	case "BL":
		return "Blue Cross/Blue Shield"
	case "16":
		return "Health maintenance organization (Medicare risk)"
	case "":
		return ""
	default:
		return code
	}
}

// parseAmount reads an X12 monetary element. X12 writes money as a plain
// decimal string; a leading minus is legal and appears on reversals.
func parseAmount(s string) float64 {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0
	}
	return v
}

// parseDate reads a CCYYMMDD date (DTM format qualifier D8), the only date
// format an 835 uses for the fields this parser reads. An unparseable date is
// treated as absent rather than fatal.
func parseDate(s string) *time.Time {
	s = strings.TrimSpace(s)
	if len(s) != 8 {
		return nil
	}
	t, err := time.Parse("20060102", s)
	if err != nil {
		return nil
	}
	return &t
}
