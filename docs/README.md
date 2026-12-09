# SystemC Documentation

Welcome to the SystemC documentation! SystemC is a self-hosted Discord/Stoat bot with a personality: tool calling, approvals, long-term memory, subagents, a curses TUI, a tkinter control panel, a web UI — and your choice of model backend (local Ollama, Ollama Cloud, **NVIDIA NIM**, or Anthropic).

## Quick Links

| Document | Description |
|----------|-------------|
| [`README.md`](README.md) | This file - main project overview |
| [`README_CONTROL_PANEL.md`](README_CONTROL_PANEL.md) | Complete control panel guide (Setup, Dependencies, Run&Logs, Approvals, Integrations, Sessions) |
| [`INTEGRATIONS.md`](INTEGRATIONS.md) | How to write and configure integrations (plugins) |
| [`API.md`](API.md) | Local web UI HTTP API reference |
| [`WIRING_DOCUMENTATION.md`](WIRING_DOCUMENTATION.md) | Multi-bot profiles & wiring architecture |
| [`CHANGELOG.md`](CHANGELOG.md) | Release history |

## Quick Start

### Install (one command)
```bash
curl -fsSL https://raw.githubusercontent.com/TheRealHyperno/systemcontrol-agent/main/install.sh | bash
```

This downloads the latest release, installs it to `~/.local/share/systemc`, creates a venv with every dependency, and puts a `systemc` command in `~/.local/bin`. Safe to re-run any time — your `.env`, workspace and memory are never touched.

### The `systemc` Command
| Command | What it does |
|---------|-------------|
| `systemc` | open the control panel (GUI) |
| `systemc tui` | terminal setup panel (curses) |
| `systemc bot [args]` | run the bot directly (`python3 main.py [args]`) |
| `systemc update` | update to the latest release |

## Model Backends

| Backend | `.env` Config |
|---------|--------------|
| Local Ollama (default) | `AGENT_MODEL=qwen2.5` |
| Ollama Cloud | `OLLAMA_MODE=cloud` + `OLLAMA_API_KEY=…` |
| NVIDIA NIM | `AGENT_PROVIDER=nim` + `NVIDIA_NIM_API_KEY=nvapi-…` |
| Anthropic | `AGENT_PROVIDER=anthropic` + `ANTHROPIC_API_KEY=…` |

The graphical Setup tab can do all of this without touching `.env`.

## Integrations

Integrations are drop-in tool packs for the agent. Drop a Python file in `integrations/`, add its name to `INTEGRATIONS` in `.env`, restart, and the agent gets its tools.

- [Writing integrations](../integrations/README.md) — quick start guide in the integrations folder
- [Full integration guide](INTEGRATIONS.md) — complete documentation

## Current Release

**v2.1.0** (Stable) — [Release Notes](CHANGELOG.md#v210---2026-12-09-stable-release)

Key new feature: **Multi-line text boxes** for integration settings (new `multiline` field type).

## Links

- **GitHub:** https://github.com/TheRealHyperno/systemcontrol-agent
- **Releases:** https://github.com/TheRealHyperno/systemcontrol-agent/releases
- **Issues:** https://github.com/TheRealHyperno/systemcontrol-agent/issues