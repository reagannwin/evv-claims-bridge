package fhir

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func quietLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestNewRejectsBadBaseURL(t *testing.T) {
	for _, in := range []string{"", "not-a-url", "/relative/path"} {
		if _, err := New(in); err == nil {
			t.Errorf("New(%q) = nil error, want a rejection", in)
		}
	}
	c, err := New("  https://example.test/baseR4  ")
	if err != nil {
		t.Fatalf("New with surrounding whitespace: %v", err)
	}
	if c.BaseURL() != "https://example.test/baseR4" {
		t.Errorf("BaseURL() = %q", c.BaseURL())
	}
}

func TestSearchSendsCountAndAcceptHeader(t *testing.T) {
	var gotPath, gotCount, gotAccept string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotCount = r.URL.Query().Get("_count")
		gotAccept = r.Header.Get("Accept")
		_, _ = io.WriteString(w, `{"resourceType":"Bundle","type":"searchset","entry":[]}`)
	}))
	defer srv.Close()

	c, err := New(srv.URL+"/baseR4", WithPageSize(37), WithLogger(quietLogger()))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Search(context.Background(), "Patient", nil); err != nil {
		t.Fatalf("Search: %v", err)
	}
	if gotPath != "/baseR4/Patient" {
		t.Errorf("path = %q, want /baseR4/Patient", gotPath)
	}
	if gotCount != "37" {
		t.Errorf("_count = %q, want the configured page size", gotCount)
	}
	if gotAccept != "application/fhir+json" {
		t.Errorf("Accept = %q", gotAccept)
	}
}

func TestSearchRejectsEmptyResourceType(t *testing.T) {
	c, _ := New("https://example.test/baseR4")
	if _, err := c.Search(context.Background(), "  ", nil); err == nil {
		t.Fatal("Search with an empty resource type should error")
	}
}

func TestSearchAllFollowsNextLinks(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("page") {
		case "", "1":
			fmt.Fprintf(w, `{"resourceType":"Bundle","link":[{"relation":"next","url":%q}],
				"entry":[{"resource":{"resourceType":"Patient","id":"p1"}}]}`, srv.URL+"/baseR4/Patient?page=2")
		case "2":
			fmt.Fprintf(w, `{"resourceType":"Bundle","link":[{"relation":"next","url":%q}],
				"entry":[{"resource":{"resourceType":"Patient","id":"p2"}}]}`, srv.URL+"/baseR4/Patient?page=3")
		default:
			_, _ = io.WriteString(w, `{"resourceType":"Bundle","entry":[{"resource":{"resourceType":"Patient","id":"p3"}}]}`)
		}
	}))
	defer srv.Close()

	c, err := New(srv.URL+"/baseR4", WithMaxPages(10), WithLogger(quietLogger()))
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	err = c.SearchAll(context.Background(), "Patient", nil, func(e BundleEntry) error {
		ids = append(ids, ResourceType(e.Resource)+"/"+idOf(e))
		return nil
	})
	if err != nil {
		t.Fatalf("SearchAll: %v", err)
	}
	if len(ids) != 3 {
		t.Fatalf("collected %v, want 3 entries across 3 pages", ids)
	}
}

// The page cap is a safety limit against an unbounded walk of a public server.
// If it stops working, an ingest can run until something else breaks.
func TestSearchAllStopsAtMaxPages(t *testing.T) {
	var requests int32
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&requests, 1)
		// Always advertise another page: an infinite result set.
		fmt.Fprintf(w, `{"resourceType":"Bundle","link":[{"relation":"next","url":%q}],
			"entry":[{"resource":{"resourceType":"Patient","id":"p"}}]}`, srv.URL+"/baseR4/Patient?page=x")
	}))
	defer srv.Close()

	c, _ := New(srv.URL+"/baseR4", WithMaxPages(3), WithLogger(quietLogger()))
	count := 0
	if err := c.SearchAll(context.Background(), "Patient", nil, func(BundleEntry) error {
		count++
		return nil
	}); err != nil {
		t.Fatalf("SearchAll: %v", err)
	}
	if count != 3 {
		t.Errorf("walked %d entries, want exactly 3 (one per capped page)", count)
	}
	if got := atomic.LoadInt32(&requests); got != 3 {
		t.Errorf("made %d requests, want 3", got)
	}
}

func TestSearchAllPropagatesCallbackError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"resourceType":"Bundle","entry":[
			{"resource":{"resourceType":"Patient","id":"p1"}},
			{"resource":{"resourceType":"Patient","id":"p2"}}]}`)
	}))
	defer srv.Close()

	c, _ := New(srv.URL+"/baseR4", WithLogger(quietLogger()))
	sentinel := errors.New("stop")
	seen := 0
	err := c.SearchAll(context.Background(), "Patient", nil, func(BundleEntry) error {
		seen++
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("err = %v, want the callback's error", err)
	}
	if seen != 1 {
		t.Errorf("callback ran %d times, want 1 — the walk must stop on the first error", seen)
	}
}

func TestRetriesOn503ThenSucceeds(t *testing.T) {
	var attempts int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&attempts, 1) < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, "upstream is unhappy")
			return
		}
		_, _ = io.WriteString(w, `{"resourceType":"Bundle","entry":[]}`)
	}))
	defer srv.Close()

	c, _ := New(srv.URL+"/baseR4", WithRetry(3, time.Millisecond), WithLogger(quietLogger()))
	if _, err := c.Search(context.Background(), "Patient", nil); err != nil {
		t.Fatalf("Search: %v", err)
	}
	if got := atomic.LoadInt32(&attempts); got != 3 {
		t.Errorf("attempts = %d, want 3", got)
	}
}

func TestRetriesOn429(t *testing.T) {
	var attempts int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&attempts, 1) == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = io.WriteString(w, `{"resourceType":"Bundle","entry":[]}`)
	}))
	defer srv.Close()

	c, _ := New(srv.URL+"/baseR4", WithRetry(2, time.Millisecond), WithLogger(quietLogger()))
	if _, err := c.Search(context.Background(), "Patient", nil); err != nil {
		t.Fatalf("Search: %v", err)
	}
	if got := atomic.LoadInt32(&attempts); got != 2 {
		t.Errorf("attempts = %d, want 2 — 429 must be retried", got)
	}
}

// A 404 is a client error: retrying it just wastes the upstream's time.
func TestDoesNotRetry404(t *testing.T) {
	var attempts int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&attempts, 1)
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"resourceType":"OperationOutcome"}`)
	}))
	defer srv.Close()

	c, _ := New(srv.URL+"/baseR4", WithRetry(3, time.Millisecond), WithLogger(quietLogger()))
	_, err := c.Search(context.Background(), "Patient", nil)
	var se *StatusError
	if !errors.As(err, &se) {
		t.Fatalf("err = %v, want a *StatusError", err)
	}
	if se.StatusCode != http.StatusNotFound {
		t.Errorf("StatusCode = %d", se.StatusCode)
	}
	if se.Retryable() {
		t.Error("Retryable() = true for 404")
	}
	if got := atomic.LoadInt32(&attempts); got != 1 {
		t.Errorf("attempts = %d, want 1", got)
	}
}

// Error bodies are truncated so a large upstream error page cannot flood the
// log through the wrapped error string.
func TestStatusErrorTruncatesBody(t *testing.T) {
	e := &StatusError{StatusCode: 500, URL: "http://x", Body: strings.Repeat("a", 5000)}
	if len(e.Error()) > 400 {
		t.Errorf("error string is %d chars; it should be truncated", len(e.Error()))
	}
}

func TestRespectsContextCancellation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(500 * time.Millisecond)
		_, _ = io.WriteString(w, `{"resourceType":"Bundle","entry":[]}`)
	}))
	defer srv.Close()

	c, _ := New(srv.URL+"/baseR4", WithLogger(quietLogger()))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := c.Search(ctx, "Patient", nil); err == nil {
		t.Fatal("Search should fail when the context expires")
	}
}

func TestMalformedBundleIsAnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"resourceType":"Bundle", this is not json}`)
	}))
	defer srv.Close()

	c, _ := New(srv.URL+"/baseR4", WithLogger(quietLogger()))
	if _, err := c.Search(context.Background(), "Patient", nil); err == nil {
		t.Fatal("a malformed bundle should be reported, not swallowed")
	}
}

func TestCallerParamsArePreserved(t *testing.T) {
	var gotQuery url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.Query()
		_, _ = io.WriteString(w, `{"resourceType":"Bundle","entry":[]}`)
	}))
	defer srv.Close()

	c, _ := New(srv.URL+"/baseR4", WithPageSize(50), WithLogger(quietLogger()))
	params := url.Values{}
	params.Set("_count", "5")
	params.Set("status", "active")
	if _, err := c.Search(context.Background(), "Claim", params); err != nil {
		t.Fatal(err)
	}
	if gotQuery.Get("_count") != "5" {
		t.Errorf("_count = %q, want the caller's 5 to win over the default", gotQuery.Get("_count"))
	}
	if gotQuery.Get("status") != "active" {
		t.Errorf("status = %q", gotQuery.Get("status"))
	}
}

func idOf(e BundleEntry) string {
	var probe struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(e.Resource, &probe)
	return probe.ID
}
