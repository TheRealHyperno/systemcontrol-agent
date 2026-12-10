// Package config is the single source of truth for every SystemC setting.
//
// Every knob is an explicit, typed field with a default assigned in
// Default(). No env-var side channels: a string field may reference
// environment variables as ${NAME} (useful for secrets), evaluated once at
// load time. Config lives in config.toml; profiles are full config files in
// profiles/<id>.toml.
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/TheRealHyperno/systemc/internal/paths"
	toml "github.com/pelletier/go-toml/v2"
)

// Config is the whole application configuration. Field names here are the
// TOML keys (via the struct tags).
type Config struct {
	Identity     Identity     `toml:"identity" json:"identity"`
	Agent        Agent        `toml:"agent" json:"agent"`
	Providers    Providers    `toml:"providers" json:"providers"`
	Tools        Tools        `toml:"tools" json:"tools"`
	Approvals    Approvals    `toml:"approvals" json:"approvals"`
	Memory       Memory       `toml:"memory" json:"memory"`
	Sessions     Sessions     `toml:"sessions" json:"sessions"`
	Subagents    Subagents    `toml:"subagents" json:"subagents"`
	Discord      Discord      `toml:"discord" json:"discord"`
	Stoat        Stoat        `toml:"stoat" json:"stoat"`
	Web          Web          `toml:"web" json:"web"`
	Integrations Integrations `toml:"integrations" json:"integrations"`
	Updater      Updater      `toml:"updater" json:"updater"`
}

// Identity is the agent's persona: the variables the prompt template uses.
type Identity struct {
	Name           string `toml:"name" json:"name"`                       // {NAME} in the prompt template
	Gender         string `toml:"gender" json:"gender"`                   // {GENDER}
	Pronouns       string `toml:"pronouns" json:"pronouns"`               // {PRONOUNS}
	PromptTemplate string `toml:"prompt_template" json:"prompt_template"` // empty = built-in default
	CasualTone     bool   `toml:"casual_tone" json:"casual_tone"`         // append the casual-tone line
}

// Agent covers the engine's behaviour.
type Agent struct {
	Model            string `toml:"model" json:"model"`                   // empty = provider default
	MaxTurns         int    `toml:"max_turns" json:"max_turns"`           // tool-call rounds per message
	RunAsUser        string `toml:"run_as_user" json:"run_as_user"`       // drop privileges for shells (root only)
	AllowElevated    *bool  `toml:"allow_elevated" json:"allow_elevated"` // nil = auto (on unless RunAsUser set)
	ShowCommandsUsed bool   `toml:"show_commands_used" json:"show_commands_used"`
	ShowToolsUsed    bool   `toml:"show_tools_used" json:"show_tools_used"`
}

// RateLimit is the process-local request budget for model calls. It stops
// bursts (especially parallel subagents) before the provider's own limits
// do: after RequestsPerMinute calls in one minute, model calls pause for
// CooldownSeconds. Short pauses are waited out; long ones fail the turn
// with a clear "cooling down until HH:MM" message.
type RateLimit struct {
	Enabled           bool `toml:"enabled" json:"enabled"`
	RequestsPerMinute int  `toml:"requests_per_minute" json:"requests_per_minute"` // 0 = unlimited
	CooldownSeconds   int  `toml:"cooldown_seconds" json:"cooldown_seconds"`       // pause length when the budget is hit
	MaxWaitSeconds    int  `toml:"max_wait_seconds" json:"max_wait_seconds"`       // wait out cooldowns up to this long
}

// Providers selects and configures the model backends. Exactly one provider
// is active: the first with enabled=true, in order anthropic, nim, openai,
// ollama (ollama is the default when nothing is enabled).
type Providers struct {
	Provider  string         `toml:"provider" json:"provider"` // "", "ollama", "nim", "anthropic", "openai"`
	RateLimit RateLimit      `toml:"rate_limit" json:"rate_limit"`
	Ollama    OllamaProvider `toml:"ollama" json:"ollama"`
	NIM       NIMProvider    `toml:"nim" json:"nim"`
	Anthropic AnthropicProv  `toml:"anthropic" json:"anthropic"`
	OpenAI    OpenAIProvider `toml:"openai" json:"openai"`
}

// OllamaProvider talks to a local Ollama server or Ollama Cloud.
type OllamaProvider struct {
	Mode    string   `toml:"mode" json:"mode"`         // auto | local | cloud
	Host    string   `toml:"host" json:"host"`         // empty = standard local / cloud host
	APIKeys []string `toml:"api_keys" json:"api_keys"` // cloud keys in priority order
	Model   string   `toml:"model" json:"model"`       // used when Agent.Model is empty
}

// NIMProvider is the NVIDIA NIM OpenAI-compatible API.
type NIMProvider struct {
	Enabled bool     `toml:"enabled" json:"enabled"`
	Host    string   `toml:"host" json:"host"`
	APIKeys []string `toml:"api_keys" json:"api_keys"`
	Model   string   `toml:"model" json:"model"`
	MaxToks int      `toml:"max_tokens" json:"max_tokens"`
}

// AnthropicProv is the native Anthropic Messages API.
type AnthropicProv struct {
	Enabled bool   `toml:"enabled" json:"enabled"`
	APIKey  string `toml:"api_key" json:"api_key"`
	Model   string `toml:"model" json:"model"`
	MaxToks int    `toml:"max_tokens" json:"max_tokens"`
}

// OpenAIProvider is any OpenAI-compatible endpoint (OpenAI, LM Studio,
// vLLM, llama.cpp server, ...).
type OpenAIProvider struct {
	Enabled bool   `toml:"enabled" json:"enabled"`
	Host    string `toml:"host" json:"host"` // base URL ending in /v1
	APIKey  string `toml:"api_key" json:"api_key"`
	Model   string `toml:"model" json:"model"`
	MaxToks int    `toml:"max_tokens" json:"max_tokens"`
}

// Tools gates the built-in tool set and its limits.
type Tools struct {
	Shell               bool     `toml:"shell" json:"shell"`
	ShellElevated       bool     `toml:"shell_elevated" json:"shell_elevated"`
	Python              bool     `toml:"python" json:"python"`
	WebSearch           bool     `toml:"web_search" json:"web_search"`
	Files               bool     `toml:"files" json:"files"`
	ShellTimeoutSeconds int      `toml:"shell_timeout_seconds" json:"shell_timeout_seconds"`
	OutputCapChars      int      `toml:"output_cap_chars" json:"output_cap_chars"`
	ApprovalCommands    []string `toml:"approval_commands" json:"approval_commands"` // empty = built-in destructive list
}

// Approvals is the policy engine.
type Approvals struct {
	Mode           string            `toml:"mode" json:"mode"` // ask | approve_all | deny_all
	TimeoutSeconds int               `toml:"timeout_seconds" json:"timeout_seconds"`
	Policies       map[string]string `toml:"policies" json:"policies"` // tool name -> ask | allow | deny
}

// Memory caps for the markdown memory.
type Memory struct {
	MaxDailyChars    int `toml:"max_daily_chars" json:"max_daily_chars"`
	MaxLongTermChars int `toml:"max_long_term_chars" json:"max_long_term_chars"`
	MaxEntryChars    int `toml:"max_entry_chars" json:"max_entry_chars"`
	DailyDays        int `toml:"daily_days" json:"daily_days"` // how many day files to inject (today + N-1)
}

// Sessions controls conversation persistence and context size.
type Sessions struct {
	MaxContextChars int  `toml:"max_context_chars" json:"max_context_chars"` // oldest messages dropped beyond this
	SaveToolResults bool `toml:"save_tool_results" json:"save_tool_results"` // keep tool I/O in stored history
}

// Subagents configures the parallel delegation pool.
type Subagents struct {
	Enabled        bool   `toml:"enabled" json:"enabled"`
	Model          string `toml:"model" json:"model"` // empty = main model
	MaxTurns       int    `toml:"max_turns" json:"max_turns"`
	MaxParallel    int    `toml:"max_parallel" json:"max_parallel"`
	TimeoutSeconds int    `toml:"timeout_seconds" json:"timeout_seconds"`
	MaxTasks       int    `toml:"max_tasks" json:"max_tasks"`
}

// Discord is the Discord frontend.
type Discord struct {
	Enabled           bool     `toml:"enabled" json:"enabled"`
	Token             string   `toml:"token" json:"token"`
	Mode              string   `toml:"mode" json:"mode"` // mention | wake_word | everything
	WakeWord          string   `toml:"wake_word" json:"wake_word"`
	AllowedChannelIDs []string `toml:"allowed_channel_ids" json:"allowed_channel_ids"` // empty = all channels the bot can see
}

// Stoat is the Stoat (Revolt-compatible) frontend.
type Stoat struct {
	Enabled           bool     `toml:"enabled" json:"enabled"`
	Token             string   `toml:"token" json:"token"`
	APIBase           string   `toml:"api_base" json:"api_base"`     // REST
	EventsURL         string   `toml:"events_url" json:"events_url"` // WebSocket
	CDNBase           string   `toml:"cdn_base" json:"cdn_base"`     // Autumn file server
	AllowedChannelIDs []string `toml:"allowed_channel_ids" json:"allowed_channel_ids"`
}

// Web is the embedded control panel + API + chat frontend.
type Web struct {
	Enabled     bool   `toml:"enabled" json:"enabled"`
	Listen      string `toml:"listen" json:"listen"`             // host:port
	Token       string `toml:"token" json:"token"`               // empty = generated on first save
	OpenBrowser bool   `toml:"open_browser" json:"open_browser"` // `systemc gui` opens it automatically
}

// Integrations lists enabled external tool packs and their settings.
type Integrations struct {
	Enabled  []string                     `toml:"enabled" json:"enabled"`   // names of packs in the integrations dirs
	Settings map[string]map[string]string `toml:"settings" json:"settings"` // pack name -> KEY -> value
}

// Updater points at the release source.
type Updater struct {
	Repo              string `toml:"repo" json:"repo"` // owner/repo on GitHub
	IncludePreRelease bool   `toml:"include_prerelease" json:"include_prerelease"`
	TimeoutSeconds    int    `toml:"timeout_seconds" json:"timeout_seconds"`
}

// Default returns the complete configuration with every variable assigned.
func Default() *Config {
	elevatedOff := false
	c := &Config{
		Identity: Identity{
			Name:           "SystemC",
			Gender:         "",
			Pronouns:       "",
			PromptTemplate: "", // built-in default in internal/identity
			CasualTone:     false,
		},
		Agent: Agent{
			Model:            "",
			MaxTurns:         20,
			RunAsUser:        "",
			AllowElevated:    &elevatedOff,
			ShowCommandsUsed: false,
			ShowToolsUsed:    false,
		},
		Providers: Providers{
			Provider: "ollama",
			RateLimit: RateLimit{
				Enabled:           true,
				RequestsPerMinute: 39,
				CooldownSeconds:   600,
				MaxWaitSeconds:    30,
			},
			Ollama: OllamaProvider{
				Mode:    "auto",
				Host:    "",
				APIKeys: []string{},
				Model:   "qwen2.5",
			},
			NIM: NIMProvider{
				Enabled: false,
				Host:    "https://integrate.api.nvidia.com/v1",
				APIKeys: []string{},
				Model:   "meta/llama-3.3-70b-instruct",
				MaxToks: 4096,
			},
			Anthropic: AnthropicProv{
				Enabled: false,
				APIKey:  "",
				Model:   "claude-sonnet-4-5",
				MaxToks: 4096,
			},
			OpenAI: OpenAIProvider{
				Enabled: false,
				Host:    "http://localhost:1234/v1",
				APIKey:  "",
				Model:   "",
				MaxToks: 4096,
			},
		},
		Tools: Tools{
			Shell:               true,
			ShellElevated:       true,
			Python:              true,
			WebSearch:           true,
			Files:               true,
			ShellTimeoutSeconds: 60,
			OutputCapChars:      6000,
			ApprovalCommands:    []string{},
		},
		Approvals: Approvals{
			Mode:           "ask",
			TimeoutSeconds: 60,
			Policies:       map[string]string{},
		},
		Memory: Memory{
			MaxDailyChars:    4000,
			MaxLongTermChars: 4000,
			MaxEntryChars:    500,
			DailyDays:        2,
		},
		Sessions: Sessions{
			MaxContextChars: 60000,
			SaveToolResults: true,
		},
		Subagents: Subagents{
			Enabled:        true,
			Model:          "",
			MaxTurns:       12,
			MaxParallel:    3,
			TimeoutSeconds: 600,
			MaxTasks:       5,
		},
		Discord: Discord{
			Enabled:           false,
			Token:             "",
			Mode:              "mention",
			WakeWord:          "hey systemc",
			AllowedChannelIDs: []string{},
		},
		Stoat: Stoat{
			Enabled:           false,
			Token:             "",
			APIBase:           "https://stoat.chat/api",
			EventsURL:         "wss://stoat.chat/events",
			CDNBase:           "https://cdn.stoatusercontent.com",
			AllowedChannelIDs: []string{},
		},
		Web: Web{
			Enabled:     true,
			Listen:      "127.0.0.1:7900",
			Token:       "",
			OpenBrowser: false,
		},
		Integrations: Integrations{
			Enabled:  []string{},
			Settings: map[string]map[string]string{},
		},
		Updater: Updater{
			Repo:              "TheRealHyperno/systemcontrol-agent",
			IncludePreRelease: false,
			TimeoutSeconds:    30,
		},
	}
	return c
}

// Validate normalises and checks the config, returning a human-readable
// problem list (empty = fine).
func (c *Config) Validate() []string {
	var problems []string
	add := func(format string, args ...any) {
		problems = append(problems, fmt.Sprintf(format, args...))
	}

	if c.Agent.MaxTurns < 1 {
		c.Agent.MaxTurns = 20
	}
	if c.Agent.MaxTurns > 100 {
		add("agent.max_turns %d is very high; 20 is plenty", c.Agent.MaxTurns)
	}
	if c.Tools.ShellTimeoutSeconds < 5 {
		c.Tools.ShellTimeoutSeconds = 60
	}
	if c.Tools.OutputCapChars < 500 {
		c.Tools.OutputCapChars = 6000
	}
	switch c.Approvals.Mode {
	case "ask", "approve_all", "deny_all":
	default:
		add("approvals.mode %q is not ask / approve_all / deny_all", c.Approvals.Mode)
	}
	if c.Approvals.TimeoutSeconds < 5 {
		c.Approvals.TimeoutSeconds = 60
	}
	for name, policy := range c.Approvals.Policies {
		switch policy {
		case "ask", "allow", "deny":
		default:
			add("approvals.policies[%s] = %q is not ask / allow / deny", name, policy)
		}
	}
	if c.Memory.MaxDailyChars < 200 {
		c.Memory.MaxDailyChars = 4000
	}
	if c.Memory.MaxLongTermChars < 200 {
		c.Memory.MaxLongTermChars = 4000
	}
	if c.Memory.DailyDays < 1 {
		c.Memory.DailyDays = 2
	}
	if c.Sessions.MaxContextChars < 2000 {
		c.Sessions.MaxContextChars = 60000
	}
	if c.Subagents.Enabled {
		if c.Subagents.MaxTurns < 1 {
			c.Subagents.MaxTurns = 12
		}
		if c.Subagents.MaxParallel < 1 {
			c.Subagents.MaxParallel = 3
		}
		if c.Subagents.TimeoutSeconds < 10 {
			c.Subagents.TimeoutSeconds = 600
		}
		if c.Subagents.MaxTasks < 1 {
			c.Subagents.MaxTasks = 5
		}
	}
	if c.Web.Listen == "" {
		c.Web.Listen = "127.0.0.1:7900"
	}
	if c.Updater.Repo == "" || !strings.Contains(c.Updater.Repo, "/") {
		add("updater.repo %q should be \"owner/repo\"", c.Updater.Repo)
	}
	if c.Updater.TimeoutSeconds < 5 {
		c.Updater.TimeoutSeconds = 30
	}

	if c.Providers.RateLimit.Enabled {
		if c.Providers.RateLimit.RequestsPerMinute < 1 {
			add("providers.rate_limit is enabled but requests_per_minute is %d (must be >= 1, or disable it)",
				c.Providers.RateLimit.RequestsPerMinute)
		}
		if c.Providers.RateLimit.CooldownSeconds < 5 {
			add("providers.rate_limit.cooldown_seconds %d is very short; minimum is 5",
				c.Providers.RateLimit.CooldownSeconds)
		}
		if c.Providers.RateLimit.MaxWaitSeconds < 0 {
			add("providers.rate_limit.max_wait_seconds %d is negative", c.Providers.RateLimit.MaxWaitSeconds)
		}
	}

	switch activeProvider(c) {
	case "anthropic":
		if c.Providers.Anthropic.APIKey == "" {
			add("providers.anthropic is selected but api_key is empty (use ${ANTHROPIC_API_KEY} to read it from the environment)")
		}
	case "nim":
		if len(c.Providers.NIM.APIKeys) == 0 {
			add("providers.nim is selected but api_keys is empty")
		}
	case "openai":
		if c.Providers.OpenAI.Host == "" {
			add("providers.openai is selected but host is empty")
		}
	case "ollama":
		// local mode needs nothing; cloud mode needs a key
		if c.Providers.Ollama.IsCloud() && len(c.Providers.Ollama.APIKeys) == 0 {
			add("providers.ollama mode=cloud but api_keys is empty")
		}
	default:
		add("providers.provider %q is not one of ollama / nim / anthropic / openai", c.Providers.Provider)
	}

	if c.Discord.Enabled && c.Discord.Token == "" {
		add("discord.enabled=true but token is empty")
	}
	switch discordModeNormalised(c.Discord.Mode) {
	case "", "mention", "wake_word", "everything":
	default:
		add("discord.mode %q is not mention / wake_word / everything", c.Discord.Mode)
	}
	if c.Stoat.Enabled && c.Stoat.Token == "" {
		add("stoat.enabled=true but token is empty")
	}
	if !c.Discord.Enabled && !c.Stoat.Enabled && !c.Web.Enabled {
		add("no frontend is enabled: discord, stoat and web are all off")
	}
	return problems
}

// IsCloud reports whether the Ollama provider resolves to cloud mode.
func (o OllamaProvider) IsCloud() bool {
	switch o.Mode {
	case "cloud":
		return true
	case "local":
		return false
	default: // auto: keys + no explicit local host => cloud
		return len(o.APIKeys) > 0 && !strings.Contains(o.Host, "localhost") &&
			!strings.Contains(o.Host, "127.0.0.1")
	}
}

// ActiveProvider resolves which provider config wins.
func (c *Config) ActiveProvider() string { return activeProvider(c) }

func activeProvider(c *Config) string {
	switch strings.ToLower(strings.TrimSpace(c.Providers.Provider)) {
	case "anthropic":
		return "anthropic"
	case "nim", "nvidia", "nvidia_nim":
		return "nim"
	case "openai":
		return "openai"
	case "ollama", "":
		if c.Providers.Anthropic.Enabled {
			return "anthropic"
		}
		if c.Providers.NIM.Enabled {
			return "nim"
		}
		if c.Providers.OpenAI.Enabled {
			return "openai"
		}
		return "ollama"
	default:
		return strings.ToLower(strings.TrimSpace(c.Providers.Provider))
	}
}

// discordModeNormalised lower-cases a mode and turns dashes/spaces into
// underscores, so "wake-word" and "Wake Word" are the same as wake_word.
func discordModeNormalised(mode string) string {
	m := strings.ToLower(strings.TrimSpace(mode))
	m = strings.ReplaceAll(m, "-", "_")
	m = strings.ReplaceAll(m, " ", "_")
	return m
}

// EffectiveModel is the model id the main agent uses.
func (c *Config) EffectiveModel() string {
	if c.Agent.Model != "" {
		return c.Agent.Model
	}
	switch c.ActiveProvider() {
	case "anthropic":
		return c.Providers.Anthropic.Model
	case "nim":
		return c.Providers.NIM.Model
	case "openai":
		return c.Providers.OpenAI.Model
	default:
		return c.Providers.Ollama.Model
	}
}

// SourceLabel is the human name of where the model runs ({SOURCE} in prompts).
func (c *Config) SourceLabel() string {
	switch c.ActiveProvider() {
	case "anthropic":
		return "Anthropic"
	case "nim":
		return "NVIDIA NIM"
	case "openai":
		return "OpenAI-compatible API"
	default:
		if c.Providers.Ollama.IsCloud() {
			return "Ollama Cloud"
		}
		return "Ollama (local)"
	}
}

// ElevatedEnabled resolves the auto-on/auto-off rule for run_shell_elevated.
func (c *Config) ElevatedEnabled() bool {
	if c.Agent.AllowElevated != nil {
		return *c.Agent.AllowElevated
	}
	return c.Agent.RunAsUser == ""
}

var envRef = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// interpolate replaces ${VAR} references in all string values (and inside
// string slices and maps) from the process environment. Unknown variables
// become empty strings, which keeps secrets from leaking into prompts.
func interpolate(v any) any {
	switch t := v.(type) {
	case string:
		return envRef.ReplaceAllStringFunc(t, func(m string) string {
			name := m[2 : len(m)-1]
			return os.Getenv(name)
		})
	case []string:
		out := make([]string, len(t))
		for i, s := range t {
			out[i] = interpolate(s).(string)
		}
		return out
	case map[string]string:
		out := make(map[string]string, len(t))
		for k, s := range t {
			out[k] = interpolate(s).(string)
		}
		return out
	default:
		return v
	}
}

// interpolateConfig walks the struct and expands ${VAR} in every string.
func interpolateConfig(c *Config) {
	c.Identity.Name = interpolate(c.Identity.Name).(string)
	c.Identity.PromptTemplate = interpolate(c.Identity.PromptTemplate).(string)
	c.Discord.Token = interpolate(c.Discord.Token).(string)
	c.Stoat.Token = interpolate(c.Stoat.Token).(string)
	c.Web.Token = interpolate(c.Web.Token).(string)
	c.Providers.Ollama.APIKeys = interpolate(c.Providers.Ollama.APIKeys).([]string)
	c.Providers.NIM.APIKeys = interpolate(c.Providers.NIM.APIKeys).([]string)
	c.Providers.Anthropic.APIKey = interpolate(c.Providers.Anthropic.APIKey).(string)
	c.Providers.OpenAI.APIKey = interpolate(c.Providers.OpenAI.APIKey).(string)
	c.Providers.OpenAI.Host = interpolate(c.Providers.OpenAI.Host).(string)
	set := c.Integrations.Settings
	for pack, fields := range set {
		set[pack] = interpolate(fields).(map[string]string)
	}
}

// Load reads a config file over Default(). Missing file is not an error:
// the defaults are the valid starting point. Unknown keys are reported as
// problems (catches typos instead of silently ignoring them).
func Load(path string) (*Config, []string, error) {
	c := Default()
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return c, nil, nil
		}
		return nil, nil, err
	}
	if err := toml.Unmarshal(raw, c); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", path, err)
	}
	interpolateConfig(c)
	var problems []string
	for _, p := range unknownKeys(raw) {
		problems = append(problems, p)
	}
	problems = append(problems, c.Validate()...)
	return c, problems, nil
}

// Save writes the config as readable, commented-where-possible TOML.
func (c *Config) Save(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	out, err := toml.Marshal(c)
	if err != nil {
		return err
	}
	return os.WriteFile(path, out, 0o600)
}

// EnsureToken generates the web API token on first use.
func (c *Config) EnsureToken() string {
	if c.Web.Token == "" {
		c.Web.Token = randomToken()
	}
	return c.Web.Token
}

// SetProfile switches an in-memory config to a profile's overrides: profiles
// are full config files, and their non-empty values replace the base ones.
func (c *Config) SetProfile(over *Config) {
	if over == nil {
		return
	}
	if over.Identity.Name != "" {
		c.Identity.Name = over.Identity.Name
	}
	if over.Identity.Gender != "" {
		c.Identity.Gender = over.Identity.Gender
	}
	if over.Identity.Pronouns != "" {
		c.Identity.Pronouns = over.Identity.Pronouns
	}
	if over.Identity.PromptTemplate != "" {
		c.Identity.PromptTemplate = over.Identity.PromptTemplate
	}
	c.Identity.CasualTone = over.Identity.CasualTone
	if over.Agent.Model != "" {
		c.Agent.Model = over.Agent.Model
	}
	if over.Agent.MaxTurns != Default().Agent.MaxTurns {
		c.Agent.MaxTurns = over.Agent.MaxTurns
	}
	if over.Agent.RunAsUser != "" {
		c.Agent.RunAsUser = over.Agent.RunAsUser
	}
	if over.Agent.AllowElevated != nil {
		c.Agent.AllowElevated = over.Agent.AllowElevated
	}
	c.Providers = over.Providers
	c.Tools = over.Tools
	c.Approvals = over.Approvals
	c.Memory = over.Memory
	c.Sessions = over.Sessions
	c.Subagents = over.Subagents
	if over.Discord.Token != "" || over.Discord.Enabled {
		c.Discord = over.Discord
	}
	if over.Stoat.Token != "" || over.Stoat.Enabled {
		c.Stoat = over.Stoat
	}
	if over.Web.Token != "" {
		c.Web.Token = over.Web.Token
	}
	if len(over.Integrations.Enabled) > 0 {
		c.Integrations.Enabled = over.Integrations.Enabled
	}
	if len(over.Integrations.Settings) > 0 {
		c.Integrations.Settings = over.Integrations.Settings
	}
	c.Updater = over.Updater
	// Re-validate merged values.
	for _, p := range c.Validate() {
		_ = p // validation problems are surfaced by the caller through LoadProfile
	}
}

// LoadProfile reads profiles/<id>.toml. An unknown profile is an error so a
// typo'd --profile never silently starts the wrong bot.
func LoadProfile(id string) (*Config, []string, error) {
	path := paths.ProfileFile(id)
	if _, err := os.Stat(path); err != nil {
		return nil, nil, fmt.Errorf("profile %q not found (expected %s)", id, path)
	}
	return Load(path)
}

// SetActiveProfile records the profile that bare `systemc run` uses.
func SetActiveProfile(id string) error {
	return os.WriteFile(paths.ActiveProfileFile(), []byte(id), 0o600)
}

// ActiveProfile returns the recorded profile id, or "" when none.
func ActiveProfile() string {
	b, err := os.ReadFile(paths.ActiveProfileFile())
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// unknownKeys compares the raw TOML against the shape of Default() and
// reports keys that exist on disk but not in the struct (typos).
func unknownKeys(raw []byte) []string {
	var m map[string]any
	if err := toml.Unmarshal(raw, &m); err != nil {
		return nil
	}
	def, _ := toml.Marshal(Default())
	var d map[string]any
	if err := toml.Unmarshal(def, &d); err != nil {
		return nil
	}
	var out []string
	for section, val := range m {
		dsec, ok := d[section].(map[string]any)
		if !ok {
			out = append(out, fmt.Sprintf("unknown section [%s]", section))
			continue
		}
		vmap, ok := val.(map[string]any)
		if !ok {
			continue
		}
		for k := range vmap {
			if _, known := dsec[k]; !known {
				out = append(out, fmt.Sprintf("unknown key %s.%s", section, k))
			}
		}
	}
	return out
}

func randomToken() string {
	const chars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	b := make([]byte, 32)
	f, err := os.Open("/dev/urandom")
	if err != nil {
		return "systemc-fallback-" + strconv.Itoa(os.Getpid())
	}
	defer f.Close()
	if _, err := f.Read(b); err != nil {
		return "systemc-fallback-" + strconv.Itoa(os.Getpid())
	}
	out := make([]byte, len(b))
	for i, v := range b {
		out[i] = chars[int(v)%len(chars)]
	}
	return string(out)
}
