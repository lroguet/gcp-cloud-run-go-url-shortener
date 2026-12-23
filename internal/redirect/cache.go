package redirect

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"time"
)

const maxRefreshBackoff = 5 * time.Minute

// DataProvider retrieves raw spreadsheet rows representing shortcut mappings.
type DataProvider interface {
	Query(ctx context.Context) ([][]interface{}, error)
}

// URLMap maps normalized shortcut keys to their validated target URLs.
type URLMap map[string]*url.URL

type inflightRefresh struct {
	done        chan struct{}
	v           URLMap
	maxSegments int
	err         error
}

// CachedURLMap caches a parsed URLMap in memory with a TTL, single-flight
// cold-start coalescing, non-blocking stale reads during concurrent warm
// refreshes, and stale-if-error fallback with capped exponential backoff.
type CachedURLMap struct {
	mu          sync.RWMutex
	v           URLMap
	maxSegments int
	lastUpdate  time.Time
	nextRetry   time.Time
	failures    int
	inflight    *inflightRefresh
	ttl         time.Duration
	sheet       DataProvider
	baseCtx     context.Context
	now         func() time.Time
}

// NewCachedURLMap returns a new CachedURLMap backed by sheet with the given TTL
// and a background base context.
func NewCachedURLMap(ttl time.Duration, sheet DataProvider) *CachedURLMap {
	return NewCachedURLMapWithContext(context.Background(), ttl, sheet)
}

// NewCachedURLMapWithContext returns a new CachedURLMap backed by sheet with
// the given TTL and baseCtx. In-flight refreshes detach from individual caller
// cancellations while still honoring cancellation of baseCtx.
func NewCachedURLMapWithContext(baseCtx context.Context, ttl time.Duration, sheet DataProvider) *CachedURLMap {
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	return &CachedURLMap{
		ttl:     ttl,
		sheet:   sheet,
		baseCtx: baseCtx,
		now:     time.Now,
	}
}

func (c *CachedURLMap) nowTime() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

func (c *CachedURLMap) baseContext() context.Context {
	if c.baseCtx != nil {
		return c.baseCtx
	}
	return context.Background()
}

func (c *CachedURLMap) isFreshLocked(now time.Time) bool {
	if c.v == nil {
		return false
	}
	if c.ttl > 0 && now.Sub(c.lastUpdate) <= c.ttl {
		return true
	}
	return now.Before(c.nextRetry)
}

func (c *CachedURLMap) failureBackoff(failures int) time.Duration {
	if c.ttl <= 0 {
		return 0
	}
	maxBackoff := max(c.ttl, maxRefreshBackoff)
	shift := min(failures-1, 4)
	if shift < 0 {
		shift = 0
	}
	if c.ttl > maxBackoff>>shift {
		return maxBackoff
	}
	return c.ttl << shift
}

func computeMaxSegments(m URLMap) int {
	maxSeg := 0
	for k := range m {
		if segs := strings.Count(k, "/") + 1; segs > maxSeg {
			maxSeg = segs
		}
	}
	return maxSeg
}

// Snapshot returns a point-in-time snapshot of the cached URLMap.
//
// Callers must treat the returned map and every *url.URL value within it as
// read-only; mutating them causes data races with concurrent readers.
//
// When the cache is expired, one caller refreshes synchronously from the
// underlying DataProvider:
//   - On a warm cache with a refresh already in flight, concurrent callers
//     immediately receive the stale snapshot without blocking.
//   - On a cold start with a refresh already in flight, concurrent callers wait
//     for the single in-flight query to finish (or abort early if ctx is done).
//   - On a warm refresh error, the stale snapshot is returned with a nil error
//     and subsequent retries are throttled with capped exponential backoff.
//   - On a cold-start error, the error is returned without poisoning the cache.
func (c *CachedURLMap) Snapshot(ctx context.Context) (URLMap, error) {
	v, _, err := c.snapshot(ctx)
	return v, err
}

func (c *CachedURLMap) snapshot(ctx context.Context) (URLMap, int, error) {
	now := c.nowTime()
	c.mu.RLock()
	if c.isFreshLocked(now) {
		v, maxSeg := c.v, c.maxSegments
		c.mu.RUnlock()
		return v, maxSeg, nil
	}
	if c.v != nil && c.inflight != nil {
		v, maxSeg := c.v, c.maxSegments
		c.mu.RUnlock()
		return v, maxSeg, nil
	}
	c.mu.RUnlock()

	c.mu.Lock()
	now = c.nowTime()
	if c.isFreshLocked(now) {
		v, maxSeg := c.v, c.maxSegments
		c.mu.Unlock()
		return v, maxSeg, nil
	}
	if c.inflight != nil {
		if c.v != nil {
			v, maxSeg := c.v, c.maxSegments
			c.mu.Unlock()
			return v, maxSeg, nil
		}
		call := c.inflight
		c.mu.Unlock()
		select {
		case <-call.done:
			return call.v, call.maxSegments, call.err
		case <-ctx.Done():
			return nil, 0, ctx.Err()
		}
	}

	call := &inflightRefresh{done: make(chan struct{})}
	c.inflight = call
	stale := c.v
	c.mu.Unlock()

	completed := false
	defer func() {
		if !completed {
			call.err = errors.New("URL cache refresh panicked")
			c.mu.Lock()
			if c.inflight == call {
				c.inflight = nil
			}
			c.mu.Unlock()
			close(call.done)
		}
	}()

	baseCtx := c.baseContext()
	refreshCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	if baseCtx.Err() != nil {
		cancel()
	}
	stopAfter := context.AfterFunc(baseCtx, cancel)
	defer func() {
		stopAfter()
		cancel()
	}()

	rows, err := c.sheet.Query(refreshCtx)
	if err != nil {
		if stale != nil {
			slog.WarnContext(ctx, "failed to refresh URL cache, serving stale data", "error", err)
			c.mu.Lock()
			c.failures++
			if backoff := c.failureBackoff(c.failures); backoff > 0 {
				c.nextRetry = c.nowTime().Add(backoff)
			} else {
				c.nextRetry = time.Time{}
			}
			v, maxSeg := c.v, c.maxSegments
			if c.inflight == call {
				c.inflight = nil
			}
			c.mu.Unlock()

			call.v = v
			call.maxSegments = maxSeg
			call.err = nil
			completed = true
			close(call.done)
			return v, maxSeg, nil
		}

		c.mu.Lock()
		if c.inflight == call {
			c.inflight = nil
		}
		c.mu.Unlock()

		call.err = err
		completed = true
		close(call.done)
		return nil, 0, err
	}

	fresh := parseURLMap(ctx, rows)
	maxSeg := computeMaxSegments(fresh)
	c.mu.Lock()
	c.v = fresh
	c.maxSegments = maxSeg
	c.lastUpdate = c.nowTime()
	c.nextRetry = time.Time{}
	c.failures = 0
	if c.inflight == call {
		c.inflight = nil
	}
	c.mu.Unlock()

	call.v = fresh
	call.maxSegments = maxSeg
	call.err = nil
	completed = true
	close(call.done)
	return fresh, maxSeg, nil
}

// Get looks up a single shortcut case-insensitively in the cached URL map
// without trimming leading or trailing whitespace or slashes.
func (c *CachedURLMap) Get(ctx context.Context, query string) (*url.URL, error) {
	m, _, err := c.snapshot(ctx)
	if err != nil {
		return nil, err
	}
	return m[strings.ToLower(query)], nil
}

// ValidateHTTPURL parses raw and ensures it is an absolute http or https URL
// with a non-empty hostname.
func ValidateHTTPURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid URL %q: %w", raw, err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Hostname() == "" {
		return nil, fmt.Errorf("URL %q must be an absolute http or https URL with a non-empty host", raw)
	}
	return u, nil
}

// ParseURLMap converts raw rows into a normalized URLMap, skipping malformed or
// invalid rows and logging warnings for invalid URLs and duplicate shortcuts.
func ParseURLMap(in [][]interface{}) URLMap {
	return parseURLMap(context.Background(), in)
}

func parseURLMap(ctx context.Context, in [][]interface{}) URLMap {
	out := make(URLMap)
	for _, row := range in {
		if len(row) < 2 {
			continue
		}
		rawKey, ok := row[0].(string)
		if !ok {
			continue
		}
		rawVal, ok := row[1].(string)
		if !ok {
			continue
		}

		key := strings.ToLower(strings.Trim(rawKey, " \t\r\n/"))
		if key == "" {
			continue
		}

		val := strings.TrimSpace(rawVal)
		if val == "" {
			continue
		}

		u, err := ValidateHTTPURL(val)
		if err != nil {
			slog.WarnContext(ctx, "skipping invalid shortcut URL", "shortcut", key, "url", val, "error", err)
			continue
		}

		if _, exists := out[key]; exists {
			slog.WarnContext(ctx, "duplicate shortcut, overwriting previous value", "shortcut", key, "url", u.String())
		}
		out[key] = u
	}
	return out
}
