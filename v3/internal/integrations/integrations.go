// Package integrations loads external tool packs.
//
// An integration is a folder under an integrations directory:
//
//	integrations/<name>/integration.json   manifest (name, command, tools, settings)
//
// The manifest's `command` is executed and spoken to over stdio using the
// Model Context Protocol's JSON-RPC messages (initialize → tools/list →
// tools/call). That means integrations can be written in any language and
// off-the-shelf MCP servers drop straight in.
//
// Settings: the manifest declares typed fields; their values live in
// config.toml ([integrations.settings.<pack>]) and are injected into the
// process environment, so an integration never parses config itself.
package integrations

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/TheRealHyperno/systemc/internal/llm"
	"github.com/TheRealHyperno/systemc/internal/version"
)

// Manifest is the integration.json schema.
type Manifest struct {
	Name        string            `json:"name"`
	Title       string            `json:"title"`
	Description string            `json:"description"`
	Version     string            `json:"version"`
	Command     []string          `json:"command"` // executable + args, run in the pack dir
	Env         map[string]string `json:"env"`     // fixed environment for the process
	Fields      []Field           `json:"fields"`  // typed settings, injected as env
	Prompt      string            `json:"prompt"`  // extra system-prompt text for the agent
}

// Field is one typed setting (kept from v2's settings system, which was good).
type Field struct {
	Key         string   `json:"key"` // UPPER_SNAKE, must start with the pack's env prefix
	Label       string   `json:"label"`
	Type        string   `json:"type"` // text | secret | number | bool | choice | list
	Default     any      `json:"default"`
	Choices     []string `json:"choices,omitempty"`
	Description string   `json:"description"`
	Required    bool     `json:"required,omitempty"`
}

var fieldKeyRe = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

// Pack is a discovered integration and (when enabled) its running process.
type Pack struct {
	Manifest Manifest `json:"manifest"`
	Dir      string   `json:"dir"`
	Enabled  bool     `json:"enabled"`

	mu    sync.Mutex
	proc  *mcpProcess
	tools []llm.ToolSchema
	err   string
}

// Manager owns every pack.
type Manager struct {
	dirs     []string
	enabled  []string
	settings map[string]map[string]string

	mu    sync.Mutex
	packs map[string]*Pack
}

// Load discovers manifests in dirs. Names in `enabled` are marked on; their
// settings come from the config.
func Load(dirs []string, enabled []string, settings map[string]map[string]string) (*Manager, error) {
	m := &Manager{
		dirs:     dirs,
		enabled:  append([]string(nil), enabled...),
		settings: map[string]map[string]string{},
		packs:    map[string]*Pack{},
	}
	for pack, fields := range settings {
		m.settings[pack] = map[string]string{}
		for k, v := range fields {
			m.settings[pack][k] = v
		}
	}
	seen := map[string]bool{}
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			name := e.Name()
			if seen[name] {
				continue // earlier dirs win
			}
			manifestPath := filepath.Join(dir, name, "integration.json")
			raw, err := os.ReadFile(manifestPath)
			if err != nil {
				continue
			}
			var manifest Manifest
			if err := json.Unmarshal(raw, &manifest); err != nil {
				m.packs[name] = &Pack{Dir: filepath.Join(dir, name),
					err: fmt.Sprintf("bad manifest: %v", err)}
				seen[name] = true
				continue
			}
			if manifest.Name == "" {
				manifest.Name = name
			}
			seen[name] = true
			pack := &Pack{Manifest: manifest, Dir: filepath.Join(dir, name)}
			for _, e := range m.enabled {
				if e == pack.Manifest.Name {
					pack.Enabled = true
				}
			}
			m.packs[pack.Manifest.Name] = pack
		}
	}
	return m, nil
}

// Packs lists all discovered packs (for UIs).
func (m *Manager) Packs() []*Pack {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*Pack, 0, len(m.packs))
	for _, p := range m.packs {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Manifest.Name < out[j].Manifest.Name })
	return out
}

// Get returns one pack by name.
func (m *Manager) Get(name string) (*Pack, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.packs[name]
	return p, ok
}

// Start connects every enabled pack and lists their tools. A failing pack
// is reported, never fatal.
func (m *Manager) Start(ctx context.Context) []string {
	var reports []string
	for _, pack := range m.Packs() {
		if !pack.Enabled {
			continue
		}
		if pack.err != "" {
			reports = append(reports, fmt.Sprintf("[integrations] %s: %s", pack.Manifest.Name, pack.err))
			continue
		}
		if err := pack.ensureStarted(ctx, m.envFor(pack)); err != nil {
			reports = append(reports, fmt.Sprintf("[integrations] %s failed to start: %v", pack.Manifest.Name, err))
		} else {
			reports = append(reports, fmt.Sprintf("[integrations] enabled: %s (%d tools)",
				pack.Manifest.Name, len(pack.tools)))
		}
	}
	return reports
}

// Stop shuts every pack process down.
func (m *Manager) Stop() {
	for _, pack := range m.Packs() {
		pack.stop()
	}
}

// envFor builds the process environment: fixed manifest env + declared
// fields resolved from settings (or their defaults).
func (m *Manager) envFor(pack *Pack) []string {
	env := os.Environ()
	for k, v := range pack.Manifest.Env {
		env = append(env, k+"="+v)
	}
	values := m.settings[pack.Manifest.Name]
	prefix := envPrefix(pack.Manifest.Name)
	for _, field := range pack.Manifest.Fields {
		if !strings.HasPrefix(field.Key, prefix) {
			continue // misdeclared keys are ignored, like v2
		}
		value, ok := values[field.Key]
		if !ok {
			switch d := field.Default.(type) {
			case string:
				value = d
			case bool:
				if d {
					value = "true"
				} else {
					value = "false"
				}
			case float64:
				value = trimFloat(d)
			case nil:
				value = ""
			default:
				value = fmt.Sprintf("%v", d)
			}
		}
		env = append(env, field.Key+"="+value)
	}
	return env
}

func trimFloat(f float64) string {
	if f == float64(int64(f)) {
		return fmt.Sprintf("%d", int64(f))
	}
	return fmt.Sprintf("%g", f)
}

func envPrefix(name string) string {
	return regexp.MustCompile(`[^A-Z0-9]+`).ReplaceAllString(strings.ToUpper(name), "_") + "_"
}

// ── tool provider surface (what the engine consumes) ────────────────────────

// Schemas returns the combined tool schemas of every running pack.
func (m *Manager) Schemas() []llm.ToolSchema {
	out := []llm.ToolSchema{}
	for _, pack := range m.Packs() {
		pack.mu.Lock()
		out = append(out, pack.tools...)
		pack.mu.Unlock()
	}
	return out
}

// Owns reports whether an integration provides this tool.
func (m *Manager) Owns(name string) bool {
	for _, pack := range m.Packs() {
		pack.mu.Lock()
		defer pack.mu.Unlock()
		for _, t := range pack.tools {
			if t.Name == name {
				return true
			}
		}
	}
	return false
}

// Prompt returns every enabled pack's prompt text.
func (m *Manager) Prompt() string {
	var parts []string
	for _, pack := range m.Packs() {
		if pack.Enabled && strings.TrimSpace(pack.Manifest.Prompt) != "" {
			title := pack.Manifest.Title
			if title == "" {
				title = pack.Manifest.Name
			}
			parts = append(parts, "## Integration: "+title+"\n"+pack.Manifest.Prompt)
		}
	}
	return strings.Join(parts, "\n\n")
}

// Call invokes an integration tool. The pack process is restarted on demand
// if it exited.
func (m *Manager) Call(ctx context.Context, name string, args map[string]any) (any, error) {
	for _, pack := range m.Packs() {
		pack.mu.Lock()
		owned := false
		for _, t := range pack.tools {
			if t.Name == name {
				owned = true
			}
		}
		pack.mu.Unlock()
		if !owned {
			continue
		}
		if err := pack.ensureStarted(ctx, m.envFor(pack)); err != nil {
			return nil, fmt.Errorf("integration %s: %w", pack.Manifest.Name, err)
		}
		return pack.proc.call(ctx, name, args)
	}
	return nil, fmt.Errorf("no integration provides tool %q", name)
}

// ── pack process lifecycle ──────────────────────────────────────────────────

func (p *Pack) ensureStarted(ctx context.Context, env []string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.proc != nil && p.proc.alive() {
		return nil
	}
	if p.proc != nil {
		p.proc.kill()
		p.proc = nil
	}
	if len(p.Manifest.Command) == 0 {
		return fmt.Errorf("manifest has no command")
	}
	proc, err := startMCP(ctx, p.Dir, p.Manifest.Command, env)
	if err != nil {
		p.err = err.Error()
		return err
	}
	p.proc = proc
	tools, err := proc.listTools(ctx)
	if err != nil {
		proc.kill()
		p.proc = nil
		p.err = err.Error()
		return err
	}
	p.tools = tools
	p.err = ""
	return nil
}

func (p *Pack) stop() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.proc != nil {
		p.proc.kill()
		p.proc = nil
	}
}

// ErrorText reports the last startup/manifest error (for UIs).
func (p *Pack) ErrorText() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.err
}

// ToolCount reports how many tools the pack currently serves.
func (p *Pack) ToolCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.tools)
}

// ── MCP stdio client (JSON-RPC 2.0, newline-delimited) ──────────────────────

type mcpProcess struct {
	cmd     *exec.Cmd
	stdin   chan []byte
	mu      sync.Mutex
	nextID  int
	pending map[int]chan mcpResponse
	dead    chan struct{}
}

type mcpResponse struct {
	ID     int             `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func startMCP(ctx context.Context, dir string, command []string, env []string) (*mcpProcess, error) {
	cmd := exec.Command(command[0], command[1:]...)
	cmd.Dir = dir
	cmd.Env = env
	stdinPipe, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}

	p := &mcpProcess{
		cmd:     cmd,
		stdin:   make(chan []byte, 8),
		pending: map[int]chan mcpResponse{},
		dead:    make(chan struct{}),
	}

	go func() {
		dec := json.NewDecoder(stdoutPipe)
		for {
			var resp mcpResponse
			if err := dec.Decode(&resp); err != nil {
				close(p.dead)
				return
			}
			p.mu.Lock()
			ch, ok := p.pending[resp.ID]
			if ok {
				delete(p.pending, resp.ID)
			}
			p.mu.Unlock()
			if ok {
				ch <- resp
			}
		}
	}()

	go func() {
		enc := json.NewEncoder(stdinPipe)
		for {
			select {
			case raw := <-p.stdin:
				if err := enc.Encode(json.RawMessage(raw)); err != nil {
					close(p.dead)
					return
				}
			case <-p.dead:
				return
			}
		}
	}()

	// MCP handshake.
	if _, err := p.request(ctx, "initialize", map[string]any{
		"protocolVersion": "2024-11-05",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "systemc", "version": version.Version},
	}); err != nil {
		p.kill()
		return nil, fmt.Errorf("initialize failed: %w", err)
	}
	p.notify("notifications/initialized")
	return p, nil
}

func (p *mcpProcess) alive() bool {
	select {
	case <-p.dead:
		return false
	default:
		return p.cmd.ProcessState == nil
	}
}

func (p *mcpProcess) kill() {
	if p.cmd.Process != nil {
		_ = p.cmd.Process.Kill()
	}
}

func (p *mcpProcess) send(payload map[string]any) {
	raw, _ := json.Marshal(payload)
	p.stdin <- raw
}

func (p *mcpProcess) notify(method string) {
	p.send(map[string]any{"jsonrpc": "2.0", "method": method})
}

func (p *mcpProcess) request(ctx context.Context, method string, params any) (json.RawMessage, error) {
	p.mu.Lock()
	p.nextID++
	id := p.nextID
	ch := make(chan mcpResponse, 1)
	p.pending[id] = ch
	p.mu.Unlock()

	p.send(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})

	select {
	case <-ctx.Done():
		p.mu.Lock()
		delete(p.pending, id)
		p.mu.Unlock()
		return nil, ctx.Err()
	case <-p.dead:
		return nil, fmt.Errorf("integration process exited")
	case resp := <-ch:
		if resp.Error != nil {
			return nil, fmt.Errorf("rpc error %d: %s", resp.Error.Code, resp.Error.Message)
		}
		return resp.Result, nil
	}
}

func (p *mcpProcess) listTools(ctx context.Context) ([]llm.ToolSchema, error) {
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	raw, err := p.request(cctx, "tools/list", map[string]any{})
	if err != nil {
		return nil, err
	}
	var out struct {
		Tools []struct {
			Name        string          `json:"name"`
			Description string          `json:"description"`
			InputSchema json.RawMessage `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	tools := make([]llm.ToolSchema, 0, len(out.Tools))
	for _, t := range out.Tools {
		var params map[string]any
		if len(t.InputSchema) > 0 {
			_ = json.Unmarshal(t.InputSchema, &params)
		}
		if params == nil {
			params = map[string]any{"type": "object", "properties": map[string]any{}}
		}
		tools = append(tools, llm.ToolSchema{
			Name:        t.Name,
			Description: t.Description,
			Parameters:  params,
		})
	}
	return tools, nil
}

func (p *mcpProcess) call(ctx context.Context, name string, args map[string]any) (any, error) {
	if args == nil {
		args = map[string]any{}
	}
	raw, err := p.request(ctx, "tools/call", map[string]any{"name": name, "arguments": args})
	if err != nil {
		return nil, err
	}
	var out struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return map[string]any{"result": string(raw)}, nil
	}
	texts := make([]string, 0, len(out.Content))
	for _, c := range out.Content {
		texts = append(texts, c.Text)
	}
	joined := strings.Join(texts, "\n")
	if out.IsError {
		return map[string]any{"error": joined}, nil
	}
	// Structured JSON results pass through; plain text is wrapped.
	var structured any
	if json.Unmarshal([]byte(joined), &structured) == nil {
		return structured, nil
	}
	return map[string]any{"result": joined}, nil
}

// ValidateManifest checks a manifest's declared fields (for UIs).
func (m *Manager) ValidateManifest(p *Pack) []string {
	var problems []string
	prefix := envPrefix(p.Manifest.Name)
	seen := map[string]bool{}
	for _, f := range p.Manifest.Fields {
		if !fieldKeyRe.MatchString(f.Key) {
			problems = append(problems, fmt.Sprintf("field %q: key must be UPPER_SNAKE_CASE", f.Key))
			continue
		}
		if !strings.HasPrefix(f.Key, prefix) {
			problems = append(problems, fmt.Sprintf("field %q: key must start with %s", f.Key, prefix))
		}
		if seen[f.Key] {
			problems = append(problems, fmt.Sprintf("field %q: declared twice", f.Key))
		}
		seen[f.Key] = true
		switch f.Type {
		case "text", "secret", "number", "bool", "choice", "list", "multiline":
		case "":
			// defaults to text
		default:
			problems = append(problems, fmt.Sprintf("field %q: unknown type %q", f.Key, f.Type))
		}
		if f.Type == "choice" && len(f.Choices) == 0 {
			problems = append(problems, fmt.Sprintf("field %q: choice needs a choices list", f.Key))
		}
	}
	return problems
}

// SetSetting updates one setting in the in-memory config mirror; the caller
// persists config.toml.
func (m *Manager) SetSetting(pack, key, value string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.settings[pack] == nil {
		m.settings[pack] = map[string]string{}
	}
	m.settings[pack][key] = value
}

// SettingsSnapshot exposes current settings (for UIs).
func (m *Manager) SettingsSnapshot() map[string]map[string]string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]map[string]string{}
	for pack, fields := range m.settings {
		out[pack] = map[string]string{}
		for k, v := range fields {
			out[pack][k] = v
		}
	}
	return out
}
