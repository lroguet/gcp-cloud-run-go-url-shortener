package sheets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"
	sheetsapi "google.golang.org/api/sheets/v4"
)

// Compile-time assertion verifying Provider implements the Query contract.
var _ interface {
	Query(context.Context) ([][]interface{}, error)
} = (*Provider)(nil)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

type fakeNetError struct {
	msg       string
	timeout   bool
	temporary bool
}

func (e fakeNetError) Error() string   { return e.msg }
func (e fakeNetError) Timeout() bool   { return e.timeout }
func (e fakeNetError) Temporary() bool { return e.temporary }

func newMockSheetsProvider(t *testing.T, sheetName string, handler http.Handler) *Provider {
	t.Helper()

	mockServer := httptest.NewServer(handler)
	t.Cleanup(mockServer.Close)

	p, err := NewProvider(
		context.Background(),
		"test-spreadsheet-id",
		sheetName,
		option.WithEndpoint(mockServer.URL),
		option.WithoutAuthentication(),
		option.WithHTTPClient(mockServer.Client()),
	)
	if err != nil {
		t.Fatalf("failed to create mock sheets provider: %v", err)
	}
	p.retryDelay = time.Millisecond
	return p
}

func TestNewProvider(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("fails when sheetID is empty", func(t *testing.T) {
		t.Parallel()
		p, err := NewProvider(ctx, "", "Sheet1")
		if err == nil {
			t.Fatalf("expected error for empty sheetID, got provider: %v", p)
		}
		if !strings.Contains(err.Error(), "GOOGLE_SHEET_ID is required") {
			t.Errorf("unexpected error message: %v", err)
		}
	})

	t.Run("fails when sheetID is whitespace", func(t *testing.T) {
		t.Parallel()
		p, err := NewProvider(ctx, "   \t\n", "Sheet1")
		if err == nil {
			t.Fatalf("expected error for whitespace sheetID, got provider: %v", p)
		}
		if !strings.Contains(err.Error(), "GOOGLE_SHEET_ID is required") {
			t.Errorf("unexpected error message: %v", err)
		}
	})

	t.Run("initializes successfully with valid parameters", func(t *testing.T) {
		t.Parallel()
		p, err := NewProvider(ctx, "test-sheet-id", "Shortcuts", option.WithoutAuthentication())
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if p == nil {
			t.Fatal("expected non-nil provider")
		}
		if p.googleSheetsID != "test-sheet-id" {
			t.Errorf("expected sheet ID 'test-sheet-id', got %q", p.googleSheetsID)
		}
		if p.sheetName != "Shortcuts" {
			t.Errorf("expected sheet name 'Shortcuts', got %q", p.sheetName)
		}
		if p.timeout != 10*time.Second {
			t.Errorf("expected timeout 10s, got %v", p.timeout)
		}
		if p.srv == nil {
			t.Error("expected sheets.Service to be initialized")
		}
	})

	t.Run("trims whitespace on sheetID", func(t *testing.T) {
		t.Parallel()
		p, err := NewProvider(ctx, "  test-sheet-id \t\n", "Shortcuts", option.WithoutAuthentication())
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if p.googleSheetsID != "test-sheet-id" {
			t.Errorf("expected trimmed sheet ID 'test-sheet-id', got %q", p.googleSheetsID)
		}
	})

	t.Run("trims whitespace on sheetName", func(t *testing.T) {
		t.Parallel()
		p, err := NewProvider(ctx, "test-sheet-id", "  Shortcuts \t\n", option.WithoutAuthentication())
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if p.sheetName != "Shortcuts" {
			t.Errorf("expected trimmed sheet name 'Shortcuts', got %q", p.sheetName)
		}
	})

	t.Run("treats whitespace-only sheetName as empty default range", func(t *testing.T) {
		t.Parallel()
		p, err := NewProvider(ctx, "test-sheet-id", "   \t\n ", option.WithoutAuthentication())
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if p.sheetName != "" {
			t.Errorf("expected empty sheet name for whitespace-only input, got %q", p.sheetName)
		}
	})

	t.Run("initializes cleanly with SpreadsheetsReadonlyScope and WithoutAuthentication", func(t *testing.T) {
		t.Parallel()
		p, err := NewProvider(
			ctx,
			"test-sheet-id",
			"Shortcuts",
			option.WithScopes(sheetsapi.SpreadsheetsReadonlyScope),
			option.WithoutAuthentication(),
		)
		if err != nil {
			t.Fatalf("unexpected error with SpreadsheetsReadonlyScope and WithoutAuthentication: %v", err)
		}
		if p == nil || p.srv == nil {
			t.Fatal("expected initialized provider and sheets.Service")
		}
	})

	t.Run("fails when Google Sheets client initialization fails", func(t *testing.T) {
		t.Parallel()
		p, err := NewProvider(
			ctx,
			"test-sheet-id",
			"Shortcuts",
			option.WithAuthCredentialsJSON(option.ServiceAccount, []byte("not-valid-json")),
		)
		if err == nil {
			t.Fatalf("expected error for invalid credentials JSON, got provider: %v", p)
		}
		if !strings.Contains(err.Error(), "unable to initialize Google Sheets client") {
			t.Errorf("unexpected error message: %v", err)
		}
	})
}

func TestProvider_Query_Validation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("fails when googleSheetsID is empty", func(t *testing.T) {
		t.Parallel()
		p := &Provider{
			googleSheetsID: "",
			sheetName:      "Sheet1",
		}
		rows, err := p.Query(ctx)
		if err == nil {
			t.Fatalf("expected error, got rows: %v", rows)
		}
		if !strings.Contains(err.Error(), "GOOGLE_SHEET_ID not set") {
			t.Errorf("unexpected error: %v", err)
		}
	})

	t.Run("fails when googleSheetsID is whitespace", func(t *testing.T) {
		t.Parallel()
		p := &Provider{
			googleSheetsID: "   ",
			sheetName:      "Sheet1",
		}
		rows, err := p.Query(ctx)
		if err == nil {
			t.Fatalf("expected error, got rows: %v", rows)
		}
		if !strings.Contains(err.Error(), "GOOGLE_SHEET_ID not set") {
			t.Errorf("unexpected error: %v", err)
		}
	})
}

func TestProvider_Query_UninitializedService(t *testing.T) {
	t.Parallel()
	p := &Provider{
		googleSheetsID: "test-sheet-id",
	}

	rows, err := p.Query(context.Background())
	if err == nil {
		t.Fatalf("expected error when sheets service is nil, got rows: %v", rows)
	}
	if !strings.Contains(err.Error(), "sheets service not initialized") {
		t.Errorf("expected error mentioning 'sheets service not initialized', got: %v", err)
	}
}

func TestProvider_Query_Success(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		sheetName     string
		expectedRange string
	}{
		{
			name:          "default range when sheetName is empty",
			sheetName:     "",
			expectedRange: "A:B",
		},
		{
			name:          "default range when sheetName is whitespace only",
			sheetName:     "   \t\n ",
			expectedRange: "A:B",
		},
		{
			name:          "prepends sheetName to range",
			sheetName:     "Shortcuts",
			expectedRange: "'Shortcuts'!A:B",
		},
		{
			name:          "trims surrounding whitespace on sheetName",
			sheetName:     "  Shortcuts  ",
			expectedRange: "'Shortcuts'!A:B",
		},
		{
			name:          "escapes single quotes in sheetName",
			sheetName:     "Team's Links",
			expectedRange: "'Team''s Links'!A:B",
		},
		{
			name:          "escapes multiple single quotes in sheetName",
			sheetName:     "A'B'C",
			expectedRange: "'A''B''C'!A:B",
		},
		{
			name:          "handles spaces in sheetName",
			sheetName:     "Prod Redirects 2026",
			expectedRange: "'Prod Redirects 2026'!A:B",
		},
		{
			name:          "handles exclamation mark in sheetName",
			sheetName:     "Links!Important",
			expectedRange: "'Links!Important'!A:B",
		},
		{
			name:          "handles colon in sheetName",
			sheetName:     "Links:Prod",
			expectedRange: "'Links:Prod'!A:B",
		},
		{
			name:          "handles unicode characters in sheetName",
			sheetName:     "Liens 🚀 日本語",
			expectedRange: "'Liens 🚀 日本語'!A:B",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var recordedMethod string
			var recordedEscapedPath string
			p := newMockSheetsProvider(t, tc.sheetName, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				recordedMethod = r.Method
				recordedEscapedPath = r.URL.EscapedPath()
				w.Header().Set("Content-Type", "application/json")
				resp := sheetsapi.ValueRange{
					Values: [][]interface{}{
						{"gh", "https://github.com"},
						{"docs", "https://pkg.go.dev"},
					},
				}
				_ = json.NewEncoder(w).Encode(resp)
			}))

			rows, err := p.Query(context.Background())
			if err != nil {
				t.Fatalf("unexpected Query error: %v", err)
			}

			if recordedMethod != http.MethodGet {
				t.Errorf("expected HTTP method %s, got %s", http.MethodGet, recordedMethod)
			}

			if len(rows) != 2 {
				t.Fatalf("expected 2 rows, got %d", len(rows))
			}
			if rows[0][0] != "gh" || rows[0][1] != "https://github.com" {
				t.Errorf("row 0 mismatch: %v", rows[0])
			}
			if rows[1][0] != "docs" || rows[1][1] != "https://pkg.go.dev" {
				t.Errorf("row 1 mismatch: %v", rows[1])
			}

			decodedPath, err := url.PathUnescape(recordedEscapedPath)
			if err != nil {
				t.Fatalf("failed to unescape recorded path %q: %v", recordedEscapedPath, err)
			}

			// Verify the request path targeted the correct spreadsheet ID and range.
			if !strings.Contains(decodedPath, "/spreadsheets/test-spreadsheet-id/values/") {
				t.Errorf("expected URL path to contain spreadsheet ID, got: %s", decodedPath)
			}
			expectedSuffix := "/values/" + tc.expectedRange
			if !strings.HasSuffix(decodedPath, expectedSuffix) {
				t.Errorf("expected URL path to end with %q, got: %s", expectedSuffix, decodedPath)
			}
		})
	}
}

func TestProvider_Query_EmptySheetResponse(t *testing.T) {
	t.Parallel()

	p := newMockSheetsProvider(t, "", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"range":"A:B"}`))
	}))

	rows, err := p.Query(context.Background())
	if err != nil {
		t.Fatalf("expected no error for empty sheet response, got: %v", err)
	}
	if len(rows) != 0 {
		t.Errorf("expected empty/nil rows, got %v", rows)
	}
}

func TestProvider_Query_TrimsStructLiteralSheetID(t *testing.T) {
	t.Parallel()

	var recordedEscapedPath string
	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		recordedEscapedPath = r.URL.EscapedPath()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"range":"A:B","values":[["go","https://go.dev"]]}`))
	}))
	t.Cleanup(mockServer.Close)

	srv, err := sheetsapi.NewService(
		context.Background(),
		option.WithEndpoint(mockServer.URL),
		option.WithoutAuthentication(),
		option.WithHTTPClient(mockServer.Client()),
	)
	if err != nil {
		t.Fatalf("failed to create sheets service: %v", err)
	}

	p := &Provider{
		googleSheetsID: "  padded-sheet-id \t\n",
		sheetName:      "  My Tab  ",
		retryDelay:     time.Millisecond,
		srv:            srv,
	}

	rows, err := p.Query(context.Background())
	if err != nil {
		t.Fatalf("unexpected Query error: %v", err)
	}
	if len(rows) != 1 || rows[0][0] != "go" {
		t.Fatalf("unexpected rows: %v", rows)
	}

	decodedPath, err := url.PathUnescape(recordedEscapedPath)
	if err != nil {
		t.Fatalf("failed to unescape path %q: %v", recordedEscapedPath, err)
	}
	expectedPath := "/v4/spreadsheets/padded-sheet-id/values/'My Tab'!A:B"
	if decodedPath != expectedPath {
		t.Errorf("expected decoded path %q, got %q", expectedPath, decodedPath)
	}
}

func TestProvider_Query_Errors(t *testing.T) {
	t.Parallel()

	t.Run("returns error when API server responds with persistent 500", func(t *testing.T) {
		t.Parallel()
		var attempts atomic.Int32
		p := newMockSheetsProvider(t, "", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			attempts.Add(1)
			http.Error(w, `{"error":{"code":500,"message":"internal error"}}`, http.StatusInternalServerError)
		}))

		rows, err := p.Query(context.Background())
		if err == nil {
			t.Fatalf("expected error, got rows: %v", rows)
		}
		if !strings.Contains(err.Error(), "unable to retrieve data from sheet") {
			t.Errorf("expected 'unable to retrieve data from sheet' error, got: %v", err)
		}
		var apiErr *googleapi.Error
		if !errors.As(err, &apiErr) || apiErr.Code != http.StatusInternalServerError {
			t.Errorf("expected wrapped *googleapi.Error with status 500, got: %v", err)
		}
		if got := attempts.Load(); got != 3 {
			t.Errorf("expected 3 total attempts (1 initial + 2 retries), got %d", got)
		}
	})

	t.Run("returns error when context is already canceled", func(t *testing.T) {
		t.Parallel()
		var attempts atomic.Int32
		p := newMockSheetsProvider(t, "", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			attempts.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(sheetsapi.ValueRange{})
		}))

		canceledCtx, cancel := context.WithCancel(context.Background())
		cancel()

		_, err := p.Query(canceledCtx)
		if err == nil {
			t.Fatal("expected error with canceled context, got nil")
		}
		if !errors.Is(err, context.Canceled) {
			t.Errorf("expected context.Canceled error, got: %v", err)
		}
		if got := attempts.Load(); got != 0 {
			t.Errorf("expected 0 server attempts for already-canceled context, got %d", got)
		}
	})

	t.Run("returns error when timeout is exceeded", func(t *testing.T) {
		t.Parallel()
		var attempts atomic.Int32
		p := newMockSheetsProvider(t, "", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			attempts.Add(1)
			<-r.Context().Done()
		}))

		p.timeout = 20 * time.Millisecond
		_, err := p.Query(context.Background())
		if err == nil {
			t.Fatal("expected timeout error, got nil")
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("expected context.DeadlineExceeded error, got: %v", err)
		}
		if got := attempts.Load(); got != 1 {
			t.Errorf("expected 1 attempt without retrying after deadline exceeded, got %d", got)
		}
	})

	t.Run("does not retry malformed JSON response body", func(t *testing.T) {
		t.Parallel()
		var attempts atomic.Int32
		p := newMockSheetsProvider(t, "", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			attempts.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{invalid-json`))
		}))

		_, err := p.Query(context.Background())
		if err == nil {
			t.Fatal("expected JSON decode error, got nil")
		}
		if got := attempts.Load(); got != 1 {
			t.Errorf("expected 1 attempt for malformed JSON, got %d", got)
		}
	})
}

func TestProvider_Query_Retries(t *testing.T) {
	t.Parallel()

	t.Run("retries transient 429 then 503 and succeeds on 3rd attempt", func(t *testing.T) {
		t.Parallel()
		var attempts atomic.Int32
		p := newMockSheetsProvider(t, "Shortcuts", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := attempts.Add(1)
			switch n {
			case 1:
				http.Error(w, `{"error":{"code":429,"message":"rate limited"}}`, http.StatusTooManyRequests)
			case 2:
				http.Error(w, `{"error":{"code":503,"message":"service unavailable"}}`, http.StatusServiceUnavailable)
			default:
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(sheetsapi.ValueRange{
					Values: [][]interface{}{{"ok", "https://example.com"}},
				})
			}
		}))

		rows, err := p.Query(context.Background())
		if err != nil {
			t.Fatalf("expected Query to succeed after retries, got error: %v", err)
		}
		if got := attempts.Load(); got != 3 {
			t.Errorf("expected 3 attempts, got %d", got)
		}
		if len(rows) != 1 || rows[0][0] != "ok" {
			t.Errorf("unexpected rows: %v", rows)
		}
	})

	t.Run("retries transient io.ErrUnexpectedEOF network error", func(t *testing.T) {
		t.Parallel()
		var attempts atomic.Int32
		mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(sheetsapi.ValueRange{
				Values: [][]interface{}{{"recovered", "https://example.com"}},
			})
		}))
		t.Cleanup(mockServer.Close)

		baseTransport := mockServer.Client().Transport
		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if attempts.Add(1) == 1 {
					return nil, fmt.Errorf("read tcp: %w", io.ErrUnexpectedEOF)
				}
				return baseTransport.RoundTrip(r)
			}),
		}

		p, err := NewProvider(
			context.Background(),
			"test-spreadsheet-id",
			"",
			option.WithEndpoint(mockServer.URL),
			option.WithoutAuthentication(),
			option.WithHTTPClient(client),
		)
		if err != nil {
			t.Fatalf("failed to create provider: %v", err)
		}
		p.retryDelay = time.Millisecond

		rows, err := p.Query(context.Background())
		if err != nil {
			t.Fatalf("expected retry recovery on io.ErrUnexpectedEOF, got: %v", err)
		}
		if got := attempts.Load(); got != 2 {
			t.Errorf("expected 2 attempts, got %d", got)
		}
		if len(rows) != 1 || rows[0][0] != "recovered" {
			t.Errorf("unexpected rows: %v", rows)
		}
	})

	nonRetryableStatuses := []int{
		http.StatusBadRequest,
		http.StatusUnauthorized,
		http.StatusForbidden,
		http.StatusNotFound,
	}
	for _, status := range nonRetryableStatuses {
		t.Run(fmt.Sprintf("does not retry non-retryable HTTP %d", status), func(t *testing.T) {
			t.Parallel()
			var attempts atomic.Int32
			p := newMockSheetsProvider(t, "", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				attempts.Add(1)
				http.Error(w, fmt.Sprintf(`{"error":{"code":%d,"message":"client error"}}`, status), status)
			}))

			_, err := p.Query(context.Background())
			if err == nil {
				t.Fatalf("expected error for HTTP %d, got nil", status)
			}
			var apiErr *googleapi.Error
			if !errors.As(err, &apiErr) || apiErr.Code != status {
				t.Errorf("expected *googleapi.Error with code %d, got: %v", status, err)
			}
			if got := attempts.Load(); got != 1 {
				t.Errorf("expected 1 attempt for HTTP %d, got %d", status, got)
			}
		})
	}

	t.Run("aborts retry promptly if context expires during backoff wait", func(t *testing.T) {
		t.Parallel()
		var attempts atomic.Int32
		p := newMockSheetsProvider(t, "", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			attempts.Add(1)
			http.Error(w, `{"error":{"code":503,"message":"unavailable"}}`, http.StatusServiceUnavailable)
		}))

		p.retryDelay = 5 * time.Second
		p.timeout = 30 * time.Millisecond

		start := time.Now()
		_, err := p.Query(context.Background())
		elapsed := time.Since(start)

		if err == nil {
			t.Fatal("expected error when context expires during backoff, got nil")
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("expected context.DeadlineExceeded, got: %v", err)
		}
		if got := attempts.Load(); got != 1 {
			t.Errorf("expected 1 attempt before backoff abort, got %d", got)
		}
		if elapsed >= time.Second {
			t.Errorf("expected prompt abort during backoff, took %v", elapsed)
		}
	})

	t.Run("retries transient net.Error timeout", func(t *testing.T) {
		t.Parallel()
		var attempts atomic.Int32
		mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(sheetsapi.ValueRange{
				Values: [][]interface{}{{"ok", "https://example.com"}},
			})
		}))
		t.Cleanup(mockServer.Close)

		baseTransport := mockServer.Client().Transport
		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if attempts.Add(1) == 1 {
					return nil, fakeNetError{msg: "i/o timeout", timeout: true}
				}
				return baseTransport.RoundTrip(r)
			}),
		}

		p, err := NewProvider(
			context.Background(),
			"test-spreadsheet-id",
			"",
			option.WithEndpoint(mockServer.URL),
			option.WithoutAuthentication(),
			option.WithHTTPClient(client),
		)
		if err != nil {
			t.Fatalf("failed to create provider: %v", err)
		}
		p.retryDelay = time.Millisecond

		rows, err := p.Query(context.Background())
		if err != nil {
			t.Fatalf("expected retry recovery on transient net.Error, got: %v", err)
		}
		if got := attempts.Load(); got != 2 {
			t.Errorf("expected 2 attempts, got %d", got)
		}
		if len(rows) != 1 || rows[0][0] != "ok" {
			t.Errorf("unexpected rows: %v", rows)
		}
	})
}

func TestIsRetryableError(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		err  error
		want bool
	}{
		{name: "nil error", err: nil, want: false},
		{name: "context canceled", err: context.Canceled, want: false},
		{name: "wrapped context canceled", err: fmt.Errorf("req: %w", context.Canceled), want: false},
		{name: "context deadline exceeded", err: context.DeadlineExceeded, want: false},
		{name: "wrapped deadline exceeded", err: fmt.Errorf("req: %w", context.DeadlineExceeded), want: false},
		{name: "HTTP 429", err: &googleapi.Error{Code: http.StatusTooManyRequests}, want: true},
		{name: "HTTP 500", err: &googleapi.Error{Code: http.StatusInternalServerError}, want: true},
		{name: "HTTP 502", err: &googleapi.Error{Code: http.StatusBadGateway}, want: true},
		{name: "HTTP 503", err: &googleapi.Error{Code: http.StatusServiceUnavailable}, want: true},
		{name: "HTTP 504", err: &googleapi.Error{Code: http.StatusGatewayTimeout}, want: true},
		{name: "HTTP 400", err: &googleapi.Error{Code: http.StatusBadRequest}, want: false},
		{name: "HTTP 401", err: &googleapi.Error{Code: http.StatusUnauthorized}, want: false},
		{name: "HTTP 403", err: &googleapi.Error{Code: http.StatusForbidden}, want: false},
		{name: "HTTP 404", err: &googleapi.Error{Code: http.StatusNotFound}, want: false},
		{name: "unexpected EOF", err: fmt.Errorf("stream: %w", io.ErrUnexpectedEOF), want: true},
		{name: "net timeout", err: fakeNetError{msg: "timeout", timeout: true}, want: true},
		{name: "net temporary only (deprecated)", err: fakeNetError{msg: "temp", temporary: true}, want: false},
		{name: "net permanent", err: fakeNetError{msg: "perm"}, want: false},
		{name: "generic error", err: errors.New("malformed json"), want: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := isRetryableError(tc.err); got != tc.want {
				t.Errorf("isRetryableError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestProvider_Query_DefaultTimeoutFallback(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		timeout time.Duration
	}{
		{name: "zero timeout falls back to default", timeout: 0},
		{name: "negative timeout falls back to default", timeout: -5 * time.Second},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(sheetsapi.ValueRange{
					Values: [][]interface{}{
						{"gh", "https://github.com"},
					},
				})
			}))
			t.Cleanup(mockServer.Close)

			var hasDeadline bool
			var remaining time.Duration
			baseTransport := mockServer.Client().Transport
			inspectClient := &http.Client{
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					var deadline time.Time
					deadline, hasDeadline = r.Context().Deadline()
					if hasDeadline {
						remaining = time.Until(deadline)
					}
					return baseTransport.RoundTrip(r)
				}),
			}

			p, err := NewProvider(
				context.Background(),
				"test-sheet-id",
				"",
				option.WithEndpoint(mockServer.URL),
				option.WithoutAuthentication(),
				option.WithHTTPClient(inspectClient),
			)
			if err != nil {
				t.Fatalf("failed to create provider: %v", err)
			}

			p.timeout = tc.timeout
			p.retryDelay = time.Millisecond
			rows, err := p.Query(context.Background())
			if err != nil {
				t.Fatalf("expected Query to succeed with fallback timeout, got error: %v", err)
			}
			if len(rows) != 1 || rows[0][0] != "gh" {
				t.Errorf("unexpected rows: %v", rows)
			}
			if !hasDeadline {
				t.Fatal("expected outgoing request context to have a deadline")
			}
			if remaining < defaultTimeout-2*time.Second || remaining > defaultTimeout+time.Second {
				t.Errorf("expected outgoing request deadline around %v, got %v", defaultTimeout, remaining)
			}
		})
	}
}

func TestProvider_Query_Concurrent(t *testing.T) {
	t.Parallel()

	var reqCount atomic.Int32
	p := newMockSheetsProvider(t, "Shortcuts", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := reqCount.Add(1)
		// Return at most 2 transient 503s to exercise concurrent retries deterministically.
		if n <= 2 {
			http.Error(w, `{"error":{"code":503,"message":"temporary overload"}}`, http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(sheetsapi.ValueRange{
			Values: [][]interface{}{{"go", "https://go.dev"}},
		})
	}))

	const workers = 20
	var wg sync.WaitGroup
	errCh := make(chan error, workers)

	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rows, err := p.Query(context.Background())
			if err != nil {
				errCh <- err
				return
			}
			if len(rows) != 1 || rows[0][0] != "go" {
				errCh <- fmt.Errorf("unexpected rows: %v", rows)
			}
		}()
	}

	wg.Wait()
	close(errCh)

	for err := range errCh {
		t.Errorf("concurrent Query failed: %v", err)
	}
}

func FuzzSheetNameRange(f *testing.F) {
	seeds := []string{
		"",
		"   ",
		"\t\n",
		"Sheet1",
		"  Shortcuts  ",
		"Team's Links",
		"A'B'C",
		"'''",
		"Links!Important",
		"Links:Prod",
		"Liens 🚀 日本語",
	}
	for _, s := range seeds {
		f.Add(s)
	}

	f.Fuzz(func(t *testing.T, sheetName string) {
		got := buildReadRange(sheetName)
		trimmed := strings.TrimSpace(sheetName)
		if trimmed == "" {
			if got != "A:B" {
				t.Fatalf("expected default range %q for blank sheetName %q, got %q", "A:B", sheetName, got)
			}
			return
		}

		const suffix = "'!A:B"
		if !strings.HasPrefix(got, "'") || !strings.HasSuffix(got, suffix) {
			t.Fatalf("range %q missing expected quotes/suffix for sheetName %q", got, sheetName)
		}

		escapedInner := got[1 : len(got)-len(suffix)]
		if strings.Contains(strings.ReplaceAll(escapedInner, "''", ""), "'") {
			t.Fatalf("range %q contains unescaped single quote for sheetName %q", got, sheetName)
		}
		if unescaped := strings.ReplaceAll(escapedInner, "''", "'"); unescaped != trimmed {
			t.Fatalf("round-trip mismatch: got %q, want %q", unescaped, trimmed)
		}
	})
}
