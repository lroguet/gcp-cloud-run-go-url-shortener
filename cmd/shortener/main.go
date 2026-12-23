// Command shortener runs an HTTP URL shortener backed by a Google Sheet,
// designed for deployment on Google Cloud Run.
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
	defaultShutdownTimeout = 8 * time.Second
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
			if len(groups) > 0 {
				return a
			}
			switch a.Key {
			case slog.LevelKey:
				a.Key = "severity"
				if lvl, ok := a.Value.Any().(slog.Level); ok && lvl == slog.LevelWarn {
					a.Value = slog.StringValue("WARNING")
				}
			case slog.MessageKey:
				a.Key = "message"
			}
			return a
		},
	}))
}

type runDeps struct {
	getenv          func(string) string
	newProvider     func(ctx context.Context, sheetID, sheetName string) (redirect.DataProvider, error)
	listen          func(addr string) (net.Listener, error)
	shutdownTimeout time.Duration
	onListening     func(addr string)
}

func run(ctx context.Context, deps runDeps) error {
	cfg, err := loadConfig(deps.getenv)
	if err != nil {
		return fmt.Errorf("invalid configuration: %w", err)
	}

	sheetsProv, err := deps.newProvider(ctx, cfg.googleSheetID, cfg.sheetName)
	if err != nil {
		return fmt.Errorf("failed to initialize Google Sheets provider: %w", err)
	}

	addr := net.JoinHostPort(cfg.listenAddr, cfg.port)
	ln, err := deps.listen(addr)
	if err != nil {
		return fmt.Errorf("failed to listen on %s: %w", addr, err)
	}

	db := redirect.NewCachedURLMapWithContext(ctx, cfg.cacheTTL, sheetsProv)
	srv := redirect.NewServer(db, cfg.homeRedirect, cfg.fourZeroFourRedirect)
	httpSrv := redirect.NewHTTPServer(ln.Addr().String(), srv)

	if deps.onListening != nil {
		deps.onListening(ln.Addr().String())
	}

	errCh := make(chan error, 1)
	go func() {
		slog.Info("starting HTTP server", "addr", ln.Addr().String())
		errCh <- httpSrv.Serve(ln)
	}()

	select {
	case err := <-errCh:
		return fmt.Errorf("HTTP server failed: %w", err)
	case <-ctx.Done():
		slog.Info("shutting down HTTP server")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), deps.shutdownTimeout)
		defer cancel()

		if err := httpSrv.Shutdown(shutdownCtx); err != nil {
			_ = httpSrv.Close()
			if serveErr := <-errCh; serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
				return fmt.Errorf("HTTP server shutdown failed: %w", errors.Join(err, serveErr))
			}
			return fmt.Errorf("HTTP server shutdown failed: %w", err)
		}
		if err := <-errCh; err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("HTTP server exited with error: %w", err)
		}
		slog.Info("HTTP server stopped gracefully")
		return nil
	}
}

func executeMain(ctx context.Context, stdout io.Writer, deps runDeps) int {
	slog.SetDefault(newLogger(stdout))

	if err := run(ctx, deps); err != nil {
		slog.Error("server exited with error", "error", err)
		return 1
	}
	return 0
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	deps := runDeps{
		getenv: os.Getenv,
		newProvider: func(ctx context.Context, sheetID, sheetName string) (redirect.DataProvider, error) {
			return sheets.NewProvider(ctx, sheetID, sheetName)
		},
		listen: func(addr string) (net.Listener, error) {
			return net.Listen("tcp", addr)
		},
		shutdownTimeout: defaultShutdownTimeout,
	}

	code := executeMain(ctx, os.Stdout, deps)
	stop()
	if code != 0 {
		os.Exit(code)
	}
}
