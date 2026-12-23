// Package redirect implements the URL shortener HTTP server and in-memory
// TTL-cached shortcut map.
package redirect

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Server handles HTTP redirect requests backed by a CachedURLMap.
type Server struct {
	db                   *CachedURLMap
	homeRedirect         string
	fourZeroFourRedirect string
}

// NewServer constructs a Server with the given cache and optional redirect URLs
// for the home page and 404 responses. Non-empty redirect URLs are validated
// with ValidateHTTPURL; invalid values are logged and ignored.
func NewServer(db *CachedURLMap, homeRedirect, fourZeroFourRedirect string) *Server {
	if homeRedirect != "" {
		if _, err := ValidateHTTPURL(homeRedirect); err != nil {
			slog.Warn("ignoring invalid home redirect URL", "url", homeRedirect, "error", err)
			homeRedirect = ""
		}
	}
	if fourZeroFourRedirect != "" {
		if _, err := ValidateHTTPURL(fourZeroFourRedirect); err != nil {
			slog.Warn("ignoring invalid 404 redirect URL", "url", fourZeroFourRedirect, "error", err)
			fourZeroFourRedirect = ""
		}
	}
	return &Server{
		db:                   db,
		homeRedirect:         homeRedirect,
		fourZeroFourRedirect: fourZeroFourRedirect,
	}
}

// NewHTTPServer builds an *http.Server with sensible timeouts, header limits,
// structured error logging, a /_healthz endpoint, and srv mounted at "/".
func NewHTTPServer(addr string, srv *Server) *http.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /_healthz", func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		if req.Method != http.MethodHead {
			_, _ = fmt.Fprint(w, "ok\n")
		}
	})
	mux.HandleFunc("/_healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Allow", "GET, HEAD")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
	})
	mux.Handle("/", srv)
	return &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    64 << 10,
		ErrorLog:          slog.NewLogLogger(slog.Default().Handler(), slog.LevelError),
	}
}

func setSecurityHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
	h.Set("X-Frame-Options", "DENY")
}

// ServeHTTP dispatches "/" to home and all other paths to redirect.
func (s *Server) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.URL.Path == "/" {
		s.home(w, req)
		return
	}
	s.redirect(w, req)
}

func (s *Server) home(w http.ResponseWriter, req *http.Request) {
	setSecurityHeaders(w)
	if s.homeRedirect != "" {
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, req, s.homeRedirect, http.StatusFound)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'")
	w.WriteHeader(http.StatusNotFound)
	if req.Method != http.MethodHead {
		_, _ = fmt.Fprint(w, `<!DOCTYPE html>
<html><head><title>Not found</title></head><body><h1>Not found</h1><p>No redirect configured for the home page.</p></body></html>`)
	}
}

func (s *Server) fourZeroFour(w http.ResponseWriter, req *http.Request) {
	setSecurityHeaders(w)
	if s.fourZeroFourRedirect != "" {
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, req, s.fourZeroFourRedirect, http.StatusFound)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusNotFound)
	if req.Method != http.MethodHead {
		_, _ = fmt.Fprint(w, "404 not found")
	}
}

func (s *Server) redirect(w http.ResponseWriter, req *http.Request) {
	if req.Body != nil {
		defer func() { _ = req.Body.Close() }()
	}
	setSecurityHeaders(w)

	redirTo, err := s.findRedirect(req.Context(), req.URL)
	if err != nil {
		slog.ErrorContext(req.Context(), "failed to find redirect", "path", req.URL.Path, "error", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	if redirTo == nil {
		s.fourZeroFour(w, req)
		return
	}

	logTarget := *redirTo
	logTarget.RawQuery = ""
	logTarget.User = nil
	slog.InfoContext(req.Context(), "redirecting request", "path", req.URL.Path, "target", logTarget.String())
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, req, redirTo.String(), http.StatusFound)
}

func (s *Server) findRedirect(ctx context.Context, req *url.URL) (*url.URL, error) {
	path := strings.TrimPrefix(req.Path, "/")
	if path == "" {
		return nil, nil
	}

	urlMap, maxSegments, err := s.db.snapshot(ctx)
	if err != nil {
		return nil, err
	}
	if len(urlMap) == 0 || maxSegments == 0 {
		return nil, nil
	}

	type segOffset struct {
		origEnd  int
		lowerEnd int
	}

	var stackOffsets [8]segOffset
	var offsets []segOffset
	if maxSegments <= len(stackOffsets) {
		offsets = stackOffsets[:0]
	} else {
		offsets = make([]segOffset, 0, min(maxSegments, 64))
	}

	var lowerBuf strings.Builder
	pos := 0
	for len(offsets) < maxSegments && pos < len(path) {
		slash := strings.IndexByte(path[pos:], '/')
		var segEnd int
		if slash < 0 {
			segEnd = len(path)
		} else {
			segEnd = pos + slash
		}

		if len(offsets) > 0 {
			lowerBuf.WriteByte('/')
		}
		lowerBuf.WriteString(strings.ToLower(path[pos:segEnd]))
		offsets = append(offsets, segOffset{
			origEnd:  segEnd,
			lowerEnd: lowerBuf.Len(),
		})

		if slash < 0 {
			break
		}
		pos = segEnd + 1
	}

	lowerAll := lowerBuf.String()
	for i := len(offsets) - 1; i >= 0; i-- {
		key := lowerAll[:offsets[i].lowerEnd]
		if base, ok := urlMap[key]; ok {
			var addPath string
			if offsets[i].origEnd < len(path) {
				addPath = path[offsets[i].origEnd+1:]
			}
			return prepRedirect(base, addPath, req.Query()), nil
		}
	}
	return nil, nil
}

func prepRedirect(base *url.URL, addPath string, query url.Values) *url.URL {
	u := *base
	if addPath != "" {
		if !strings.HasSuffix(u.Path, "/") {
			u.Path += "/"
		}
		u.Path += addPath
		u.RawPath = ""
	}
	if len(query) > 0 {
		q := u.Query()
		for k, vals := range query {
			for _, v := range vals {
				q.Add(k, v)
			}
		}
		u.RawQuery = q.Encode()
	}
	return &u
}
