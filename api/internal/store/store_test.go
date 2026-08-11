package store

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/reagannguyen/evv-claims-bridge/api/internal/model"
)

// These tests run against a real PostgreSQL instance rather than a mock,
// because the parts worth testing here *are* the SQL: a generated column, a
// view that defines "denied", an EXISTS filter that must not fan out, and a
// FK-resolution pass. A mocked driver would assert that the strings we wrote
// are the strings we wrote.
//
// Set TEST_DATABASE_URL to run them; they skip otherwise, so `go test ./...`
// stays green on a machine with no database.

func testStore(t *testing.T) *Store {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set; skipping PostgreSQL integration tests")
	}
	ctx := context.Background()
	s, err := Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open test database: %v", err)
	}
	if err := s.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	truncateAll(t, s)
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func truncateAll(t *testing.T, s *Store) {
	t.Helper()
	_, err := s.DB().Exec(`TRUNCATE claim_adjustments, claim_responses, claims, visits,
		coverages, payers, practitioners, patients, ingest_runs RESTART IDENTITY CASCADE`)
	if err != nil {
		t.Fatalf("truncate: %v", err)
	}
}

func ptrTime(s string) *time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	t = t.UTC()
	return &t
}

// seed builds a small but realistic dataset: two patients, one payer, three
// visits (one with no verified times), three claims and their adjudications.
func seed(t *testing.T, s *Store) {
	t.Helper()
	batch := Batch{
		Patients: []model.Patient{
			{FHIRID: "p1", GivenName: "Maria", FamilyName: "Alvarez", MRN: "MRN-1"},
			{FHIRID: "p2", GivenName: "Jordan", FamilyName: "Vega", MRN: "MRN-2"},
		},
		Practitioners: []model.Practitioner{{FHIRID: "pr1", GivenName: "Ada", FamilyName: "Okafor"}},
		Payers: []model.Payer{
			{FHIRID: "org1", Name: "North Star Health Plan"},
			{FHIRID: "org2", Name: "Lakeside MCO"},
		},
		Coverages: []model.Coverage{
			{FHIRID: "cov1", PatientFHIR: "p1", PayerFHIR: "org1", Status: "active"},
			{FHIRID: "cov2", PatientFHIR: "p2", PayerFHIR: "org2", Status: "active"},
		},
		Visits: []model.Visit{
			{FHIRID: "v1", SourceResource: "Encounter", PatientFHIR: "p1", PractitionerFHIR: "pr1",
				Status: "finished", ServiceType: "Personal care", ServiceCode: "T1019",
				ActualStart: ptrTime("2026-03-04T09:00:00Z"), ActualEnd: ptrTime("2026-03-04T11:00:00Z")},
			{FHIRID: "v2", SourceResource: "Appointment", PatientFHIR: "p2",
				Status: "booked", ServiceType: "Homemaker",
				ScheduledStart: ptrTime("2026-03-05T09:00:00Z"), ScheduledEnd: ptrTime("2026-03-05T10:00:00Z")},
			{FHIRID: "v3", SourceResource: "Encounter", PatientFHIR: "p1",
				Status: "finished", ServiceType: "Respite"},
		},
		Claims: []model.Claim{
			{FHIRID: "cl1", PatientFHIR: "p1", CoverageFHIR: "cov1", VisitFHIR: "v1",
				Status: "active", TotalAmount: 500, Currency: "USD",
				BilledStart: ptrTime("2026-03-04T00:00:00Z")},
			{FHIRID: "cl2", PatientFHIR: "p2", CoverageFHIR: "cov2", VisitFHIR: "v2",
				Status: "active", TotalAmount: 200, Currency: "USD",
				BilledStart: ptrTime("2026-03-05T00:00:00Z")},
			{FHIRID: "cl3", PatientFHIR: "p1", CoverageFHIR: "cov1", VisitFHIR: "v3",
				Status: "active", TotalAmount: 100, Currency: "USD",
				BilledStart: ptrTime("2026-03-06T00:00:00Z")},
		},
		ClaimResponses: []model.ClaimResponse{
			// Fully denied, two reasons; the bigger one is the authorization gap.
			{FHIRID: "cr1", ClaimFHIR: "cl1", Outcome: "error", PaymentAmount: 0, Currency: "USD",
				AdjudicatedAt: ptrTime("2026-04-01T00:00:00Z"),
				Adjustments: []model.Adjustment{
					{CARCCode: "16", Amount: 100},  // visit data
					{CARCCode: "197", Amount: 400}, // authorization — larger
				}},
			// Partially paid: a contractual write-off.
			{FHIRID: "cr2", ClaimFHIR: "cl2", Outcome: "partial", PaymentAmount: 150, Currency: "USD",
				AdjudicatedAt: ptrTime("2026-04-02T00:00:00Z"),
				Adjustments:   []model.Adjustment{{CARCCode: "45", Amount: 50}}},
			// Paid in full: must never appear on the worklist.
			{FHIRID: "cr3", ClaimFHIR: "cl3", Outcome: "complete", PaymentAmount: 100, Currency: "USD",
				AdjudicatedAt: ptrTime("2026-04-03T00:00:00Z")},
		},
	}
	if _, err := s.SaveBatch(context.Background(), batch); err != nil {
		t.Fatalf("seed: %v", err)
	}
}

func TestMigrateIsIdempotent(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()

	// The count is read after the first run rather than hardcoded: this test is
	// about re-running migrations being safe, not about how many exist today.
	var want int
	if err := s.DB().QueryRow(`SELECT COUNT(*) FROM schema_migrations`).Scan(&want); err != nil {
		t.Fatal(err)
	}
	if want == 0 {
		t.Fatal("no migrations were recorded on the first run")
	}

	for i := 0; i < 3; i++ {
		if err := s.Migrate(ctx); err != nil {
			t.Fatalf("migrate run %d: %v", i+2, err)
		}
	}

	var got int
	if err := s.DB().QueryRow(`SELECT COUNT(*) FROM schema_migrations`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Errorf("schema_migrations has %d rows after 4 runs, want %d", got, want)
	}
}

// Re-running a migration that replaces a view is the case that actually broke:
// CREATE OR REPLACE VIEW can only append columns, so a change that inserts one
// in the middle fails on the second run against an existing database.
func TestMigrateAppliesCleanlyOverAnExistingSchema(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()

	seed(t, s)
	if err := s.Migrate(ctx); err != nil {
		t.Fatalf("re-migrate over populated schema: %v", err)
	}

	var source, submitter string
	err := s.DB().QueryRow(
		`SELECT claim_source, COALESCE(submitter_id, '') FROM denied_claims LIMIT 1`,
	).Scan(&source, &submitter)
	if err != nil {
		t.Fatalf("the view is missing its provenance columns: %v", err)
	}
	if source == "" {
		t.Error("claim_source should default to fhir, not empty")
	}
}

func TestUpsertIsIdempotentAndUpdates(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()

	b := Batch{Patients: []model.Patient{{FHIRID: "p1", GivenName: "Maria", FamilyName: "Alvarez"}}}
	if _, err := s.SaveBatch(ctx, b); err != nil {
		t.Fatal(err)
	}
	b.Patients[0].FamilyName = "Alvarez-Ruiz"
	if _, err := s.SaveBatch(ctx, b); err != nil {
		t.Fatal(err)
	}

	var count int
	var family string
	if err := s.DB().QueryRow(`SELECT COUNT(*) FROM patients`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Errorf("patients = %d rows after two ingests of the same fhir_id, want 1", count)
	}
	if err := s.DB().QueryRow(`SELECT family_name FROM patients WHERE fhir_id = 'p1'`).Scan(&family); err != nil {
		t.Fatal(err)
	}
	if family != "Alvarez-Ruiz" {
		t.Errorf("family_name = %q, want the updated value", family)
	}
}

// References must resolve regardless of arrival order. A public FHIR server
// will happily return a Claim in one page and its Patient in another, or not
// at all.
func TestReferencesResolveWhenChildArrivesFirst(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()

	// Claim first, with no patient in the batch at all.
	if _, err := s.SaveBatch(ctx, Batch{
		Claims: []model.Claim{{FHIRID: "cl1", PatientFHIR: "p-late", TotalAmount: 100, Currency: "USD"}},
	}); err != nil {
		t.Fatal(err)
	}

	var patientID *int64
	if err := s.DB().QueryRow(`SELECT patient_id FROM claims WHERE fhir_id='cl1'`).Scan(&patientID); err != nil {
		t.Fatal(err)
	}
	if patientID != nil {
		t.Fatalf("patient_id = %v before the patient exists, want NULL", *patientID)
	}

	// The patient turns up in a later ingest.
	if _, err := s.SaveBatch(ctx, Batch{
		Patients: []model.Patient{{FHIRID: "p-late", GivenName: "Late", FamilyName: "Arrival"}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.DB().QueryRow(`SELECT patient_id FROM claims WHERE fhir_id='cl1'`).Scan(&patientID); err != nil {
		t.Fatal(err)
	}
	if patientID == nil {
		t.Fatal("patient_id is still NULL after the patient arrived; resolve_references did not run")
	}
}

// times_verified is a generated column precisely so the ingest path and the
// read path cannot disagree about what a verified visit is.
func TestTimesVerifiedIsDerivedByTheDatabase(t *testing.T) {
	s := testStore(t)
	seed(t, s)

	rows, err := s.DB().Query(`SELECT fhir_id, times_verified FROM visits ORDER BY fhir_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()

	got := map[string]bool{}
	for rows.Next() {
		var id string
		var verified bool
		if err := rows.Scan(&id, &verified); err != nil {
			t.Fatal(err)
		}
		got[id] = verified
	}
	want := map[string]bool{"v1": true, "v2": false, "v3": false}
	for id, w := range want {
		if got[id] != w {
			t.Errorf("visit %s times_verified = %v, want %v", id, got[id], w)
		}
	}
}

func TestVisitDurationIsStored(t *testing.T) {
	s := testStore(t)
	seed(t, s)

	var duration *int
	if err := s.DB().QueryRow(`SELECT duration_minutes FROM visits WHERE fhir_id='v1'`).Scan(&duration); err != nil {
		t.Fatal(err)
	}
	if duration == nil || *duration != 120 {
		t.Errorf("duration_minutes = %v, want 120", duration)
	}
	if err := s.DB().QueryRow(`SELECT duration_minutes FROM visits WHERE fhir_id='v3'`).Scan(&duration); err != nil {
		t.Fatal(err)
	}
	if duration != nil {
		t.Errorf("duration_minutes = %v for a visit with no times at all, want NULL", *duration)
	}
}

// A claim paid in full is not a denial. If the view gets this wrong the whole
// dashboard reads as a catastrophe.
func TestDeniedClaimsViewExcludesFullyPaid(t *testing.T) {
	s := testStore(t)
	seed(t, s)

	rows, err := s.DB().Query(`SELECT claim_fhir_id, denied_amount FROM denied_claims ORDER BY claim_fhir_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()

	got := map[string]float64{}
	for rows.Next() {
		var id string
		var amt float64
		if err := rows.Scan(&id, &amt); err != nil {
			t.Fatal(err)
		}
		got[id] = amt
	}
	if _, ok := got["cl3"]; ok {
		t.Error("cl3 was paid in full but appears in denied_claims")
	}
	if got["cl1"] != 500 {
		t.Errorf("cl1 denied_amount = %v, want 500", got["cl1"])
	}
	if got["cl2"] != 50 {
		t.Errorf("cl2 denied_amount = %v, want 50 (200 billed - 150 paid)", got["cl2"])
	}
}

func TestWorklistOrdersByMoneyAndAvoidsFanOut(t *testing.T) {
	s := testStore(t)
	seed(t, s)

	page, err := s.Worklist(context.Background(), WorklistFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 2 {
		t.Fatalf("Total = %d, want 2 denied claims", page.Total)
	}
	// cl1 carries two reason codes. If the filter joined instead of using
	// EXISTS, it would appear twice.
	if len(page.Items) != 2 {
		t.Fatalf("got %d items, want 2 — a claim with two reasons must appear once", len(page.Items))
	}
	if page.Items[0].ClaimFHIRID != "cl1" {
		t.Errorf("first item = %s, want cl1 (largest denied amount first)", page.Items[0].ClaimFHIRID)
	}
	if page.Items[0].PatientName != "Alvarez, Maria" {
		t.Errorf("PatientName = %q", page.Items[0].PatientName)
	}
	if page.Items[0].PayerName != "North Star Health Plan" {
		t.Errorf("PayerName = %q", page.Items[0].PayerName)
	}
	if len(page.Items[0].Reasons) != 2 {
		t.Fatalf("cl1 has %d reasons, want 2", len(page.Items[0].Reasons))
	}
	// Primary category is the reason carrying the most money, not the first
	// code numerically.
	if page.Items[0].PrimaryCategory != "AUTHORIZATION" {
		t.Errorf("PrimaryCategory = %q, want AUTHORIZATION (the 400 line beats the 100 line)",
			page.Items[0].PrimaryCategory)
	}
	if !page.Items[0].VisitVerified {
		t.Error("cl1's visit had actual times; VisitVerified should be true")
	}
	if page.Items[0].VisitDurationMin == nil || *page.Items[0].VisitDurationMin != 120 {
		t.Errorf("VisitDurationMin = %v, want 120", page.Items[0].VisitDurationMin)
	}
	for _, r := range page.Items[0].Reasons {
		if r.SuggestedAction == "" {
			t.Errorf("reason %s has no suggested action", r.CARCCode)
		}
	}
}

func TestWorklistFilters(t *testing.T) {
	s := testStore(t)
	seed(t, s)
	ctx := context.Background()

	yes, no := true, false
	tests := []struct {
		name   string
		filter WorklistFilter
		want   []string
	}{
		{"by category", WorklistFilter{Category: "AUTHORIZATION"}, []string{"cl1"}},
		{"by category, lowercase input", WorklistFilter{Category: "authorization"}, []string{"cl1"}},
		{"by contractual category", WorklistFilter{Category: "CONTRACTUAL"}, []string{"cl2"}},
		{"by owner", WorklistFilter{Owner: "NONE"}, []string{"cl2"}},
		{"recoverable only", WorklistFilter{Recoverable: &yes}, []string{"cl1"}},
		{"unrecoverable only", WorklistFilter{Recoverable: &no}, []string{"cl2"}},
		{"by payer substring", WorklistFilter{Payer: "lakeside"}, []string{"cl2"}},
		{"by patient name", WorklistFilter{Search: "alvarez"}, []string{"cl1"}},
		{"by claim id", WorklistFilter{Search: "cl2"}, []string{"cl2"}},
		{"by minimum amount", WorklistFilter{MinAmount: 100}, []string{"cl1"}},
		{"no matches", WorklistFilter{Payer: "nonexistent"}, []string{}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			page, err := s.Worklist(ctx, tt.filter)
			if err != nil {
				t.Fatal(err)
			}
			if len(page.Items) != len(tt.want) {
				t.Fatalf("got %d items, want %d: %+v", len(page.Items), len(tt.want), claimIDs(page))
			}
			if page.Total != len(tt.want) {
				t.Errorf("Total = %d, want %d — the count must use the same filter as the page",
					page.Total, len(tt.want))
			}
			for i, want := range tt.want {
				if page.Items[i].ClaimFHIRID != want {
					t.Errorf("item %d = %s, want %s", i, page.Items[i].ClaimFHIRID, want)
				}
			}
		})
	}
}

func TestWorklistPagination(t *testing.T) {
	s := testStore(t)
	seed(t, s)
	ctx := context.Background()

	first, err := s.Worklist(ctx, WorklistFilter{Limit: 1, Offset: 0})
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.Worklist(ctx, WorklistFilter{Limit: 1, Offset: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Items) != 1 || len(second.Items) != 1 {
		t.Fatalf("page sizes = %d / %d, want 1 each", len(first.Items), len(second.Items))
	}
	if first.Items[0].ClaimFHIRID == second.Items[0].ClaimFHIRID {
		t.Error("both pages returned the same claim; ordering is not stable across pages")
	}
	// Total must be the unpaged count, otherwise the UI cannot render pagination.
	if first.Total != 2 {
		t.Errorf("Total = %d on a limit-1 page, want the unpaged 2", first.Total)
	}
}

func TestWorklistClampsAbsurdLimits(t *testing.T) {
	s := testStore(t)
	seed(t, s)
	page, err := s.Worklist(context.Background(), WorklistFilter{Limit: 100000, Offset: -5})
	if err != nil {
		t.Fatal(err)
	}
	if page.Limit != 500 {
		t.Errorf("Limit = %d, want the 500 clamp", page.Limit)
	}
	if page.Offset != 0 {
		t.Errorf("Offset = %d, want 0", page.Offset)
	}
}

func TestWorklistItemByClaimID(t *testing.T) {
	s := testStore(t)
	seed(t, s)
	ctx := context.Background()

	page, err := s.Worklist(ctx, WorklistFilter{})
	if err != nil {
		t.Fatal(err)
	}
	want := page.Items[0]

	got, err := s.WorklistItemByClaimID(ctx, want.ClaimID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ClaimFHIRID != want.ClaimFHIRID || len(got.Reasons) != len(want.Reasons) {
		t.Errorf("drill-down = %+v, want the same item as the list", got)
	}

	if _, err := s.WorklistItemByClaimID(ctx, 999999); !errors.Is(err, ErrNotFound) {
		t.Errorf("err = %v, want ErrNotFound", err)
	}
}

func TestStats(t *testing.T) {
	s := testStore(t)
	seed(t, s)

	st, err := s.Stats(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if st.TotalClaims != 3 {
		t.Errorf("TotalClaims = %d, want 3", st.TotalClaims)
	}
	if st.DeniedClaims != 2 {
		t.Errorf("DeniedClaims = %d, want 2", st.DeniedClaims)
	}
	if st.TotalBilled != 800 {
		t.Errorf("TotalBilled = %v, want 800", st.TotalBilled)
	}
	if st.TotalPaid != 250 {
		t.Errorf("TotalPaid = %v, want 250", st.TotalPaid)
	}
	if st.VisitsMissingTimes != 2 {
		t.Errorf("VisitsMissingVerifiedTimes = %d, want 2", st.VisitsMissingTimes)
	}

	byCat := map[string]model.CategoryStat{}
	for _, c := range st.ByCategory {
		byCat[c.Category] = c
	}
	if got := byCat["AUTHORIZATION"].DeniedAmount; got != 400 {
		t.Errorf("AUTHORIZATION denied = %v, want 400", got)
	}
	if got := byCat["EVV_DATA"].DeniedAmount; got != 100 {
		t.Errorf("EVV_DATA denied = %v, want 100", got)
	}
	// A contractual write-off is denied money that is not recoverable. Counting
	// it as recoverable would overstate what a biller can actually chase.
	if got := byCat["CONTRACTUAL"].Recoverable; got != 0 {
		t.Errorf("CONTRACTUAL recoverable = %v, want 0", got)
	}
	if st.RecoverableDenied != 500 {
		t.Errorf("RecoverableDenied = %v, want 500 (100 + 400)", st.RecoverableDenied)
	}
	for _, c := range st.ByCategory {
		if c.Label == "" {
			t.Errorf("category %s has no label", c.Category)
		}
	}
}

func TestVisitsListingAndFilters(t *testing.T) {
	s := testStore(t)
	seed(t, s)
	ctx := context.Background()

	all, err := s.Visits(ctx, VisitFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if all.Total != 3 {
		t.Fatalf("Total = %d, want 3", all.Total)
	}

	missing, err := s.Visits(ctx, VisitFilter{OnlyMissing: true})
	if err != nil {
		t.Fatal(err)
	}
	if missing.Total != 2 {
		t.Errorf("missing-times visits = %d, want 2", missing.Total)
	}

	booked, err := s.Visits(ctx, VisitFilter{Status: "BOOKED"})
	if err != nil {
		t.Fatal(err)
	}
	if booked.Total != 1 {
		t.Errorf("booked visits = %d, want 1 (status match must be case-insensitive)", booked.Total)
	}

	search, err := s.Visits(ctx, VisitFilter{Search: "respite"})
	if err != nil {
		t.Fatal(err)
	}
	if search.Total != 1 {
		t.Errorf("service-type search = %d, want 1", search.Total)
	}

	for _, v := range all.Items {
		if v.PatientName == "" {
			t.Errorf("visit %s has no patient name; the join did not resolve", v.FHIRID)
		}
	}
}

// Re-ingesting a response that no longer carries a reason code must drop that
// row. Leaving it behind would keep a resolved denial on the worklist forever.
func TestReingestReplacesAdjustments(t *testing.T) {
	s := testStore(t)
	seed(t, s)
	ctx := context.Background()

	if _, err := s.SaveBatch(ctx, Batch{ClaimResponses: []model.ClaimResponse{
		{FHIRID: "cr1", ClaimFHIR: "cl1", Outcome: "partial", PaymentAmount: 400, Currency: "USD",
			Adjustments: []model.Adjustment{{CARCCode: "16", Amount: 100}}},
	}}); err != nil {
		t.Fatal(err)
	}

	var n int
	if err := s.DB().QueryRow(`
		SELECT COUNT(*) FROM claim_adjustments a
		JOIN claim_responses r ON r.id = a.claim_response_id
		WHERE r.fhir_id = 'cr1'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("cr1 has %d adjustments after re-ingest, want 1 — the 197 line should be gone", n)
	}

	page, err := s.Worklist(ctx, WorklistFilter{Search: "cl1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].PrimaryCategory != "EVV_DATA" {
		t.Errorf("PrimaryCategory = %+v, want EVV_DATA after the authorization line was withdrawn", claimIDs(page))
	}
}

// The catalogue lives in Go, and the denormalized columns exist only so SQL can
// filter on them. RefreshDerived is what keeps a catalogue edit from requiring
// a data migration.
func TestRefreshDerivedRepairsStaleDenialMetadata(t *testing.T) {
	s := testStore(t)
	seed(t, s)
	ctx := context.Background()

	if _, err := s.DB().Exec(`UPDATE claim_adjustments
		SET category = 'WRONG', owner = 'WRONG', recoverable = FALSE WHERE carc_code = '197'`); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshDerived(ctx); err != nil {
		t.Fatal(err)
	}

	var category, owner string
	var recoverable bool
	if err := s.DB().QueryRow(`SELECT category, owner, recoverable FROM claim_adjustments
		WHERE carc_code = '197'`).Scan(&category, &owner, &recoverable); err != nil {
		t.Fatal(err)
	}
	if category != "AUTHORIZATION" || owner != "AGENCY" || !recoverable {
		t.Errorf("got %s/%s/%v, want AUTHORIZATION/AGENCY/true", category, owner, recoverable)
	}
}

func TestUnknownCARCCodeSurvivesIngest(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()

	if _, err := s.SaveBatch(ctx, Batch{
		Claims: []model.Claim{{FHIRID: "cl9", TotalAmount: 90, Currency: "USD"}},
		ClaimResponses: []model.ClaimResponse{{
			FHIRID: "cr9", ClaimFHIR: "cl9", Outcome: "error", Currency: "USD",
			Adjustments: []model.Adjustment{{CARCCode: "ZZ99", Amount: 90, Reason: "Payer-specific reason"}},
		}},
	}); err != nil {
		t.Fatalf("an uncatalogued code must not fail ingest: %v", err)
	}

	page, err := s.Worklist(ctx, WorklistFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 {
		t.Fatalf("got %d items, want 1", len(page.Items))
	}
	r := page.Items[0].Reasons[0]
	if r.Category != "OTHER" {
		t.Errorf("Category = %q, want OTHER", r.Category)
	}
	// For an unknown code the payer's own text is more useful than our generic
	// placeholder.
	if r.Description != "Payer-specific reason" {
		t.Errorf("Description = %q, want the payer's reason text", r.Description)
	}
}

func TestIngestRunLifecycle(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()

	id, started, err := s.StartIngestRun(ctx, "https://fake.test/baseR4")
	if err != nil {
		t.Fatal(err)
	}
	if id == 0 || started.IsZero() {
		t.Fatalf("StartIngestRun = %d, %v", id, started)
	}
	if err := s.FinishIngestRun(ctx, id, 10, 9, nil); err != nil {
		t.Fatal(err)
	}

	runs, err := s.RecentIngestRuns(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 {
		t.Fatalf("got %d runs, want 1", len(runs))
	}
	if runs[0].Status != "succeeded" || runs[0].Fetched != 10 || runs[0].Upserted != 9 {
		t.Errorf("run = %+v", runs[0])
	}
	if runs[0].FinishedAt == nil {
		t.Error("FinishedAt is nil on a completed run")
	}
}

func TestFailedIngestRunRecordsBoundedError(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()

	id, _, err := s.StartIngestRun(ctx, "src")
	if err != nil {
		t.Fatal(err)
	}
	// Long, and containing a NUL byte: PostgreSQL text columns reject NULs, so
	// an unsanitized driver error would make recording the failure itself fail.
	long := errors.New(strings.Repeat("upstream returned garbage ", 300) + "\x00tail")
	if err := s.FinishIngestRun(ctx, id, 1, 0, long); err != nil {
		t.Fatal(err)
	}
	runs, err := s.RecentIngestRuns(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if runs[0].Status != "failed" {
		t.Errorf("Status = %q, want failed", runs[0].Status)
	}
	if len(runs[0].Error) > 2000 {
		t.Errorf("stored error is %d chars; it must be truncated", len(runs[0].Error))
	}
	if strings.Contains(runs[0].Error, "\x00") {
		t.Error("a NUL byte survived into the stored error")
	}
}

func TestEmptyBatchIsANoOp(t *testing.T) {
	s := testStore(t)
	n, err := s.SaveBatch(context.Background(), Batch{})
	if err != nil {
		t.Fatalf("SaveBatch(empty) = %v", err)
	}
	if n != 0 {
		t.Errorf("wrote %d rows for an empty batch", n)
	}
}

func TestWorklistOnEmptyDatabaseReturnsEmptySlice(t *testing.T) {
	s := testStore(t)
	page, err := s.Worklist(context.Background(), WorklistFilter{})
	if err != nil {
		t.Fatal(err)
	}
	// Not nil: a nil slice marshals to `null`, which the Angular client would
	// have to special-case.
	if page.Items == nil {
		t.Error("Items is nil; it must be an empty slice so JSON encodes []")
	}
}

func claimIDs(p WorklistPage) []string {
	out := make([]string, 0, len(p.Items))
	for _, i := range p.Items {
		out = append(out, i.ClaimFHIRID)
	}
	return out
}
