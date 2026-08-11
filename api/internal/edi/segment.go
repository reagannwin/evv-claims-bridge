// Package edi parses X12 005010X221 (835 Health Care Claim Payment/Advice)
// remittance files into the project's domain model.
//
// An 835 is what an agency actually receives from a payer. The FHIR path in
// this repository models the same information in a cleaner shape, but no payer
// sends FHIR ClaimResponses today — they send this. Supporting both is the
// point: the domain model, the denial catalogue and the worklist are shared,
// and only the transform differs.
//
// # What this parser does and does not do
//
// It reads the segments an agency needs to work denials: the payment header,
// payer and payee identification, claim-level payment (CLP), adjustments (CAS),
// service lines (SVC), remark codes (MOA/MIA/LQ) and the dates attached to
// each. It deliberately ignores the interchange envelope beyond its delimiters,
// provider-level adjustments (PLB), and the many optional segments an agency
// never triages against.
//
// It is not a validating parser. A file that violates the implementation guide
// in a way that still yields readable segments will be read, not rejected. That
// is intentional: a biller looking at a denial is better served by partial
// information than by a schema error.
package edi

import (
	"errors"
	"fmt"
	"strings"
)

// Delimiters are the four characters an X12 interchange uses to separate its
// parts. They are not fixed by the standard — they are declared by position
// inside the ISA segment itself, which is why the ISA is the one segment that
// must be read positionally before anything else can be tokenized.
type Delimiters struct {
	Element   byte // ISA character 4
	Component byte // ISA element 16
	Repeat    byte // ISA element 11 (005010; "U" in older versions means unused)
	Segment   byte // the character immediately after ISA element 16
}

// DefaultDelimiters are the conventional choices, used only when a file has no
// ISA header at all (some payer portals hand out a bare ST/SE transaction).
var DefaultDelimiters = Delimiters{Element: '*', Component: ':', Repeat: '^', Segment: '~'}

// ErrEmpty reports a file with no readable segments.
var ErrEmpty = errors.New("edi: no segments found")

// Segment is one X12 segment: an identifier plus its elements.
//
// Elements are stored without the leading identifier, so for CLP*A*1*500~ the
// ID is "CLP" and Elements is ["A", "1", "500"]. X12 documentation numbers
// elements from 1, so Element(1) returns "A" — matching the guide rather than
// Go's indexing avoids a whole class of off-by-one bugs when transcribing an
// implementation guide into code.
type Segment struct {
	ID       string
	Elements []string
	// Line is the 1-based position of the segment in the file, used for error
	// messages that a human can act on.
	Line int
}

// Element returns the n-th element using X12's 1-based numbering, or "" when
// the segment is shorter than n. Trailing empty elements are common and legal,
// so a missing element is not an error.
func (s Segment) Element(n int) string {
	if n < 1 || n > len(s.Elements) {
		return ""
	}
	return strings.TrimSpace(s.Elements[n-1])
}

// Composite splits element n on the component separator. Composite elements
// appear in SVC01 (procedure code plus modifiers) among others.
func (s Segment) Composite(n int, d Delimiters) []string {
	v := s.Element(n)
	if v == "" {
		return nil
	}
	parts := strings.Split(v, string(d.Component))
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return parts
}

// Component returns the c-th component of element n, 1-based, or "".
func (s Segment) Component(n, c int, d Delimiters) string {
	parts := s.Composite(n, d)
	if c < 1 || c > len(parts) {
		return ""
	}
	return parts[c-1]
}

// String renders the segment approximately as it appeared, for error messages.
func (s Segment) String() string {
	return s.ID + "*" + strings.Join(s.Elements, "*")
}

// SniffDelimiters reads the delimiters out of an ISA header.
//
// The ISA is fixed-width by design precisely so that a reader can find the
// delimiters before it knows how to tokenize anything: element separator at
// byte 4, component separator at byte 105, segment terminator at byte 106.
// Files without an ISA fall back to the conventional characters.
func SniffDelimiters(raw string) Delimiters {
	i := strings.Index(raw, "ISA")
	if i < 0 || len(raw) < i+106 {
		return DefaultDelimiters
	}
	d := Delimiters{
		Element:   raw[i+3],
		Component: raw[i+104],
		Segment:   raw[i+105],
		Repeat:    DefaultDelimiters.Repeat,
	}
	// ISA11 is the repetition separator in 005010. In 004010 the same position
	// held a fixed "U", which is not a separator.
	if isa := splitSegments(raw, d); len(isa) > 0 && isa[0].ID == "ISA" {
		if r := isa[0].Element(11); len(r) == 1 && r != "U" {
			d.Repeat = r[0]
		}
	}
	if d.Element == 0 || d.Segment == 0 {
		return DefaultDelimiters
	}
	return d
}

// Tokenize splits a raw 835 payload into segments.
//
// Real files arrive in three shapes: one long line, one segment per line, and
// segment terminators followed by CRLF. All three are handled by treating the
// terminator as authoritative and stripping whitespace around each segment.
func Tokenize(raw string) ([]Segment, Delimiters, error) {
	d := SniffDelimiters(raw)
	segs := splitSegments(raw, d)
	if len(segs) == 0 {
		return nil, d, ErrEmpty
	}
	return segs, d, nil
}

func splitSegments(raw string, d Delimiters) []Segment {
	var out []Segment
	line := 0
	for _, chunk := range strings.Split(raw, string(d.Segment)) {
		// Newlines are formatting, never data: a segment terminator may or may
		// not be followed by one depending on who produced the file.
		chunk = strings.Trim(chunk, " \r\n\t")
		if chunk == "" {
			continue
		}
		line++
		parts := strings.Split(chunk, string(d.Element))
		id := strings.ToUpper(strings.TrimSpace(parts[0]))
		if id == "" {
			continue
		}
		out = append(out, Segment{ID: id, Elements: parts[1:], Line: line})
	}
	return out
}

// ParseError carries the segment position so a support rep can be told which
// line of a file confused the parser.
type ParseError struct {
	Line    int
	Segment string
	Err     error
}

func (e *ParseError) Error() string {
	if e.Segment == "" {
		return fmt.Sprintf("edi: segment %d: %v", e.Line, e.Err)
	}
	return fmt.Sprintf("edi: segment %d (%s): %v", e.Line, e.Segment, e.Err)
}

func (e *ParseError) Unwrap() error { return e.Err }
