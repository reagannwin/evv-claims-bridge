// Command remit reads an X12 835 remittance file and prints what a biller
// needs to know about it: which claims did not pay in full, why, whose problem
// each one is, and what to do next.
//
// It needs no database, no server and no network. That is the point — the
// question "why did this claim not pay" should be answerable from a file and a
// terminal, not from a deployment.
//
//	remit -file march.835
//	remit -file march.835 -all          # include claims that paid in full
//	remit -file march.833 -json         # machine-readable, for piping
//	cat march.835 | remit               # reads stdin when no -file is given
//
// # On real files
//
// A remittance contains protected health information. This tool reads a file
// you already have and writes to your terminal; it opens no connections and
// stores nothing. Whether you are permitted to put a particular file on a
// particular machine is a question for your employer, not for this program.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"text/tabwriter"

	"github.com/reagannguyen/evv-claims-bridge/api/internal/denial"
	"github.com/reagannguyen/evv-claims-bridge/api/internal/edi"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "remit:", err)
		os.Exit(1)
	}
}

func run() error {
	var (
		file    = flag.String("file", "", "path to an 835 file; reads stdin when empty")
		showAll = flag.Bool("all", false, "include claims that paid in full")
		asJSON  = flag.Bool("json", false, "emit JSON instead of a table")
		minAmt  = flag.Float64("min", 0, "only show claims denied at least this much")
	)
	flag.Parse()

	var r io.Reader = os.Stdin
	if *file != "" {
		f, err := os.Open(*file)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		r = f
	}

	rems, err := edi.Parse(r)
	if err != nil {
		return err
	}

	rows := collect(rems, *showAll, *minAmt)

	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(rows)
	}
	printReport(os.Stdout, rems, rows)
	return nil
}

// row is one claim as the report shows it.
type row struct {
	Claim       string   `json:"claim"`
	PayerClaim  string   `json:"payerClaimNumber,omitempty"`
	Patient     string   `json:"patient"`
	Status      string   `json:"status"`
	Charged     float64  `json:"charged"`
	Paid        float64  `json:"paid"`
	Denied      float64  `json:"denied"`
	Recoverable float64  `json:"recoverable"`
	ServiceDate string   `json:"serviceDate,omitempty"`
	Reasons     []reason `json:"reasons"`
}

type reason struct {
	CARC        string  `json:"carc"`
	RARC        string  `json:"rarc,omitempty"`
	Group       string  `json:"group,omitempty"`
	Description string  `json:"description"`
	Category    string  `json:"category"`
	Owner       string  `json:"owner"`
	Recoverable bool    `json:"recoverable"`
	Action      string  `json:"action"`
	Amount      float64 `json:"amount"`
}

func collect(rems []edi.Remittance, showAll bool, minAmt float64) []row {
	var rows []row
	for _, rem := range rems {
		for _, c := range rem.Claims {
			if !showAll && !c.Denied() {
				continue
			}
			denied := c.Charged - c.Paid
			if denied < 0 {
				denied = 0
			}
			if denied < minAmt {
				continue
			}

			r := row{
				Claim:      c.SubmitterID,
				PayerClaim: c.PayerControlNumber,
				Patient:    c.PatientName.Display(),
				Status:     edi.StatusDescription(c.StatusCode),
				Charged:    c.Charged,
				Paid:       c.Paid,
				Denied:     denied,
			}
			if c.StatementStart != nil {
				r.ServiceDate = c.StatementStart.Format("2006-01-02")
			}

			// Claim-level adjustments carry the authoritative amounts; service
			// lines restate them, so only reasons the claim level did not
			// mention contribute additional money.
			atClaimLevel := map[string]bool{}
			for _, a := range c.Adjustments {
				atClaimLevel[denial.Normalize(a.ReasonCode)] = true
			}

			seen := map[string]int{}
			addReason := func(a edi.Adjustment, countAmount bool) {
				code := denial.Normalize(a.ReasonCode)
				if code == "" {
					return
				}
				i, ok := seen[code]
				if !ok {
					cat := denial.Lookup(code)
					i = len(r.Reasons)
					seen[code] = i
					r.Reasons = append(r.Reasons, reason{
						CARC:        code,
						RARC:        denial.Normalize(a.RemarkCode),
						Group:       a.GroupCode,
						Description: cat.Description,
						Category:    cat.Category.Label(),
						Owner:       string(cat.Owner),
						Recoverable: cat.Recoverable,
						Action:      cat.SuggestedAction,
					})
				}
				if r.Reasons[i].RARC == "" {
					r.Reasons[i].RARC = denial.Normalize(a.RemarkCode)
				}
				if countAmount {
					r.Reasons[i].Amount += a.Amount
				}
			}

			claimRemark := ""
			if len(c.RemarkCodes) > 0 {
				claimRemark = c.RemarkCodes[0]
			}
			for _, a := range c.Adjustments {
				if a.RemarkCode == "" {
					a.RemarkCode = claimRemark
				}
				addReason(a, true)
			}
			for _, s := range c.Services {
				lineRemark := claimRemark
				if len(s.RemarkCodes) > 0 {
					lineRemark = s.RemarkCodes[0]
				}
				for _, a := range s.Adjustments {
					if a.RemarkCode == "" {
						a.RemarkCode = lineRemark
					}
					addReason(a, !atClaimLevel[denial.Normalize(a.ReasonCode)])
				}
			}

			for _, rs := range r.Reasons {
				if rs.Recoverable {
					r.Recoverable += rs.Amount
				}
			}
			rows = append(rows, r)
		}
	}

	// Biggest money first: the top of the list should be the most expensive
	// thing somebody can actually fix.
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].Recoverable != rows[j].Recoverable {
			return rows[i].Recoverable > rows[j].Recoverable
		}
		return rows[i].Denied > rows[j].Denied
	})
	return rows
}

func printReport(w io.Writer, rems []edi.Remittance, rows []row) {
	for _, rem := range rems {
		fmt.Fprintf(w, "Remittance %s from %s\n", rem.ControlNumber, orDash(rem.Payer.Name))
		fmt.Fprintf(w, "  paid %s", money(rem.PaymentAmount))
		if rem.PaymentMethod != "" {
			fmt.Fprintf(w, " by %s", rem.PaymentMethod)
		}
		if rem.TraceNumber != "" {
			fmt.Fprintf(w, ", trace %s", rem.TraceNumber)
		}
		if rem.PaymentDate != nil {
			fmt.Fprintf(w, " on %s", rem.PaymentDate.Format("2006-01-02"))
		}
		fmt.Fprintf(w, "\n  %d claims\n\n", len(rem.Claims))
	}

	if len(rows) == 0 {
		fmt.Fprintln(w, "Nothing needs attention: every claim paid in full.")
		return
	}

	var denied, recoverable float64
	for _, r := range rows {
		denied += r.Denied
		recoverable += r.Recoverable
	}
	fmt.Fprintf(w, "%d claims need attention · %s not paid · %s recoverable\n\n",
		len(rows), money(denied), money(recoverable))

	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "CLAIM\tPATIENT\tCHARGED\tPAID\tDENIED\tRECOVERABLE")
	for _, r := range rows {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n",
			r.Claim, truncate(r.Patient, 22), money(r.Charged), money(r.Paid),
			money(r.Denied), money(r.Recoverable))
	}
	_ = tw.Flush()

	for _, r := range rows {
		fmt.Fprintf(w, "\n%s — %s (%s)\n", r.Claim, r.Patient, r.Status)
		if r.PayerClaim != "" {
			fmt.Fprintf(w, "  payer claim %s", r.PayerClaim)
			if r.ServiceDate != "" {
				fmt.Fprintf(w, " · service %s", r.ServiceDate)
			}
			fmt.Fprintln(w)
		}
		for _, rs := range r.Reasons {
			mark := "recoverable"
			if !rs.Recoverable {
				mark = "not recoverable"
			}
			code := rs.CARC
			if rs.RARC != "" {
				code += "/" + rs.RARC
			}
			fmt.Fprintf(w, "  %-10s %s\n", code, rs.Description)
			fmt.Fprintf(w, "  %-10s %s · %s · %s · %s\n", "",
				money(rs.Amount), rs.Category, strings.ToLower(rs.Owner), mark)
			fmt.Fprintf(w, "  %-10s → %s\n", "", rs.Action)
		}
	}
}

func money(v float64) string { return fmt.Sprintf("$%.2f", v) }

func orDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "—"
	}
	return s
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	if n <= 1 {
		return s[:n]
	}
	return s[:n-1] + "…"
}
