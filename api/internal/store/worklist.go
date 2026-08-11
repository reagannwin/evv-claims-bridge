package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/reagannguyen/evv-claims-bridge/api/internal/denial"
	"github.com/reagannguyen/evv-claims-bridge/api/internal/model"
)

// WorklistFilter narrows the denial worklist.
type WorklistFilter struct {
	Category    string
	Owner       string
	Recoverable *bool
	Payer       string
	Search      string
	MinAmount   float64
	Limit       int
	Offset      int
}

// normalize applies defaults and clamps.
func (f *WorklistFilter) normalize() {
	if f.Limit <= 0 {
		f.Limit = 50
	}
	if f.Limit > 500 {
		f.Limit = 500
	}
	if f.Offset < 0 {
		f.Offset = 0
	}
	f.Category = strings.ToUpper(strings.TrimSpace(f.Category))
	f.Owner = strings.ToUpper(strings.TrimSpace(f.Owner))
	f.Payer = strings.TrimSpace(f.Payer)
	f.Search = strings.TrimSpace(f.Search)
}

// WorklistPage is a page of denial worklist items plus the unpaged total.
type WorklistPage struct {
	Items  []model.WorklistItem `json:"items"`
	Total  int                  `json:"total"`
	Limit  int                  `json:"limit"`
	Offset int                  `json:"offset"`
}

// Worklist returns denied claims, most money first.
//
// The category/owner/recoverable filters are applied with EXISTS against
// claim_adjustments rather than a join, so a claim with three reason codes
// appears once, not three times — the classic fan-out bug in this shape of
// query.
func (s *Store) Worklist(ctx context.Context, f WorklistFilter) (WorklistPage, error) {
	f.normalize()

	var where []string
	var args []any
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}

	if f.Category != "" {
		where = append(where, `EXISTS (SELECT 1 FROM claim_adjustments a
			WHERE a.claim_response_id = d.claim_response_id AND a.category = `+arg(f.Category)+`)`)
	}
	if f.Owner != "" {
		where = append(where, `EXISTS (SELECT 1 FROM claim_adjustments a
			WHERE a.claim_response_id = d.claim_response_id AND a.owner = `+arg(f.Owner)+`)`)
	}
	if f.Recoverable != nil {
		where = append(where, `EXISTS (SELECT 1 FROM claim_adjustments a
			WHERE a.claim_response_id = d.claim_response_id AND a.recoverable = `+arg(*f.Recoverable)+`)`)
	}
	if f.Payer != "" {
		where = append(where, `pay.name ILIKE `+arg("%"+f.Payer+"%"))
	}
	if f.Search != "" {
		p := arg("%" + f.Search + "%")
		where = append(where, `(p.family_name ILIKE `+p+` OR p.given_name ILIKE `+p+
			` OR d.claim_fhir_id ILIKE `+p+` OR d.submitter_id ILIKE `+p+`)`)
	}
	if f.MinAmount > 0 {
		where = append(where, `d.denied_amount >= `+arg(f.MinAmount))
	}

	clause := ""
	if len(where) > 0 {
		clause = "WHERE " + strings.Join(where, " AND ")
	}

	base := `
		FROM denied_claims d
		LEFT JOIN patients  p   ON p.id   = d.patient_id
		LEFT JOIN coverages cov ON cov.id = d.coverage_id
		LEFT JOIN payers    pay ON pay.id = COALESCE(d.claim_payer_id, cov.payer_id)
		LEFT JOIN visits    v   ON v.id   = d.visit_id
		` + clause

	var total int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) `+base, args...).Scan(&total); err != nil {
		return WorklistPage{}, fmt.Errorf("store: worklist count: %w", err)
	}

	limitArg, offsetArg := arg(f.Limit), arg(f.Offset)
	query := `
		SELECT d.claim_id, d.claim_fhir_id,
		       COALESCE(p.given_name, ''), COALESCE(p.family_name, ''), COALESCE(p.fhir_id, ''),
		       COALESCE(pay.name, 'Unknown payer'),
		       d.billed_start, d.total_amount, d.payment_amount, d.denied_amount, d.currency,
		       d.outcome, d.disposition, d.adjudicated_at,
		       COALESCE(v.fhir_id, ''), COALESCE(v.times_verified, FALSE), v.duration_minutes,
		       (d.visit_id IS NOT NULL), COALESCE(d.claim_source, 'fhir'), COALESCE(d.submitter_id, ''),
		       d.claim_response_id
		` + base + `
		ORDER BY d.denied_amount DESC, d.claim_id DESC
		LIMIT ` + limitArg + ` OFFSET ` + offsetArg

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return WorklistPage{}, fmt.Errorf("store: worklist select: %w", err)
	}
	defer func() { _ = rows.Close() }()

	items := []model.WorklistItem{}
	responseIDs := []int64{}
	byResponse := map[int64]int{}

	for rows.Next() {
		var (
			it          model.WorklistItem
			given, fam  string
			billedStart sql.NullTime
			adjudicated sql.NullTime
			duration    sql.NullInt64
			responseID  int64
		)
		if err := rows.Scan(&it.ClaimID, &it.ClaimFHIRID, &given, &fam, &it.PatientFHIRID,
			&it.PayerName, &billedStart, &it.BilledAmount, &it.PaidAmount, &it.DeniedAmount,
			&it.Currency, &it.Outcome, &it.Disposition, &adjudicated,
			&it.VisitFHIRID, &it.VisitVerified, &duration,
			&it.VisitLinked, &it.ClaimSource, &it.SubmitterID, &responseID); err != nil {
			return WorklistPage{}, fmt.Errorf("store: worklist scan: %w", err)
		}
		it.PatientName = model.Patient{GivenName: given, FamilyName: fam, FHIRID: it.PatientFHIRID}.DisplayName()
		if billedStart.Valid {
			t := billedStart.Time
			it.ServiceDate = &t
		}
		if adjudicated.Valid {
			t := adjudicated.Time
			it.AdjudicatedAt = &t
		}
		if duration.Valid {
			d := int(duration.Int64)
			it.VisitDurationMin = &d
		}
		it.Reasons = []model.WorklistReason{}
		byResponse[responseID] = len(items)
		responseIDs = append(responseIDs, responseID)
		items = append(items, it)
	}
	if err := rows.Err(); err != nil {
		return WorklistPage{}, fmt.Errorf("store: worklist iterate: %w", err)
	}

	if err := s.attachReasons(ctx, responseIDs, byResponse, items); err != nil {
		return WorklistPage{}, err
	}

	return WorklistPage{Items: items, Total: total, Limit: f.Limit, Offset: f.Offset}, nil
}

// attachReasons loads every adjustment for the page in one query — the whole
// point of collecting response ids first is to avoid N+1.
func (s *Store) attachReasons(ctx context.Context, ids []int64, index map[int64]int, items []model.WorklistItem) error {
	if len(ids) == 0 {
		return nil
	}
	placeholders := make([]string, len(ids))
	args := make([]any, len(ids))
	for i, id := range ids {
		placeholders[i] = fmt.Sprintf("$%d", i+1)
		args[i] = id
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT claim_response_id, carc_code, rarc_code, amount, reason
		FROM claim_adjustments
		WHERE claim_response_id IN (`+strings.Join(placeholders, ",")+`)
		ORDER BY amount DESC, carc_code`, args...)
	if err != nil {
		return fmt.Errorf("store: worklist reasons: %w", err)
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var (
			responseID int64
			carc, rarc string
			amount     float64
			reason     string
		)
		if err := rows.Scan(&responseID, &carc, &rarc, &amount, &reason); err != nil {
			return fmt.Errorf("store: scan reason: %w", err)
		}
		idx, ok := index[responseID]
		if !ok {
			continue
		}
		meta := denial.Lookup(carc)
		desc := meta.Description
		if strings.TrimSpace(reason) != "" && !denial.Known(carc) {
			desc = reason
		}
		items[idx].Reasons = append(items[idx].Reasons, model.WorklistReason{
			CARCCode:        carc,
			RARCCode:        rarc,
			Description:     desc,
			Category:        string(meta.Category),
			CategoryLabel:   meta.Category.Label(),
			Owner:           string(meta.Owner),
			Recoverable:     meta.Recoverable,
			SuggestedAction: meta.SuggestedAction,
			Amount:          amount,
		})
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("store: iterate reasons: %w", err)
	}

	// Primary category is the reason carrying the most money — that is what a
	// biller should triage on, not whichever code happens to sort first.
	for i := range items {
		if len(items[i].Reasons) == 0 {
			items[i].PrimaryCategory = string(denial.CategoryOther)
			items[i].PrimaryOwner = string(denial.OwnerAgency)
			continue
		}
		top := items[i].Reasons[0]
		items[i].PrimaryCategory = top.Category
		items[i].PrimaryOwner = top.Owner
		for _, r := range items[i].Reasons {
			if r.Recoverable {
				items[i].Recoverable = true
				break
			}
		}
	}
	return nil
}

// WorklistItemByClaimID returns a single worklist item for the drill-down view.
func (s *Store) WorklistItemByClaimID(ctx context.Context, claimID int64) (model.WorklistItem, error) {
	page, err := s.Worklist(ctx, WorklistFilter{Limit: 500})
	if err != nil {
		return model.WorklistItem{}, err
	}
	for _, it := range page.Items {
		if it.ClaimID == claimID {
			return it, nil
		}
	}
	return model.WorklistItem{}, ErrNotFound
}

// Stats builds the dashboard summary.
func (s *Store) Stats(ctx context.Context) (model.Stats, error) {
	var st model.Stats
	st.GeneratedAt = time.Now().UTC()

	err := s.db.QueryRowContext(ctx, `
		SELECT (SELECT COUNT(*) FROM claims),
		       (SELECT COUNT(*) FROM denied_claims),
		       (SELECT COALESCE(SUM(total_amount), 0) FROM claims),
		       (SELECT COALESCE(SUM(payment_amount), 0) FROM claim_responses),
		       (SELECT COALESCE(SUM(denied_amount), 0) FROM denied_claims),
		       (SELECT COUNT(*) FROM visits WHERE NOT times_verified)`,
	).Scan(&st.TotalClaims, &st.DeniedClaims, &st.TotalBilled, &st.TotalPaid,
		&st.TotalDenied, &st.VisitsMissingTimes)
	if err != nil {
		return model.Stats{}, fmt.Errorf("store: stats totals: %w", err)
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT a.category,
		       COUNT(DISTINCT d.claim_id)                                    AS claim_count,
		       COALESCE(SUM(a.amount), 0)                                    AS denied_amount,
		       COALESCE(SUM(a.amount) FILTER (WHERE a.recoverable), 0)       AS recoverable_amount
		FROM claim_adjustments a
		JOIN denied_claims d ON d.claim_response_id = a.claim_response_id
		GROUP BY a.category
		ORDER BY denied_amount DESC`)
	if err != nil {
		return model.Stats{}, fmt.Errorf("store: stats by category: %w", err)
	}
	defer func() { _ = rows.Close() }()

	st.ByCategory = []model.CategoryStat{}
	for rows.Next() {
		var cs model.CategoryStat
		if err := rows.Scan(&cs.Category, &cs.ClaimCount, &cs.DeniedAmount, &cs.Recoverable); err != nil {
			return model.Stats{}, fmt.Errorf("store: scan category stat: %w", err)
		}
		cs.Label = denial.Category(cs.Category).Label()
		st.RecoverableDenied += cs.Recoverable
		st.ByCategory = append(st.ByCategory, cs)
	}
	if err := rows.Err(); err != nil {
		return model.Stats{}, fmt.Errorf("store: iterate category stats: %w", err)
	}
	return st, nil
}

// VisitFilter narrows a visit listing.
type VisitFilter struct {
	Status      string
	OnlyMissing bool
	Search      string
	Limit       int
	Offset      int
}

// VisitRow is a visit joined to its patient for display.
type VisitRow struct {
	model.Visit
	PatientName      string `json:"patientName"`
	PractitionerName string `json:"practitionerName"`
	TimesVerified    bool   `json:"timesVerified"`
	DurationMinutes  *int   `json:"durationMinutes,omitempty"`
}

// VisitPage is a page of visits.
type VisitPage struct {
	Items  []VisitRow `json:"items"`
	Total  int        `json:"total"`
	Limit  int        `json:"limit"`
	Offset int        `json:"offset"`
}

// Visits lists visits, most recent first.
func (s *Store) Visits(ctx context.Context, f VisitFilter) (VisitPage, error) {
	if f.Limit <= 0 {
		f.Limit = 50
	}
	if f.Limit > 500 {
		f.Limit = 500
	}
	if f.Offset < 0 {
		f.Offset = 0
	}

	var where []string
	var args []any
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	if st := strings.TrimSpace(f.Status); st != "" {
		where = append(where, `v.status = `+arg(strings.ToLower(st)))
	}
	if f.OnlyMissing {
		where = append(where, `NOT v.times_verified`)
	}
	if q := strings.TrimSpace(f.Search); q != "" {
		p := arg("%" + q + "%")
		where = append(where, `(p.family_name ILIKE `+p+` OR p.given_name ILIKE `+p+
			` OR v.service_type ILIKE `+p+` OR v.fhir_id ILIKE `+p+`)`)
	}
	clause := ""
	if len(where) > 0 {
		clause = "WHERE " + strings.Join(where, " AND ")
	}
	base := `
		FROM visits v
		LEFT JOIN patients p      ON p.id  = v.patient_id
		LEFT JOIN practitioners pr ON pr.id = v.practitioner_id
		` + clause

	var total int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) `+base, args...).Scan(&total); err != nil {
		return VisitPage{}, fmt.Errorf("store: visits count: %w", err)
	}

	limitArg, offsetArg := arg(f.Limit), arg(f.Offset)
	rows, err := s.db.QueryContext(ctx, `
		SELECT v.id, v.fhir_id, v.source_resource, v.status, v.service_type, v.service_code,
		       v.scheduled_start, v.scheduled_end, v.actual_start, v.actual_end,
		       v.duration_minutes, v.times_verified,
		       COALESCE(p.given_name, ''), COALESCE(p.family_name, ''), COALESCE(p.fhir_id, ''),
		       COALESCE(pr.given_name, ''), COALESCE(pr.family_name, '')
		`+base+`
		ORDER BY COALESCE(v.actual_start, v.scheduled_start) DESC NULLS LAST, v.id DESC
		LIMIT `+limitArg+` OFFSET `+offsetArg, args...)
	if err != nil {
		return VisitPage{}, fmt.Errorf("store: visits select: %w", err)
	}
	defer func() { _ = rows.Close() }()

	items := []VisitRow{}
	for rows.Next() {
		var (
			r                    VisitRow
			schedStart, schedEnd sql.NullTime
			actStart, actEnd     sql.NullTime
			duration             sql.NullInt64
			pg, pf, pid, rg, rf  string
		)
		if err := rows.Scan(&r.ID, &r.FHIRID, &r.SourceResource, &r.Status, &r.ServiceType,
			&r.ServiceCode, &schedStart, &schedEnd, &actStart, &actEnd, &duration,
			&r.TimesVerified, &pg, &pf, &pid, &rg, &rf); err != nil {
			return VisitPage{}, fmt.Errorf("store: scan visit: %w", err)
		}
		r.ScheduledStart = nullTime(schedStart)
		r.ScheduledEnd = nullTime(schedEnd)
		r.ActualStart = nullTime(actStart)
		r.ActualEnd = nullTime(actEnd)
		if duration.Valid {
			d := int(duration.Int64)
			r.DurationMinutes = &d
		}
		r.PatientName = model.Patient{GivenName: pg, FamilyName: pf, FHIRID: pid}.DisplayName()
		r.PractitionerName = strings.TrimSpace(strings.TrimSpace(rf) + ", " + strings.TrimSpace(rg))
		if r.PractitionerName == "," || r.PractitionerName == "" {
			r.PractitionerName = ""
		}
		items = append(items, r)
	}
	if err := rows.Err(); err != nil {
		return VisitPage{}, fmt.Errorf("store: iterate visits: %w", err)
	}
	return VisitPage{Items: items, Total: total, Limit: f.Limit, Offset: f.Offset}, nil
}

func nullTime(t sql.NullTime) *time.Time {
	if !t.Valid {
		return nil
	}
	v := t.Time
	return &v
}
