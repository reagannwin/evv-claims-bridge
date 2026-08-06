package cache

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"testing"
	"time"
)

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// ---- disabled-cache behaviour (no Redis required) ----
//
// These matter as much as the integration tests: the service is designed to
// keep answering correctly when Redis is gone, and "correctly" here means every
// cache call is a miss and every idempotency call waves the request through.

func TestDisabledCacheIsAlwaysAMiss(t *testing.T) {
	c := Disabled(quiet())
	if c.Enabled() {
		t.Fatal("Enabled() = true for a disabled cache")
	}
	var dst map[string]string
	if c.GetJSON(context.Background(), "k", &dst) {
		t.Error("GetJSON returned a hit from a disabled cache")
	}
	c.SetJSON(context.Background(), "k", map[string]string{"a": "b"})
	if c.GetJSON(context.Background(), "k", &dst) {
		t.Error("a disabled cache stored something")
	}
	if err := c.Ping(context.Background()); err != nil {
		t.Errorf("Ping() = %v; a disabled cache is healthy by definition", err)
	}
	if err := c.Close(); err != nil {
		t.Errorf("Close() = %v", err)
	}
	c.Invalidate(context.Background()) // must not panic
}

func TestDisabledCacheSkipsIdempotency(t *testing.T) {
	c := Disabled(quiet())
	rec, err := c.Begin(context.Background(), "key-1", "hash")
	if err != nil || rec != nil {
		t.Fatalf("Begin() = %v, %v; want (nil, nil) so the request proceeds unprotected", rec, err)
	}
	c.Complete(context.Background(), "key-1", "hash", 200, map[string]int{"a": 1})
	rec, err = c.Begin(context.Background(), "key-1", "hash")
	if err != nil || rec != nil {
		t.Fatalf("Begin() after Complete = %v, %v; a disabled cache stores nothing", rec, err)
	}
}

func TestHashRequestIsStableAndDiscriminating(t *testing.T) {
	a := HashRequest([]byte(`{"limit":5}`))
	if a != HashRequest([]byte(`{"limit":5}`)) {
		t.Error("HashRequest is not deterministic")
	}
	if a == HashRequest([]byte(`{"limit":6}`)) {
		t.Error("HashRequest collided on different bodies")
	}
	if HashRequest(nil) == "" {
		t.Error("HashRequest(nil) returned an empty hash")
	}
}

// ---- integration (requires Redis) ----

func testCache(t *testing.T) *Cache {
	t.Helper()
	addr := os.Getenv("TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("TEST_REDIS_ADDR not set; skipping Redis integration tests")
	}
	c, err := New(context.Background(), Options{
		Addr: addr, DB: 15, TTL: 2 * time.Second, IdempotencyTTL: 5 * time.Second,
		Logger: quiet(), Prefix: "evvtest",
	})
	if err != nil {
		t.Fatalf("connect to Redis at %s: %v", addr, err)
	}
	t.Cleanup(func() {
		c.Invalidate(context.Background())
		_ = c.rdb.FlushDB(context.Background()).Err()
		_ = c.Close()
	})
	_ = c.rdb.FlushDB(context.Background()).Err()
	return c
}

func TestRoundTrip(t *testing.T) {
	c := testCache(t)
	ctx := context.Background()

	type payload struct {
		Total int      `json:"total"`
		Names []string `json:"names"`
	}
	want := payload{Total: 3, Names: []string{"a", "b"}}
	c.SetJSON(ctx, "worklist:x", want)

	var got payload
	if !c.GetJSON(ctx, "worklist:x", &got) {
		t.Fatal("GetJSON = miss immediately after SetJSON")
	}
	if got.Total != want.Total || len(got.Names) != 2 {
		t.Errorf("got %#v, want %#v", got, want)
	}

	var other payload
	if c.GetJSON(ctx, "worklist:different", &other) {
		t.Error("GetJSON hit on a key that was never written")
	}
}

// A corrupt entry must behave as a miss and be evicted, never as a hard error
// or a partially-decoded struct.
func TestCorruptEntryIsTreatedAsMiss(t *testing.T) {
	c := testCache(t)
	ctx := context.Background()

	if err := c.rdb.Set(ctx, c.key("cache", "bad"), []byte("{not json"), time.Minute).Err(); err != nil {
		t.Fatal(err)
	}
	var dst map[string]any
	if c.GetJSON(ctx, "bad", &dst) {
		t.Error("GetJSON reported a hit for a corrupt entry")
	}
	if n, _ := c.rdb.Exists(ctx, c.key("cache", "bad")).Result(); n != 0 {
		t.Error("the corrupt entry was not evicted")
	}
}

func TestInvalidateClearsCacheButNotIdempotencyKeys(t *testing.T) {
	c := testCache(t)
	ctx := context.Background()

	c.SetJSON(ctx, "stats", map[string]int{"a": 1})
	c.Complete(ctx, "run-1", "hash", 200, map[string]int{"runId": 1})

	c.Invalidate(ctx)

	var dst map[string]int
	if c.GetJSON(ctx, "stats", &dst) {
		t.Error("Invalidate left a cached read model behind")
	}
	// Idempotency records are a correctness mechanism, not a cache. Wiping
	// them on ingest would let a retried request run the ingest twice.
	rec, err := c.Begin(ctx, "run-1", "hash")
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if rec == nil {
		t.Fatal("Invalidate destroyed a completed idempotency record")
	}
}

func TestIdempotencyReplaysCompletedResponse(t *testing.T) {
	c := testCache(t)
	ctx := context.Background()
	hash := HashRequest([]byte(`{"limit":5}`))

	rec, err := c.Begin(ctx, "key-a", hash)
	if err != nil || rec != nil {
		t.Fatalf("first Begin = %v, %v; want ownership", rec, err)
	}

	c.Complete(ctx, "key-a", hash, 200, map[string]any{"runId": 42, "upserted": 9})

	rec, err = c.Begin(ctx, "key-a", hash)
	if err != nil {
		t.Fatalf("second Begin: %v", err)
	}
	if rec == nil {
		t.Fatal("second Begin did not return the stored response")
	}
	if rec.Status != 200 {
		t.Errorf("Status = %d", rec.Status)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body, &body); err != nil {
		t.Fatal(err)
	}
	if body["runId"] != float64(42) {
		t.Errorf("replayed body = %#v", body)
	}
}

// While the first request is still running, a second one must be told to wait
// rather than starting a duplicate ingest.
func TestIdempotencyReportsInFlight(t *testing.T) {
	c := testCache(t)
	ctx := context.Background()
	hash := HashRequest([]byte(`{}`))

	if _, err := c.Begin(ctx, "key-b", hash); err != nil {
		t.Fatalf("first Begin: %v", err)
	}
	_, err := c.Begin(ctx, "key-b", hash)
	if !errors.Is(err, ErrInFlight) {
		t.Fatalf("second Begin = %v, want ErrInFlight", err)
	}
}

// Replaying a stored response for a *different* request body would be silently
// wrong — the caller asked for something else and would be told it succeeded.
func TestIdempotencyDetectsKeyReuse(t *testing.T) {
	c := testCache(t)
	ctx := context.Background()

	hashA := HashRequest([]byte(`{"limit":5}`))
	hashB := HashRequest([]byte(`{"limit":500}`))

	if _, err := c.Begin(ctx, "key-c", hashA); err != nil {
		t.Fatalf("first Begin: %v", err)
	}
	c.Complete(ctx, "key-c", hashA, 200, map[string]int{"runId": 1})

	_, err := c.Begin(ctx, "key-c", hashB)
	if !errors.Is(err, ErrKeyReuse) {
		t.Fatalf("Begin with a different body = %v, want ErrKeyReuse", err)
	}
}

// A failed run must release its key so the caller can retry immediately
// instead of being locked out for the full idempotency TTL.
func TestReleaseAllowsRetry(t *testing.T) {
	c := testCache(t)
	ctx := context.Background()
	hash := HashRequest([]byte(`{}`))

	if _, err := c.Begin(ctx, "key-d", hash); err != nil {
		t.Fatalf("Begin: %v", err)
	}
	c.Release(ctx, "key-d")

	rec, err := c.Begin(ctx, "key-d", hash)
	if err != nil {
		t.Fatalf("Begin after Release = %v, want a clean claim", err)
	}
	if rec != nil {
		t.Fatal("Begin after Release returned a stored response")
	}
}

func TestEmptyIdempotencyKeyIsSkipped(t *testing.T) {
	c := testCache(t)
	rec, err := c.Begin(context.Background(), "", "hash")
	if err != nil || rec != nil {
		t.Fatalf("Begin with an empty key = %v, %v; want a pass-through", rec, err)
	}
}

func TestCacheEntriesExpire(t *testing.T) {
	c := testCache(t) // TTL is 2s
	ctx := context.Background()
	c.SetJSON(ctx, "ephemeral", map[string]int{"a": 1})

	ttl, err := c.rdb.TTL(ctx, c.key("cache", "ephemeral")).Result()
	if err != nil {
		t.Fatal(err)
	}
	if ttl <= 0 || ttl > 3*time.Second {
		t.Errorf("TTL = %v, want the configured ~2s", ttl)
	}
}

func TestPingAndClose(t *testing.T) {
	c := testCache(t)
	if !c.Enabled() {
		t.Fatal("Enabled() = false for a connected cache")
	}
	if err := c.Ping(context.Background()); err != nil {
		t.Errorf("Ping: %v", err)
	}
}

func TestNewFailsFastOnBadAddress(t *testing.T) {
	if os.Getenv("TEST_REDIS_ADDR") == "" {
		t.Skip("TEST_REDIS_ADDR not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := New(ctx, Options{Addr: "127.0.0.1:1", Logger: quiet()}); err == nil {
		t.Fatal("New() succeeded against a closed port; startup must surface this")
	}
}
