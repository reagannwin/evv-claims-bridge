package fhir

import (
	"encoding/json"
	"testing"
	"time"
)

func TestReferenceID(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{"Patient/123", "123"},
		{"Practitioner/abc-def", "abc-def"},
		{"http://hapi.fhir.org/baseR4/Patient/999", "999"},
		{"Patient/123/_history/2", "123"},
		{"http://x/baseR4/Claim/77/_history/5", "77"},
		{"  Patient/42  ", "42"},
		{"bare-id", "bare-id"},
		{"", ""},
	}
	for _, tt := range tests {
		if got := (Reference{Reference: tt.in}).ID(); got != tt.want {
			t.Errorf("Reference{%q}.ID() = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestCodeableConcept(t *testing.T) {
	t.Run("prefers text", func(t *testing.T) {
		c := CodeableConcept{Text: "Personal care", Coding: []Coding{{Code: "T1019", Display: "PCA"}}}
		if got := c.Label(); got != "Personal care" {
			t.Errorf("Label() = %q, want the text", got)
		}
		if got := c.FirstCode(); got != "T1019" {
			t.Errorf("FirstCode() = %q, want T1019", got)
		}
	})
	t.Run("falls back to display then code", func(t *testing.T) {
		c := CodeableConcept{Coding: []Coding{{Code: "T1019", Display: "PCA services"}}}
		if got := c.Label(); got != "PCA services" {
			t.Errorf("Label() = %q, want the display", got)
		}
		c2 := CodeableConcept{Coding: []Coding{{Code: "T1019"}}}
		if got := c2.Label(); got != "T1019" {
			t.Errorf("Label() = %q, want the bare code", got)
		}
	})
	t.Run("skips empty codings", func(t *testing.T) {
		c := CodeableConcept{Coding: []Coding{{}, {Code: "16"}}}
		if got := c.FirstCode(); got != "16" {
			t.Errorf("FirstCode() = %q, want 16", got)
		}
	})
	t.Run("empty concept", func(t *testing.T) {
		var c CodeableConcept
		if c.Label() != "" || c.FirstCode() != "" {
			t.Errorf("empty concept produced %q / %q", c.Label(), c.FirstCode())
		}
	})
}

// FHIR permits date, dateTime, year-month and bare-year in the same field, and
// real servers use all four. Getting this wrong silently drops service dates,
// which then silently breaks the worklist's date column.
func TestParseDateTime(t *testing.T) {
	tests := []struct {
		name      string
		in        string
		wantValid bool
		want      time.Time
	}{
		{"rfc3339 with zone", "2026-03-04T10:30:00-05:00", true, time.Date(2026, 3, 4, 15, 30, 0, 0, time.UTC)},
		{"rfc3339 utc", "2026-03-04T15:30:00Z", true, time.Date(2026, 3, 4, 15, 30, 0, 0, time.UTC)},
		{"rfc3339 nanos", "2026-03-04T15:30:00.123Z", true, time.Date(2026, 3, 4, 15, 30, 0, 123000000, time.UTC)},
		{"local datetime without zone", "2026-03-04T15:30:00", true, time.Date(2026, 3, 4, 15, 30, 0, 0, time.UTC)},
		{"date only", "2026-03-04", true, time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC)},
		{"year and month", "2026-03", true, time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)},
		{"year only", "2026", true, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)},
		{"padded", "  2026-03-04  ", true, time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC)},
		{"garbage", "not-a-date", false, time.Time{}},
		{"empty", "", false, time.Time{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ParseDateTime(tt.in)
			if got.Valid != tt.wantValid {
				t.Fatalf("Valid = %v, want %v", got.Valid, tt.wantValid)
			}
			if tt.wantValid && !got.Time.Equal(tt.want) {
				t.Errorf("Time = %v, want %v", got.Time, tt.want)
			}
			if !tt.wantValid && got.Ptr() != nil {
				t.Error("Ptr() returned non-nil for an invalid DateTime")
			}
		})
	}
}

// A non-string in a date field must not fail the whole resource. Some servers
// emit numbers or objects here; losing one field beats losing the record.
func TestDateTimeUnmarshalToleratesWrongTypes(t *testing.T) {
	for _, in := range []string{`{"d": null}`, `{"d": 12345}`, `{"d": {"x":1}}`, `{"d": "junk"}`} {
		var wrapper struct {
			D DateTime `json:"d"`
		}
		if err := json.Unmarshal([]byte(in), &wrapper); err != nil {
			t.Errorf("Unmarshal(%s) returned %v, want nil", in, err)
		}
		if wrapper.D.Valid {
			t.Errorf("Unmarshal(%s) produced a valid DateTime", in)
		}
	}
}

func TestDateTimeMarshalRoundTrip(t *testing.T) {
	d := ParseDateTime("2026-03-04T15:30:00Z")
	b, err := json.Marshal(d)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if string(b) != `"2026-03-04T15:30:00Z"` {
		t.Errorf("Marshal = %s", b)
	}
	var invalid DateTime
	b, err = json.Marshal(invalid)
	if err != nil {
		t.Fatalf("Marshal invalid: %v", err)
	}
	if string(b) != "null" {
		t.Errorf("Marshal(invalid) = %s, want null", b)
	}
}

func TestBundleNextURL(t *testing.T) {
	b := Bundle{Link: []Link{
		{Relation: "self", URL: "http://x/page1"},
		{Relation: "NEXT", URL: "http://x/page2"},
	}}
	if got := b.NextURL(); got != "http://x/page2" {
		t.Errorf("NextURL() = %q, want page2 (relation match must be case-insensitive)", got)
	}
	if got := (Bundle{Link: []Link{{Relation: "self"}}}).NextURL(); got != "" {
		t.Errorf("NextURL() = %q, want empty on the last page", got)
	}
}

func TestResourceTypeProbe(t *testing.T) {
	if got := ResourceType([]byte(`{"resourceType":"Claim","id":"1"}`)); got != "Claim" {
		t.Errorf("ResourceType = %q, want Claim", got)
	}
	if got := ResourceType([]byte(`not json`)); got != "" {
		t.Errorf("ResourceType on invalid JSON = %q, want empty", got)
	}
}
