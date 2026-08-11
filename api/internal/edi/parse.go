package edi

import (
	"fmt"
	"io"
	"strings"
)

// MaxSize caps how much of a remittance file will be read. An 835 for a
// mid-size agency is well under a megabyte; anything past this is either a
// mistake or an attempt to exhaust memory, and both deserve the same answer.
const MaxSize = 32 << 20 // 32 MiB

// Parse reads an 835 payload and returns every transaction set in it.
//
// A single physical file can hold more than one ST/SE transaction — payers
// batch them — so this returns a slice. Most files contain exactly one.
func Parse(r io.Reader) ([]Remittance, error) {
	raw, err := io.ReadAll(io.LimitReader(r, MaxSize+1))
	if err != nil {
		return nil, fmt.Errorf("edi: read: %w", err)
	}
	if len(raw) > MaxSize {
		return nil, fmt.Errorf("edi: file exceeds %d bytes", MaxSize)
	}
	return ParseString(string(raw))
}

// ParseString is Parse over an in-memory payload.
func ParseString(raw string) ([]Remittance, error) {
	segs, d, err := Tokenize(raw)
	if err != nil {
		return nil, err
	}

	var out []Remittance
	// Segments before the first ST belong to the interchange envelope and are
	// not part of any transaction set.
	for i := 0; i < len(segs); i++ {
		if segs[i].ID != "ST" {
			continue
		}
		end := len(segs)
		for j := i + 1; j < len(segs); j++ {
			if segs[j].ID == "SE" {
				end = j
				break
			}
			if segs[j].ID == "ST" {
				// Missing SE. Tolerate it rather than discarding the data.
				end = j
				break
			}
		}
		rem, err := parseTransaction(segs[i:end], d)
		if err != nil {
			return nil, err
		}
		out = append(out, rem)
		i = end - 1
	}

	if len(out) == 0 {
		// Some payer portals hand out a bare claim fragment with no envelope.
		// If there is a CLP in there, it is still worth reading.
		if hasSegment(segs, "CLP") {
			rem, err := parseTransaction(segs, d)
			if err != nil {
				return nil, err
			}
			return []Remittance{rem}, nil
		}
		return nil, ErrEmpty
	}
	return out, nil
}

func hasSegment(segs []Segment, id string) bool {
	for _, s := range segs {
		if s.ID == id {
			return true
		}
	}
	return false
}

// parseTransaction walks one ST..SE range.
//
// The 835 is a nested loop structure, but it is expressed as a flat segment
// stream where position determines meaning. The parser therefore tracks which
// loop it is inside: N1 opens a party loop, CLP opens a claim loop, SVC opens a
// service loop, and each new opener closes the previous one at the same level.
func parseTransaction(segs []Segment, d Delimiters) (Remittance, error) {
	var rem Remittance

	var (
		curParty   *Party
		curClaim   *Claim
		curService *Service
	)

	// flush moves the in-progress claim into the remittance.
	flushClaim := func() {
		if curClaim == nil {
			return
		}
		if curService != nil {
			curClaim.Services = append(curClaim.Services, *curService)
			curService = nil
		}
		rem.Claims = append(rem.Claims, *curClaim)
		curClaim = nil
	}
	flushService := func() {
		if curService != nil && curClaim != nil {
			curClaim.Services = append(curClaim.Services, *curService)
		}
		curService = nil
	}

	for _, s := range segs {
		switch s.ID {

		case "ST":
			rem.ControlNumber = s.Element(2)

		case "BPR":
			rem.PaymentAmount = parseAmount(s.Element(2))
			rem.PaymentMethod = s.Element(4)
			// BPR16 is the effective date of the payment.
			rem.PaymentDate = parseDate(s.Element(16))

		case "TRN":
			rem.TraceNumber = s.Element(2)

		case "N1":
			flushClaim()
			curParty = nil
			p := Party{Name: s.Element(2), IDQual: s.Element(3), ID: s.Element(4)}
			switch strings.ToUpper(s.Element(1)) {
			case "PR":
				rem.Payer = p
				curParty = &rem.Payer
			case "PE":
				rem.Payee = p
				curParty = &rem.Payee
			}

		case "REF":
			// A REF inside a party loop carries a secondary identifier; we only
			// take it when the party had none of its own.
			if curClaim == nil && curParty != nil && curParty.ID == "" {
				curParty.ID = s.Element(2)
				curParty.IDQual = s.Element(1)
			}

		case "DTM":
			qual := s.Element(1)
			val := parseDate(s.Element(2))
			if val == nil {
				break
			}
			switch {
			case curService != nil && (qual == "472" || qual == "150" || qual == "151"):
				curService.ServiceDate = val
			case curClaim != nil && qual == "232":
				curClaim.StatementStart = val
			case curClaim != nil && qual == "233":
				curClaim.StatementEnd = val
			case curClaim == nil && qual == "405":
				rem.ProductionDate = val
			}

		case "LX":
			// Opens a new provider summary loop; any claim in flight ends here.
			flushClaim()
			curParty = nil

		case "CLP":
			flushClaim()
			curParty = nil
			c := Claim{
				SubmitterID:           s.Element(1),
				StatusCode:            s.Element(2),
				Charged:               parseAmount(s.Element(3)),
				Paid:                  parseAmount(s.Element(4)),
				PatientResponsibility: parseAmount(s.Element(5)),
				FilingIndicator:       s.Element(6),
				PayerControlNumber:    s.Element(7),
			}
			curClaim = &c

		case "NM1":
			if curClaim == nil {
				break
			}
			switch strings.ToUpper(s.Element(1)) {
			case "QC": // patient
				curClaim.PatientName = PersonName{Last: s.Element(3), First: s.Element(4)}
				if s.Element(8) != "" {
					curClaim.PatientID = s.Element(9)
				}
			case "IL": // subscriber, used when no separate patient loop exists
				if curClaim.PatientName.Empty() {
					curClaim.PatientName = PersonName{Last: s.Element(3), First: s.Element(4)}
				}
				if curClaim.PatientID == "" {
					curClaim.PatientID = s.Element(9)
				}
			case "82": // rendering provider
				curClaim.RenderingName = PersonName{Last: s.Element(3), First: s.Element(4)}
				if strings.EqualFold(s.Element(8), "XX") {
					curClaim.RenderingNPI = s.Element(9)
				}
			}

		case "SVC":
			if curClaim == nil {
				break
			}
			flushService()
			parts := s.Composite(1, d)
			svc := Service{
				Charged:     parseAmount(s.Element(2)),
				Paid:        parseAmount(s.Element(3)),
				RevenueCode: s.Element(4),
				UnitsPaid:   parseAmount(s.Element(5)),
			}
			// SVC01 is qualifier:code:modifier:modifier:modifier:modifier.
			if len(parts) >= 2 {
				svc.ProcedureCode = parts[1]
				for _, m := range parts[2:] {
					if m != "" {
						svc.Modifiers = append(svc.Modifiers, m)
					}
				}
			} else if len(parts) == 1 {
				svc.ProcedureCode = parts[0]
			}
			curService = &svc

		case "CAS":
			adjs := parseCAS(s)
			switch {
			case curService != nil:
				curService.Adjustments = append(curService.Adjustments, adjs...)
			case curClaim != nil:
				curClaim.Adjustments = append(curClaim.Adjustments, adjs...)
			}

		case "MOA":
			// Outpatient adjudication remarks: MOA03 through MOA07 are RARCs.
			if curClaim == nil {
				break
			}
			for n := 3; n <= 7; n++ {
				if v := s.Element(n); v != "" {
					curClaim.RemarkCodes = append(curClaim.RemarkCodes, strings.ToUpper(v))
				}
			}

		case "MIA":
			// Inpatient adjudication: MIA05 and MIA20-23 are RARCs.
			if curClaim == nil {
				break
			}
			for _, n := range []int{5, 20, 21, 22, 23} {
				if v := s.Element(n); v != "" {
					curClaim.RemarkCodes = append(curClaim.RemarkCodes, strings.ToUpper(v))
				}
			}

		case "LQ":
			// Service-line remark codes: LQ*HE*<RARC>.
			if !strings.EqualFold(s.Element(1), "HE") {
				break
			}
			code := strings.ToUpper(s.Element(2))
			if code == "" {
				break
			}
			switch {
			case curService != nil:
				curService.RemarkCodes = append(curService.RemarkCodes, code)
			case curClaim != nil:
				curClaim.RemarkCodes = append(curClaim.RemarkCodes, code)
			}

		case "SE", "GE", "IEA":
			flushClaim()
			curParty = nil
		}
	}

	flushClaim()
	return rem, nil
}

// parseCAS flattens one CAS segment into its adjustment triples.
//
// CAS01 is the group code; elements 2 onward repeat in groups of three
// (reason, amount, quantity) up to six times. Trailing empty triples are
// normal and are skipped.
func parseCAS(s Segment) []Adjustment {
	group := strings.ToUpper(s.Element(1))
	var out []Adjustment
	for n := 2; n+1 <= len(s.Elements)+1 && n <= 17; n += 3 {
		code := strings.ToUpper(strings.TrimSpace(s.Element(n)))
		if code == "" {
			continue
		}
		out = append(out, Adjustment{
			GroupCode:  group,
			ReasonCode: code,
			Amount:     parseAmount(s.Element(n + 1)),
			Quantity:   parseAmount(s.Element(n + 2)),
		})
	}
	return out
}
