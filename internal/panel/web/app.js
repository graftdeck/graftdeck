"use strict";
// Graftdeck control panel. One page, hash routes: #/overview, #/sessions[/<id>[/<tab>]], #/devices, #/agents, #/xcodes,
// #/backends[/<name>], #/logs, #/settings. Everything comes from /api/* (same origin; the cookie set by ?t= logs in).

// ---------- helpers ----------
const $ = (s, el = document) => el.querySelector(s);
const esc = s => String(s ?? "").replace(/[&<>"']/g, c => ({"&":"&amp;","<":"&lt;",">":"&gt;","\"":"&quot;","'":"&#39;"}[c]));
const params = new URLSearchParams(location.search);
if (params.get("t")) { // first visit with the token: it is now a cookie; keep it out of the address bar
  fetch("/api/info?t=" + encodeURIComponent(params.get("t"))).finally(() => history.replaceState(null, "", location.pathname + location.hash));
}
async function api(path, opts = {}) {
  const o = {...opts, headers: {...(opts.headers || {})}};
  if (o.body && typeof o.body !== "string") { o.body = JSON.stringify(o.body); o.headers["Content-Type"] = "application/json"; }
  const t = params.get("t");
  const url = t && !document.cookie.includes("graftdeck") ? path + (path.includes("?") ? "&" : "?") + "t=" + encodeURIComponent(t) : path;
  const r = await fetch(url, o);
  const ct = r.headers.get("content-type") || "";
  const body = ct.includes("json") ? await r.json() : await r.text();
  if (!r.ok) throw new Error((body && body.error) || (typeof body === "string" ? body : r.statusText) || r.status);
  return body;
}
function toast(msg, kind = "") {
  const d = document.createElement("div"); d.className = kind; d.textContent = msg; $("#toast").appendChild(d);
  setTimeout(() => d.remove(), kind === "bad" ? 9000 : 4500);
}
const ago = t => { if (!t) return ""; const s = (Date.now() - new Date(t)) / 1000; if (s < 0) return "now";
  if (s < 60) return Math.round(s) + " s ago"; if (s < 3600) return Math.round(s / 60) + " min ago";
  if (s < 86400) return Math.round(s / 3600) + " h ago"; return Math.round(s / 86400) + " d ago"; };
const tm = t => t ? new Date(t).toLocaleTimeString() : "";
const dt = t => t ? new Date(t).toLocaleString() : "";
const dur = ms => ms == null ? "" : ms < 1000 ? ms + " ms" : ms < 120000 ? (ms / 1000).toFixed(1) + " s" : (ms / 60000).toFixed(1) + " min";
const mb = v => v == null ? "" : v >= 1024 ? (v / 1024).toFixed(1) + " GB" : Math.round(v) + " MB";
const stClass = s => ({ready:"ok", running:"ok", Booted:"ok", done:"ok", preparing:"warn", starting:"warn", closing:"warn",
  lost:"bad", failed:"bad", off:"", Shutdown:"", closed:""}[s] ?? "info");
const pill = (s, extra = "") => `<span class="pill ${stClass(s)}"><span class="dot"></span>${esc(s)}${extra}</span>`;
const icon = n => ({
  overview:'<path d="M3 13h8V3H3zM13 21h8V11h-8zM13 3v6h8V3zM3 21h8v-6H3z"/>',
  sessions:'<rect x="6" y="2" width="12" height="20" rx="3"/><path d="M11 18h2"/>',
  devices:'<rect x="2" y="4" width="13" height="16" rx="2"/><rect x="17" y="8" width="5" height="12" rx="1.5"/>',
  agents:'<circle cx="12" cy="8" r="4"/><path d="M4 21c1.5-4 4.5-6 8-6s6.5 2 8 6"/>',
  xcodes:'<path d="M14 3l7 7-11 11H3v-7z"/><path d="M12 5l7 7"/>',
  backends:'<rect x="3" y="3" width="18" height="7" rx="2"/><rect x="3" y="14" width="18" height="7" rx="2"/><path d="M7 6.5h.01M7 17.5h.01"/>',
  logs:'<path d="M4 5h16M4 10h16M4 15h10M4 20h7"/>',
  settings:'<circle cx="12" cy="12" r="3"/><path d="M19.4 15a1.7 1.7 0 0 0 .3 1.8l.1.1a2 2 0 1 1-2.8 2.8l-.1-.1a1.7 1.7 0 0 0-1.8-.3 1.7 1.7 0 0 0-1 1.5V21a2 2 0 1 1-4 0v-.1a1.7 1.7 0 0 0-1.1-1.5 1.7 1.7 0 0 0-1.8.3l-.1.1a2 2 0 1 1-2.8-2.8l.1-.1a1.7 1.7 0 0 0 .3-1.8 1.7 1.7 0 0 0-1.5-1H3a2 2 0 1 1 0-4h.1a1.7 1.7 0 0 0 1.5-1.1 1.7 1.7 0 0 0-.3-1.8l-.1-.1a2 2 0 1 1 2.8-2.8l.1.1a1.7 1.7 0 0 0 1.8.3H9a1.7 1.7 0 0 0 1-1.5V3a2 2 0 1 1 4 0v.1a1.7 1.7 0 0 0 1 1.5 1.7 1.7 0 0 0 1.8-.3l.1-.1a2 2 0 1 1 2.8 2.8l-.1.1a1.7 1.7 0 0 0-.3 1.8V9a1.7 1.7 0 0 0 1.5 1H21a2 2 0 1 1 0 4h-.1a1.7 1.7 0 0 0-1.5 1z"/>',
  play:'<path d="M7 4v16l13-8z"/>', camera:'<path d="M3 7h4l2-3h6l2 3h4v13H3z"/><circle cx="12" cy="13" r="4"/>',
  rec:'<circle cx="12" cy="12" r="7"/>', stop:'<rect x="6" y="6" width="12" height="12" rx="2"/>', x:'<path d="M6 6l12 12M18 6L6 18"/>',
  ext:'<path d="M14 4h6v6M20 4l-9 9M18 14v6H4V6h6"/>', plus:'<path d="M12 5v14M5 12h14"/>', refresh:'<path d="M20 11a8 8 0 1 0-2.3 5.7M20 4v7h-7"/>'
}[n] || "");
const svg = n => `<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round">${icon(n)}</svg>`;

// ---------- state ----------
const S = {info: null, timers: [], es: null, route: [], sessionsTab: "live"};
// every runs fn now and every ms; a failure shows in the top bar (the panel stopped, the token changed) instead of
// piling up in the console, and clears on the next success
function every(ms, fn) {
  const safe = async () => { try { await fn(); conn(null); } catch (e) { conn(e); } };
  safe(); S.timers.push(setInterval(safe, ms));
}
function conn(e) {
  const el = $("#conn"); if (!el) return;
  if (!e) { el.style.display = "none"; return; }
  const m = String(e.message || e);
  el.textContent = m.startsWith("unauthorized") ? "signed out: open the panel's link (with ?t=) again" : /fetch|network|refused/i.test(m) ? "Graftdeck is not answering" : m.slice(0, 120);
  el.style.display = "";
}
// the page's refresh interval comes from the configuration (panel.refresh)
const R = () => Math.max(1000, (S.info && S.info.refresh_ms) || 5000);
function clearPage() { S.timers.forEach(clearInterval); S.timers = []; if (S.es) { S.es.close(); S.es = null; } }
const PAGES = [["overview","Overview"],["sessions","Sessions"],["devices","Simulators"],["agents","Agents"],["xcodes","Xcode"],["backends","Backends"],["logs","Logs"],["settings","Settings"]];

// ---------- theme ----------
(function theme() {
  let t = null; try { t = localStorage.getItem("graftdeck-theme"); } catch (e) {}
  if (t) document.documentElement.dataset.theme = t;
  $("#themeBtn").onclick = () => {
    const cur = document.documentElement.dataset.theme || (matchMedia("(prefers-color-scheme: light)").matches ? "light" : "dark");
    const n = cur === "light" ? "dark" : "light"; document.documentElement.dataset.theme = n;
    try { localStorage.setItem("graftdeck-theme", n); } catch (e) {}
  };
})();

// ---------- chrome: nav, host meters, backend dots ----------
function renderNav() {
  const cur = S.route[0] || "overview";
  const live = S.info?.counts?.live ?? "";
  $("#nav").innerHTML = PAGES.map(([k, l]) => `<a href="#/${k}" class="${k === cur ? "on" : ""}">${svg(k)}${l}${k === "sessions" && live !== "" ? `<span class="cnt">${live}</span>` : ""}</a>`).join("");
}
function meter(el, label, pct, text) {
  el.innerHTML = `${label} <span class="bar"><i style="width:${Math.max(0, Math.min(100, pct || 0)).toFixed(0)}%"></i></span> ${text}`;
}
async function refreshInfo() {
  try {
    conn(null);
    S.info = await api("/api/info");
    const i = S.info;
    $("#brandName").textContent = i.name; $("#logo").textContent = (i.name || "a")[0];
    $("#brandVer").textContent = "v" + i.version; document.title = i.name + " · " + (PAGES.find(p => p[0] === (S.route[0] || "overview"))?.[1] || "");
    if (i.host) {
      const h = i.host;
      meter($("#mCPU"), "CPU", h.cpu_pct, h.cpu_pct.toFixed(0) + "%");
      meter($("#mMEM"), "RAM", h.mem_total_mb ? 100 * h.mem_used_mb / h.mem_total_mb : 0, mb(h.mem_used_mb) + "/" + mb(h.mem_total_mb));
      meter($("#mDISK"), "Disk", h.disk_total_gb ? 100 * (1 - h.disk_free_gb / h.disk_total_gb) : 0, h.disk_free_gb.toFixed(0) + " GB free");
    }
    $("#sideFoot").innerHTML = (i.backends || []).map(b => {
      const h = b.health || {}; const st = h.error ? "bad" : h.checked && h.checked !== "0001-01-01T00:00:00Z" ? "ok" : "warn";
      return `<div class="be" title="${esc(h.error || "")}"><span class="dot ${st}"></span>${esc(b.name)}${b.default ? ' <span class="muted">· default</span>' : ""}</div>`;
    }).join("") + `<div class="muted">${i.counts?.live ?? 0} live · ${i.counts?.total ?? 0} sessions</div>`;
    renderNav();
  } catch (e) { conn(e); }
}
setTimeout(function tick() { refreshInfo().finally(() => setTimeout(tick, R())); }, 5000);

// ---------- router ----------
function route() {
  clearPage();
  S.route = (location.hash.replace(/^#\/?/, "") || "overview").split("/").map(decodeURIComponent);
  const p = S.route[0];
  const title = PAGES.find(x => x[0] === p)?.[1] || "Overview";
  $("#title").textContent = title; $("#subtitle").textContent = "";
  renderNav();
  ({overview: pageOverview, sessions: pageSessions, devices: pageDevices, agents: pageAgents, xcodes: pageXcodes,
    backends: pageBackends, logs: pageLogs, settings: pageSettings}[p] || pageOverview)();
}
addEventListener("hashchange", route);
refreshInfo().then(route);

// ---------- overview ----------
function pageOverview() {
  $("#subtitle").textContent = "everything this installation runs";
  const pg = $("#page");
  pg.innerHTML = `<div class="grid g4" id="ovStats"></div>
    <div class="grid g2"><div class="card" id="ovBackends"><h2>Backends</h2></div><div class="card" id="ovHost"><h2>This machine</h2></div></div>
    <div class="grid g2"><div class="card" id="ovSessions"><h2>Live sessions<span class="sp"></span><button class="btn primary" id="ovNew">${svg("plus")}New session</button></h2></div>
    <div class="card" id="ovJobs"><h2>Recent actions</h2></div></div>`;
  $("#ovNew").onclick = newSessionDialog;
  every(R(), async () => {
    const i = S.info || await api("/api/info");
    const [live, devs, ag] = await Promise.all([api("/api/sessions?live=1"), api("/api/devices").catch(() => []), api("/api/agents").catch(() => ({}))]);
    const running = devs.flatMap(b => b.devices || []).filter(d => d.device.running).length;
    const total = devs.flatMap(b => b.devices || []).length;
    const hour = (ag.calls || []).filter(c => Date.now() - new Date(c.ts) < 3600e3).length;
    $("#ovStats").innerHTML = [
      [live.length, "live sessions", `${i.counts?.lost || 0} lost · ${i.counts?.total || 0} in history`],
      [`${running}/${total}`, "simulators running", "across " + (i.backends || []).length + " backend(s)"],
      [(ag.agents || []).length, "agents seen", hour + " device tool calls in the last hour"],
      [(i.backends || []).filter(b => !(b.health || {}).error).length + "/" + (i.backends || []).length, "backends healthy", (i.backends || []).map(b => b.name).join(", ")],
    ].map(([v, l, s]) => `<div class="card stat"><div class="v">${esc(v)}</div><div class="l">${esc(l)}</div><div class="hint">${esc(s)}</div></div>`).join("");
    $("#ovBackends").innerHTML = `<h2>Backends</h2>` + (i.backends || []).map(b => {
      const h = b.health || {}; const v = h.value || {};
      const st = h.error ? pill("error") : h.checking && !h.checked ? pill("checking") : pill("ready");
      const caps = Object.entries(b.caps || {}).filter(([k, on]) => on).map(([k]) => `<span class="chip">${esc(k.replace("_", " "))}</span>`).join(" ");
      return `<div style="padding:10px 0;border-bottom:1px solid var(--line)"><div class="row"><b><a href="#/backends/${esc(b.name)}">${esc(b.name)}</a></b>${b.default ? '<span class="chip">default</span>' : ""}<span class="sp" style="flex:1"></span>${st}</div>
        <div class="hint" style="margin:6px 0">${esc(h.error || Object.entries(v).map(([k, x]) => k + ": " + x).join(" · "))}</div><div class="row">${caps}</div></div>`;
    }).join("");
    const h = i.host || {};
    $("#ovHost").innerHTML = `<h2>This machine</h2><div class="bars">
      <div class="barrow"><span>CPU</span><span class="bar"><i style="width:${(h.cpu_pct || 0).toFixed(0)}%"></i></span><span class="mono">${(h.cpu_pct || 0).toFixed(0)}% of ${h.cpus} · load ${(h.load1 || 0).toFixed(1)}</span></div>
      <div class="barrow"><span>Memory</span><span class="bar"><i style="width:${h.mem_total_mb ? (100 * h.mem_used_mb / h.mem_total_mb).toFixed(0) : 0}%"></i></span><span class="mono">${mb(h.mem_used_mb)} / ${mb(h.mem_total_mb)}</span></div>
      <div class="barrow"><span>Disk</span><span class="bar"><i style="width:${h.disk_total_gb ? (100 * (1 - h.disk_free_gb / h.disk_total_gb)).toFixed(0) : 0}%"></i></span><span class="mono">${(h.disk_free_gb || 0).toFixed(0)} GB free</span></div></div>
      <div class="kv" style="margin-top:14px">${Object.entries(i.extra || {}).map(([k, v]) => `<div>${esc(k)}</div><div class="mono">${esc(v)}</div>`).join("")}</div>`;
    $("#ovSessions").innerHTML = `<h2>Live sessions<span class="sp"></span><button class="btn primary" id="ovNew2">${svg("plus")}New session</button></h2>` +
      (live.length ? `<table><tr><th>Session</th><th>State</th><th>Backend</th><th>Device</th><th>Opened by</th><th></th></tr>${live.map(s =>
        `<tr class="click" onclick="location.hash='#/sessions/${s.id}'"><td class="mono">${esc(s.id)}</td><td>${pill(s.state)}</td><td>${esc(s.backend)}</td><td class="nw">${esc(s.device)}</td><td class="nw">${esc(s.actor.kind + ":" + s.actor.name)}</td><td class="muted small nw">${ago(s.created)}</td></tr>`).join("")}</table>`
        : `<div class="empty">No live session. Open one here, or let an agent open one through MCP.</div>`);
    $("#ovNew2").onclick = newSessionDialog;
    const jobs = i.jobs || [];
    $("#ovJobs").innerHTML = `<h2>Recent actions</h2>` + (jobs.length ? `<table>${jobs.slice(0, 10).map(j =>
      `<tr><td>${pill(j.state)}</td><td>${esc(j.title)}${j.error ? `<div class="hint" style="color:var(--bad)">${esc(j.error)}</div>` : ""}</td><td class="mono small">${j.session_id ? `<a href="#/sessions/${esc(j.session_id)}">${esc(j.session_id)}</a>` : ""}</td><td class="muted small">${ago(j.started)}</td></tr>`).join("")}</table>`
      : `<div class="empty">Actions started from this panel show here.</div>`);
  });
}

// ---------- new session ----------
async function newSessionDialog() {
  let o = await api("/api/options");
  // device models are read from each backend in the background: ask again briefly while they are still coming
  for (let i = 0; i < 6 && o.backends.some(b => b.models_checking && !(b.models || []).length); i++) { await new Promise(r => setTimeout(r, 1500)); o = await api("/api/options"); }
  const m = document.createElement("div"); m.className = "modal";
  const models = b => (o.backends.find(x => x.name === b) || {}).models || [];
  m.innerHTML = `<div class="card"><h2>New session</h2>
    <label class="f">Backend<select id="nsB">${o.backends.map(b => `<option ${b.default ? "selected" : ""}>${esc(b.name)}</option>`).join("")}</select></label>
    <label class="f">Device<select id="nsD"></select></label>
    <label class="f">Project (a folder in ${esc(o.projects_dir)})<select id="nsP"><option value="">— none: an empty simulator —</option>${o.projects.map(p => `<option>${esc(p)}</option>`).join("")}</select></label>
    <label class="row small"><input type="checkbox" id="nsR" checked> build and run the project once the device is up</label>
    <div class="hint">A cold device takes minutes to boot. The session shows up at once; its timeline follows the boot.</div>
    <div class="row" style="justify-content:flex-end"><button class="btn ghost" id="nsC">Cancel</button><button class="btn primary" id="nsO">Open</button></div></div>`;
  document.body.appendChild(m);
  const fill = () => { const ms = models($("#nsB", m).value); $("#nsD", m).innerHTML = (ms.length ? ms : [o.default_device]).map(d => `<option ${d === o.default_device ? "selected" : ""}>${esc(d)}</option>`).join(""); };
  fill(); $("#nsB", m).onchange = fill;
  $("#nsC", m).onclick = () => m.remove();
  m.onclick = e => { if (e.target === m) m.remove(); };
  $("#nsO", m).onclick = async () => {
    try {
      const j = await api("/api/sessions", {method: "POST", body: {backend: $("#nsB", m).value, device: $("#nsD", m).value, project: $("#nsP", m).value, run: $("#nsR", m).checked}});
      m.remove(); toast("Opening " + $("#nsD", m).value + "…", "ok"); location.hash = "#/sessions/" + j.session_id;
    } catch (e) { toast(e.message, "bad"); }
  };
}

// ---------- sessions ----------
function pageSessions() {
  const id = S.route[1];
  $("#page").innerHTML = `<div class="split"><div class="card"><h2>Sessions<span class="sp"></span><button class="btn primary" id="sNew">${svg("plus")}New</button></h2>
      <div class="row" style="margin-bottom:10px"><div class="tabs" style="margin:0;border:none"><button data-t="live">Live</button><button data-t="all">History</button></div><input type="search" id="sQ" placeholder="filter" style="flex:1"></div>
      <div class="list" id="sList"></div></div>
    <div class="card" id="sDetail">${id ? "" : `<div class="empty">Pick a session to see its live screen, apps, timeline, logs and media.</div>`}</div></div>`;
  $("#sNew").onclick = newSessionDialog;
  document.querySelectorAll("[data-t]").forEach(b => { b.classList.toggle("on", b.dataset.t === S.sessionsTab); b.onclick = () => { S.sessionsTab = b.dataset.t; route(); }; });
  $("#sQ").oninput = () => drawList();
  let list = [];
  const drawList = () => {
    const q = $("#sQ").value.toLowerCase();
    const l = list.filter(s => !q || JSON.stringify([s.id, s.backend, s.device, s.actor, s.state, s.project]).toLowerCase().includes(q));
    $("#sList").innerHTML = l.length ? l.map(s => `<div class="item ${s.id === id ? "sel" : ""}" onclick="location.hash='#/sessions/${s.id}'">
      <div class="t"><span class="id">${esc(s.id)}</span>${pill(s.state)}</div>
      <div class="m">${esc(s.backend)} · ${esc(s.device)} · ${esc(s.actor.kind)}:${esc(s.actor.name)} · ${ago(s.created)}</div></div>`).join("") : `<div class="empty">none</div>`;
  };
  every(R(), async () => { list = await api("/api/sessions" + (S.sessionsTab === "live" ? "?live=1" : "")); drawList(); });
  if (id) sessionDetail(id, S.route[2] || "live");
}

async function sessionDetail(id, tab) {
  let d;
  try { d = await api("/api/sessions/" + encodeURIComponent(id)); } catch (e) { $("#sDetail").innerHTML = `<div class="empty">${esc(e.message)}</div>`; return; }
  const s = d.session, caps = d.caps || {}, live = ["ready"].includes(s.state);
  $("#subtitle").textContent = s.id;
  const tabs = [["live", "Live screen"], ["overview", "Overview"], ["apps", "Apps"], ["timeline", "Timeline"], ["logs", "Logs"], ["media", "Media"]];
  if (S.info?.allow_exec) tabs.push(["console", "Console"]);
  const rec = s.stats && s.stats.recording;
  $("#sDetail").innerHTML = `<div class="row" style="margin-bottom:12px"><div><div class="row"><b class="mono">${esc(s.id)}</b>${pill(s.state)}</div>
      <div class="hint">${esc(s.backend)} · ${esc(s.device)} · opened by ${esc(s.actor.kind + ":" + s.actor.name)} ${ago(s.created)}${s.project ? " · " + esc(s.project) : ""}</div>
      ${s.reason ? `<div class="hint" style="color:${s.state === "closed" ? "var(--muted)" : "var(--bad)"}">${esc(s.reason)}</div>` : ""}</div>
      <span style="flex:1"></span>
      <div class="row">${live ? `<button class="btn primary" id="aRun" ${s.project ? "" : "disabled title='no project'"}>${svg("play")}Build &amp; run</button>
        <button class="btn" id="aShot">${svg("camera")}Screenshot</button>
        ${caps.record ? `<button class="btn" id="aRec">${svg(rec ? "stop" : "rec")}${rec ? "Stop recording" : "Record"}</button>` : ""}` : ""}
        ${["ready", "lost", "preparing"].includes(s.state) ? `<button class="btn danger" id="aDown">${svg("x")}Close</button>` : ""}</div></div>
    <div class="tabs">${tabs.map(([k, l]) => `<button class="${k === tab ? "on" : ""}" onclick="location.hash='#/sessions/${id}/${k}'">${l}</button>`).join("")}</div>
    <div id="tab"></div>`;
  const act = async (fn, okMsg) => { try { const r = await fn(); if (okMsg) toast(okMsg, "ok"); return r; } catch (e) { toast(e.message, "bad"); } };
  if ($("#aRun")) $("#aRun").onclick = () => act(() => api(`/api/sessions/${id}/run`, {method: "POST", body: {}}), "Building… the timeline follows it");
  if ($("#aShot")) $("#aShot").onclick = () => act(() => api(`/api/sessions/${id}/screenshot`, {method: "POST"}), "Screenshot saved (Media)");
  if ($("#aRec")) $("#aRec").onclick = async () => { await act(() => api(`/api/sessions/${id}/record/${rec ? "stop" : "start"}`, {method: "POST", body: {}}), rec ? "Recording saved (Media)" : "Recording…"); route(); };
  if ($("#aDown")) $("#aDown").onclick = () => { if (confirm("Close session " + id + "? Its simulator is released; its history stays.")) act(() => api(`/api/sessions/${id}/down`, {method: "POST"}), "Closing…").then(() => setTimeout(route, 1500)); };
  ({live: tabLive, overview: tabOverview, apps: tabApps, timeline: tabTimeline, logs: tabLogs, media: tabMedia, console: tabConsole}[tab] || tabLive)(id, d);
}

async function tabLive(id, d) {
  const s = d.session, el = $("#tab");
  if (s.state !== "ready") { el.innerHTML = `<div class="empty">The live screen is there while the session is ready (it is ${esc(s.state)}).</div>`; return; }
  if (!d.caps.live) {
    el.innerHTML = `<div class="hint" style="margin-bottom:8px">${esc(s.backend)} has no live screen with touch; this view refreshes a screenshot.</div><div class="shots"><img id="lvImg" alt="screen"></div>`;
    const shot = async () => { try { const r = await api(`/api/sessions/${id}/screenshot`, {method: "POST"}); $("#lvImg").src = `/api/sessions/${id}/files/screenshots/${encodeURIComponent(r.file)}`; } catch (e) {} };
    every(8000, shot); return;
  }
  el.innerHTML = `<div class="empty"><span class="spin"></span> opening the screen…</div>`;
  try {
    const r = await api(`/api/sessions/${id}/live`);
    el.innerHTML = `<div class="live-wrap"><div class="row"><span class="hint">Touch, type and use the buttons here; the agent sees the same device. Link expires ${tm(r.expires)}.</span><span style="flex:1"></span><a class="btn" href="${esc(r.url)}" target="_blank" rel="noopener">${svg("ext")}Open in a new tab</a></div>
      <iframe class="live-frame" src="${esc(r.url)}" allow="clipboard-read; clipboard-write; fullscreen" referrerpolicy="no-referrer"></iframe></div>`;
  } catch (e) { el.innerHTML = `<div class="empty">${esc(e.message)}</div>`; }
}

function tabOverview(id, d) {
  const s = d.session;
  const kv = o => Object.entries(o || {}).map(([k, v]) => `<div>${esc(k)}</div><div class="mono">${esc(typeof v === "object" ? JSON.stringify(v) : v)}</div>`).join("");
  $("#tab").innerHTML = `<div class="grid g2"><div><h2 class="muted small">SESSION</h2><div class="kv">
      <div>state</div><div>${pill(s.state)} ${esc(s.reason || "")}</div><div>backend</div><div>${esc(s.backend)}</div><div>device</div><div>${esc(s.device)} <span class="mono muted">${esc(s.endpoints?.device || "")}</span></div>
      <div>project</div><div class="mono">${esc(s.project || "—")}</div><div>workspace</div><div class="mono">${esc(s.endpoints?.workspace || "—")}</div>
      <div>opened by</div><div>${esc(s.actor.kind + ":" + s.actor.name)}</div><div>created</div><div>${dt(s.created)}</div><div>ready</div><div>${dt(s.ready)}</div>
      <div>last active</div><div>${dt(s.last_active)} (${ago(s.last_active)})</div><div>closed</div><div>${dt(s.closed) || "—"}</div></div></div>
    <div><h2 class="muted small">STATS</h2><div class="kv">${kv(s.stats)}</div><h2 class="muted small" style="margin-top:16px">VERSIONS</h2><div class="kv">${kv(s.versions)}</div></div></div>
    <h2 class="muted small" style="margin-top:16px">ACTIONS FROM THE PANEL</h2>${(d.jobs || []).length ? `<table>${d.jobs.map(j => `<tr><td>${pill(j.state)}</td><td>${esc(j.title)}${j.error ? `<div class="hint" style="color:var(--bad)">${esc(j.error)}</div>` : ""}</td><td class="muted small">${ago(j.started)}</td><td class="mono small">${j.ended ? dur(new Date(j.ended) - new Date(j.started)) : '<span class="spin"></span>'}</td></tr>`).join("")}</table>` : `<div class="hint">none</div>`}`;
}

async function tabApps(id, d) {
  const el = $("#tab");
  if (d.session.state !== "ready") { el.innerHTML = `<div class="empty">Apps are listed while the session is ready.</div>`; return; }
  if (!d.caps.apps) { el.innerHTML = `<div class="empty">${esc(d.session.backend)} cannot list apps.</div>`; return; }
  el.innerHTML = `<div class="empty"><span class="spin"></span></div>`;
  const draw = async () => {
    let apps; try { apps = await api(`/api/sessions/${id}/apps`); } catch (e) { el.innerHTML = `<div class="empty">${esc(e.message)}</div>`; return; }
    const mine = d.session.stats?.app;
    el.innerHTML = `<div class="row" style="margin-bottom:8px"><input type="search" id="apQ" placeholder="filter apps" style="flex:1"><label class="row small"><input type="checkbox" id="apSys"> system apps</label></div><table id="apT"></table>`;
    const t = () => {
      const q = $("#apQ").value.toLowerCase(), sys = $("#apSys").checked;
      $("#apT").innerHTML = `<tr><th>App</th><th>Bundle id</th><th>Version</th><th>Type</th><th></th></tr>` + apps.filter(a => (sys || a.type !== "System") && (!q || (a.name + a.bundle_id).toLowerCase().includes(q))).map(a =>
        `<tr><td><b>${esc(a.name)}</b>${a.bundle_id === mine ? ' <span class="chip">built here</span>' : ""}</td><td class="mono">${esc(a.bundle_id)}</td><td>${esc(a.version)}</td><td>${esc(a.type)}</td>
         <td class="row"><button class="btn" data-a="launch" data-b="${esc(a.bundle_id)}">Launch</button><button class="btn" data-a="terminate" data-b="${esc(a.bundle_id)}">Stop</button>
         ${a.type === "User" ? `<button class="btn danger" data-a="uninstall" data-b="${esc(a.bundle_id)}">Uninstall</button>` : ""}
         ${d.caps.applog ? `<a class="btn ghost" href="#/sessions/${id}/logs?app=${encodeURIComponent(a.bundle_id)}">Log</a>` : ""}</td></tr>`).join("");
      el.querySelectorAll("[data-a]").forEach(b => b.onclick = async () => {
        if (b.dataset.a === "uninstall" && !confirm("Uninstall " + b.dataset.b + "?")) return;
        try { await api(`/api/sessions/${id}/apps/${encodeURIComponent(b.dataset.b)}/${b.dataset.a}`, {method: "POST"}); toast(b.dataset.a + " " + b.dataset.b, "ok"); if (b.dataset.a === "uninstall") draw(); }
        catch (e) { toast(e.message, "bad"); }
      });
    };
    $("#apQ").oninput = t; $("#apSys").onchange = t; t();
  };
  draw();
}

function tabTimeline(id, d) {
  const el = $("#tab");
  el.innerHTML = `<div class="row" style="margin-bottom:8px"><label class="row small"><input type="checkbox" id="tlAgent" checked> agent calls</label><label class="row small"><input type="checkbox" id="tlDebug"> details</label><span class="hint">newest at the top · updates by itself</span></div><div id="tlL"></div>`;
  let last = [];
  const draw = () => {
    const ag = $("#tlAgent").checked, det = $("#tlDebug").checked;
    const rows = last.filter(e => ag || e.source === "graftdeck" && !String(e.event).startsWith("tool.")).slice().reverse();
    $("#tlL").innerHTML = rows.length ? rows.map(e => {
      const src = e.source === "mcp" ? "mcp" : String(e.event).startsWith("tool.") ? "tool" : "graftdeck";
      const f = Object.assign({}, e.fields || {}); delete f.msg;
      const full = [e.msg, e.ok === false ? "failed" : "", f.err || "", f.args ? "args: " + f.args : "", f.bundle_id || "", f.reason || "", f.file || "", f.log ? "log: " + f.log : ""].filter(Boolean).join(" · ");
      // a long error (a tool's whole stderr) is cut here; "details" shows it whole
      const detail = !det && full.length > 240 ? full.slice(0, 240) + " …" : full;
      return `<div class="ev ${esc(e.level)}"><span class="ts">${tm(e.ts)}</span><span class="src ${src}">${src}</span><span class="e">${esc(e.event)}</span><span class="act muted">${esc(e.actor || "")}</span>
        <span class="d">${esc(detail)}${det ? `<div class="mono muted">${esc(JSON.stringify(f))}</div>` : ""}</span><span class="ms">${dur(e.duration_ms)}</span></div>`;
    }).join("") : `<div class="empty">nothing yet</div>`;
  };
  $("#tlAgent").onchange = draw; $("#tlDebug").onchange = draw;
  every(R(), async () => { try { last = await api(`/api/sessions/${id}/timeline`); draw(); } catch (e) {} });
}

function tabLogs(id, d) {
  const el = $("#tab");
  const app = new URLSearchParams(location.hash.split("?")[1] || "").get("app") || d.session.stats?.app || "";
  const builds = d.files.logs || [];
  el.innerHTML = `<div class="grid g2"><div><h2 class="muted small">BUILD LOGS</h2>${builds.length ? `<table>${builds.map(f => `<tr class="click" data-f="${esc(f.name)}"><td class="mono">${esc(f.name)}</td><td class="muted small">${(f.bytes / 1024).toFixed(0)} KB</td><td class="muted small">${ago(f.time)}</td></tr>`).join("")}</table>` : `<div class="hint">no build yet</div>`}</div>
    <div><h2 class="muted small">APP LOG</h2>${d.caps.applog ? `<div class="row"><input type="text" id="lgB" value="${esc(app)}" placeholder="bundle id" style="flex:1"><button class="btn" id="lgShow">Show</button><button class="btn" id="lgFollow">Follow</button></div>` : `<div class="hint">${esc(d.session.backend)} has no app log</div>`}</div></div>
    <pre id="lgOut" style="margin-top:12px;min-height:200px" class="muted">pick a build log or an app</pre>`;
  el.querySelectorAll("[data-f]").forEach(r => r.onclick = async () => {
    $("#lgOut").textContent = await (await fetch(`/api/sessions/${id}/files/logs/${encodeURIComponent(r.dataset.f)}`)).text();
    $("#lgOut").scrollTop = $("#lgOut").scrollHeight;
  });
  const stream = follow => {
    if (S.es) { S.es.close(); S.es = null; }
    const b = $("#lgB").value.trim(); if (!b) return;
    const out = $("#lgOut"); out.textContent = ""; out.classList.remove("muted");
    const es = new EventSource(`/api/sessions/${id}/applog?bundle=${encodeURIComponent(b)}&lines=400${follow ? "&follow=1" : ""}`);
    S.es = es;
    es.onmessage = m => { const atEnd = out.scrollTop + out.clientHeight >= out.scrollHeight - 30; out.textContent += JSON.parse(m.data) + "\n"; if (atEnd) out.scrollTop = out.scrollHeight; };
    es.addEventListener("end", m => { const v = JSON.parse(m.data); if (v !== "end") out.textContent += "\n[" + v + "]\n"; es.close(); });
    es.onerror = () => es.close();
  };
  if ($("#lgShow")) { $("#lgShow").onclick = () => stream(false); $("#lgFollow").onclick = () => stream(true); if (app && new URLSearchParams(location.hash.split("?")[1] || "").get("app")) stream(false); }
}

function tabMedia(id, d) {
  const shots = d.files.screenshots || [], recs = d.files.recordings || [];
  $("#tab").innerHTML = `<h2 class="muted small">RECORDINGS</h2>${recs.length ? `<div class="shots">${recs.map(f => `<div><video controls preload="metadata" src="/api/sessions/${id}/files/recordings/${encodeURIComponent(f.name)}"></video><div class="hint">${esc(f.name)} · <a href="/api/sessions/${id}/files/recordings/${encodeURIComponent(f.name)}?download=1">download</a></div></div>`).join("")}</div>` : `<div class="hint">none</div>`}
    <h2 class="muted small" style="margin-top:18px">SCREENSHOTS</h2>${shots.length ? `<div class="shots">${shots.map(f => `<a href="/api/sessions/${id}/files/screenshots/${encodeURIComponent(f.name)}" target="_blank"><img loading="lazy" src="/api/sessions/${id}/files/screenshots/${encodeURIComponent(f.name)}" alt="${esc(f.name)}"></a>`).join("")}</div>` : `<div class="hint">none</div>`}`;
}

function tabConsole(id, d) {
  $("#tab").innerHTML = `<div class="hint" style="margin-bottom:8px">Runs one shell command in the ${esc(d.session.backend)} backend (panel.allow_exec). Recorded in the timeline.</div>
    <div class="row"><input type="text" id="cxC" placeholder="command" style="flex:1"><button class="btn primary" id="cxR">Run</button></div><pre id="cxO" style="margin-top:10px"></pre>`;
  const run = async () => { try { const r = await api(`/api/sessions/${id}/exec`, {method: "POST", body: {cmd: $("#cxC").value}}); $("#cxO").textContent = `exit ${r.exit}\n${r.output}`; } catch (e) { $("#cxO").textContent = e.message; } };
  $("#cxR").onclick = run; $("#cxC").onkeydown = e => { if (e.key === "Enter") run(); };
}

// ---------- simulators ----------
function pageDevices() {
  $("#subtitle").textContent = "every simulator of every backend";
  $("#page").innerHTML = `<div id="dv"></div>`;
  every(R(), async () => {
    const all = await api("/api/devices");
    $("#dv").innerHTML = all.map(b => `<div class="card" style="margin-bottom:16px"><h2>${esc(b.backend)}<span class="sp"></span>${b.checking ? '<span class="spin"></span>' : ""}<span class="muted small" style="text-transform:none;letter-spacing:0">${b.error ? "" : (b.devices || []).length + " devices"}</span></h2>
      ${b.error ? `<div class="hint" style="color:var(--bad)">${esc(b.error)}</div>` : ""}
      <div class="grid g3">${(b.devices || []).map(x => { const dv = x.device, s = x.session; return `<div class="card devcard" style="background:var(--card2)">
        <div class="hd"><span class="nm">${esc(dv.model || dv.id)}</span>${pill(dv.state)}</div>
        <div class="mono muted small">${esc(dv.id)}</div>
        <div class="row small"><span class="chip">${esc(dv.os || "")}</span>${dv.running ? `<span class="chip">CPU ${dv.cpu_pct.toFixed(0)}%</span><span class="chip">${mb(dv.memory_mb)}</span>${dv.uptime_ms ? `<span class="chip">up ${dur(dv.uptime_ms)}</span>` : ""}` : ""}${dv.gpu ? `<span class="chip">${esc(dv.gpu)}</span>` : ""}</div>
        <div class="row">${s ? `<a class="btn" href="#/sessions/${esc(s.id)}">Session ${esc(s.id.slice(-6))} · ${esc(s.state)}</a>` : `<span class="hint">no session</span>`}<span style="flex:1"></span>
          ${b.caps.device_control ? (dv.running ? `<button class="btn danger" data-dv="stop" data-be="${esc(b.backend)}" data-id="${esc(dv.id)}">Stop</button>` : `<button class="btn" data-dv="start" data-be="${esc(b.backend)}" data-id="${esc(dv.id)}">Start</button>`) : ""}</div></div>`; }).join("") || `<div class="hint">no devices</div>`}</div></div>`).join("");
    document.querySelectorAll("[data-dv]").forEach(btn => btn.onclick = async () => {
      if (btn.dataset.dv === "stop" && !confirm("Stop " + btn.dataset.id + "? A session using it becomes lost.")) return;
      try { await api(`/api/devices/${btn.dataset.be}/${encodeURIComponent(btn.dataset.id)}/${btn.dataset.dv}`, {method: "POST"}); toast(btn.dataset.dv + " " + btn.dataset.id + "…", "ok"); } catch (e) { toast(e.message, "bad"); }
    });
  });
}

// ---------- agents ----------
function pageAgents() {
  $("#subtitle").textContent = "AI agents connected through MCP, and who opened sessions";
  const panel = location.origin;
  $("#page").innerHTML = `<div class="card"><h2>Connect an agent</h2>
      <div class="grid g2"><div><div class="hint">Graftdeck's MCP server gives an agent the whole loop: open a session, build and run, read and drive the screen (device_* tools, bound to its own session), logs, timeline, close. Every call lands in the session's timeline.</div>
        <h2 class="muted small" style="margin-top:14px">CLAUDE CODE (HTTP)</h2><pre>claude mcp add --transport http graftdeck ${esc(panel)}/mcp \\
  --header "Authorization: Bearer $(cat ${esc(S.info?.extra?.home || "~/.graftdeck")}/panel.token)"</pre>
        <h2 class="muted small" style="margin-top:14px">ON THIS MACHINE (STDIO)</h2><pre>claude mcp add graftdeck -- graftdeck mcp</pre>
        <h2 class="muted small" style="margin-top:14px">ANY MCP CLIENT</h2><pre>{"mcpServers":{"graftdeck":{"type":"http","url":"${esc(panel)}/mcp",
  "headers":{"Authorization":"Bearer &lt;agent token&gt;"}}}}</pre></div>
      <div><h2 class="muted small">TOOLS</h2><div id="agTools" class="small"><span class="spin"></span></div></div></div></div>
    <div class="card"><h2>Agent tokens<span class="sp"></span></h2>
      <div class="hint" style="margin-bottom:10px">Give each agent its own token instead of the panel token: its label names it in every timeline, it expires, and you can revoke it. <b>agent</b>: only sessions it opened · <b>team</b>: every session · <b>admin</b>: also configuration, restart and devices outside sessions.</div>
      <div class="row"><input type="text" id="tkL" placeholder="label, e.g. claude-laptop"><select id="tkS"><option>agent</option><option>team</option><option>admin</option></select>
        <select id="tkT"><option value="1">1 day</option><option value="7" selected>7 days</option><option value="30">30 days</option></select><button class="btn primary" id="tkC">Create token</button></div>
      <div id="tkNew"></div><div id="tkList" style="margin-top:10px"></div></div>
    <div class="grid g2"><div class="card"><h2>Agents seen by the backends</h2><div id="agList"></div></div><div class="card"><h2>Who opened sessions</h2><div id="agActors"></div></div></div>
    <div class="card"><h2>Latest device tool calls</h2><div id="agCalls"></div></div>`;
  (async () => {
    try {
      const r = await fetch("/mcp", {method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify({jsonrpc: "2.0", id: 1, method: "tools/list"})});
      const j = await r.json(); const tools = j.result?.tools || [];
      // the backends' device tools say so in their description; Graftdeck's own device_power is a Graftdeck tool
      const isDev = t => String(t.description || "").startsWith("[device]");
      const own = tools.filter(t => !isDev(t)), dev = tools.filter(isDev);
      $("#agTools").innerHTML = `<div class="hint">${tools.length} tools: ${own.length} Graftdeck tools, ${dev.length} device tools.</div><table>${own.map(t => `<tr><td class="mono" style="white-space:nowrap">${esc(t.name)}</td><td class="muted">${esc(t.description)}</td></tr>`).join("")}</table>
        <details style="margin-top:8px"><summary>${dev.length} device tools</summary><div class="row" style="margin-top:8px">${dev.map(t => `<span class="chip" title="${esc(t.description)}">${esc(t.name)}</span>`).join(" ")}</div></details>`;
    } catch (e) { $("#agTools").textContent = e.message; }
  })();
  const tokens = async () => {
    const l = await api("/api/agent-tokens");
    $("#tkList").innerHTML = l.length ? `<table><tr><th>Label</th><th>Scope</th><th>Created</th><th>Expires</th><th>Last used</th><th></th></tr>${l.map(t => {
      const active = !t.revoked && (!t.expires || new Date(t.expires) > new Date());
      return `<tr><td><b>${esc(t.label)}</b></td><td><span class="chip">${esc(t.scope)}</span></td><td class="small">${dt(t.created)}</td><td class="small">${t.expires ? dt(t.expires) : "never"}</td><td class="small muted">${t.last_used ? ago(t.last_used) : "never"}</td>
        <td>${active ? `<button class="btn danger" data-rv="${esc(t.id)}">Revoke</button>` : pill(t.revoked ? "revoked" : "expired")}</td></tr>`; }).join("")}</table>` : `<div class="hint">No agent token yet.</div>`;
    document.querySelectorAll("[data-rv]").forEach(b => b.onclick = async () => { if (!confirm("Revoke this token? The agent loses access at once.")) return; try { await api(`/api/agent-tokens/${b.dataset.rv}/revoke`, {method: "POST"}); tokens(); } catch (e) { toast(e.message, "bad"); } });
  };
  tokens();
  $("#tkC").onclick = async () => {
    try {
      const r = await api("/api/agent-tokens", {method: "POST", body: {label: $("#tkL").value.trim(), scope: $("#tkS").value, ttl_days: +$("#tkT").value}});
      $("#tkNew").innerHTML = `<div class="card" style="margin-top:10px;background:var(--card2)"><b>Token for ${esc(r.record.label)}</b> <span class="hint">shown once: copy it now</span>
        <pre style="margin-top:8px">${esc(r.token)}</pre><pre style="margin-top:8px">claude mcp add --transport http graftdeck ${esc(panel)}/mcp --header "Authorization: Bearer ${esc(r.token)}"</pre></div>`;
      $("#tkL").value = ""; tokens();
    } catch (e) { toast(e.message, "bad"); }
  };
  every(R(), async () => {
    const a = await api("/api/agents");
    $("#agList").innerHTML = (a.agents || []).length ? `<table><tr><th>Caller</th><th>Backend</th><th>Calls</th><th>Failed</th><th>Top tools</th><th>Last</th></tr>${a.agents.map(x => `<tr><td>${esc(x.who)}</td><td>${esc(x.backend)}</td><td>${x.calls}</td><td>${x.failed ? `<span style="color:var(--bad)">${x.failed}</span>` : 0}</td><td class="small">${Object.entries(x.tools).sort((p, q) => q[1] - p[1]).slice(0, 4).map(([k, v]) => esc(k) + " ×" + v).join(", ")}</td><td class="muted small">${ago(x.last)}</td></tr>`).join("")}</table>`
      : `<div class="empty">No MCP calls recorded yet.${(a.errors || []).length ? "<br>" + esc(a.errors.join("; ")) : ""}</div>`;
    $("#agActors").innerHTML = `<table><tr><th>Actor</th><th>Sessions</th><th>Live</th></tr>${Object.entries(a.actors || {}).map(([k, v]) => `<tr><td>${esc(k)}</td><td>${v.sessions || 0}</td><td>${v.live || 0}</td></tr>`).join("")}</table>`;
    $("#agCalls").innerHTML = (a.calls || []).length ? `<table><tr><th>Time</th><th>Tool</th><th>Device</th><th>Session</th><th>Caller</th><th>Result</th><th>Took</th></tr>${a.calls.slice(0, 80).map(c => `<tr><td class="mono small">${tm(c.ts)}</td><td class="mono">${esc(c.tool)}</td><td class="mono small">${esc(c.device)}</td><td class="mono small">${c.session_id ? `<a href="#/sessions/${esc(c.session_id)}/timeline">${esc(c.session_id)}</a>` : ""}</td><td>${esc(c.who)}</td><td>${c.ok === false ? '<span class="pill bad">failed</span>' : '<span class="pill ok">ok</span>'}</td><td class="mono small">${dur(c.duration_ms)}</td></tr>`).join("")}</table>` : `<div class="empty">none</div>`;
  });
}

// ---------- xcode ----------
function pageXcodes() {
  $("#subtitle").textContent = "Xcode versions, SDKs and simulator runtimes";
  $("#page").innerHTML = `<div class="card" id="xcUse"><h2>Xcode in use</h2></div><div id="xcB"></div><div class="card" id="xcX"><h2>Xcode .xip files</h2></div>`;
  every(2 * R(), async () => {
    const x = await api("/api/xcodes");
    // which Xcode each backend builds with: what a session gets today
    $("#xcUse").innerHTML = `<h2>Xcode in use</h2><div class="hint" style="margin-bottom:10px">Each backend brings its own Xcode: a session builds with the one listed here.</div>
      <table><tr><th>Backend</th><th>Xcode / SDK</th><th>Runtimes</th><th>Where it comes from</th></tr>${x.backends.map(b => { const v = (b.toolchain || {}).value || {};
        return `<tr><td style="white-space:nowrap"><b>${esc(b.backend)}</b></td><td>${esc(v.xcode || (b.toolchain || {}).error || "checking…")}</td><td>${esc((v.runtimes || []).map(r => r.name + (r.build ? " (" + r.build + ")" : "")).join(", ") || "—")}</td>
          <td class="muted small">${esc(v.xcode_source || "")}</td></tr>`; }).join("")}</table>`;
    $("#xcB").innerHTML = `<div class="grid g2">${x.backends.map(b => toolchainCard(b.backend, b.toolchain)).join("")}</div>`;
    $("#xcX").innerHTML = `<h2>Xcode .xip files <span class="chip" style="text-transform:none;letter-spacing:0">listed only</span></h2>
      <div class="hint" style="margin-bottom:8px">Xcode .xip files in <code>${esc(x.folder)}</code> are listed here. Graftdeck does not prepare them for the backends yet: to give a backend another Xcode today, use that backend's own setup (above).</div>` +
      (x.xips.length ? `<table><tr><th>Version</th><th>Status</th><th>Size</th><th>File</th></tr>${x.xips.map(v => `<tr><td><b>${esc(v.Version || v.version)}</b></td><td>${pill((v.Status || v.status) === "new" ? "not prepared" : (v.Status || v.status), "")}</td><td>${((v.Size || v.size || 0) / 1e9).toFixed(1)} GB</td><td class="mono small">${esc(v.File || v.file)}</td></tr>`).join("")}</table>` : `<div class="hint">The folder is empty. That is fine: the backends above have their Xcode.</div>`) +
      (x.error ? `<div class="hint" style="color:var(--bad)">${esc(x.error)}</div>` : "");
  });
}
function toolchainCard(name, tc) {
  const v = tc.value || {};
  return `<div class="card"><h2>${esc(name)}<span class="sp"></span>${tc.checking ? '<span class="spin"></span>' : ""}<span class="muted small" style="text-transform:none;letter-spacing:0">${tc.checked && tc.checked[0] !== "0" ? "checked " + ago(tc.checked) : ""}</span></h2>
    ${tc.error ? `<div class="hint" style="color:var(--bad)">${esc(tc.error)}</div>` : ""}
    <div class="kv"><div>Xcode / SDK</div><div>${esc(v.xcode || "—")}</div><div>version</div><div>${esc(v.version || "—")}</div>
      <div>host</div><div>${esc(v.host?.os || "")} ${v.host?.cpus ? "· " + v.host.cpus + " CPUs" : ""} ${v.host?.memory_mb ? "· " + mb(v.host.memory_mb) + " (" + mb(v.host.free_mb) + " free)" : ""}</div></div>
    <h2 class="muted small" style="margin-top:14px">RUNTIMES</h2>${(v.runtimes || []).length ? `<table>${v.runtimes.map(r => `<tr><td><b>${esc(r.name)}</b></td><td class="mono">${esc(r.build)}</td><td class="muted small">${r.devices ? r.devices + " devices" : ""} ${esc(r.note || "")}</td></tr>`).join("")}</table>` : `<div class="hint">none reported</div>`}
    ${(v.checks || []).length ? `<h2 class="muted small" style="margin-top:14px">SETUP CHECKS</h2>${v.checks.map(c => `<div class="check"><span>${pill(c.status === "ok" ? "ok" : c.status, "")}</span><b>${esc(c.name)}</b><span class="muted">${esc(c.detail || "")}${c.fix ? `<div class="fx">→ ${esc(c.fix)}</div>` : ""}</span></div>`).join("")}` : ""}</div>`;
}

// ---------- backends ----------
function pageBackends() {
  const one = S.route[1];
  $("#subtitle").textContent = one ? one : "the engines behind Graftdeck";
  $("#page").innerHTML = `<div id="bk"></div>${one ? `<div id="bkUI"></div>` : ""}`;
  every(3 * R(), async () => {
    const bs = (await api("/api/backends")).filter(b => !one || b.name === one);
    $("#bk").innerHTML = `<div class="grid ${one ? "" : "g2"}">${bs.map(b => {
      const h = b.health || {}, v = h.value || {};
      return `<div class="card"><h2><a href="#/backends/${esc(b.name)}">${esc(b.name)}</a>${b.default ? ' <span class="chip">default</span>' : ""}<span class="sp"></span>${h.error ? pill("error") : pill(h.checking && !h.value ? "checking" : "ready")}</h2>
        ${h.error ? `<div class="hint" style="color:var(--bad);margin-bottom:8px">${esc(h.error)}</div>` : ""}
        <div class="kv">${Object.entries(v).map(([k, x]) => `<div>${esc(k)}</div><div>${esc(x)}</div>`).join("")}</div>
        <div class="row" style="margin-top:10px">${Object.entries(b.caps || {}).map(([k, on]) => `<span class="chip" style="${on ? "" : "opacity:.45;text-decoration:line-through"}">${esc(k.replace("_", " "))}</span>`).join(" ")}</div>
        <div class="row" style="margin-top:12px"><a class="btn" href="#/xcodes">Xcode &amp; runtimes</a><a class="btn" href="#/devices">Simulators</a>${b.device_ui ? `<a class="btn primary" href="#/backends/${esc(b.name)}">Open ${esc(b.name)}'s own panel</a>` : ""}</div></div>`;
    }).join("")}</div>`;
  });
  if (one) {
    const ex = document.createElement("div"); ex.id = "bkEx"; $("#page").insertBefore(ex, $("#bkUI"));
    const drawEx = async () => {
      let r; try { r = await api(`/api/backends/${encodeURIComponent(one)}/extras`); } catch (e) { ex.innerHTML = `<div class="card"><div class="hint">${esc(e.message)}</div></div>`; return; }
      const v = r.value || {};
      let h = "";
      if (v.hosted) h += hostedCard(one, v.hosted);
      if (v.check) h += `<div class="card"><h2>Host check<span class="sp"></span>${v.check.ready ? pill("ready") : pill("not ready")}</h2>${(v.check.checks || []).map(c =>
        `<div class="check"><span>${pill(c.level === "ok" ? "ok" : c.level)}</span><b>${esc(c.name)}</b><span class="muted">${esc(String(c.detail || "").replace(/\u0000/g, ""))}${c.fix ? `<div class="fx">→ ${esc(c.fix)}</div>` : ""}</span></div>`).join("")}</div>`;
      if (v.state) { const st = v.state, u = st.update || {}, a = (st.aot || {}).progress || {};
        h += `<div class="card"><h2>Version and pre-translation</h2><div class="kv"><div>version</div><div>${esc(u.version)} (${esc(u.channel)})${u.release ? " · update available: " + esc(JSON.stringify(u.release)) : ""}${u.error ? ` · <span style="color:var(--bad)">${esc(u.error)}</span>` : ""}</div>
          <div>self-update</div><div>${u.supported ? "supported" : "not on this install (update the package)"}</div><div>AOT image</div><div>${esc(a.state || "")} ${esc(a.message || "")}</div>
          <div>running devices</div><div>${esc(st.running)} · ${mb(st.memory_mb)} in use</div><div>setup needed</div><div>${st.setup_needed ? "yes: open its panel's Setup page" : "no"}</div></div></div>`; }
      if (v.links) h += `<div class="card"><h2>Access links<span class="sp"></span></h2><div class="hint" style="margin-bottom:8px">Every link into ${esc(one)}'s device UI and MCP. graftdeck makes its own (graftdeck-…) for live screens and closes them with the session.</div>${v.links.length ? `<table><tr><th>Label</th><th>Role</th><th>Device</th><th>Expires</th><th></th></tr>${v.links.map(l =>
        `<tr><td>${esc(l.label)}</td><td><span class="chip">${esc(l.role)}</span></td><td class="mono small">${esc(l.phone || "every device")}</td><td class="small">${l.expires ? dt(l.expires * 1000) : "never"}</td><td><button class="btn danger" data-lk="${esc(l.id)}">Revoke</button></td></tr>`).join("")}</table>` : `<div class="hint">none</div>`}</div>`;
      if (v.limits) { const L = v.limits, set = L.settings || {};
        h += `<div class="card"><h2>Limits</h2><div class="hint" style="margin-bottom:8px">Host-wide limits and per-device caps (x86sim settings; change them in its own panel or its config).</div>
          <table><tr><th>Setting</th><th>Value</th><th>Default</th><th>What it does</th></tr>${Object.entries(set).map(([k, x]) => `<tr><td class="mono">${esc(k)}</td><td class="mono">${esc((L.config || {})[k] ?? "")}</td><td class="mono">${esc(x.default)}</td><td class="muted small">${esc(x.tip)}</td></tr>`).join("")}</table>
          ${Object.keys(L).filter(k => !["settings", "config", "owner"].includes(k)).map(k => `<details style="margin-top:8px"><summary>${esc(k)}</summary><pre>${esc(JSON.stringify(L[k], null, 2))}</pre></details>`).join("")}</div>`; }
      if (v.pools) h += `<div class="card"><h2>Pools</h2>${v.pools.length ? `<pre>${esc(JSON.stringify(v.pools, null, 2))}</pre>` : `<div class="hint">No pool. A pool keeps devices booted for agents and CI (x86sim pool up N).</div>`}</div>`;
      h += securityCard(one);
      if ((v.errors || []).length) h += `<div class="card"><div class="hint" style="color:var(--bad)">${v.errors.map(esc).join("<br>")}</div></div>`;
      if (!v.hosted && !v.check && !(v.errors || []).length && r.checking) { ex.innerHTML = `<div class="card"><div class="empty"><span class="spin"></span> reading ${esc(one)}'s state…</div></div>`; return; }
      const key = JSON.stringify(v).replace(/"screen_updated":"[^"]*"/, "");
      if (ex.dataset.key === key) return;
      ex.dataset.key = key;
      ex.innerHTML = h;
      ex.querySelectorAll("[data-lk]").forEach(b => b.onclick = async () => { if (!confirm("Revoke this link?")) return; try { await api(`/api/backends/${encodeURIComponent(one)}/links/${b.dataset.lk}/revoke`, {method: "POST"}); drawEx(); } catch (e) { toast(e.message, "bad"); } });
      const img = $("#hostedImg");
      if (img) { const tick = () => { if (document.body.contains(img)) img.src = `/api/backends/${encodeURIComponent(one)}/screen?ts=` + Date.now(); }; tick(); S.timers.push(setInterval(tick, 2000)); }
    };
    // the backend's state is read in the background: ask every 5 s (it redraws only when something changed)
    every(R(), drawEx);
    (async () => {
      const bs = await api("/api/backends");
      if (!(bs.find(b => b.name === one) || {}).device_ui) return; // no panel of its own (xnulinux)
      const el = $("#bkUI"); el.className = "card";
      el.innerHTML = `<h2>${esc(one)}'s own panel</h2><div class="empty"><span class="spin"></span></div>`;
      try {
        const r = await api(`/api/backends/${encodeURIComponent(one)}/ui`);
        el.innerHTML = `<h2>${esc(one)}'s own panel<span class="sp"></span><a class="btn" href="${esc(r.url)}" target="_blank" rel="noopener">${svg("ext")}New tab</a></h2>
          <div class="hint" style="margin-bottom:8px">Every device, runtimes, pre-translation, pools and its own settings, through Graftdeck's relay. Link expires ${tm(r.expires)}.</div>
          <iframe class="live-frame" src="${esc(r.url)}" allow="clipboard-read; clipboard-write; fullscreen" referrerpolicy="no-referrer"></iframe>`;
      } catch (e) { el.innerHTML = `<h2>${esc(one)}'s own panel</h2><div class="empty">${esc(e.message)}</div>`; }
    })();
  }
}

function hostedCard(name, h) {
  const kv = o => Object.entries(o || {}).map(([k, v]) => `<div class="mono">${esc(k)}</div><div class="mono">${esc(v)}</div>`).join("");
  return `<div class="card"><h2>Hosted macOS<span class="sp"></span>${h.guest_reachable ? pill("running") : pill(h.module_loaded ? "not answering" : "off")}</h2>
    <div class="grid g2"><div><img id="hostedImg" alt="hosted macOS screen" style="width:100%;border-radius:10px;border:1px solid var(--line);background:#000">
      <div class="hint">The macOS screen as its framebuffer shows it (refreshes every 2 s${h.screen_updated ? "; last frame " + ago(h.screen_updated) : ""}). Watch only: input goes through SSH or the backend's tools.</div></div>
    <div><div class="kv"><div>macOS</div><div>${esc(h.guest_os || "—")}</div><div>up</div><div>${esc(h.guest_uptime || "—")}</div><div>Linux host</div><div>${esc(h.linux_host)} · ${esc(h.linux_uptime || "")}</div>
      <div>Linux memory</div><div>${mb(h.linux_mem_available_mb)} free of ${mb(h.linux_mem_total_mb)}</div><div>module</div><div>${h.module_loaded ? "loaded" : "not loaded"}</div><div>service</div><div>${esc(h.service || "none (started by hand)")}</div><div>screen</div><div>${esc(h.screen || "—")}</div></div>
      <h2 class="muted small" style="margin-top:14px">MODULE PARAMETERS</h2><div class="kv">${kv(h.params)}</div>
      <h2 class="muted small" style="margin-top:14px">/etc/xnulinux.conf</h2><div class="kv">${kv(h.config)}</div>
      ${(h.notes || []).map(n => `<div class="hint" style="color:var(--warn);margin-top:6px">${esc(n)}</div>`).join("")}</div></div></div>`;
}
function securityCard(name) {
  const notes = {
    x86sim: ["A full agent link (or the owner token) acts on this machine as the user x86sim runs as: it can build, install and read files. Graftdeck gives agents its own scoped tokens instead.",
      "x86sim serve listens on plain HTTP; a LAN address or a public tunnel exposes it. Graftdeck's relay listens on 127.0.0.1 unless configured otherwise.",
      "Apple Account sign-in and Apple's licence acceptance stay with the person at the machine; no tool asks for Apple credentials."],
    xnulinux: ["One hosted macOS per Linux host (or VM): it is the tenant boundary.",
      "The hosted macOS runs with Apple's code-signing checks, SIP and file privacy relaxed; treat it as a lab system.",
      "The remote-GPU server, when used, has no authentication or encryption: keep it on a private network.",
      "macOS Software Update must stay off until xnulinux ships a kit for the new build."],
  }[name] || [];
  return notes.length ? `<div class="card"><h2>Security notes</h2>${notes.map(n => `<div class="hint" style="padding:4px 0">• ${esc(n)}</div>`).join("")}</div>` : "";
}

// ---------- logs ----------
function pageLogs() {
  $("#subtitle").textContent = "Graftdeck's own log: every component, every session";
  $("#page").innerHTML = `<div class="card"><div class="row" style="margin-bottom:10px"><input type="search" id="lq" placeholder="text" style="flex:1">
      <select id="ll"><option value="">all levels</option><option>INFO</option><option>WARN</option><option>ERROR</option><option>DEBUG</option></select>
      <input type="text" id="lc" placeholder="component (session, panel, mcp, relay, backend.x86sim…)"><input type="text" id="ls" placeholder="session id">
      <label class="row small"><input type="checkbox" id="lf" checked> follow</label></div><div id="lo"></div></div>`;
  const load = async () => {
    if (!$("#lf").checked && $("#lo").dataset.done) return;
    const q = new URLSearchParams({q: $("#lq").value, level: $("#ll").value, component: $("#lc").value, session: $("#ls").value, limit: 400});
    const l = await api("/api/logs?" + q);
    $("#lo").dataset.done = "1";
    $("#lo").innerHTML = l.length ? l.map(e => {
      const rest = Object.assign({}, e); ["ts", "level", "msg", "component", "event", "session_id", "actor", "duration_ms"].forEach(k => delete rest[k]);
      return `<div class="ev ${esc(e.level)}" style="grid-template-columns:78px 60px minmax(110px,150px) minmax(140px,210px) 1fr 70px"><span class="ts">${tm(e.ts)}</span><span class="src">${esc(e.level)}</span><span class="muted mono small">${esc(e.component)}</span><span class="e">${esc(e.event || e.msg)}</span>
        <span class="d">${esc(e.msg)}${e.session_id ? ` · <a href="#/sessions/${esc(e.session_id)}/timeline">${esc(e.session_id)}</a>` : ""}${e.actor ? " · " + esc(e.actor) : ""} <span class="mono muted">${esc(Object.keys(rest).length ? JSON.stringify(rest) : "")}</span></span><span class="ms">${dur(e.duration_ms)}</span></div>`;
    }).join("") : `<div class="empty">no matching lines</div>`;
  };
  ["lq", "ll", "lc", "ls"].forEach(i => $("#" + i).oninput = () => { delete $("#lo").dataset.done; load(); });
  every(R(), load);
}

// ---------- settings ----------
async function pageSettings() {
  $("#subtitle").textContent = "configuration of this installation";
  const c = await api("/api/config");
  const starter = c.text || `// ${c.file}: only the keys you change; every other value is a built-in default.\n{\n}\n`;
  $("#page").innerHTML = `<div class="grid g2"><div class="card"><h2>Configuration file<span class="sp"></span><span class="mono small" style="text-transform:none;letter-spacing:0">${esc(c.file)}</span></h2>
      <div class="hint" style="margin-bottom:8px">JSON with // comment lines. Saving validates it first (unknown keys and bad values are refused) and keeps the old file as .bak. Changes apply after a restart.</div>
      <textarea id="cfgT" spellcheck="false"></textarea>
      <div class="row" style="margin-top:10px"><button class="btn" id="cfgV">Check</button><button class="btn primary" id="cfgS">Save</button><button class="btn" id="cfgSR">Save and restart</button><span class="sp" style="flex:1"></span><button class="btn ghost" id="cfgR">Restart graftdeck</button></div>
      <div id="cfgMsg" class="hint" style="margin-top:8px"></div></div>
    <div class="card"><h2>Effective settings</h2><div class="hint" style="margin-bottom:8px">defaults + the file + GRAFTDECK_* environment${(c.env_overrides || []).length ? ` (set here: ${c.env_overrides.map(esc).join(", ")})` : ""}. Copy a key into the file to change it.</div><div id="cfgE" class="small"></div></div></div>
    <div class="card"><h2>Built-in defaults</h2><details><summary>show</summary><pre>${esc(JSON.stringify(c.defaults, null, 2))}</pre></details></div>`;
  $("#cfgT").value = starter;
  const tree = (o, path) => Object.entries(o || {}).map(([k, v]) => {
    const p = path ? path + "." + k : k;
    if (v && typeof v === "object" && !Array.isArray(v)) return `<details ${path ? "" : "open"}><summary class="mono">${esc(k)}</summary><div style="padding-left:14px">${tree(v, p)}</div></details>`;
    return `<div class="row" style="padding:2px 0"><span class="mono" style="color:var(--fg2)">${esc(k)}</span><span class="mono muted" style="overflow-wrap:anywhere">${esc(JSON.stringify(v))}</span></div>`;
  }).join("");
  $("#cfgE").innerHTML = tree(c.effective, "");
  const msg = (t, bad) => { $("#cfgMsg").innerHTML = `<span style="color:${bad ? "var(--bad)" : "var(--ok)"}">${esc(t)}</span>`; };
  $("#cfgV").onclick = async () => { try { await api("/api/config", {method: "PUT", body: {text: $("#cfgT").value, dry_run: true}}); msg("valid"); } catch (e) { msg(e.message, true); } };
  const save = async restart => { try { const r = await api("/api/config", {method: "PUT", body: {text: $("#cfgT").value, restart}}); msg("saved " + r.file + (restart ? " · restarting…" : " · restart to apply")); if (restart) waitBack(); } catch (e) { msg(e.message, true); } };
  $("#cfgS").onclick = () => save(false); $("#cfgSR").onclick = () => save(true);
  $("#cfgR").onclick = async () => { if (!confirm("Restart Graftdeck? Sessions keep running.")) return; try { await api("/api/restart", {method: "POST"}); msg("restarting…"); waitBack(); } catch (e) { msg(e.message, true); } };
}
function waitBack() {
  let n = 0; const t = setInterval(async () => { n++; try { await api("/api/info"); clearInterval(t); toast("Graftdeck is back", "ok"); route(); } catch (e) { if (n > 60) clearInterval(t); } }, 1500);
}
