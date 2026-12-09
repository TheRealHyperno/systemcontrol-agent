package main

import (
	"os"

	"github.com/TheRealHyperno/systemc/internal/config"
	"github.com/TheRealHyperno/systemc/internal/engine"
	"github.com/TheRealHyperno/systemc/internal/integrations"
	"github.com/TheRealHyperno/systemc/internal/memory"
	"github.com/TheRealHyperno/systemc/internal/paths"
	"github.com/TheRealHyperno/systemc/internal/session"
	"github.com/TheRealHyperno/systemc/internal/tools"
)

// registerBuiltins adds the built-in tool set per config toggles.
func registerBuiltins(c *config.Config, registry *tools.Registry, mem *memory.Store, store *session.Store) {
	shell := tools.NewShellTool(c.Tools.ShellTimeoutSeconds, c.Tools.OutputCapChars)
	py := tools.NewPythonTool(c.Tools.ShellTimeoutSeconds, c.Tools.OutputCapChars)

	if c.Tools.Shell {
		registry.Register(shell)
	}
	if c.Tools.ShellElevated && c.ElevatedEnabled() {
		registry.Register(tools.NewElevatedTool(shell))
	}
	if c.Tools.Python {
		registry.Register(py)
	}
	if c.Tools.Files {
		registry.Register(tools.NewReadTool())
		registry.Register(tools.NewWriteTool())
		registry.Register(tools.NewListTool())
	}
	if c.Tools.WebSearch {
		registry.Register(tools.NewWebSearchTool())
	}
	// Chat tools are registered always: they degrade to clear errors when
	// no channel is present (e.g. background subagent calls).
	registry.Register(tools.NewSendMessageTool())
	registry.Register(tools.NewSendFileTool())
	registry.Register(tools.NewFetchHistoryTool())

	registry.Register(tools.NewRememberTool())
	registry.Register(tools.NewResetSessionTool())

	if c.Subagents.Enabled {
		registry.Register(engine.NewSpawnTool(false))
		registry.Register(engine.NewSpawnTool(true))
	}
	_ = store // reserved for store-backed tools
}

// loadIntegrations discovers MCP tool packs from the configured dirs.
func loadIntegrations(c *config.Config) (*integrations.Manager, error) {
	dirs := paths.IntegrationDirs("default")
	existing := []string{}
	for _, d := range dirs {
		if st, err := os.Stat(d); err == nil && st.IsDir() {
			existing = append(existing, d)
		}
	}
	if len(existing) == 0 {
		return nil, nil
	}
	if len(c.Integrations.Enabled) == 0 {
		return integrations.Load(existing, nil, c.Integrations.Settings)
	}
	m, err := integrations.Load(existing, c.Integrations.Enabled, c.Integrations.Settings)
	if err != nil {
		return nil, err
	}
	return m, nil
}
