package redirect

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"time"
)

// DataProvider retrieves raw spreadsheet rows representing shortcut mappings.
type DataProvider interface {
	Query(ctx context.Context) ([][]interface{}, error)
}

// URLMap maps normalized shortcut keys to their validated target URLs.
type URLMap map[string]*url.URL

// CachedURLMap caches a parsed URLMap with a TTL and stale-while-revalidate fallback.
type CachedURLMap struct {
	mu         sync.RWMutex
	v          URLMap
	lastUpdate time.Time
	nextRetry  time.Time
	refreshMu  sync.Mutex
	ttl        time.Duration
	sheet      DataProvider
}

// NewCachedURLMap returns a new CachedURLMap backed by sheet with the given TTL.
func NewCachedURLMap(ttl time.Duration, sheet DataProvider) *CachedURLMap {
	return &CachedURLMap{
		ttl:   ttl,
		sheet: sheet,
	}
}

// Snapshot returns a point-in-time snapshot of the URL map, refreshing from the
// underlying DataProvider when expired.
func (c *CachedURLMap) Snapshot(ctx context.Context) (URLMap, error) {
	now := time.Now()
	c.mu.RLock()
	if c.v != nil && (now.Sub(c.lastUpdate) <= c.ttl || now.Before(c.nextRetry)) {
		v := c.v
		c.mu.RUnlock()
		return v, nil
	}
	stale := c.v
	c.mu.RUnlock()

	if stale != nil {
		if !c.refreshMu.TryLock() {
			return stale, nil
		}
	} else {
		c.refreshMu.Lock()
	}
	defer c.refreshMu.Unlock()

	now = time.Now()
	c.mu.RLock()
	if c.v != nil && (now.Sub(c.lastUpdate) <= c.ttl || now.Before(c.nextRetry)) {
		v := c.v
		c.mu.RUnlock()
		return v, nil
	}
	stale = c.v
	c.mu.RUnlock()

	rows, err := c.sheet.Query(context.WithoutCancel(ctx))
	if err != nil {
		if stale != nil {
			slog.Warn("failed to refresh URL cache, serving stale data", "error", err)
			c.mu.Lock()
			c.nextRetry = time.Now().Add(c.ttl)
			v := c.v
			c.mu.Unlock()
			return v, nil
		}
		return nil, err
	}

	fresh := ParseURLMap(rows)
	c.mu.Lock()
	c.v = fresh
	c.lastUpdate = time.Now()
	c.nextRetry = time.Time{}
	c.mu.Unlock()
	return fresh, nil
}

// Get looks up a single shortcut case-insensitively in the cached URL map.
func (c *CachedURLMap) Get(ctx context.Context, query string) (*url.URL, error) {
	m, err := c.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	return m[strings.ToLower(query)], nil
}

// ValidateHTTPURL parses raw and ensures it is an absolute http or https URL
// with a non-empty host.
func ValidateHTTPURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid URL %q: %w", raw, err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("URL %q must be an absolute http or https URL with a non-empty host", raw)
	}
	return u, nil
}

// ParseURLMap converts raw rows into a normalized URLMap, skipping malformed or
// invalid rows and logging warnings for invalid URLs and duplicate shortcuts.
func ParseURLMap(in [][]interface{}) URLMap {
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

		key := strings.ToLower(strings.TrimSpace(strings.Trim(strings.TrimSpace(rawKey), "/")))
		if key == "" {
			continue
		}

		val := strings.TrimSpace(rawVal)
		if val == "" {
			continue
		}

		u, err := ValidateHTTPURL(val)
		if err != nil {
			slog.Warn("skipping invalid shortcut URL", "shortcut", key, "url", val, "error", err)
			continue
		}

		if _, exists := out[key]; exists {
			slog.Warn("duplicate shortcut, overwriting previous value", "shortcut", key, "url", u.String())
		}
		out[key] = u
	}
	return out
}
