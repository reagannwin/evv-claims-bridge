// Package ingest pulls FHIR resources, transforms them, and persists them.
package ingest

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/url"
	"sort"
	"strconv"
	"time"

	"github.com/reagannguyen/evv-claims-bridge/api/internal/fhir"
	"github.com/reagannguyen/evv-claims-bridge/api/internal/model"
	"github.com/reagannguyen/evv-claims-bridge/api/internal/store"
)

// Fetcher is the slice of the FHIR client ingest depends on. Narrowing it to an
// interface is what lets the ingest tests run against a fixture server without
// any network or Docker.
type Fetcher interface {
	SearchAll(ctx context.Context, resourceType string, params url.Values, fn func(fhir.BundleEntry) error) error
	BaseURL() string
}

// Saver is the slice of the store ingest depends on.
type Saver interface {
	StartIngestRun(ctx context.Context, source string) (int64, time.Time, error)
	FinishIngestRun(ctx context.Context, id int64, fetched, upserted int, runErr error) error
	SaveBatch(ctx context.Context, b store.Batch) (int, error)
}

// Service runs ingests.
type Service struct {
	fetcher Fetcher
	saver   Saver
	log     *slog.Logger
}

// New builds an ingest service.
func New(f Fetcher, s Saver, log *slog.Logger) *Service {
	if log == nil {
		log = slog.Default()
	}
	return &Service{fetcher: f, saver: s, log: log}
}

// Request parameterizes an ingest run.
type Request struct {
	// Limit caps resources fetched per resource type. Zero means the client's
	// own page/page-count defaults apply.
	Limit int `json:"limit"`
	// ResourceTypes restricts the run. Empty means all supported types.
	ResourceTypes []string `json:"resourceTypes"`
}

// supported lists resource types in dependency order. Order is a best-effort
// optimization only: the store resolves references independently of arrival
// order, so a partial or reordered run still produces correct links.
var supported = []string{
	"Patient",
	"Practitioner",
	"Organization",
	"Coverage",
	"Encounter",
	"Appointment",
	"Claim",
	"ClaimResponse",
}

// Run executes an ingest and records it in ingest_runs.
func (s *Service) Run(ctx context.Context, req Request) (model.IngestResult, error) {
	types := normalizeTypes(req.ResourceTypes)

	runID, startedAt, err := s.saver.StartIngestRun(ctx, s.fetcher.BaseURL())
	if err != nil {
		return model.IngestResult{}, err
	}

	batch, fetched, skipped, err := s.collect(ctx, types, req.Limit)
	if err != nil {
		_ = s.saver.FinishIngestRun(ctx, runID, fetched, 0, err)
		return model.IngestResult{}, err
	}

	upserted, err := s.saver.SaveBatch(ctx, batch)
	if err != nil {
		_ = s.saver.FinishIngestRun(ctx, runID, fetched, 0, err)
		return model.IngestResult{}, err
	}

	if err := s.saver.FinishIngestRun(ctx, runID, fetched, upserted, nil); err != nil {
		// The data is committed; failing the request over a bookkeeping write
		// would be worse than logging it.
		s.log.Error("ingest: failed to record run completion", "runId", runID, "err", err)
	}

	finished := time.Now().UTC()
	return model.IngestResult{
		RunID:          runID,
		Source:         s.fetcher.BaseURL(),
		StartedAt:      startedAt.UTC(),
		FinishedAt:     finished,
		DurationMillis: finished.Sub(startedAt).Milliseconds(),
		Counts:         batch.Counts(),
		Fetched:        fetched,
		Upserted:       upserted,
		Skipped:        skipped,
	}, nil
}

// collect fetches and transforms, returning the batch, the number of resources
// seen, and a list of resources skipped because they could not be transformed.
func (s *Service) collect(ctx context.Context, types []string, limit int) (store.Batch, int, []string, error) {
	var (
		batch   store.Batch
		fetched int
		skipped []string
	)

	for _, rt := range types {
		params := url.Values{}
		if limit > 0 {
			params.Set("_count", strconv.Itoa(limit))
		}

		seen := 0
		err := s.fetcher.SearchAll(ctx, rt, params, func(e fhir.BundleEntry) error {
			if limit > 0 && seen >= limit {
				return nil
			}
			// Trust the resource's own discriminator over the search type: a
			// FHIR server may include referenced resources of other types in a
			// searchset bundle.
			actual := fhir.ResourceType(e.Resource)
			if actual == "" {
				actual = rt
			}
			seen++
			fetched++
			if ok := s.appendResource(&batch, actual, e.Resource); !ok {
				skipped = append(skipped, actual)
			}
			return nil
		})
		if err != nil {
			return store.Batch{}, fetched, skipped, fmt.Errorf("ingest: fetch %s: %w", rt, err)
		}
		s.log.Info("ingest: fetched resource type", "resourceType", rt, "count", seen)
	}

	return batch, fetched, dedupe(skipped), nil
}

// appendResource transforms one raw resource into the batch. It reports false
// when the resource was recognized but could not be transformed, and is a no-op
// (returning true) for resource types this service does not model.
func (s *Service) appendResource(b *store.Batch, resourceType string, raw json.RawMessage) bool {
	switch resourceType {
	case "Patient":
		if v, ok := fhir.TransformPatient(raw); ok {
			b.Patients = append(b.Patients, v)
			return true
		}
		return false
	case "Practitioner":
		if v, ok := fhir.TransformPractitioner(raw); ok {
			b.Practitioners = append(b.Practitioners, v)
			return true
		}
		return false
	case "Organization":
		if v, ok := fhir.TransformOrganization(raw); ok {
			b.Payers = append(b.Payers, v)
			return true
		}
		return false
	case "Coverage":
		if v, ok := fhir.TransformCoverage(raw); ok {
			b.Coverages = append(b.Coverages, v)
			return true
		}
		return false
	case "Encounter":
		if v, ok := fhir.TransformEncounter(raw); ok {
			b.Visits = append(b.Visits, v)
			return true
		}
		return false
	case "Appointment":
		if v, ok := fhir.TransformAppointment(raw); ok {
			b.Visits = append(b.Visits, v)
			return true
		}
		return false
	case "Claim":
		if v, ok := fhir.TransformClaim(raw); ok {
			b.Claims = append(b.Claims, v)
			return true
		}
		return false
	case "ClaimResponse":
		if v, ok := fhir.TransformClaimResponse(raw); ok {
			b.ClaimResponses = append(b.ClaimResponses, v)
			return true
		}
		return false
	default:
		// Unmodeled type included in someone else's bundle: ignore quietly.
		return true
	}
}

// SupportedTypes returns the resource types ingest understands.
func SupportedTypes() []string {
	out := make([]string, len(supported))
	copy(out, supported)
	return out
}

func normalizeTypes(requested []string) []string {
	if len(requested) == 0 {
		return SupportedTypes()
	}
	allowed := map[string]bool{}
	for _, t := range supported {
		allowed[t] = true
	}
	var out []string
	for _, t := range requested {
		if allowed[t] {
			out = append(out, t)
		}
	}
	if len(out) == 0 {
		return SupportedTypes()
	}
	// Preserve dependency order regardless of how the caller listed them.
	order := map[string]int{}
	for i, t := range supported {
		order[t] = i
	}
	sort.Slice(out, func(i, j int) bool { return order[out[i]] < order[out[j]] })
	return out
}

func dedupe(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}
