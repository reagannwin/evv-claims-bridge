// Package httpapi is the HTTP surface: routing, request decoding, and JSON
// responses. It holds no business logic — everything below it is testable
// without an HTTP server, and everything here is testable without a database.
package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/reagannguyen/evv-claims-bridge/api/internal/cache"
	"github.com/reagannguyen/evv-claims-bridge/api/internal/denial"
	"github.com/reagannguyen/evv-claims-bridge/api/internal/edi"
	"github.com/reagannguyen/evv-claims-bridge/api/internal/ingest"
	"github.com/reagannguyen/evv-claims-bridge/api/internal/model"
	"github.com/reagannguyen/evv-claims-bridge/api/internal/remit"
	"github.com/reagannguyen/evv-claims-bridge/api/internal/store"
)

// Reader is the read surface the API needs from the store.
type Reader interface {
	Worklist(ctx context.Context, f store.WorklistFilter) (store.WorklistPage, error)
	WorklistItemByClaimID(ctx context.Context, claimID int64) (model.WorklistItem, error)
	Stats(ctx context.Context) (model.Stats, error)
	Visits(ctx context.Context, f store.VisitFilter) (store.VisitPage, error)
	RecentIngestRuns(ctx context.Context, limit int) ([]model.IngestRun, error)
	Ping(ctx context.Context) error
}

// Ingester runs an ingest.
type Ingester interface {
	Run(ctx context.Context, req ingest.Request) (model.IngestResult, error)
}

// Remitter ingests an X12 835 remittance file.
type Remitter interface {
	Ingest(ctx context.Context, label string, r io.Reader) (remit.Result, error)
}

// API bundles the handler dependencies.
type API struct {
	store    Reader
	ingester Ingester
	remitter Remitter
	cache    *cache.Cache
	log      *slog.Logger
	version  string
	// maxBodyBytes caps request bodies.
	maxBodyBytes int64
}

// Options configures the API.
type Options struct {
	Store       Reader
	Ingester    Ingester
	Remitter    Remitter
	Cache       *cache.Cache
	Logger      *slog.Logger
	Version     string
	CORSOrigins []string
}

// New builds the API handler.
func New(o Options) http.Handler {
	log := o.Logger
	if log == nil {
		log = slog.Default()
	}
	c := o.Cache
	if c == nil {
		c = cache.Disabled(log)
	}
	version := o.Version
	if version == "" {
		version = "dev"
	}

	a := &API{
		store:        o.Store,
		ingester:     o.Ingester,
		remitter:     o.Remitter,
		cache:        c,
		log:          log,
		version:      version,
		maxBodyBytes: 1 << 20,
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", a.handleHealth)
	mux.HandleFunc("GET /readyz", a.handleReady)
	mux.HandleFunc("GET /api/v1/worklist", a.handleWorklist)
	mux.HandleFunc("GET /api/v1/worklist/{claimId}", a.handleWorklistItem)
	mux.HandleFunc("GET /api/v1/stats", a.handleStats)
	mux.HandleFunc("GET /api/v1/visits", a.handleVisits)
	mux.HandleFunc("GET /api/v1/denial-codes", a.handleDenialCodes)
	mux.HandleFunc("GET /api/v1/ingest/runs", a.handleIngestRuns)
	mux.HandleFunc("POST /api/v1/ingest", a.handleIngest)
	mux.HandleFunc("POST /api/v1/remittances", a.handleRemittance)

	return chain(mux,
		withRequestID,
		withLogging(log),
		withRecovery(log),
		withSecurityHeaders,
		withCORS(o.CORSOrigins),
		withJSONErrors,
	)
}

// ---- responses ----

type errorBody struct {
	Error     string `json:"error"`
	Message   string `json:"message"`
	RequestID string `json:"requestId,omitempty"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if v == nil {
		return
	}
	if err := json.NewEncoder(w).Encode(v); err != nil {
		// Headers are already sent; nothing useful is left to do but stop.
		slog.Default().Warn("httpapi: encode response failed", "err", err)
	}
}

func writeError(w http.ResponseWriter, r *http.Request, status int, code, msg string) {
	writeJSON(w, status, errorBody{Error: code, Message: msg, RequestID: RequestID(r.Context())})
}

// writeErrorBody encodes an error payload onto an already-committed response.
// Used by the 404/405 rewriter, which has already written status and headers.
func writeErrorBody(w io.Writer, requestID, code, msg string) error {
	return json.NewEncoder(w).Encode(errorBody{Error: code, Message: msg, RequestID: requestID})
}

// ---- handlers ----

func (a *API) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "ok",
		"version": a.version,
		"time":    time.Now().UTC(),
	})
}

// handleReady reports dependency health. Redis being down is degraded, not
// unready: the service still answers correctly without it.
func (a *API) handleReady(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()

	body := map[string]any{"version": a.version}
	status := http.StatusOK

	if err := a.store.Ping(ctx); err != nil {
		body["database"] = "unavailable"
		body["status"] = "unready"
		status = http.StatusServiceUnavailable
		a.log.Error("readyz: database ping failed", "err", err)
	} else {
		body["database"] = "ok"
	}

	switch {
	case !a.cache.Enabled():
		body["cache"] = "disabled"
	case a.cache.Ping(ctx) != nil:
		body["cache"] = "degraded"
	default:
		body["cache"] = "ok"
	}

	if _, ok := body["status"]; !ok {
		body["status"] = "ready"
	}
	writeJSON(w, status, body)
}

func (a *API) handleWorklist(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := store.WorklistFilter{
		Category:  q.Get("category"),
		Owner:     q.Get("owner"),
		Payer:     q.Get("payer"),
		Search:    q.Get("q"),
		MinAmount: parseFloat(q.Get("minAmount"), 0),
		Limit:     parseInt(q.Get("limit"), 50),
		Offset:    parseInt(q.Get("offset"), 0),
	}
	if v := strings.TrimSpace(q.Get("recoverable")); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			writeError(w, r, http.StatusBadRequest, "invalid_parameter",
				"recoverable must be true or false")
			return
		}
		f.Recoverable = &b
	}
	if f.Category != "" && !validCategory(f.Category) {
		writeError(w, r, http.StatusBadRequest, "invalid_parameter",
			"unknown category "+f.Category+"; see GET /api/v1/denial-codes")
		return
	}

	key := "worklist:" + r.URL.RawQuery
	var page store.WorklistPage
	if a.cache.GetJSON(r.Context(), key, &page) {
		w.Header().Set("X-Cache", "hit")
		writeJSON(w, http.StatusOK, page)
		return
	}

	page, err := a.store.Worklist(r.Context(), f)
	if err != nil {
		a.serverError(w, r, "worklist", err)
		return
	}
	a.cache.SetJSON(r.Context(), key, page)
	w.Header().Set("X-Cache", "miss")
	writeJSON(w, http.StatusOK, page)
}

func (a *API) handleWorklistItem(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("claimId"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, r, http.StatusBadRequest, "invalid_parameter", "claimId must be a positive integer")
		return
	}
	item, err := a.store.WorklistItemByClaimID(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, r, http.StatusNotFound, "not_found", "No denied claim with that id")
		return
	}
	if err != nil {
		a.serverError(w, r, "worklist item", err)
		return
	}
	writeJSON(w, http.StatusOK, item)
}

func (a *API) handleStats(w http.ResponseWriter, r *http.Request) {
	var st model.Stats
	if a.cache.GetJSON(r.Context(), "stats", &st) {
		w.Header().Set("X-Cache", "hit")
		writeJSON(w, http.StatusOK, st)
		return
	}
	st, err := a.store.Stats(r.Context())
	if err != nil {
		a.serverError(w, r, "stats", err)
		return
	}
	a.cache.SetJSON(r.Context(), "stats", st)
	w.Header().Set("X-Cache", "miss")
	writeJSON(w, http.StatusOK, st)
}

func (a *API) handleVisits(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	onlyMissing := false
	if v := strings.TrimSpace(q.Get("missingTimes")); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			writeError(w, r, http.StatusBadRequest, "invalid_parameter",
				"missingTimes must be true or false")
			return
		}
		onlyMissing = b
	}
	page, err := a.store.Visits(r.Context(), store.VisitFilter{
		Status:      q.Get("status"),
		OnlyMissing: onlyMissing,
		Search:      q.Get("q"),
		Limit:       parseInt(q.Get("limit"), 50),
		Offset:      parseInt(q.Get("offset"), 0),
	})
	if err != nil {
		a.serverError(w, r, "visits", err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func (a *API) handleDenialCodes(w http.ResponseWriter, r *http.Request) {
	type categoryView struct {
		Category string `json:"category"`
		Label    string `json:"label"`
	}
	cats := make([]categoryView, 0, len(denial.Categories()))
	for _, c := range denial.Categories() {
		cats = append(cats, categoryView{Category: string(c), Label: c.Label()})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"codes":      denial.All(),
		"categories": cats,
	})
}

func (a *API) handleIngestRuns(w http.ResponseWriter, r *http.Request) {
	runs, err := a.store.RecentIngestRuns(r.Context(), parseInt(r.URL.Query().Get("limit"), 20))
	if err != nil {
		a.serverError(w, r, "ingest runs", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": runs})
}

// handleIngest triggers an ingest run.
//
// This is the one unsafe endpoint, so it carries the idempotency machinery:
// send the same Idempotency-Key twice and the second call replays the first
// response instead of hammering the upstream FHIR server again.
func (a *API) handleIngest(w http.ResponseWriter, r *http.Request) {
	if a.ingester == nil {
		writeError(w, r, http.StatusNotImplemented, "not_configured", "Ingest is not configured on this instance.")
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, a.maxBodyBytes))
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_body", "Could not read the request body.")
		return
	}

	var req ingest.Request
	if len(strings.TrimSpace(string(body))) > 0 {
		dec := json.NewDecoder(strings.NewReader(string(body)))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			writeError(w, r, http.StatusBadRequest, "invalid_body",
				"Body must be a JSON object with optional \"limit\" and \"resourceTypes\".")
			return
		}
	}
	if req.Limit < 0 || req.Limit > 1000 {
		writeError(w, r, http.StatusBadRequest, "invalid_parameter", "limit must be between 0 and 1000")
		return
	}

	idemKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if len(idemKey) > 128 {
		writeError(w, r, http.StatusBadRequest, "invalid_parameter", "Idempotency-Key must be at most 128 characters")
		return
	}
	reqHash := cache.HashRequest(body)

	if idemKey != "" {
		rec, err := a.cache.Begin(r.Context(), idemKey, reqHash)
		switch {
		case errors.Is(err, cache.ErrInFlight):
			writeError(w, r, http.StatusConflict, "in_flight",
				"A request with this Idempotency-Key is already running.")
			return
		case errors.Is(err, cache.ErrKeyReuse):
			writeError(w, r, http.StatusUnprocessableEntity, "idempotency_key_reuse",
				"This Idempotency-Key was already used with a different request body.")
			return
		case err != nil:
			a.serverError(w, r, "idempotency", err)
			return
		case rec != nil:
			w.Header().Set("Idempotent-Replay", "true")
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(rec.Status)
			_, _ = w.Write(rec.Body)
			return
		}
	}

	result, err := a.ingester.Run(r.Context(), req)
	if err != nil {
		a.cache.Release(r.Context(), idemKey)
		a.serverError(w, r, "ingest", err)
		return
	}

	// New data invalidates every derived read model.
	a.cache.Invalidate(r.Context())
	a.cache.Complete(r.Context(), idemKey, reqHash, http.StatusOK, result)
	writeJSON(w, http.StatusOK, result)
}

// maxRemittanceBytes caps an uploaded 835. Real files for a mid-size agency are
// well under a megabyte; this leaves generous headroom without letting a single
// upload decide how much memory the process uses.
const maxRemittanceBytes = 8 << 20

// handleRemittance ingests an uploaded X12 835 remittance file.
//
// The body is the file itself rather than JSON or multipart: an 835 is already
// a flat text format, and wrapping it in an envelope would only give callers a
// second thing to get wrong. The optional ?label= names the file in the run
// history so a biller can tell one upload from another.
//
// Idempotency works the same way as /ingest, keyed on a hash of the file. That
// matters more here than it does for a FHIR pull: uploading the same remittance
// twice is a normal human mistake, and without the guard it would look like the
// agency was denied twice as much money as it actually was.
func (a *API) handleRemittance(w http.ResponseWriter, r *http.Request) {
	if a.remitter == nil {
		writeError(w, r, http.StatusNotImplemented, "not_configured",
			"Remittance ingest is not configured on this instance.")
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, maxRemittanceBytes+1))
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_body", "Could not read the request body.")
		return
	}
	if len(body) > maxRemittanceBytes {
		writeError(w, r, http.StatusRequestEntityTooLarge, "file_too_large",
			"The remittance file exceeds the maximum accepted size.")
		return
	}
	if len(bytes.TrimSpace(body)) == 0 {
		writeError(w, r, http.StatusBadRequest, "empty_body",
			"Send the 835 file as the request body.")
		return
	}

	label := strings.TrimSpace(r.URL.Query().Get("label"))
	if len(label) > 120 {
		label = label[:120]
	}

	idemKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if len(idemKey) > 128 {
		writeError(w, r, http.StatusBadRequest, "invalid_parameter",
			"Idempotency-Key must be at most 128 characters")
		return
	}
	reqHash := cache.HashRequest(body)

	if idemKey != "" {
		rec, err := a.cache.Begin(r.Context(), idemKey, reqHash)
		switch {
		case errors.Is(err, cache.ErrInFlight):
			writeError(w, r, http.StatusConflict, "in_flight",
				"A request with this Idempotency-Key is already running.")
			return
		case errors.Is(err, cache.ErrKeyReuse):
			writeError(w, r, http.StatusUnprocessableEntity, "idempotency_key_reuse",
				"This Idempotency-Key was already used with a different file.")
			return
		case err != nil:
			a.serverError(w, r, "idempotency", err)
			return
		case rec != nil:
			w.Header().Set("Idempotent-Replay", "true")
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(rec.Status)
			_, _ = w.Write(rec.Body)
			return
		}
	}

	result, err := a.remitter.Ingest(r.Context(), label, bytes.NewReader(body))
	if err != nil {
		a.cache.Release(r.Context(), idemKey)
		// A malformed file is the caller's problem, not a server fault, and
		// saying so saves a support round-trip.
		if errors.Is(err, edi.ErrEmpty) || errors.Is(err, remit.ErrNoClaims) {
			writeError(w, r, http.StatusUnprocessableEntity, "unreadable_remittance",
				"The file parsed but contained no claim payments. Confirm it is an 835 and not an 837 or a report.")
			return
		}
		a.serverError(w, r, "remittance", err)
		return
	}

	a.cache.Invalidate(r.Context())
	a.cache.Complete(r.Context(), idemKey, reqHash, http.StatusOK, result)
	writeJSON(w, http.StatusOK, result)
}

// serverError logs the real error and returns a bounded, generic message.
// The client gets a request id; the detail stays in the log. Leaking a driver
// error to an API client hands an attacker your schema.
func (a *API) serverError(w http.ResponseWriter, r *http.Request, op string, err error) {
	a.log.Error("httpapi: "+op+" failed", "err", err, "requestId", RequestID(r.Context()))
	writeError(w, r, http.StatusInternalServerError, "internal_error",
		"The request could not be completed. Quote the request id when reporting this.")
}

func parseInt(s string, def int) int {
	if strings.TrimSpace(s) == "" {
		return def
	}
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return def
	}
	return n
}

func parseFloat(s string, def float64) float64 {
	if strings.TrimSpace(s) == "" {
		return def
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil {
		return def
	}
	return f
}

func validCategory(c string) bool {
	for _, known := range denial.Categories() {
		if string(known) == c {
			return true
		}
	}
	return false
}
