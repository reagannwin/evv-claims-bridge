// Package store is the PostgreSQL persistence layer.
//
// It uses database/sql with lib/pq rather than an ORM. The queries here are the
// interesting part of this service — the worklist join and the category
// rollup — and hiding them behind a query builder would make them harder to
// read, not easier.
package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strings"
	"time"

	_ "github.com/lib/pq"

	"github.com/reagannguyen/evv-claims-bridge/api/internal/denial"
	"github.com/reagannguyen/evv-claims-bridge/api/internal/model"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

// Store wraps a database handle.
type Store struct {
	db *sql.DB
}

// Open connects to PostgreSQL and verifies the connection.
func Open(ctx context.Context, dsn string) (*Store, error) {
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		return nil, fmt.Errorf("store: open: %w", err)
	}
	db.SetMaxOpenConns(20)
	db.SetMaxIdleConns(5)
	db.SetConnMaxLifetime(30 * time.Minute)

	pingCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := db.PingContext(pingCtx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("store: ping: %w", err)
	}
	return &Store{db: db}, nil
}

// DB exposes the underlying handle for tests.
func (s *Store) DB() *sql.DB { return s.db }

// Close releases the pool.
func (s *Store) Close() error { return s.db.Close() }

// Ping checks liveness.
func (s *Store) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }

// Migrate applies every embedded migration in filename order, recording each in
// schema_migrations. Migrations are applied inside a transaction and are
// idempotent, so running this on every boot is safe.
func (s *Store) Migrate(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version    TEXT PRIMARY KEY,
			applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
		)`); err != nil {
		return fmt.Errorf("store: create schema_migrations: %w", err)
	}

	entries, err := fs.Glob(migrationFS, "migrations/*.sql")
	if err != nil {
		return fmt.Errorf("store: glob migrations: %w", err)
	}
	sort.Strings(entries)

	for _, name := range entries {
		version := strings.TrimSuffix(strings.TrimPrefix(name, "migrations/"), ".sql")

		var exists bool
		if err := s.db.QueryRowContext(ctx,
			`SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE version = $1)`, version,
		).Scan(&exists); err != nil {
			return fmt.Errorf("store: check migration %s: %w", version, err)
		}
		if exists {
			continue
		}

		body, err := migrationFS.ReadFile(name)
		if err != nil {
			return fmt.Errorf("store: read migration %s: %w", name, err)
		}

		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("store: begin migration %s: %w", version, err)
		}
		if _, err := tx.ExecContext(ctx, string(body)); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("store: apply migration %s: %w", version, err)
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO schema_migrations (version) VALUES ($1)`, version); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("store: record migration %s: %w", version, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("store: commit migration %s: %w", version, err)
		}
	}
	return nil
}

// Batch is a set of resources to persist in one transaction.
type Batch struct {
	Patients       []model.Patient
	Practitioners  []model.Practitioner
	Payers         []model.Payer
	Coverages      []model.Coverage
	Visits         []model.Visit
	Claims         []model.Claim
	ClaimResponses []model.ClaimResponse
}

// Len reports the total number of resources in the batch.
func (b Batch) Len() int {
	return len(b.Patients) + len(b.Practitioners) + len(b.Payers) +
		len(b.Coverages) + len(b.Visits) + len(b.Claims) + len(b.ClaimResponses)
}

// Counts returns per-resource-type counts for reporting.
func (b Batch) Counts() map[string]int {
	return map[string]int{
		"Patient":       len(b.Patients),
		"Practitioner":  len(b.Practitioners),
		"Organization":  len(b.Payers),
		"Coverage":      len(b.Coverages),
		"Visit":         len(b.Visits),
		"Claim":         len(b.Claims),
		"ClaimResponse": len(b.ClaimResponses),
	}
}

// SaveBatch upserts an entire batch in one transaction, then resolves
// cross-resource foreign keys and refreshes denial metadata. It returns the
// number of rows written.
//
// One transaction for the whole batch is deliberate: a half-applied ingest that
// leaves claims without their responses would show up in the worklist as
// "everything paid", which is a silently wrong answer. Fail whole or not at all.
func (s *Store) SaveBatch(ctx context.Context, b Batch) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("store: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	written := 0
	bump := func(n int, err error) error {
		written += n
		return err
	}

	for _, p := range b.Patients {
		if err := bump(1, upsertPatient(ctx, tx, p)); err != nil {
			return 0, err
		}
	}
	for _, p := range b.Practitioners {
		if err := bump(1, upsertPractitioner(ctx, tx, p)); err != nil {
			return 0, err
		}
	}
	for _, p := range b.Payers {
		if err := bump(1, upsertPayer(ctx, tx, p)); err != nil {
			return 0, err
		}
	}
	for _, c := range b.Coverages {
		if err := bump(1, upsertCoverage(ctx, tx, c)); err != nil {
			return 0, err
		}
	}
	for _, v := range b.Visits {
		if err := bump(1, upsertVisit(ctx, tx, v)); err != nil {
			return 0, err
		}
	}
	for _, c := range b.Claims {
		if err := bump(1, upsertClaim(ctx, tx, c)); err != nil {
			return 0, err
		}
	}
	for _, r := range b.ClaimResponses {
		if err := bump(1, upsertClaimResponse(ctx, tx, r)); err != nil {
			return 0, err
		}
	}

	if err := resolveReferences(ctx, tx); err != nil {
		return 0, err
	}
	if err := refreshDenialMetadata(ctx, tx); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("store: commit: %w", err)
	}
	return written, nil
}

// RefreshDerived re-resolves foreign keys and re-derives denial metadata
// outside an ingest. Called at startup so a catalogue edit takes effect on
// deploy rather than on the next ingest.
func (s *Store) RefreshDerived(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin refresh: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := resolveReferences(ctx, tx); err != nil {
		return err
	}
	if err := refreshDenialMetadata(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func upsertPatient(ctx context.Context, tx execer, p model.Patient) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO patients (fhir_id, mrn, given_name, family_name, birth_date, gender)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (fhir_id) DO UPDATE SET
			mrn = EXCLUDED.mrn, given_name = EXCLUDED.given_name,
			family_name = EXCLUDED.family_name, birth_date = EXCLUDED.birth_date,
			gender = EXCLUDED.gender, updated_at = now()`,
		p.FHIRID, p.MRN, p.GivenName, p.FamilyName, p.BirthDate, p.Gender)
	if err != nil {
		return fmt.Errorf("store: upsert patient %s: %w", p.FHIRID, err)
	}
	return nil
}

func upsertPractitioner(ctx context.Context, tx execer, p model.Practitioner) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO practitioners (fhir_id, npi, given_name, family_name)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (fhir_id) DO UPDATE SET
			npi = EXCLUDED.npi, given_name = EXCLUDED.given_name,
			family_name = EXCLUDED.family_name, updated_at = now()`,
		p.FHIRID, p.NPI, p.GivenName, p.FamilyName)
	if err != nil {
		return fmt.Errorf("store: upsert practitioner %s: %w", p.FHIRID, err)
	}
	return nil
}

func upsertPayer(ctx context.Context, tx execer, p model.Payer) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO payers (fhir_id, name) VALUES ($1, $2)
		ON CONFLICT (fhir_id) DO UPDATE SET name = EXCLUDED.name, updated_at = now()`,
		p.FHIRID, p.Name)
	if err != nil {
		return fmt.Errorf("store: upsert payer %s: %w", p.FHIRID, err)
	}
	return nil
}

func upsertCoverage(ctx context.Context, tx execer, c model.Coverage) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO coverages (fhir_id, patient_fhir_id, payer_fhir_id, subscriber_id,
		                       status, period_start, period_end)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (fhir_id) DO UPDATE SET
			patient_fhir_id = EXCLUDED.patient_fhir_id, payer_fhir_id = EXCLUDED.payer_fhir_id,
			subscriber_id = EXCLUDED.subscriber_id, status = EXCLUDED.status,
			period_start = EXCLUDED.period_start, period_end = EXCLUDED.period_end,
			updated_at = now()`,
		c.FHIRID, c.PatientFHIR, c.PayerFHIR, c.SubscriberID, c.Status, c.PeriodStart, c.PeriodEnd)
	if err != nil {
		return fmt.Errorf("store: upsert coverage %s: %w", c.FHIRID, err)
	}
	return nil
}

func upsertVisit(ctx context.Context, tx execer, v model.Visit) error {
	var duration *int
	if d, ok := v.DurationMinutes(); ok {
		duration = &d
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO visits (fhir_id, source_resource, patient_fhir_id, practitioner_fhir_id,
		                    status, service_type, service_code,
		                    scheduled_start, scheduled_end, actual_start, actual_end, duration_minutes)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
		ON CONFLICT (fhir_id) DO UPDATE SET
			source_resource = EXCLUDED.source_resource,
			patient_fhir_id = EXCLUDED.patient_fhir_id,
			practitioner_fhir_id = EXCLUDED.practitioner_fhir_id,
			status = EXCLUDED.status, service_type = EXCLUDED.service_type,
			service_code = EXCLUDED.service_code,
			scheduled_start = EXCLUDED.scheduled_start, scheduled_end = EXCLUDED.scheduled_end,
			actual_start = EXCLUDED.actual_start, actual_end = EXCLUDED.actual_end,
			duration_minutes = EXCLUDED.duration_minutes, updated_at = now()`,
		v.FHIRID, v.SourceResource, v.PatientFHIR, v.PractitionerFHIR, v.Status,
		v.ServiceType, v.ServiceCode, v.ScheduledStart, v.ScheduledEnd,
		v.ActualStart, v.ActualEnd, duration)
	if err != nil {
		return fmt.Errorf("store: upsert visit %s: %w", v.FHIRID, err)
	}
	return nil
}

func upsertClaim(ctx context.Context, tx execer, c model.Claim) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO claims (fhir_id, patient_fhir_id, coverage_fhir_id, visit_fhir_id,
		                    status, use_code, billed_start, billed_end,
		                    total_amount, currency, created_at_fhir)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
		ON CONFLICT (fhir_id) DO UPDATE SET
			patient_fhir_id = EXCLUDED.patient_fhir_id,
			coverage_fhir_id = EXCLUDED.coverage_fhir_id,
			visit_fhir_id = EXCLUDED.visit_fhir_id,
			status = EXCLUDED.status, use_code = EXCLUDED.use_code,
			billed_start = EXCLUDED.billed_start, billed_end = EXCLUDED.billed_end,
			total_amount = EXCLUDED.total_amount, currency = EXCLUDED.currency,
			created_at_fhir = EXCLUDED.created_at_fhir, updated_at = now()`,
		c.FHIRID, c.PatientFHIR, c.CoverageFHIR, c.VisitFHIR, c.Status, c.Use,
		c.BilledStart, c.BilledEnd, c.TotalAmount, c.Currency, c.CreatedAtFHIR)
	if err != nil {
		return fmt.Errorf("store: upsert claim %s: %w", c.FHIRID, err)
	}
	return nil
}

func upsertClaimResponse(ctx context.Context, tx execer, r model.ClaimResponse) error {
	var id int64
	err := tx.QueryRowContext(ctx, `
		INSERT INTO claim_responses (fhir_id, claim_fhir_id, outcome, disposition,
		                             payment_amount, currency, adjudicated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (fhir_id) DO UPDATE SET
			claim_fhir_id = EXCLUDED.claim_fhir_id, outcome = EXCLUDED.outcome,
			disposition = EXCLUDED.disposition, payment_amount = EXCLUDED.payment_amount,
			currency = EXCLUDED.currency, adjudicated_at = EXCLUDED.adjudicated_at,
			updated_at = now()
		RETURNING id`,
		r.FHIRID, r.ClaimFHIR, r.Outcome, r.Disposition, r.PaymentAmount, r.Currency, r.AdjudicatedAt,
	).Scan(&id)
	if err != nil {
		return fmt.Errorf("store: upsert claim response %s: %w", r.FHIRID, err)
	}

	// Replace adjustment lines wholesale. A re-ingest that drops a reason code
	// should drop the row, not leave a stale denial on the worklist.
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM claim_adjustments WHERE claim_response_id = $1`, id); err != nil {
		return fmt.Errorf("store: clear adjustments for %s: %w", r.FHIRID, err)
	}
	for _, a := range r.Adjustments {
		meta := denial.Lookup(a.CARCCode)
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO claim_adjustments (claim_response_id, carc_code, rarc_code, amount,
			                               reason, category, owner, recoverable)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
			ON CONFLICT (claim_response_id, carc_code, rarc_code) DO UPDATE SET
				amount = EXCLUDED.amount, reason = EXCLUDED.reason,
				category = EXCLUDED.category, owner = EXCLUDED.owner,
				recoverable = EXCLUDED.recoverable`,
			id, meta.Code, a.RARCCode, a.Amount, a.Reason,
			string(meta.Category), string(meta.Owner), meta.Recoverable); err != nil {
			return fmt.Errorf("store: upsert adjustment %s/%s: %w", r.FHIRID, a.CARCCode, err)
		}
	}
	return nil
}

// resolveReferences fills nullable foreign keys from the stored upstream ids.
// Cheap, idempotent, and order-independent.
func resolveReferences(ctx context.Context, tx execer) error {
	stmts := []string{
		`UPDATE coverages c SET patient_id = p.id FROM patients p
		 WHERE p.fhir_id = c.patient_fhir_id AND c.patient_id IS DISTINCT FROM p.id`,
		`UPDATE coverages c SET payer_id = y.id FROM payers y
		 WHERE y.fhir_id = c.payer_fhir_id AND c.payer_id IS DISTINCT FROM y.id`,
		`UPDATE visits v SET patient_id = p.id FROM patients p
		 WHERE p.fhir_id = v.patient_fhir_id AND v.patient_id IS DISTINCT FROM p.id`,
		`UPDATE visits v SET practitioner_id = pr.id FROM practitioners pr
		 WHERE pr.fhir_id = v.practitioner_fhir_id AND v.practitioner_id IS DISTINCT FROM pr.id`,
		`UPDATE claims c SET patient_id = p.id FROM patients p
		 WHERE p.fhir_id = c.patient_fhir_id AND c.patient_id IS DISTINCT FROM p.id`,
		`UPDATE claims c SET coverage_id = cov.id FROM coverages cov
		 WHERE cov.fhir_id = c.coverage_fhir_id AND c.coverage_id IS DISTINCT FROM cov.id`,
		`UPDATE claims c SET visit_id = v.id FROM visits v
		 WHERE v.fhir_id = c.visit_fhir_id AND c.visit_id IS DISTINCT FROM v.id`,
		`UPDATE claim_responses r SET claim_id = c.id FROM claims c
		 WHERE c.fhir_id = r.claim_fhir_id AND r.claim_id IS DISTINCT FROM c.id`,
	}
	for _, q := range stmts {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return fmt.Errorf("store: resolve references: %w", err)
		}
	}
	return nil
}

// refreshDenialMetadata re-derives category/owner/recoverable from the Go
// catalogue for every stored adjustment.
func refreshDenialMetadata(ctx context.Context, tx execer) error {
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT carc_code FROM claim_adjustments`)
	if err != nil {
		return fmt.Errorf("store: list carc codes: %w", err)
	}
	var codes []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			_ = rows.Close()
			return fmt.Errorf("store: scan carc code: %w", err)
		}
		codes = append(codes, c)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("store: iterate carc codes: %w", err)
	}
	_ = rows.Close()

	for _, code := range codes {
		meta := denial.Lookup(code)
		if _, err := tx.ExecContext(ctx, `
			UPDATE claim_adjustments
			SET category = $2, owner = $3, recoverable = $4
			WHERE carc_code = $1
			  AND (category, owner, recoverable) IS DISTINCT FROM ($2, $3, $4)`,
			code, string(meta.Category), string(meta.Owner), meta.Recoverable); err != nil {
			return fmt.Errorf("store: refresh metadata for %s: %w", code, err)
		}
	}
	return nil
}

// StartIngestRun records the beginning of an ingest and returns its id.
func (s *Store) StartIngestRun(ctx context.Context, source string) (int64, time.Time, error) {
	var id int64
	var started time.Time
	err := s.db.QueryRowContext(ctx,
		`INSERT INTO ingest_runs (source, status) VALUES ($1, 'running') RETURNING id, started_at`,
		source).Scan(&id, &started)
	if err != nil {
		return 0, time.Time{}, fmt.Errorf("store: start ingest run: %w", err)
	}
	return id, started, nil
}

// FinishIngestRun closes out an ingest run. A non-nil runErr marks it failed.
func (s *Store) FinishIngestRun(ctx context.Context, id int64, fetched, upserted int, runErr error) error {
	status, msg := "succeeded", ""
	if runErr != nil {
		// PostgreSQL text columns reject NUL bytes outright, and an error
		// string is arbitrary bytes from a driver or an upstream response body.
		// Failing to record *why* an ingest failed because the reason contained
		// a NUL is exactly the wrong failure mode.
		status, msg = "failed", strings.ReplaceAll(runErr.Error(), "\x00", "")
		if len(msg) > 2000 {
			msg = msg[:2000]
		}
	}
	_, err := s.db.ExecContext(ctx, `
		UPDATE ingest_runs
		SET finished_at = now(), status = $2, resources_fetched = $3,
		    resources_upserted = $4, error = $5
		WHERE id = $1`, id, status, fetched, upserted, msg)
	if err != nil {
		return fmt.Errorf("store: finish ingest run: %w", err)
	}
	return nil
}

// RecentIngestRuns returns the most recent runs, newest first.
func (s *Store) RecentIngestRuns(ctx context.Context, limit int) ([]model.IngestRun, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, source, started_at, finished_at, status,
		       resources_fetched, resources_upserted, error
		FROM ingest_runs ORDER BY started_at DESC LIMIT $1`, limit)
	if err != nil {
		return nil, fmt.Errorf("store: recent ingest runs: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := []model.IngestRun{}
	for rows.Next() {
		var r model.IngestRun
		var finished sql.NullTime
		if err := rows.Scan(&r.ID, &r.Source, &r.StartedAt, &finished, &r.Status,
			&r.Fetched, &r.Upserted, &r.Error); err != nil {
			return nil, fmt.Errorf("store: scan ingest run: %w", err)
		}
		if finished.Valid {
			t := finished.Time
			r.FinishedAt = &t
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ErrNotFound is returned when a lookup by id matches nothing.
var ErrNotFound = errors.New("store: not found")
