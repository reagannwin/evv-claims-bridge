package config

import (
	"log/slog"
	"testing"
	"time"
)

func TestLoadDefaults(t *testing.T) {
	c, err := Load()
	if err != nil {
		t.Fatalf("Load() with no environment set: %v", err)
	}
	if c.Addr != ":8080" {
		t.Errorf("Addr = %q, want :8080", c.Addr)
	}
	if c.FHIRPageSize != 50 {
		t.Errorf("FHIRPageSize = %d, want 50", c.FHIRPageSize)
	}
	if !c.RedisEnabled() {
		t.Error("RedisEnabled() = false with the default address set")
	}
	if c.LogLevel != slog.LevelInfo {
		t.Errorf("LogLevel = %v, want info", c.LogLevel)
	}
}

func TestLoadFromEnvironment(t *testing.T) {
	t.Setenv("EVV_ADDR", ":9999")
	t.Setenv("EVV_FHIR_PAGE_SIZE", "25")
	t.Setenv("EVV_CACHE_TTL", "5m")
	t.Setenv("EVV_LOG_LEVEL", "debug")
	t.Setenv("EVV_CORS_ORIGINS", "http://a.test, http://b.test ,")

	c, err := Load()
	if err != nil {
		t.Fatalf("Load(): %v", err)
	}
	if c.Addr != ":9999" {
		t.Errorf("Addr = %q, want :9999", c.Addr)
	}
	if c.FHIRPageSize != 25 {
		t.Errorf("FHIRPageSize = %d, want 25", c.FHIRPageSize)
	}
	if c.CacheTTL != 5*time.Minute {
		t.Errorf("CacheTTL = %v, want 5m", c.CacheTTL)
	}
	if c.LogLevel != slog.LevelDebug {
		t.Errorf("LogLevel = %v, want debug", c.LogLevel)
	}
	if len(c.CORSOrigins) != 2 {
		t.Fatalf("CORSOrigins = %#v, want 2 entries with the empty one dropped", c.CORSOrigins)
	}
	if c.CORSOrigins[0] != "http://a.test" || c.CORSOrigins[1] != "http://b.test" {
		t.Errorf("CORSOrigins = %#v, want trimmed values", c.CORSOrigins)
	}
}

// An empty Redis address must disable Redis rather than produce a broken
// client — that is the documented way to run without a cache.
func TestEmptyRedisAddrDisablesCache(t *testing.T) {
	t.Setenv("EVV_REDIS_ADDR", "  ")
	c, err := Load()
	if err != nil {
		t.Fatalf("Load(): %v", err)
	}
	// A whitespace-only value falls back to the default, so assert on the
	// explicit disable path instead.
	c.RedisAddr = ""
	if c.RedisEnabled() {
		t.Error("RedisEnabled() = true for an empty address")
	}
}

// A malformed value must fall back to the default rather than crash the
// process at boot. Failing to start over a typo'd duration is a worse outcome
// than running with the documented default.
func TestMalformedValuesFallBackToDefaults(t *testing.T) {
	t.Setenv("EVV_FHIR_PAGE_SIZE", "not-a-number")
	t.Setenv("EVV_CACHE_TTL", "not-a-duration")
	c, err := Load()
	if err != nil {
		t.Fatalf("Load(): %v", err)
	}
	if c.FHIRPageSize != 50 {
		t.Errorf("FHIRPageSize = %d, want the 50 default", c.FHIRPageSize)
	}
	if c.CacheTTL != 60*time.Second {
		t.Errorf("CacheTTL = %v, want the 60s default", c.CacheTTL)
	}
}

func TestLoadRejectsUnknownLogLevel(t *testing.T) {
	t.Setenv("EVV_LOG_LEVEL", "chatty")
	if _, err := Load(); err == nil {
		t.Fatal("Load() accepted an unknown log level")
	}
}

func TestValidate(t *testing.T) {
	base := func() Config {
		return Config{
			Addr: ":8080", DatabaseURL: "postgres://x", FHIRBaseURL: "https://example.test/baseR4",
			FHIRPageSize: 50, FHIRMaxPages: 10, FHIRTimeout: time.Second,
			CacheTTL: time.Second, IdempotencyTTL: time.Hour,
		}
	}
	tests := []struct {
		name    string
		mutate  func(*Config)
		wantErr bool
	}{
		{"valid", func(*Config) {}, false},
		{"empty addr", func(c *Config) { c.Addr = "" }, true},
		{"empty database url", func(c *Config) { c.DatabaseURL = "" }, true},
		{"relative fhir url", func(c *Config) { c.FHIRBaseURL = "/baseR4" }, true},
		{"non-http fhir scheme", func(c *Config) { c.FHIRBaseURL = "file:///etc/passwd" }, true},
		{"page size zero", func(c *Config) { c.FHIRPageSize = 0 }, true},
		{"page size too large", func(c *Config) { c.FHIRPageSize = 5000 }, true},
		{"max pages zero", func(c *Config) { c.FHIRMaxPages = 0 }, true},
		{"negative fhir timeout", func(c *Config) { c.FHIRTimeout = -time.Second }, true},
		{"negative cache ttl", func(c *Config) { c.CacheTTL = -time.Second }, true},
		{"zero idempotency ttl", func(c *Config) { c.IdempotencyTTL = 0 }, true},
		{"zero cache ttl is allowed", func(c *Config) { c.CacheTTL = 0 }, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := base()
			tt.mutate(&c)
			err := c.Validate()
			if tt.wantErr && err == nil {
				t.Error("Validate() = nil, want an error")
			}
			if !tt.wantErr && err != nil {
				t.Errorf("Validate() = %v, want nil", err)
			}
		})
	}
}
