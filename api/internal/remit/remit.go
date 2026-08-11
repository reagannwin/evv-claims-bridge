// Package remit ingests X12 835 remittance files.
//
// It is the 835 counterpart to package ingest: same bookkeeping, same batch,
// same store. The difference is where the data comes from. An ingest pulls
// from a FHIR server on a schedule; a remittance arrives as a file, pushed in
// by whoever downloaded it from the payer portal.
package remit

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/reagannguyen/evv-claims-bridge/api/internal/edi"
	"github.com/reagannguyen/evv-claims-bridge/api/internal/model"
)

// Saver is the slice of the store this package depends on. It is identical to
// ingest.Saver by design: both paths write the same batch through the same
// transaction, so neither needs a privileged route into storage.
type Saver interface {
	StartIngestRun(ctx context.Context, source string) (int64, time.Time, error)
	FinishIngestRun(ctx context.Context, id int64, fetched, upserted int, runErr error) error
	SaveBatch(ctx context.Context, b model.Batch) (int, error)
}

// Service ingests remittance files.
type Service struct {
	saver Saver
	log   *slog.Logger
}

// New builds a remittance service.
func New(s Saver, log *slog.Logger) *Service {
	if log == nil {
		log = slog.Default()
	}
	return &Service{saver: s, log: log}
}

// ErrNoClaims reports a file that parsed but contained no claim payments. This
// is a real case — a payer can send an 835 carrying only provider-level
// adjustments — and it is not a parse failure.
var ErrNoClaims = errors.New("remit: file contains no claim payments")

// Result summarizes one remittance ingest. It embeds the same IngestResult the
// FHIR path returns so both show up identically in the runs list, with the
// remittance-specific detail alongside.
type Result struct {
	model.IngestResult
	// Remittances is the number of ST/SE transaction sets in the file.
	Remittances int `json:"remittances"`
	// Claims is how many CLP loops were read.
	Claims int `json:"claims"`
	// Denied is how many of those need a biller's attention.
	Denied int `json:"deniedClaims"`
	// PaidTotal is the sum of BPR payment amounts across transaction sets.
	PaidTotal float64 `json:"paymentTotal"`
	// TraceNumbers are the check or EFT numbers, which is what a biller quotes
	// to a payer on the phone.
	TraceNumbers []string `json:"traceNumbers,omitempty"`
}

// Ingest parses an 835 payload and persists everything in it.
//
// The whole file is one batch and therefore one transaction. A remittance is a
// financial document: half of one in the database is worse than none of it,
// because the missing half looks like money that was never denied.
func (s *Service) Ingest(ctx context.Context, label string, r io.Reader) (Result, error) {
	source := "835"
	if label != "" {
		source = "835:" + label
	}

	runID, startedAt, err := s.saver.StartIngestRun(ctx, source)
	if err != nil {
		return Result{}, fmt.Errorf("remit: start run: %w", err)
	}

	res := Result{IngestResult: model.IngestResult{
		RunID:     runID,
		Source:    source,
		StartedAt: startedAt,
	}}

	finish := func(runErr error) (Result, error) {
		res.FinishedAt = time.Now().UTC()
		res.DurationMillis = res.FinishedAt.Sub(startedAt).Milliseconds()
		if ferr := s.saver.FinishIngestRun(ctx, runID, res.Fetched, res.Upserted, runErr); ferr != nil {
			s.log.Error("remit: finish run", "runId", runID, "error", ferr)
			if runErr == nil {
				runErr = ferr
			}
		}
		return res, runErr
	}

	rems, err := edi.Parse(r)
	if err != nil {
		return finish(fmt.Errorf("remit: parse: %w", err))
	}

	res.Remittances = len(rems)
	for _, rem := range rems {
		res.PaidTotal += rem.PaymentAmount
		if rem.TraceNumber != "" {
			res.TraceNumbers = append(res.TraceNumbers, rem.TraceNumber)
		}
		for _, c := range rem.Claims {
			res.Claims++
			if c.Denied() {
				res.Denied++
			}
		}
	}

	if res.Claims == 0 {
		return finish(ErrNoClaims)
	}

	batch := edi.Transform(rems)
	res.Fetched = batch.Len()
	res.Counts = batch.Counts()

	upserted, err := s.saver.SaveBatch(ctx, batch)
	if err != nil {
		return finish(fmt.Errorf("remit: save: %w", err))
	}
	res.Upserted = upserted

	s.log.Info("remit: ingested",
		"runId", runID, "source", source,
		"remittances", res.Remittances, "claims", res.Claims,
		"denied", res.Denied, "upserted", upserted)

	return finish(nil)
}
