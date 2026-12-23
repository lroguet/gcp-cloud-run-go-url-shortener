package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/lroguet/gcp-cloud-run-go-url-shortener/internal/redirect"
	"github.com/lroguet/gcp-cloud-run-go-url-shortener/internal/sheets"
)

const (
	defaultPort            = "8080"
	defaultCacheTTL        = 5 * time.Second
	defaultShutdownTimeout = 10 * time.Second
)

type config struct {
	port                 string
	listenAddr           string
	googleSheetID        string
	sheetName            string
	homeRedirect         string
	fourZeroFourRedirect string
	cacheTTL             time.Duration
}

func loadConfig(getenv func(string) string) (config, error) {
	port := strings.TrimSpace(getenv("PORT"))
	if port == "" {
		port = defaultPort
	}

	googleSheetID := strings.TrimSpace(getenv("GOOGLE_SHEET_ID"))
	if googleSheetID == "" {
		return config{}, errors.New("GOOGLE_SHEET_ID environment variable is required")
	}

	cacheTTL := defaultCacheTTL
	if rawTTL := strings.TrimSpace(getenv("CACHE_TTL")); rawTTL != "" {
		parsedTTL, err := time.ParseDuration(rawTTL)
		if err != nil {
			return config{}, fmt.Errorf("invalid CACHE_TTL %q: %w", rawTTL, err)
		}
		if parsedTTL <= 0 {
			return config{}, fmt.Errorf("CACHE_TTL must be positive, got %v", parsedTTL)
		}
		cacheTTL = parsedTTL
	}

	homeRedirect := strings.TrimSpace(getenv("HOME_REDIRECT"))
	if homeRedirect != "" {
		if _, err := redirect.ValidateHTTPURL(homeRedirect); err != nil {
			return config{}, fmt.Errorf("invalid HOME_REDIRECT %q: %w", homeRedirect, err)
		}
	}

	fourZeroFourRedirect := strings.TrimSpace(getenv("404_REDIRECT"))
	if fourZeroFourRedirect != "" {
		if _, err := redirect.ValidateHTTPURL(fourZeroFourRedirect); err != nil {
			return config{}, fmt.Errorf("invalid 404_REDIRECT %q: %w", fourZeroFourRedirect, err)
		}
	}

	return config{
		port:                 port,
		listenAddr:           strings.TrimSpace(getenv("LISTEN_ADDR")),
		googleSheetID:        googleSheetID,
		sheetName:            strings.TrimSpace(getenv("SHEET_NAME")),
		homeRedirect:         homeRedirect,
		fourZeroFourRedirect: fourZeroFourRedirect,
		cacheTTL:             cacheTTL,
	}, nil
}

func newLogger(w io.Writer) *slog.Logger {
	return slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			if len(groups) == 0 && a.Key == slog.LevelKey {
				a.Key = "severity"
			}
			return a
		},
	}))
}

func main() {
	slog.SetDefault(newLogger(os.Stdout))

	cfg, err := loadConfig(os.Getenv)
	if err != nil {
		slog.Error("invalid configuration", "err", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	sheetsProv, err := sheets.NewProvider(ctx, cfg.googleSheetID, cfg.sheetName)
	if err != nil {
		slog.Error("failed to initialize Google Sheets provider", "err", err)
		stop()
		os.Exit(1)
	}

	db := redirect.NewCachedURLMap(cfg.cacheTTL, sheetsProv)
	srv := redirect.NewServer(db, cfg.homeRedirect, cfg.fourZeroFourRedirect)
	httpSrv := redirect.NewHTTPServer(net.JoinHostPort(cfg.listenAddr, cfg.port), srv)

	errCh := make(chan error, 1)
	go func() {
		slog.Info("starting HTTP server", "addr", httpSrv.Addr)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		if err != nil {
			slog.Error("HTTP server failed", "err", err)
			stop()
			os.Exit(1)
		}
	case <-ctx.Done():
		slog.Info("shutting down HTTP server")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), defaultShutdownTimeout)
		defer cancel()

		if err := httpSrv.Shutdown(shutdownCtx); err != nil {
			slog.Error("HTTP server shutdown failed", "err", err)
			cancel()
			stop()
			os.Exit(1)
		}
		if err := <-errCh; err != nil {
			slog.Error("HTTP server exited with error", "err", err)
			cancel()
			stop()
			os.Exit(1)
		}
		slog.Info("HTTP server stopped gracefully")
	}
}
