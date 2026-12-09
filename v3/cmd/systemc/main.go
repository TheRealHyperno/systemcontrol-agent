// Command systemc is the v3 rebuild of SystemC: one Go binary that runs the
// agent daemon, the chat frontends, the web panel, the TUI, the updater and
// the v2 importer.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/TheRealHyperno/systemc/internal/approvals"
	"github.com/TheRealHyperno/systemc/internal/config"
	"github.com/TheRealHyperno/systemc/internal/frontend"
	"github.com/TheRealHyperno/systemc/internal/llm"
	"github.com/TheRealHyperno/systemc/internal/migrate"
	"github.com/TheRealHyperno/systemc/internal/paths"
	"github.com/TheRealHyperno/systemc/internal/platform"
	"github.com/TheRealHyperno/systemc/internal/service"
	"github.com/TheRealHyperno/systemc/internal/tui"
	"github.com/TheRealHyperno/systemc/internal/updater"
	"github.com/TheRealHyperno/systemc/internal/version"

	"github.com/spf13/cobra"
)

func main() {
	root := &cobra.Command{
		Use:   "systemc",
		Short: "SystemC — a personal AI agent for your computer",
		Long: "SystemC v3: a self-hosted AI agent with tool calling, approvals, memory and " +
			"subagents, talking over Discord, Stoat, a web panel, a TUI and the terminal.",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.AddCommand(
		cmdRun(), cmdChat(), cmdSetup(), cmdTUI(), cmdGUI(),
		cmdConfig(), cmdSessions(), cmdApprovals(), cmdModels(),
		cmdUpdate(), cmdImport(), cmdService(), cmdDoctor(),
		&cobra.Command{
			Use:   "version",
			Short: "Show the version",
			Args:  cobra.NoArgs,
			Run:   func(_ *cobra.Command, _ []string) { fmt.Println(version.Long()) },
		},
	)
	if err := root.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func profileFlag(cmd *cobra.Command) string {
	p, _ := cmd.Flags().GetString("profile")
	return p
}

func addProfileFlag(cmd *cobra.Command) {
	cmd.Flags().StringP("profile", "p", "", "run under a profile (default: the active profile)")
}

// ── run (the daemon) ─────────────────────────────────────────────────────────

func cmdRun() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "run",
		Short: "Run the SystemC daemon (chat frontends + web panel)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			banner()
			rt, err := bootstrap(profileFlag(cmd))
			if err != nil {
				return err
			}
			defer rt.shutdown()
			for _, line := range startIntegrations(rt) {
				fmt.Println(line)
			}
			return runDaemon(signalContext(), rt)
		},
	}
	addProfileFlag(cmd)
	return cmd
}

// ── chat (the CLI frontend) ──────────────────────────────────────────────────

func cmdChat() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "chat",
		Short: "Chat with the agent right here in the terminal",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			banner()
			rt, err := bootstrap(profileFlag(cmd))
			if err != nil {
				return err
			}
			defer rt.shutdown()
			for _, line := range startIntegrations(rt) {
				fmt.Println(line)
			}
			return runChat(signalContext(), rt)
		},
	}
	addProfileFlag(cmd)
	return cmd
}

// runChat is a blocking REPL on the cli:local session.
func runChat(ctx context.Context, rt *appRuntime) error {
	ch := &cliChannel{}
	router := frontend.NewRouter(rt.agent, rt.bus)
	rt.apprs.AddPrompter(&cliPrompter{apprs: rt.apprs})
	fmt.Printf("Chatting with %s (%s on %s). /quit to exit, /reset to clear this session.\n",
		rt.cfg.Identity.Name, rt.cfg.EffectiveModel(), rt.cfg.SourceLabel())

	reader := bufio.NewReader(os.Stdin)
	for {
		fmt.Print("\nyou> ")
		line, err := reader.ReadString('\n')
		if err != nil {
			return nil // EOF
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		switch line {
		case "/quit", "/exit":
			return nil
		case "/reset":
			turns, _ := rt.sessions.Reset(ch.Key())
			fmt.Printf("· session cleared (%d turns)\n", turns)
			continue
		}
		router.Handle(ctx, ch, platform.Incoming{
			ID:       fmt.Sprintf("cli-%d", time.Now().UnixNano()),
			Author:   "you",
			AuthorID: "cli-local",
			Content:  line,
			At:       time.Now(),
		})
	}
}

// cliChannel implements platform.Channel for the terminal.
type cliChannel struct{}

func (c *cliChannel) Platform() string { return "cli" }
func (c *cliChannel) ID() string       { return "local" }
func (c *cliChannel) Key() string      { return platform.MakeKey("cli", "local") }
func (c *cliChannel) Label() string    { return "terminal" }

func (c *cliChannel) Send(_ context.Context, text string) error {
	fmt.Println("\nagent>", text)
	return nil
}

func (c *cliChannel) SendFile(_ context.Context, path, caption string) error {
	if caption != "" {
		fmt.Println("\nagent>", caption)
	}
	fmt.Println("· file:", path)
	return nil
}

func (c *cliChannel) History(_ context.Context, limit int) ([]platform.Incoming, error) {
	return []platform.Incoming{}, nil
}

// cliPrompter asks for approvals inline. Stdin is free during a turn
// (the REPL blocks on the turn), so reading a line here is safe.
type cliPrompter struct {
	apprs *approvals.Manager
}

func (p *cliPrompter) Name() string { return "cli" }

func (p *cliPrompter) Prompt(ctx context.Context, req *approvals.Request, timeout time.Duration) {
	fmt.Printf("\n⚠️  approval needed [%s/%s] (%.0fs):\n%s\napprove? [y/N] ",
		req.Risk, req.Tool, timeout.Seconds(), req.Summary)
	reader := bufio.NewReader(os.Stdin)
	answerCh := make(chan bool, 1)
	go func() {
		answer, err := reader.ReadString('\n')
		if err != nil {
			answerCh <- false
			return
		}
		answerCh <- strings.EqualFold(strings.TrimSpace(answer), "y")
	}()
	select {
	case ok := <-answerCh:
		p.apprs.Decide(req.ID, ok, "cli")
	case <-time.After(timeout):
		p.apprs.Decide(req.ID, false, "cli-timeout")
	case <-ctx.Done():
		p.apprs.Decide(req.ID, false, "cli-cancelled")
	}
}

// ── setup ────────────────────────────────────────────────────────────────────

func cmdSetup() *cobra.Command {
	return &cobra.Command{
		Use:   "setup",
		Short: "Guided first-run setup (writes config.toml)",
		Args:  cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			return runSetup()
		},
	}
}

// runSetup asks the minimum questions and writes a working config.
func runSetup() error {
	banner()
	c, _, err := config.Load(configPath())
	if err != nil {
		return err
	}
	reader := bufio.NewReader(os.Stdin)
	ask := func(prompt, current string) string {
		suffix := ""
		if current != "" {
			suffix = " [" + masked(current) + "]"
		}
		fmt.Printf("%s%s: ", prompt, suffix)
		line, _ := reader.ReadString('\n')
		line = strings.TrimSpace(line)
		if line == "" {
			return current
		}
		return line
	}

	fmt.Println("Model backend — options: ollama (local/cloud), nim (NVIDIA), anthropic, openai-compatible")
	provider := ask("provider", c.ActiveProvider())
	c.Providers.Provider = provider
	switch provider {
	case "anthropic":
		c.Providers.Anthropic.Enabled = true
		c.Providers.Anthropic.APIKey = ask("ANTHROPIC_API_KEY", c.Providers.Anthropic.APIKey)
		c.Providers.Anthropic.Model = ask("model", c.Providers.Anthropic.Model)
	case "nim", "nvidia":
		c.Providers.Provider = "nim"
		c.Providers.NIM.Enabled = true
		c.Providers.NIM.APIKeys = splitCSV(ask("NVIDIA_NIM_API_KEY (comma-separate for a pool)", strings.Join(c.Providers.NIM.APIKeys, ",")))
		c.Providers.NIM.Model = ask("model", c.Providers.NIM.Model)
	case "openai":
		c.Providers.OpenAI.Enabled = true
		c.Providers.OpenAI.Host = ask("API base URL (/v1)", c.Providers.OpenAI.Host)
		c.Providers.OpenAI.APIKey = ask("API key", c.Providers.OpenAI.APIKey)
		c.Providers.OpenAI.Model = ask("model", c.Providers.OpenAI.Model)
	default:
		c.Providers.Provider = "ollama"
		key := ask("Ollama API key (empty = local server)", strings.Join(c.Providers.Ollama.APIKeys, ","))
		c.Providers.Ollama.APIKeys = splitCSV(key)
		if key != "" {
			c.Providers.Ollama.Mode = "cloud"
		}
		c.Providers.Ollama.Model = ask("model", c.Providers.Ollama.Model)
	}

	c.Identity.Name = ask("agent name", c.Identity.Name)

	fmt.Println("\nChat platforms (enter to keep current):")
	if ask("Discord bot token", c.Discord.Token) != c.Discord.Token {
		// ask() returned a new token
	}
	if token := ask("Discord bot token (empty = off)", c.Discord.Token); token != "" {
		c.Discord.Token = token
		c.Discord.Enabled = true
	}
	if token := ask("Stoat bot token (empty = off)", c.Stoat.Token); token != "" {
		c.Stoat.Token = token
		c.Stoat.Enabled = true
	}

	// Rate limit.
	fmt.Printf("\nLocal rate limit (protects your quota from subagent bursts)\n")
	if enabled := ask("enable rate limit? y/N", boolToYN(c.Providers.RateLimit.Enabled)); strings.EqualFold(enabled, "y") {
		c.Providers.RateLimit.Enabled = true
		if rpm, err := fmt.Sscanf(ask("requests per minute", fmt.Sprint(c.Providers.RateLimit.RequestsPerMinute)), "%d", &c.Providers.RateLimit.RequestsPerMinute); err != nil || rpm == 0 {
			c.Providers.RateLimit.RequestsPerMinute = 39
		}
		if secs, err := fmt.Sscanf(ask("cooldown seconds", fmt.Sprint(c.Providers.RateLimit.CooldownSeconds)), "%d", &c.Providers.RateLimit.CooldownSeconds); err != nil || secs == 0 {
			c.Providers.RateLimit.CooldownSeconds = 600
		}
	} else {
		c.Providers.RateLimit.Enabled = false
	}

	c.Web.Token = c.EnsureToken()
	if problems := c.Validate(); len(problems) > 0 {
		fmt.Println("\n⚠ config problems:")
		for _, p := range problems {
			fmt.Println("  -", p)
		}
	}
	if err := paths.Ensure("default"); err != nil {
		return err
	}
	if err := c.Save(configPath()); err != nil {
		return err
	}
	fmt.Println("\n✓ wrote", configPath())
	fmt.Println("start the agent with:  systemc run")
	fmt.Println("open the panel with:   systemc gui   (token: " + masked(c.Web.Token) + ")")
	return nil
}

func boolToYN(b bool) string {
	if b {
		return "y"
	}
	return "n"
}

func splitCSV(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

// ── tui / gui ────────────────────────────────────────────────────────────────

func cmdTUI() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "tui",
		Short: "Open the terminal control panel (needs the daemon running)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := loadConfig(profileFlag(cmd))
			if err != nil {
				return err
			}
			return tui.Run(c)
		},
	}
	addProfileFlag(cmd)
	return cmd
}

func cmdGUI() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "gui",
		Short: "Open the web control panel in your browser",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := loadConfig(profileFlag(cmd))
			if err != nil {
				return err
			}
			url := "http://" + c.Web.Listen
			fmt.Println("panel:", url)
			if c.Web.Token != "" {
				fmt.Println("token:", c.Web.Token, "(also in config.toml [web] token)")
			}
			var open *exec.Cmd
			switch runtime.GOOS {
			case "darwin":
				open = exec.Command("open", url)
			case "windows":
				open = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
			default:
				open = exec.Command("xdg-open", url)
			}
			if err := open.Start(); err != nil {
				return nil // headless box; the URL is printed above
			}
			_ = open.Wait()
			return nil
		},
	}
	addProfileFlag(cmd)
	return cmd
}

// ── config ───────────────────────────────────────────────────────────────────

func cmdConfig() *cobra.Command {
	cmd := &cobra.Command{Use: "config", Short: "Inspect the configuration"}
	cmd.AddCommand(&cobra.Command{
		Use:   "path",
		Short: "Print the config file path",
		Args:  cobra.NoArgs,
		Run:   func(_ *cobra.Command, _ []string) { fmt.Println(configPath()) },
	})
	cmd.AddCommand(&cobra.Command{
		Use:   "show",
		Short: "Print the effective config as JSON (secrets masked)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := loadConfig(profileFlag(cmd))
			if err != nil {
				return err
			}
			raw, _ := json.MarshalIndent(maskSecrets(c), "", "  ")
			fmt.Println(string(raw))
			return nil
		},
	})
	return cmd
}

func configPath() string { return paths.ConfigFile() }

// maskSecrets deep-copies the config and masks secret fields for display.
func maskSecrets(c *config.Config) map[string]any {
	raw, _ := json.Marshal(c)
	var doc map[string]any
	_ = json.Unmarshal(raw, &doc)
	if disc, ok := doc["discord"].(map[string]any); ok {
		disc["token"] = masked(asString(disc["token"]))
	}
	if stoat, ok := doc["stoat"].(map[string]any); ok {
		stoat["token"] = masked(asString(stoat["token"]))
	}
	if webc, ok := doc["web"].(map[string]any); ok {
		webc["token"] = masked(asString(webc["token"]))
	}
	if prov, ok := doc["providers"].(map[string]any); ok {
		if anth, ok := prov["anthropic"].(map[string]any); ok {
			anth["api_key"] = masked(asString(anth["api_key"]))
		}
		if oa, ok := prov["openai"].(map[string]any); ok {
			oa["api_key"] = masked(asString(oa["api_key"]))
		}
	}
	return doc
}

func asString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// ── sessions / approvals / models ────────────────────────────────────────────

func cmdSessions() *cobra.Command {
	cmd := &cobra.Command{Use: "sessions", Short: "List or reset conversation sessions"}
	cmd.AddCommand(&cobra.Command{
		Use:   "list",
		Short: "List saved sessions",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			rt, err := bootstrap(profileFlag(cmd))
			if err != nil {
				return err
			}
			defer rt.shutdown()
			list, err := rt.sessions.List()
			if err != nil {
				return err
			}
			if len(list) == 0 {
				fmt.Println("no sessions yet")
				return nil
			}
			for _, s := range list {
				when := time.Unix(int64(s.LastActive), 0).Format("2006-01-02 15:04")
				label := s.Label
				if label == "" {
					label = "-"
				}
				fmt.Printf("%-22s %-16s %3d turns  %s  %s\n", s.Key, label, s.Turns, when, rt.sessions.Preview(s.Key))
			}
			return nil
		},
	})
	cmd.AddCommand(&cobra.Command{
		Use:   "reset <key>",
		Short: "Clear one session's conversation history (e.g. discord:123)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			rt, err := bootstrap(profileFlag(cmd))
			if err != nil {
				return err
			}
			defer rt.shutdown()
			key := cmd.Flags().Arg(0)
			turns, err := rt.sessions.Reset(key)
			if err != nil {
				return err
			}
			fmt.Printf("cleared %s (%d turns); long-term memory untouched\n", key, turns)
			return nil
		},
	})
	return cmd
}

func cmdApprovals() *cobra.Command {
	return &cobra.Command{
		Use:   "approvals",
		Short: "Show pending approval requests",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			rt, err := bootstrap(profileFlag(cmd))
			if err != nil {
				return err
			}
			defer rt.shutdown()
			pending := rt.apprs.Pending()
			if len(pending) == 0 {
				fmt.Println("nothing pending (mode:", rt.apprs.Mode()+")")
				return nil
			}
			for _, p := range pending {
				fmt.Printf("[%s] %s — %s\n", p.Risk, p.Tool, p.Summary)
			}
			return nil
		},
	}
}

func cmdModels() *cobra.Command {
	return &cobra.Command{
		Use:   "models",
		Short: "List the model ids your provider offers",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			rt, err := bootstrap(profileFlag(cmd))
			if err != nil {
				return err
			}
			defer rt.shutdown()
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			models, err := rt.provider.Models(ctx)
			if err != nil {
				return err
			}
			for _, m := range models {
				fmt.Println(" ", m)
			}
			return nil
		},
	}
}

// ── update ───────────────────────────────────────────────────────────────────

func cmdUpdate() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "update",
		Short: "Update SystemC from GitHub releases (or --rollback)",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := loadConfig(profileFlag(cmd))
			if err != nil {
				return err
			}
			if rollback, _ := cmd.Flags().GetBool("rollback"); rollback {
				exe, err := updater.Rollback()
				if err != nil {
					return err
				}
				fmt.Println("rolled back to", exe)
				return nil
			}
			pre, _ := cmd.Flags().GetBool("pre")
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
			defer cancel()
			if checkOnly, _ := cmd.Flags().GetBool("check"); checkOnly {
				rel, differs, err := updater.Check(ctx, c.Updater.Repo, pre || c.Updater.IncludePreRelease)
				if err != nil {
					return err
				}
				if differs {
					fmt.Printf("update available: %s (you are on %s)\n%s\n", rel.Tag, version.Version, rel.URL)
				} else {
					fmt.Println("up to date:", rel.Tag)
				}
				return nil
			}
			fmt.Println("updating from", c.Updater.Repo, "…")
			newVersion, err := updater.Update(ctx, c.Updater.Repo, pre || c.Updater.IncludePreRelease)
			if err != nil {
				return err
			}
			fmt.Println("updated to", newVersion, "— restart the daemon to run it (previous binary kept as *.old)")
			return nil
		},
	}
	cmd.Flags().Bool("check", false, "only check for a new release")
	cmd.Flags().Bool("rollback", false, "restore the previous binary")
	cmd.Flags().Bool("pre", false, "include pre-releases")
	addProfileFlag(cmd)
	return cmd
}

// ── import ───────────────────────────────────────────────────────────────────

func cmdImport() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "import",
		Short: "Migrate a v2 (Python) install: .env, profiles, memory, history",
		RunE: func(cmd *cobra.Command, args []string) error {
			from, _ := cmd.Flags().GetString("from")
			if from == "" {
				return fmt.Errorf("--from is required (the v2 install dir, e.g. ~/.local/share/systemc)")
			}
			if st, err := os.Stat(from); err != nil || !st.IsDir() {
				return fmt.Errorf("%s is not a directory", from)
			}
			report, err := migrate.FromOldInstall(from)
			if err != nil {
				return err
			}
			fmt.Println("Import complete:")
			if report.ConfigWritten != "" {
				fmt.Println("  config      →", report.ConfigWritten)
			}
			if len(report.Profiles) > 0 {
				fmt.Println("  profiles    →", strings.Join(report.Profiles, ", "))
			}
			if report.MemoryCopied {
				fmt.Println("  memory      → copied (markdown, still human-readable)")
			}
			if report.Sessions > 0 {
				fmt.Printf("  history     → %d session(s), %d message(s) into state.db\n", report.Sessions, report.Messages)
			}
			if report.WorkspaceCopied {
				fmt.Println("  workspace   → copied")
			}
			if len(report.Notes) > 0 {
				fmt.Println("  notes:")
				for _, n := range report.Notes {
					fmt.Println("   -", n)
				}
			}
			return nil
		},
	}
	cmd.Flags().String("from", "", "the v2 install directory")
	return cmd
}

// ── service ──────────────────────────────────────────────────────────────────

func cmdService() *cobra.Command {
	cmd := &cobra.Command{Use: "service", Short: "Install/enable the systemd user unit"}
	install := &cobra.Command{
		Use:   "install",
		Short: "Install and start the unit (starts at login)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			exe, err := os.Executable()
			if err != nil {
				return err
			}
			path, err := service.Install(exe, profileFlag(cmd))
			if err != nil {
				return err
			}
			if linger, _ := cmd.Flags().GetBool("linger"); linger {
				_ = service.LingerOn()
			}
			fmt.Println("installed", path, "— status:", service.Status())
			return nil
		},
	}
	install.Flags().Bool("linger", false, "enable loginctl linger so the unit runs even when logged out")
	cmd.AddCommand(install)
	cmd.AddCommand(&cobra.Command{
		Use:   "uninstall",
		Short: "Stop and remove the unit",
		Args:  cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			path, err := service.Uninstall()
			fmt.Println("removed", path)
			return err
		},
	})
	cmd.AddCommand(&cobra.Command{
		Use:   "status",
		Short: "Show the unit status",
		Args:  cobra.NoArgs,
		Run:   func(_ *cobra.Command, _ []string) { fmt.Println(service.Status()) },
	})
	addProfileFlag(cmd)
	return cmd
}

// ── doctor ───────────────────────────────────────────────────────────────────

func cmdDoctor() *cobra.Command {
	return &cobra.Command{
		Use:   "doctor",
		Short: "Check the installation: config, provider, paths",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			banner()
			check := func(name string, err error) {
				if err != nil {
					fmt.Printf("  ✗ %-24s %v\n", name, err)
					return
				}
				fmt.Printf("  ✓ %s\n", name)
			}
			fmt.Println("files:")
			check("config.toml loads", func() error {
				_, _, err := config.Load(configPath())
				return err
			}())
			c, err := loadConfig(profileFlag(cmd))
			if err != nil {
				return err
			}
			fmt.Println("config:")
			if problems := c.Validate(); len(problems) == 0 {
				fmt.Println("  ✓ no problems")
			} else {
				for _, p := range problems {
					fmt.Println("  ⚠", p)
				}
			}
			fmt.Printf("  provider: %s, model: %s (%s)\n", c.ActiveProvider(), c.EffectiveModel(), c.SourceLabel())
			if c.Providers.RateLimit.Enabled && c.Providers.RateLimit.RequestsPerMinute > 0 {
				fmt.Printf("  local rate limit: %d req/min, %ds cooldown\n",
					c.Providers.RateLimit.RequestsPerMinute, c.Providers.RateLimit.CooldownSeconds)
			} else {
				fmt.Println("  local rate limit: disabled")
			}
			fmt.Println("provider reachability:")
			rt, err := bootstrap(profileFlag(cmd))
			if err != nil {
				return err
			}
			defer rt.shutdown()
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			models, err := rt.provider.Models(ctx)
			check(rt.provider.Name()+" ("+rt.provider.Model()+")", err)
			if err == nil {
				fmt.Printf("    %d model(s) available; current id present: %v\n", len(models), contains(models, rt.provider.Model()))
			}
			fmt.Println("frontends:")
			if c.Discord.Enabled {
				fmt.Println("  • discord enabled")
			}
			if c.Stoat.Enabled {
				fmt.Println("  • stoat enabled")
			}
			fmt.Printf("  • web panel %s (token %s)\n", c.Web.Listen, masked(c.Web.Token))
			return nil
		},
	}
}

func contains(list []string, v string) bool {
	for _, e := range list {
		if e == v {
			return true
		}
	}
	return false
}

func masked(secret string) string {
	if secret == "" {
		return "(none)"
	}
	if len(secret) <= 4 {
		return "••••"
	}
	return secret[:2] + "••••" + secret[len(secret)-2:]
}

// referenced so the imports stay meaningful for future helpers
var (
	_ = llm.Build
)
