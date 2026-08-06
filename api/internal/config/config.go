// Package config loads and validates service configuration from the environment.
//
// Every knob has a safe default so the service starts with no configuration at
// all in development. Anything that must not have a default (there is nothing
// today, but there will be once real credentials appear) should be validated in
// Validate rather than silently defaulted.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config is the fully-resolved runtime configuration.
type Config struct {
	// Addr is the TCP address the HTTP server binds to.
	Addr string
	// DatabaseURL is a lib/pq-compatible PostgreSQL connection string.
	DatabaseURL string
	// RedisAddr is host:port for Redis. Empty disables Redis entirely: the
	// service still runs, but idempotency replay and caching become no-ops.
	RedisAddr string
	// RedisDB selects the Redis logical database.
	RedisDB int
	// FHIRBaseURL is the R4 base of the upstream FHIR server.
	FHIRBaseURL string
	// FHIRPageSize is the _count parameter used on searches.
	FHIRPageSize int
	// FHIRMaxPages caps how many pages a single ingest run will follow. This is
	// a deliberate ceiling: the public HAPI test server holds far more data than
	// this project needs, and an unbounded walk is how you accidentally DoS a
	// free service.
	FHIRMaxPages int
	// FHIRTimeout bounds a single upstream HTTP request.
	FHIRTimeout time.Duration
	// CacheTTL is how long derived read models (worklist, stats) stay cached.
	CacheTTL time.Duration
	// IdempotencyTTL is how long a completed POST response is replayable.
	IdempotencyTTL time.Duration
	// CORSOrigins are the browser origins allowed to call the API.
	CORSOrigins []string
	// LogLevel controls slog verbosity.
	LogLevel slog.Level
	// ShutdownGrace is how long in-flight requests get after SIGTERM.
	ShutdownGrace time.Duration
}

// Load reads configuration from the environment and validates it.
func Load() (Config, error) {
	c := Config{
		Addr:           env("EVV_ADDR", ":8080"),
		DatabaseURL:    env("EVV_DATABASE_URL", "postgres://postgres:postgres@localhost:5432/evv?sslmode=disable"),
		RedisAddr:      env("EVV_REDIS_ADDR", "localhost:6379"),
		RedisDB:        envInt("EVV_REDIS_DB", 0),
		FHIRBaseURL:    env("EVV_FHIR_BASE_URL", "https://hapi.fhir.org/baseR4"),
		FHIRPageSize:   envInt("EVV_FHIR_PAGE_SIZE", 50),
		FHIRMaxPages:   envInt("EVV_FHIR_MAX_PAGES", 10),
		FHIRTimeout:    envDuration("EVV_FHIR_TIMEOUT", 30*time.Second),
		CacheTTL:       envDuration("EVV_CACHE_TTL", 60*time.Second),
		IdempotencyTTL: envDuration("EVV_IDEMPOTENCY_TTL", 24*time.Hour),
		CORSOrigins:    envList("EVV_CORS_ORIGINS", []string{"http://localhost:4200"}),
		ShutdownGrace:  envDuration("EVV_SHUTDOWN_GRACE", 15*time.Second),
	}

	lvl, err := parseLevel(env("EVV_LOG_LEVEL", "info"))
	if err != nil {
		return Config{}, err
	}
	c.LogLevel = lvl

	if err := c.Validate(); err != nil {
		return Config{}, err
	}
	return c, nil
}

// Validate reports the first configuration problem it finds.
func (c Config) Validate() error {
	if strings.TrimSpace(c.Addr) == "" {
		return errors.New("config: EVV_ADDR must not be empty")
	}
	if strings.TrimSpace(c.DatabaseURL) == "" {
		return errors.New("config: EVV_DATABASE_URL must not be empty")
	}
	u, err := url.Parse(c.FHIRBaseURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return fmt.Errorf("config: EVV_FHIR_BASE_URL %q is not an absolute URL", c.FHIRBaseURL)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("config: EVV_FHIR_BASE_URL scheme %q must be http or https", u.Scheme)
	}
	if c.FHIRPageSize < 1 || c.FHIRPageSize > 500 {
		return fmt.Errorf("config: EVV_FHIR_PAGE_SIZE %d out of range 1..500", c.FHIRPageSize)
	}
	if c.FHIRMaxPages < 1 || c.FHIRMaxPages > 1000 {
		return fmt.Errorf("config: EVV_FHIR_MAX_PAGES %d out of range 1..1000", c.FHIRMaxPages)
	}
	if c.FHIRTimeout <= 0 {
		return errors.New("config: EVV_FHIR_TIMEOUT must be positive")
	}
	if c.CacheTTL < 0 {
		return errors.New("config: EVV_CACHE_TTL must not be negative")
	}
	if c.IdempotencyTTL <= 0 {
		return errors.New("config: EVV_IDEMPOTENCY_TTL must be positive")
	}
	return nil
}

// RedisEnabled reports whether a Redis address was configured.
func (c Config) RedisEnabled() bool { return strings.TrimSpace(c.RedisAddr) != "" }

func env(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return def
}

func envInt(key string, def int) int {
	v, ok := os.LookupEnv(key)
	if !ok {
		return def
	}
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil {
		return def
	}
	return n
}

func envDuration(key string, def time.Duration) time.Duration {
	v, ok := os.LookupEnv(key)
	if !ok {
		return def
	}
	d, err := time.ParseDuration(strings.TrimSpace(v))
	if err != nil {
		return def
	}
	return d
}

func envList(key string, def []string) []string {
	v, ok := os.LookupEnv(key)
	if !ok || strings.TrimSpace(v) == "" {
		return def
	}
	parts := strings.Split(v, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return def
	}
	return out
}

func parseLevel(s string) (slog.Level, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug":
		return slog.LevelDebug, nil
	case "info":
		return slog.LevelInfo, nil
	case "warn", "warning":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return 0, fmt.Errorf("config: unknown EVV_LOG_LEVEL %q", s)
	}
}
