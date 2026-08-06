// Package denial maps payer adjustment codes to something an agency biller can
// act on.
//
// A ClaimResponse comes back with CARC (Claim Adjustment Reason Code) and RARC
// (Remittance Advice Remark Code) values. On their own they are close to
// useless at the worklist level: "16" tells a biller nothing about whether the
// fix is theirs to make. This package attaches a category, an owner, and a
// concrete next action to each code so the worklist can be sorted by what is
// actually recoverable.
//
// The catalogue below is a working subset of the CMS/X12 CARC list — the codes
// an HCBS agency actually sees — not the full several-hundred-entry set.
// Unknown codes degrade gracefully to CategoryOther rather than erroring.
package denial

import (
	"sort"
	"strings"
)

// Category groups adjustment codes by the kind of work required to resolve them.
type Category string

const (
	// CategoryEVVData covers denials caused by the visit record itself: missing
	// or malformed electronic visit verification data, bad times, no match to an
	// authorized service. These are the ones an EVV platform can prevent.
	CategoryEVVData Category = "EVV_DATA"
	// CategoryAuthorization covers missing or expired prior authorization.
	CategoryAuthorization Category = "AUTHORIZATION"
	// CategoryEligibility covers the member not being covered on the date of service.
	CategoryEligibility Category = "ELIGIBILITY"
	// CategoryDuplicate covers claims the payer believes it already processed.
	CategoryDuplicate Category = "DUPLICATE"
	// CategoryTimelyFiling covers claims submitted past the filing window.
	CategoryTimelyFiling Category = "TIMELY_FILING"
	// CategoryCoding covers procedure/diagnosis/modifier mismatches.
	CategoryCoding Category = "CODING"
	// CategoryPatientResponsibility covers deductible, coinsurance, copay.
	CategoryPatientResponsibility Category = "PATIENT_RESPONSIBILITY"
	// CategoryCoordinationOfBenefits covers another payer being primary.
	CategoryCoordinationOfBenefits Category = "COB"
	// CategoryContractual covers fee-schedule and bundling write-offs.
	CategoryContractual Category = "CONTRACTUAL"
	// CategoryMedicalNecessity covers services the payer deems not necessary.
	CategoryMedicalNecessity Category = "MEDICAL_NECESSITY"
	// CategoryProviderEnrollment covers the rendering provider not being eligible.
	CategoryProviderEnrollment Category = "PROVIDER_ENROLLMENT"
	// CategoryOther is the fallback for codes not in the catalogue.
	CategoryOther Category = "OTHER"
)

// Owner is who has to do something for the denial to clear.
type Owner string

const (
	// OwnerAgency means the agency can fix and resubmit.
	OwnerAgency Owner = "AGENCY"
	// OwnerPayer means the payer must reprocess; the agency appeals.
	OwnerPayer Owner = "PAYER"
	// OwnerMember means the balance moves to the member or a secondary payer.
	OwnerMember Owner = "MEMBER"
	// OwnerNone means no action is available; the amount is written off.
	OwnerNone Owner = "NONE"
)

// Code is one adjustment reason plus the operational metadata around it.
type Code struct {
	Code            string   `json:"code"`
	Description     string   `json:"description"`
	Category        Category `json:"category"`
	Owner           Owner    `json:"owner"`
	Recoverable     bool     `json:"recoverable"`
	SuggestedAction string   `json:"suggestedAction"`
}

// catalogue is keyed by the normalized (upper-cased, trimmed) CARC code.
var catalogue = map[string]Code{
	"1": {
		Code: "1", Description: "Deductible amount",
		Category: CategoryPatientResponsibility, Owner: OwnerMember, Recoverable: true,
		SuggestedAction: "Bill the member or the secondary payer for the deductible portion.",
	},
	"2": {
		Code: "2", Description: "Coinsurance amount",
		Category: CategoryPatientResponsibility, Owner: OwnerMember, Recoverable: true,
		SuggestedAction: "Bill the member or the secondary payer for the coinsurance portion.",
	},
	"3": {
		Code: "3", Description: "Co-payment amount",
		Category: CategoryPatientResponsibility, Owner: OwnerMember, Recoverable: true,
		SuggestedAction: "Bill the member or the secondary payer for the copay portion.",
	},
	"4": {
		Code: "4", Description: "Procedure code inconsistent with the modifier used",
		Category: CategoryCoding, Owner: OwnerAgency, Recoverable: true,
		SuggestedAction: "Check the HCPCS/modifier pairing against the authorization and resubmit as a corrected claim.",
	},
	"11": {
		Code: "11", Description: "Diagnosis inconsistent with the procedure",
		Category: CategoryCoding, Owner: OwnerAgency, Recoverable: true,
		SuggestedAction: "Confirm the diagnosis on the plan of care matches the billed service, then resubmit corrected.",
	},
	"16": {
		Code: "16", Description: "Claim/service lacks information or has submission/billing error(s)",
		Category: CategoryEVVData, Owner: OwnerAgency, Recoverable: true,
		SuggestedAction: "Read the paired RARC for the specific missing element. On HCBS claims this is most often visit verification data — check clock-in/clock-out capture on the underlying visit before resubmitting.",
	},
	"18": {
		Code: "18", Description: "Exact duplicate claim/service",
		Category: CategoryDuplicate, Owner: OwnerAgency, Recoverable: false,
		SuggestedAction: "Confirm the original claim's status before resubmitting. If the original paid, no action; if it was voided, resubmit with a corrected claim frequency code.",
	},
	"22": {
		Code: "22", Description: "This care may be covered by another payer per coordination of benefits",
		Category: CategoryCoordinationOfBenefits, Owner: OwnerAgency, Recoverable: true,
		SuggestedAction: "Verify the member's primary coverage, bill the primary payer first, then resubmit with the primary EOB attached.",
	},
	"26": {
		Code: "26", Description: "Expenses incurred prior to coverage",
		Category: CategoryEligibility, Owner: OwnerAgency, Recoverable: false,
		SuggestedAction: "Confirm the coverage effective date against the date of service. If the visit really predates coverage, write off or bill the member.",
	},
	"27": {
		Code: "27", Description: "Expenses incurred after coverage terminated",
		Category: CategoryEligibility, Owner: OwnerAgency, Recoverable: false,
		SuggestedAction: "Check for a replacement plan effective on the service date; otherwise the balance moves to the member.",
	},
	"29": {
		Code: "29", Description: "The time limit for filing has expired",
		Category: CategoryTimelyFiling, Owner: OwnerAgency, Recoverable: false,
		SuggestedAction: "Appeal only with proof of timely original submission. Root-cause the lag: this is a process failure, not a claim failure.",
	},
	"45": {
		Code: "45", Description: "Charge exceeds fee schedule/maximum allowable",
		Category: CategoryContractual, Owner: OwnerNone, Recoverable: false,
		SuggestedAction: "Contractual write-off. Verify the contracted rate loaded in the billing profile matches the payer agreement.",
	},
	"50": {
		Code: "50", Description: "Not deemed a medical necessity by the payer",
		Category: CategoryMedicalNecessity, Owner: OwnerPayer, Recoverable: true,
		SuggestedAction: "Appeal with the plan of care and assessment documentation supporting the authorized level of service.",
	},
	"96": {
		Code: "96", Description: "Non-covered charge(s)",
		Category: CategoryOther, Owner: OwnerAgency, Recoverable: true,
		SuggestedAction: "Read the paired RARC. Confirm the service code is on the member's waiver program before rebilling.",
	},
	"97": {
		Code: "97", Description: "Benefit for this service is included in the payment for another service already adjudicated",
		Category: CategoryContractual, Owner: OwnerNone, Recoverable: false,
		SuggestedAction: "Bundled service. Confirm no unbundling modifier was required; otherwise write off.",
	},
	"109": {
		Code: "109", Description: "Claim not covered by this payer/contractor",
		Category: CategoryCoordinationOfBenefits, Owner: OwnerAgency, Recoverable: true,
		SuggestedAction: "Route to the correct payer or MCO. Check the member's plan assignment on the date of service.",
	},
	"181": {
		Code: "181", Description: "Procedure code was invalid on the date of service",
		Category: CategoryCoding, Owner: OwnerAgency, Recoverable: true,
		SuggestedAction: "Check the HCPCS code against the fee schedule in effect on the service date and resubmit corrected.",
	},
	"197": {
		Code: "197", Description: "Precertification/authorization/notification absent",
		Category: CategoryAuthorization, Owner: OwnerAgency, Recoverable: true,
		SuggestedAction: "Attach the authorization number and units, or request a retroactive authorization, then resubmit.",
	},
	"198": {
		Code: "198", Description: "Precertification/authorization exceeded",
		Category: CategoryAuthorization, Owner: OwnerAgency, Recoverable: true,
		SuggestedAction: "Compare billed units against remaining authorized units. Request an authorization increase before rebilling the overage.",
	},
	"204": {
		Code: "204", Description: "Service not covered under the patient's current benefit plan",
		Category: CategoryEligibility, Owner: OwnerAgency, Recoverable: false,
		SuggestedAction: "Verify the waiver program and service code combination. If genuinely non-covered, move to member or write off.",
	},
	"B7": {
		Code: "B7", Description: "Provider was not certified/eligible to be paid for this procedure on this date of service",
		Category: CategoryProviderEnrollment, Owner: OwnerAgency, Recoverable: true,
		SuggestedAction: "Check the caregiver's credential and the agency's enrollment effective dates for the service date, then appeal or rebill.",
	},
	"B13": {
		Code: "B13", Description: "Previously paid; payment for this claim/service may have been provided in a previous payment",
		Category: CategoryDuplicate, Owner: OwnerAgency, Recoverable: false,
		SuggestedAction: "Reconcile against the prior remittance before appealing.",
	},
}

// Lookup returns the catalogue entry for a CARC code. Unknown codes return a
// well-formed CategoryOther entry rather than an error, so an unrecognized code
// from a payer never breaks ingest.
func Lookup(code string) Code {
	key := Normalize(code)
	if c, ok := catalogue[key]; ok {
		return c
	}
	return Code{
		Code:            key,
		Description:     "Unmapped adjustment reason code",
		Category:        CategoryOther,
		Owner:           OwnerAgency,
		Recoverable:     true,
		SuggestedAction: "Not in the local catalogue. Look the code up in the payer's companion guide and add it to internal/denial/codes.go.",
	}
}

// Known reports whether the code is in the catalogue.
func Known(code string) bool {
	_, ok := catalogue[Normalize(code)]
	return ok
}

// Normalize canonicalizes a code for lookup: trimmed and upper-cased.
func Normalize(code string) string {
	return strings.ToUpper(strings.TrimSpace(code))
}

// All returns the catalogue sorted by code, numeric codes before alphanumeric.
func All() []Code {
	out := make([]Code, 0, len(catalogue))
	for _, c := range catalogue {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool {
		li, lj := isNumeric(out[i].Code), isNumeric(out[j].Code)
		if li != lj {
			return li
		}
		if li && lj {
			return numeric(out[i].Code) < numeric(out[j].Code)
		}
		return out[i].Code < out[j].Code
	})
	return out
}

// Categories returns every category the catalogue can produce, in a stable
// display order (most agency-actionable first).
func Categories() []Category {
	return []Category{
		CategoryEVVData,
		CategoryAuthorization,
		CategoryEligibility,
		CategoryCoding,
		CategoryProviderEnrollment,
		CategoryCoordinationOfBenefits,
		CategoryDuplicate,
		CategoryTimelyFiling,
		CategoryMedicalNecessity,
		CategoryPatientResponsibility,
		CategoryContractual,
		CategoryOther,
	}
}

// Label renders a category for display.
func (c Category) Label() string {
	switch c {
	case CategoryEVVData:
		return "Visit data"
	case CategoryAuthorization:
		return "Authorization"
	case CategoryEligibility:
		return "Eligibility"
	case CategoryDuplicate:
		return "Duplicate"
	case CategoryTimelyFiling:
		return "Timely filing"
	case CategoryCoding:
		return "Coding"
	case CategoryPatientResponsibility:
		return "Patient responsibility"
	case CategoryCoordinationOfBenefits:
		return "Coordination of benefits"
	case CategoryContractual:
		return "Contractual"
	case CategoryMedicalNecessity:
		return "Medical necessity"
	case CategoryProviderEnrollment:
		return "Provider enrollment"
	default:
		return "Other"
	}
}

func isNumeric(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func numeric(s string) int {
	n := 0
	for _, r := range s {
		n = n*10 + int(r-'0')
	}
	return n
}
