// Package web serves the embedded control panel and its JSON API.
//
// Everything the tkinter panel and the old broken web UI did lives here as
// one surface: dashboard, live activity (SSE), chat with the agent,
// sessions, approvals, memory, integrations and config editing — served by
// the daemon itself, so it works over SSH and in `systemc gui`.
package web

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/TheRealHyperno/systemc/internal/approvals"
	"github.com/TheRealHyperno/systemc/internal/bus"
	"github.com/TheRealHyperno/systemc/internal/config"
	"github.com/TheRealHyperno/systemc/internal/engine"
	"github.com/TheRealHyperno/systemc/internal/integrations"
	"github.com/TheRealHyperno/systemc/internal/llm"
	"github.com/TheRealHyperno/systemc/internal/memory"
	"github.com/TheRealHyperno/systemc/internal/session"
	"github.com/TheRealHyperno/systemc/internal/tools"
	"github.com/TheRealHyperno/systemc/internal/version"
)

//go:embed all:static
var staticFS embed.FS

// Server is the web panel + API.
type Server struct {
	cfg      *config.Config
	bus      *bus.Bus
	agent    *engine.Agent
	sessions *session.Store
	memory   *memory.Store
	registry *tools.Registry
	apprs    *approvals.Manager
	integr   *integrations.Manager
	provider llm.Provider
	rate     *llm.RateLimiter

	started time.Time
	up      atomic.Bool
	token   string
	listen  string

	shutdownMu sync.Mutex
	shutdown   context.CancelFunc
}

// SetShutdown wires the daemon's cancel function so the panel's Stop button
// (and `systemc stop`) can shut the daemon down cleanly.
func (s *Server) SetShutdown(cancel context.CancelFunc) {
	s.shutdownMu.Lock()
	defer s.shutdownMu.Unlock()
	s.shutdown = cancel
}

// New builds the server.
func New(cfg *config.Config, eventBus *bus.Bus, agent *engine.Agent,
	sessions *session.Store, mem *memory.Store, registry *tools.Registry,
	apprs *approvals.Manager, integr *integrations.Manager,
	provider llm.Provider, rate *llm.RateLimiter) *Server {
	return &Server{
		cfg: cfg, bus: eventBus, agent: agent, sessions: sessions,
		memory: mem, registry: registry, apprs: apprs, integr: integr,
		provider: provider, rate: rate,
		started: time.Now(),
		token:   cfg.Web.Token,
		listen:  cfg.Web.Listen,
	}
}

// Handler builds the HTTP mux (exported for tests).
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	// Static panel (methodless pattern so it never conflicts with /api/).
	sub, err := fs.Sub(staticFS, "static")
	if err == nil {
		mux.Handle("/", http.FileServer(http.FS(sub)))
	}

	// Auth.
	mux.HandleFunc("POST /api/login", s.handleLogin)

	// API (authenticated).
	api := http.NewServeMux()
	api.HandleFunc("GET /api/status", s.handleStatus)
	api.HandleFunc("GET /api/events", s.handleEvents)
	api.HandleFunc("GET /api/logs", s.handleLogs)
	api.HandleFunc("GET /api/config", s.handleConfigGet)
	api.HandleFunc("PUT /api/config", s.handleConfigPut)
	api.HandleFunc("GET /api/sessions", s.handleSessions)
	api.HandleFunc("POST /api/sessions/reset", s.handleSessionReset)
	api.HandleFunc("GET /api/approvals", s.handleApprovals)
	api.HandleFunc("POST /api/approvals/decide", s.handleApprovalDecide)
	api.HandleFunc("GET /api/approvals/audit", s.handleApprovalAudit)
	api.HandleFunc("GET /api/memory", s.handleMemory)
	api.HandleFunc("PUT /api/memory/long_term", s.handleMemoryPut)
	api.HandleFunc("GET /api/memory/daily", s.handleDaily)
	api.HandleFunc("GET /api/tools", s.handleTools)
	api.HandleFunc("GET /api/integrations", s.handleIntegrations)
	api.HandleFunc("PUT /api/integrations", s.handleIntegrationsPut)
	api.HandleFunc("POST /api/chat", s.handleChat)
	api.HandleFunc("POST /api/shutdown", s.handleShutdown)

	mux.Handle("/api/", s.auth(api))
	return mux
}

// Start runs the HTTP server until ctx is cancelled.
func (s *Server) Start(ctx context.Context) error {
	addr := s.listen
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("web panel listen %s: %w", addr, err)
	}
	s.up.Store(true)
	srv := &http.Server{Handler: s.Handler(), ReadHeaderTimeout: 10 * time.Second}
	errCh := make(chan error, 1)
	go func() { errCh <- srv.Serve(listener) }()
	s.bus.Publish(bus.Event{Type: bus.PlatformUp, Data: map[string]any{
		"platform": "web", "addr": "http://" + addr}})
	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
	return nil
}

// URL is the panel address (for `systemc gui`).
func (s *Server) URL() string { return "http://" + s.listen }

// auth guards an API handler with the bearer token or login cookie.
func (s *Server) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/login" {
			next.ServeHTTP(w, r)
			return
		}
		token := ""
		if authz := r.Header.Get("Authorization"); strings.HasPrefix(authz, "Bearer ") {
			token = strings.TrimPrefix(authz, "Bearer ")
		}
		if token == "" {
			if c, err := r.Cookie("systemc_token"); err == nil {
				token = c.Value
			}
		}
		if s.token != "" && token != s.token {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Token != s.token {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"invalid token"}`))
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: "systemc_token", Value: s.token, Path: "/",
		HttpOnly: true, SameSite: http.SameSiteLaxMode,
	})
	writeJSON(w, map[string]any{"ok": true})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, code int, format string, args ...any) {
	w.WriteHeader(code)
	writeJSON(w, map[string]any{"error": fmt.Sprintf(format, args...)})
}

// handleStatus powers the dashboard.
func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	sessions, _ := s.sessions.List()
	status := map[string]any{
		"version":           version.Long(),
		"provider":          s.cfg.ActiveProvider(),
		"model":             s.cfg.EffectiveModel(),
		"source":            s.cfg.SourceLabel(),
		"uptime_seconds":    time.Since(s.started).Seconds(),
		"sessions":          len(sessions),
		"pending_approvals": len(s.apprs.Pending()),
		"tools":             len(s.registry.Schemas()),
		"workdir":           s.agent.Workdir,
		"identity_name":     s.cfg.Identity.Name,
	}
	if s.rate != nil {
		st := s.rate.Status()
		status["rate_limit"] = st
	}
	if rr, ok := s.provider.(llm.RateReporter); ok {
		if st := rr.RateStatus(); st != nil {
			status["rate_limit"] = *st
		}
	}
	writeJSON(w, status)
}

// handleEvents streams bus events over SSE.
func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		fail(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	sessionFilter := r.URL.Query().Get("session")
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	sub := s.bus.Subscribe(128)
	defer sub.Cancel()
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-heartbeat.C:
			fmt.Fprint(w, ": keepalive\n\n")
			flusher.Flush()
		case ev := <-sub.C():
			if sessionFilter != "" && ev.SessionKey != sessionFilter {
				continue
			}
			raw, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			fmt.Fprintf(w, "data: %s\n\n", raw)
			flusher.Flush()
		}
	}
}

// handleLogs returns the recent event ring (for the activity page).
func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]any{"events": s.bus.Recent(200)})
}
