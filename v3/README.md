# SystemC v3 — "Foundry"

A ground-up rebuild of SystemC in **Go**. One static binary runs the agent
engine, the Discord and Stoat frontends, a web control panel, a terminal UI,
the updater and the importer — no venv, no pip, no runtime dependencies.

```
 ┌────────────────────────── one systemc binary ──────────────────────────┐
 │                                                                        │
 │  engine ──── provider (Ollama / Cloud / NIM / OpenAI / Anthropic)      │
 │    │             │  local rate limit + API-key pool with cooldowns     │
 │    │                                                             │
 │    ├── tools ── shell(PTY) · elevated · python · files · web search    │
 │    │             chat I/O · remember · reset · spawn_subagent(s)       │
 │    │         ↕ approval gate (policy engine + destructive classifier)  │
 │    ├── integrations ── MCP-over-stdio tool packs (any language)        │
 │    ├── memory ── markdown (MEMORY.md + daily logs)                     │
 │    ├── sessions ── SQLite (state.db, transactional resets)             │
 │    └── bus ── live events → every surface                              │
 │                                                                        │
 │  frontends:  discord · stoat · web panel (SSE) · TUI · CLI chat        │
 └────────────────────────────────────────────────────────────────────────┘
```

## Why this is better than v2

| v2 (Python, 12.8k lines) | v3 (Go) |
|---|---|
| Config was env-var soup; profiles overwrote `os.environ` | One typed `config.toml`; every knob is an explicit struct field with a code-assigned default; `${VAR}` interpolation for secrets |
| 4 blocking provider classes, no streaming | One streaming `Provider` interface; OpenAI-compatible (NIM + any endpoint), native Ollama, native Anthropic |
| Key pool cooldowns (good!) | Kept, plus a **local rate limit**: e.g. 39 req/min → 10-minute cooldown, shared by main agent + subagents, surfaced in chat and on the dashboard |
| `run_python` **bypassed the approval gate entirely** | Every tool goes through a policy engine: per-tool policies + a destructive classifier applied to shell **and** python and outside-workspace writes |
| Approval answers raced via JSON files polled every second | One approval manager: Discord reactions, Stoat yes/no, web panel, TUI and CLI all race once; audit log in SQLite |
| `.history/*.json` + reset-marker files + caches | SQLite sessions: transactional, trimmed by budget, no marker races |
| Python drop-in integrations | MCP-stdio tool packs — write in **any language**; off-the-shelf MCP servers drop in; typed settings fields survive from v2 |
| tkinter panel (3.7k lines) + curses TUI + a broken web UI | One web panel (rebuilt: live SSE activity, chat with streaming, approvals, memory editor, config forms) + a Bubble Tea TUI + CLI chat |
| 531-line zip-overwrite updater | Self-update: release check, sha256 verify, atomic swap, one-command rollback |
| No tests | Unit tests for the rate limiter, key pool, classifier, sessions and the full engine turn loop |

## Install & quick start

```bash
# build (or download a release asset)
cd v3 && go build -o ~/.local/bin/systemc ./cmd/systemc

systemc setup          # guided first-run: provider, tokens, rate limit
systemc run            # start the daemon (web panel + chat platforms)
systemc gui            # open the web panel in your browser
systemc tui            # terminal panel (status / approvals / sessions / log)
systemc chat           # talk to the agent in this terminal
```

Coming from v2?

```bash
systemc import --from ~/.local/share/systemc
```

That converts `.env` → `config.toml`, `.profiles/*.json` → `profiles/*.toml`,
copies `.memory/` (still plain markdown) and imports `.history/*.json` into
SQLite. v2 Python integrations can't be ported automatically — the importer
lists them, and any MCP server is a drop-in replacement.

## Data layout

```
~/.config/systemc/
  config.toml              everything: identity, providers, tools, approvals,
  profiles/<id>.toml       per-profile overrides
  integrations/<name>/     MCP tool packs (integration.json + executable)
  active_profile
~/.local/share/systemc/
  default/
    state.db               sessions + approval audit (SQLite, WAL)
    memory/                MEMORY.md + daily/YYYY-MM-DD.md
    workspace/             the agent's working directory
```

Set `SYSTEMC_HOME` for a portable install (everything under one folder).

## The local rate limit

```toml
[providers.rate_limit]
enabled = true
requests_per_minute = 39    # 0 = unlimited
cooldown_seconds = 600      # pause this long when the budget is hit
max_wait_seconds = 30       # wait out cooldowns up to this long, else fail fast
```

Parallel subagents are exactly the burst that trips provider limits. The
limiter is shared by the main agent and every subagent, checked before each
model call, and reported on the dashboard and in `systemc doctor`. When the
budget is exhausted, model calls pause for the cooldown: short cooldowns are
waited out silently; long ones fail the turn with a clear
"cooling down until 12:34" so chat turns never hang.

## Approvals

- Modes: `ask` (default), `approve_all`, `deny_all`.
- Per-tool overrides: `[approvals.policies]` with `allow` / `ask` / `deny`.
- Shell and Python go through the destructive classifier; elevated (`sudo`)
  always asks; writes outside the workspace ask.
- Any surface can answer: Discord ✅/❌, Stoat yes/no, the web panel, the
  TUI (a/d keys), or the CLI prompt. First answer wins; every decision is
  audit-logged to SQLite.

## Integrations (MCP)

A pack is a folder with `integration.json` and an executable:

```json
{
  "name": "dice",
  "title": "Dice Roller",
  "command": ["python3", "server.py"],
  "prompt": "Use roll_dice for anything random.",
  "fields": [
    {"key": "DICE_DEFAULT_SIDES", "label": "Default sides", "type": "number", "default": 6}
  ],
  "tools": [ ... ]
}
```

The daemon speaks the MCP stdio protocol (`initialize` → `tools/list` →
`tools/call`) to the pack; declared fields become typed settings in the
panel, injected as environment variables. See
[`examples/integrations/dice/`](examples/integrations/dice/) — a complete
working pack in ~90 lines of Python. Any existing MCP stdio server works
without modification.

## Commands

| Command | What it does |
|---|---|
| `systemc` | open the native desktop control panel |
| `systemc run` | run the daemon (Discord/Stoat frontends + web panel) |
| `systemc panel` | the native desktop panel, explicitly |
| `systemc gui` | web panel in an app window (fallback; the full config editor) |
| `systemc stop` | stop the running daemon cleanly (also: the panel's Stop button) |
| `systemc chat` | chat with the agent in the terminal |
| `systemc tui` | terminal control panel |
| `systemc setup` | guided first-run setup |
| `systemc config path/show` | inspect the effective config |
| `systemc sessions list/reset` | manage conversation history |
| `systemc approvals` | show pending approval requests |
| `systemc models` | list your provider's model ids |
| `systemc update [--check/--pre/--rollback]` | self-update from GitHub releases |
| `systemc import --from <dir>` | migrate a v2 install |
| `systemc service install/uninstall/status` | systemd user unit (start at login) |
| `systemc doctor` | check config, provider reachability, frontends |

## The desktop panel (native)

`systemc panel` is a **real native app** — a Gio window, no HTML, no
browser. Dark themed, live (2s polling), with Dashboard / Approvals /
Sessions / Log views, and daemon Start/Stop controls. Bare `systemc` opens
it. It starts the daemon if it isn't running.

It ships as its own binary (`systemc-panel`) because native windows need
CGO on Linux/macOS, while the core daemon stays a dependency-free binary
that runs on headless servers. The installer fetches both when the platform
has a panel asset; `make panel` builds it locally.

`systemc gui` remains the web panel in an app window — it's the full config
editor (the native panel is the daily driver: watch it, approve, reset,
stop).

## Integrations

Tool packs are MCP-stdio servers in **any language** — manifest reference,
the protocol, a worked example and troubleshooting live in
[`docs/INTEGRATIONS.md`](docs/INTEGRATIONS.md). The
[example pack](examples/integrations/dice/) is complete and covered by the
test-suite.

## Development

```bash
go build ./...       # everything
go test ./...        # rate limiter, key pool, classifier, sessions, engine
go vet ./...
make                 # build + test
```

Layout: `cmd/systemc` (CLI), `internal/{config,llm,engine,tools,approvals,
session,memory,identity,integrations,bus,platform,frontend,web,tui,updater,
service,migrate,paths,version}`, `internal/web/static` (the panel), and
`examples/integrations/`.
