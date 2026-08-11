package edi

import (
	"os"
	"strings"
	"testing"
)

func load(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(b)
}

func TestSniffDelimitersReadsThemFromISA(t *testing.T) {
	tests := []struct {
		name             string
		file             string
		elem, comp, term byte
	}{
		{"conventional", "sample.835", '*', ':', '~'},
		{"non-standard", "alt-delimiters.835", '|', '>', '\\'},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d := SniffDelimiters(load(t, tc.file))
			if d.Element != tc.elem || d.Component != tc.comp || d.Segment != tc.term {
				t.Fatalf("got element %q component %q segment %q, want %q %q %q",
					d.Element, d.Component, d.Segment, tc.elem, tc.comp, tc.term)
			}
		})
	}
}

// A file with no ISA at all still has to parse: payer portals hand out bare
// transaction fragments, and a biller with a fragment still needs an answer.
func TestSniffDelimitersFallsBackWithoutISA(t *testing.T) {
	d := SniffDelimiters("ST*835*0001~CLP*A*4*100*0~")
	if d != DefaultDelimiters {
		t.Fatalf("got %+v, want the conventional delimiters", d)
	}
}

// The whole point of reading delimiters from the ISA is that a file using
// different ones parses identically. If these two ever diverge, the parser is
// assuming asterisks somewhere.
func TestDelimitersDoNotChangeTheResult(t *testing.T) {
	std, err := ParseString(load(t, "sample.835"))
	if err != nil {
		t.Fatalf("standard: %v", err)
	}
	alt, err := ParseString(load(t, "alt-delimiters.835"))
	if err != nil {
		t.Fatalf("alternate: %v", err)
	}
	if len(std) != len(alt) {
		t.Fatalf("transaction count differs: %d vs %d", len(std), len(alt))
	}
	if len(std[0].Claims) != len(alt[0].Claims) {
		t.Fatalf("claim count differs: %d vs %d", len(std[0].Claims), len(alt[0].Claims))
	}
	for i := range std[0].Claims {
		a, b := std[0].Claims[i], alt[0].Claims[i]
		if a.SubmitterID != b.SubmitterID || a.Charged != b.Charged || a.Paid != b.Paid {
			t.Errorf("claim %d differs: %+v vs %+v", i, a, b)
		}
		if len(a.Services) != len(b.Services) {
			t.Errorf("claim %d service count differs: %d vs %d", i, len(a.Services), len(b.Services))
		}
		// The composite separator differs between the two files, so this is
		// the assertion that actually proves SVC01 was split correctly.
		for j := range a.Services {
			if a.Services[j].ProcedureCode != b.Services[j].ProcedureCode {
				t.Errorf("claim %d service %d procedure differs: %q vs %q",
					i, j, a.Services[j].ProcedureCode, b.Services[j].ProcedureCode)
			}
		}
	}
}

func TestParseHeader(t *testing.T) {
	rems, err := ParseString(load(t, "sample.835"))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(rems) != 1 {
		t.Fatalf("got %d transaction sets, want 1", len(rems))
	}
	r := rems[0]

	if r.ControlNumber != "0001" {
		t.Errorf("control number = %q, want 0001", r.ControlNumber)
	}
	if r.PaymentAmount != 707.55 {
		t.Errorf("payment = %v, want 707.55 (the sum of CLP04)", r.PaymentAmount)
	}
	if r.PaymentMethod != "ACH" {
		t.Errorf("method = %q, want ACH", r.PaymentMethod)
	}
	if r.TraceNumber != "EFT20260301A" {
		t.Errorf("trace = %q, want EFT20260301A", r.TraceNumber)
	}
	if r.PaymentDate == nil || r.PaymentDate.Format("2006-01-02") != "2026-03-01" {
		t.Errorf("payment date = %v, want 2026-03-01", r.PaymentDate)
	}
	if r.Payer.Name != "NORTH STAR HEALTH PLAN" || r.Payer.ID != "NSHP01" {
		t.Errorf("payer = %+v", r.Payer)
	}
	if r.Payee.Name != "LAKESIDE HOME CARE" || r.Payee.ID != "1467890123" {
		t.Errorf("payee = %+v", r.Payee)
	}
}

func TestParseClaims(t *testing.T) {
	rems, err := ParseString(load(t, "sample.835"))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	claims := rems[0].Claims
	if len(claims) != 4 {
		t.Fatalf("got %d claims, want 4", len(claims))
	}

	byID := map[string]Claim{}
	for _, c := range claims {
		byID[c.SubmitterID] = c
	}

	t.Run("denied claim", func(t *testing.T) {
		c := byID["AGY-10001"]
		if c.StatusCode != "4" {
			t.Errorf("status = %q, want 4", c.StatusCode)
		}
		if c.Charged != 480 || c.Paid != 0 {
			t.Errorf("charged/paid = %v/%v, want 480/0", c.Charged, c.Paid)
		}
		if c.PayerControlNumber != "NSHP2026060001" {
			t.Errorf("payer control number = %q", c.PayerControlNumber)
		}
		if got := c.PatientName.Display(); got != "ALVAREZ, MARIA" {
			t.Errorf("patient = %q", got)
		}
		if c.PatientID != "MBR0001" {
			t.Errorf("member id = %q, want MBR0001", c.PatientID)
		}
		if c.RenderingNPI != "1598765432" {
			t.Errorf("rendering NPI = %q", c.RenderingNPI)
		}
		if !c.Denied() {
			t.Error("claim should report as denied")
		}
		if len(c.RemarkCodes) == 0 || c.RemarkCodes[0] != "N286" {
			t.Errorf("remark codes = %v, want N286 first", c.RemarkCodes)
		}
		if c.StatementStart == nil || c.StatementStart.Format("2006-01-02") != "2026-02-04" {
			t.Errorf("statement start = %v", c.StatementStart)
		}
	})

	t.Run("service line composite", func(t *testing.T) {
		c := byID["AGY-10001"]
		if len(c.Services) != 1 {
			t.Fatalf("got %d services, want 1", len(c.Services))
		}
		s := c.Services[0]
		if s.ProcedureCode != "T1019" {
			t.Errorf("procedure = %q, want T1019", s.ProcedureCode)
		}
		if len(s.Modifiers) != 1 || s.Modifiers[0] != "U1" {
			t.Errorf("modifiers = %v, want [U1]", s.Modifiers)
		}
		if s.ServiceDate == nil || s.ServiceDate.Format("2006-01-02") != "2026-02-04" {
			t.Errorf("service date = %v", s.ServiceDate)
		}
		if len(s.RemarkCodes) != 1 || s.RemarkCodes[0] != "N286" {
			t.Errorf("service remark codes = %v", s.RemarkCodes)
		}
	})

	t.Run("paid claim keeps both adjustment groups", func(t *testing.T) {
		c := byID["AGY-10002"]
		if c.Denied() != true {
			// Paid 505 of 600, so there is still money to look at.
			t.Error("a short-paid claim should still surface")
		}
		groups := map[string]float64{}
		for _, a := range c.Adjustments {
			groups[a.GroupCode] += a.Amount
		}
		if groups["CO"] != 70 || groups["PR"] != 25 {
			t.Errorf("claim-level groups = %v, want CO 70 / PR 25", groups)
		}
	})

	t.Run("two service lines", func(t *testing.T) {
		c := byID["AGY-10003"]
		if len(c.Services) != 2 {
			t.Fatalf("got %d services, want 2", len(c.Services))
		}
		if c.Services[0].ProcedureCode != "T1019" || c.Services[1].ProcedureCode != "S5125" {
			t.Errorf("procedures = %q, %q", c.Services[0].ProcedureCode, c.Services[1].ProcedureCode)
		}
		if len(c.RemarkCodes) != 2 {
			t.Errorf("remark codes = %v, want two from MOA", c.RemarkCodes)
		}
	})
}

// One CAS segment can carry up to six reason/amount triples. Reading only the
// first is an easy mistake and silently loses money.
func TestParseCASReadsRepeatingTriples(t *testing.T) {
	rems, err := ParseString(load(t, "sample.835"))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	var target Claim
	for _, c := range rems[0].Claims {
		if c.SubmitterID == "AGY-10004" {
			target = c
		}
	}
	if len(target.Adjustments) != 2 {
		t.Fatalf("got %d adjustments, want 2 from one CAS segment: %+v",
			len(target.Adjustments), target.Adjustments)
	}
	got := map[string]float64{}
	for _, a := range target.Adjustments {
		got[a.ReasonCode] = a.Amount
	}
	if got["45"] != 52.45 || got["97"] != 70.00 {
		t.Errorf("adjustments = %v, want 45=52.45 and 97=70.00", got)
	}
}

func TestParseCASUnit(t *testing.T) {
	tests := []struct {
		name string
		seg  string
		want []Adjustment
	}{
		{
			name: "single triple",
			seg:  "CAS*CO*45*55.00",
			want: []Adjustment{{GroupCode: "CO", ReasonCode: "45", Amount: 55}},
		},
		{
			name: "quantity present",
			seg:  "CAS*PR*1*25.00*2",
			want: []Adjustment{{GroupCode: "PR", ReasonCode: "1", Amount: 25, Quantity: 2}},
		},
		{
			name: "empty trailing triples are skipped",
			seg:  "CAS*CO*45*55.00***",
			want: []Adjustment{{GroupCode: "CO", ReasonCode: "45", Amount: 55}},
		},
		{
			name: "negative amount on a reversal",
			seg:  "CAS*CR*22*-100.00",
			want: []Adjustment{{GroupCode: "CR", ReasonCode: "22", Amount: -100}},
		},
		{
			name: "alphanumeric reason code",
			seg:  "CAS*CO*B7*300.00",
			want: []Adjustment{{GroupCode: "CO", ReasonCode: "B7", Amount: 300}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			segs, _, err := Tokenize(tc.seg + "~")
			if err != nil {
				t.Fatalf("tokenize: %v", err)
			}
			got := parseCAS(segs[0])
			if len(got) != len(tc.want) {
				t.Fatalf("got %d adjustments, want %d: %+v", len(got), len(tc.want), got)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Errorf("adjustment %d = %+v, want %+v", i, got[i], tc.want[i])
				}
			}
		})
	}
}

func TestParseRejectsEmpty(t *testing.T) {
	for _, in := range []string{"", "   ", "\n\n"} {
		if _, err := ParseString(in); err == nil {
			t.Errorf("ParseString(%q) should have failed", in)
		}
	}
}

// A bare fragment with no envelope is still worth reading.
func TestParseBareFragment(t *testing.T) {
	rems, err := ParseString("CLP*AGY-1*4*100.00*0.00*0.00*MC*P1~CAS*CO*29*100.00~")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(rems) != 1 || len(rems[0].Claims) != 1 {
		t.Fatalf("got %+v", rems)
	}
	if rems[0].Claims[0].Adjustments[0].ReasonCode != "29" {
		t.Errorf("adjustments = %+v", rems[0].Claims[0].Adjustments)
	}
}

// Two transaction sets in one physical file is normal; payers batch them.
func TestParseMultipleTransactionSets(t *testing.T) {
	one := "ST*835*0001~CLP*A-1*4*100.00*0.00*0.00*MC*P1~CAS*CO*16*100.00~SE*4*0001~"
	two := "ST*835*0002~CLP*A-2*1*200.00*180.00*0.00*MC*P2~CAS*CO*45*20.00~SE*4*0002~"
	rems, err := ParseString(one + two)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(rems) != 2 {
		t.Fatalf("got %d transaction sets, want 2", len(rems))
	}
	if rems[0].ControlNumber != "0001" || rems[1].ControlNumber != "0002" {
		t.Errorf("control numbers = %q, %q", rems[0].ControlNumber, rems[1].ControlNumber)
	}
	if rems[1].Claims[0].SubmitterID != "A-2" {
		t.Errorf("second set claim = %+v", rems[1].Claims[0])
	}
}

// Segment terminators may or may not be followed by a newline, and files
// arrive both as one long line and as one segment per line.
func TestTokenizeHandlesLineEndings(t *testing.T) {
	body := "ST*835*1~CLP*A*4*10*0*0*MC*P~SE*3*1~"
	variants := map[string]string{
		"one line": body,
		"unix":     strings.ReplaceAll(body, "~", "~\n"),
		"windows":  strings.ReplaceAll(body, "~", "~\r\n"),
		"trailing": body + "\n\n",
		"indented": strings.ReplaceAll(body, "~", "~\n   "),
	}
	for name, in := range variants {
		t.Run(name, func(t *testing.T) {
			segs, _, err := Tokenize(in)
			if err != nil {
				t.Fatalf("tokenize: %v", err)
			}
			if len(segs) != 3 {
				t.Fatalf("got %d segments, want 3: %+v", len(segs), segs)
			}
			if segs[1].ID != "CLP" || segs[1].Element(1) != "A" {
				t.Errorf("second segment = %+v", segs[1])
			}
		})
	}
}

// X12 numbers elements from 1. Matching that avoids transcription bugs when
// reading an implementation guide, so it is worth a test of its own.
func TestSegmentElementIsOneBased(t *testing.T) {
	segs, d, err := Tokenize("SVC*HC:T1019:U1*480.00*0.00**32~")
	if err != nil {
		t.Fatalf("tokenize: %v", err)
	}
	s := segs[0]
	if s.ID != "SVC" {
		t.Fatalf("id = %q", s.ID)
	}
	if got := s.Element(1); got != "HC:T1019:U1" {
		t.Errorf("Element(1) = %q, want the composite", got)
	}
	if got := s.Element(2); got != "480.00" {
		t.Errorf("Element(2) = %q, want 480.00", got)
	}
	if got := s.Element(4); got != "" {
		t.Errorf("Element(4) = %q, want empty", got)
	}
	if got := s.Element(99); got != "" {
		t.Errorf("Element(99) = %q, want empty rather than a panic", got)
	}
	if got := s.Component(1, 2, d); got != "T1019" {
		t.Errorf("Component(1,2) = %q, want T1019", got)
	}
	if got := s.Component(1, 9, d); got != "" {
		t.Errorf("Component(1,9) = %q, want empty", got)
	}
}

func TestOutcomeMapping(t *testing.T) {
	tests := []struct {
		status        string
		charged, paid float64
		want          string
	}{
		{"4", 100, 0, "error"},
		{"22", 100, 100, "error"}, // reversal
		{"25", 100, 0, "queued"},  // predetermination
		{"1", 100, 100, "complete"},
		{"1", 100, 80, "partial"},
		{"1", 100, 0, "error"}, // paid nothing without an explicit denial code
		{"", 0, 0, "complete"},
	}
	for _, tc := range tests {
		if got := Outcome(tc.status, tc.charged, tc.paid); got != tc.want {
			t.Errorf("Outcome(%q, %v, %v) = %q, want %q", tc.status, tc.charged, tc.paid, got, tc.want)
		}
	}
}

func TestStatusDescriptionDoesNotGuess(t *testing.T) {
	if got := StatusDescription("4"); got != "Denied" {
		t.Errorf("got %q", got)
	}
	// An unknown status must not be described as anything in particular.
	if got := StatusDescription("77"); got != "Status 77" {
		t.Errorf("unknown status = %q, want a passthrough", got)
	}
}

func TestParseRejectsOversizeFile(t *testing.T) {
	big := strings.Repeat("x", MaxSize+1)
	if _, err := Parse(strings.NewReader(big)); err == nil {
		t.Fatal("an oversize file should be rejected")
	}
}
