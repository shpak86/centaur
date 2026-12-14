package connector

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"
)

//go:embed web/index.html
var webFS embed.FS

const (
	readHeaderTimeout = 5 * time.Second
	idleTimeout       = 60 * time.Second
)

// Server is the connector's web control console: it serves the UI and a small
// JSON API for reading and writing the configuration and for starting,
// stopping and restarting the tunnel client.
type Server struct {
	httpServer *http.Server
	manager    *Manager
}

// NewServer creates the console bound to address, controlling manager.
func NewServer(address string, manager *Manager) *Server {
	server := Server{manager: manager}

	mux := http.NewServeMux()
	mux.HandleFunc("/", server.handleIndex)
	mux.HandleFunc("/healthz", server.handleHealthz)
	mux.HandleFunc("/api/status", server.handleStatus)
	mux.HandleFunc("/api/logs", server.handleLogs)
	mux.HandleFunc("/api/config", server.handleConfig)
	mux.HandleFunc("/api/start", server.handleStart)
	mux.HandleFunc("/api/stop", server.handleStop)
	mux.HandleFunc("/api/restart", server.handleRestart)
	mux.HandleFunc("/api/save", server.handleSave)

	server.httpServer = &http.Server{
		Addr:              address,
		Handler:           mux,
		ReadHeaderTimeout: readHeaderTimeout,
		IdleTimeout:       idleTimeout,
	}
	return &server
}

// ListenAndServe starts the console and blocks until it stops.
func (s *Server) ListenAndServe() error {
	slog.Info("web console listening", "address", s.httpServer.Addr)
	if err := s.httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// Stop gracefully shuts down the console.
func (s *Server) Stop(ctx context.Context) error {
	slog.Info("web console stopping")
	if err := s.httpServer.Shutdown(ctx); err != nil {
		return fmt.Errorf("shutdown web console: %w", err)
	}
	return nil
}

// handleIndex serves the embedded single-page UI on "/".
func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	page, err := webFS.ReadFile("web/index.html")
	if err != nil {
		slog.Error("Read console page", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if _, err := w.Write(page); err != nil {
		slog.Debug("Write console page", "error", err)
	}
}

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write([]byte("ok")); err != nil {
		slog.Debug("healthz: write response", "error", err)
	}
}

// handleStatus answers GET /api/status with the runtime snapshot.
func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}
	writeJSON(w, http.StatusOK, s.manager.Status())
}

// handleLogs answers GET /api/logs?since=<seq> with the lines written after
// that sequence number, so the console can poll for new output instead of
// re-reading the whole buffer. An empty since means "everything you have".
func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}
	since, err := parseSince(r.URL.Query().Get("since"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}

	writeJSON(w, http.StatusOK, logsResponse{
		Lines:    s.manager.logs.Lines(since),
		Seq:      s.manager.logs.LastSeq(),
		Capacity: logCapacity,
	})
}

// logsResponse is the payload of GET /api/logs: the lines newer than the
// requested sequence number, the sequence number to ask for next time, and how
// many lines the buffer keeps (the UI trims its own list to the same size).
type logsResponse struct {
	Lines    []LogLine `json:"lines"`
	Seq      uint64    `json:"seq"`
	Capacity int       `json:"capacity"`
}

// parseSince parses the ?since= query value: the sequence number of the last
// line the caller already has. An empty value means 0 — send everything.
func parseSince(value string) (uint64, error) {
	if value == "" {
		return 0, nil
	}
	since, err := strconv.ParseUint(value, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid since %q: want a sequence number", value)
	}
	return since, nil
}

// handleConfig answers GET /api/config with the current configuration and
// accepts POST /api/config to replace it. The update is not rejected when it
// is incomplete: the response reports whether the configuration can currently
// be started, so the user can save a partial configuration and fix it later.
func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, s.manager.Config())
	case http.MethodPost:
		var config Configuration
		if err := json.NewDecoder(r.Body).Decode(&config); err != nil {
			writeError(w, http.StatusBadRequest, fmt.Errorf("parse configuration: %w", err))
			return
		}
		// Fill in the defaults (unset pool ports) before storing and
		// validating, so the response describes the configuration that would
		// actually be started.
		config = config.withDefaults()
		s.manager.UpdateConfig(config)

		if err := config.Validate(); err != nil {
			writeJSON(w, http.StatusOK, actionResult{Ok: true, Error: err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, actionResult{Ok: true})
	default:
		methodNotAllowed(w, http.MethodGet, http.MethodPost)
	}
}

func (s *Server) handleStart(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	if err := s.manager.Start(); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, actionResult{Ok: true})
}

func (s *Server) handleStop(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	if err := s.manager.Stop(); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, actionResult{Ok: true})
}

func (s *Server) handleRestart(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	if err := s.manager.Restart(); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, actionResult{Ok: true})
}

func (s *Server) handleSave(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	if err := s.manager.Save(); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, actionResult{Ok: true})
}

// actionResult is the JSON response of the mutating endpoints.
type actionResult struct {
	Ok    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(payload); err != nil {
		slog.Debug("Write JSON response", "error", err)
	}
}

func writeError(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, actionResult{Ok: false, Error: err.Error()})
}

func requireMethod(w http.ResponseWriter, r *http.Request, method string) bool {
	if r.Method != method {
		methodNotAllowed(w, method)
		return false
	}
	return true
}

func methodNotAllowed(w http.ResponseWriter, methods ...string) {
	w.Header().Set("Allow", strings.Join(methods, ", "))
	http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
}
