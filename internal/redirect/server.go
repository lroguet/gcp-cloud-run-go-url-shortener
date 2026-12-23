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
// for the home page and 404 responses.
func NewServer(db *CachedURLMap, homeRedirect, fourZeroFourRedirect string) *Server {
	return &Server{
		db:                   db,
		homeRedirect:         homeRedirect,
		fourZeroFourRedirect: fourZeroFourRedirect,
	}
}

// NewHTTPServer builds an *http.Server with sensible timeouts serving srv.
func NewHTTPServer(addr string, srv *Server) *http.Server {
	mux := http.NewServeMux()
	mux.Handle("/", srv)
	return &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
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
	if s.homeRedirect != "" {
		http.Redirect(w, req, s.homeRedirect, http.StatusFound)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusNotFound)
	_, _ = fmt.Fprint(w, `<!DOCTYPE html>
<html><head><title>Not found</title></head><body><h1>Not found</h1><p>No redirect configured for the home page.</p></body></html>`)
}

func (s *Server) fourZeroFour(w http.ResponseWriter, req *http.Request) {
	if s.fourZeroFourRedirect != "" {
		http.Redirect(w, req, s.fourZeroFourRedirect, http.StatusFound)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusNotFound)
	_, _ = fmt.Fprint(w, "404 not found")
}

func (s *Server) redirect(w http.ResponseWriter, req *http.Request) {
	if req.Body != nil {
		defer req.Body.Close()
	}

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

	slog.InfoContext(req.Context(), "redirecting request", "path", req.URL.Path, "target", redirTo.String())
	http.Redirect(w, req, redirTo.String(), http.StatusFound)
}

func (s *Server) findRedirect(ctx context.Context, req *url.URL) (*url.URL, error) {
	path := strings.TrimPrefix(req.Path, "/")
	if path == "" {
		return nil, nil
	}

	urlMap, err := s.db.Snapshot(ctx)
	if err != nil {
		return nil, err
	}

	segments := strings.Split(path, "/")
	for i := len(segments); i > 0; i-- {
		key := strings.ToLower(strings.Join(segments[:i], "/"))
		if base, ok := urlMap[key]; ok {
			addPath := strings.Join(segments[i:], "/")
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
