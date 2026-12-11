# SystemC

A self-hosted personal AI agent for your computer: tool calling, approvals,
long-term memory, subagents — talking through Discord, Stoat, a web panel, a
terminal UI, or plain chat. Your choice of model backend (local Ollama,
Ollama Cloud, **NVIDIA NIM**, Anthropic, or any OpenAI-compatible endpoint).

**v3 is a ground-up rebuild in Go.** One static binary — no Python, no venv,
no dependencies. The v2 Python edition is kept below as the legacy edition.

## Install (one command)

```bash
curl -fsSL https://raw.githubusercontent.com/TheRealHyperno/systemcontrol-agent/main/install.sh | bash
```

That downloads the release binary for your platform, verifies its sha256,
and puts a `systemc` command in `~/.local/bin`. Safe to re-run any time —
your config, database, memory and workspace are never touched.

Windows: run [`install.bat`](install.bat). From source: `--main` (needs Go),
or `--local` to install a binary you already built. Coming from v2? Add
`--migrate` (or run `systemc import --from ~/.local/share/systemc`).

## The `systemc` Command

| Command | What it does |
|---|---|
| `systemc` | open the native desktop control panel (Gio app) |
| `systemc setup` | guided first-run (provider, tokens, rate limit) |
| `systemc run` | start the daemon (Discord/Stoat frontends + web panel) |
| `systemc panel` | the native desktop panel, explicitly |
| `systemc gui` | web panel in an app window (fallback; full config editor) |
| `systemc tui` | terminal control panel |
| `systemc chat` | chat with the agent in the terminal |
| `systemc stop` | stop the running daemon |
| `systemc update` | self-update (sha256-verified, atomic, rollback kept) |
| `systemc doctor` | check the installation |

## Highlights of v3

- **Local rate limit** — e.g. 39 req/min with a 10-minute cooldown, shared by
  the main agent and all subagents, surfaced in chat and on the dashboard
- **Real approval gate** — per-tool policies plus a destructive classifier
  covering shell *and* Python *and* outside-workspace writes; approvals can
  be answered from Discord reactions, Stoat yes/no, the web panel, the TUI,
  or the CLI — first answer wins, everything audit-logged
- **SQLite state** — sessions and the approval audit in one transactional
  database instead of scattered JSON files
- **MCP integrations** — tool packs in any language; off-the-shelf MCP
  servers drop straight in
- **Streaming everywhere** — the web panel and CLI show the reply as it is
  generated

Full details: [`v3/README.md`](v3/README.md).

## Building

```bash
cd v3
make          # vet + test + build
make release  # cross-compiled binaries + checksums.txt in dist/
```

## Documentation

### v3 (Go)

- [`v3/README.md`](v3/README.md) — architecture, config reference, integrations
- [`examples/integrations/dice/`](v3/examples/integrations/dice/) — a complete MCP tool pack in ~90 lines

### v2 (Python — legacy)

The Python edition still runs from this repo (`python3 main.py`) and its
docs live in [`docs/`](docs/):

- [`docs/README.md`](docs/README.md) — overview
- [`docs/README_CONTROL_PANEL.md`](docs/README_CONTROL_PANEL.md) — every tab, backends, keys
- [`docs/API.md`](docs/API.md) — the local web UI API
- [`docs/INTEGRATIONS.md`](docs/INTEGRATIONS.md) — integrations & the plugin browser
- [`docs/WIRING_DOCUMENTATION.md`](docs/WIRING_DOCUMENTATION.md) — profiles & multi-bot wiring
- [`docs/CHANGELOG.md`](docs/CHANGELOG.md) — release history

## Current Release

**v3.1.0 "Foundry"** — [Native desktop panel + documented integrations](https://github.com/TheRealHyperno/systemcontrol-agent/releases)

Releases: https://github.com/TheRealHyperno/systemcontrol-agent/releases
