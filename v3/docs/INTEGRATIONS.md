# Integrations (v3)

Integrations extend the agent with new tools. In v3 they are **MCP tool
packs**: a folder with a manifest and an executable that speaks the [Model
Context Protocol](https://modelcontextprotocol.io) over stdio. That means:

- **Any language** — Python, Node, Go, Rust, a shell script wrapping a CLI…
- **The MCP ecosystem works out of the box** — any existing MCP stdio server
  (filesystem, git, databases, browsers…) drops in without modification
- **Sandboxed by process** — packs run as separate programs, not inside the
  daemon
- **Typed settings for free** — declare fields in the manifest and they show
  up as editable settings in the web panel and desktop panel

---

## Quick start

Drop a pack into an integrations directory and enable it:

```
~/.config/systemc/integrations/<name>/integration.json
~/.config/systemc/integrations/<name>/<your code>
```

```bash
# 1. copy the example
cp -r v3/examples/integrations/dice ~/.config/systemc/integrations/

# 2. enable it (name = the manifest's "name")
#    in config.toml:
#      [integrations]
#      enabled = ["dice"]
#    or in the web panel: Integrations → toggle → restart the daemon

# 3. restart the daemon; the startup log tells you it loaded:
#    [integrations] enabled: dice (1 tools)
```

The next turn gives the agent the pack's tools. The startup log, the web
panel and `GET /api/tools` all show what was loaded.

**Search order** (earlier wins on name conflicts):
1. `$SYSTEMC_INTEGRATIONS`
2. `~/.config/systemc/integrations/`
3. `<data>/<profile>/integrations/`

---

## The manifest

`integration.json` — everything is optional except `name` and `command`:

```jsonc
{
  "name": "dice",                       // required; used to enable + settings key
  "title": "Dice Roller",               // display name (defaults to name)
  "description": "Roll dice and flip coins",
  "version": "1.0.0",

  "command": ["python3", "server.py"],  // required; run inside the pack dir
                                        // can be ANY executable: node, ./binary,
                                        // npx -y @modelcontextprotocol/server-…

  "env": {                              // fixed environment for the process
    "SOME_VAR": "value"
  },

  "fields": [                           // typed settings → injected as env vars
    {
      "key": "DICE_DEFAULT_SIDES",      // must start with <NAME>_ (see below)
      "label": "Default sides",
      "type": "number",                 // text | secret | number | bool | choice | list
      "default": 6,
      "description": "Sides used when the model doesn't specify"
    }
  ],

  "prompt": "The dice integration rolls polyhedral dice. Use roll_dice …"
                                          // extra system-prompt text, only
                                          // included while the pack is enabled
}
```

The `tools` key is accepted for documentation but **ignored at runtime** —
tools come from the running process via MCP `tools/list`, so they can never
drift from the code.

### Settings

- Field keys must be `UPPER_SNAKE_CASE` and start with the pack's env prefix
  (upper-cased pack name + `_`). `dice` → `DICE_*`. Misdeclared keys are
  skipped and listed in `/api/integrations`.
- Values are stored in `config.toml` under `[integrations.settings.<name>]`,
  editable in the web panel (Integrations tab) and applied on daemon restart.
- Each field is injected into the pack process as an environment variable
  with that name. Missing settings fall back to the declared default.
- Types: `text`, `secret` (masked in UIs, stored as-is), `number`, `bool`
  (`true`/`false`), `choice` (needs `choices: [...]`), `list`
  (comma-separated).

### Prompt

Keep it short and behavioural: when the agent should use the tools, not what
they return (the schemas say that). It is injected into the system prompt
under `## Integration: <title>` while the pack is enabled.

---

## The protocol (what your code must do)

SystemC speaks the standard MCP stdio subset — newline-delimited JSON-RPC
2.0 on stdin/stdout:

1. **initialize** — SystemC sends `{"method":"initialize","params":{…}}`;
   reply with `protocolVersion`, `capabilities` and `serverInfo`.
2. SystemC sends the `notifications/initialized` notification (no reply).
3. **tools/list** — reply with `{"tools":[{"name","description","inputSchema"}]}`.
4. **tools/call** — called with `{"name","arguments"}`; reply with
   `{"content":[{"type":"text","text":"…"}],"isError":false}`. Text content
   that parses as JSON is passed through as a structured result; otherwise
   it arrives to the agent as `{"result": "…"}`.

Anything on **stderr** goes to the daemon's log — use it for your own
debugging, never for protocol traffic.

Minimal Python skeleton (the [dice example](../examples/integrations/dice/server.py)
is a complete working version):

```python
import json, sys

def send(msg): sys.stdout.write(json.dumps(msg) + "\n"); sys.stdout.flush()

for line in sys.stdin:
    req = json.loads(line)
    if req.get("method") == "initialize":
        send({"jsonrpc": "2.0", "id": req["id"], "result": {
            "protocolVersion": "2024-11-05", "capabilities": {"tools": {}},
            "serverInfo": {"name": "mine", "version": "1.0.0"}}})
    elif req.get("method") == "tools/list":
        send({"jsonrpc": "2.0", "id": req["id"], "result": {"tools": [...]}})
    elif req.get("method") == "tools/call":
        name, args = req["params"]["name"], req["params"].get("arguments") or {}
        result = {"content": [{"type": "text", "text": json.dumps(do_thing(name, args))}], "isError": False}
        send({"jsonrpc": "2.0", "id": req["id"], "result": result})
```

### Lifecycle

- The pack process is spawned on daemon start (first `tools/list` after
  `initialize`) and **reused for every call**.
- If it dies, the next call transparently respawns it — a crash in your pack
  never takes the daemon down.
- On daemon shutdown packs receive SIGKILL; don't rely on graceful cleanup.
- Startup failure (missing binary, protocol error, timeout) is reported in
  the log and in `/api/integrations`; the rest of the agent keeps working.

---

## Using existing MCP servers

Any stdio MCP server works — point `command` at it:

```jsonc
{
  "name": "filesystem",
  "title": "Filesystem (official MCP)",
  "command": ["npx", "-y", "@modelcontextprotocol/server-filesystem", "/srv/shared"]
}
```

For servers that need configuration via env (API keys, paths), declare
`fields` for them and reference them in `env`… but note: env values are
static strings. When a server needs the *setting value* in an argument,
wrap it in a two-line script that reads the env var and execs the server
with the right argv — or use a server that reads env directly (most do).

---

## Tools, approvals and security

- Integration tools go through the **same approval gate** as built-ins. The
  classifier only knows about built-in tool inputs, so integration tools
  default to "run without asking" — set a policy for anything dangerous:

  ```toml
  [approvals.policies]
  deploy_to_prod = "ask"     # every call asks the owner first
  list_staging = "allow"
  ```

- Author identity travels in the tool call context: the pack sees settings
  as env vars, but approval prompts show the calling chat session.
- A pack runs with the daemon's user account. Treat manifests you didn't
  write like programs you didn't write — because they are.

---

## Reference pack: dice

[`examples/integrations/dice/`](../examples/integrations/dice/) is complete
and tested (the integration test-suite runs it end-to-end): manifest with a
`number` field, ~90 lines of Python implementing the handshake, one tool
`roll_dice(sides)` that reads `DICE_DEFAULT_SIDES` from the environment.

## Troubleshooting

| Symptom | Where to look |
|---|---|
| Pack not discovered | File must be `integration.json` inside a folder in one of the search dirs |
| `bad manifest` | JSON syntax — the error is in `/api/integrations` and the startup log |
| `failed to start` | Run the `command` manually inside the pack dir; stderr is your friend |
| Tools missing from the agent | Pack must be in `[integrations] enabled`; restart the daemon after enabling |
| Tool returns `error` | `isError: true` results become `{"error": …}` to the model; check your pack's stderr in the daemon log |
| Settings changed but nothing happened | Settings are read at pack spawn — restart the daemon |

## Coming from v2?

v2's Python drop-ins (`integrations/<name>.py` with `TOOLS` + `handle`)
don't run in v3 — the plugin host they used is gone. The importer lists
them for manual porting. The port is usually mechanical: the `handle(ctx,
name, args)` body becomes your `tools/call` handler, `TOOLS` schemas move
into the code (they come from `tools/list` now), and `.env`-style settings
become manifest `fields`. `discord_admin` is the biggest one; it translates
to a pack speaking Discord's REST API directly.
