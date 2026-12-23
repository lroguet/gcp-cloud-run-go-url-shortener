package redirect

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

var _ DataProvider = (*mockDataProvider)(nil)

// mockDataProvider implements DataProvider for testing.
type mockDataProvider struct {
	mu        sync.Mutex
	rows      [][]interface{}
	err       error
	callCount int
	onQuery   func(ctx context.Context) ([][]interface{}, error)
}

func (m *mockDataProvider) Query(ctx context.Context) ([][]interface{}, error) {
	m.mu.Lock()
	m.callCount++
	onQuery := m.onQuery
	rows := m.rows
	err := m.err
	m.mu.Unlock()

	if onQuery != nil {
		return onQuery(ctx)
	}
	if err != nil {
		return nil, err
	}
	return rows, nil
}

func (m *mockDataProvider) CallCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.callCount
}

func (m *mockDataProvider) SetResult(rows [][]interface{}, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rows = rows
	m.err = err
}

func (m *mockDataProvider) SetOnQuery(fn func(ctx context.Context) ([][]interface{}, error)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.onQuery = fn
}

// fakeClock provides a thread-safe deterministic clock for cache tests.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
}

func (f *fakeClock) Now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

func (f *fakeClock) Advance(d time.Duration) {
	f.mu.Lock()
	f.now = f.now.Add(d)
	f.mu.Unlock()
}

func TestValidateHTTPURL(t *testing.T) {
	t.Parallel()

	validCases := []struct {
		name  string
		input string
	}{
		{
			name:  "https URL",
			input: "https://example.com",
		},
		{
			name:  "http URL",
			input: "http://example.com/plain",
		},
		{
			name:  "https URL with path query and fragment",
			input: "https://example.com:8443/path/to/page?a=1&b=2#section",
		},
		{
			name:  "ipv6 literal with port",
			input: "http://[::1]:8080/status",
		},
	}

	for _, tc := range validCases {
		t.Run("accepts "+tc.name, func(t *testing.T) {
			t.Parallel()
			u, err := ValidateHTTPURL(tc.input)
			if err != nil {
				t.Fatalf("expected nil error for %q, got %v", tc.input, err)
			}
			if u == nil {
				t.Fatalf("expected non-nil URL for %q", tc.input)
			}
			if u.String() != tc.input {
				t.Errorf("expected %q, got %q", tc.input, u.String())
			}
		})
	}

	invalidCases := []struct {
		name  string
		input string
	}{
		{
			name:  "empty string",
			input: "",
		},
		{
			name:  "relative path",
			input: "/relative/path",
		},
		{
			name:  "missing scheme",
			input: "example.com",
		},
		{
			name:  "scheme-relative URL",
			input: "//example.com",
		},
		{
			name:  "scheme-relative URL with path",
			input: "//example.com/path",
		},
		{
			name:  "javascript scheme",
			input: "javascript:alert(1)",
		},
		{
			name:  "data scheme",
			input: "data:text/html,hi",
		},
		{
			name:  "ftp scheme",
			input: "ftp://example.com",
		},
		{
			name:  "https without host",
			input: "https://",
		},
		{
			name:  "http with empty host and path",
			input: "http:///path",
		},
		{
			name:  "hostless port http URL",
			input: "http://:80",
		},
		{
			name:  "hostless port https URL with userinfo",
			input: "https://user@:443",
		},
		{
			name:  "invalid URL with spaces",
			input: "http://  invalid-url-with-spaces",
		},
		{
			name:  "malformed URL",
			input: "://missing-scheme",
		},
	}

	for _, tc := range invalidCases {
		t.Run("rejects "+tc.name, func(t *testing.T) {
			t.Parallel()
			u, err := ValidateHTTPURL(tc.input)
			if err == nil {
				t.Errorf("expected error for %q, got nil (url=%v)", tc.input, u)
			}
		})
	}
}

func TestParseURLMap(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		input    [][]interface{}
		expected map[string]string // key -> URL string
	}{
		{
			name:     "nil outer slice",
			input:    nil,
			expected: map[string]string{},
		},
		{
			name:     "empty input",
			input:    [][]interface{}{},
			expected: map[string]string{},
		},
		{
			name: "nil inner row skipped",
			input: [][]interface{}{
				nil,
				{"valid", "https://valid.com"},
			},
			expected: map[string]string{
				"valid": "https://valid.com",
			},
		},
		{
			name: "valid rows with case normalization including Unicode",
			input: [][]interface{}{
				{"GH", "https://github.com"},
				{"docs", "https://pkg.go.dev"},
				{"Mixed/Case", "https://example.com/mixed"},
				{"http-link", "http://example.com/plain"},
				{"CAFÉ", "https://example.com/cafe"},
			},
			expected: map[string]string{
				"gh":         "https://github.com",
				"docs":       "https://pkg.go.dev",
				"mixed/case": "https://example.com/mixed",
				"http-link":  "http://example.com/plain",
				"café":       "https://example.com/cafe",
			},
		},
		{
			name: "trims whitespace and slashes from keys and skips empty after trim",
			input: [][]interface{}{
				{" /GH/ ", "https://github.com"},
				{" /a/b/ ", "https://example.com/ab"},
				{"/ /a/ /", "https://example.com/a"},
				{"/", "https://example.com/root"},
				{"///", "https://example.com/slashes"},
				{"   ", "https://example.com/spaces"},
				{" / ", "https://example.com/spaced-slash"},
				{"/ / /", "https://example.com/alternating"},
			},
			expected: map[string]string{
				"gh":  "https://github.com",
				"a/b": "https://example.com/ab",
				"a":   "https://example.com/a",
			},
		},
		{
			name: "trims whitespace from URL values",
			input: [][]interface{}{
				{"trimmed", " https://example.com "},
				{"tabbed", "\thttps://example.com/path\n"},
			},
			expected: map[string]string{
				"trimmed": "https://example.com",
				"tabbed":  "https://example.com/path",
			},
		},
		{
			name: "rejects relative URLs and spreadsheet header rows",
			input: [][]interface{}{
				{"Shortcut", "Destination"},
				{"rel", "/relative/path"},
				{"no-scheme", "example.com"},
				{"scheme-relative", "//example.com/path"},
				{"valid", "https://valid.com"},
			},
			expected: map[string]string{
				"valid": "https://valid.com",
			},
		},
		{
			name: "rejects non-http and non-https schemes",
			input: [][]interface{}{
				{"js", "javascript:alert(1)"},
				{"data", "data:text/html,hi"},
				{"ftp", "ftp://example.com"},
				{"valid", "https://valid.com"},
			},
			expected: map[string]string{
				"valid": "https://valid.com",
			},
		},
		{
			name: "duplicate shortcuts overwrite earlier ones",
			input: [][]interface{}{
				{"link", "https://first.com"},
				{"LINK", "https://second.com"},
			},
			expected: map[string]string{
				"link": "https://second.com",
			},
		},
		{
			name: "skip rows with fewer than 2 elements",
			input: [][]interface{}{
				{},
				{"only-one"},
				{"valid", "https://valid.com"},
			},
			expected: map[string]string{
				"valid": "https://valid.com",
			},
		},
		{
			name: "skip non-string or empty keys",
			input: [][]interface{}{
				{123, "https://example.com"},
				{nil, "https://example.com"},
				{"", "https://example.com"},
				{"valid", "https://valid.com"},
			},
			expected: map[string]string{
				"valid": "https://valid.com",
			},
		},
		{
			name: "skip non-string or empty values",
			input: [][]interface{}{
				{"invalid1", 456},
				{"invalid2", nil},
				{"invalid3", ""},
				{"invalid4", "   \t\n"},
				{"valid", "https://valid.com"},
			},
			expected: map[string]string{
				"valid": "https://valid.com",
			},
		},
		{
			name: "skip invalid URLs",
			input: [][]interface{}{
				{"bad-url", "http://  invalid-url-with-spaces"},
				{"hostless-port", "http://:80"},
				{"valid", "https://valid.com"},
			},
			expected: map[string]string{
				"valid": "https://valid.com",
			},
		},
		{
			name: "rows with more than 2 elements are accepted (extra columns ignored)",
			input: [][]interface{}{
				{"multi", "https://example.com/multi", "extra-description", 123},
			},
			expected: map[string]string{
				"multi": "https://example.com/multi",
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			res := ParseURLMap(tc.input)
			if res == nil {
				t.Fatal("expected non-nil URLMap")
			}
			if len(res) != len(tc.expected) {
				t.Fatalf("expected map length %d, got %d (%v)", len(tc.expected), len(res), res)
			}
			for k, expectedURL := range tc.expected {
				u, ok := res[k]
				if !ok {
					t.Errorf("expected key %q to exist in map", k)
					continue
				}
				if u.String() != expectedURL {
					t.Errorf("key %q: expected %s, got %s", k, expectedURL, u.String())
				}
			}
		})
	}
}

func TestCachedURLMap(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("loads data on first Get call", func(t *testing.T) {
		t.Parallel()
		provider := &mockDataProvider{
			rows: [][]interface{}{
				{"docs", "https://golang.org/doc"},
			},
		}
		c := NewCachedURLMap(time.Minute, provider)

		u, err := c.Get(ctx, "docs")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if u == nil || u.String() != "https://golang.org/doc" {
			t.Fatalf("expected https://golang.org/doc, got %v", u)
		}
		if provider.CallCount() != 1 {
			t.Errorf("expected 1 provider call, got %d", provider.CallCount())
		}
	})

	t.Run("case-insensitive lookup", func(t *testing.T) {
		t.Parallel()
		provider := &mockDataProvider{
			rows: [][]interface{}{
				{"MyLink", "https://example.com/mylink"},
			},
		}
		c := NewCachedURLMap(time.Minute, provider)

		for _, query := range []string{"mylink", "MYLINK", "MyLink", "mYlInK"} {
			u, err := c.Get(ctx, query)
			if err != nil {
				t.Fatalf("unexpected error for %q: %v", query, err)
			}
			if u == nil || u.String() != "https://example.com/mylink" {
				t.Errorf("query %q: expected https://example.com/mylink, got %v", query, u)
			}
		}
	})

	t.Run("returns nil for missing shortcut", func(t *testing.T) {
		t.Parallel()
		provider := &mockDataProvider{
			rows: [][]interface{}{
				{"docs", "https://golang.org"},
			},
		}
		c := NewCachedURLMap(time.Minute, provider)

		u, err := c.Get(ctx, "nonexistent")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if u != nil {
			t.Errorf("expected nil for nonexistent shortcut, got %v", u)
		}
	})

	t.Run("serves from cache within TTL including exact boundary", func(t *testing.T) {
		t.Parallel()
		clock := newFakeClock()
		provider := &mockDataProvider{
			rows: [][]interface{}{
				{"docs", "https://golang.org/v1"},
			},
		}
		c := NewCachedURLMap(time.Minute, provider)
		c.now = clock.Now

		u, err := c.Get(ctx, "docs")
		if err != nil || u == nil || u.String() != "https://golang.org/v1" {
			t.Fatalf("expected v1, got %v (err=%v)", u, err)
		}

		// Advance to exact TTL boundary (elapsed == ttl <= ttl): still cached.
		clock.Advance(time.Minute)
		provider.SetResult([][]interface{}{
			{"docs", "https://golang.org/v2"},
		}, nil)

		u, err = c.Get(ctx, "docs")
		if err != nil || u == nil || u.String() != "https://golang.org/v1" {
			t.Fatalf("expected cached v1 at exact TTL boundary, got %v (err=%v)", u, err)
		}
		if provider.CallCount() != 1 {
			t.Errorf("expected 1 call at exact TTL boundary, got %d", provider.CallCount())
		}

		// Advance 1ns past TTL: refreshes.
		clock.Advance(time.Nanosecond)
		u, err = c.Get(ctx, "docs")
		if err != nil || u == nil || u.String() != "https://golang.org/v2" {
			t.Fatalf("expected refreshed v2 past TTL, got %v (err=%v)", u, err)
		}
		if provider.CallCount() != 2 {
			t.Errorf("expected 2 calls past TTL, got %d", provider.CallCount())
		}
	})

	t.Run("non-positive ttl always refreshes", func(t *testing.T) {
		t.Parallel()
		for _, ttl := range []time.Duration{0, -time.Second} {
			t.Run(fmt.Sprintf("ttl=%v", ttl), func(t *testing.T) {
				t.Parallel()
				clock := newFakeClock()
				provider := &mockDataProvider{
					rows: [][]interface{}{
						{"docs", "https://golang.org/v1"},
					},
				}
				c := NewCachedURLMap(ttl, provider)
				c.now = clock.Now

				u1, err := c.Get(ctx, "docs")
				if err != nil || u1 == nil || u1.String() != "https://golang.org/v1" {
					t.Fatalf("expected v1, got %v (err=%v)", u1, err)
				}

				provider.SetResult([][]interface{}{
					{"docs", "https://golang.org/v2"},
				}, nil)

				u2, err := c.Get(ctx, "docs")
				if err != nil || u2 == nil || u2.String() != "https://golang.org/v2" {
					t.Fatalf("expected immediate refresh to v2, got %v (err=%v)", u2, err)
				}
				if provider.CallCount() != 2 {
					t.Errorf("expected 2 provider calls for ttl=%v, got %d", ttl, provider.CallCount())
				}

				// Failure on warm cache with non-positive ttl still serves stale data
				// and does not get stuck on backoff.
				provider.SetResult(nil, errors.New("temporary error"))
				uStale, err := c.Get(ctx, "docs")
				if err != nil || uStale == nil || uStale.String() != "https://golang.org/v2" {
					t.Fatalf("expected stale v2 on failure, got %v (err=%v)", uStale, err)
				}
				if provider.CallCount() != 3 {
					t.Errorf("expected 3 provider calls, got %d", provider.CallCount())
				}

				provider.SetResult([][]interface{}{
					{"docs", "https://golang.org/v3"},
				}, nil)
				u3, err := c.Get(ctx, "docs")
				if err != nil || u3 == nil || u3.String() != "https://golang.org/v3" {
					t.Fatalf("expected immediate recovery to v3, got %v (err=%v)", u3, err)
				}
				if provider.CallCount() != 4 {
					t.Errorf("expected 4 provider calls, got %d", provider.CallCount())
				}
			})
		}
	})

	t.Run("stale-while-revalidate fallback on refresh failure", func(t *testing.T) {
		t.Parallel()
		clock := newFakeClock()
		provider := &mockDataProvider{
			rows: [][]interface{}{
				{"docs", "https://golang.org"},
			},
		}
		c := NewCachedURLMap(time.Minute, provider)
		c.now = clock.Now

		u, err := c.Get(ctx, "docs")
		if err != nil || u == nil {
			t.Fatalf("initial load failed: %v", err)
		}

		clock.Advance(time.Minute + time.Second)
		provider.SetResult(nil, errors.New("sheets API timeout"))

		uStale, err := c.Get(ctx, "docs")
		if err != nil {
			t.Errorf("expected nil error on stale fallback, got: %v", err)
		}
		if uStale == nil || uStale.String() != "https://golang.org" {
			t.Errorf("expected stale URL https://golang.org, got %v", uStale)
		}
	})

	t.Run("consecutive warm-refresh exponential backoff, cap, and reset on recovery", func(t *testing.T) {
		t.Parallel()
		clock := newFakeClock()
		const ttl = time.Minute
		provider := &mockDataProvider{
			rows: [][]interface{}{
				{"docs", "https://golang.org/v1"},
			},
		}
		c := NewCachedURLMap(ttl, provider)
		c.now = clock.Now

		// Initial load (call 1).
		u, err := c.Get(ctx, "docs")
		if err != nil || u == nil || u.String() != "https://golang.org/v1" {
			t.Fatalf("initial load failed: u=%v err=%v", u, err)
		}

		// Expire TTL and fail repeatedly. Expected backoffs for ttl=1m:
		// failure 1 -> 1m, failure 2 -> 2m, failure 3 -> 4m, failure 4 -> 5m (cap), failure 5 -> 5m (cap).
		provider.SetResult(nil, errors.New("sheets API error"))
		clock.Advance(ttl + time.Nanosecond)

		expectedBackoffs := []time.Duration{
			1 * time.Minute,
			2 * time.Minute,
			4 * time.Minute,
			5 * time.Minute,
			5 * time.Minute,
		}

		expectedCalls := 1
		for idx, backoff := range expectedBackoffs {
			uStale, err := c.Get(ctx, "docs")
			if err != nil {
				t.Fatalf("failure %d: expected nil error, got %v", idx+1, err)
			}
			if uStale == nil || uStale.String() != "https://golang.org/v1" {
				t.Fatalf("failure %d: expected stale v1, got %v", idx+1, uStale)
			}
			expectedCalls++
			if provider.CallCount() != expectedCalls {
				t.Fatalf("failure %d: expected %d calls, got %d", idx+1, expectedCalls, provider.CallCount())
			}

			// 1ns before backoff expires: must NOT call provider again.
			clock.Advance(backoff - time.Nanosecond)
			uStale, err = c.Get(ctx, "docs")
			if err != nil || uStale == nil || uStale.String() != "https://golang.org/v1" {
				t.Fatalf("failure %d (before backoff): expected stale v1, got %v (err=%v)", idx+1, uStale, err)
			}
			if provider.CallCount() != expectedCalls {
				t.Fatalf("failure %d (before backoff): expected calls to stay %d, got %d", idx+1, expectedCalls, provider.CallCount())
			}

			// Reach exact backoff boundary so the next iteration retries.
			clock.Advance(time.Nanosecond)
		}

		// Recover on next call -> backoff resets!
		provider.SetResult([][]interface{}{
			{"docs", "https://golang.org/v2"},
		}, nil)
		uFresh, err := c.Get(ctx, "docs")
		if err != nil || uFresh == nil || uFresh.String() != "https://golang.org/v2" {
			t.Fatalf("recovery: expected v2, got %v (err=%v)", uFresh, err)
		}
		expectedCalls++
		if provider.CallCount() != expectedCalls {
			t.Fatalf("recovery: expected %d calls, got %d", expectedCalls, provider.CallCount())
		}

		// Expire TTL and fail once more: backoff must be reset back to 1*ttl (1m), not 5m.
		clock.Advance(ttl + time.Nanosecond)
		provider.SetResult(nil, errors.New("sheets API error again"))
		if _, err := c.Get(ctx, "docs"); err != nil {
			t.Fatalf("post-recovery failure: unexpected error %v", err)
		}
		expectedCalls++
		if provider.CallCount() != expectedCalls {
			t.Fatalf("post-recovery failure: expected %d calls, got %d", expectedCalls, provider.CallCount())
		}

		// After 1*ttl (not 5m), provider must be retried.
		clock.Advance(ttl)
		provider.SetResult([][]interface{}{
			{"docs", "https://golang.org/v3"},
		}, nil)
		uV3, err := c.Get(ctx, "docs")
		if err != nil || uV3 == nil || uV3.String() != "https://golang.org/v3" {
			t.Fatalf("post-reset retry: expected v3, got %v (err=%v)", uV3, err)
		}
		expectedCalls++
		if provider.CallCount() != expectedCalls {
			t.Fatalf("post-reset retry: expected %d calls, got %d", expectedCalls, provider.CallCount())
		}
	})

	t.Run("backoff respects max(ttl, 5m) when ttl exceeds 5m", func(t *testing.T) {
		t.Parallel()
		clock := newFakeClock()
		const ttl = 10 * time.Minute
		provider := &mockDataProvider{
			rows: [][]interface{}{
				{"docs", "https://golang.org/v1"},
			},
		}
		c := NewCachedURLMap(ttl, provider)
		c.now = clock.Now

		if _, err := c.Get(ctx, "docs"); err != nil {
			t.Fatalf("initial load failed: %v", err)
		}

		// Expire and fail twice; cap must stay at 10m (max(10m, 5m)).
		provider.SetResult(nil, errors.New("error"))
		clock.Advance(ttl + time.Nanosecond)
		if _, err := c.Get(ctx, "docs"); err != nil {
			t.Fatalf("failure 1 failed: %v", err)
		}
		clock.Advance(ttl)
		if _, err := c.Get(ctx, "docs"); err != nil {
			t.Fatalf("failure 2 failed: %v", err)
		}
		if provider.CallCount() != 3 {
			t.Fatalf("expected 3 calls, got %d", provider.CallCount())
		}

		// Still in backoff just before 10m.
		clock.Advance(ttl - time.Nanosecond)
		if _, err := c.Get(ctx, "docs"); err != nil {
			t.Fatalf("in backoff failed: %v", err)
		}
		if provider.CallCount() != 3 {
			t.Fatalf("expected call count to remain 3, got %d", provider.CallCount())
		}

		// Retries at 10m.
		clock.Advance(time.Nanosecond)
		if _, err := c.Get(ctx, "docs"); err != nil {
			t.Fatalf("retry at cap failed: %v", err)
		}
		if provider.CallCount() != 4 {
			t.Fatalf("expected 4 calls at cap, got %d", provider.CallCount())
		}
	})

	t.Run("non-blocking concurrent reads during slow warm refresh", func(t *testing.T) {
		t.Parallel()
		clock := newFakeClock()
		provider := &mockDataProvider{
			rows: [][]interface{}{
				{"docs", "https://golang.org/v1"},
			},
		}
		c := NewCachedURLMap(time.Minute, provider)
		c.now = clock.Now

		// Initial warm load.
		u, err := c.Get(ctx, "docs")
		if err != nil || u == nil || u.String() != "https://golang.org/v1" {
			t.Fatalf("initial load failed: u=%v err=%v", u, err)
		}

		// Expire TTL deterministically.
		clock.Advance(time.Minute + time.Second)

		started := make(chan struct{})
		release := make(chan struct{})
		var startedOnce sync.Once
		provider.SetOnQuery(func(ctx context.Context) ([][]interface{}, error) {
			startedOnce.Do(func() { close(started) })
			<-release
			return [][]interface{}{
				{"docs", "https://golang.org/v2"},
			}, nil
		})

		type getRes struct {
			u   *url.URL
			err error
		}
		g1Done := make(chan getRes, 1)
		go func() {
			got, err := c.Get(ctx, "docs")
			g1Done <- getRes{u: got, err: err}
		}()

		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for slow refresh to start")
		}

		// While refresh is blocked, concurrent Get and Snapshot immediately return stale v1.
		got, err := c.Get(ctx, "docs")
		if err != nil {
			close(release)
			t.Fatalf("concurrent Get failed: %v", err)
		}
		if got == nil || got.String() != "https://golang.org/v1" {
			close(release)
			t.Fatalf("concurrent Get: expected stale v1, got %v", got)
		}
		snap, err := c.Snapshot(ctx)
		if err != nil {
			close(release)
			t.Fatalf("concurrent Snapshot failed: %v", err)
		}
		if snap["docs"] == nil || snap["docs"].String() != "https://golang.org/v1" {
			close(release)
			t.Fatalf("concurrent Snapshot: expected stale v1, got %v", snap["docs"])
		}
		if provider.CallCount() != 2 {
			close(release)
			t.Fatalf("expected 2 provider calls (initial + 1 in-flight), got %d", provider.CallCount())
		}

		// Unblock slow refresh.
		close(release)

		select {
		case r := <-g1Done:
			if r.err != nil {
				t.Fatalf("first caller returned error: %v", r.err)
			}
			if r.u == nil || r.u.String() != "https://golang.org/v2" {
				t.Fatalf("first caller expected v2, got %v", r.u)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for first caller to complete")
		}

		// Subsequent call immediately sees refreshed v2.
		got, err = c.Get(ctx, "docs")
		if err != nil {
			t.Fatalf("post-refresh Get error: %v", err)
		}
		if got == nil || got.String() != "https://golang.org/v2" {
			t.Fatalf("expected refreshed v2, got %v", got)
		}
	})

	t.Run("non-blocking concurrent reads during slow failing warm refresh", func(t *testing.T) {
		t.Parallel()
		clock := newFakeClock()
		provider := &mockDataProvider{
			rows: [][]interface{}{
				{"docs", "https://golang.org/v1"},
			},
		}
		c := NewCachedURLMap(time.Minute, provider)
		c.now = clock.Now

		if _, err := c.Get(ctx, "docs"); err != nil {
			t.Fatalf("initial load failed: %v", err)
		}

		clock.Advance(time.Minute + time.Second)

		started := make(chan struct{})
		release := make(chan struct{})
		var startedOnce sync.Once
		provider.SetOnQuery(func(ctx context.Context) ([][]interface{}, error) {
			startedOnce.Do(func() { close(started) })
			<-release
			return nil, errors.New("upstream 503")
		})

		type getRes struct {
			u   *url.URL
			err error
		}
		leaderDone := make(chan getRes, 1)
		go func() {
			got, err := c.Get(ctx, "docs")
			leaderDone <- getRes{u: got, err: err}
		}()

		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for slow failing refresh to start")
		}

		// Concurrent readers receive stale data immediately without blocking or errors.
		got, err := c.Get(ctx, "docs")
		if err != nil || got == nil || got.String() != "https://golang.org/v1" {
			close(release)
			t.Fatalf("concurrent reader expected stale v1 with nil error, got %v (err=%v)", got, err)
		}

		close(release)

		select {
		case r := <-leaderDone:
			if r.err != nil {
				t.Fatalf("leader expected nil error on warm fallback, got %v", r.err)
			}
			if r.u == nil || r.u.String() != "https://golang.org/v1" {
				t.Fatalf("leader expected stale v1, got %v", r.u)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for leader to finish")
		}

		// Subsequent call within backoff serves stale without querying again.
		got, err = c.Get(ctx, "docs")
		if err != nil || got == nil || got.String() != "https://golang.org/v1" {
			t.Fatalf("post-failure reader expected stale v1, got %v (err=%v)", got, err)
		}
		if provider.CallCount() != 2 {
			t.Errorf("expected 2 provider calls total, got %d", provider.CallCount())
		}
	})

	t.Run("cold start serializes concurrent callers", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			started := make(chan struct{})
			release := make(chan struct{})
			var startedOnce sync.Once

			provider := &mockDataProvider{
				onQuery: func(ctx context.Context) ([][]interface{}, error) {
					startedOnce.Do(func() { close(started) })
					<-release
					return [][]interface{}{
						{"docs", "https://golang.org/cold"},
					}, nil
				},
			}
			c := NewCachedURLMap(time.Minute, provider)

			const numCallers = 10
			results := make(chan *url.URL, numCallers)
			errs := make(chan error, numCallers)

			var wg sync.WaitGroup
			for range numCallers {
				wg.Add(1)
				go func() {
					defer wg.Done()
					u, err := c.Get(ctx, "docs")
					if err != nil {
						errs <- err
						return
					}
					results <- u
				}()
			}

			<-started
			// Wait until every sibling caller is durably blocked on call.done.
			synctest.Wait()
			close(release)

			wg.Wait()
			close(results)
			close(errs)

			for err := range errs {
				t.Fatalf("unexpected error from cold-start caller: %v", err)
			}
			count := 0
			for u := range results {
				count++
				if u == nil || u.String() != "https://golang.org/cold" {
					t.Errorf("expected https://golang.org/cold, got %v", u)
				}
			}
			if count != numCallers {
				t.Errorf("expected %d results, got %d", numCallers, count)
			}
			if provider.CallCount() != 1 {
				t.Errorf("expected exactly 1 provider call on cold start, got %d", provider.CallCount())
			}
		})
	})

	t.Run("concurrent cold-start failure shares single query and allows immediate retry", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			expectedErr := errors.New("cold start outage")
			started := make(chan struct{})
			release := make(chan struct{})
			var startedOnce sync.Once

			provider := &mockDataProvider{
				onQuery: func(ctx context.Context) ([][]interface{}, error) {
					startedOnce.Do(func() { close(started) })
					<-release
					return nil, expectedErr
				},
			}
			c := NewCachedURLMap(time.Minute, provider)

			const numCallers = 8
			errs := make(chan error, numCallers)
			var wg sync.WaitGroup
			for range numCallers {
				wg.Add(1)
				go func() {
					defer wg.Done()
					_, err := c.Get(ctx, "docs")
					errs <- err
				}()
			}

			<-started
			// Wait until all callers are durably blocked on the in-flight cold start.
			synctest.Wait()
			close(release)

			wg.Wait()
			close(errs)

			for err := range errs {
				if !errors.Is(err, expectedErr) {
					t.Errorf("expected error %v, got %v", expectedErr, err)
				}
			}
			if provider.CallCount() != 1 {
				t.Fatalf("expected exactly 1 provider call during concurrent cold-start failure, got %d", provider.CallCount())
			}

			// Subsequent retry starts a fresh query immediately.
			provider.SetOnQuery(nil)
			provider.SetResult([][]interface{}{
				{"docs", "https://golang.org/after-outage"},
			}, nil)
			u, err := c.Get(ctx, "docs")
			if err != nil {
				t.Fatalf("expected retry to succeed, got %v", err)
			}
			if u == nil || u.String() != "https://golang.org/after-outage" {
				t.Fatalf("expected recovered URL, got %v", u)
			}
			if provider.CallCount() != 2 {
				t.Errorf("expected 2 provider calls after retry, got %d", provider.CallCount())
			}
		})
	})

	t.Run("cold-start waiter honors ctx.Done without aborting leader", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			started := make(chan struct{})
			release := make(chan struct{})
			var startedOnce sync.Once

			provider := &mockDataProvider{
				onQuery: func(ctx context.Context) ([][]interface{}, error) {
					startedOnce.Do(func() { close(started) })
					<-release
					return [][]interface{}{
						{"docs", "https://golang.org/ready"},
					}, nil
				},
			}
			c := NewCachedURLMap(time.Minute, provider)

			type res struct {
				u   *url.URL
				err error
			}
			leaderDone := make(chan res, 1)
			go func() {
				u, err := c.Get(ctx, "docs")
				leaderDone <- res{u: u, err: err}
			}()

			<-started

			waiterCtx, cancelWaiter := context.WithCancel(ctx)
			waiterDone := make(chan res, 1)
			go func() {
				u, err := c.Get(waiterCtx, "docs")
				waiterDone <- res{u: u, err: err}
			}()

			// Wait until waiter is blocked waiting on call.done / waiterCtx.Done.
			synctest.Wait()
			cancelWaiter()

			wr := <-waiterDone
			if !errors.Is(wr.err, context.Canceled) {
				close(release)
				t.Fatalf("expected waiter to get context.Canceled, got u=%v err=%v", wr.u, wr.err)
			}

			// Leader still completes cleanly when released.
			close(release)
			lr := <-leaderDone
			if lr.err != nil {
				t.Fatalf("expected leader to succeed, got %v", lr.err)
			}
			if lr.u == nil || lr.u.String() != "https://golang.org/ready" {
				t.Fatalf("expected https://golang.org/ready, got %v", lr.u)
			}
			if provider.CallCount() != 1 {
				t.Errorf("expected 1 provider call, got %d", provider.CallCount())
			}
		})
	})

	t.Run("loaded empty sheet is treated as cached (not cold)", func(t *testing.T) {
		t.Parallel()
		clock := newFakeClock()
		provider := &mockDataProvider{
			rows: [][]interface{}{},
		}
		c := NewCachedURLMap(time.Minute, provider)
		c.now = clock.Now

		u, err := c.Get(ctx, "docs")
		if err != nil {
			t.Fatalf("unexpected error on initial empty load: %v", err)
		}
		if u != nil {
			t.Fatalf("expected nil URL for empty sheet, got %v", u)
		}
		if provider.CallCount() != 1 {
			t.Fatalf("expected 1 provider call, got %d", provider.CallCount())
		}

		// Subsequent calls within TTL must not re-query the provider.
		u, err = c.Get(ctx, "docs")
		if err != nil || u != nil {
			t.Fatalf("expected (nil, nil), got (%v, %v)", u, err)
		}
		snap, err := c.Snapshot(ctx)
		if err != nil || len(snap) != 0 {
			t.Fatalf("expected empty snapshot with nil error, got (%v, %v)", snap, err)
		}
		if provider.CallCount() != 1 {
			t.Errorf("expected empty sheet to stay cached within TTL (1 call), got %d", provider.CallCount())
		}

		// After TTL expires and provider fails, serve cached empty map instead of returning error.
		clock.Advance(time.Minute + time.Second)
		provider.SetResult(nil, errors.New("sheets unavailable"))

		u, err = c.Get(ctx, "docs")
		if err != nil {
			t.Errorf("expected nil error when falling back to cached empty map, got %v", err)
		}
		if u != nil {
			t.Errorf("expected nil URL from cached empty map, got %v", u)
		}
		if provider.CallCount() != 2 {
			t.Errorf("expected 2 provider calls after expiry, got %d", provider.CallCount())
		}
	})

	t.Run("returns error when empty cache refresh fails", func(t *testing.T) {
		t.Parallel()
		expectedErr := errors.New("provider unavailable")
		provider := &mockDataProvider{
			err: expectedErr,
		}
		c := NewCachedURLMap(time.Minute, provider)

		u, err := c.Get(ctx, "docs")
		if err == nil {
			t.Fatalf("expected error, got nil with url: %v", u)
		}
		if !errors.Is(err, expectedErr) {
			t.Errorf("expected error %v, got %v", expectedErr, err)
		}
	})

	t.Run("cold start failure does not poison cache on immediate retry", func(t *testing.T) {
		t.Parallel()
		provider := &mockDataProvider{
			err: errors.New("temporary failure"),
		}
		c := NewCachedURLMap(time.Hour, provider)

		if _, err := c.Get(ctx, "docs"); err == nil {
			t.Fatal("expected initial cold-start error, got nil")
		}

		provider.SetResult([][]interface{}{
			{"docs", "https://golang.org/recovered"},
		}, nil)

		u, err := c.Get(ctx, "docs")
		if err != nil {
			t.Fatalf("expected immediate retry to succeed, got error: %v", err)
		}
		if u == nil || u.String() != "https://golang.org/recovered" {
			t.Errorf("expected https://golang.org/recovered, got %v", u)
		}
		if provider.CallCount() != 2 {
			t.Errorf("expected 2 provider calls, got %d", provider.CallCount())
		}
	})

	t.Run("detaches refresh from canceled caller context", func(t *testing.T) {
		t.Parallel()
		var queryCtxErr error
		provider := &mockDataProvider{
			onQuery: func(qctx context.Context) ([][]interface{}, error) {
				queryCtxErr = qctx.Err()
				return [][]interface{}{
					{"docs", "https://golang.org/detached"},
				}, nil
			},
		}
		c := NewCachedURLMap(time.Minute, provider)

		canceledCtx, cancel := context.WithCancel(context.Background())
		cancel()

		u, err := c.Get(canceledCtx, "docs")
		if err != nil {
			t.Fatalf("expected refresh to succeed despite canceled caller ctx, got %v", err)
		}
		if queryCtxErr != nil {
			t.Errorf("expected provider query ctx to be detached from cancellation, got %v", queryCtxErr)
		}
		if u == nil || u.String() != "https://golang.org/detached" {
			t.Errorf("expected https://golang.org/detached, got %v", u)
		}
	})

	t.Run("baseCtx cancellation aborts in-flight refresh while preserving caller context values", func(t *testing.T) {
		t.Parallel()
		type ctxKey string
		const traceKey ctxKey = "trace-id"

		baseCtx, cancelBase := context.WithCancel(context.Background())
		callerCtx, cancelCaller := context.WithCancel(context.WithValue(context.Background(), traceKey, "trace-xyz"))

		started := make(chan struct{})
		callerCanceled := make(chan struct{})
		checkedCallerCancel := make(chan struct{})

		var (
			gotTraceVal          any
			errAfterCallerCancel error
		)
		provider := &mockDataProvider{
			onQuery: func(qctx context.Context) ([][]interface{}, error) {
				gotTraceVal = qctx.Value(traceKey)
				close(started)
				<-callerCanceled
				errAfterCallerCancel = qctx.Err()
				close(checkedCallerCancel)
				<-qctx.Done()
				return nil, qctx.Err()
			},
		}
		c := NewCachedURLMapWithContext(baseCtx, time.Minute, provider)

		done := make(chan error, 1)
		go func() {
			_, err := c.Get(callerCtx, "docs")
			done <- err
		}()

		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for provider query to start")
		}

		// Canceling callerCtx must NOT cancel the refresh context.
		cancelCaller()
		close(callerCanceled)

		select {
		case <-checkedCallerCancel:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for caller-cancel check")
		}

		if errAfterCallerCancel != nil {
			cancelBase()
			t.Fatalf("expected refresh ctx to remain active after caller cancel, got %v", errAfterCallerCancel)
		}
		if gotTraceVal != "trace-xyz" {
			cancelBase()
			t.Errorf("expected caller context value %q to be preserved, got %v", "trace-xyz", gotTraceVal)
		}

		// Canceling baseCtx MUST abort the in-flight refresh promptly.
		cancelBase()

		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("expected context.Canceled after baseCtx cancel, got %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for refresh to abort on baseCtx cancellation")
		}
	})

	t.Run("concurrent access safety under updates and transient errors", func(t *testing.T) {
		t.Parallel()
		clock := newFakeClock()
		var queryNum sync.Mutex
		n := 0
		provider := &mockDataProvider{
			onQuery: func(ctx context.Context) ([][]interface{}, error) {
				queryNum.Lock()
				n++
				cur := n
				queryNum.Unlock()
				// Inject transient errors after initial load.
				if cur > 1 && cur%3 == 0 {
					return nil, errors.New("transient error")
				}
				return [][]interface{}{
					{"k1", "https://example.com/1"},
					{"k2", "https://example.com/2"},
				}, nil
			},
		}
		c := NewCachedURLMap(time.Second, provider)
		c.now = clock.Now

		// Warm up once so transient errors always fall back to stale data.
		if _, err := c.Get(ctx, "k1"); err != nil {
			t.Fatalf("warmup failed: %v", err)
		}

		var wg sync.WaitGroup
		const numWorkers = 20
		errCh := make(chan error, numWorkers*50)

		// Background clock advancer triggering periodic refreshes concurrently.
		doneAdvancing := make(chan struct{})
		go func() {
			for i := 0; i < 30; i++ {
				clock.Advance(2 * time.Second)
			}
			close(doneAdvancing)
		}()

		for i := range numWorkers {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				key := "k1"
				want := "https://example.com/1"
				if idx%2 == 0 {
					key = "k2"
					want = "https://example.com/2"
				}
				for j := range 50 {
					if j%2 == 0 {
						u, err := c.Get(ctx, key)
						if err != nil {
							errCh <- fmt.Errorf("Get(%q): unexpected error: %w", key, err)
							return
						}
						if u == nil || u.String() != want {
							errCh <- fmt.Errorf("Get(%q): expected %s, got %v", key, want, u)
							return
						}
					} else {
						snap, err := c.Snapshot(ctx)
						if err != nil {
							errCh <- fmt.Errorf("Snapshot: unexpected error: %w", err)
							return
						}
						if snap[key] == nil || snap[key].String() != want {
							errCh <- fmt.Errorf("Snapshot[%q]: expected %s, got %v", key, want, snap[key])
							return
						}
					}
				}
			}(i)
		}

		wg.Wait()
		<-doneAdvancing
		close(errCh)

		for err := range errCh {
			t.Error(err)
		}
	})
}

func FuzzValidateHTTPURL(f *testing.F) {
	seeds := []string{
		"",
		"https://example.com",
		"http://example.com:8080/path?q=1#frag",
		"http://:80",
		"https://user@:443",
		"javascript:alert(1)",
		"//example.com/path",
		"http://[::1]:8080",
	}
	for _, s := range seeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		u, err := ValidateHTTPURL(raw)
		if err != nil {
			if u != nil {
				t.Fatalf("expected nil URL when error is non-nil for %q", raw)
			}
			return
		}
		if u == nil {
			t.Fatalf("expected non-nil URL when error is nil for %q", raw)
		}
		if u.Scheme != "http" && u.Scheme != "https" {
			t.Fatalf("accepted non-http(s) scheme %q for %q", u.Scheme, raw)
		}
		if u.Host == "" || u.Hostname() == "" {
			t.Fatalf("accepted empty host/hostname for %q (host=%q hostname=%q)", raw, u.Host, u.Hostname())
		}
	})
}

func FuzzParseURLMap(f *testing.F) {
	f.Add(" /GH/ ", "https://github.com")
	f.Add("/ /a/ /", "https://example.com/a")
	f.Add("CAFÉ", "https://example.com/cafe")
	f.Add("///", "https://example.com")
	f.Add("bad", "javascript:alert(1)")
	f.Add("hostless", "http://:80")

	f.Fuzz(func(t *testing.T, key, val string) {
		m := ParseURLMap([][]interface{}{{key, val}})
		for k, u := range m {
			if k == "" {
				t.Fatalf("ParseURLMap produced empty key for (%q, %q)", key, val)
			}
			if u == nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
				t.Fatalf("ParseURLMap produced invalid URL %v for (%q, %q)", u, key, val)
			}
		}
	})
}

func BenchmarkCachedURLMap_Snapshot(b *testing.B) {
	provider := &mockDataProvider{
		rows: [][]interface{}{
			{"docs", "https://pkg.go.dev"},
			{"docs/go", "https://golang.org/doc"},
			{"gh", "https://github.com"},
		},
	}
	c := NewCachedURLMap(time.Hour, provider)
	ctx := context.Background()
	if _, err := c.Snapshot(ctx); err != nil {
		b.Fatal(err)
	}

	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			if _, err := c.Snapshot(ctx); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func BenchmarkParseURLMap(b *testing.B) {
	rows := make([][]interface{}, 500)
	for i := range rows {
		rows[i] = []interface{}{
			fmt.Sprintf(" /Team%d/Docs/Link%d/ ", i%10, i),
			fmt.Sprintf("https://example.com/team/%d/link/%d", i%10, i),
		}
	}

	b.ResetTimer()
	for range b.N {
		_ = ParseURLMap(rows)
	}
}
