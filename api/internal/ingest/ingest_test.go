package ingest

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/url"
	"testing"
	"time"

	"github.com/reagannguyen/evv-claims-bridge/api/internal/fhir"
	"github.com/reagannguyen/evv-claims-bridge/api/internal/store"
)

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// fakeFetcher serves canned resources per type without any network.
type fakeFetcher struct {
	byType map[string][]string
	err    error
	calls  []string
	counts []string // the _count parameter seen per call
}

func (f *fakeFetcher) BaseURL() string { return "https://fake.test/baseR4" }

func (f *fakeFetcher) SearchAll(ctx context.Context, rt string, params url.Values, fn func(fhir.BundleEntry) error) error {
	f.calls = append(f.calls, rt)
	f.counts = append(f.counts, params.Get("_count"))
	if f.err != nil {
		return f.err
	}
	for _, raw := range f.byType[rt] {
		if err := fn(fhir.BundleEntry{Resource: json.RawMessage(raw)}); err != nil {
			return err
		}
	}
	return nil
}

// fakeSaver records what it was asked to persist.
type fakeSaver struct {
	batch      store.Batch
	started    int
	finished   int
	finishErr  error
	saveErr    error
	lastRunErr error
	lastCounts [2]int // fetched, upserted
}

func (s *fakeSaver) StartIngestRun(ctx context.Context, source string) (int64, time.Time, error) {
	s.started++
	return 7, time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC), nil
}

func (s *fakeSaver) FinishIngestRun(ctx context.Context, id int64, fetched, upserted int, runErr error) error {
	s.finished++
	s.lastRunErr = runErr
	s.lastCounts = [2]int{fetched, upserted}
	return s.finishErr
}

func (s *fakeSaver) SaveBatch(ctx context.Context, b store.Batch) (int, error) {
	if s.saveErr != nil {
		return 0, s.saveErr
	}
	s.batch = b
	return b.Len(), nil
}

func sampleResources() map[string][]string {
	return map[string][]string{
		"Patient": {
			`{"resourceType":"Patient","id":"p1","name":[{"family":"Alvarez","given":["Maria"]}]}`,
			`{"resourceType":"Patient","id":"p2","name":[{"family":"Vega","given":["Jordan"]}]}`,
		},
		"Practitioner": {`{"resourceType":"Practitioner","id":"pr1","name":[{"family":"Okafor","given":["Ada"]}]}`},
		"Organization": {`{"resourceType":"Organization","id":"org1","name":"State Medicaid MCO"}`},
		"Coverage": {`{"resourceType":"Coverage","id":"cov1","status":"active",
			"beneficiary":{"reference":"Patient/p1"},"payor":[{"reference":"Organization/org1"}]}`},
		"Encounter": {`{"resourceType":"Encounter","id":"e1","status":"finished",
			"subject":{"reference":"Patient/p1"},
			"period":{"start":"2026-03-04T09:00:00Z","end":"2026-03-04T11:00:00Z"}}`},
		"Appointment": {`{"resourceType":"Appointment","id":"a1","status":"booked",
			"start":"2026-03-05T09:00:00Z","end":"2026-03-05T10:00:00Z",
			"participant":[{"actor":{"reference":"Patient/p2"}}]}`},
		"Claim": {`{"resourceType":"Claim","id":"cl1","status":"active",
			"patient":{"reference":"Patient/p1"},
			"insurance":[{"focal":true,"coverage":{"reference":"Coverage/cov1"}}],
			"item":[{"net":{"value":300},"encounter":[{"reference":"Encounter/e1"}]}],
			"total":{"value":300,"currency":"USD"}}`},
		"ClaimResponse": {`{"resourceType":"ClaimResponse","id":"cr1","outcome":"error",
			"request":{"reference":"Claim/cl1"},
			"error":[{"code":{"coding":[{"code":"197"}]}}]}`},
	}
}

func TestRunCollectsEveryResourceTypeInDependencyOrder(t *testing.T) {
	f := &fakeFetcher{byType: sampleResources()}
	s := &fakeSaver{}
	svc := New(f, s, quiet())

	res, err := svc.Run(context.Background(), Request{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	want := SupportedTypes()
	if len(f.calls) != len(want) {
		t.Fatalf("fetched %v, want %v", f.calls, want)
	}
	for i := range want {
		if f.calls[i] != want[i] {
			t.Errorf("call %d = %q, want %q — dependency order matters for FK resolution", i, f.calls[i], want[i])
		}
	}

	if got := len(s.batch.Patients); got != 2 {
		t.Errorf("patients = %d, want 2", got)
	}
	// Encounters and Appointments both become visits.
	if got := len(s.batch.Visits); got != 2 {
		t.Errorf("visits = %d, want 2 (one Encounter + one Appointment)", got)
	}
	if got := len(s.batch.ClaimResponses); got != 1 {
		t.Errorf("claim responses = %d, want 1", got)
	}
	if res.Fetched != 9 {
		t.Errorf("Fetched = %d, want 9", res.Fetched)
	}
	if res.Upserted != 9 {
		t.Errorf("Upserted = %d, want 9", res.Upserted)
	}
	if res.RunID != 7 {
		t.Errorf("RunID = %d", res.RunID)
	}
	if s.started != 1 || s.finished != 1 {
		t.Errorf("run bookkeeping: started=%d finished=%d, want 1/1", s.started, s.finished)
	}
	if s.lastRunErr != nil {
		t.Errorf("FinishIngestRun got err=%v on a successful run", s.lastRunErr)
	}
	if res.Counts["Visit"] != 2 {
		t.Errorf("Counts[Visit] = %d, want 2", res.Counts["Visit"])
	}
}

func TestRunHonoursResourceTypeFilterAndReordersIt(t *testing.T) {
	f := &fakeFetcher{byType: sampleResources()}
	svc := New(f, &fakeSaver{}, quiet())

	// Deliberately out of dependency order.
	if _, err := svc.Run(context.Background(), Request{ResourceTypes: []string{"Claim", "Patient"}}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(f.calls) != 2 || f.calls[0] != "Patient" || f.calls[1] != "Claim" {
		t.Errorf("calls = %v, want [Patient Claim] — the filter must be re-sorted into dependency order", f.calls)
	}
}

func TestRunIgnoresUnsupportedResourceTypes(t *testing.T) {
	f := &fakeFetcher{byType: sampleResources()}
	svc := New(f, &fakeSaver{}, quiet())
	if _, err := svc.Run(context.Background(), Request{ResourceTypes: []string{"Observation", "MedicationRequest"}}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(f.calls) != len(SupportedTypes()) {
		t.Errorf("calls = %v, want the full supported set when the filter matches nothing", f.calls)
	}
}

func TestRunPassesLimitAsCount(t *testing.T) {
	f := &fakeFetcher{byType: sampleResources()}
	svc := New(f, &fakeSaver{}, quiet())
	if _, err := svc.Run(context.Background(), Request{Limit: 5, ResourceTypes: []string{"Patient"}}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if f.counts[0] != "5" {
		t.Errorf("_count = %q, want 5", f.counts[0])
	}
}

func TestRunEnforcesLimitPerResourceType(t *testing.T) {
	f := &fakeFetcher{byType: sampleResources()}
	s := &fakeSaver{}
	svc := New(f, s, quiet())
	if _, err := svc.Run(context.Background(), Request{Limit: 1, ResourceTypes: []string{"Patient"}}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(s.batch.Patients) != 1 {
		t.Errorf("patients = %d, want 1 — the limit must be enforced locally, not just passed upstream",
			len(s.batch.Patients))
	}
}

// A bundle may include resources of a type other than the one searched. The
// resource's own discriminator has to win, or a Practitioner returned inside a
// Patient search gets stored as a patient.
func TestRunTrustsResourceTypeOverSearchType(t *testing.T) {
	f := &fakeFetcher{byType: map[string][]string{
		"Patient": {
			`{"resourceType":"Patient","id":"p1"}`,
			`{"resourceType":"Practitioner","id":"pr-smuggled"}`,
		},
	}}
	s := &fakeSaver{}
	svc := New(f, s, quiet())
	if _, err := svc.Run(context.Background(), Request{ResourceTypes: []string{"Patient"}}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(s.batch.Patients) != 1 {
		t.Errorf("patients = %d, want 1", len(s.batch.Patients))
	}
	if len(s.batch.Practitioners) != 1 || s.batch.Practitioners[0].FHIRID != "pr-smuggled" {
		t.Errorf("practitioners = %#v, want the smuggled resource routed by its own type", s.batch.Practitioners)
	}
}

func TestRunReportsSkippedResources(t *testing.T) {
	f := &fakeFetcher{byType: map[string][]string{
		"Patient": {
			`{"resourceType":"Patient","id":"p1"}`,
			`{"resourceType":"Patient"}`, // no id: cannot be upserted
		},
	}}
	res, err := New(f, &fakeSaver{}, quiet()).Run(context.Background(), Request{ResourceTypes: []string{"Patient"}})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(res.Skipped) != 1 || res.Skipped[0] != "Patient" {
		t.Errorf("Skipped = %v, want [Patient]", res.Skipped)
	}
	if res.Fetched != 2 {
		t.Errorf("Fetched = %d, want 2 — skipped resources are still fetched", res.Fetched)
	}
}

// A fetch failure must be recorded on the run, not silently swallowed. An
// ingest_runs row that says "succeeded" after a partial fetch is how you end up
// trusting incomplete data.
func TestRunRecordsFetchFailure(t *testing.T) {
	boom := errors.New("upstream exploded")
	s := &fakeSaver{}
	svc := New(&fakeFetcher{err: boom}, s, quiet())

	if _, err := svc.Run(context.Background(), Request{}); !errors.Is(err, boom) {
		t.Fatalf("Run err = %v, want the fetch error", err)
	}
	if s.finished != 1 {
		t.Fatal("the run was not finished")
	}
	if !errors.Is(s.lastRunErr, boom) {
		t.Errorf("FinishIngestRun err = %v, want the fetch error recorded", s.lastRunErr)
	}
}

func TestRunRecordsSaveFailure(t *testing.T) {
	boom := errors.New("constraint violation")
	s := &fakeSaver{saveErr: boom}
	svc := New(&fakeFetcher{byType: sampleResources()}, s, quiet())

	if _, err := svc.Run(context.Background(), Request{}); !errors.Is(err, boom) {
		t.Fatalf("Run err = %v, want the save error", err)
	}
	if !errors.Is(s.lastRunErr, boom) {
		t.Errorf("FinishIngestRun err = %v, want the save error recorded", s.lastRunErr)
	}
	if s.lastCounts[1] != 0 {
		t.Errorf("upserted = %d on a failed save, want 0", s.lastCounts[1])
	}
}

// Data is already committed by the time the run is marked finished. Failing the
// whole request because a bookkeeping UPDATE failed would be a worse outcome
// than a run row that says "running" forever.
func TestRunSucceedsEvenIfBookkeepingFails(t *testing.T) {
	s := &fakeSaver{finishErr: errors.New("ingest_runs update failed")}
	res, err := New(&fakeFetcher{byType: sampleResources()}, s, quiet()).Run(context.Background(), Request{})
	if err != nil {
		t.Fatalf("Run = %v, want success despite the bookkeeping failure", err)
	}
	if res.Upserted == 0 {
		t.Error("result reports nothing upserted")
	}
}

func TestSupportedTypesIsACopy(t *testing.T) {
	a := SupportedTypes()
	a[0] = "Tampered"
	if SupportedTypes()[0] == "Tampered" {
		t.Error("SupportedTypes returned a slice aliasing package state")
	}
}
