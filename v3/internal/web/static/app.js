/* SystemC control panel app. Vanilla JS, no build step. */
"use strict";

const $ = (sel) => document.querySelector(sel);
const state = {
  token: localStorage.getItem("systemc_token") || "",
  view: "dashboard",
  es: null,          // EventSource
  chatSession: localStorage.getItem("systemc_chat_session") || "main",
  paused: false,
  config: null,
};

/* ── fetch wrapper ─────────────────────────────────────────────────────── */
async function api(path, options = {}) {
  const headers = Object.assign({}, options.headers || {});
  if (state.token) headers["Authorization"] = "Bearer " + state.token;
  if (options.body && typeof options.body !== "string") {
    headers["Content-Type"] = "application/json";
    options = Object.assign({}, options, { body: JSON.stringify(options.body) });
  }
  const resp = await fetch(path, Object.assign({}, options, { headers }));
  if (resp.status === 401) { showLogin(); throw new Error("unauthorized"); }
  const text = await resp.text();
  let data = null;
  try { data = text ? JSON.parse(text) : null; } catch { data = { raw: text }; }
  if (!resp.ok) throw new Error((data && data.error) || ("HTTP " + resp.status));
  return data;
}

/* ── login ─────────────────────────────────────────────────────────────── */
function showLogin() {
  $("#login").classList.remove("hidden");
  $("#app").classList.add("hidden");
}
async function tryLogin(token) {
  const resp = await fetch("/api/login", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ token }),
  });
  if (!resp.ok) throw new Error("bad token");
  state.token = token;
  localStorage.setItem("systemc_token", token);
  $("#login").classList.add("hidden");
  $("#app").classList.remove("hidden");
  boot();
}
$("#login-form").addEventListener("submit", async (e) => {
  e.preventDefault();
  try {
    await tryLogin($("#login-token").value.trim());
  } catch {
    $("#login-error").classList.remove("hidden");
  }
});

/* ── routing ───────────────────────────────────────────────────────────── */
const views = ["dashboard", "chat", "activity", "approvals", "sessions", "memory", "tools", "integrations", "config"];
function route() {
  const hash = (location.hash || "#/dashboard").replace("#/", "");
  const view = views.includes(hash) ? hash : "dashboard";
  state.view = view;
  document.querySelectorAll(".view").forEach((el) => el.classList.toggle("hidden", el.id !== "view-" + view));
  document.querySelectorAll(".sidebar a").forEach((a) => a.classList.toggle("active", a.dataset.view === view));
  const loaders = {
    dashboard: loadDashboard, chat: loadChat, activity: () => {}, approvals: loadApprovals,
    sessions: loadSessions, memory: loadMemory, tools: loadTools,
    integrations: loadIntegrations, config: loadConfig,
  };
  (loaders[view] || (() => {}))();
}
window.addEventListener("hashchange", route);

/* ── SSE live events ───────────────────────────────────────────────────── */
function connectEvents() {
  if (state.es) state.es.close();
  const es = new EventSource("/api/events" + (state.token ? "?token=" : ""));
  state.es = es;
  es.onopen = () => setConn(true, "live");
  es.onerror = () => setConn(false, "reconnecting…");
  es.onmessage = (m) => {
    if (!m.data) return;
    let ev;
    try { ev = JSON.parse(m.data); } catch { return; }
    handleEvent(ev);
  };
}
function setConn(live, label) {
  $("#conn-dot").className = "dot " + (live ? "live" : "dead");
  $("#conn-label").textContent = label;
}
function fmtTime(iso) {
  const d = iso ? new Date(iso) : new Date();
  return d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", second: "2-digit" });
}
function eventClass(type) {
  if (type === "turn_failed" || type === "error") return "err";
  if (type === "approval_requested" || type === "rate_limited" || type === "key_notice") return "warn";
  return "";
}
function describeEvent(ev) {
  const d = ev.data || {};
  switch (ev.type) {
    case "turn_started": return `${d.author || "someone"} → ${d.channel || ev.session_key || ""}`;
    case "assistant_done": return String(d.text || "").slice(0, 90);
    case "tool_started": return d.tool + (d.summary ? " — " + d.summary : "");
    case "tool_finished": return `${d.tool} done in ${(d.seconds || 0).toFixed(1)}s` + (d.error ? ` — ${d.error}` : "");
    case "approval_requested": return `[${d.risk}] ${d.tool}: ${d.summary || ""}`;
    case "approval_resolved": return `${d.id}: ${d.decision} (${d.decided_by || "?"})`;
    case "key_notice": case "rate_limited": return d.text || "";
    case "subagent_update": return d.finished || "";
    case "turn_finished": return `turn complete in ${(d.seconds || 0).toFixed(1)}s`;
    case "turn_failed": return d.error || "failed";
    case "platform_up": case "platform_down": return `${d.platform} ${ev.type === "platform_up" ? "up" : "down"}${d.addr ? " at " + d.addr : ""}`;
    case "log": return d.line || "";
    default: return JSON.stringify(d).slice(0, 120);
  }
}
function appendEvent(ev, logEl) {
  const row = document.createElement("div");
  row.className = "event " + eventClass(ev.type);
  row.innerHTML = `<span class="t">${fmtTime(ev.at)}</span><span class="type">${ev.type}</span><span class="what"></span>`;
  row.querySelector(".what").textContent = describeEvent(ev);
  logEl.prepend(row);
  while (logEl.children.length > 400) logEl.lastChild.remove();
}
function handleEvent(ev) {
  // activity feed
  if (state.view === "activity" && !state.paused) appendEvent(ev, $("#event-log"));
  // chat streaming
  if (ev.session_key === webKey(state.chatSession)) {
    if (ev.type === "assistant_delta") streamDelta(ev.data.text || "");
    if (ev.type === "tool_started") chatSystem("🔧 " + describeEvent(ev));
    if (ev.type === "tool_finished" && (ev.data.seconds || 0) > 1) chatSystem("🔧 " + describeEvent(ev));
    if (ev.type === "assistant_done" && ev.data.web) finishStream(ev.data.text || "");
    if (ev.type === "turn_finished" || ev.type === "turn_failed") endStream();
  }
  // approvals badge
  if (ev.type === "approval_requested" || ev.type === "approval_resolved") refreshBadge();
  if (state.view === "approvals" && ev.type.startsWith("approval")) loadApprovals();
}
async function refreshBadge() {
  try {
    const data = await api("/api/approvals");
    const badge = $("#approvals-badge");
    const n = (data.pending || []).length;
    badge.textContent = n;
    badge.classList.toggle("hidden", n === 0);
  } catch { /* offline */ }
}

/* ── dashboard ─────────────────────────────────────────────────────────── */
async function loadDashboard() {
  try {
    const s = await api("/api/status");
    $("#brand-version").textContent = "v" + s.version.split(" ")[0];
    const up = s.uptime_seconds, upStr = up > 86400 ? (up / 86400).toFixed(1) + "d" : (up / 3600).toFixed(1) + "h";
    $("#stat-grid").innerHTML = "";
    addStat("Uptime", upStr);
    addStat("Sessions", s.sessions);
    addStat("Tools", s.tools);
    addStat("Pending approvals", s.pending_approvals, s.pending_approvals > 0 ? "warn" : "ok");
    addStat("Workdir", `<code>${esc(s.workdir)}</code>`, "", true);
    $("#model-info").innerHTML =
      kv("Provider", s.provider) + kv("Model", `<code>${esc(s.model)}</code>`) +
      kv("Source", s.source) + kv("Identity", esc(s.identity_name || "SystemC"));
    const rl = s.rate_limit;
    if (rl && rl.enabled) {
      const cooling = rl.cooldown_until && new Date(rl.cooldown_until) > new Date();
      $("#rate-info").innerHTML =
        kv("Budget", rl.requests_per_minute + " req/min") +
        kv("Used this window", cooling ? "0 (cooling down)" : rl.used_this_window) +
        kv("Cooldown", cooling ? "until " + new Date(rl.cooldown_until).toLocaleTimeString() : "none");
    } else {
      $("#rate-info").textContent = "disabled";
    }
  } catch (e) { flash(e.message); }
}
function addStat(label, value, cls, raw) {
  const el = document.createElement("div");
  el.className = "stat";
  el.innerHTML = `<div class="label">${esc(label)}</div><div class="value ${cls || ""}"></div>`;
  if (raw) el.querySelector(".value").innerHTML = value;
  else el.querySelector(".value").textContent = value;
  $("#stat-grid").appendChild(el);
}
function kv(k, v) { return `<div class="k">${esc(k)}</div><div>${v}</div>`; }
function esc(s) { const d = document.createElement("div"); d.textContent = String(s ?? ""); return d.innerHTML; }
function flash(msg) { chatSystem(msg); }

/* ── chat ──────────────────────────────────────────────────────────────── */
function webSessionList() {
  const raw = JSON.parse(localStorage.getItem("systemc_web_sessions") || '["main"]');
  return raw.includes(state.chatSession) ? raw : [...raw, state.chatSession];
}
function webSessionKey(name) { return "web:" + name; }
function webKey(name) { return "web:" + name; }
async function loadChat() {
  const sel = $("#chat-session");
  sel.innerHTML = "";
  for (const name of webSessionList()) {
    const opt = document.createElement("option");
    opt.value = name; opt.textContent = name;
    if (name === state.chatSession) opt.selected = true;
    sel.appendChild(opt);
  }
  $("#chat-log").innerHTML = "";
  await renderChatHistory();
}
async function renderChatHistory() {
  const log = $("#chat-log");
  log.innerHTML = "";
  try {
    const data = await api("/api/sessions");
    const session = (data.sessions || []).find((s) => s.key === webKey(state.chatSession));
    if (session) chatSystem(`${session.turns} turn(s) in this session · last active ${new Date(session.last_active * 1000).toLocaleString()}`);
  } catch { /* fine */ }
}
function chatBubble(cls, text) {
  const el = document.createElement("div");
  el.className = "msg " + cls;
  el.textContent = text;
  $("#chat-log").appendChild(el);
  $("#chat-log").scrollTop = $("#chat-log").scrollHeight;
  return el;
}
function chatSystem(text) { chatBubble("system", text); }
let streamingEl = null, streamingText = "";
function streamDelta(text) {
  if (!streamingEl) { streamingEl = chatBubble("agent", ""); streamingText = ""; }
  streamingText += text;
  streamingEl.textContent = streamingText;
  $("#chat-log").scrollTop = $("#chat-log").scrollHeight;
}
function finishStream(text) {
  if (streamingEl && streamingText === text) { endStream(); return; }
  chatBubble("agent", text);
  endStream();
}
function endStream() { streamingEl = null; streamingText = ""; }
async function sendChat() {
  const input = $("#chat-input");
  const text = input.value.trim();
  if (!text) return;
  input.value = "";
  chatBubble("user", text);
  try {
    await api("/api/chat", { method: "POST", body: { text, session: state.chatSession } });
  } catch (e) { chatSystem("⚠️ " + e.message); }
}
$("#chat-send").addEventListener("click", sendChat);
$("#chat-input").addEventListener("keydown", (e) => {
  if (e.key === "Enter" && !e.shiftKey) { e.preventDefault(); sendChat(); }
});
$("#chat-session").addEventListener("change", (e) => {
  state.chatSession = e.target.value;
  localStorage.setItem("systemc_chat_session", state.chatSession);
  loadChat();
});
document.querySelector('[data-action="create-session"]').addEventListener("click", () => {
  const name = $("#new-session").value.trim().replace(/[^a-zA-Z0-9_-]/g, "");
  if (!name) return;
  const list = webSessionList();
  if (!list.includes(name)) { list.push(name); localStorage.setItem("systemc_web_sessions", JSON.stringify(list)); }
  state.chatSession = name;
  localStorage.setItem("systemc_chat_session", name);
  $("#new-session").value = "";
  loadChat();
});

/* ── activity ──────────────────────────────────────────────────────────── */
document.getElementById("activity-pause").addEventListener("change", (e) => { state.paused = e.target.checked; });
async function loadActivity() {
  const data = await api("/api/logs");
  const log = $("#event-log");
  log.innerHTML = "";
  for (const ev of (data.events || []).slice().reverse()) appendEvent(ev, log);
}

/* ── approvals ─────────────────────────────────────────────────────────── */
async function loadApprovals() {
  try {
    const data = await api("/api/approvals");
    const list = $("#pending-list");
    list.innerHTML = "";
    if (!(data.pending || []).length) list.innerHTML = '<div class="card hint">Nothing waiting. 🎉</div>';
    for (const p of data.pending || []) {
      const card = document.createElement("div");
      card.className = "card approval-card";
      card.innerHTML = `
        <div class="row"><span class="risk ${esc(p.risk)}">${esc(p.risk)}</span><strong>${esc(p.tool)}</strong>
          <span class="hint">${esc(p.session)} · ${fmtTime(new Date(p.created_at * 1000).toISOString())}</span></div>
        <div class="summary"></div>
        <div class="row">
          <button class="primary" data-approve>✅ Approve</button>
          <button class="danger" data-deny>❌ Deny</button>
        </div>`;
      card.querySelector(".summary").textContent = p.summary;
      card.querySelector("[data-approve]").addEventListener("click", () => decide(p.id, true));
      card.querySelector("[data-deny]").addEventListener("click", () => decide(p.id, false));
      list.appendChild(card);
    }
    const audit = await api("/api/approvals/audit?limit=30");
    const el = $("#approval-audit");
    if (!(audit.audit || []).length) { el.innerHTML = '<span class="hint">No decisions yet.</span>'; return; }
    el.innerHTML = "<table><tr><th>when</th><th>tool</th><th>decision</th><th>by</th><th>summary</th></tr>" +
      audit.audit.map((a) => `<tr><td>${fmtTime(new Date(a.created_at * 1000).toISOString())}</td>
        <td>${esc(a.tool)}</td><td>${esc(a.decision)}</td><td>${esc(a.source)}</td>
        <td>${esc(a.summary.slice(0, 80))}</td></tr>`).join("") + "</table>";
  } catch (e) { flash(e.message); }
}
async function decide(id, approved) {
  await api("/api/approvals/decide", { method: "POST", body: { id, approved } });
  loadApprovals();
  refreshBadge();
}

/* ── sessions ──────────────────────────────────────────────────────────── */
async function loadSessions() {
  try {
    const data = await api("/api/sessions");
    const el = $("#sessions-table");
    if (!(data.sessions || []).length) { el.innerHTML = '<div class="card hint">No sessions yet.</div>'; return; }
    el.innerHTML = '<div class="card"><table><tr><th>session</th><th>label</th><th>turns</th><th>last active</th><th>preview</th><th></th></tr>' +
      data.sessions.map((s) => `<tr>
        <td><code>${esc(s.key)}</code></td><td>${esc(s.label)}</td><td>${s.turns}</td>
        <td>${new Date(s.last_active * 1000).toLocaleString()}</td><td>${esc(s.preview)}</td>
        <td class="actions"><button class="danger" data-reset="${esc(s.key)}">Reset</button></td></tr>`).join("") + "</table></div>";
    el.querySelectorAll("[data-reset]").forEach((btn) =>
      btn.addEventListener("click", async () => {
        if (!confirm("Clear the conversation history of " + btn.dataset.reset + "?")) return;
        await api("/api/sessions/reset", { method: "POST", body: { key: btn.dataset.reset } });
        loadSessions();
      }));
  } catch (e) { flash(e.message); }
}

/* ── memory ────────────────────────────────────────────────────────────── */
async function loadMemory() {
  try {
    const data = await api("/api/memory");
    $("#memory-editor").value = data.long_term || "";
    const sel = $("#daily-select");
    sel.innerHTML = '<option value="">(choose a day)</option>' +
      (data.daily || []).map((d) => `<option>${esc(d)}</option>`).join("");
    $("#daily-view").textContent = "";
    sel.onchange = async () => {
      if (!sel.value) { $("#daily-view").textContent = ""; return; }
      const day = await api("/api/memory/daily?date=" + encodeURIComponent(sel.value));
      $("#daily-view").textContent = day.content || "(empty)";
    };
  } catch (e) { flash(e.message); }
}
document.querySelector('[data-action="save-memory"]').addEventListener("click", async () => {
  try {
    await api("/api/memory/long_term", { method: "PUT", body: { content: $("#memory-editor").value } });
    chatSystem("MEMORY.md saved.");
  } catch (e) { flash(e.message); }
});

/* ── tools ─────────────────────────────────────────────────────────────── */
async function loadTools() {
  try {
    const data = await api("/api/tools");
    const el = $("#tools-list");
    el.innerHTML = "";
    for (const t of data.tools || []) {
      const card = document.createElement("div");
      card.className = "card tool-card";
      card.innerHTML = `<span class="name">${esc(t.name)}</span><span class="desc">${esc(t.description)}</span>`;
      el.appendChild(card);
    }
  } catch (e) { flash(e.message); }
}

/* ── integrations ──────────────────────────────────────────────────────── */
async function loadIntegrations() {
  try {
    const data = await api("/api/integrations");
    const el = $("#integrations-list");
    el.innerHTML = "";
    if (!(data.packs || []).length) {
      el.innerHTML = '<div class="card hint">No integrations found. Drop a pack into <code>~/.config/systemc/integrations/&lt;name&gt;/integration.json</code>.</div>';
      return;
    }
    for (const p of data.packs || []) {
      const settings = (data.settings || {})[p.name] || {};
      const card = document.createElement("div");
      card.className = "card";
      card.innerHTML = `
        <div class="row" style="display:flex;gap:10px;align-items:center">
          <strong>${esc(p.title || p.name)}</strong>
          <span class="hint">${esc(p.description || "")}</span>
          <span class="hint">${p.tools} tool(s)</span>
          <label style="margin-left:auto"><input type="checkbox" data-enabled ${p.enabled ? "checked" : ""}> enabled</label>
        </div>
        ${p.error ? `<p class="error">${esc(p.error)}</p>` : ""}
        ${(p.fields || []).map((f) => `
          <div style="margin-top:8px">
            <label class="hint">${esc(f.label || f.key)}</label><br>
            <input data-setting="${esc(f.key)}" data-type="${esc(f.type)}" value="${esc(settings[f.key] ?? f.default ?? "")}" size="48">
          </div>`).join("")}
        <div style="margin-top:10px"><button data-save>Save</button></div>`;
      card.querySelector("[data-enabled]").addEventListener("change", async (e) => {
        await api("/api/integrations", { method: "PUT", body: { name: p.name, enabled: e.target.checked } });
        chatSystem("Integration " + p.name + (e.target.checked ? " enabled" : " disabled") + " — restart the daemon to apply.");
      });
      card.querySelector("[data-save]").addEventListener("click", async () => {
        const settingsOut = {};
        card.querySelectorAll("[data-setting]").forEach((inp) => { settingsOut[inp.dataset.setting] = inp.value; });
        await api("/api/integrations", { method: "PUT", body: { name: p.name, settings: settingsOut } });
        chatSystem("Settings saved for " + p.name + ".");
      });
      el.appendChild(card);
    }
  } catch (e) { flash(e.message); }
}

/* ── config ────────────────────────────────────────────────────────────── */
const CONFIG_SECTIONS = [
  ["identity", "Identity", ["name", "gender", "pronouns", "prompt_template", "casual_tone"]],
  ["agent", "Agent", ["model", "max_turns", "run_as_user", "allow_elevated", "show_commands_used", "show_tools_used"]],
  ["providers.rate_limit", "Local rate limit", ["enabled", "requests_per_minute", "cooldown_seconds", "max_wait_seconds"]],
  ["providers.ollama", "Ollama", ["mode", "host", "model", "api_keys"]],
  ["providers.nim", "NVIDIA NIM", ["enabled", "host", "model", "api_keys"]],
  ["providers.anthropic", "Anthropic", ["enabled", "api_key", "model"]],
  ["providers.openai", "OpenAI-compatible", ["enabled", "host", "api_key", "model"]],
  ["approvals", "Approvals", ["mode", "timeout_seconds"]],
  ["tools", "Tools", ["shell", "shell_elevated", "python", "web_search", "shell_timeout_seconds", "output_cap_chars"]],
  ["subagents", "Subagents", ["enabled", "model", "max_turns", "max_parallel", "timeout_seconds"]],
  ["discord", "Discord", ["enabled", "token", "mode", "wake_word", "allowed_channel_ids"]],
  ["stoat", "Stoat", ["enabled", "token", "api_base", "events_url", "allowed_channel_ids"]],
  ["web", "Web panel", ["enabled", "listen", "token"]],
  ["updater", "Updater", ["repo", "include_prerelease"]],
];
function cfgGet(path) {
  let node = state.config;
  for (const part of path.split(".")) node = node?.[part];
  return node;
}
async function loadConfig() {
  try {
    state.config = await api("/api/config");
    const form = $("#config-form");
    form.innerHTML = "";
    for (const [path, title, keys] of CONFIG_SECTIONS) {
      const section = document.createElement("div");
      section.className = "card config-section";
      section.innerHTML = `<h2>${esc(title)}</h2><div class="config-fields"></div>`;
      const fields = section.querySelector(".config-fields");
      for (const key of keys) {
        const value = cfgGet(path + "." + key);
        const label = document.createElement("label");
        label.textContent = key;
        const input = document.createElement("input");
        input.dataset.path = path + "." + key;
        if (typeof value === "boolean") {
          input.type = "checkbox";
          input.checked = value;
          const wrap = document.createElement("span");
          wrap.className = "config-row-bool";
          wrap.appendChild(input);
          fields.appendChild(label); fields.appendChild(wrap);
        } else {
          input.type = /token|api_key/i.test(key) ? "password" : "text";
          input.value = Array.isArray(value) ? value.join(",") : (value ?? "");
          fields.appendChild(label); fields.appendChild(input);
        }
      }
      form.appendChild(section);
    }
  } catch (e) { flash(e.message); }
}
document.querySelector('[data-action="save-config"]').addEventListener("click", async () => {
  const patch = {};
  document.querySelectorAll("#config-form input[data-path]").forEach((input) => {
    const path = input.dataset.path;
    let value;
    if (input.type === "checkbox") value = input.checked;
    else if (/api_keys|allowed_channel_ids/.test(path)) value = input.value.split(",").map((s) => s.trim()).filter(Boolean);
    else if (input.type === "number" || /^\d+$/.test(input.value)) value = input.value === "" ? "" : Number(input.value);
    else value = input.value;
    setPath(patch, path, value);
  });
  try {
    const result = await api("/api/config", { method: "PUT", body: patch });
    if (result.problems) chatSystem("⚠️ " + result.problems.join("; "));
    else chatSystem("Config saved. Some changes apply after restart.");
    loadConfig();
  } catch (e) { flash(e.message); }
});
function setPath(obj, path, value) {
  const parts = path.split(".");
  let node = obj;
  for (const part of parts.slice(0, -1)) {
    if (typeof node[part] !== "object" || node[part] === null) node[part] = {};
    node = node[part];
  }
  node[parts[parts.length - 1]] = value;
}

/* ── generic refresh buttons ───────────────────────────────────────────── */
const refreshActions = {
  "refresh-status": loadDashboard,
  "refresh-approvals": loadApprovals,
  "refresh-sessions": loadSessions,
  "refresh-tools": loadTools,
  "refresh-integrations": loadIntegrations,
};
document.querySelector('[data-action="stop-daemon"]').addEventListener("click", async () => {
  if (!confirm("Shut the SystemC daemon down? Chat frontends and the web panel stop with it.")) return;
  try {
    await api("/api/shutdown", { method: "POST" });
    chatSystem("Daemon stopping…");
    setConn(false, "stopped");
    if (state.es) state.es.close();
  } catch (e) { flash(e.message); }
});
for (const [action, fn] of Object.entries(refreshActions)) {
  const btn = document.querySelector(`[data-action="${action}"]`);
  if (btn) btn.addEventListener("click", fn);
}

/* ── boot ──────────────────────────────────────────────────────────────── */
// `systemc gui` may pass the token in the URL fragment (#token=…) —
// fragments never reach the server; consume and clear it.
(function consumeTokenFragment() {
  const m = location.hash.match(/#token=([A-Za-z0-9]+)/);
  if (m) {
    localStorage.setItem("systemc_token", m[1]);
    state.token = m[1];
    history.replaceState(null, "", location.pathname + location.search);
  }
})();
async function boot() {
  connectEvents();
  route();
  refreshBadge();
  // Periodic dashboard refresh while it is on screen.
  setInterval(() => { if (state.view === "dashboard") loadDashboard(); }, 15000);
  setInterval(refreshBadge, 20000);
}
if (state.token) {
  tryLogin(state.token).then(() => {}).catch(() => showLogin());
} else {
  showLogin();
}
