// Package cache provides the two things this service asks Redis for:
// idempotency for unsafe requests, and short-lived caching of derived read
// models.
//
// Everything here degrades to a no-op when Redis is not configured. Redis is a
// performance and safety accelerator in this design, never the system of
// record — losing it must slow the service down, not change its answers.
package cache

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/redis/go-redis/v9"
)

// Cache wraps a Redis client. A nil *Cache, or one built with Disabled(), is
// safe to call: every method becomes a miss.
type Cache struct {
	rdb            *redis.Client
	log            *slog.Logger
	ttl            time.Duration
	idempotencyTTL time.Duration
	prefix         string
}

// Options configures a Cache.
type Options struct {
	Addr           string
	DB             int
	TTL            time.Duration
	IdempotencyTTL time.Duration
	Logger         *slog.Logger
	Prefix         string
}

// New connects to Redis and pings it.
func New(ctx context.Context, o Options) (*Cache, error) {
	log := o.Logger
	if log == nil {
		log = slog.Default()
	}
	prefix := o.Prefix
	if prefix == "" {
		prefix = "evv"
	}
	rdb := redis.NewClient(&redis.Options{
		Addr:         o.Addr,
		DB:           o.DB,
		DialTimeout:  5 * time.Second,
		ReadTimeout:  3 * time.Second,
		WriteTimeout: 3 * time.Second,
	})
	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := rdb.Ping(pingCtx).Err(); err != nil {
		_ = rdb.Close()
		return nil, fmt.Errorf("cache: ping redis at %s: %w", o.Addr, err)
	}
	return &Cache{
		rdb:            rdb,
		log:            log,
		ttl:            orDefault(o.TTL, 60*time.Second),
		idempotencyTTL: orDefault(o.IdempotencyTTL, 24*time.Hour),
		prefix:         prefix,
	}, nil
}

// Disabled returns a Cache that never stores anything.
func Disabled(log *slog.Logger) *Cache {
	if log == nil {
		log = slog.Default()
	}
	return &Cache{log: log, prefix: "evv"}
}

// Enabled reports whether a Redis connection is present.
func (c *Cache) Enabled() bool { return c != nil && c.rdb != nil }

// Close releases the connection.
func (c *Cache) Close() error {
	if !c.Enabled() {
		return nil
	}
	return c.rdb.Close()
}

// Ping checks the connection. A disabled cache is always healthy.
func (c *Cache) Ping(ctx context.Context) error {
	if !c.Enabled() {
		return nil
	}
	return c.rdb.Ping(ctx).Err()
}

func (c *Cache) key(parts ...string) string {
	k := c.prefix
	for _, p := range parts {
		k += ":" + p
	}
	return k
}

// GetJSON reads and decodes a cached value. It reports found=false on a miss,
// on a decode failure, or when the cache is disabled — a corrupt cache entry
// must never be worse than no cache entry.
func (c *Cache) GetJSON(ctx context.Context, key string, dst any) bool {
	if !c.Enabled() {
		return false
	}
	raw, err := c.rdb.Get(ctx, c.key("cache", key)).Bytes()
	if err != nil {
		if !errors.Is(err, redis.Nil) {
			c.log.Warn("cache: get failed, serving from source", "key", key, "err", err)
		}
		return false
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		c.log.Warn("cache: corrupt entry discarded", "key", key, "err", err)
		_ = c.rdb.Del(ctx, c.key("cache", key)).Err()
		return false
	}
	return true
}

// SetJSON stores a value for the configured TTL. Failures are logged, never
// returned: a cache write that fails must not fail the request.
func (c *Cache) SetJSON(ctx context.Context, key string, v any) {
	if !c.Enabled() {
		return
	}
	raw, err := json.Marshal(v)
	if err != nil {
		c.log.Warn("cache: encode failed", "key", key, "err", err)
		return
	}
	if err := c.rdb.Set(ctx, c.key("cache", key), raw, c.ttl).Err(); err != nil {
		c.log.Warn("cache: set failed", "key", key, "err", err)
	}
}

// Invalidate drops every cached read model. Called after an ingest, because
// every derived view is stale the moment new claims land.
func (c *Cache) Invalidate(ctx context.Context) {
	if !c.Enabled() {
		return
	}
	pattern := c.key("cache", "*")
	var cursor uint64
	deleted := 0
	for {
		keys, next, err := c.rdb.Scan(ctx, cursor, pattern, 200).Result()
		if err != nil {
			c.log.Warn("cache: scan during invalidate failed", "err", err)
			return
		}
		if len(keys) > 0 {
			if err := c.rdb.Del(ctx, keys...).Err(); err != nil {
				c.log.Warn("cache: delete during invalidate failed", "err", err)
			} else {
				deleted += len(keys)
			}
		}
		if next == 0 {
			break
		}
		cursor = next
	}
	if deleted > 0 {
		c.log.Debug("cache: invalidated", "keys", deleted)
	}
}

// ---- idempotency ----

// Record is a stored response for an idempotent request.
type Record struct {
	Status      int             `json:"status"`
	Body        json.RawMessage `json:"body"`
	RequestHash string          `json:"requestHash"`
	CompletedAt time.Time       `json:"completedAt"`
}

// ErrInFlight is returned when a request with the same idempotency key is still
// being processed.
var ErrInFlight = errors.New("cache: a request with this idempotency key is in flight")

// ErrKeyReuse is returned when an idempotency key is reused with a different
// request body. Replaying a stored response for a different request would be
// silently wrong, so this is a hard error (HTTP 422) rather than a cache miss.
var ErrKeyReuse = errors.New("cache: idempotency key reused with a different request body")

// HashRequest fingerprints a request body for key-reuse detection.
func HashRequest(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

// Begin claims an idempotency key.
//
// Returns (record, nil) when a completed response exists and should be replayed.
// Returns (nil, ErrInFlight) when another request holds the key.
// Returns (nil, ErrKeyReuse) when the key exists for a different request body.
// Returns (nil, nil) when the caller now owns the key and should do the work.
//
// When Redis is disabled this always returns (nil, nil): the request proceeds
// without replay protection, which is the correct degradation for a cache.
func (c *Cache) Begin(ctx context.Context, key, requestHash string) (*Record, error) {
	if !c.Enabled() || key == "" {
		return nil, nil
	}
	k := c.key("idem", key)

	placeholder, _ := json.Marshal(Record{Status: 0, RequestHash: requestHash})
	ok, err := c.rdb.SetNX(ctx, k, placeholder, c.idempotencyTTL).Result()
	if err != nil {
		c.log.Warn("cache: idempotency claim failed, proceeding without replay protection",
			"key", key, "err", err)
		return nil, nil
	}
	if ok {
		return nil, nil // we own it
	}

	raw, err := c.rdb.Get(ctx, k).Bytes()
	if err != nil {
		if errors.Is(err, redis.Nil) {
			return nil, nil // expired between SetNX and Get; just do the work
		}
		c.log.Warn("cache: idempotency read failed", "key", key, "err", err)
		return nil, nil
	}
	var rec Record
	if err := json.Unmarshal(raw, &rec); err != nil {
		c.log.Warn("cache: corrupt idempotency record discarded", "key", key, "err", err)
		_ = c.rdb.Del(ctx, k).Err()
		return nil, nil
	}
	if rec.RequestHash != "" && requestHash != "" && rec.RequestHash != requestHash {
		return nil, ErrKeyReuse
	}
	if rec.Status == 0 {
		return nil, ErrInFlight
	}
	return &rec, nil
}

// Complete stores the response for an idempotency key so later identical
// requests replay it instead of re-running the work.
func (c *Cache) Complete(ctx context.Context, key, requestHash string, status int, body any) {
	if !c.Enabled() || key == "" {
		return
	}
	raw, err := json.Marshal(body)
	if err != nil {
		c.log.Warn("cache: encode idempotent response failed", "key", key, "err", err)
		return
	}
	rec := Record{Status: status, Body: raw, RequestHash: requestHash, CompletedAt: time.Now().UTC()}
	blob, err := json.Marshal(rec)
	if err != nil {
		return
	}
	if err := c.rdb.Set(ctx, c.key("idem", key), blob, c.idempotencyTTL).Err(); err != nil {
		c.log.Warn("cache: store idempotent response failed", "key", key, "err", err)
	}
}

// Release drops a claimed key. Called when the work failed, so the caller can
// retry rather than being locked out for the whole TTL.
func (c *Cache) Release(ctx context.Context, key string) {
	if !c.Enabled() || key == "" {
		return
	}
	if err := c.rdb.Del(ctx, c.key("idem", key)).Err(); err != nil {
		c.log.Warn("cache: release idempotency key failed", "key", key, "err", err)
	}
}

func orDefault(d, def time.Duration) time.Duration {
	if d <= 0 {
		return def
	}
	return d
}
