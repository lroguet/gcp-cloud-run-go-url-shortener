package redirect

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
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

func assertSecurityHeaders(t *testing.T, h http.Header) {
	t.Helper()
	if got := h.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("expected X-Content-Type-Options %q, got %q", "nosniff", got)
	}
	if got := h.Get("Referrer-Policy"); got != "strict-origin-when-cross-origin" {
		t.Errorf("expected Referrer-Policy %q, got %q", "strict-origin-when-cross-origin", got)
	}
	if got := h.Get("X-Frame-Options"); got != "DENY" {
		t.Errorf("expected X-Frame-Options %q, got %q", "DENY", got)
	}
}

func TestPrepRedirect(t *testing.T) {
	t.Parallel()

	t.Run("appends path when base has no trailing slash", func(t *testing.T) {
		t.Parallel()
		base, _ := url.Parse("https://example.com/api")
		res := prepRedirect(base, "v1/users", nil)
		expected := "https://example.com/api/v1/users"
		if res.String() != expected {
			t.Errorf("expected %q, got %q", expected, res.String())
		}
	})

	t.Run("appends path when base has trailing slash", func(t *testing.T) {
		t.Parallel()
		base, _ := url.Parse("https://example.com/api/")
		res := prepRedirect(base, "v1/users", nil)
		expected := "https://example.com/api/v1/users"
		if res.String() != expected {
			t.Errorf("expected %q, got %q", expected, res.String())
		}
	})

	t.Run("appends path when base path is empty", func(t *testing.T) {
		t.Parallel()
		base, _ := url.Parse("https://example.com")
		res := prepRedirect(base, "v1/users", nil)
		expected := "https://example.com/v1/users"
		if res.String() != expected {
			t.Errorf("expected %q, got %q", expected, res.String())
		}
	})

	t.Run("leaves path unchanged when addPath is empty", func(t *testing.T) {
		t.Parallel()
		base, _ := url.Parse("https://example.com/api")
		res := prepRedirect(base, "", nil)
		expected := "https://example.com/api"
		if res.String() != expected {
			t.Errorf("expected %q, got %q", expected, res.String())
		}
	})

	t.Run("preserves fragment with subpath and query", func(t *testing.T) {
		t.Parallel()
		base, _ := url.Parse("https://example.com/docs#overview")
		res := prepRedirect(base, "guide", url.Values{"lang": []string{"go"}})
		expected := "https://example.com/docs/guide?lang=go#overview"
		if res.String() != expected {
			t.Errorf("expected %q, got %q", expected, res.String())
		}
	})

	t.Run("preserves base RawQuery verbatim when incoming query is nil or empty", func(t *testing.T) {
		t.Parallel()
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

	t.Run("preserves RawPath when addPath is empty", func(t *testing.T) {
		t.Parallel()
		base, err := url.Parse("https://example.com/a%2Fb")
		if err != nil {
			t.Fatalf("failed to parse base url: %v", err)
		}
		if base.RawPath == "" {
			t.Fatalf("expected base URL to have non-empty RawPath")
		}

		res := prepRedirect(base, "", url.Values{"k": []string{"v"}})
		if res.RawPath != "/a%2Fb" {
			t.Errorf("expected RawPath %q to be preserved, got %q", "/a%2Fb", res.RawPath)
		}
		if res.String() != "https://example.com/a%2Fb?k=v" {
			t.Errorf("expected %q, got %q", "https://example.com/a%2Fb?k=v", res.String())
		}
	})

	t.Run("clears stale RawPath when appending path to base with encoded segments", func(t *testing.T) {
		t.Parallel()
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
		t.Parallel()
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
		t.Parallel()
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
		t.Parallel()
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
		t.Parallel()
		originalPath := "/base"
		originalQuery := "init=1"
		base, _ := url.Parse("https://example.com" + originalPath + "?" + originalQuery)

		res1 := prepRedirect(base, "sub1", url.Values{"k1": []string{"v1"}})
		if res1.Path != "/base/sub1" {
			t.Errorf("res1 path expected /base/sub1, got %q", res1.Path)
		}

		if base.Path != originalPath {
			t.Errorf("base.Path mutated: expected %q, got %q", originalPath, base.Path)
		}
		if base.RawQuery != originalQuery {
			t.Errorf("base.RawQuery mutated: expected %q, got %q", originalQuery, base.RawQuery)
		}

		res2 := prepRedirect(base, "sub2", url.Values{"k2": []string{"v2"}})
		if res2.Path != "/base/sub2" {
			t.Errorf("res2 path expected /base/sub2, got %q", res2.Path)
		}
		if base.Path != originalPath {
			t.Errorf("base.Path mutated after second call: expected %q, got %q", originalPath, base.Path)
		}
	})
}

func TestNewServer_ValidatesRedirectURLs(t *testing.T) {
	t.Parallel()

	invalidURLs := []string{
		"javascript:alert(1)",
		"ftp://example.com",
		"//evil.example.com",
		"http://:80",
	}

	for _, bad := range invalidURLs {
		t.Run("rejects invalid URLs "+bad, func(t *testing.T) {
			t.Parallel()
			srv := NewServer(nil, bad, bad)

			// Home must fall back to 404 HTML instead of redirecting to invalid URL.
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			rec := httptest.NewRecorder()
			srv.home(rec, req)
			if rec.Code != http.StatusNotFound {
				t.Errorf("home(%q): expected status %d, got %d", bad, http.StatusNotFound, rec.Code)
			}
			if loc := rec.Header().Get("Location"); loc != "" {
				t.Errorf("home(%q): expected empty Location, got %q", bad, loc)
			}

			// 404 must fall back to plain-text 404 instead of redirecting to invalid URL.
			req404 := httptest.NewRequest(http.MethodGet, "/missing", nil)
			rec404 := httptest.NewRecorder()
			srv.fourZeroFour(rec404, req404)
			if rec404.Code != http.StatusNotFound {
				t.Errorf("fourZeroFour(%q): expected status %d, got %d", bad, http.StatusNotFound, rec404.Code)
			}
			if loc := rec404.Header().Get("Location"); loc != "" {
				t.Errorf("fourZeroFour(%q): expected empty Location, got %q", bad, loc)
			}
		})
	}
}

func TestServer_FindRedirect(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	provider := &mockDataProvider{
		rows: [][]interface{}{
			{"docs", "https://pkg.go.dev"},
			{"docs/go", "https://golang.org/doc"},
			{"team/chat", "https://chat.example.com"},
			{"CAFÉ", "https://example.com/cafe"},
			{"\u0130", "https://example.com/dotted-i"}, // Unicode case-fold changes byte length (2 -> 3 bytes)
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
			name:        "longest prefix with subpath matches multi-segment shortcut",
			path:        "/docs/go/intro",
			expectedURL: "https://golang.org/doc/intro",
			expectFound: true,
		},
		{
			name:        "longest prefix falls back to shorter shortcut with remaining subpath",
			path:        "/docs/rust/intro",
			expectedURL: "https://pkg.go.dev/rust/intro",
			expectFound: true,
		},
		{
			name:        "longest prefix case-insensitive preserves subpath casing",
			path:        "/DOCS/GO/Intro",
			expectedURL: "https://golang.org/doc/Intro",
			expectFound: true,
		},
		{
			name:        "prefix match with multi-segment remainder",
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
			name:        "trailing slash on subpath is preserved",
			path:        "/docs/sub/",
			expectedURL: "https://pkg.go.dev/sub/",
			expectFound: true,
		},
		{
			name:        "case-insensitive shortcut preserves subpath casing",
			path:        "/DOCS/Net/HTTP",
			expectedURL: "https://pkg.go.dev/Net/HTTP",
			expectFound: true,
		},
		{
			name:        "Unicode case-folding segment",
			path:        "/café/Menu",
			expectedURL: "https://example.com/cafe/Menu",
			expectFound: true,
		},
		{
			name:        "Unicode case-folding changing byte length preserves subpath",
			path:        "/\u0130/SubPath",
			expectedURL: "https://example.com/dotted-i/SubPath",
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
			t.Parallel()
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

	t.Run("handles huge multi-thousand-segment path without DoS", func(t *testing.T) {
		t.Parallel()
		hugePath := strings.Repeat("/A", 10000)
		reqURL := &url.URL{Path: hugePath}

		redir, err := srv.findRedirect(ctx, reqURL)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if redir != nil {
			t.Errorf("expected nil redirect for unknown huge path, got %v", redir)
		}

		// Also verify huge path with matching prefix works accurately.
		matchHuge := "/docs" + strings.Repeat("/sub", 5000)
		redir, err = srv.findRedirect(ctx, &url.URL{Path: matchHuge})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		expected := "https://pkg.go.dev" + strings.Repeat("/sub", 5000)
		if redir == nil || redir.String() != expected {
			t.Fatalf("expected huge matching redirect of len %d, got %v", len(expected), redir)
		}
	})

	t.Run("uses a single snapshot per request for multi-segment paths", func(t *testing.T) {
		t.Parallel()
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

	t.Run("returns nil when url map is empty", func(t *testing.T) {
		t.Parallel()
		emptySrv := NewServer(NewCachedURLMap(time.Hour, &mockDataProvider{rows: [][]interface{}{}}), "", "")
		reqURL, _ := url.Parse("/docs/go")
		redir, err := emptySrv.findRedirect(ctx, reqURL)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if redir != nil {
			t.Errorf("expected nil redirect for empty map, got %v", redir)
		}
	})

	t.Run("returns error when db fails", func(t *testing.T) {
		t.Parallel()
		errSrv := NewServer(NewCachedURLMap(time.Hour, &mockDataProvider{err: errors.New("db error")}), "", "")
		reqURL, _ := url.Parse("/docs")
		redir, err := errSrv.findRedirect(ctx, reqURL)
		if err == nil {
			t.Errorf("expected error from findRedirect, got redir: %v", redir)
		}
	})
}

func TestServer_Home(t *testing.T) {
	t.Parallel()

	t.Run("returns 404 with HTML and security headers when homeRedirect is empty", func(t *testing.T) {
		t.Parallel()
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
		assertSecurityHeaders(t, rec.Header())
		if csp := rec.Header().Get("Content-Security-Policy"); csp != "default-src 'none'" {
			t.Errorf("expected Content-Security-Policy %q, got %q", "default-src 'none'", csp)
		}
		body := rec.Body.String()
		if !strings.Contains(body, "<title>Not found</title>") {
			t.Errorf("expected HTML body with '<title>Not found</title>', got %s", body)
		}
	})

	t.Run("redirects with security and cache headers when homeRedirect is configured", func(t *testing.T) {
		t.Parallel()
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
		assertSecurityHeaders(t, rec.Header())
		if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Errorf("expected Cache-Control %q, got %q", "no-store", cc)
		}
	})
}

func TestServer_FourZeroFour(t *testing.T) {
	t.Parallel()

	t.Run("returns 404 plain text and security headers when fourZeroFourRedirect is empty", func(t *testing.T) {
		t.Parallel()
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
		assertSecurityHeaders(t, rec.Header())
		if strings.TrimSpace(rec.Body.String()) != "404 not found" {
			t.Errorf("expected '404 not found', got %q", rec.Body.String())
		}
	})

	t.Run("redirects with security and cache headers when fourZeroFourRedirect is configured", func(t *testing.T) {
		t.Parallel()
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
		assertSecurityHeaders(t, rec.Header())
		if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Errorf("expected Cache-Control %q, got %q", "no-store", cc)
		}
	})
}

func TestServer_Redirect(t *testing.T) {
	t.Parallel()

	provider := &mockDataProvider{
		rows: [][]interface{}{
			{"docs", "https://pkg.go.dev"},
		},
	}
	srv := NewServer(NewCachedURLMap(time.Hour, provider), "", "")

	t.Run("redirects to target URL on match with security and cache headers", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequest(http.MethodGet, "/docs", nil)
		rec := httptest.NewRecorder()

		srv.redirect(rec, req)

		if rec.Code != http.StatusFound {
			t.Errorf("expected %d, got %d", http.StatusFound, rec.Code)
		}
		if loc := rec.Header().Get("Location"); loc != "https://pkg.go.dev" {
			t.Errorf("expected Location 'https://pkg.go.dev', got %q", loc)
		}
		assertSecurityHeaders(t, rec.Header())
		if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Errorf("expected Cache-Control %q, got %q", "no-store", cc)
		}
	})

	t.Run("closes request body on 302 redirect", func(t *testing.T) {
		t.Parallel()
		body := &trackingBody{Reader: strings.NewReader("body content")}
		req := httptest.NewRequest(http.MethodPost, "/docs", body)
		rec := httptest.NewRecorder()

		srv.redirect(rec, req)

		if !body.closed.Load() {
			t.Errorf("expected request body to be closed on 302")
		}
	})

	t.Run("closes request body on 404", func(t *testing.T) {
		t.Parallel()
		body := &trackingBody{Reader: strings.NewReader("body content")}
		req := httptest.NewRequest(http.MethodPost, "/missing", body)
		rec := httptest.NewRecorder()

		srv.redirect(rec, req)

		if rec.Code != http.StatusNotFound {
			t.Errorf("expected 404, got %d", rec.Code)
		}
		if !body.closed.Load() {
			t.Errorf("expected request body to be closed on 404")
		}
	})

	t.Run("closes request body on 500", func(t *testing.T) {
		t.Parallel()
		errSrv := NewServer(NewCachedURLMap(time.Hour, &mockDataProvider{err: errors.New("boom")}), "", "")
		body := &trackingBody{Reader: strings.NewReader("body content")}
		req := httptest.NewRequest(http.MethodPost, "/docs", body)
		rec := httptest.NewRecorder()

		errSrv.redirect(rec, req)

		if rec.Code != http.StatusInternalServerError {
			t.Errorf("expected 500, got %d", rec.Code)
		}
		if !body.closed.Load() {
			t.Errorf("expected request body to be closed on 500")
		}
	})

	t.Run("handles nil request body without panicking", func(t *testing.T) {
		t.Parallel()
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
		t.Parallel()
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
		assertSecurityHeaders(t, rec.Header())
		if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Errorf("expected Cache-Control %q, got %q", "no-store", cc)
		}
	})

	t.Run("returns 500 with security headers and generic message without leaking internal error", func(t *testing.T) {
		t.Parallel()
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
		assertSecurityHeaders(t, rec.Header())
		body := rec.Body.String()
		if strings.Contains(body, "secret sheet id") || strings.Contains(body, "internal error") {
			t.Errorf("expected internal error details not to be leaked in response body, got %q", body)
		}
		if !strings.Contains(strings.ToLower(body), "internal server error") {
			t.Errorf("expected generic 'internal server error' message, got %q", body)
		}
	})
}

// TestServer_RedirectLogRedaction intentionally does not call t.Parallel() because
// it temporarily swaps slog.Default().
func TestServer_RedirectLogRedaction(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo})))
	t.Cleanup(func() {
		slog.SetDefault(prev)
	})

	provider := &mockDataProvider{
		rows: [][]interface{}{
			{"secret", "https://alice:supersecret@example.com/app?api_key=base-secret"},
		},
	}
	srv := NewServer(NewCachedURLMap(time.Hour, provider), "", "")

	req := httptest.NewRequest(http.MethodGet, "/secret/item?token=caller-secret", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)

	if rec.Code != http.StatusFound {
		t.Fatalf("expected 302, got %d", rec.Code)
	}
	// Location header itself must preserve query parameters for the client.
	loc := rec.Header().Get("Location")
	if !strings.Contains(loc, "token=caller-secret") || !strings.Contains(loc, "api_key=base-secret") {
		t.Errorf("expected Location header to preserve query params, got %q", loc)
	}

	logged := buf.String()
	if !strings.Contains(logged, "https://example.com/app/item") {
		t.Errorf("expected redacted target URL in logs, got %q", logged)
	}
	for _, sensitive := range []string{"caller-secret", "base-secret", "supersecret", "alice"} {
		if strings.Contains(logged, sensitive) {
			t.Errorf("expected %q to be redacted from redirect logs, got %q", sensitive, logged)
		}
	}
}

func TestServer_ServeHTTP(t *testing.T) {
	t.Parallel()

	provider := &mockDataProvider{
		rows: [][]interface{}{
			{"docs", "https://golang.org"},
		},
	}
	srv := NewServer(NewCachedURLMap(time.Hour, provider), "https://example.com/home", "")

	t.Run("routes / to home", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		rec := httptest.NewRecorder()

		srv.ServeHTTP(rec, req)

		if rec.Code != http.StatusFound {
			t.Errorf("expected status %d, got %d", http.StatusFound, rec.Code)
		}
		if loc := rec.Header().Get("Location"); loc != "https://example.com/home" {
			t.Errorf("expected Location 'https://example.com/home', got %q", loc)
		}
		assertSecurityHeaders(t, rec.Header())
	})

	t.Run("routes non-root to redirect", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequest(http.MethodGet, "/docs", nil)
		rec := httptest.NewRecorder()

		srv.ServeHTTP(rec, req)

		if rec.Code != http.StatusFound {
			t.Errorf("expected status %d, got %d", http.StatusFound, rec.Code)
		}
		if loc := rec.Header().Get("Location"); loc != "https://golang.org" {
			t.Errorf("expected Location 'https://golang.org', got %q", loc)
		}
		assertSecurityHeaders(t, rec.Header())
	})

	t.Run("handles HEAD requests cleanly", func(t *testing.T) {
		t.Parallel()
		srvNoRedirects := NewServer(NewCachedURLMap(time.Hour, provider), "", "")

		for _, tc := range []struct {
			path     string
			wantCode int
			wantLoc  string
		}{
			{path: "/", wantCode: http.StatusNotFound},
			{path: "/docs", wantCode: http.StatusFound, wantLoc: "https://golang.org"},
			{path: "/unknown", wantCode: http.StatusNotFound},
		} {
			req := httptest.NewRequest(http.MethodHead, tc.path, nil)
			rec := httptest.NewRecorder()
			srvNoRedirects.ServeHTTP(rec, req)

			if rec.Code != tc.wantCode {
				t.Errorf("HEAD %s: expected status %d, got %d", tc.path, tc.wantCode, rec.Code)
			}
			if rec.Header().Get("Location") != tc.wantLoc {
				t.Errorf("HEAD %s: expected Location %q, got %q", tc.path, tc.wantLoc, rec.Header().Get("Location"))
			}
			if rec.Body.Len() != 0 {
				t.Errorf("HEAD %s: expected empty body, got %q", tc.path, rec.Body.String())
			}
			assertSecurityHeaders(t, rec.Header())
		}
	})

	t.Run("concurrent ServeHTTP is race-free", func(t *testing.T) {
		t.Parallel()
		var wg sync.WaitGroup
		const workers = 16
		for i := range workers {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				paths := []string{"/", "/docs", "/docs/sub?a=1", "/missing"}
				for j := range 25 {
					p := paths[(idx+j)%len(paths)]
					req := httptest.NewRequest(http.MethodGet, p, nil)
					rec := httptest.NewRecorder()
					srv.ServeHTTP(rec, req)
					if rec.Code != http.StatusFound && rec.Code != http.StatusNotFound {
						t.Errorf("unexpected status %d for %s", rec.Code, p)
					}
				}
			}(i)
		}
		wg.Wait()
	})
}

func TestNewHTTPServer(t *testing.T) {
	t.Parallel()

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
	if httpSrv.MaxHeaderBytes != 64<<10 {
		t.Errorf("expected MaxHeaderBytes %d, got %d", 64<<10, httpSrv.MaxHeaderBytes)
	}
	if httpSrv.ErrorLog == nil {
		t.Error("expected non-nil ErrorLog")
	}
	if httpSrv.Handler == nil {
		t.Fatal("expected non-nil Handler")
	}

	t.Run("GET /_healthz returns 200 ok without querying Sheets", func(t *testing.T) {
		p := &mockDataProvider{err: errors.New("should not be called")}
		hs := NewHTTPServer(":8080", NewServer(NewCachedURLMap(time.Hour, p), "", ""))

		req := httptest.NewRequest(http.MethodGet, "/_healthz", nil)
		rec := httptest.NewRecorder()
		hs.Handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("expected 200, got %d", rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); ct != "text/plain; charset=utf-8" {
			t.Errorf("expected Content-Type %q, got %q", "text/plain; charset=utf-8", ct)
		}
		if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("expected X-Content-Type-Options %q, got %q", "nosniff", got)
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("expected Cache-Control %q, got %q", "no-store", got)
		}
		if rec.Body.String() != "ok\n" {
			t.Errorf("expected body %q, got %q", "ok\n", rec.Body.String())
		}
		if p.CallCount() != 0 {
			t.Errorf("expected 0 provider calls on /_healthz, got %d", p.CallCount())
		}
	})

	t.Run("HEAD /_healthz returns 200 without body or Sheets calls", func(t *testing.T) {
		p := &mockDataProvider{err: errors.New("should not be called")}
		hs := NewHTTPServer(":8080", NewServer(NewCachedURLMap(time.Hour, p), "", ""))

		req := httptest.NewRequest(http.MethodHead, "/_healthz", nil)
		rec := httptest.NewRecorder()
		hs.Handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("expected 200, got %d", rec.Code)
		}
		if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("expected X-Content-Type-Options %q, got %q", "nosniff", got)
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("expected Cache-Control %q, got %q", "no-store", got)
		}
		if rec.Body.Len() != 0 {
			t.Errorf("expected empty body for HEAD /_healthz, got %q", rec.Body.String())
		}
		if p.CallCount() != 0 {
			t.Errorf("expected 0 provider calls on HEAD /_healthz, got %d", p.CallCount())
		}
	})

	t.Run("POST /_healthz returns 405 without querying Sheets", func(t *testing.T) {
		p := &mockDataProvider{err: errors.New("should not be called")}
		hs := NewHTTPServer(":8080", NewServer(NewCachedURLMap(time.Hour, p), "", ""))

		req := httptest.NewRequest(http.MethodPost, "/_healthz", nil)
		rec := httptest.NewRecorder()
		hs.Handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("expected 405, got %d", rec.Code)
		}
		if p.CallCount() != 0 {
			t.Errorf("expected 0 provider calls on POST /_healthz, got %d", p.CallCount())
		}
	})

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

func FuzzPrepRedirect(f *testing.F) {
	f.Add("https://example.com/api", "v1/users", "k", "v")
	f.Add("https://example.com", "sub", "a", "1")
	f.Add("https://example.com/a%2Fb?x=1#frag", "", "", "")
	f.Add("https://example.com/a%2Fb?x=1#frag", "sub/path", "x", "2")

	f.Fuzz(func(t *testing.T, rawBase, addPath, qk, qv string) {
		base, err := ValidateHTTPURL(rawBase)
		if err != nil {
			return
		}
		origStr := base.String()
		origPath := base.Path
		origRawPath := base.RawPath
		origQuery := base.RawQuery

		var q url.Values
		if qk != "" {
			q = url.Values{qk: []string{qv}}
		}
		res := prepRedirect(base, addPath, q)
		if res == nil {
			t.Fatal("prepRedirect returned nil")
		}
		if base.String() != origStr || base.Path != origPath || base.RawPath != origRawPath || base.RawQuery != origQuery {
			t.Fatalf("prepRedirect mutated base URL: before=%q after=%q", origStr, base.String())
		}
	})
}

func BenchmarkServer_FindRedirect(b *testing.B) {
	provider := &mockDataProvider{
		rows: [][]interface{}{
			{"docs", "https://pkg.go.dev"},
			{"docs/go", "https://golang.org/doc"},
			{"team/chat", "https://chat.example.com"},
		},
	}
	srv := NewServer(NewCachedURLMap(time.Hour, provider), "", "")
	ctx := context.Background()

	cases := []struct {
		name string
		url  *url.URL
	}{
		{name: "exact", url: &url.URL{Path: "/docs/go"}},
		{name: "prefix_subpath", url: &url.URL{Path: "/docs/go/intro/getting-started", RawQuery: "v=1"}},
		{name: "miss_deep", url: &url.URL{Path: strings.Repeat("/seg", 100)}},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ResetTimer()
			for range b.N {
				if _, err := srv.findRedirect(ctx, tc.url); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkServer_ServeHTTP(b *testing.B) {
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.DiscardHandler))
	defer slog.SetDefault(prev)

	provider := &mockDataProvider{
		rows: [][]interface{}{
			{"docs", "https://pkg.go.dev"},
			{"docs/go", "https://golang.org/doc"},
		},
	}
	srv := NewServer(NewCachedURLMap(time.Hour, provider), "https://example.com", "")
	req := httptest.NewRequest(http.MethodGet, "/docs/go/intro?lang=en", nil)

	b.ResetTimer()
	for range b.N {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
	}
}

func BenchmarkPrepRedirect(b *testing.B) {
	base, _ := url.Parse("https://example.com/docs?lang=en#top")
	query := url.Values{"q": []string{"http"}}

	b.ResetTimer()
	for range b.N {
		_ = prepRedirect(base, "net/http/server", query)
	}
}
