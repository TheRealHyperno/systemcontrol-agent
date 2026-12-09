# Changelog

All notable changes to SystemC are documented here.

## v2.1.0 — 2026-12-09 (Stable Release)

**Version jump from v1.0.13 to v2.1.0** to fix inconsistent version naming. The previous v1.x versioning didn't accurately reflect the maturity and feature completeness of the project. This is the same stable, production-ready codebase with a version number that better matches reality.

### New Features
- **Multi-line text boxes** for integration settings (new `multiline` field type)
- Control panel now supports `tk.Text` widgets for multi-line input
- Settings stored in `.env` with escaped newlines for round-trip compatibility
- Full HTTP API support for multiline fields (GET/PUT `/integrations/{name}/settings`)

### Changes
- Updated version from beta to stable release v2.1.0
- Updated all documentation and UI text to reflect stable release status
- Backward compatible: existing `text` type still rejects newlines
- Example integration (`integrations/_example.py`) updated with multiline field example
- Documentation reorganized into `docs/` folder

### Integrations
- `discord_admin` - Discord server administration tools
- `voice_call` - Experimental turn-based voice calls
- New `multiline` field type available for custom integrations

---

## v1.0.13 — 2026-12-06

- **One-line installer** — `curl -fsSL .../install.sh | bash`
- Installs to `~/.local/share/systemc`, creates venv, puts `systemc` command in `~/.local/bin`
- Safe to re-run: `.env`, venv, workspace and memory are never touched

---

## v1.0.12 — 2026-12-06

- NVIDIA NIM in the Setup tab: key pool, endpoint box, model fetch

---

## v1.0.11 — 2026-12-06

- NVIDIA NIM provider support (`AGENT_PROVIDER=nim`)

---

## v1.0.10 — 2026-10-23

- TUI control panel: curses-based `.env` config + service management
- Plugin browser (Get New+) in Integrations tab with Python backend

---

## v1.0.x (earlier)

- Systemd user-service support (`--install-service`/`--uninstall-service`)
- Discord admin integration (channels, roles, bans, purges)
- Approvals system with configurable policies
- Subagents for parallel task delegation
- Long-term memory (`.memory/`) and chat history (`.history/`)
- Web search, Python execution, file attachment tools
- Ollama Cloud + multiple API key fallback
- Stoat platform support
- Control panel GUI with Setup, Dependencies, Run&Logs, Approvals, Integrations, Sessions tabs
- Local web UI with bearer-token API
- Curses TUI (`systemc tui`)