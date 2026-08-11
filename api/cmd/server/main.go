// Command server runs the evv-claims-bridge API.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/reagannguyen/evv-claims-bridge/api/internal/cache"
	"github.com/reagannguyen/evv-claims-bridge/api/internal/config"
	"github.com/reagannguyen/evv-claims-bridge/api/internal/fhir"
	"github.com/reagannguyen/evv-claims-bridge/api/internal/httpapi"
	"github.com/reagannguyen/evv-claims-bridge/api/internal/ingest"
	"github.com/reagannguyen/evv-claims-bridge/api/internal/remit"
	"github.com/reagannguyen/evv-claims-bridge/api/internal/store"
)

// version is overridden at build time:
//
//	go build -ldflags "-X main.version=$(git rev-parse --short HEAD)"
var version = "dev"

func main() {
	migrateOnly := flag.Bool("migrate-only", false, "apply migrations and exit")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()

	if *showVersion {
		fmt.Println(version)
		return
	}

	if err := run(*migrateOnly); err != nil {
		slog.Default().Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run(migrateOnly bool) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}

	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: cfg.LogLevel}))
	slog.SetDefault(log)
	log.Info("starting evv-claims-bridge",
		"version", version, "addr", cfg.Addr, "fhirBase", cfg.FHIRBaseURL,
		"redis", cfg.RedisEnabled())

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	db, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()

	if err := db.Migrate(ctx); err != nil {
		return err
	}
	log.Info("migrations applied")

	if migrateOnly {
		return nil
	}

	// Re-derive denial metadata and foreign keys on boot so a catalogue change
	// takes effect at deploy time rather than at the next ingest.
	if err := db.RefreshDerived(ctx); err != nil {
		log.Warn("could not refresh derived data at startup", "err", err)
	}

	var c *cache.Cache
	if cfg.RedisEnabled() {
		c, err = cache.New(ctx, cache.Options{
			Addr:           cfg.RedisAddr,
			DB:             cfg.RedisDB,
			TTL:            cfg.CacheTTL,
			IdempotencyTTL: cfg.IdempotencyTTL,
			Logger:         log,
		})
		if err != nil {
			// Redis is an accelerator, not a dependency. Refusing to boot
			// without it would turn a cache outage into a service outage.
			log.Warn("redis unavailable, continuing without cache or idempotency replay", "err", err)
			c = cache.Disabled(log)
		}
	} else {
		c = cache.Disabled(log)
	}
	defer func() { _ = c.Close() }()

	fhirClient, err := fhir.New(cfg.FHIRBaseURL,
		fhir.WithHTTPClient(&http.Client{Timeout: cfg.FHIRTimeout}),
		fhir.WithPageSize(cfg.FHIRPageSize),
		fhir.WithMaxPages(cfg.FHIRMaxPages),
		fhir.WithLogger(log),
	)
	if err != nil {
		return err
	}

	handler := httpapi.New(httpapi.Options{
		Store:       db,
		Ingester:    ingest.New(fhirClient, db, log),
		Remitter:    remit.New(db, log),
		Cache:       c,
		Logger:      log,
		Version:     version,
		CORSOrigins: cfg.CORSOrigins,
	})

	srv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		// Generous: an ingest run against a slow upstream is a legitimately
		// long request.
		WriteTimeout: 5 * time.Minute,
		IdleTimeout:  120 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Info("http server listening", "addr", cfg.Addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case err := <-errCh:
		return fmt.Errorf("http server: %w", err)
	case <-ctx.Done():
		log.Info("shutdown signal received", "grace", cfg.ShutdownGrace)
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownGrace)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("graceful shutdown: %w", err)
	}
	log.Info("stopped cleanly")
	return nil
}
