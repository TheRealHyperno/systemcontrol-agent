package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/TheRealHyperno/systemc/internal/approvals"
	"github.com/TheRealHyperno/systemc/internal/bus"
	"github.com/TheRealHyperno/systemc/internal/config"
	"github.com/TheRealHyperno/systemc/internal/engine"
	"github.com/TheRealHyperno/systemc/internal/llm"
	"github.com/TheRealHyperno/systemc/internal/memory"
	"github.com/TheRealHyperno/systemc/internal/paths"
	"github.com/TheRealHyperno/systemc/internal/session"
	"github.com/TheRealHyperno/systemc/internal/tools"
	"github.com/TheRealHyperno/systemc/internal/version"
)

// appRuntime is one assembled SystemC instance (config + stores + agent).
// Named to avoid colliding with the stdlib `runtime` package.
type appRuntime struct {
	cfg      *config.Config
	bus      *bus.Bus
	agent    *engine.Agent
	sessions *session.Store
	memory   *memory.Store
	registry *tools.Registry
	apprs    *approvals.Manager
	provider llm.Provider
	rate     *llm.RateLimiter
	profile  string
}

// cfgSource is a log-friendly label for where the model runs.
func (rt *appRuntime) cfgSource() string {
	return rt.cfg.SourceLabel()
}

// loadConfig reads the main config, then applies the requested profile.
func loadConfig(profileID string) (*config.Config, error) {
	c, problems, err := config.Load(paths.ConfigFile())
	if err != nil {
		return nil, err
	}
	if profileID == "" {
		profileID = config.ActiveProfile()
	}
	if profileID != "" && profileID != "default" {
		prof, problems2, err := config.LoadProfile(profileID)
		if err != nil {
			return nil, err
		}
		problems = append(problems, problems2...)
		c.SetProfile(prof)
	}
	for _, p := range problems {
		fmt.Fprintln(os.Stderr, "⚠ config:", p)
	}
	return c, nil
}

// bootstrap assembles a full runtime for the given profile.
func bootstrap(profileID string) (*appRuntime, error) {
	c, err := loadConfig(profileID)
	if err != nil {
		return nil, err
	}
	if err := paths.Ensure("default"); err != nil {
		return nil, err
	}
	// First run: generate the web API token now so the panel is never
	// accidentally unauthenticated.
	if c.Web.Token == "" {
		c.Web.Token = c.EnsureToken()
		if err := c.Save(paths.ConfigFile()); err != nil {
			return nil, fmt.Errorf("save generated web token: %w", err)
		}
		fmt.Println("generated a web API token in", paths.ConfigFile(), "— run `systemc gui` to use the panel")
	}

	eventBus := bus.New()

	// Sessions + memory.
	store, err := session.Open(paths.StateDB("default"))
	if err != nil {
		return nil, fmt.Errorf("open state db: %w", err)
	}
	mem := memory.New(paths.MemoryDir("default"), c.Memory)

	// Model provider.
	provider, rate, err := llm.Build(c)
	if err != nil {
		return nil, err
	}

	// Approvals + tools.
	class := approvals.NewClassifier(c.Tools.ApprovalCommands)
	apprs := approvals.NewManager(c.Approvals, store, eventBus, class)
	registry := tools.NewRegistry(c, apprs, class)
	registerBuiltins(c, registry, mem, store)

	// Integrations.
	integr, err := loadIntegrations(c)
	if err != nil {
		return nil, err
	}

	agent := engine.New(c, provider, rate, registry, apprs, store, mem, eventBus, integr, paths.Workspace("default"))

	rt := &appRuntime{
		cfg: c, bus: eventBus, agent: agent, sessions: store, memory: mem,
		registry: registry, apprs: apprs, provider: provider, rate: rate,
		profile: profileID,
	}
	return rt, nil
}

// startIntegrations connects enabled packs and reports status lines.
func startIntegrations(rt *appRuntime) []string {
	if rt.agent.Integrat == nil {
		return nil
	}
	return rt.agent.Integrat.Start(context.Background())
}

// shutdown releases resources cleanly.
func (rt *appRuntime) shutdown() {
	if rt.agent.Integrat != nil {
		rt.agent.Integrat.Stop()
	}
	_ = rt.sessions.Close()
}

// signalContext cancels on SIGINT/SIGTERM (and programmatically via the
// returned cancel — the panel's Stop button uses it).
func signalContext() (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		ch := make(chan os.Signal, 1)
		signal.Notify(ch, os.Interrupt, syscall.SIGTERM)
		select {
		case <-ch:
			cancel()
		case <-ctx.Done():
		}
	}()
	return ctx, cancel
}

func banner() {
	fmt.Printf("SystemC %s — %s\n", version.Long(), "https://github.com/TheRealHyperno/systemcontrol-agent")
}
