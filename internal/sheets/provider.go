package sheets

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"google.golang.org/api/option"
	sheetsapi "google.golang.org/api/sheets/v4"
)

const defaultTimeout = 10 * time.Second

// Provider queries redirect mappings from a Google Sheet.
type Provider struct {
	googleSheetsID string
	sheetName      string
	timeout        time.Duration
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
		sheetName:      sheetName,
		timeout:        defaultTimeout,
		srv:            srv,
	}, nil
}

// Query retrieves columns A and B from the configured Google Sheet.
func (p *Provider) Query(ctx context.Context) ([][]interface{}, error) {
	if strings.TrimSpace(p.googleSheetsID) == "" {
		return nil, errors.New("GOOGLE_SHEET_ID not set")
	}
	if p.srv == nil {
		return nil, errors.New("sheets service not initialized")
	}

	timeout := p.timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	readRange := "A:B"
	if p.sheetName != "" {
		escaped := strings.ReplaceAll(p.sheetName, "'", "''")
		readRange = fmt.Sprintf("'%s'!A:B", escaped)
	}

	slog.InfoContext(ctx, "querying Google Sheets",
		"sheet_id", p.googleSheetsID,
		"range", readRange,
	)

	resp, err := p.srv.Spreadsheets.Values.Get(p.googleSheetsID, readRange).Context(ctx).Do()
	if err != nil {
		return nil, fmt.Errorf("unable to retrieve data from sheet: %w", err)
	}

	slog.InfoContext(ctx, "retrieved rows from Google Sheets",
		"row_count", len(resp.Values),
	)

	return resp.Values, nil
}
