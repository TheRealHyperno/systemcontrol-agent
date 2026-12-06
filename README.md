# SystemC

A self-hosted Discord/Stoat bot with a personality: tool calling, approvals,
long-term memory, subagents, a curses TUI, a tkinter control panel, a web UI —
and your choice of model backend (local Ollama, Ollama Cloud, **NVIDIA NIM**,
or Anthropic).

## Install (one command)

```bash
curl -fsSL https://raw.githubusercontent.com/TheRealHyperno/systemcontrol-agent/main/install.sh | bash
```

That downloads the latest release, installs it to `~/.local/share/systemc`,
creates a venv with every dependency, and puts a `systemc` command in
`~/.local/bin`. Safe to re-run any time — your `.env`, workspace and memory
are never touched.

Options: `--dir`, `--bin`, `--system` (→ `/usr/local/bin`), `--main`
(install from the repo instead of the release), `--local` (install a folder
you already have), `--no-run`.

## The `systemc` command

| Command | What it does |
|---|---|
| `systemc` | open the control panel (GUI) |
| `systemc tui` | terminal setup panel (curses) |
| `systemc bot [args]` | run the bot directly (`python3 main.py [args]`) |
| `systemc update` | update to the latest release |

## Pick a model backend

| Backend | `.env` |
|---|---|
| Local Ollama (default) | `AGENT_MODEL=qwen2.5` |
| Ollama Cloud | `OLLAMA_MODE=cloud` + `OLLAMA_API_KEY=…` |
| NVIDIA NIM | `AGENT_PROVIDER=nim` + `NVIDIA_NIM_API_KEY=nvapi-…` |
| Anthropic | `AGENT_PROVIDER=anthropic` + `ANTHROPIC_API_KEY=…` |

The graphical Setup tab can do all of this without touching `.env`.

## Docs

- [`README_CONTROL_PANEL.md`](README_CONTROL_PANEL.md) — every tab, backends, keys
- [`API.md`](API.md) — the local web UI API
- [`INTEGRATIONS.md`](INTEGRATIONS.md) — integrations & the plugin browser
- [`WIRING_DOCUMENTATION.md`](WIRING_DOCUMENTATION.md) — profiles & multi-bot wiring

Releases: https://github.com/TheRealHyperno/systemcontrol-agent/releases
