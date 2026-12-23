package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lroguet/gcp-cloud-run-go-url-shortener/internal/redirect"
	"github.com/lroguet/gcp-cloud-run-go-url-shortener/internal/sheets"
)

var _ redirect.DataProvider = (*sheets.Provider)(nil)

func TestLoadConfig(t *testing.T) {
	mapEnv := func(m map[string]string) func(string) string {
		return func(key string) string {
			return m[key]
		}
	}

	t.Run("valid defaults", func(t *testing.T) {
		cfg, err := loadConfig(mapEnv(map[string]string{
			"GOOGLE_SHEET_ID": "sheet-123",
		}))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cfg.port != "8080" {
			t.Errorf("expected default port %q, got %q", "8080", cfg.port)
		}
		if cfg.listenAddr != "" {
			t.Errorf("expected empty default listenAddr, got %q", cfg.listenAddr)
		}
		if cfg.googleSheetID != "sheet-123" {
			t.Errorf("expected googleSheetID %q, got %q", "sheet-123", cfg.googleSheetID)
		}
		if cfg.sheetName != "" {
			t.Errorf("expected empty default sheetName, got %q", cfg.sheetName)
		}
		if cfg.cacheTTL != 5*time.Second {
			t.Errorf("expected default cacheTTL 5s, got %v", cfg.cacheTTL)
		}
		if cfg.homeRedirect != "" {
			t.Errorf("expected empty default homeRedirect, got %q", cfg.homeRedirect)
		}
		if cfg.fourZeroFourRedirect != "" {
			t.Errorf("expected empty default fourZeroFourRedirect, got %q", cfg.fourZeroFourRedirect)
		}
	})

	t.Run("valid custom configuration", func(t *testing.T) {
		cfg, err := loadConfig(mapEnv(map[string]string{
			"PORT":            "9090",
			"LISTEN_ADDR":     "127.0.0.1",
			"GOOGLE_SHEET_ID": "sheet-custom",
			"SHEET_NAME":      "Links",
			"CACHE_TTL":       "30s",
			"HOME_REDIRECT":   "https://example.com/home",
			"404_REDIRECT":    "https://example.com/404",
		}))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cfg.port != "9090" {
			t.Errorf("expected port %q, got %q", "9090", cfg.port)
		}
		if cfg.listenAddr != "127.0.0.1" {
			t.Errorf("expected listenAddr %q, got %q", "127.0.0.1", cfg.listenAddr)
		}
		if cfg.googleSheetID != "sheet-custom" {
			t.Errorf("expected googleSheetID %q, got %q", "sheet-custom", cfg.googleSheetID)
		}
		if cfg.sheetName != "Links" {
			t.Errorf("expected sheetName %q, got %q", "Links", cfg.sheetName)
		}
		if cfg.cacheTTL != 30*time.Second {
			t.Errorf("expected cacheTTL 30s, got %v", cfg.cacheTTL)
		}
		if cfg.homeRedirect != "https://example.com/home" {
			t.Errorf("expected homeRedirect %q, got %q", "https://example.com/home", cfg.homeRedirect)
		}
		if cfg.fourZeroFourRedirect != "https://example.com/404" {
			t.Errorf("expected fourZeroFourRedirect %q, got %q", "https://example.com/404", cfg.fourZeroFourRedirect)
		}
	})

	t.Run("trims whitespace from configuration values", func(t *testing.T) {
		cfg, err := loadConfig(mapEnv(map[string]string{
			"PORT":            "  9091 \t",
			"LISTEN_ADDR":     " 127.0.0.1 ",
			"GOOGLE_SHEET_ID": "  sheet-trimmed  ",
			"SHEET_NAME":      "  My Links  ",
			"CACHE_TTL":       " 15s ",
			"HOME_REDIRECT":   " https://example.com/home ",
			"404_REDIRECT":    " https://example.com/404 ",
		}))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cfg.port != "9091" {
			t.Errorf("expected trimmed port %q, got %q", "9091", cfg.port)
		}
		if cfg.listenAddr != "127.0.0.1" {
			t.Errorf("expected trimmed listenAddr %q, got %q", "127.0.0.1", cfg.listenAddr)
		}
		if cfg.googleSheetID != "sheet-trimmed" {
			t.Errorf("expected trimmed googleSheetID %q, got %q", "sheet-trimmed", cfg.googleSheetID)
		}
		if cfg.sheetName != "My Links" {
			t.Errorf("expected trimmed sheetName %q, got %q", "My Links", cfg.sheetName)
		}
		if cfg.cacheTTL != 15*time.Second {
			t.Errorf("expected cacheTTL 15s, got %v", cfg.cacheTTL)
		}
		if cfg.homeRedirect != "https://example.com/home" {
			t.Errorf("expected trimmed homeRedirect, got %q", cfg.homeRedirect)
		}
		if cfg.fourZeroFourRedirect != "https://example.com/404" {
			t.Errorf("expected trimmed fourZeroFourRedirect, got %q", cfg.fourZeroFourRedirect)
		}
	})

	invalidCases := []struct {
		name string
		env  map[string]string
	}{
		{
			name: "missing GOOGLE_SHEET_ID",
			env:  map[string]string{},
		},
		{
			name: "whitespace GOOGLE_SHEET_ID",
			env: map[string]string{
				"GOOGLE_SHEET_ID": "   \t ",
			},
		},
		{
			name: "invalid CACHE_TTL format",
			env: map[string]string{
				"GOOGLE_SHEET_ID": "sheet-123",
				"CACHE_TTL":       "not-a-duration",
			},
		},
		{
			name: "zero CACHE_TTL",
			env: map[string]string{
				"GOOGLE_SHEET_ID": "sheet-123",
				"CACHE_TTL":       "0s",
			},
		},
		{
			name: "negative CACHE_TTL",
			env: map[string]string{
				"GOOGLE_SHEET_ID": "sheet-123",
				"CACHE_TTL":       "-5s",
			},
		},
		{
			name: "invalid HOME_REDIRECT javascript scheme",
			env: map[string]string{
				"GOOGLE_SHEET_ID": "sheet-123",
				"HOME_REDIRECT":   "javascript:alert(1)",
			},
		},
		{
			name: "invalid HOME_REDIRECT not a URL",
			env: map[string]string{
				"GOOGLE_SHEET_ID": "sheet-123",
				"HOME_REDIRECT":   "not-a-url",
			},
		},
		{
			name: "invalid 404_REDIRECT javascript scheme",
			env: map[string]string{
				"GOOGLE_SHEET_ID": "sheet-123",
				"404_REDIRECT":    "javascript:alert(1)",
			},
		},
		{
			name: "invalid 404_REDIRECT relative path",
			env: map[string]string{
				"GOOGLE_SHEET_ID": "sheet-123",
				"404_REDIRECT":    "/local-only",
			},
		},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := loadConfig(mapEnv(tc.env))
			if err == nil {
				t.Errorf("expected error for %s, got nil", tc.name)
			}
		})
	}
}

func TestNewLogger(t *testing.T) {
	var buf bytes.Buffer
	logger := newLogger(&buf)
	logger.Warn("cache refresh failed", "err", "timeout")

	var entry map[string]any
	if err := json.Unmarshal(buf.Bytes(), &entry); err != nil {
		t.Fatalf("expected valid JSON log output, got %q: %v", buf.String(), err)
	}
	if _, ok := entry["severity"]; !ok {
		t.Errorf("expected JSON log output to contain 'severity' field, got %v", entry)
	}
	if _, ok := entry["level"]; ok {
		t.Errorf("expected JSON log output not to contain 'level' field, got %v", entry)
	}
	if entry["msg"] != "cache refresh failed" {
		t.Errorf("expected msg %q, got %v", "cache refresh failed", entry["msg"])
	}

	t.Run("does not rename level key inside attribute groups", func(t *testing.T) {
		var groupBuf bytes.Buffer
		groupLogger := newLogger(&groupBuf).WithGroup("req")
		groupLogger.Info("handled", "level", "custom")

		var groupEntry map[string]any
		if err := json.Unmarshal(groupBuf.Bytes(), &groupEntry); err != nil {
			t.Fatalf("expected valid JSON log output, got %q: %v", groupBuf.String(), err)
		}
		if _, ok := groupEntry["severity"]; !ok {
			t.Errorf("expected top-level 'severity' field, got %v", groupEntry)
		}
		reqGroup, ok := groupEntry["req"].(map[string]any)
		if !ok {
			t.Fatalf("expected 'req' group object, got %T (%v)", groupEntry["req"], groupEntry["req"])
		}
		if reqGroup["level"] != "custom" {
			t.Errorf("expected grouped 'level' attribute to stay %q, got %v", "custom", reqGroup["level"])
		}
		if _, exists := reqGroup["severity"]; exists {
			t.Errorf("expected grouped attribute not to be renamed to 'severity', got %v", reqGroup)
		}
	})
}

type stubProvider struct {
	query func(ctx context.Context) ([][]interface{}, error)
}

func (s *stubProvider) Query(ctx context.Context) ([][]interface{}, error) {
	return s.query(ctx)
}

type failingListener struct {
	err error
}

func (l *failingListener) Accept() (net.Conn, error) { return nil, l.err }
func (l *failingListener) Close() error              { return nil }
func (l *failingListener) Addr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0}
}

func TestRun(t *testing.T) {
	mapEnv := func(m map[string]string) func(string) string {
		return func(key string) string {
			return m[key]
		}
	}

	t.Run("fails on invalid configuration", func(t *testing.T) {
		providerCalled := false
		listenCalled := false
		err := run(context.Background(), runDeps{
			getenv: mapEnv(map[string]string{}),
			newProvider: func(ctx context.Context, sheetID, sheetName string) (redirect.DataProvider, error) {
				providerCalled = true
				return nil, nil
			},
			listen: func(addr string) (net.Listener, error) {
				listenCalled = true
				return nil, nil
			},
			shutdownTimeout: time.Second,
		})
		if err == nil || !strings.Contains(err.Error(), "invalid configuration") {
			t.Fatalf("expected invalid configuration error, got %v", err)
		}
		if providerCalled || listenCalled {
			t.Errorf("expected provider and listen not to be called on config error")
		}
	})

	t.Run("fails when provider initialization fails", func(t *testing.T) {
		listenCalled := false
		expectedErr := errors.New("credentials missing")
		err := run(context.Background(), runDeps{
			getenv: mapEnv(map[string]string{
				"GOOGLE_SHEET_ID": "sheet-123",
			}),
			newProvider: func(ctx context.Context, sheetID, sheetName string) (redirect.DataProvider, error) {
				return nil, expectedErr
			},
			listen: func(addr string) (net.Listener, error) {
				listenCalled = true
				return nil, nil
			},
			shutdownTimeout: time.Second,
		})
		if !errors.Is(err, expectedErr) {
			t.Fatalf("expected error wrapping %v, got %v", expectedErr, err)
		}
		if listenCalled {
			t.Errorf("expected listen not to be called when provider init fails")
		}
	})

	t.Run("fails when listener fails to bind", func(t *testing.T) {
		expectedErr := errors.New("address already in use")
		err := run(context.Background(), runDeps{
			getenv: mapEnv(map[string]string{
				"GOOGLE_SHEET_ID": "sheet-123",
			}),
			newProvider: func(ctx context.Context, sheetID, sheetName string) (redirect.DataProvider, error) {
				return &stubProvider{query: func(ctx context.Context) ([][]interface{}, error) { return nil, nil }}, nil
			},
			listen: func(addr string) (net.Listener, error) {
				return nil, expectedErr
			},
			shutdownTimeout: time.Second,
		})
		if !errors.Is(err, expectedErr) {
			t.Fatalf("expected error wrapping %v, got %v", expectedErr, err)
		}
	})

	t.Run("serves requests and shuts down gracefully", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		addrCh := make(chan string, 1)
		errCh := make(chan error, 1)

		go func() {
			errCh <- run(ctx, runDeps{
				getenv: mapEnv(map[string]string{
					"GOOGLE_SHEET_ID": "sheet-123",
					"LISTEN_ADDR":     "127.0.0.1",
					"PORT":            "0",
					"HOME_REDIRECT":   "https://example.com/home",
					"404_REDIRECT":    "https://example.com/404",
				}),
				newProvider: func(ctx context.Context, sheetID, sheetName string) (redirect.DataProvider, error) {
					return &stubProvider{
						query: func(ctx context.Context) ([][]interface{}, error) {
							return [][]interface{}{
								{"gh", "https://github.com/lroguet/gcp-cloud-run-go-url-shortener"},
							}, nil
						},
					}, nil
				},
				listen: func(addr string) (net.Listener, error) {
					return net.Listen("tcp", addr)
				},
				shutdownTimeout: 2 * time.Second,
				onListening: func(addr string) {
					addrCh <- addr
				},
			})
		}()

		var addr string
		select {
		case addr = <-addrCh:
		case err := <-errCh:
			t.Fatalf("server exited prematurely: %v", err)
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for server to start listening")
		}

		transport := &http.Transport{DisableKeepAlives: true}
		defer transport.CloseIdleConnections()
		client := &http.Client{
			Timeout:   2 * time.Second,
			Transport: transport,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}

		resp, err := client.Get("http://" + addr + "/gh")
		if err != nil {
			t.Fatalf("GET /gh failed: %v", err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusFound {
			t.Errorf("GET /gh: expected %d, got %d", http.StatusFound, resp.StatusCode)
		}
		if loc := resp.Header.Get("Location"); loc != "https://github.com/lroguet/gcp-cloud-run-go-url-shortener" {
			t.Errorf("GET /gh: unexpected Location %q", loc)
		}

		resp404, err := client.Get("http://" + addr + "/missing")
		if err != nil {
			t.Fatalf("GET /missing failed: %v", err)
		}
		_, _ = io.Copy(io.Discard, resp404.Body)
		_ = resp404.Body.Close()
		if resp404.StatusCode != http.StatusFound {
			t.Errorf("GET /missing: expected %d, got %d", http.StatusFound, resp404.StatusCode)
		}
		if loc := resp404.Header.Get("Location"); loc != "https://example.com/404" {
			t.Errorf("GET /missing: unexpected Location %q", loc)
		}

		cancel()

		select {
		case err := <-errCh:
			if err != nil {
				t.Fatalf("expected clean shutdown, got error: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for graceful shutdown")
		}
	})

	t.Run("returns error when HTTP server fails", func(t *testing.T) {
		acceptErr := errors.New("accept boom")
		err := run(context.Background(), runDeps{
			getenv: mapEnv(map[string]string{
				"GOOGLE_SHEET_ID": "sheet-123",
			}),
			newProvider: func(ctx context.Context, sheetID, sheetName string) (redirect.DataProvider, error) {
				return &stubProvider{query: func(ctx context.Context) ([][]interface{}, error) { return nil, nil }}, nil
			},
			listen: func(addr string) (net.Listener, error) {
				return &failingListener{err: acceptErr}, nil
			},
			shutdownTimeout: time.Second,
		})
		if !errors.Is(err, acceptErr) {
			t.Fatalf("expected error wrapping %v, got %v", acceptErr, err)
		}
	})

	t.Run("returns error when graceful shutdown times out", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		queryStarted := make(chan struct{})
		unblockQuery := make(chan struct{})
		var startOnce sync.Once
		var unblockOnce sync.Once
		unblock := func() { unblockOnce.Do(func() { close(unblockQuery) }) }
		defer unblock()

		addrCh := make(chan string, 1)
		errCh := make(chan error, 1)

		go func() {
			errCh <- run(ctx, runDeps{
				getenv: mapEnv(map[string]string{
					"GOOGLE_SHEET_ID": "sheet-123",
					"LISTEN_ADDR":     "127.0.0.1",
					"PORT":            "0",
				}),
				newProvider: func(ctx context.Context, sheetID, sheetName string) (redirect.DataProvider, error) {
					return &stubProvider{
						query: func(ctx context.Context) ([][]interface{}, error) {
							startOnce.Do(func() { close(queryStarted) })
							<-unblockQuery
							return [][]interface{}{{"slow", "https://example.com"}}, nil
						},
					}, nil
				},
				listen: func(addr string) (net.Listener, error) {
					return net.Listen("tcp", addr)
				},
				shutdownTimeout: 20 * time.Millisecond,
				onListening: func(addr string) {
					addrCh <- addr
				},
			})
		}()

		var addr string
		select {
		case addr = <-addrCh:
		case err := <-errCh:
			t.Fatalf("server exited prematurely: %v", err)
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for server to start listening")
		}

		clientDone := make(chan struct{})
		go func() {
			defer close(clientDone)
			transport := &http.Transport{DisableKeepAlives: true}
			defer transport.CloseIdleConnections()
			client := &http.Client{
				Timeout:   2 * time.Second,
				Transport: transport,
				CheckRedirect: func(*http.Request, []*http.Request) error {
					return http.ErrUseLastResponse
				},
			}
			resp, err := client.Get("http://" + addr + "/slow")
			if err == nil {
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
			}
		}()

		select {
		case <-queryStarted:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for in-flight request")
		}

		cancel()

		select {
		case err := <-errCh:
			if err == nil || !strings.Contains(err.Error(), "HTTP server shutdown failed") {
				t.Fatalf("expected shutdown timeout error, got %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for shutdown failure")
		}

		unblock()
		<-clientDone
	})
}
