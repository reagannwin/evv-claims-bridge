package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/reagannguyen/evv-claims-bridge/api/internal/edi"
	"github.com/reagannguyen/evv-claims-bridge/api/internal/remit"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/reagannguyen/evv-claims-bridge/api/internal/cache"
	"github.com/reagannguyen/evv-claims-bridge/api/internal/ingest"
	"github.com/reagannguyen/evv-claims-bridge/api/internal/model"
	"github.com/reagannguyen/evv-claims-bridge/api/internal/store"
)

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// fakeStore implements Reader without a database.
type fakeStore struct {
	lastFilter  store.WorklistFilter
	worklistErr error
	pingErr     error
	notFound    bool
	panicOnStat bool
}

func (f *fakeStore) Worklist(ctx context.Context, filter store.WorklistFilter) (store.WorklistPage, error) {
	f.lastFilter = filter
	if f.worklistErr != nil {
		return store.WorklistPage{}, f.worklistErr
	}
	return store.WorklistPage{
		Items: []model.WorklistItem{{
			ClaimID: 1, ClaimFHIRID: "cl1", PatientName: "Alvarez, Maria",
			DeniedAmount: 250, PrimaryCategory: "EVV_DATA",
		}},
		Total: 1, Limit: filter.Limit, Offset: filter.Offset,
	}, nil
}

func (f *fakeStore) WorklistItemByClaimID(ctx context.Context, id int64) (model.WorklistItem, error) {
	if f.notFound {
		return model.WorklistItem{}, store.ErrNotFound
	}
	return model.WorklistItem{ClaimID: id, ClaimFHIRID: "cl1"}, nil
}

func (f *fakeStore) Stats(ctx context.Context) (model.Stats, error) {
	if f.panicOnStat {
		panic("database connection is on fire")
	}
	return model.Stats{TotalClaims: 10, DeniedClaims: 3}, nil
}

func (f *fakeStore) Visits(ctx context.Context, filter store.VisitFilter) (store.VisitPage, error) {
	return store.VisitPage{Items: []store.VisitRow{}, Total: 0, Limit: filter.Limit}, nil
}

func (f *fakeStore) RecentIngestRuns(ctx context.Context, limit int) ([]model.IngestRun, error) {
	return []model.IngestRun{{ID: 1, Status: "succeeded"}}, nil
}

func (f *fakeStore) Ping(ctx context.Context) error { return f.pingErr }

type fakeIngester struct {
	calls int
	err   error
	req   ingest.Request
}

func (f *fakeIngester) Run(ctx context.Context, req ingest.Request) (model.IngestResult, error) {
	f.calls++
	f.req = req
	if f.err != nil {
		return model.IngestResult{}, f.err
	}
	return model.IngestResult{RunID: int64(f.calls), Fetched: 3, Upserted: 3}, nil
}

func newTestAPI(s Reader, ing Ingester) http.Handler {
	return newTestAPIWith(s, ing, nil)
}

func newTestAPIWith(s Reader, ing Ingester, rem Remitter) http.Handler {
	return New(Options{
		Store: s, Ingester: ing, Remitter: rem, Cache: cache.Disabled(quiet()),
		Logger: quiet(), Version: "test", CORSOrigins: []string{"http://localhost:4200"},
	})
}

// fakeRemitter stands in for the 835 ingest path.
type fakeRemitter struct {
	calls  int
	label  string
	body   string
	result remit.Result
	err    error
}

func (f *fakeRemitter) Ingest(_ context.Context, label string, r io.Reader) (remit.Result, error) {
	f.calls++
	f.label = label
	b, _ := io.ReadAll(r)
	f.body = string(b)
	if f.err != nil {
		return remit.Result{}, f.err
	}
	return f.result, nil
}

func do(t *testing.T, h http.Handler, method, target string, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var r *http.Request
	if body == "" {
		r = httptest.NewRequest(method, target, nil)
	} else {
		r = httptest.NewRequest(method, target, strings.NewReader(body))
	}
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestHealthAndReady(t *testing.T) {
	h := newTestAPI(&fakeStore{}, &fakeIngester{})

	w := do(t, h, http.MethodGet, "/healthz", "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("healthz = %d", w.Code)
	}

	w = do(t, h, http.MethodGet, "/readyz", "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("readyz = %d, body %s", w.Code, w.Body)
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["database"] != "ok" {
		t.Errorf("database = %v", body["database"])
	}
	// A disabled cache is a valid configuration, not an unready service.
	if body["cache"] != "disabled" {
		t.Errorf("cache = %v, want disabled", body["cache"])
	}
}

func TestReadyzReportsDatabaseOutage(t *testing.T) {
	h := newTestAPI(&fakeStore{pingErr: errors.New("connection refused")}, &fakeIngester{})
	w := do(t, h, http.MethodGet, "/readyz", "", nil)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("readyz = %d, want 503 when the database is down", w.Code)
	}
}

func TestWorklistParsesFilters(t *testing.T) {
	s := &fakeStore{}
	h := newTestAPI(s, &fakeIngester{})

	w := do(t, h, http.MethodGet,
		"/api/v1/worklist?category=EVV_DATA&owner=agency&recoverable=true&payer=MCO&q=alvarez&minAmount=100&limit=10&offset=20",
		"", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", w.Code, w.Body)
	}
	f := s.lastFilter
	if f.Category != "EVV_DATA" {
		t.Errorf("Category = %q", f.Category)
	}
	// Case normalization is the filter's own job (store.WorklistFilter.normalize),
	// so the handler forwards the raw value; asserting that here keeps the two
	// layers from both trying to own it.
	if f.Owner != "agency" {
		t.Errorf("Owner = %q, want the raw value forwarded to the store", f.Owner)
	}
	if f.Recoverable == nil || !*f.Recoverable {
		t.Errorf("Recoverable = %v", f.Recoverable)
	}
	if f.MinAmount != 100 {
		t.Errorf("MinAmount = %v", f.MinAmount)
	}
	if f.Limit != 10 || f.Offset != 20 {
		t.Errorf("paging = %d/%d", f.Limit, f.Offset)
	}
}

func TestWorklistRejectsUnknownCategory(t *testing.T) {
	w := do(t, newTestAPI(&fakeStore{}, &fakeIngester{}), http.MethodGet,
		"/api/v1/worklist?category=NONSENSE", "", nil)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", w.Code)
	}
	var e errorBody
	_ = json.Unmarshal(w.Body.Bytes(), &e)
	if e.Error != "invalid_parameter" {
		t.Errorf("error code = %q", e.Error)
	}
}

func TestWorklistRejectsNonBooleanRecoverable(t *testing.T) {
	w := do(t, newTestAPI(&fakeStore{}, &fakeIngester{}), http.MethodGet,
		"/api/v1/worklist?recoverable=maybe", "", nil)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", w.Code)
	}
}

// The client must never see driver text, table names, or SQL. It gets a
// request id; the detail stays in the log.
func TestServerErrorsAreBounded(t *testing.T) {
	leaky := errors.New(`pq: relation "claim_adjustments" does not exist (host=10.0.0.5 user=evv password=hunter2)`)
	h := newTestAPI(&fakeStore{worklistErr: leaky}, &fakeIngester{})

	w := do(t, h, http.MethodGet, "/api/v1/worklist", "", nil)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d", w.Code)
	}
	body := w.Body.String()
	for _, leak := range []string{"pq:", "claim_adjustments", "hunter2", "10.0.0.5", "relation"} {
		if strings.Contains(body, leak) {
			t.Errorf("response leaked %q: %s", leak, body)
		}
	}
	var e errorBody
	if err := json.Unmarshal(w.Body.Bytes(), &e); err != nil {
		t.Fatal(err)
	}
	if e.RequestID == "" {
		t.Error("no request id returned; the client has no way to reference the log entry")
	}
	if w.Header().Get("X-Request-Id") != e.RequestID {
		t.Error("X-Request-Id header and body request id disagree")
	}
}

// A panic must become a 500 with the same bounded body, not a dropped
// connection and not a stack trace on the wire.
func TestPanicBecomesBoundedError(t *testing.T) {
	h := newTestAPI(&fakeStore{panicOnStat: true}, &fakeIngester{})
	w := do(t, h, http.MethodGet, "/api/v1/stats", "", nil)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", w.Code)
	}
	if strings.Contains(w.Body.String(), "on fire") {
		t.Errorf("panic message leaked to the client: %s", w.Body)
	}
}

func TestWorklistItemNotFound(t *testing.T) {
	h := newTestAPI(&fakeStore{notFound: true}, &fakeIngester{})
	w := do(t, h, http.MethodGet, "/api/v1/worklist/42", "", nil)
	if w.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", w.Code)
	}
}

func TestWorklistItemRejectsNonNumericID(t *testing.T) {
	h := newTestAPI(&fakeStore{}, &fakeIngester{})
	for _, id := range []string{"abc", "0", "-3"} {
		w := do(t, h, http.MethodGet, "/api/v1/worklist/"+id, "", nil)
		if w.Code != http.StatusBadRequest {
			t.Errorf("claimId %q gave %d, want 400", id, w.Code)
		}
	}
}

func TestDenialCodesEndpoint(t *testing.T) {
	w := do(t, newTestAPI(&fakeStore{}, &fakeIngester{}), http.MethodGet, "/api/v1/denial-codes", "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	var body struct {
		Codes []struct {
			Code            string `json:"code"`
			SuggestedAction string `json:"suggestedAction"`
		} `json:"codes"`
		Categories []struct {
			Category string `json:"category"`
			Label    string `json:"label"`
		} `json:"categories"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Codes) == 0 || len(body.Categories) == 0 {
		t.Fatal("empty catalogue response")
	}
	for _, c := range body.Codes {
		if c.SuggestedAction == "" {
			t.Errorf("code %s serialized without a suggested action", c.Code)
		}
	}
}

func TestIngestAcceptsEmptyBody(t *testing.T) {
	ing := &fakeIngester{}
	w := do(t, newTestAPI(&fakeStore{}, ing), http.MethodPost, "/api/v1/ingest", "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", w.Code, w.Body)
	}
	if ing.calls != 1 {
		t.Errorf("ingester called %d times", ing.calls)
	}
}

func TestIngestRejectsUnknownFields(t *testing.T) {
	// Silently ignoring a misspelled field means the caller thinks they set a
	// limit and they did not.
	w := do(t, newTestAPI(&fakeStore{}, &fakeIngester{}), http.MethodPost,
		"/api/v1/ingest", `{"limitt": 5}`, nil)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 for an unknown field", w.Code)
	}
}

func TestIngestValidatesLimit(t *testing.T) {
	h := newTestAPI(&fakeStore{}, &fakeIngester{})
	for _, body := range []string{`{"limit":-1}`, `{"limit":100000}`} {
		w := do(t, h, http.MethodPost, "/api/v1/ingest", body, nil)
		if w.Code != http.StatusBadRequest {
			t.Errorf("body %s gave %d, want 400", body, w.Code)
		}
	}
}

func TestIngestRejectsOverlongIdempotencyKey(t *testing.T) {
	w := do(t, newTestAPI(&fakeStore{}, &fakeIngester{}), http.MethodPost, "/api/v1/ingest", "",
		map[string]string{"Idempotency-Key": strings.Repeat("k", 200)})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", w.Code)
	}
}

func TestIngestSurfacesFailureWithoutLeaking(t *testing.T) {
	ing := &fakeIngester{err: errors.New("dial tcp 10.1.2.3:5432: connection refused")}
	w := do(t, newTestAPI(&fakeStore{}, ing), http.MethodPost, "/api/v1/ingest", "", nil)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d", w.Code)
	}
	if strings.Contains(w.Body.String(), "10.1.2.3") {
		t.Errorf("internal address leaked: %s", w.Body)
	}
}

func TestIngestNotConfigured(t *testing.T) {
	h := New(Options{Store: &fakeStore{}, Cache: cache.Disabled(quiet()), Logger: quiet()})
	w := do(t, h, http.MethodPost, "/api/v1/ingest", "", nil)
	if w.Code != http.StatusNotImplemented {
		t.Fatalf("status = %d, want 501", w.Code)
	}
}

func TestUnknownRouteIsJSON404(t *testing.T) {
	w := do(t, newTestAPI(&fakeStore{}, &fakeIngester{}), http.MethodGet, "/api/v1/nope", "", nil)
	if w.Code != http.StatusNotFound {
		t.Fatalf("status = %d", w.Code)
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("Content-Type = %q, want JSON so clients can parse the error", ct)
	}
}

func TestMethodNotAllowed(t *testing.T) {
	// Go 1.22 pattern routing answers 405 when the path matches but the method
	// does not.
	w := do(t, newTestAPI(&fakeStore{}, &fakeIngester{}), http.MethodDelete, "/api/v1/worklist", "", nil)
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", w.Code)
	}
}

func TestSecurityHeaders(t *testing.T) {
	w := do(t, newTestAPI(&fakeStore{}, &fakeIngester{}), http.MethodGet, "/healthz", "", nil)
	for h, want := range map[string]string{
		"X-Content-Type-Options": "nosniff",
		"X-Frame-Options":        "DENY",
		"Referrer-Policy":        "no-referrer",
	} {
		if got := w.Header().Get(h); got != want {
			t.Errorf("%s = %q, want %q", h, got, want)
		}
	}
}

// The CORS policy must allow exactly the configured origins. Reflecting any
// Origin back is equivalent to having no policy at all.
func TestCORSAllowsOnlyConfiguredOrigins(t *testing.T) {
	h := newTestAPI(&fakeStore{}, &fakeIngester{})

	w := do(t, h, http.MethodGet, "/healthz", "", map[string]string{"Origin": "http://localhost:4200"})
	if got := w.Header().Get("Access-Control-Allow-Origin"); got != "http://localhost:4200" {
		t.Errorf("allowed origin = %q, want the configured one", got)
	}

	w = do(t, h, http.MethodGet, "/healthz", "", map[string]string{"Origin": "https://evil.test"})
	if got := w.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Errorf("Access-Control-Allow-Origin = %q for an unlisted origin; it must be absent", got)
	}
}

func TestCORSPreflight(t *testing.T) {
	w := do(t, newTestAPI(&fakeStore{}, &fakeIngester{}), http.MethodOptions, "/api/v1/ingest", "",
		map[string]string{"Origin": "http://localhost:4200"})
	if w.Code != http.StatusNoContent {
		t.Fatalf("preflight status = %d, want 204", w.Code)
	}
	if !strings.Contains(w.Header().Get("Access-Control-Allow-Headers"), "Idempotency-Key") {
		t.Error("preflight does not permit the Idempotency-Key header the UI needs to send")
	}
}

func TestRequestIDIsPropagatedFromClient(t *testing.T) {
	w := do(t, newTestAPI(&fakeStore{}, &fakeIngester{}), http.MethodGet, "/healthz", "",
		map[string]string{"X-Request-Id": "trace-abc-123"})
	if got := w.Header().Get("X-Request-Id"); got != "trace-abc-123" {
		t.Errorf("X-Request-Id = %q, want the client's value echoed back", got)
	}
}

func TestOverlongClientRequestIDIsReplaced(t *testing.T) {
	w := do(t, newTestAPI(&fakeStore{}, &fakeIngester{}), http.MethodGet, "/healthz", "",
		map[string]string{"X-Request-Id": strings.Repeat("x", 500)})
	if got := w.Header().Get("X-Request-Id"); len(got) > 64 {
		t.Errorf("X-Request-Id length = %d; an unbounded client value must not be echoed", len(got))
	}
}

func TestVisitsMissingTimesFilterValidation(t *testing.T) {
	h := newTestAPI(&fakeStore{}, &fakeIngester{})
	if w := do(t, h, http.MethodGet, "/api/v1/visits?missingTimes=true", "", nil); w.Code != http.StatusOK {
		t.Errorf("status = %d", w.Code)
	}
	if w := do(t, h, http.MethodGet, "/api/v1/visits?missingTimes=sometimes", "", nil); w.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", w.Code)
	}
}

// ---- remittance upload ----

const miniRemittance = "ST*835*0001~CLP*AGY-1*4*100.00*0.00*0.00*MC*P1~CAS*CO*16*100.00~SE*4*0001~"

func TestRemittanceUpload(t *testing.T) {
	rem := &fakeRemitter{result: remit.Result{Claims: 1, Denied: 1, Remittances: 1}}
	h := newTestAPIWith(&fakeStore{}, &fakeIngester{}, rem)

	w := do(t, h, http.MethodPost, "/api/v1/remittances?label=march.835", miniRemittance, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", w.Code, w.Body)
	}
	if rem.calls != 1 {
		t.Errorf("remitter called %d times, want 1", rem.calls)
	}
	if rem.label != "march.835" {
		t.Errorf("label = %q, want march.835", rem.label)
	}
	// The handler must hand the file through byte-for-byte. An 835 is
	// whitespace-significant in places, so any "helpful" rewriting is a bug.
	if rem.body != miniRemittance {
		t.Errorf("body was altered in transit:\n got %q\nwant %q", rem.body, miniRemittance)
	}

	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("response is not JSON: %v", err)
	}
	if got["claims"] != float64(1) {
		t.Errorf("claims in response = %v", got["claims"])
	}
}

func TestRemittanceRejectsEmptyBody(t *testing.T) {
	h := newTestAPIWith(&fakeStore{}, &fakeIngester{}, &fakeRemitter{})
	for _, body := range []string{"", "   \n  "} {
		w := do(t, h, http.MethodPost, "/api/v1/remittances", body, nil)
		if w.Code != http.StatusBadRequest {
			t.Errorf("body %q -> %d, want 400", body, w.Code)
		}
	}
}

// A file that parses but holds no claim payments is the caller's problem, not
// a server fault, and saying so saves a support round-trip.
func TestRemittanceUnreadableFileIs422(t *testing.T) {
	tests := map[string]error{
		"no claims": remit.ErrNoClaims,
		"not EDI":   edi.ErrEmpty,
	}
	for name, err := range tests {
		t.Run(name, func(t *testing.T) {
			h := newTestAPIWith(&fakeStore{}, &fakeIngester{}, &fakeRemitter{err: err})
			w := do(t, h, http.MethodPost, "/api/v1/remittances", miniRemittance, nil)
			if w.Code != http.StatusUnprocessableEntity {
				t.Fatalf("status = %d, want 422, body %s", w.Code, w.Body)
			}
			if !strings.Contains(w.Body.String(), "unreadable_remittance") {
				t.Errorf("body = %s", w.Body)
			}
		})
	}
}

// An unexpected failure must not leak internals.
func TestRemittanceServerErrorIsBounded(t *testing.T) {
	leaky := errors.New(`pq: relation "claims" does not exist`)
	h := newTestAPIWith(&fakeStore{}, &fakeIngester{}, &fakeRemitter{err: leaky})

	w := do(t, h, http.MethodPost, "/api/v1/remittances", miniRemittance, nil)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", w.Code)
	}
	if strings.Contains(w.Body.String(), "pq:") || strings.Contains(w.Body.String(), "relation") {
		t.Errorf("driver error leaked into the response: %s", w.Body)
	}
}

func TestRemittanceNotConfigured(t *testing.T) {
	h := newTestAPI(&fakeStore{}, &fakeIngester{})
	w := do(t, h, http.MethodPost, "/api/v1/remittances", miniRemittance, nil)
	if w.Code != http.StatusNotImplemented {
		t.Fatalf("status = %d, want 501", w.Code)
	}
}

func TestRemittanceRejectsOversizeIdempotencyKey(t *testing.T) {
	h := newTestAPIWith(&fakeStore{}, &fakeIngester{}, &fakeRemitter{})
	w := do(t, h, http.MethodPost, "/api/v1/remittances", miniRemittance,
		map[string]string{"Idempotency-Key": strings.Repeat("k", 129)})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", w.Code)
	}
}

// Uploading the same remittance twice is an ordinary human mistake. Without a
// guard it would look like the agency was denied twice as much money as it was.
func TestRemittanceIsIdempotent(t *testing.T) {
	// Idempotency is a Redis behaviour, so this is an integration test. It
	// follows the same TEST_REDIS_ADDR convention as the cache package: a
	// mocked client would only assert that the keys we wrote are the keys we
	// wrote, which is exactly the bug class this guards against.
	addr := os.Getenv("TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("TEST_REDIS_ADDR not set; skipping Redis integration test")
	}
	c, err := cache.New(context.Background(), cache.Options{
		Addr: addr, DB: 15, TTL: 2 * time.Second, IdempotencyTTL: 30 * time.Second,
		Logger: quiet(), Prefix: "evvhttptest",
	})
	if err != nil {
		t.Fatalf("connect to Redis at %s: %v", addr, err)
	}
	t.Cleanup(func() {
		c.Invalidate(context.Background())
		_ = c.Close()
	})

	rem := &fakeRemitter{result: remit.Result{Claims: 1}}
	h := New(Options{
		Store: &fakeStore{}, Ingester: &fakeIngester{}, Remitter: rem,
		Cache: c, Logger: quiet(), Version: "test",
	})

	hdr := map[string]string{"Idempotency-Key": "upload-1"}
	if w := do(t, h, http.MethodPost, "/api/v1/remittances", miniRemittance, hdr); w.Code != http.StatusOK {
		t.Fatalf("first upload = %d, body %s", w.Code, w.Body)
	}

	w := do(t, h, http.MethodPost, "/api/v1/remittances", miniRemittance, hdr)
	if w.Code != http.StatusOK {
		t.Fatalf("replay = %d", w.Code)
	}
	if w.Header().Get("Idempotent-Replay") != "true" {
		t.Error("second upload should have replayed the stored response")
	}
	if rem.calls != 1 {
		t.Errorf("remitter ran %d times, want 1 — the file must not be ingested twice", rem.calls)
	}

	// Same key, a different file: replaying would report the wrong result.
	other := strings.Replace(miniRemittance, "AGY-1", "AGY-2", 1)
	if w := do(t, h, http.MethodPost, "/api/v1/remittances", other, hdr); w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("key reuse with a different file = %d, want 422", w.Code)
	}
}
