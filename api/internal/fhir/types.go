// Package fhir contains a deliberately small subset of FHIR R4: only the
// resources and elements this service reads.
//
// The full R4 specification is enormous and generated Go bindings for it run to
// hundreds of thousands of lines. Hand-writing the ~10 resources we touch keeps
// the code readable, keeps the dependency count at zero, and makes the mapping
// decisions visible in review. The cost is that unmodeled elements are dropped
// silently — which is correct behaviour for an ingest that only cares about
// visits and claims, and is asserted in the transform tests.
package fhir

import (
	"encoding/json"
	"strings"
	"time"
)

// Bundle is a FHIR searchset bundle.
type Bundle struct {
	ResourceType string        `json:"resourceType"`
	Type         string        `json:"type"`
	Total        int           `json:"total"`
	Link         []Link        `json:"link"`
	Entry        []BundleEntry `json:"entry"`
}

// NextURL returns the "next" page link, or "" when the bundle is the last page.
func (b Bundle) NextURL() string {
	for _, l := range b.Link {
		if strings.EqualFold(l.Relation, "next") {
			return l.URL
		}
	}
	return ""
}

// Link is one bundle navigation link.
type Link struct {
	Relation string `json:"relation"`
	URL      string `json:"url"`
}

// BundleEntry wraps a resource. Resource is kept raw so the caller can decide
// which concrete type to unmarshal into based on resourceType.
type BundleEntry struct {
	FullURL  string          `json:"fullUrl"`
	Resource json.RawMessage `json:"resource"`
}

// ResourceType peeks at a raw resource's type discriminator.
func ResourceType(raw json.RawMessage) string {
	var probe struct {
		ResourceType string `json:"resourceType"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		return ""
	}
	return probe.ResourceType
}

// ---- shared elements ----

// Reference is a FHIR reference such as "Patient/123".
type Reference struct {
	Reference string `json:"reference"`
	Display   string `json:"display"`
}

// ID extracts the logical id from "ResourceType/id", tolerating absolute URLs
// and version suffixes ("Patient/123/_history/2").
func (r Reference) ID() string {
	s := strings.TrimSpace(r.Reference)
	if s == "" {
		return ""
	}
	if i := strings.Index(s, "/_history/"); i >= 0 {
		s = s[:i]
	}
	if i := strings.LastIndex(s, "/"); i >= 0 {
		return s[i+1:]
	}
	return s
}

// Coding is one code from one system.
type Coding struct {
	System  string `json:"system"`
	Code    string `json:"code"`
	Display string `json:"display"`
}

// CodeableConcept is a set of codings plus free text.
type CodeableConcept struct {
	Coding []Coding `json:"coding"`
	Text   string   `json:"text"`
}

// FirstCode returns the first non-empty code, or "".
func (c CodeableConcept) FirstCode() string {
	for _, cd := range c.Coding {
		if cd.Code != "" {
			return cd.Code
		}
	}
	return ""
}

// Label returns the best human label available: text, then a coding display,
// then a bare code.
func (c CodeableConcept) Label() string {
	if strings.TrimSpace(c.Text) != "" {
		return c.Text
	}
	for _, cd := range c.Coding {
		if cd.Display != "" {
			return cd.Display
		}
	}
	return c.FirstCode()
}

// Period is a start/end window.
type Period struct {
	Start DateTime `json:"start"`
	End   DateTime `json:"end"`
}

// Identifier is a business identifier such as an MRN or NPI.
type Identifier struct {
	System string          `json:"system"`
	Value  string          `json:"value"`
	Type   CodeableConcept `json:"type"`
}

// HumanName is a FHIR name.
type HumanName struct {
	Use    string   `json:"use"`
	Family string   `json:"family"`
	Given  []string `json:"given"`
	Text   string   `json:"text"`
}

// Money is a currency amount.
type Money struct {
	Value    float64 `json:"value"`
	Currency string  `json:"currency"`
}

// DateTime wraps the several shapes FHIR permits for date and dateTime: a full
// RFC3339 timestamp, a date, a year-month, or a bare year. Unparseable and
// absent values decode to the zero value rather than an error, because one
// malformed timestamp in a page of 50 resources should not fail the page.
type DateTime struct {
	Time  time.Time
	Valid bool
	Raw   string
}

var dateTimeLayouts = []string{
	time.RFC3339Nano,
	time.RFC3339,
	"2006-01-02T15:04:05",
	"2006-01-02",
	"2006-01",
	"2006",
}

// UnmarshalJSON implements json.Unmarshaler.
func (d *DateTime) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		*d = DateTime{}
		return nil
	}
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		// Not a string; treat as absent rather than failing the resource.
		*d = DateTime{}
		return nil
	}
	*d = ParseDateTime(s)
	return nil
}

// MarshalJSON implements json.Marshaler.
func (d DateTime) MarshalJSON() ([]byte, error) {
	if !d.Valid {
		return []byte("null"), nil
	}
	return json.Marshal(d.Time.UTC().Format(time.RFC3339))
}

// ParseDateTime parses a FHIR date/dateTime string.
func ParseDateTime(s string) DateTime {
	s = strings.TrimSpace(s)
	if s == "" {
		return DateTime{}
	}
	for _, layout := range dateTimeLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			return DateTime{Time: t.UTC(), Valid: true, Raw: s}
		}
	}
	return DateTime{Raw: s}
}

// Ptr returns a *time.Time for storage, nil when absent or unparseable.
func (d DateTime) Ptr() *time.Time {
	if !d.Valid {
		return nil
	}
	t := d.Time
	return &t
}

// ---- resources ----

// Patient is a FHIR Patient.
type Patient struct {
	ResourceType string       `json:"resourceType"`
	ID           string       `json:"id"`
	Identifier   []Identifier `json:"identifier"`
	Name         []HumanName  `json:"name"`
	Gender       string       `json:"gender"`
	BirthDate    DateTime     `json:"birthDate"`
}

// Practitioner is a FHIR Practitioner.
type Practitioner struct {
	ResourceType string       `json:"resourceType"`
	ID           string       `json:"id"`
	Identifier   []Identifier `json:"identifier"`
	Name         []HumanName  `json:"name"`
}

// Organization is a FHIR Organization, used here as the payer.
type Organization struct {
	ResourceType string       `json:"resourceType"`
	ID           string       `json:"id"`
	Identifier   []Identifier `json:"identifier"`
	Name         string       `json:"name"`
}

// Encounter is a FHIR Encounter — a delivered visit.
type Encounter struct {
	ResourceType string            `json:"resourceType"`
	ID           string            `json:"id"`
	Status       string            `json:"status"`
	Type         []CodeableConcept `json:"type"`
	ServiceType  CodeableConcept   `json:"serviceType"`
	Subject      Reference         `json:"subject"`
	Period       Period            `json:"period"`
	Participant  []struct {
		Individual Reference         `json:"individual"`
		Type       []CodeableConcept `json:"type"`
		Period     Period            `json:"period"`
	} `json:"participant"`
}

// Appointment is a FHIR Appointment — a scheduled visit.
type Appointment struct {
	ResourceType    string            `json:"resourceType"`
	ID              string            `json:"id"`
	Status          string            `json:"status"`
	ServiceType     []CodeableConcept `json:"serviceType"`
	AppointmentType CodeableConcept   `json:"appointmentType"`
	Start           DateTime          `json:"start"`
	End             DateTime          `json:"end"`
	MinutesDuration int               `json:"minutesDuration"`
	Participant     []struct {
		Actor  Reference         `json:"actor"`
		Status string            `json:"status"`
		Type   []CodeableConcept `json:"type"`
	} `json:"participant"`
}

// Coverage is a FHIR Coverage.
type Coverage struct {
	ResourceType string      `json:"resourceType"`
	ID           string      `json:"id"`
	Status       string      `json:"status"`
	SubscriberID string      `json:"subscriberId"`
	Beneficiary  Reference   `json:"beneficiary"`
	Payor        []Reference `json:"payor"`
	Period       Period      `json:"period"`
}

// Claim is a FHIR Claim.
type Claim struct {
	ResourceType string          `json:"resourceType"`
	ID           string          `json:"id"`
	Status       string          `json:"status"`
	Use          string          `json:"use"`
	Type         CodeableConcept `json:"type"`
	Patient      Reference       `json:"patient"`
	BillablePrd  Period          `json:"billablePeriod"`
	Created      DateTime        `json:"created"`
	Provider     Reference       `json:"provider"`
	Insurance    []struct {
		Sequence int       `json:"sequence"`
		Focal    bool      `json:"focal"`
		Coverage Reference `json:"coverage"`
	} `json:"insurance"`
	Item []struct {
		Sequence         int             `json:"sequence"`
		ProductOrService CodeableConcept `json:"productOrService"`
		Encounter        []Reference     `json:"encounter"`
		Net              Money           `json:"net"`
		Servicedate      DateTime        `json:"servicedDate"`
	} `json:"item"`
	Total Money `json:"total"`
}

// ClaimResponse is a FHIR ClaimResponse.
type ClaimResponse struct {
	ResourceType string    `json:"resourceType"`
	ID           string    `json:"id"`
	Status       string    `json:"status"`
	Outcome      string    `json:"outcome"`
	Disposition  string    `json:"disposition"`
	Created      DateTime  `json:"created"`
	Request      Reference `json:"request"`
	Patient      Reference `json:"patient"`
	Item         []struct {
		ItemSequence int            `json:"itemSequence"`
		Adjudication []Adjudication `json:"adjudication"`
	} `json:"item"`
	Total []struct {
		Category CodeableConcept `json:"category"`
		Amount   Money           `json:"amount"`
	} `json:"total"`
	Payment struct {
		Amount Money    `json:"amount"`
		Date   DateTime `json:"date"`
	} `json:"payment"`
	Error []struct {
		Code CodeableConcept `json:"code"`
	} `json:"error"`
	ProcessNote []struct {
		Text string `json:"text"`
	} `json:"processNote"`
}

// Adjudication is one adjudication line carrying a category and amount.
type Adjudication struct {
	Category CodeableConcept `json:"category"`
	Reason   CodeableConcept `json:"reason"`
	Amount   Money           `json:"amount"`
	Value    float64         `json:"value"`
}
