package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/TheRealHyperno/systemc/internal/bus"
	"github.com/TheRealHyperno/systemc/internal/config"
	"github.com/TheRealHyperno/systemc/internal/engine"
	"github.com/TheRealHyperno/systemc/internal/paths"
	"github.com/TheRealHyperno/systemc/internal/platform"
)

// ── config ───────────────────────────────────────────────────────────────────

var secretFields = []string{
	"discord.token", "stoat.token", "web.token",
	"providers.anthropic.api_key", "providers.openai.api_key",
}

// handleConfigGet returns the config with secrets masked.
func (s *Server) handleConfigGet(w http.ResponseWriter, r *http.Request) {
	raw, err := json.Marshal(s.cfg)
	if err != nil {
		fail(w, 500, "marshal config: %v", err)
		return
	}
	var doc map[string]any
	_ = json.Unmarshal(raw, &doc)
	for _, path := range secretFields {
		setNested(doc, path, "••••••••")
	}
	writeJSON(w, doc)
}

// handleConfigPut applies a config update. Masked secret values ("••••••••")
// are ignored so a round-trip through the UI never destroys a secret.
func (s *Server) handleConfigPut(w http.ResponseWriter, r *http.Request) {
	var patch map[string]any
	if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
		fail(w, 400, "bad JSON: %v", err)
		return
	}
	current := map[string]any{}
	if raw, err := json.Marshal(s.cfg); err == nil {
		_ = json.Unmarshal(raw, &current)
	}
	for _, path := range secretFields {
		if v, ok := getNested(patch, path); ok && v == "••••••••" {
			if old, ok := getNested(current, path); ok {
				setNested(patch, path, old)
			}
		}
	}
	merged, _ := mergeJSON(current, patch)
	raw, err := json.Marshal(merged)
	if err != nil {
		fail(w, 500, "re-marshal: %v", err)
		return
	}
	next := config.Default()
	if err := json.Unmarshal(raw, next); err != nil {
		fail(w, 400, "invalid values: %v", err)
		return
	}
	if problems := next.Validate(); len(problems) > 0 {
		writeJSON(w, map[string]any{"error": "config invalid", "problems": problems})
		return
	}
	*s.cfg = *next
	if err := s.cfg.Save(paths.ConfigFile()); err != nil {
		fail(w, 500, "save config: %v", err)
		return
	}
	s.token = s.cfg.Web.Token
	writeJSON(w, map[string]any{"ok": true, "note": "some changes apply after restart"})
}

func setNested(doc map[string]any, path string, value any) {
	parts := strings.Split(path, ".")
	node := doc
	for _, p := range parts[:len(parts)-1] {
		next, ok := node[p].(map[string]any)
		if !ok {
			return
		}
		node = next
	}
	node[parts[len(parts)-1]] = value
}

func getNested(doc map[string]any, path string) (any, bool) {
	parts := strings.Split(path, ".")
	node := doc
	for _, p := range parts[:len(parts)-1] {
		next, ok := node[p].(map[string]any)
		if !ok {
			return nil, false
		}
		node = next
	}
	v, ok := node[parts[len(parts)-1]]
	return v, ok
}

// mergeJSON deep-merges patch into base (patch wins).
func mergeJSON(base, patch map[string]any) (map[string]any, error) {
	rawBase, _ := json.Marshal(base)
	rawPatch, _ := json.Marshal(patch)
	out := map[string]any{}
	if err := json.Unmarshal(rawBase, &out); err != nil {
		return nil, err
	}
	var patchDoc map[string]any
	if err := json.Unmarshal(rawPatch, &patchDoc); err != nil {
		return nil, err
	}
	mergeInto(out, patchDoc)
	return out, nil
}

func mergeInto(dst, src map[string]any) {
	for k, v := range src {
		if sub, ok := v.(map[string]any); ok {
			if dstSub, ok := dst[k].(map[string]any); ok {
				mergeInto(dstSub, sub)
				continue
			}
		}
		dst[k] = v
	}
}

// ── sessions ─────────────────────────────────────────────────────────────────

func (s *Server) handleSessions(w http.ResponseWriter, r *http.Request) {
	list, err := s.sessions.List()
	if err != nil {
		fail(w, 500, "%v", err)
		return
	}
	for i := range list {
		list[i].Preview = s.sessions.Preview(list[i].Key)
	}
	writeJSON(w, map[string]any{"sessions": list})
}

func (s *Server) handleSessionReset(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Key string `json:"key"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Key == "" {
		fail(w, 400, "need {\"key\": \"discord:123\"}")
		return
	}
	turns, err := s.sessions.Reset(body.Key)
	if err != nil {
		fail(w, 500, "%v", err)
		return
	}
	s.bus.Publish(bus.Event{Type: bus.SessionReset, SessionKey: body.Key})
	writeJSON(w, map[string]any{"ok": true, "cleared_turns": turns})
}

// ── approvals ────────────────────────────────────────────────────────────────

func (s *Server) handleApprovals(w http.ResponseWriter, r *http.Request) {
	pending := s.apprs.Pending()
	out := make([]map[string]any, 0, len(pending))
	for _, p := range pending {
		out = append(out, map[string]any{
			"id": p.ID, "tool": p.Tool, "summary": p.Summary,
			"detail": p.Detail, "risk": p.Risk,
			"session": p.SessionKey, "created_at": p.CreatedAt.Unix(),
		})
	}
	writeJSON(w, map[string]any{"pending": out})
}

func (s *Server) handleApprovalDecide(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID       string `json:"id"`
		Approved bool   `json:"approved"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.ID == "" {
		fail(w, 400, "need {\"id\": ..., \"approved\": bool}")
		return
	}
	ok := s.apprs.Decide(body.ID, body.Approved, "web")
	writeJSON(w, map[string]any{"ok": ok})
}

func (s *Server) handleApprovalAudit(w http.ResponseWriter, r *http.Request) {
	limit := 100
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 500 {
			limit = n
		}
	}
	entries, err := s.sessions.Audit(limit)
	if err != nil {
		fail(w, 500, "%v", err)
		return
	}
	writeJSON(w, map[string]any{"audit": entries})
}

// ── memory ───────────────────────────────────────────────────────────────────

func (s *Server) handleMemory(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]any{
		"long_term": s.memory.LongTerm(),
		"daily":     s.memory.DailyFiles(),
	})
}

func (s *Server) handleMemoryPut(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Content string `json:"content"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		fail(w, 400, "bad JSON: %v", err)
		return
	}
	if err := s.memory.WriteLongTerm(body.Content); err != nil {
		fail(w, 500, "%v", err)
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) handleDaily(w http.ResponseWriter, r *http.Request) {
	date := r.URL.Query().Get("date")
	if date == "" {
		writeJSON(w, map[string]any{"dates": s.memory.DailyFiles()})
		return
	}
	writeJSON(w, map[string]any{"date": date, "content": s.memory.Daily(date)})
}

// ── tools + integrations ─────────────────────────────────────────────────────

func (s *Server) handleTools(w http.ResponseWriter, r *http.Request) {
	toolsList := s.registry.Schemas()
	if s.integr != nil {
		toolsList = append(toolsList, s.integr.Schemas()...)
	}
	writeJSON(w, map[string]any{"tools": toolsList})
}

func (s *Server) handleIntegrations(w http.ResponseWriter, r *http.Request) {
	if s.integr == nil {
		writeJSON(w, map[string]any{"packs": []any{}})
		return
	}
	packs := []map[string]any{}
	for _, p := range s.integr.Packs() {
		packs = append(packs, map[string]any{
			"name":        p.Manifest.Name,
			"title":       p.Manifest.Title,
			"description": p.Manifest.Description,
			"version":     p.Manifest.Version,
			"enabled":     p.Enabled,
			"error":       p.ErrorText(),
			"fields":      p.Manifest.Fields,
			"tools":       p.ToolCount(),
			"prompt":      p.Manifest.Prompt,
		})
	}
	writeJSON(w, map[string]any{"packs": packs, "settings": s.integr.SettingsSnapshot()})
}

func (s *Server) handleIntegrationsPut(w http.ResponseWriter, r *http.Request) {
	if s.integr == nil {
		fail(w, 400, "integrations not configured")
		return
	}
	var body struct {
		Name     string            `json:"name"`
		Enabled  *bool             `json:"enabled,omitempty"`
		Settings map[string]string `json:"settings,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Name == "" {
		fail(w, 400, "need {\"name\": ..., \"enabled\"?: bool, \"settings\"?: {KEY: value}}")
		return
	}
	pack, ok := s.integr.Get(body.Name)
	if !ok {
		fail(w, 404, "no integration named %q", body.Name)
		return
	}
	if body.Enabled != nil {
		pack.Enabled = *body.Enabled
		if *body.Enabled {
			s.cfg.Integrations.Enabled = appendUnique(s.cfg.Integrations.Enabled, body.Name)
		} else {
			s.cfg.Integrations.Enabled = removeValue(s.cfg.Integrations.Enabled, body.Name)
		}
	}
	if body.Settings != nil {
		for k, v := range body.Settings {
			s.integr.SetSetting(body.Name, k, v)
		}
		if s.cfg.Integrations.Settings == nil {
			s.cfg.Integrations.Settings = map[string]map[string]string{}
		}
		if s.cfg.Integrations.Settings[body.Name] == nil {
			s.cfg.Integrations.Settings[body.Name] = map[string]string{}
		}
		for k, v := range body.Settings {
			s.cfg.Integrations.Settings[body.Name][k] = v
		}
	}
	if err := s.cfg.Save(paths.ConfigFile()); err != nil {
		fail(w, 500, "save config: %v", err)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "note": "restart the daemon to apply integration changes"})
}

func appendUnique(list []string, v string) []string {
	for _, e := range list {
		if e == v {
			return list
		}
	}
	return append(list, v)
}

func removeValue(list []string, v string) []string {
	out := list[:0]
	for _, e := range list {
		if e != v {
			out = append(out, e)
		}
	}
	return out
}

// ── chat ─────────────────────────────────────────────────────────────────────

// handleChat runs one turn on a web chat session. The reply and deltas are
// streamed to the page over SSE (session-filtered).
func (s *Server) handleChat(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Text    string `json:"text"`
		Session string `json:"session"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		fail(w, 400, "bad JSON: %v", err)
		return
	}
	body.Text = strings.TrimSpace(body.Text)
	if body.Text == "" {
		fail(w, 400, "text is required")
		return
	}
	if body.Session == "" {
		body.Session = "main"
	}
	if !validWebSession(body.Session) {
		fail(w, 400, "session name may contain letters, numbers, - and _ only")
		return
	}
	ch := &webChannel{key: platform.MakeKey("web", body.Session), label: "web:" + body.Session, srv: s}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		defer cancel()
		_, _ = s.agent.RunTurn(ctx, engine.TurnRequest{
			Channel: ch,
			Msg: platform.Incoming{
				ID:     fmt.Sprintf("web-%d", time.Now().UnixNano()),
				Author: "you", AuthorID: "web-local",
				Content: body.Text, At: time.Now(),
			},
		})
	}()
	writeJSON(w, map[string]any{"ok": true, "session": ch.key})
}

func validWebSession(name string) bool {
	if name == "" || len(name) > 64 {
		return false
	}
	for _, c := range name {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_':
		default:
			return false
		}
	}
	return true
}

// handleShutdown stops the daemon cleanly (the panel's Stop button and
// `systemc stop`). The response is sent first; the exit happens a moment
// later so systemd's Restart=on-failure treats it as a clean stop.
func (s *Server) handleShutdown(w http.ResponseWriter, r *http.Request) {
	s.shutdownMu.Lock()
	cancel := s.shutdown
	s.shutdownMu.Unlock()
	if cancel == nil {
		fail(w, 409, "shutdown is not wired up (daemon not fully started?)")
		return
	}
	s.bus.Publish(bus.Event{Type: bus.Log, Data: map[string]any{
		"line": "shutdown requested from the panel"}})
	writeJSON(w, map[string]any{"ok": true, "note": "daemon stopping"})
	time.AfterFunc(300*time.Millisecond, cancel)
}
