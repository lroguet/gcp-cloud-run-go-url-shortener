package redirect

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

var _ http.Handler = (*Server)(nil)

// trackingBody is a ReadCloser that tracks whether Close() was called.
type trackingBody struct {
	io.Reader
	closed atomic.Bool
}

func (b *trackingBody) Close() error {
	b.closed.Store(true)
	return nil
}

func TestPrepRedirect(t *testing.T) {
	t.Run("appends path when base has no trailing slash", func(t *testing.T) {
		base, _ := url.Parse("https://example.com/api")
		res := prepRedirect(base, "v1/users", nil)
		expected := "https://example.com/api/v1/users"
		if res.String() != expected {
			t.Errorf("expected %q, got %q", expected, res.String())
		}
	})

	t.Run("appends path when base has trailing slash", func(t *testing.T) {
		base, _ := url.Parse("https://example.com/api/")
		res := prepRedirect(base, "v1/users", nil)
		expected := "https://example.com/api/v1/users"
		if res.String() != expected {
			t.Errorf("expected %q, got %q", expected, res.String())
		}
	})

	t.Run("leaves path unchanged when addPath is empty", func(t *testing.T) {
		base, _ := url.Parse("https://example.com/api")
		res := prepRedirect(base, "", nil)
		expected := "https://example.com/api"
		if res.String() != expected {
			t.Errorf("expected %q, got %q", expected, res.String())
		}
	})

	t.Run("preserves base RawQuery verbatim when incoming query is nil or empty", func(t *testing.T) {
		base, _ := url.Parse("https://example.com/s?b=2&a=1")

		resNil := prepRedirect(base, "", nil)
		if resNil.RawQuery != "b=2&a=1" {
			t.Errorf("nil query: expected RawQuery %q, got %q", "b=2&a=1", resNil.RawQuery)
		}
		if resNil.String() != "https://example.com/s?b=2&a=1" {
			t.Errorf("nil query: expected %q, got %q", "https://example.com/s?b=2&a=1", resNil.String())
		}

		resEmpty := prepRedirect(base, "", url.Values{})
		if resEmpty.RawQuery != "b=2&a=1" {
			t.Errorf("empty query: expected RawQuery %q, got %q", "b=2&a=1", resEmpty.RawQuery)
		}
		if resEmpty.String() != "https://example.com/s?b=2&a=1" {
			t.Errorf("empty query: expected %q, got %q", "https://example.com/s?b=2&a=1", resEmpty.String())
		}
	})

	t.Run("clears stale RawPath when appending path to base with encoded segments", func(t *testing.T) {
		base, err := url.Parse("https://example.com/a%2Fb")
		if err != nil {
			t.Fatalf("failed to parse base url: %v", err)
		}
		if base.RawPath == "" {
			t.Fatalf("expected base URL to have non-empty RawPath")
		}

		res := prepRedirect(base, "sub", nil)
		if res.RawPath != "" {
			t.Errorf("expected stale RawPath to be cleared, got %q", res.RawPath)
		}
		if !strings.Contains(res.String(), "/sub") {
			t.Errorf("expected resulting URL to contain '/sub', got %q", res.String())
		}
		// Ensure base URL's RawPath was not mutated.
		if base.RawPath != "/a%2Fb" {
			t.Errorf("base.RawPath mutated: expected %q, got %q", "/a%2Fb", base.RawPath)
		}
	})

	t.Run("merges query parameters", func(t *testing.T) {
		base, _ := url.Parse("https://example.com/search?engine=google")
		query := url.Values{
			"q":    []string{"golang"},
			"page": []string{"2"},
		}
		res := prepRedirect(base, "", query)

		q := res.Query()
		if q.Get("engine") != "google" {
			t.Errorf("expected engine=google, got %q", q.Get("engine"))
		}
		if q.Get("q") != "golang" {
			t.Errorf("expected q=golang, got %q", q.Get("q"))
		}
		if q.Get("page") != "2" {
			t.Errorf("expected page=2, got %q", q.Get("page"))
		}
	})

	t.Run("preserves multi-value query parameters", func(t *testing.T) {
		base, _ := url.Parse("https://example.com/tags")
		query := url.Values{
			"tag": []string{"go", "cloud"},
		}
		res := prepRedirect(base, "", query)

		q := res.Query()
		tags := q["tag"]
		if len(tags) != 2 || tags[0] != "go" || tags[1] != "cloud" {
			t.Errorf("expected tags [go, cloud], got %v", tags)
		}
	})

	t.Run("appends overlapping query parameter keys", func(t *testing.T) {
		base, _ := url.Parse("https://example.com/search?tag=base")
		query := url.Values{
			"tag": []string{"req"},
		}
		res := prepRedirect(base, "", query)

		tags := res.Query()["tag"]
		if len(tags) != 2 || tags[0] != "base" || tags[1] != "req" {
			t.Errorf("expected tags [base, req], got %v", tags)
		}
	})

	t.Run("does not mutate original base URL", func(t *testing.T) {
		originalPath := "/base"
		originalQuery := "init=1"
		base, _ := url.Parse("https://example.com" + originalPath + "?" + originalQuery)

		// First prepRedirect with subpath and query
		res1 := prepRedirect(base, "sub1", url.Values{"k1": []string{"v1"}})
		if res1.Path != "/base/sub1" {
			t.Errorf("res1 path expected /base/sub1, got %q", res1.Path)
		}

		// Ensure original base is untouched
		if base.Path != originalPath {
			t.Errorf("base.Path mutated: expected %q, got %q", originalPath, base.Path)
		}
		if base.RawQuery != originalQuery {
			t.Errorf("base.RawQuery mutated: expected %q, got %q", originalQuery, base.RawQuery)
		}

		// Second prepRedirect with different subpath
		res2 := prepRedirect(base, "sub2", url.Values{"k2": []string{"v2"}})
		if res2.Path != "/base/sub2" {
			t.Errorf("res2 path expected /base/sub2, got %q", res2.Path)
		}
		if base.Path != originalPath {
			t.Errorf("base.Path mutated after second call: expected %q, got %q", originalPath, base.Path)
		}
	})
}

func TestServer_FindRedirect(t *testing.T) {
	ctx := context.Background()

	provider := &mockDataProvider{
		rows: [][]interface{}{
			{"docs", "https://pkg.go.dev"},
			{"docs/go", "https://golang.org/doc"},
			{"team/chat", "https://chat.example.com"},
		},
	}
	srv := NewServer(NewCachedURLMap(time.Hour, provider), "", "")

	tests := []struct {
		name        string
		path        string
		query       string
		expectedURL string
		expectFound bool
	}{
		{
			name:        "exact match single segment",
			path:        "/docs",
			expectedURL: "https://pkg.go.dev",
			expectFound: true,
		},
		{
			name:        "exact match multi-segment",
			path:        "/docs/go",
			expectedURL: "https://golang.org/doc",
			expectFound: true,
		},
		{
			name:        "prefix match with single discarded segment",
			path:        "/docs/net/http",
			expectedURL: "https://pkg.go.dev/net/http",
			expectFound: true,
		},
		{
			name:        "prefix match on multi-segment shortcut",
			path:        "/team/chat/channels/general",
			expectedURL: "https://chat.example.com/channels/general",
			expectFound: true,
		},
		{
			name:        "redirect preserves query parameters",
			path:        "/docs",
			query:       "tab=packages",
			expectedURL: "https://pkg.go.dev?tab=packages",
			expectFound: true,
		},
		{
			name:        "redirect appends subpath and query parameters",
			path:        "/docs/std",
			query:       "q=bytes",
			expectedURL: "https://pkg.go.dev/std?q=bytes",
			expectFound: true,
		},
		{
			name:        "trailing slash on single-segment shortcut",
			path:        "/docs/",
			expectedURL: "https://pkg.go.dev",
			expectFound: true,
		},
		{
			name:        "trailing slash on multi-segment shortcut",
			path:        "/docs/go/",
			expectedURL: "https://golang.org/doc",
			expectFound: true,
		},
		{
			name:        "case-insensitive shortcut preserves subpath casing",
			path:        "/DOCS/Net/HTTP",
			expectedURL: "https://pkg.go.dev/Net/HTTP",
			expectFound: true,
		},
		{
			name:        "unknown shortcut",
			path:        "/unknown",
			expectFound: false,
		},
		{
			name:        "root path",
			path:        "/",
			expectFound: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rawURL := tc.path
			if tc.query != "" {
				rawURL += "?" + tc.query
			}
			reqURL, err := url.Parse(rawURL)
			if err != nil {
				t.Fatalf("failed to parse url %q: %v", rawURL, err)
			}

			redir, err := srv.findRedirect(ctx, reqURL)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if !tc.expectFound {
				if redir != nil {
					t.Errorf("expected no redirect, got %v", redir)
				}
				return
			}

			if redir == nil {
				t.Fatalf("expected redirect to %q, got nil", tc.expectedURL)
			}
			if redir.String() != tc.expectedURL {
				t.Errorf("expected redirect %q, got %q", tc.expectedURL, redir.String())
			}
		})
	}

	t.Run("uses a single snapshot per request for multi-segment paths", func(t *testing.T) {
		p := &mockDataProvider{
			rows: [][]interface{}{
				{"a", "https://example.com/a"},
			},
		}
		tinyTTLSrv := NewServer(NewCachedURLMap(time.Nanosecond, p), "", "")

		reqURL, _ := url.Parse("/a/b/c/d")
		redir, err := tinyTTLSrv.findRedirect(ctx, reqURL)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if redir == nil || redir.String() != "https://example.com/a/b/c/d" {
			t.Fatalf("expected https://example.com/a/b/c/d, got %v", redir)
		}
		if p.CallCount() != 1 {
			t.Errorf("expected provider.Query to be called once for multi-segment path, got %d", p.CallCount())
		}
	})

	t.Run("returns error when db fails", func(t *testing.T) {
		errSrv := NewServer(NewCachedURLMap(time.Hour, &mockDataProvider{err: errors.New("db error")}), "", "")
		reqURL, _ := url.Parse("/docs")
		redir, err := errSrv.findRedirect(ctx, reqURL)
		if err == nil {
			t.Errorf("expected error from findRedirect, got redir: %v", redir)
		}
	})
}

func TestServer_Home(t *testing.T) {
	t.Run("returns 404 with HTML when homeRedirect is empty", func(t *testing.T) {
		srv := NewServer(nil, "", "")
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		rec := httptest.NewRecorder()

		srv.home(rec, req)

		if rec.Code != http.StatusNotFound {
			t.Errorf("expected status %d, got %d", http.StatusNotFound, rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
			t.Errorf("expected Content-Type %q, got %q", "text/html; charset=utf-8", ct)
		}
		body := rec.Body.String()
		if !strings.Contains(body, "<title>Not found</title>") {
			t.Errorf("expected HTML body with '<title>Not found</title>', got %s", body)
		}
	})

	t.Run("redirects when homeRedirect is configured", func(t *testing.T) {
		srv := NewServer(nil, "https://example.com/welcome", "")
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		rec := httptest.NewRecorder()

		srv.home(rec, req)

		if rec.Code != http.StatusFound {
			t.Errorf("expected status %d, got %d", http.StatusFound, rec.Code)
		}
		if loc := rec.Header().Get("Location"); loc != "https://example.com/welcome" {
			t.Errorf("expected Location header 'https://example.com/welcome', got %q", loc)
		}
	})
}

func TestServer_FourZeroFour(t *testing.T) {
	t.Run("returns 404 plain text when fourZeroFourRedirect is empty", func(t *testing.T) {
		srv := NewServer(nil, "", "")
		req := httptest.NewRequest(http.MethodGet, "/notfound", nil)
		rec := httptest.NewRecorder()

		srv.fourZeroFour(rec, req)

		if rec.Code != http.StatusNotFound {
			t.Errorf("expected status %d, got %d", http.StatusNotFound, rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); ct != "text/plain; charset=utf-8" {
			t.Errorf("expected Content-Type %q, got %q", "text/plain; charset=utf-8", ct)
		}
		if strings.TrimSpace(rec.Body.String()) != "404 not found" {
			t.Errorf("expected '404 not found', got %q", rec.Body.String())
		}
	})

	t.Run("redirects when fourZeroFourRedirect is configured", func(t *testing.T) {
		srv := NewServer(nil, "", "https://example.com/custom-404")
		req := httptest.NewRequest(http.MethodGet, "/notfound", nil)
		rec := httptest.NewRecorder()

		srv.fourZeroFour(rec, req)

		if rec.Code != http.StatusFound {
			t.Errorf("expected status %d, got %d", http.StatusFound, rec.Code)
		}
		if loc := rec.Header().Get("Location"); loc != "https://example.com/custom-404" {
			t.Errorf("expected Location header 'https://example.com/custom-404', got %q", loc)
		}
	})
}

func TestServer_Redirect(t *testing.T) {
	provider := &mockDataProvider{
		rows: [][]interface{}{
			{"docs", "https://pkg.go.dev"},
		},
	}
	srv := NewServer(NewCachedURLMap(time.Hour, provider), "", "")

	t.Run("redirects to target URL on match", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/docs", nil)
		rec := httptest.NewRecorder()

		srv.redirect(rec, req)

		if rec.Code != http.StatusFound {
			t.Errorf("expected %d, got %d", http.StatusFound, rec.Code)
		}
		if loc := rec.Header().Get("Location"); loc != "https://pkg.go.dev" {
			t.Errorf("expected Location 'https://pkg.go.dev', got %q", loc)
		}
	})

	t.Run("closes request body", func(t *testing.T) {
		body := &trackingBody{Reader: strings.NewReader("body content")}
		req := httptest.NewRequest(http.MethodPost, "/docs", body)
		rec := httptest.NewRecorder()

		srv.redirect(rec, req)

		if !body.closed.Load() {
			t.Errorf("expected request body to be closed")
		}
	})

	t.Run("handles nil request body without panicking", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/docs", nil)
		req.Body = nil
		rec := httptest.NewRecorder()

		srv.redirect(rec, req)

		if rec.Code != http.StatusFound {
			t.Errorf("expected %d, got %d", http.StatusFound, rec.Code)
		}
		if loc := rec.Header().Get("Location"); loc != "https://pkg.go.dev" {
			t.Errorf("expected Location 'https://pkg.go.dev', got %q", loc)
		}
	})

	t.Run("calls fourZeroFour when shortcut not found", func(t *testing.T) {
		srvWithCustom404 := NewServer(NewCachedURLMap(time.Hour, provider), "", "https://example.com/404")
		req := httptest.NewRequest(http.MethodGet, "/nonexistent", nil)
		rec := httptest.NewRecorder()

		srvWithCustom404.redirect(rec, req)

		if rec.Code != http.StatusFound {
			t.Errorf("expected %d, got %d", http.StatusFound, rec.Code)
		}
		if loc := rec.Header().Get("Location"); loc != "https://example.com/404" {
			t.Errorf("expected Location 'https://example.com/404', got %q", loc)
		}
	})

	t.Run("returns 500 with generic message without leaking internal error", func(t *testing.T) {
		errSrv := NewServer(
			NewCachedURLMap(time.Hour, &mockDataProvider{err: errors.New("secret sheet id or internal error")}),
			"",
			"",
		)
		req := httptest.NewRequest(http.MethodGet, "/docs", nil)
		rec := httptest.NewRecorder()

		errSrv.redirect(rec, req)

		if rec.Code != http.StatusInternalServerError {
			t.Errorf("expected %d, got %d", http.StatusInternalServerError, rec.Code)
		}
		body := rec.Body.String()
		if strings.Contains(body, "secret sheet id") || strings.Contains(body, "internal error") {
			t.Errorf("expected internal error details not to be leaked in response body, got %q", body)
		}
		if !strings.Contains(strings.ToLower(body), "internal server error") {
			t.Errorf("expected generic 'internal server error' message, got %q", body)
		}
	})
}

func TestServer_ServeHTTP(t *testing.T) {
	provider := &mockDataProvider{
		rows: [][]interface{}{
			{"docs", "https://golang.org"},
		},
	}
	srv := NewServer(NewCachedURLMap(time.Hour, provider), "https://example.com/home", "")

	t.Run("routes / to home", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		rec := httptest.NewRecorder()

		srv.ServeHTTP(rec, req)

		if rec.Code != http.StatusFound {
			t.Errorf("expected status %d, got %d", http.StatusFound, rec.Code)
		}
		if loc := rec.Header().Get("Location"); loc != "https://example.com/home" {
			t.Errorf("expected Location 'https://example.com/home', got %q", loc)
		}
	})

	t.Run("routes non-root to redirect", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/docs", nil)
		rec := httptest.NewRecorder()

		srv.ServeHTTP(rec, req)

		if rec.Code != http.StatusFound {
			t.Errorf("expected status %d, got %d", http.StatusFound, rec.Code)
		}
		if loc := rec.Header().Get("Location"); loc != "https://golang.org" {
			t.Errorf("expected Location 'https://golang.org', got %q", loc)
		}
	})
}

func TestNewHTTPServer(t *testing.T) {
	provider := &mockDataProvider{
		rows: [][]interface{}{
			{"docs", "https://pkg.go.dev"},
		},
	}
	srv := NewServer(NewCachedURLMap(time.Hour, provider), "https://example.com/home", "")

	httpSrv := NewHTTPServer(":8080", srv)
	if httpSrv.Addr != ":8080" {
		t.Errorf("expected Addr %q, got %q", ":8080", httpSrv.Addr)
	}
	if httpSrv.ReadHeaderTimeout <= 0 {
		t.Errorf("expected positive ReadHeaderTimeout, got %v", httpSrv.ReadHeaderTimeout)
	}
	if httpSrv.ReadTimeout <= 0 {
		t.Errorf("expected positive ReadTimeout, got %v", httpSrv.ReadTimeout)
	}
	if httpSrv.WriteTimeout <= 0 {
		t.Errorf("expected positive WriteTimeout, got %v", httpSrv.WriteTimeout)
	}
	if httpSrv.IdleTimeout <= 0 {
		t.Errorf("expected positive IdleTimeout, got %v", httpSrv.IdleTimeout)
	}
	if httpSrv.Handler == nil {
		t.Fatal("expected non-nil Handler")
	}

	t.Run("routes /", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		rec := httptest.NewRecorder()
		httpSrv.Handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusFound {
			t.Errorf("expected %d, got %d", http.StatusFound, rec.Code)
		}
		if loc := rec.Header().Get("Location"); loc != "https://example.com/home" {
			t.Errorf("expected Location %q, got %q", "https://example.com/home", loc)
		}
	})

	t.Run("routes /docs", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/docs", nil)
		rec := httptest.NewRecorder()
		httpSrv.Handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusFound {
			t.Errorf("expected %d, got %d", http.StatusFound, rec.Code)
		}
		if loc := rec.Header().Get("Location"); loc != "https://pkg.go.dev" {
			t.Errorf("expected Location %q, got %q", "https://pkg.go.dev", loc)
		}
	})
}
