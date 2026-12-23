package main

import (
	"bytes"
	"encoding/json"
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
}
