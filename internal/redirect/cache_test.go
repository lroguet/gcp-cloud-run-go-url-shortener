package redirect

import (
	"context"
	"errors"
	"net/url"
	"sync"
	"testing"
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

func TestValidateHTTPURL(t *testing.T) {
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
	}

	for _, tc := range validCases {
		t.Run("accepts "+tc.name, func(t *testing.T) {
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
			u, err := ValidateHTTPURL(tc.input)
			if err == nil {
				t.Errorf("expected error for %q, got nil (url=%v)", tc.input, u)
			}
		})
	}
}

func TestParseURLMap(t *testing.T) {
	tests := []struct {
		name     string
		input    [][]interface{}
		expected map[string]string // key -> URL string
	}{
		{
			name:     "empty input",
			input:    [][]interface{}{},
			expected: map[string]string{},
		},
		{
			name: "valid rows with case normalization",
			input: [][]interface{}{
				{"GH", "https://github.com"},
				{"docs", "https://pkg.go.dev"},
				{"Mixed/Case", "https://example.com/mixed"},
				{"http-link", "http://example.com/plain"},
			},
			expected: map[string]string{
				"gh":         "https://github.com",
				"docs":       "https://pkg.go.dev",
				"mixed/case": "https://example.com/mixed",
				"http-link":  "http://example.com/plain",
			},
		},
		{
			name: "trims whitespace and slashes from keys and skips empty after trim",
			input: [][]interface{}{
				{" /GH/ ", "https://github.com"},
				{" /a/b/ ", "https://example.com/ab"},
				{"/", "https://example.com/root"},
				{"///", "https://example.com/slashes"},
				{"   ", "https://example.com/spaces"},
				{" / ", "https://example.com/spaced-slash"},
			},
			expected: map[string]string{
				"gh":  "https://github.com",
				"a/b": "https://example.com/ab",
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
			res := ParseURLMap(tc.input)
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
	ctx := context.Background()

	t.Run("loads data on first Get call", func(t *testing.T) {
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

	t.Run("serves from cache within TTL", func(t *testing.T) {
		provider := &mockDataProvider{
			rows: [][]interface{}{
				{"docs", "https://golang.org"},
			},
		}
		c := NewCachedURLMap(time.Hour, provider)

		_, _ = c.Get(ctx, "docs")
		_, _ = c.Get(ctx, "docs")
		_, _ = c.Get(ctx, "docs")

		if provider.CallCount() != 1 {
			t.Errorf("expected 1 call within TTL, got %d", provider.CallCount())
		}
	})

	t.Run("refreshes cache when TTL expires", func(t *testing.T) {
		provider := &mockDataProvider{
			rows: [][]interface{}{
				{"docs", "https://golang.org/v1"},
			},
		}
		c := NewCachedURLMap(15*time.Millisecond, provider)

		u1, err := c.Get(ctx, "docs")
		if err != nil || u1 == nil || u1.String() != "https://golang.org/v1" {
			t.Fatalf("expected v1, got %v (err=%v)", u1, err)
		}

		// Wait for TTL to expire
		time.Sleep(25 * time.Millisecond)

		// Update provider data
		provider.SetResult([][]interface{}{
			{"docs", "https://golang.org/v2"},
		}, nil)

		u2, err := c.Get(ctx, "docs")
		if err != nil || u2 == nil || u2.String() != "https://golang.org/v2" {
			t.Fatalf("expected v2, got %v (err=%v)", u2, err)
		}
		if provider.CallCount() != 2 {
			t.Errorf("expected 2 calls, got %d", provider.CallCount())
		}
	})

	t.Run("stale-while-revalidate fallback on refresh failure", func(t *testing.T) {
		provider := &mockDataProvider{
			rows: [][]interface{}{
				{"docs", "https://golang.org"},
			},
		}
		c := NewCachedURLMap(15*time.Millisecond, provider)

		// Initial successful load
		u, err := c.Get(ctx, "docs")
		if err != nil || u == nil {
			t.Fatalf("initial load failed: %v", err)
		}

		// Expire TTL and make provider return error
		time.Sleep(25 * time.Millisecond)
		provider.SetResult(nil, errors.New("sheets API timeout"))

		// Subsequent Get should serve stale data without error
		uStale, err := c.Get(ctx, "docs")
		if err != nil {
			t.Errorf("expected nil error on stale fallback, got: %v", err)
		}
		if uStale == nil || uStale.String() != "https://golang.org" {
			t.Errorf("expected stale URL https://golang.org, got %v", uStale)
		}
	})

	t.Run("stale-while-revalidate failure backoff", func(t *testing.T) {
		provider := &mockDataProvider{
			rows: [][]interface{}{
				{"docs", "https://golang.org/v1"},
			},
		}
		c := NewCachedURLMap(50*time.Millisecond, provider)

		// Initial load (call 1)
		u, err := c.Get(ctx, "docs")
		if err != nil || u == nil || u.String() != "https://golang.org/v1" {
			t.Fatalf("initial load failed: u=%v err=%v", u, err)
		}
		if provider.CallCount() != 1 {
			t.Fatalf("expected 1 provider call, got %d", provider.CallCount())
		}

		// Expire TTL and make provider fail (call 2)
		time.Sleep(70 * time.Millisecond)
		provider.SetResult(nil, errors.New("sheets API error"))

		uStale, err := c.Get(ctx, "docs")
		if err != nil {
			t.Fatalf("expected nil error on stale fallback, got %v", err)
		}
		if uStale == nil || uStale.String() != "https://golang.org/v1" {
			t.Fatalf("expected stale v1, got %v", uStale)
		}
		if provider.CallCount() != 2 {
			t.Fatalf("expected 2 provider calls after failed refresh, got %d", provider.CallCount())
		}

		// Immediate subsequent calls within TTL must serve stale data without calling provider again
		for i := 0; i < 5; i++ {
			uAgain, err := c.Get(ctx, "docs")
			if err != nil {
				t.Fatalf("call %d: expected nil error during failure backoff, got %v", i, err)
			}
			if uAgain == nil || uAgain.String() != "https://golang.org/v1" {
				t.Fatalf("call %d: expected stale v1, got %v", i, uAgain)
			}
		}
		if provider.CallCount() != 2 {
			t.Errorf("expected provider call count to stay 2 during failure backoff, got %d", provider.CallCount())
		}

		// After TTL elapses again and provider recovers, it refreshes to new data (call 3)
		time.Sleep(70 * time.Millisecond)
		provider.SetResult([][]interface{}{
			{"docs", "https://golang.org/v2"},
		}, nil)

		uFresh, err := c.Get(ctx, "docs")
		if err != nil {
			t.Fatalf("expected nil error on recovery, got %v", err)
		}
		if uFresh == nil || uFresh.String() != "https://golang.org/v2" {
			t.Fatalf("expected recovered v2, got %v", uFresh)
		}
		if provider.CallCount() != 3 {
			t.Errorf("expected 3 provider calls after recovery, got %d", provider.CallCount())
		}
	})

	t.Run("non-blocking concurrent reads during slow warm refresh", func(t *testing.T) {
		provider := &mockDataProvider{
			rows: [][]interface{}{
				{"docs", "https://golang.org/v1"},
			},
		}
		c := NewCachedURLMap(20*time.Millisecond, provider)

		// Initial warm load
		u, err := c.Get(ctx, "docs")
		if err != nil || u == nil || u.String() != "https://golang.org/v1" {
			t.Fatalf("initial load failed: u=%v err=%v", u, err)
		}

		// Wait for TTL expiry
		time.Sleep(35 * time.Millisecond)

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

		// Start slow refresh via first goroutine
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

		// While refresh is still blocked, concurrent Get and Snapshot must return stale data immediately
		concurrentDone := make(chan error, 1)
		go func() {
			got, err := c.Get(ctx, "docs")
			if err != nil {
				concurrentDone <- err
				return
			}
			if got == nil || got.String() != "https://golang.org/v1" {
				concurrentDone <- errors.New("concurrent Get did not return stale v1")
				return
			}
			snap, err := c.Snapshot(ctx)
			if err != nil {
				concurrentDone <- err
				return
			}
			if snap["docs"] == nil || snap["docs"].String() != "https://golang.org/v1" {
				concurrentDone <- errors.New("concurrent Snapshot did not return stale v1")
				return
			}
			concurrentDone <- nil
		}()

		select {
		case err := <-concurrentDone:
			if err != nil {
				close(release)
				t.Fatalf("concurrent read failed: %v", err)
			}
		case <-time.After(500 * time.Millisecond):
			close(release)
			t.Fatal("concurrent Get/Snapshot blocked while warm refresh was in-flight")
		}

		if provider.CallCount() != 2 {
			close(release)
			t.Fatalf("expected 2 provider calls (initial + 1 in-flight), got %d", provider.CallCount())
		}

		// Unblock slow refresh
		close(release)

		select {
		case r := <-g1Done:
			if r.err != nil {
				t.Fatalf("first caller returned error: %v", r.err)
			}
			if r.u == nil {
				t.Fatal("first caller returned nil URL")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for first caller to complete")
		}

		// Subsequent calls should see the refreshed v2 data
		deadline := time.Now().Add(500 * time.Millisecond)
		for {
			got, err := c.Get(ctx, "docs")
			if err != nil {
				t.Fatalf("post-refresh Get error: %v", err)
			}
			if got != nil && got.String() == "https://golang.org/v2" {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("expected refreshed v2 after unblocking, got %v", got)
			}
			time.Sleep(5 * time.Millisecond)
		}
	})

	t.Run("cold start serializes concurrent callers", func(t *testing.T) {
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
		start := make(chan struct{})
		results := make(chan *url.URL, numCallers)
		errs := make(chan error, numCallers)

		var wg sync.WaitGroup
		for i := 0; i < numCallers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				u, err := c.Get(ctx, "docs")
				if err != nil {
					errs <- err
					return
				}
				results <- u
			}()
		}

		close(start)

		select {
		case <-started:
		case <-time.After(2 * time.Second):
			close(release)
			t.Fatal("timed out waiting for cold-start provider query")
		}

		// Allow sibling callers to queue up on the cold-start lock
		time.Sleep(25 * time.Millisecond)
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

	t.Run("loaded empty sheet is treated as cached (not cold)", func(t *testing.T) {
		provider := &mockDataProvider{
			rows: [][]interface{}{},
		}
		c := NewCachedURLMap(40*time.Millisecond, provider)

		// Initial load of an empty sheet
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

		// Subsequent calls within TTL must not re-query the provider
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

		// After TTL expires and provider fails, serve cached empty map instead of returning error
		time.Sleep(60 * time.Millisecond)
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
		expectedErr := errors.New("provider unavailable")
		provider := &mockDataProvider{
			err: expectedErr,
		}
		c := NewCachedURLMap(time.Minute, provider)

		u, err := c.Get(ctx, "docs")
		if err == nil {
			t.Fatalf("expected error, got nil with url: %v", u)
		}
		if !errors.Is(err, expectedErr) && err.Error() != expectedErr.Error() {
			t.Errorf("expected error %v, got %v", expectedErr, err)
		}
	})

	t.Run("cold start failure does not poison cache on immediate retry", func(t *testing.T) {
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

	t.Run("concurrent access safety", func(t *testing.T) {
		provider := &mockDataProvider{
			rows: [][]interface{}{
				{"k1", "https://example.com/1"},
				{"k2", "https://example.com/2"},
			},
		}
		c := NewCachedURLMap(5*time.Millisecond, provider)

		var wg sync.WaitGroup
		const numWorkers = 20
		for i := 0; i < numWorkers; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				key := "k1"
				if idx%2 == 0 {
					key = "k2"
				}
				for j := 0; j < 50; j++ {
					_, _ = c.Get(ctx, key)
					time.Sleep(time.Millisecond)
				}
			}(i)
		}
		wg.Wait()
	})
}
