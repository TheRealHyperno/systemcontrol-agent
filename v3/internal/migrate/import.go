// Package migrate imports a v2 (Python) SystemC install:
//
//	.env                → config.toml (typed values, secrets kept verbatim)
//	.profiles/*.json    → profiles/<id>.toml
//	.memory/            → <profile>/memory/ (copied as-is, still markdown)
//	.history/*.json     → state.db sessions (converted into the new store)
//	integrations/*.py   → NOT portable: listed for manual action
package migrate

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/TheRealHyperno/systemc/internal/config"
	"github.com/TheRealHyperno/systemc/internal/paths"
)

// Report summarises what happened.
type Report struct {
	ConfigWritten   string   `json:"config_written"`
	Profiles        []string `json:"profiles"`
	MemoryCopied    bool     `json:"memory_copied"`
	Sessions        int      `json:"sessions_imported"`
	Messages        int      `json:"messages_imported"`
	WorkspaceCopied bool     `json:"workspace_copied"`
	Manual          []string `json:"manual"`
	Notes           []string `json:"notes"`
}

// envMap parses a .env file into a map (unquoting values like v2 did).
func envMap(path string) (map[string]string, error) {
	out := map[string]string{}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return out, nil
		}
		return nil, err
	}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || !strings.Contains(line, "=") {
			continue
		}
		k, v, _ := strings.Cut(line, "=")
		v = strings.TrimSpace(v)
		if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
			v = v[1 : len(v)-1]
		}
		out[strings.TrimSpace(k)] = v
	}
	return out, nil
}

// applyEnv maps v2 .env keys onto the v3 config. Human notes land in the
// report, not the config.
func applyEnv(c *config.Config, env map[string]string, report *Report) {
	get := func(k string) string { return strings.TrimSpace(env[k]) }
	note := func(format string, args ...any) {
		if report != nil {
			report.Notes = append(report.Notes, fmt.Sprintf(format, args...))
		}
	}
	setBool := func(target *bool, key string) {
		switch strings.ToLower(get(key)) {
		case "1", "true", "yes", "on":
			*target = true
		case "0", "false", "no", "off":
			*target = false
		}
	}

	// Identity
	if v := get("AGENT_NAME"); v != "" {
		c.Identity.Name = v
	}
	c.Identity.Gender = get("AGENT_GENDER")
	c.Identity.Pronouns = get("AGENT_PRONOUNS")
	c.Identity.PromptTemplate = get("AGENT_SYSTEM_PROMPT")
	setBool(&c.Identity.CasualTone, "AGENT_CASUAL_TONE")

	// Agent
	c.Agent.Model = get("AGENT_MODEL")
	if v := get("AGENT_MAX_TURNS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			c.Agent.MaxTurns = n
		}
	}
	if v := get("AGENT_WORKDIR"); v != "" {
		note("AGENT_WORKDIR=%s — the workspace now lives in the v3 data dir; copy files over if you need them", v)
	}
	setBool(&c.Agent.ShowCommandsUsed, "SHOW_COMMANDS_USED")
	setBool(&c.Agent.ShowToolsUsed, "SHOW_TOOLS_USED")

	// Provider
	switch strings.ToLower(get("AGENT_PROVIDER")) {
	case "anthropic":
		c.Providers.Provider = "anthropic"
		c.Providers.Anthropic.Enabled = true
		c.Providers.Anthropic.APIKey = get("ANTHROPIC_API_KEY")
		if v := get("AGENT_MODEL"); v != "" {
			c.Providers.Anthropic.Model = v
		}
	case "nim", "nvidia", "nvidia_nim":
		c.Providers.Provider = "nim"
		c.Providers.NIM.Enabled = true
		c.Providers.NIM.APIKeys = splitKeys(get("NVIDIA_NIM_API_KEY"), get("NVIDIA_API_KEY"), get("NVIDIA_NIM_API_KEYS"))
		c.Providers.NIM.Host = orDefault(get("NVIDIA_NIM_HOST"), c.Providers.NIM.Host)
		if v := get("AGENT_MODEL"); v != "" {
			c.Providers.NIM.Model = v
		}
	default:
		// ollama (local or cloud)
		c.Providers.Provider = "ollama"
		keys := splitKeys(get("OLLAMA_API_KEY"), get("OLLAMA_API_KEYS"))
		if len(keys) > 0 {
			c.Providers.Ollama.APIKeys = keys
			c.Providers.Ollama.Mode = "cloud"
		} else {
			c.Providers.Ollama.Mode = "local"
		}
		if v := get("OLLAMA_HOST"); v != "" {
			c.Providers.Ollama.Host = v
		}
		if v := get("AGENT_MODEL"); v != "" {
			c.Providers.Ollama.Model = v
		}
	}

	// Approvals + tools
	switch strings.ToLower(get("APPROVAL_MODE")) {
	case "approve_all", "approveall", "approve":
		c.Approvals.Mode = "approve_all"
	case "deny_all", "denyall", "deny":
		c.Approvals.Mode = "deny_all"
	}
	if v := get("APPROVAL_COMMANDS"); v != "" {
		c.Tools.ApprovalCommands = splitList(v)
	}
	setBool(&c.Tools.ShellElevated, "AGENT_ALLOW_ELEVATED")

	// Frontends
	if v := get("DISCORD_BOT_TOKEN"); v != "" {
		c.Discord.Enabled = true
		c.Discord.Token = v
		c.Discord.AllowedChannelIDs = splitList(get("ALLOWED_CHANNEL_IDS"))
	}
	if v := get("STOAT_BOT_TOKEN"); v != "" {
		c.Stoat.Enabled = true
		c.Stoat.Token = v
		c.Stoat.AllowedChannelIDs = splitList(get("STOAT_ALLOWED_CHANNEL_IDS"))
	}

	// Integrations (v2 python files are not portable).
	if v := get("INTEGRATIONS"); v != "" {
		c.Integrations.Enabled = []string{}
		for _, name := range splitList(v) {
			note("v2 integration %q is a Python drop-in — rewrite it as an MCP pack (any language) or find an equivalent MCP server", name)
		}
	}

	// Rate limit (new in v3; defaults mirror the example: 39/min, 10 min cooldown).
	c.Providers.RateLimit.Enabled = true
}

func orDefault(v, def string) string {
	if strings.TrimSpace(v) == "" {
		return def
	}
	return strings.TrimSpace(v)
}

func splitKeys(parts ...string) []string {
	var out []string
	for _, p := range parts {
		for _, k := range splitList(p) {
			if k != "" {
				out = append(out, k)
			}
		}
	}
	return out
}

func splitList(v string) []string {
	v = strings.ReplaceAll(v, ";", ",")
	var out []string
	for _, s := range strings.Split(v, ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// FromOldInstall imports a v2 install directory into the v3 layout.
func FromOldInstall(oldDir string) (*Report, error) {
	report := &Report{}
	env, err := envMap(filepath.Join(oldDir, ".env"))
	if err != nil {
		return nil, err
	}

	// Main config.
	c := config.Default()
	applyEnv(c, env, report)
	c.Web.Token = c.EnsureToken() // new token; the panel URL changes anyway
	if err := paths.Ensure("default"); err != nil {
		return nil, err
	}
	if err := c.Save(paths.ConfigFile()); err != nil {
		return nil, err
	}
	report.ConfigWritten = paths.ConfigFile()

	// Profiles: v2 profiles/*.json → profiles/<id>.toml (best-effort).
	profDir := filepath.Join(oldDir, ".profiles")
	if entries, err := os.ReadDir(profDir); err == nil {
		for _, e := range entries {
			if !strings.HasSuffix(e.Name(), ".json") || e.Name() == "profiles.json" {
				continue
			}
			id := strings.TrimSuffix(e.Name(), ".json")
			if err := importProfile(oldDir, profDir, id, report); err != nil {
				report.Notes = append(report.Notes, fmt.Sprintf("profile %s: %v", id, err))
			}
		}
	}

	// Memory: copy the markdown tree verbatim (same philosophy in v3).
	memSrc := filepath.Join(oldDir, ".memory")
	memDst := paths.MemoryDir("default")
	if err := copyTree(memSrc, memDst, report); err != nil {
		report.Notes = append(report.Notes, "memory copy: "+err.Error())
	} else {
		report.MemoryCopied = true
	}

	// History: v2 .history/*.json → SQLite.
	if err := importHistory(oldDir, paths.StateDB("default"), report); err != nil {
		report.Notes = append(report.Notes, "history import: "+err.Error())
	}

	// Workspace: copy (not move) so the old install keeps working.
	wsSrc := filepath.Join(oldDir, "workspace")
	wsDst := paths.Workspace("default")
	if entries, err := os.ReadDir(wsSrc); err == nil && len(entries) > 0 {
		if err := copyTree(wsSrc, wsDst, report); err != nil {
			report.Notes = append(report.Notes, "workspace copy: "+err.Error())
		} else {
			report.WorkspaceCopied = true
		}
	}

	// Old data that has no place in v3.
	if _, err := os.Stat(filepath.Join(oldDir, ".approvals")); err == nil {
		report.Notes = append(report.Notes, ".approvals/ (pending requests) intentionally not migrated")
	}
	return report, nil
}

// importProfile converts one v2 profile JSON to a v3 profile TOML.
func importProfile(oldDir, profDir, id string, report *Report) error {
	raw, err := os.ReadFile(filepath.Join(profDir, id+".json"))
	if err != nil {
		return err
	}
	var prof map[string]any
	if err := json.Unmarshal(raw, &prof); err != nil {
		return fmt.Errorf("bad profile json: %w", err)
	}
	// v2 profile fields were a subset of the env keys; reuse the mapping.
	env := map[string]string{}
	for k, v := range prof {
		if s, ok := v.(string); ok {
			env[strings.ToUpper(k)] = s
		}
	}
	// v2 stored tokens under friendlier keys.
	env["DISCORD_BOT_TOKEN"] = str(prof, "discord_token")
	env["STOAT_BOT_TOKEN"] = str(prof, "stoat_token")
	env["AGENT_NAME"] = str(prof, "agent_name")
	env["AGENT_MODEL"] = str(prof, "agent_model")

	c := config.Default()
	applyEnv(c, env, report)
	if err := os.MkdirAll(paths.ProfilesDir(), 0o755); err != nil {
		return err
	}
	if err := c.Save(paths.ProfileFile(id)); err != nil {
		return err
	}
	report.Profiles = append(report.Profiles, id)
	return nil
}

func str(m map[string]any, key string) string {
	if v, ok := m[key].(string); ok {
		return v
	}
	return ""
}

// importHistory converts .history/<id>.json files into the session store.
func importHistory(oldDir, dbPath string, report *Report) error {
	histDir := filepath.Join(oldDir, ".history")
	entries, err := os.ReadDir(histDir)
	if err != nil {
		return nil // no history: fine
	}
	store, err := openRaw(dbPath)
	if err != nil {
		return err
	}
	defer store.Close()
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		stem := strings.TrimSuffix(e.Name(), ".json")
		key := keyFromStem(stem)
		if key == "" {
			report.Notes = append(report.Notes, "skipped unrecognised history file "+e.Name())
			continue
		}
		raw, err := os.ReadFile(filepath.Join(histDir, e.Name()))
		if err != nil {
			continue
		}
		var msgs []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		}
		if err := json.Unmarshal(raw, &msgs); err != nil {
			report.Notes = append(report.Notes, "skipped corrupt history file "+e.Name())
			continue
		}
		platform, id, _ := strings.Cut(key, ":")
		turns := 0
		for i, m := range msgs {
			role := strings.ToLower(m.Role)
			if role != "user" && role != "assistant" {
				continue // v2 tool rows are dropped; the conversation is what matters
			}
			if role == "user" {
				turns++
			}
			if _, err := store.Exec(`INSERT INTO sessions(key, label, platform, channel_id, turns, updated_at)
				VALUES (?, '', ?, ?, 0, ?) ON CONFLICT(key) DO NOTHING`,
				key, platform, id, time.Now().Unix()); err != nil {
				return err
			}
			var maxSeq int
			_ = store.QueryRow(`SELECT COALESCE(MAX(seq), -1) FROM messages WHERE session_key = ?`, key).Scan(&maxSeq)
			if _, err := store.Exec(`INSERT INTO messages(session_key, seq, role, content, created_at)
				VALUES (?, ?, ?, ?, ?)`, key, maxSeq+1, role, m.Content, time.Now().Add(time.Duration(i)*time.Millisecond).Unix()); err != nil {
				return err
			}
			report.Messages++
		}
		if _, err := store.Exec(`UPDATE sessions SET turns = ? WHERE key = ?`, turns, key); err != nil {
			return err
		}
		report.Sessions++
	}
	return nil
}

// keyFromStem maps a v2 .history filename back to a session key.
// v2 layout: "<channelid>.json" = discord, "stoat_<id>.json" = stoat.
func keyFromStem(stem string) string {
	if rest, found := strings.CutPrefix(stem, "stoat_"); found {
		if isSimpleID(rest) {
			return "stoat:" + rest
		}
		return ""
	}
	if isSimpleID(stem) {
		return "discord:" + stem
	}
	return ""
}

func isSimpleID(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, c := range s {
		switch {
		case c >= '0' && c <= '9', c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c == '-', c == '_':
		default:
			return false
		}
	}
	return true
}

// openRaw opens the SQLite DB and creates the schema (same DDL as the
// session package; kept local to avoid an import cycle at this layer).
func openRaw(dbPath string) (*sql.DB, error) {
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", "file:"+dbPath+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}
	_, err = db.Exec(`
CREATE TABLE IF NOT EXISTS sessions (
	key TEXT PRIMARY KEY, label TEXT NOT NULL DEFAULT '', platform TEXT NOT NULL DEFAULT '',
	channel_id TEXT NOT NULL DEFAULT '', turns INTEGER NOT NULL DEFAULT 0, updated_at REAL NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS messages (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	session_key TEXT NOT NULL REFERENCES sessions(key) ON DELETE CASCADE,
	seq INTEGER NOT NULL, role TEXT NOT NULL, content TEXT NOT NULL DEFAULT '',
	tool_calls TEXT NOT NULL DEFAULT '', tool_call_id TEXT NOT NULL DEFAULT '',
	name TEXT NOT NULL DEFAULT '', created_at REAL NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_messages_session ON messages(session_key, seq);
`)
	if err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// copyTree recursively copies src → dst.
func copyTree(src, dst string, report *Report) error {
	info, err := os.Stat(src)
	if err != nil {
		return nil // nothing to copy
	}
	if !info.IsDir() {
		return os.MkdirAll(filepath.Dir(dst), 0o755)
	}
	return filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		return copyFile(path, target)
	})
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer out.Close()
	_, err = io.Copy(out, in)
	return err
}
