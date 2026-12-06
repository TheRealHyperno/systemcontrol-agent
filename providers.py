"""
Two backends, one interface. The agent loop only speaks this common format:

  user message:      {"role": "user", "content": "text"}
  assistant message:  {"role": "assistant", "content": "text or None",
                        "tool_calls": [{"id", "name", "input"}]}   # tool_calls may be []
  tool result:        {"role": "tool", "tool_call_id", "name", "content": "text"}

Each provider converts this to/from whatever shape its API actually wants.
"""

import os
import re
import sys
import json
import time
import uuid
import threading
import urllib.request
import urllib.error

OLLAMA_LOCAL_HOST = "http://localhost:11434"
OLLAMA_CLOUD_HOST = "https://ollama.com"

# NVIDIA NIM: OpenAI-compatible API hosted by NVIDIA (build.nvidia.com), or a
# self-hosted NIM container (point NVIDIA_NIM_HOST at it, e.g. http://localhost:8000/v1).
NIM_HOST = "https://integrate.api.nvidia.com/v1"
NIM_DEFAULT_MODEL = "meta/llama-3.3-70b-instruct"
_NIM_PROVIDERS = ("nvidia", "nim", "nvidia_nim")   # accepted AGENT_PROVIDER values


def is_nim_provider(kind: str) -> bool:
    return (kind or "").strip().lower().replace("-", "_") in _NIM_PROVIDERS


def collect_api_keys(src=None) -> list[str]:
    """All Ollama Cloud API keys, in priority order, de-duplicated.

    OLLAMA_API_KEY   the primary key
    OLLAMA_API_KEYS  more keys, separated by commas / spaces / newlines
    """
    src = os.environ if src is None else src
    keys: list[str] = []
    for chunk in (src.get("OLLAMA_API_KEY", ""), src.get("OLLAMA_API_KEYS", "")):
        for k in re.split(r"[,\s;]+", chunk or ""):
            if k and k not in keys:
                keys.append(k)
    return keys


def ollama_settings() -> dict:
    """
    Work out where to talk to Ollama, from env vars:

      OLLAMA_MODE      local | cloud   (optional; inferred if missing)
      OLLAMA_HOST      custom host     (default: localhost, or ollama.com in cloud mode)
      OLLAMA_API_KEY   key from https://ollama.com/settings/keys (cloud only)
      OLLAMA_API_KEYS  extra keys, comma-separated — used as fallbacks, in order

    Returns {"mode", "host", "api_key" (first key), "api_keys" (all keys)}.
    """
    api_keys = collect_api_keys()
    host = os.environ.get("OLLAMA_HOST", "").strip().rstrip("/")
    mode = os.environ.get("OLLAMA_MODE", "").strip().lower()
    if mode not in ("local", "cloud"):
        # Infer: a key + (no host or an ollama.com host) means cloud
        mode = "cloud" if api_keys and (not host or "ollama.com" in host) else "local"
    if mode == "cloud":
        host = host if host and "localhost" not in host and "127.0.0.1" not in host else OLLAMA_CLOUD_HOST
    else:
        host = host or OLLAMA_LOCAL_HOST
        api_keys = []  # never send a cloud key to a local server
    return {"mode": mode, "host": host, "api_key": api_keys[0] if api_keys else "", "api_keys": api_keys}


def collect_nim_api_keys(src=None) -> list[str]:
    """All NVIDIA NIM API keys, in priority order, de-duplicated.

    NVIDIA_NIM_API_KEY   the primary key (nvapi-..., from https://build.nvidia.com)
    NVIDIA_API_KEY       alias, also accepted as the primary key
    NVIDIA_NIM_API_KEYS  more keys, separated by commas / spaces / newlines
    """
    src = os.environ if src is None else src
    keys: list[str] = []
    for chunk in (src.get("NVIDIA_NIM_API_KEY", ""), src.get("NVIDIA_API_KEY", ""),
                  src.get("NVIDIA_NIM_API_KEYS", "")):
        for k in re.split(r"[,\s;]+", chunk or ""):
            if k and k not in keys:
                keys.append(k)
    return keys


def nim_settings() -> dict:
    """
    Work out where to talk to NVIDIA NIM, from env vars:

      NVIDIA_NIM_HOST    custom host (default: https://integrate.api.nvidia.com/v1;
                         point it at a self-hosted NIM container to use that instead)
      NVIDIA_NIM_API_KEY key from https://build.nvidia.com (NVIDIA_API_KEY also works)
      NVIDIA_NIM_API_KEYS extra keys, comma-separated — used as fallbacks, in order

    Returns {"host", "api_key" (first key), "api_keys" (all keys)}.
    """
    api_keys = collect_nim_api_keys()
    host = os.environ.get("NVIDIA_NIM_HOST", "").strip().rstrip("/") or NIM_HOST
    return {"host": host, "api_key": api_keys[0] if api_keys else "", "api_keys": api_keys}


# ── API key pool: use keys in order, fall back when one fails ───────────────
# How long (seconds) a key is skipped after it fails with each HTTP status.
KEY_COOLDOWNS = {429: 15 * 60,      # usage / rate limit hit
                 402: 60 * 60,      # no usage included / out of credits
                 401: 24 * 3600,    # key rejected
                 403: 24 * 3600}
_KEY_REASONS = {429: "hit its usage limit (429)", 402: "has no usage left for this model (402)",
                401: "was rejected (401)", 403: "was rejected (403)"}


def _mask(key: str) -> str:
    return "…" + key[-4:] if len(key) > 4 else "…"


class KeyPool:
    """Priority-ordered API keys. The first key that isn't cooling down is used;
    when one fails (402/429/401/403) it's parked for a while and the next takes
    over. The primary key is picked up again automatically once its cooldown ends.
    Thread-safe (subagents call the model from several threads)."""

    def __init__(self, keys, kind: str = "ollama"):
        self.keys = list(keys)
        self.kind = kind                                 # "ollama" or "nim" — picks the wording
        self._until: dict[int, tuple[float, int]] = {}   # idx -> (retry_at, http_code)
        self._lock = threading.Lock()
        self._notices: list[str] = []

    def acquire(self):
        now = time.time()
        with self._lock:
            for i, k in enumerate(self.keys):
                u = self._until.get(i)
                if not u or u[0] <= now:
                    return i, k
        return None

    def mark_ok(self, idx: int):
        with self._lock:
            self._until.pop(idx, None)

    def mark_bad(self, idx: int, code: int):
        now = time.time()
        with self._lock:
            cur = self._until.get(idx)
            if cur and cur[0] > now:
                return                      # another thread already parked this key
            self._until[idx] = (now + KEY_COOLDOWNS.get(code, 900), code)
            nxt = next((j for j in range(len(self.keys))
                        if j != idx and not (self._until.get(j) and self._until[j][0] > now)), None)
            why = _KEY_REASONS.get(code, f"failed (HTTP {code})")
            if nxt is not None:
                msg = (f"🔑 API key #{idx + 1} ({_mask(self.keys[idx])}) {why} — "
                       f"switching to key #{nxt + 1} ({_mask(self.keys[nxt])}).")
                self._notices.append(msg)
            else:
                msg = f"🔑 API key #{idx + 1} ({_mask(self.keys[idx])}) {why}. No other keys available."
            print(f"[{'ollama' if self.kind == 'ollama' else 'nvidia nim'}] {msg}", flush=True)

    def drain_notices(self) -> list[str]:
        with self._lock:
            out, self._notices = self._notices, []
        return out

    def exhausted_message(self, host: str, model: str) -> str:
        now = time.time()
        with self._lock:
            state = dict(self._until)
        if len(self.keys) == 1:
            code = state.get(0, (0, 0))[1]
            return (_explain_nim_failure(code, "", host, model) if self.kind == "nim"
                    else _explain_key_failure(code, host, model))
        parts = []
        for i, k in enumerate(self.keys):
            u = state.get(i)
            if u:
                mins = max(1, int((u[0] - now) / 60))
                parts.append(f"#{i + 1} ({_mask(k)}) HTTP {u[1]}, retry in ~{mins} min")
        if self.kind == "nim":
            return (f"All {len(self.keys)} NVIDIA NIM API keys are unavailable right now: "
                    + "; ".join(parts) +
                    f". Get another key at https://build.nvidia.com, or pick a model your "
                    f"usage covers ('{model}' may not be).")
        return (f"All {len(self.keys)} Ollama API keys are unavailable right now: " + "; ".join(parts) +
                f". Add credits or another key at https://ollama.com/settings/keys, "
                f"or pick a model included in your plan ('{model}' may not be).")


def _explain_key_failure(code: int, host: str, model: str) -> str:
    if code in (401, 403):
        return (f"{host} rejected the API key (HTTP {code}). "
                "Check your key — keys live at https://ollama.com/settings/keys")
    if code == 402:
        return (f"'{model}' isn't included in your free Ollama Cloud usage (HTTP 402). "
                "Pick another model (🔎 Fetch available models), add another API key, or add "
                "usage credits / upgrade at https://ollama.com/settings")
    if code == 429:
        return ("Ollama Cloud usage limit reached (HTTP 429). Wait a bit, use another model or "
                "another API key, or upgrade at https://ollama.com/upgrade")
    return f"Ollama request failed (HTTP {code})"


_POOL: "KeyPool | None" = None
_POOL_LOCK = threading.Lock()


def _get_pool(keys, kind: str = "ollama") -> KeyPool:
    """One pool shared by the main agent and its subagents, so a failed key is
    skipped everywhere. Rebuilt only if the list of keys (or provider kind) changes."""
    global _POOL
    with _POOL_LOCK:
        if _POOL is None or _POOL.keys != list(keys) or _POOL.kind != kind:
            _POOL = KeyPool(keys, kind=kind)
        return _POOL


def drain_key_notices() -> list[str]:
    """Chat-ready messages about key switches since the last call (used by agent.py)."""
    return _POOL.drain_notices() if _POOL else []


def list_ollama_models(host: str = "", api_key: str = "", timeout: float = 15.0) -> list[str]:
    """
    Ask an Ollama server which model IDs it offers (GET /api/tags).
    Works for a local server and for Ollama Cloud (pass the API key).
    Raises RuntimeError with a human-readable message on failure.
    """
    host = (host or OLLAMA_CLOUD_HOST).rstrip("/")
    req = urllib.request.Request(f"{host}/api/tags")
    if api_key:
        req.add_header("Authorization", f"Bearer {api_key}")
    try:
        with urllib.request.urlopen(req, timeout=timeout) as r:
            data = json.loads(r.read().decode("utf-8"))
    except urllib.error.HTTPError as e:
        if e.code in (401, 403):
            raise RuntimeError(f"{host} rejected the API key (HTTP {e.code}). "
                               "Create one at https://ollama.com/settings/keys") from e
        raise RuntimeError(f"{host} returned HTTP {e.code}") from e
    except Exception as e:
        raise RuntimeError(f"Couldn't reach {host}: {e}") from e
    names = [m.get("model") or m.get("name") for m in data.get("models", [])]
    return sorted(n for n in names if n)


def list_nim_models(api_key: str, host: str = "", timeout: float = 15.0) -> list[str]:
    """
    Ask NVIDIA NIM which model IDs it offers (GET /models — OpenAI-compatible).
    Works for the hosted API (build.nvidia.com key) and self-hosted NIM containers.
    Raises RuntimeError with a human-readable message on failure.
    """
    host = (host or NIM_HOST).rstrip("/")
    req = urllib.request.Request(f"{host}/models")
    if api_key:
        req.add_header("Authorization", f"Bearer {api_key}")
    try:
        with urllib.request.urlopen(req, timeout=timeout) as r:
            data = json.loads(r.read().decode("utf-8"))
    except urllib.error.HTTPError as e:
        if e.code in (401, 403):
            raise RuntimeError(f"{host} rejected the API key (HTTP {e.code}). "
                               "Get a key at https://build.nvidia.com (it starts with 'nvapi-')") from e
        raise RuntimeError(f"{host} returned HTTP {e.code}") from e
    except Exception as e:
        raise RuntimeError(f"Couldn't reach {host}: {e}") from e
    ids = [m.get("id") for m in data.get("data", [])]
    return sorted(i for i in ids if i)


def _cloud_model_id(model: str) -> str:
    """The hosted API (ollama.com) uses plain IDs like 'gpt-oss:120b'; the
    '-cloud' / ':cloud' suffix is only for cloud models run via a local server."""
    for suffix in ("-cloud", ":cloud"):
        if model.endswith(suffix):
            return model[: -len(suffix)]
    return model


def _to_openai_tool_schema(schema: dict) -> dict:
    return {
        "type": "function",
        "function": {
            "name": schema["name"],
            "description": schema.get("description", ""),
            "parameters": schema.get("input_schema", {"type": "object", "properties": {}}),
        },
    }


class NimHTTPError(Exception):
    """An HTTP error from a NVIDIA NIM call, with the status code kept on it."""

    def __init__(self, code: int, detail: str = ""):
        super().__init__(f"HTTP {code}: {detail}")
        self.code = code
        self.detail = detail


def _explain_nim_failure(code: int, detail: str, host: str, model: str) -> str:
    if code in (401, 403):
        return (f"{host} rejected the API key (HTTP {code}). "
                "Check NVIDIA_NIM_API_KEY — keys live at https://build.nvidia.com")
    if code == 402:
        return (f"'{model}' isn't available for your NVIDIA NIM usage (HTTP {code}). "
                "Pick another model (🔎 Fetch available models) or add credits.")
    if code == 429:
        return ("NVIDIA NIM usage limit reached (HTTP 429). Wait a bit, use another model "
                "or another API key.")
    return f"NVIDIA NIM request failed (HTTP {code})" + (f": {detail}" if detail else "")


class AnthropicProvider:
    def __init__(self, model: str, api_key: str, system_prompt: str):
        import anthropic
        self.client = anthropic.Anthropic(api_key=api_key)
        self.model = model
        self.system_prompt = system_prompt

    def _to_native(self, history: list) -> list:
        native = []
        for m in history:
            if m["role"] == "user":
                native.append({"role": "user", "content": m["content"]})
            elif m["role"] == "assistant":
                blocks = []
                if m.get("content"):
                    blocks.append({"type": "text", "text": m["content"]})
                for tc in m.get("tool_calls", []):
                    blocks.append(
                        {
                            "type": "tool_use",
                            "id": tc["id"],
                            "name": tc["name"],
                            "input": tc["input"],
                        }
                    )
                native.append({"role": "assistant", "content": blocks})
            elif m["role"] == "tool":
                native.append(
                    {
                        "role": "user",
                        "content": [
                            {
                                "type": "tool_result",
                                "tool_use_id": m["tool_call_id"],
                                "content": m["content"],
                            }
                        ],
                    }
                )
        return native

    def step(self, history: list, tool_schemas: list) -> dict:
        resp = self.client.messages.create(
            model=self.model,
            max_tokens=1500,
            system=self.system_prompt,
            tools=tool_schemas,
            messages=self._to_native(history),
        )
        text = "".join(b.text for b in resp.content if b.type == "text").strip() or None
        tool_calls = [
            {"id": b.id, "name": b.name, "input": b.input}
            for b in resp.content
            if b.type == "tool_use"
        ]
        return {"role": "assistant", "content": text, "tool_calls": tool_calls}


class OllamaProvider:
    """Talks to Ollama — a local server, or Ollama Cloud (https://ollama.com)
    with one or more API keys (tried in order; see KeyPool). Needs a model that
    supports tool calling (e.g. llama3.1, qwen3, gpt-oss, mistral-nemo, ...)."""

    def __init__(self, model: str, host: str, system_prompt: str,
                 api_key: str = "", api_keys: "list[str] | None" = None):
        import ollama
        self._ollama = ollama
        self.host = host
        keys = list(api_keys) if api_keys else ([api_key] if api_key else [])
        self.keys = keys
        self.is_cloud = bool(keys)
        self.pool = _get_pool(keys) if keys else None
        self._clients: dict = {}
        self._clients_lock = threading.Lock()
        self.client = self._client_for(keys[0] if keys else "")   # kept for compatibility
        self.model = _cloud_model_id(model) if keys else model
        self.system_prompt = system_prompt

    def _client_for(self, key: str):
        with self._clients_lock:
            if key not in self._clients:
                headers = {"Authorization": f"Bearer {key}"} if key else None
                self._clients[key] = self._ollama.Client(host=self.host, headers=headers, timeout=240)
            return self._clients[key]

    def _to_native(self, history: list) -> list:
        native = [{"role": "system", "content": self.system_prompt}]
        for m in history:
            if m["role"] == "user":
                native.append({"role": "user", "content": m["content"]})
            elif m["role"] == "assistant":
                msg = {"role": "assistant", "content": m.get("content") or ""}
                if m.get("tool_calls"):
                    msg["tool_calls"] = [
                        {"function": {"name": tc["name"], "arguments": tc["input"]}}
                        for tc in m["tool_calls"]
                    ]
                native.append(msg)
            elif m["role"] == "tool":
                native.append(
                    {"role": "tool", "content": m["content"], "name": m["name"]}
                )
        return native

    def step(self, history: list, tool_schemas: list) -> dict:
        oa_tools = [_to_openai_tool_schema(s) for s in tool_schemas]
        messages = self._to_native(history)
        while True:
            idx, key = None, ""
            if self.pool:
                slot = self.pool.acquire()
                if slot is None:
                    raise RuntimeError(self.pool.exhausted_message(self.host, self.model))
                idx, key = slot
            try:
                resp = self._client_for(key).chat(model=self.model, messages=messages, tools=oa_tools)
                if self.pool:
                    self.pool.mark_ok(idx)
                break
            except self._ollama.ResponseError as e:
                code = getattr(e, "status_code", None)
                if self.pool and code in KEY_COOLDOWNS:
                    self.pool.mark_bad(idx, code)   # park this key; loop picks the next one
                    continue
                if code == 404:
                    raise RuntimeError(
                        f"Model '{self.model}' not found on {self.host}. "
                        "List valid IDs with:  python providers.py models"
                    ) from e
                raise
            except ConnectionError as e:
                raise RuntimeError(f"Couldn't connect to Ollama at {self.host}: {e}") from e
        msg = resp["message"]
        text = (msg.get("content") or "").strip() or None
        tool_calls = []
        for tc in msg.get("tool_calls") or []:
            fn = tc["function"]
            tool_calls.append(
                {
                    "id": tc.get("id") or f"call_{uuid.uuid4().hex[:8]}",
                    "name": fn["name"],
                    "input": fn.get("arguments") or {},
                }
            )
        return {"role": "assistant", "content": text, "tool_calls": tool_calls}


class NvidiaNimProvider:
    """Talks to NVIDIA NIM (https://build.nvidia.com, or a self-hosted NIM container).
    OpenAI-compatible /chat/completions over plain urllib — no extra dependency.
    Needs a model that supports tool calling (e.g. meta/llama-3.3-70b-instruct,
    qwen/qwen2.5-coder-32b-instruct, nvidia/llama-3.3-nemotron-super-49b-v1, ...).
    One or more API keys (tried in order; see KeyPool)."""

    def __init__(self, model: str, system_prompt: str, api_key: str = "",
                 host: str = "", api_keys: "list[str] | None" = None, timeout: float = 240.0):
        self.model = model
        self.system_prompt = system_prompt
        self.host = (host or NIM_HOST).rstrip("/")
        self.timeout = timeout
        self.keys = list(api_keys) if api_keys else ([api_key] if api_key else [])
        if not self.keys:
            raise RuntimeError("NVIDIA NIM needs an API key (NVIDIA_NIM_API_KEY, "
                               "free at https://build.nvidia.com — it starts with 'nvapi-')")
        self.pool = _get_pool(self.keys, kind="nim")

    def _to_native(self, history: list) -> list:
        native = [{"role": "system", "content": self.system_prompt}]
        for m in history:
            if m["role"] == "user":
                native.append({"role": "user", "content": m["content"]})
            elif m["role"] == "assistant":
                msg = {"role": "assistant", "content": m.get("content")}
                if m.get("tool_calls"):
                    msg["tool_calls"] = [
                        {"id": tc["id"], "type": "function",
                         "function": {"name": tc["name"],
                                      "arguments": json.dumps(tc.get("input") or {})}}
                        for tc in m["tool_calls"]
                    ]
                native.append(msg)
            elif m["role"] == "tool":
                native.append(
                    {"role": "tool", "tool_call_id": m["tool_call_id"], "content": m["content"]}
                )
        return native

    def _request(self, key: str, body: dict) -> dict:
        """One POST to /chat/completions. Raises NimHTTPError(code, detail) on HTTP errors."""
        req = urllib.request.Request(
            f"{self.host}/chat/completions",
            data=json.dumps(body).encode("utf-8"),
            headers={"Authorization": f"Bearer {key}", "Content-Type": "application/json"},
            method="POST",
        )
        try:
            with urllib.request.urlopen(req, timeout=self.timeout) as r:
                return json.loads(r.read().decode("utf-8"))
        except urllib.error.HTTPError as e:
            detail = ""
            try:
                payload = json.loads(e.read().decode("utf-8"))
                err = payload.get("error")
                if isinstance(err, dict):
                    detail = err.get("message") or ""
                detail = detail or (err if isinstance(err, str) else "") \
                    or str(payload.get("detail") or "")
            except Exception:
                pass
            raise NimHTTPError(e.code, detail) from e

    def step(self, history: list, tool_schemas: list) -> dict:
        body = {
            "model": self.model,
            "messages": self._to_native(history),
            "max_tokens": int(os.environ.get("NIM_MAX_TOKENS", "4096") or 4096),
        }
        if tool_schemas:
            body["tools"] = [_to_openai_tool_schema(s) for s in tool_schemas]
        messages = body["messages"]
        while True:
            slot = self.pool.acquire()
            if slot is None:
                raise RuntimeError(self.pool.exhausted_message(self.host, self.model))
            idx, key = slot
            try:
                resp = self._request(key, body)
                self.pool.mark_ok(idx)
                break
            except NimHTTPError as e:
                if e.code in KEY_COOLDOWNS:
                    self.pool.mark_bad(idx, e.code)   # park this key; loop picks the next one
                    continue
                if e.code == 404:
                    raise RuntimeError(
                        f"Model '{self.model}' not found on {self.host}. "
                        "List valid IDs with:  python providers.py models"
                    ) from e
                raise RuntimeError(_explain_nim_failure(e.code, e.detail, self.host, self.model)) from e
            except Exception as e:
                raise RuntimeError(f"Couldn't reach {self.host}: {e}") from e
        msg = (resp.get("choices") or [{}])[0].get("message") or {}
        text = (msg.get("content") or "").strip() or None
        tool_calls = []
        for tc in msg.get("tool_calls") or []:
            fn = tc.get("function") or {}
            raw = fn.get("arguments")
            if isinstance(raw, str):                       # NIM sends arguments as JSON text
                try:
                    raw = json.loads(raw)
                except ValueError:
                    raw = {}
            tool_calls.append(
                {
                    "id": tc.get("id") or f"call_{uuid.uuid4().hex[:8]}",
                    "name": fn.get("name") or "",
                    "input": raw or {},
                }
            )
        return {"role": "assistant", "content": text, "tool_calls": tool_calls}


def build_provider(system_prompt: str, model: str | None = None):
    """AGENT_PROVIDER=ollama (default; local or Ollama Cloud), nvidia/nim (NVIDIA NIM)
    or anthropic, picked via env vars."""
    kind = os.environ.get("AGENT_PROVIDER", "ollama").lower()
    if kind == "anthropic":
        return AnthropicProvider(
            model=model or os.environ.get("AGENT_MODEL", "claude-sonnet-4-6"),
            api_key=os.environ["ANTHROPIC_API_KEY"],
            system_prompt=system_prompt,
        )
    if is_nim_provider(kind):
        cfg = nim_settings()
        if not cfg["api_keys"]:
            raise RuntimeError("NVIDIA NIM mode needs NVIDIA_NIM_API_KEY "
                               "(get a free key at https://build.nvidia.com — it starts with 'nvapi-')")
        return NvidiaNimProvider(
            model=model or os.environ.get("AGENT_MODEL", NIM_DEFAULT_MODEL),
            api_keys=cfg["api_keys"],
            host=cfg["host"],
            system_prompt=system_prompt,
        )
    cfg = ollama_settings()
    if cfg["mode"] == "cloud" and not cfg["api_keys"]:
        raise RuntimeError("Ollama Cloud mode needs OLLAMA_API_KEY (or OLLAMA_API_KEYS) "
                           "(create one at https://ollama.com/settings/keys)")
    return OllamaProvider(
        model=model or os.environ.get("AGENT_MODEL", "llama3.2"),
        host=cfg["host"],
        system_prompt=system_prompt,
        api_keys=cfg["api_keys"],
    )


def _print_ollama_models() -> None:
    cfg = ollama_settings()
    print(f"[{cfg['mode']}] {cfg['host']}")
    last_err = None
    for key in (cfg["api_keys"] or [""]):          # first key that works wins
        try:
            for name in list_ollama_models(cfg["host"], key):
                print(" ", name)
            last_err = None
            break
        except RuntimeError as e:
            last_err = e
    if last_err:
        print("Error:", last_err)
        sys.exit(1)


if __name__ == "__main__":
    # python providers.py models   -> print the model IDs your configured backend offers
    here = os.path.dirname(os.path.abspath(__file__))
    envp = os.path.join(here, ".env")
    if os.path.exists(envp):
        for line in open(envp):
            line = line.strip()
            if line and not line.startswith("#") and "=" in line:
                k, _, v = line.partition("=")
                os.environ.setdefault(k.strip(), v.strip())
    if len(sys.argv) > 1 and sys.argv[1] == "models":
        if is_nim_provider(os.environ.get("AGENT_PROVIDER", "ollama")):
            keys = collect_nim_api_keys()
            if not keys:
                print("Error: NVIDIA_NIM_API_KEY is not set "
                      "(get a free key at https://build.nvidia.com)")
                sys.exit(1)
            print(f"[nvidia nim] {nim_settings()['host']}")
            last_err = None
            for key in keys:                       # first key that works wins
                try:
                    for name in list_nim_models(key):
                        print(" ", name)
                    last_err = None
                    break
                except RuntimeError as e:
                    last_err = e
            if last_err:
                print("Error:", last_err)
                sys.exit(1)
        else:
            _print_ollama_models()
    else:
        print("usage: python providers.py models")
