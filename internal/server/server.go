// Package server exposes the REST + SSE API and serves the embedded SPA.
package server

import (
	"crypto/subtle"
	"encoding/json"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"

	"github.com/snapfix/snapfix/internal/config"
	"github.com/snapfix/snapfix/internal/engine"
	"github.com/snapfix/snapfix/internal/store"
)

// Server wires the HTTP layer to the engine and store.
type Server struct {
	cfg     config.Config
	st      *store.Store
	mgr     *engine.Manager
	static  fs.FS // built SPA (may be empty)
	version string
}

// New creates the server. static is the built frontend (nil for none).
func New(cfg config.Config, st *store.Store, mgr *engine.Manager, static fs.FS, version string) *Server {
	return &Server{cfg: cfg, st: st, mgr: mgr, static: static, version: version}
}

// Handler builds the HTTP routing table.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /api/system", s.handleSystem)
	mux.HandleFunc("GET /api/config", s.handleConfig)
	mux.HandleFunc("GET /api/sources/browse", s.handleBrowse)

	mux.HandleFunc("POST /api/uploads", s.handleCreateUpload)
	mux.HandleFunc("PUT /api/uploads/{id}/chunks/{offset}", s.handleUploadChunk)
	mux.HandleFunc("GET /api/uploads/{id}", s.handleUploadStatus)
	mux.HandleFunc("POST /api/uploads/{id}/complete", s.handleUploadComplete)

	mux.HandleFunc("POST /api/jobs", s.handleCreateJob)
	mux.HandleFunc("GET /api/jobs", s.handleListJobs)
	mux.HandleFunc("GET /api/jobs/{id}", s.handleGetJob)
	mux.HandleFunc("POST /api/jobs/{id}/start", s.jobAction("start"))
	mux.HandleFunc("POST /api/jobs/{id}/pause", s.jobAction("pause"))
	mux.HandleFunc("POST /api/jobs/{id}/cancel", s.jobAction("cancel"))
	mux.HandleFunc("POST /api/jobs/{id}/retry-failed", s.jobAction("retry-failed"))
	mux.HandleFunc("POST /api/jobs/{id}/estimate", s.handleEstimate)
	mux.HandleFunc("GET /api/jobs/{id}/events", s.handleEvents)
	mux.HandleFunc("GET /api/jobs/{id}/warnings", s.handleWarnings)
	mux.HandleFunc("GET /api/jobs/{id}/warnings.csv", s.handleWarningsCSV)
	mux.HandleFunc("GET /api/jobs/{id}/units", s.handleUnits)
	mux.HandleFunc("GET /api/jobs/{id}/output/tree", s.handleOutputTree)
	mux.HandleFunc("GET /api/jobs/{id}/output.zip", s.handleOutputZip)
	mux.HandleFunc("GET /api/output/file", s.handleOutputFile)

	mux.HandleFunc("/", s.handleStatic)

	return s.withAuth(withLogging(mux))
}

// withAuth enforces bearer auth on /api/ when a token is configured. SSE
// and download links may pass ?token= instead (EventSource cannot set
// headers).
func (s *Server) withAuth(next http.Handler) http.Handler {
	if s.cfg.AuthToken == "" {
		return next
	}
	token := s.cfg.AuthToken
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			if got == "" {
				got = r.URL.Query().Get("token")
			}
			if subtle.ConstantTimeCompare([]byte(got), []byte(token)) != 1 {
				writeErr(w, http.StatusUnauthorized, "missing or invalid token")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func withLogging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r)
		if strings.HasPrefix(r.URL.Path, "/api/") && r.URL.Path != "/api/jobs" {
			slog.Debug("http", "method", r.Method, "path", r.URL.Path)
		}
	})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}
