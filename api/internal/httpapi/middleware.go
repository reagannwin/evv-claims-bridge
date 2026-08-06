package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

type ctxKey int

const requestIDKey ctxKey = iota

// RequestID reads the request id attached by the middleware.
func RequestID(ctx context.Context) string {
	if v, ok := ctx.Value(requestIDKey).(string); ok {
		return v
	}
	return ""
}

func newRequestID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "unknown"
	}
	return hex.EncodeToString(b[:])
}

// withRequestID assigns or propagates a request id and echoes it in the response.
func withRequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimSpace(r.Header.Get("X-Request-Id"))
		if id == "" || len(id) > 64 {
			id = newRequestID()
		}
		w.Header().Set("X-Request-Id", id)
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), requestIDKey, id)))
	})
}

// statusRecorder captures the status code and byte count for access logging.
type statusRecorder struct {
	http.ResponseWriter
	status int
	bytes  int
}

func (s *statusRecorder) WriteHeader(code int) {
	if s.status == 0 {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	n, err := s.ResponseWriter.Write(b)
	s.bytes += n
	return n, err
}

// withLogging emits one structured line per request.
func withLogging(log *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			rec := &statusRecorder{ResponseWriter: w}
			next.ServeHTTP(rec, r)
			if rec.status == 0 {
				rec.status = http.StatusOK
			}
			level := slog.LevelInfo
			if rec.status >= 500 {
				level = slog.LevelError
			} else if rec.status >= 400 {
				level = slog.LevelWarn
			}
			log.Log(r.Context(), level, "http request",
				"method", r.Method,
				"path", r.URL.Path,
				"status", rec.status,
				"bytes", rec.bytes,
				"durationMs", time.Since(start).Milliseconds(),
				"requestId", RequestID(r.Context()),
			)
		})
	}
}

// withRecovery converts a panic into a 500 rather than a dropped connection.
func withRecovery(log *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				if rec := recover(); rec != nil {
					log.Error("http: panic recovered",
						"err", rec, "path", r.URL.Path, "requestId", RequestID(r.Context()))
					// Deliberately generic: a panic message can carry
					// connection strings, row contents, or stack detail. The
					// request id is the bridge to the server log.
					writeError(w, r, http.StatusInternalServerError,
						"internal_error", "An unexpected error occurred.")
				}
			}()
			next.ServeHTTP(w, r)
		})
	}
}

// withCORS allows the configured browser origins. Origins are matched exactly;
// there is no wildcard and no reflection of arbitrary Origin headers, because
// reflecting Origin is how a CORS policy becomes no CORS policy.
func withCORS(origins []string) func(http.Handler) http.Handler {
	allowed := make(map[string]bool, len(origins))
	for _, o := range origins {
		allowed[strings.TrimRight(strings.TrimSpace(o), "/")] = true
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			origin := strings.TrimRight(r.Header.Get("Origin"), "/")
			if origin != "" && allowed[origin] {
				h := w.Header()
				h.Set("Access-Control-Allow-Origin", origin)
				h.Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
				h.Set("Access-Control-Allow-Headers", "Content-Type, Idempotency-Key, X-Request-Id")
				h.Set("Access-Control-Expose-Headers", "X-Request-Id, Idempotent-Replay")
				h.Set("Access-Control-Max-Age", "600")
				h.Add("Vary", "Origin")
			}
			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// withSecurityHeaders sets the headers that cost nothing and close real holes.
func withSecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

// jsonErrWriter rewrites the standard library's plain-text 404 and 405 bodies
// as JSON.
//
// ServeMux generates those two responses itself — a 405 in particular is
// produced by Go 1.22 pattern routing when the path matches but the method does
// not, and there is no hook to customize it. Registering a catch-all "/" route
// would give us a JSON 404 but would also swallow the 405, turning "wrong
// method" into "no such endpoint". Intercepting the write is the way to keep
// both the correct status code and a machine-readable body.
//
// Handler-generated 404s (a claim id that does not exist) already set a JSON
// content type before writing, and are passed through untouched.
type jsonErrWriter struct {
	http.ResponseWriter
	req         *http.Request
	status      int
	intercepted bool
}

func (w *jsonErrWriter) WriteHeader(code int) {
	w.status = code
	if (code == http.StatusNotFound || code == http.StatusMethodNotAllowed) &&
		!strings.HasPrefix(w.ResponseWriter.Header().Get("Content-Type"), "application/json") {
		w.intercepted = true
		return
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *jsonErrWriter) Write(b []byte) (int, error) {
	if w.intercepted {
		return len(b), nil // discard the stdlib's plain-text body
	}
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *jsonErrWriter) flush() {
	if !w.intercepted {
		return
	}
	code, msg := "not_found", "No route matches "+w.req.Method+" "+w.req.URL.Path
	if w.status == http.StatusMethodNotAllowed {
		code = "method_not_allowed"
		msg = w.req.Method + " is not allowed on " + w.req.URL.Path
		if allow := w.ResponseWriter.Header().Get("Allow"); allow != "" {
			msg += "; try " + allow
		}
	}
	w.ResponseWriter.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.ResponseWriter.WriteHeader(w.status)
	_ = writeErrorBody(w.ResponseWriter, RequestID(w.req.Context()), code, msg)
}

func withJSONErrors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		jw := &jsonErrWriter{ResponseWriter: w, req: r}
		next.ServeHTTP(jw, r)
		jw.flush()
	})
}

// chain applies middleware so the first listed is the outermost.
func chain(h http.Handler, mw ...func(http.Handler) http.Handler) http.Handler {
	for i := len(mw) - 1; i >= 0; i-- {
		h = mw[i](h)
	}
	return h
}
