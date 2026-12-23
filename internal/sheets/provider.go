// Package sheets provides a Google Sheets-backed redirect mapping provider.
package sheets

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"strings"
	"time"

	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"
	sheetsapi "google.golang.org/api/sheets/v4"
)

const (
	defaultTimeout    = 10 * time.Second
	defaultMaxRetries = 2
	defaultRetryDelay = 100 * time.Millisecond
)

// Provider queries redirect mappings from a Google Sheet.
type Provider struct {
	googleSheetsID string
	sheetName      string
	timeout        time.Duration
	retryDelay     time.Duration
	srv            *sheetsapi.Service
}

// NewProvider initializes a Google Sheets Provider with read-only scope.
func NewProvider(ctx context.Context, sheetID, sheetName string, opts ...option.ClientOption) (*Provider, error) {
	trimmedID := strings.TrimSpace(sheetID)
	if trimmedID == "" {
		return nil, errors.New("GOOGLE_SHEET_ID is required and cannot be empty")
	}

	clientOpts := make([]option.ClientOption, 0, len(opts)+1)
	clientOpts = append(clientOpts, option.WithScopes(sheetsapi.SpreadsheetsReadonlyScope))
	clientOpts = append(clientOpts, opts...)

	srv, err := sheetsapi.NewService(ctx, clientOpts...)
	if err != nil {
		return nil, fmt.Errorf("unable to initialize Google Sheets client: %w", err)
	}

	return &Provider{
		googleSheetsID: trimmedID,
		sheetName:      strings.TrimSpace(sheetName),
		timeout:        defaultTimeout,
		retryDelay:     defaultRetryDelay,
		srv:            srv,
	}, nil
}

// Query retrieves columns A and B from the configured Google Sheet.
func (p *Provider) Query(ctx context.Context) ([][]interface{}, error) {
	trimmedID := strings.TrimSpace(p.googleSheetsID)
	if trimmedID == "" {
		return nil, errors.New("GOOGLE_SHEET_ID not set")
	}
	if p.srv == nil {
		return nil, errors.New("sheets service not initialized")
	}

	timeout := p.timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}

	baseDelay := p.retryDelay
	if baseDelay <= 0 {
		baseDelay = defaultRetryDelay
	}

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	readRange := buildReadRange(p.sheetName)

	slog.DebugContext(ctx, "querying Google Sheets",
		"range", readRange,
	)

	var lastErr error
	for attempt := 0; attempt <= defaultMaxRetries; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("unable to retrieve data from sheet: %w", err)
		}

		resp, err := p.srv.Spreadsheets.Values.Get(trimmedID, readRange).Context(ctx).Do()
		if err == nil {
			slog.DebugContext(ctx, "retrieved rows from Google Sheets",
				"row_count", len(resp.Values),
			)
			return resp.Values, nil
		}

		lastErr = err
		if attempt == defaultMaxRetries || !isRetryableError(err) || ctx.Err() != nil {
			break
		}

		delay := retryBackoff(baseDelay, attempt)
		slog.DebugContext(ctx, "retrying Google Sheets query after transient error",
			"attempt", attempt+1,
			"max_attempts", defaultMaxRetries+1,
			"backoff", delay,
			"error", err,
		)

		timer := time.NewTimer(delay)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return nil, fmt.Errorf("unable to retrieve data from sheet: %w", ctx.Err())
		}
	}

	return nil, fmt.Errorf("unable to retrieve data from sheet: %w", lastErr)
}

func buildReadRange(sheetName string) string {
	trimmed := strings.TrimSpace(sheetName)
	if trimmed == "" {
		return "A:B"
	}
	escaped := strings.ReplaceAll(trimmed, "'", "''")
	return fmt.Sprintf("'%s'!A:B", escaped)
}

func isRetryableError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}

	var apiErr *googleapi.Error
	if errors.As(err, &apiErr) {
		switch apiErr.Code {
		case http.StatusTooManyRequests,
			http.StatusInternalServerError,
			http.StatusBadGateway,
			http.StatusServiceUnavailable,
			http.StatusGatewayTimeout:
			return true
		default:
			return false
		}
	}

	if errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}

	var netErr net.Error
	if errors.As(err, &netErr) {
		return netErr.Timeout()
	}

	return false
}

func retryBackoff(base time.Duration, attempt int) time.Duration {
	backoff := base << attempt
	if backoff <= 1 {
		return backoff
	}
	half := backoff / 2
	//nolint:gosec // non-cryptographic jitter for retry backoff
	return half + time.Duration(rand.Int64N(int64(half)+1))
}
