package fhir

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Client is a read-only FHIR R4 search client.
//
// It is deliberately narrow: search with parameters, follow paging links, hand
// each raw entry to a callback. There is no write path, because this service
// never writes to the upstream server, and an API surface that cannot write
// cannot accidentally write.
type Client struct {
	base     *url.URL
	hc       *http.Client
	pageSize int
	maxPages int
	log      *slog.Logger
	// maxRetries bounds retries on 429 and 5xx responses.
	maxRetries int
	// retryBase is the first backoff interval; it doubles per attempt.
	retryBase time.Duration
}

// Option configures a Client.
type Option func(*Client)

// WithHTTPClient overrides the HTTP client (used in tests).
func WithHTTPClient(hc *http.Client) Option { return func(c *Client) { c.hc = hc } }

// WithPageSize sets the _count search parameter.
func WithPageSize(n int) Option {
	return func(c *Client) {
		if n > 0 {
			c.pageSize = n
		}
	}
}

// WithMaxPages caps how many pages SearchAll will follow.
func WithMaxPages(n int) Option {
	return func(c *Client) {
		if n > 0 {
			c.maxPages = n
		}
	}
}

// WithLogger sets the logger.
func WithLogger(l *slog.Logger) Option { return func(c *Client) { c.log = l } }

// WithRetry configures retry behaviour on 429/5xx.
func WithRetry(attempts int, base time.Duration) Option {
	return func(c *Client) {
		if attempts >= 0 {
			c.maxRetries = attempts
		}
		if base > 0 {
			c.retryBase = base
		}
	}
}

// New builds a Client against a FHIR R4 base URL.
func New(baseURL string, opts ...Option) (*Client, error) {
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil {
		return nil, fmt.Errorf("fhir: parse base url: %w", err)
	}
	if u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("fhir: base url %q must be absolute", baseURL)
	}
	c := &Client{
		base:       u,
		hc:         &http.Client{Timeout: 30 * time.Second},
		pageSize:   50,
		maxPages:   10,
		log:        slog.Default(),
		maxRetries: 2,
		retryBase:  250 * time.Millisecond,
	}
	for _, o := range opts {
		o(c)
	}
	return c, nil
}

// BaseURL returns the configured base.
func (c *Client) BaseURL() string { return c.base.String() }

// StatusError is returned for non-2xx responses.
type StatusError struct {
	StatusCode int
	URL        string
	Body       string
}

func (e *StatusError) Error() string {
	body := e.Body
	if len(body) > 200 {
		body = body[:200] + "…"
	}
	return fmt.Sprintf("fhir: %s returned %d: %s", e.URL, e.StatusCode, body)
}

// Retryable reports whether the status is worth retrying.
func (e *StatusError) Retryable() bool {
	return e.StatusCode == http.StatusTooManyRequests || e.StatusCode >= 500
}

// Search performs one search request and returns the bundle.
func (c *Client) Search(ctx context.Context, resourceType string, params url.Values) (*Bundle, error) {
	if strings.TrimSpace(resourceType) == "" {
		return nil, errors.New("fhir: resourceType must not be empty")
	}
	q := url.Values{}
	for k, vs := range params {
		for _, v := range vs {
			q.Add(k, v)
		}
	}
	if q.Get("_count") == "" {
		q.Set("_count", strconv.Itoa(c.pageSize))
	}
	u := *c.base
	u.Path = strings.TrimRight(u.Path, "/") + "/" + strings.TrimLeft(resourceType, "/")
	u.RawQuery = q.Encode()
	return c.get(ctx, u.String())
}

// SearchAll walks every page of a search, invoking fn for each entry. It stops
// at maxPages, at the end of the result set, or at the first error from fn.
//
// The page cap is not a nicety: without it, a search against a public test
// server with a permissive query walks until something breaks.
func (c *Client) SearchAll(ctx context.Context, resourceType string, params url.Values, fn func(BundleEntry) error) error {
	bundle, err := c.Search(ctx, resourceType, params)
	if err != nil {
		return err
	}
	pages := 0
	for {
		pages++
		for _, e := range bundle.Entry {
			if len(e.Resource) == 0 {
				continue
			}
			if err := fn(e); err != nil {
				return err
			}
		}
		next := bundle.NextURL()
		if next == "" || pages >= c.maxPages {
			if next != "" {
				c.log.Warn("fhir: page cap reached, stopping walk",
					"resourceType", resourceType, "maxPages", c.maxPages)
			}
			return nil
		}
		if bundle, err = c.get(ctx, next); err != nil {
			return err
		}
	}
}

func (c *Client) get(ctx context.Context, rawURL string) (*Bundle, error) {
	var lastErr error
	for attempt := 0; attempt <= c.maxRetries; attempt++ {
		if attempt > 0 {
			delay := c.retryBase << (attempt - 1)
			c.log.Debug("fhir: retrying", "url", rawURL, "attempt", attempt, "delay", delay)
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(delay):
			}
		}
		bundle, err := c.doGet(ctx, rawURL)
		if err == nil {
			return bundle, nil
		}
		lastErr = err
		var se *StatusError
		if errors.As(err, &se) && se.Retryable() {
			continue
		}
		// Context cancellation and decode errors are not worth retrying.
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	return nil, lastErr
}

func (c *Client) doGet(ctx context.Context, rawURL string) (*Bundle, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, fmt.Errorf("fhir: build request: %w", err)
	}
	req.Header.Set("Accept", "application/fhir+json")
	req.Header.Set("User-Agent", "evv-claims-bridge/1.0 (+https://github.com/reagannguyen/evv-claims-bridge)")

	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fhir: GET %s: %w", rawURL, err)
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		_ = resp.Body.Close()
	}()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, &StatusError{StatusCode: resp.StatusCode, URL: rawURL, Body: string(body)}
	}

	// 32 MiB ceiling: a FHIR page should never approach this, and an unbounded
	// ReadAll on a remote server is an availability bug waiting to happen.
	data, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, fmt.Errorf("fhir: read body: %w", err)
	}
	var b Bundle
	if err := json.Unmarshal(data, &b); err != nil {
		return nil, fmt.Errorf("fhir: decode bundle from %s: %w", rawURL, err)
	}
	return &b, nil
}
