package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/api/option"
	sheetsapi "google.golang.org/api/sheets/v4"

	"github.com/lroguet/gcp-cloud-run-go-url-shortener/internal/redirect"
	"github.com/lroguet/gcp-cloud-run-go-url-shortener/internal/sheets"
)

var _ redirect.DataProvider = (*sheets.Provider)(nil)

func mapEnv(m map[string]string) func(string) string {
	return func(key string) string {
		return m[key]
	}
}

func TestDefaultShutdownTimeout(t *testing.T) {
	t.Parallel()
	if defaultShutdownTimeout <= 0 || defaultShutdownTimeout >= 10*time.Second {
		t.Errorf("expected defaultShutdownTimeout in (0, 10s) to leave headroom before Cloud Run SIGKILL, got %v", defaultShutdownTimeout)
	}
}

func TestLoadConfig(t *testing.T) {
	t.Parallel()

	validCases := []struct {
		name string
		env  map[string]string
		want config
	}{
		{
			name: "valid defaults",
			env: map[string]string{
				"GOOGLE_SHEET_ID": "sheet-123",
			},
			want: config{
				port:          "8080",
				googleSheetID: "sheet-123",
				cacheTTL:      5 * time.Second,
			},
		},
		{
			name: "valid custom configuration",
			env: map[string]string{
				"PORT":            "9090",
				"LISTEN_ADDR":     "127.0.0.1",
				"GOOGLE_SHEET_ID": "sheet-custom",
				"SHEET_NAME":      "Links",
				"CACHE_TTL":       "30s",
				"HOME_REDIRECT":   "https://example.com/home",
				"404_REDIRECT":    "https://example.com/404",
			},
			want: config{
				port:                 "9090",
				listenAddr:           "127.0.0.1",
				googleSheetID:        "sheet-custom",
				sheetName:            "Links",
				cacheTTL:             30 * time.Second,
				homeRedirect:         "https://example.com/home",
				fourZeroFourRedirect: "https://example.com/404",
			},
		},
		{
			name: "trims whitespace from configuration values",
			env: map[string]string{
				"PORT":            "  9091 \t",
				"LISTEN_ADDR":     " 127.0.0.1 ",
				"GOOGLE_SHEET_ID": "  sheet-trimmed  ",
				"SHEET_NAME":      "  My Links  ",
				"CACHE_TTL":       " 15s ",
				"HOME_REDIRECT":   " https://example.com/home ",
				"404_REDIRECT":    " https://example.com/404 ",
			},
			want: config{
				port:                 "9091",
				listenAddr:           "127.0.0.1",
				googleSheetID:        "sheet-trimmed",
				sheetName:            "My Links",
				cacheTTL:             15 * time.Second,
				homeRedirect:         "https://example.com/home",
				fourZeroFourRedirect: "https://example.com/404",
			},
		},
		{
			name: "whitespace-only optional values fall back to defaults",
			env: map[string]string{
				"PORT":            "   \t ",
				"LISTEN_ADDR":     "  ",
				"GOOGLE_SHEET_ID": "sheet-123",
				"SHEET_NAME":      "  \n ",
				"CACHE_TTL":       "   ",
				"HOME_REDIRECT":   "  \t ",
				"404_REDIRECT":    "   ",
			},
			want: config{
				port:          "8080",
				googleSheetID: "sheet-123",
				cacheTTL:      5 * time.Second,
			},
		},
	}

	for _, tc := range validCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := loadConfig(mapEnv(tc.env))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Errorf("loadConfig() = %+v, want %+v", got, tc.want)
			}
		})
	}

	invalidCases := []struct {
		name    string
		env     map[string]string
		wantErr string
	}{
		{
			name:    "missing GOOGLE_SHEET_ID",
			env:     map[string]string{},
			wantErr: "GOOGLE_SHEET_ID",
		},
		{
			name: "whitespace GOOGLE_SHEET_ID",
			env: map[string]string{
				"GOOGLE_SHEET_ID": "   \t ",
			},
			wantErr: "GOOGLE_SHEET_ID",
		},
		{
			name: "invalid CACHE_TTL format",
			env: map[string]string{
				"GOOGLE_SHEET_ID": "sheet-123",
				"CACHE_TTL":       "not-a-duration",
			},
			wantErr: "invalid CACHE_TTL",
		},
		{
			name: "zero CACHE_TTL",
			env: map[string]string{
				"GOOGLE_SHEET_ID": "sheet-123",
				"CACHE_TTL":       "0s",
			},
			wantErr: "CACHE_TTL must be positive",
		},
		{
			name: "negative CACHE_TTL",
			env: map[string]string{
				"GOOGLE_SHEET_ID": "sheet-123",
				"CACHE_TTL":       "-5s",
			},
			wantErr: "CACHE_TTL must be positive",
		},
		{
			name: "invalid HOME_REDIRECT javascript scheme",
			env: map[string]string{
				"GOOGLE_SHEET_ID": "sheet-123",
				"HOME_REDIRECT":   "javascript:alert(1)",
			},
			wantErr: "invalid HOME_REDIRECT",
		},
		{
			name: "invalid HOME_REDIRECT not a URL",
			env: map[string]string{
				"GOOGLE_SHEET_ID": "sheet-123",
				"HOME_REDIRECT":   "not-a-url",
			},
			wantErr: "invalid HOME_REDIRECT",
		},
		{
			name: "invalid HOME_REDIRECT hostless port",
			env: map[string]string{
				"GOOGLE_SHEET_ID": "sheet-123",
				"HOME_REDIRECT":   "http://:80",
			},
			wantErr: "invalid HOME_REDIRECT",
		},
		{
			name: "invalid 404_REDIRECT javascript scheme",
			env: map[string]string{
				"GOOGLE_SHEET_ID": "sheet-123",
				"404_REDIRECT":    "javascript:alert(1)",
			},
			wantErr: "invalid 404_REDIRECT",
		},
		{
			name: "invalid 404_REDIRECT relative path",
			env: map[string]string{
				"GOOGLE_SHEET_ID": "sheet-123",
				"404_REDIRECT":    "/local-only",
			},
			wantErr: "invalid 404_REDIRECT",
		},
		{
			name: "invalid 404_REDIRECT hostless port",
			env: map[string]string{
				"GOOGLE_SHEET_ID": "sheet-123",
				"404_REDIRECT":    "https://:443/missing",
			},
			wantErr: "invalid 404_REDIRECT",
		},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadConfig(mapEnv(tc.env))
			if err == nil {
				t.Fatalf("expected error containing %q for %s, got nil", tc.wantErr, tc.name)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("expected error containing %q, got %v", tc.wantErr, err)
			}
		})
	}
}

func TestNewLogger(t *testing.T) {
	t.Parallel()

	t.Run("maps WARN to Cloud Logging WARNING and msg to message", func(t *testing.T) {
		t.Parallel()
		var buf bytes.Buffer
		logger := newLogger(&buf)
		logger.Warn("cache refresh failed", "error", "timeout")

		var entry map[string]any
		if err := json.Unmarshal(buf.Bytes(), &entry); err != nil {
			t.Fatalf("expected valid JSON log output, got %q: %v", buf.String(), err)
		}
		if entry["severity"] != "WARNING" {
			t.Errorf("expected severity %q, got %v", "WARNING", entry["severity"])
		}
		if _, ok := entry["level"]; ok {
			t.Errorf("expected JSON log output not to contain 'level' field, got %v", entry)
		}
		if entry["message"] != "cache refresh failed" {
			t.Errorf("expected message %q, got %v", "cache refresh failed", entry["message"])
		}
		if _, ok := entry["msg"]; ok {
			t.Errorf("expected JSON log output not to contain 'msg' field, got %v", entry)
		}
	})

	t.Run("maps INFO and ERROR severity levels", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name         string
			logFn        func(buf *bytes.Buffer)
			wantSeverity string
		}{
			{
				name: "INFO",
				logFn: func(buf *bytes.Buffer) {
					newLogger(buf).Info("started")
				},
				wantSeverity: "INFO",
			},
			{
				name: "ERROR",
				logFn: func(buf *bytes.Buffer) {
					newLogger(buf).Error("failed")
				},
				wantSeverity: "ERROR",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var buf bytes.Buffer
				tc.logFn(&buf)

				var entry map[string]any
				if err := json.Unmarshal(buf.Bytes(), &entry); err != nil {
					t.Fatalf("invalid JSON: %v", err)
				}
				if entry["severity"] != tc.wantSeverity {
					t.Errorf("expected severity %q, got %v", tc.wantSeverity, entry["severity"])
				}
			})
		}
	})

	t.Run("does not rename level or msg keys inside attribute groups", func(t *testing.T) {
		t.Parallel()
		var groupBuf bytes.Buffer
		groupLogger := newLogger(&groupBuf).WithGroup("req")
		groupLogger.Info("handled", "level", "custom", "msg", "inner")

		var groupEntry map[string]any
		if err := json.Unmarshal(groupBuf.Bytes(), &groupEntry); err != nil {
			t.Fatalf("expected valid JSON log output, got %q: %v", groupBuf.String(), err)
		}
		if groupEntry["severity"] != "INFO" {
			t.Errorf("expected top-level severity %q, got %v", "INFO", groupEntry["severity"])
		}
		if groupEntry["message"] != "handled" {
			t.Errorf("expected top-level message %q, got %v", "handled", groupEntry["message"])
		}
		reqGroup, ok := groupEntry["req"].(map[string]any)
		if !ok {
			t.Fatalf("expected 'req' group object, got %T (%v)", groupEntry["req"], groupEntry["req"])
		}
		if reqGroup["level"] != "custom" {
			t.Errorf("expected grouped 'level' attribute to stay %q, got %v", "custom", reqGroup["level"])
		}
		if reqGroup["msg"] != "inner" {
			t.Errorf("expected grouped 'msg' attribute to stay %q, got %v", "inner", reqGroup["msg"])
		}
		if _, exists := reqGroup["severity"]; exists {
			t.Errorf("expected grouped attribute not to be renamed to 'severity', got %v", reqGroup)
		}
		if _, exists := reqGroup["message"]; exists {
			t.Errorf("expected grouped attribute not to be renamed to 'message', got %v", reqGroup)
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

func newTestHTTPClient() (*http.Client, func()) {
	transport := &http.Transport{DisableKeepAlives: true}
	client := &http.Client{
		Timeout:   2 * time.Second,
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return client, transport.CloseIdleConnections
}

func TestRun(t *testing.T) {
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

	t.Run("fails when listener fails to bind and formats listen address", func(t *testing.T) {
		cases := []struct {
			name       string
			listenAddr string
			port       string
			wantAddr   string
		}{
			{name: "empty host", listenAddr: "", port: "8080", wantAddr: ":8080"},
			{name: "IPv4 host", listenAddr: "127.0.0.1", port: "9090", wantAddr: "127.0.0.1:9090"},
			{name: "IPv6 host", listenAddr: "::1", port: "8080", wantAddr: "[::1]:8080"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				expectedErr := errors.New("address already in use")
				var gotAddr string
				err := run(context.Background(), runDeps{
					getenv: mapEnv(map[string]string{
						"GOOGLE_SHEET_ID": "sheet-123",
						"LISTEN_ADDR":     tc.listenAddr,
						"PORT":            tc.port,
					}),
					newProvider: func(ctx context.Context, sheetID, sheetName string) (redirect.DataProvider, error) {
						return &stubProvider{query: func(ctx context.Context) ([][]interface{}, error) { return nil, nil }}, nil
					},
					listen: func(addr string) (net.Listener, error) {
						gotAddr = addr
						return nil, expectedErr
					},
					shutdownTimeout: time.Second,
				})
				if !errors.Is(err, expectedErr) {
					t.Fatalf("expected error wrapping %v, got %v", expectedErr, err)
				}
				if gotAddr != tc.wantAddr {
					t.Errorf("expected listen addr %q, got %q", tc.wantAddr, gotAddr)
				}
			})
		}
	})

	t.Run("serves requests, forwards config, and shuts down gracefully", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		var gotSheetID, gotSheetName, gotListenAddr string
		var queryCalls atomic.Int32
		addrCh := make(chan string, 1)
		errCh := make(chan error, 1)

		go func() {
			errCh <- run(ctx, runDeps{
				getenv: mapEnv(map[string]string{
					"GOOGLE_SHEET_ID": "sheet-123",
					"SHEET_NAME":      "CustomTab",
					"LISTEN_ADDR":     "127.0.0.1",
					"PORT":            "0",
					"HOME_REDIRECT":   "https://example.com/home",
					"404_REDIRECT":    "https://example.com/404",
				}),
				newProvider: func(ctx context.Context, sheetID, sheetName string) (redirect.DataProvider, error) {
					gotSheetID = sheetID
					gotSheetName = sheetName
					return &stubProvider{
						query: func(ctx context.Context) ([][]interface{}, error) {
							queryCalls.Add(1)
							return [][]interface{}{
								{"gh", "https://github.com/lroguet/gcp-cloud-run-go-url-shortener"},
							}, nil
						},
					}, nil
				},
				listen: func(addr string) (net.Listener, error) {
					gotListenAddr = addr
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

		client, cleanup := newTestHTTPClient()
		defer cleanup()

		// Health check must return 200 OK without triggering a Sheets query.
		respHealth, err := client.Get("http://" + addr + "/_healthz")
		if err != nil {
			t.Fatalf("GET /_healthz failed: %v", err)
		}
		_, _ = io.Copy(io.Discard, respHealth.Body)
		_ = respHealth.Body.Close()
		if respHealth.StatusCode != http.StatusOK {
			t.Errorf("GET /_healthz: expected %d, got %d", http.StatusOK, respHealth.StatusCode)
		}
		if queryCalls.Load() != 0 {
			t.Errorf("expected 0 provider queries after /_healthz, got %d", queryCalls.Load())
		}

		// Home redirect must route to HOME_REDIRECT.
		respHome, err := client.Get("http://" + addr + "/")
		if err != nil {
			t.Fatalf("GET / failed: %v", err)
		}
		_, _ = io.Copy(io.Discard, respHome.Body)
		_ = respHome.Body.Close()
		if respHome.StatusCode != http.StatusFound {
			t.Errorf("GET /: expected %d, got %d", http.StatusFound, respHome.StatusCode)
		}
		if loc := respHome.Header.Get("Location"); loc != "https://example.com/home" {
			t.Errorf("GET /: unexpected Location %q", loc)
		}

		// Shortcut redirect.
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

		// Unmatched redirect.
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

		if gotSheetID != "sheet-123" {
			t.Errorf("expected sheetID %q forwarded to provider, got %q", "sheet-123", gotSheetID)
		}
		if gotSheetName != "CustomTab" {
			t.Errorf("expected sheetName %q forwarded to provider, got %q", "CustomTab", gotSheetName)
		}
		if gotListenAddr != "127.0.0.1:0" {
			t.Errorf("expected listen addr %q, got %q", "127.0.0.1:0", gotListenAddr)
		}
	})

	t.Run("cancels in-flight provider refresh when server context is canceled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		queryStarted := make(chan struct{})
		queryCanceled := make(chan struct{})
		var startOnce sync.Once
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
						query: func(qctx context.Context) ([][]interface{}, error) {
							startOnce.Do(func() { close(queryStarted) })
							<-qctx.Done()
							close(queryCanceled)
							return nil, qctx.Err()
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

		clientDone := make(chan struct{})
		go func() {
			defer close(clientDone)
			client, cleanup := newTestHTTPClient()
			defer cleanup()
			resp, err := client.Get("http://" + addr + "/slow")
			if err == nil {
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
			}
		}()

		select {
		case <-queryStarted:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for provider query to start")
		}

		cancel()

		select {
		case <-queryCanceled:
		case <-time.After(2 * time.Second):
			t.Fatal("expected in-flight provider query context to be canceled on shutdown")
		}

		select {
		case err := <-errCh:
			if err != nil {
				t.Fatalf("expected clean shutdown after provider cancellation, got %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for graceful shutdown")
		}
		<-clientDone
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
			client, cleanup := newTestHTTPClient()
			defer cleanup()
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

func TestRun_IntegrationWithSheetsProvider(t *testing.T) {
	var failSheets atomic.Bool
	mockSheets := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failSheets.Load() {
			http.Error(w, `{"error":{"code":500,"message":"boom"}}`, http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		resp := sheetsapi.ValueRange{
			Values: [][]interface{}{
				{"Shortcut", "Destination"},
				{"gh", "https://github.com/lroguet/gcp-cloud-run-go-url-shortener"},
				{"docs", "https://pkg.go.dev"},
			},
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer mockSheets.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	addrCh := make(chan string, 1)
	errCh := make(chan error, 1)

	go func() {
		errCh <- run(ctx, runDeps{
			getenv: mapEnv(map[string]string{
				"GOOGLE_SHEET_ID": "integration-sheet",
				"SHEET_NAME":      "Links",
				"CACHE_TTL":       "15ms",
				"LISTEN_ADDR":     "127.0.0.1",
				"PORT":            "0",
				"HOME_REDIRECT":   "https://example.com/home",
				"404_REDIRECT":    "https://example.com/404",
			}),
			newProvider: func(ctx context.Context, sheetID, sheetName string) (redirect.DataProvider, error) {
				return sheets.NewProvider(
					ctx,
					sheetID,
					sheetName,
					option.WithEndpoint(mockSheets.URL),
					option.WithoutAuthentication(),
					option.WithHTTPClient(mockSheets.Client()),
				)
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
		t.Fatal("timed out waiting for server to listen")
	}

	client, cleanup := newTestHTTPClient()
	defer cleanup()

	checks := []struct {
		path     string
		wantCode int
		wantLoc  string
	}{
		{path: "/_healthz", wantCode: http.StatusOK},
		{path: "/", wantCode: http.StatusFound, wantLoc: "https://example.com/home"},
		{path: "/gh", wantCode: http.StatusFound, wantLoc: "https://github.com/lroguet/gcp-cloud-run-go-url-shortener"},
		{path: "/docs/net/http?tab=doc", wantCode: http.StatusFound, wantLoc: "https://pkg.go.dev/net/http?tab=doc"},
		{path: "/missing", wantCode: http.StatusFound, wantLoc: "https://example.com/404"},
	}

	for _, tc := range checks {
		resp, err := client.Get("http://" + addr + tc.path)
		if err != nil {
			t.Fatalf("GET %s failed: %v", tc.path, err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != tc.wantCode {
			t.Errorf("GET %s: expected status %d, got %d", tc.path, tc.wantCode, resp.StatusCode)
		}
		if tc.wantLoc != "" && resp.Header.Get("Location") != tc.wantLoc {
			t.Errorf("GET %s: expected Location %q, got %q", tc.path, tc.wantLoc, resp.Header.Get("Location"))
		}
	}

	// Simulate Sheets API outage after cache expires and verify stale fallback continues working.
	failSheets.Store(true)
	time.Sleep(25 * time.Millisecond)

	respStale, err := client.Get("http://" + addr + "/gh")
	if err != nil {
		t.Fatalf("GET /gh during Sheets outage failed: %v", err)
	}
	_, _ = io.Copy(io.Discard, respStale.Body)
	_ = respStale.Body.Close()
	if respStale.StatusCode != http.StatusFound {
		t.Errorf("GET /gh (stale): expected %d, got %d", http.StatusFound, respStale.StatusCode)
	}
	if loc := respStale.Header.Get("Location"); loc != "https://github.com/lroguet/gcp-cloud-run-go-url-shortener" {
		t.Errorf("GET /gh (stale): unexpected Location %q", loc)
	}

	cancel()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("expected clean shutdown, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for integration server shutdown")
	}
}

func TestExecuteMain(t *testing.T) {
	origLogger := slog.Default()
	t.Cleanup(func() {
		slog.SetDefault(origLogger)
	})

	t.Run("returns 1 and logs Cloud Logging ERROR JSON on startup failure", func(t *testing.T) {
		var logBuf bytes.Buffer
		code := executeMain(context.Background(), &logBuf, runDeps{
			getenv: mapEnv(map[string]string{}),
			newProvider: func(ctx context.Context, sheetID, sheetName string) (redirect.DataProvider, error) {
				return nil, nil
			},
			listen: func(addr string) (net.Listener, error) {
				return nil, nil
			},
			shutdownTimeout: time.Second,
		})
		if code != 1 {
			t.Fatalf("expected exit code 1, got %d", code)
		}
		var entry map[string]any
		if err := json.Unmarshal(logBuf.Bytes(), &entry); err != nil {
			t.Fatalf("expected valid JSON log output, got %q: %v", logBuf.String(), err)
		}
		if entry["severity"] != "ERROR" {
			t.Errorf("expected severity ERROR, got %v", entry["severity"])
		}
		if _, ok := entry["error"]; !ok {
			t.Errorf("expected 'error' field in JSON log, got %v", entry)
		}
	})

	t.Run("returns 0 on clean shutdown", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		var logBuf bytes.Buffer
		code := executeMain(ctx, &logBuf, runDeps{
			getenv: mapEnv(map[string]string{
				"GOOGLE_SHEET_ID": "sheet-123",
				"LISTEN_ADDR":     "127.0.0.1",
				"PORT":            "0",
			}),
			newProvider: func(ctx context.Context, sheetID, sheetName string) (redirect.DataProvider, error) {
				return &stubProvider{query: func(ctx context.Context) ([][]interface{}, error) { return nil, nil }}, nil
			},
			listen: func(addr string) (net.Listener, error) {
				return net.Listen("tcp", addr)
			},
			shutdownTimeout: time.Second,
			onListening: func(string) {
				cancel()
			},
		})
		if code != 0 {
			t.Fatalf("expected exit code 0, got %d (logs: %s)", code, logBuf.String())
		}
	})
}
