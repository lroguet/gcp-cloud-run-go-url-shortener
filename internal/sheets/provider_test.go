package sheets

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"google.golang.org/api/option"
	sheetsapi "google.golang.org/api/sheets/v4"
)

// Compile-time assertion verifying Provider implements the Query contract.
var _ interface {
	Query(context.Context) ([][]interface{}, error)
} = (*Provider)(nil)

func TestNewProvider(t *testing.T) {
	ctx := context.Background()

	t.Run("fails when sheetID is empty", func(t *testing.T) {
		p, err := NewProvider(ctx, "", "Sheet1")
		if err == nil {
			t.Fatalf("expected error for empty sheetID, got provider: %v", p)
		}
		if !strings.Contains(err.Error(), "GOOGLE_SHEET_ID is required") {
			t.Errorf("unexpected error message: %v", err)
		}
	})

	t.Run("fails when sheetID is whitespace", func(t *testing.T) {
		p, err := NewProvider(ctx, "   \t\n", "Sheet1")
		if err == nil {
			t.Fatalf("expected error for whitespace sheetID, got provider: %v", p)
		}
		if !strings.Contains(err.Error(), "GOOGLE_SHEET_ID is required") {
			t.Errorf("unexpected error message: %v", err)
		}
	})

	t.Run("initializes successfully with valid parameters", func(t *testing.T) {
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
		p, err := NewProvider(ctx, "  test-sheet-id \t\n", "Shortcuts", option.WithoutAuthentication())
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if p.googleSheetsID != "test-sheet-id" {
			t.Errorf("expected trimmed sheet ID 'test-sheet-id', got %q", p.googleSheetsID)
		}
	})

	t.Run("initializes cleanly with SpreadsheetsReadonlyScope and WithoutAuthentication", func(t *testing.T) {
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
	ctx := context.Background()

	t.Run("fails when googleSheetsID is empty", func(t *testing.T) {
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
			name:          "prepends sheetName to range",
			sheetName:     "Shortcuts",
			expectedRange: "'Shortcuts'!A:B",
		},
		{
			name:          "escapes single quotes in sheetName",
			sheetName:     "Team's Links",
			expectedRange: "'Team''s Links'!A:B",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var recordedEscapedPath string
			mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
			defer mockServer.Close()

			p, err := NewProvider(
				context.Background(),
				"test-spreadsheet-id",
				tc.sheetName,
				option.WithEndpoint(mockServer.URL),
				option.WithoutAuthentication(),
				option.WithHTTPClient(mockServer.Client()),
			)
			if err != nil {
				t.Fatalf("failed to create Provider: %v", err)
			}

			rows, err := p.Query(context.Background())
			if err != nil {
				t.Fatalf("unexpected Query error: %v", err)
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

			// Verify the request path targeted the correct spreadsheet ID and range
			if !strings.Contains(decodedPath, "test-spreadsheet-id") {
				t.Errorf("expected URL path to contain spreadsheet ID, got: %s", decodedPath)
			}
			expectedSuffix := "/values/" + tc.expectedRange
			if !strings.Contains(decodedPath, tc.expectedRange) || !strings.HasSuffix(decodedPath, expectedSuffix) {
				t.Errorf("expected URL path to contain range %q (ending with %q), got: %s", tc.expectedRange, expectedSuffix, decodedPath)
			}
		})
	}
}

func TestProvider_Query_Errors(t *testing.T) {
	t.Run("returns error when API server responds with 500", func(t *testing.T) {
		mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, `{"error":{"code":500,"message":"internal error"}}`, http.StatusInternalServerError)
		}))
		defer mockServer.Close()

		p, err := NewProvider(
			context.Background(),
			"test-sheet-id",
			"",
			option.WithEndpoint(mockServer.URL),
			option.WithoutAuthentication(),
			option.WithHTTPClient(mockServer.Client()),
		)
		if err != nil {
			t.Fatalf("failed to create provider: %v", err)
		}

		rows, err := p.Query(context.Background())
		if err == nil {
			t.Fatalf("expected error, got rows: %v", rows)
		}
		if !strings.Contains(err.Error(), "unable to retrieve data from sheet") {
			t.Errorf("expected 'unable to retrieve data from sheet' error, got: %v", err)
		}
	})

	t.Run("returns error when context is already canceled", func(t *testing.T) {
		mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(sheetsapi.ValueRange{})
		}))
		defer mockServer.Close()

		p, err := NewProvider(
			context.Background(),
			"test-sheet-id",
			"",
			option.WithEndpoint(mockServer.URL),
			option.WithoutAuthentication(),
			option.WithHTTPClient(mockServer.Client()),
		)
		if err != nil {
			t.Fatalf("failed to create provider: %v", err)
		}

		canceledCtx, cancel := context.WithCancel(context.Background())
		cancel() // Cancel immediately

		_, err = p.Query(canceledCtx)
		if err == nil {
			t.Fatal("expected error with canceled context, got nil")
		}
	})

	t.Run("returns error when timeout is exceeded", func(t *testing.T) {
		mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
				return
			case <-time.After(200 * time.Millisecond):
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(sheetsapi.ValueRange{})
		}))
		defer mockServer.Close()

		p, err := NewProvider(
			context.Background(),
			"test-sheet-id",
			"",
			option.WithEndpoint(mockServer.URL),
			option.WithoutAuthentication(),
			option.WithHTTPClient(mockServer.Client()),
		)
		if err != nil {
			t.Fatalf("failed to create provider: %v", err)
		}

		// Set a very short timeout to trigger deadline exceeded
		p.timeout = 10 * time.Millisecond
		_, err = p.Query(context.Background())
		if err == nil {
			t.Fatal("expected timeout error, got nil")
		}
	})
}

func TestProvider_Query_DefaultTimeoutFallback(t *testing.T) {
	cases := []struct {
		name    string
		timeout time.Duration
	}{
		{name: "zero timeout falls back to default", timeout: 0},
		{name: "negative timeout falls back to default", timeout: -5 * time.Second},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(sheetsapi.ValueRange{
					Values: [][]interface{}{
						{"gh", "https://github.com"},
					},
				})
			}))
			defer mockServer.Close()

			p, err := NewProvider(
				context.Background(),
				"test-sheet-id",
				"",
				option.WithEndpoint(mockServer.URL),
				option.WithoutAuthentication(),
				option.WithHTTPClient(mockServer.Client()),
			)
			if err != nil {
				t.Fatalf("failed to create provider: %v", err)
			}

			p.timeout = tc.timeout
			rows, err := p.Query(context.Background())
			if err != nil {
				t.Fatalf("expected Query to succeed with fallback timeout, got error: %v", err)
			}
			if len(rows) != 1 || rows[0][0] != "gh" {
				t.Errorf("unexpected rows: %v", rows)
			}
		})
	}
}
