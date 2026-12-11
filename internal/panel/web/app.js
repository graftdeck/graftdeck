"use strict";
// Graftdeck control panel. One page, hash routes. Signed out: #/login, #/setup, #/invite/<secret>, #/reset/<secret>.
// Signed in: #/home, #/sessions[/<id>[/<tab>]], #/agents, #/team, #/account, and for the installation's admins
// #/devices, #/xcodes, #/backends[/<name>], #/users, #/logs, #/settings. Everything comes from /api/* (same origin,
// the sign-in cookie).

// ---------- helpers ----------
const $ = (s, el = document) => el.querySelector(s);
const esc = s => String(s ?? "").replace(/[&<>"']/g, c => ({"&":"&amp;","<":"&lt;",">":"&gt;","\"":"&quot;","'":"&#39;"}[c]));
class HTTPError extends Error { constructor(msg, status) { super(msg); this.status = status; } }
async function api(path, opts = {}) {
  const o = {...opts, headers: {...(opts.headers || {})}};
  if (o.body && typeof o.body !== "string") { o.body = JSON.stringify(o.body); o.headers["Content-Type"] = "application/json"; }
  const r = await fetch(path, o);
  const ct = r.headers.get("content-type") || "";
  const body = ct.includes("json") ? await r.json() : await r.text();
  // signed out meanwhile: back to the sign-in page, unless this is already a page for signed-out visitors
  if (r.status === 401 && S.me && !path.startsWith("/api/auth/") && !/^#\/(invite|reset|setup|login|authorize)/.test(location.hash)) { S.me = null; showAuth("login"); }
  if (!r.ok) throw new HTTPError((body && body.error) || (typeof body === "string" ? body : r.statusText) || r.status, r.status);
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
  home:'<path d="M3 11l9-8 9 8"/><path d="M5 10v10h14V10"/><path d="M10 20v-6h4v6"/>',
  overview:'<path d="M3 13h8V3H3zM13 21h8V11h-8zM13 3v6h8V3zM3 21h8v-6H3z"/>',
  sessions:'<rect x="6" y="2" width="12" height="20" rx="3"/><path d="M11 18h2"/>',
  devices:'<rect x="2" y="4" width="13" height="16" rx="2"/><rect x="17" y="8" width="5" height="12" rx="1.5"/>',
  agents:'<rect x="4" y="7" width="16" height="12" rx="3"/><path d="M12 3v4M9 12h.01M15 12h.01M9 16h6"/>',
  team:'<circle cx="9" cy="8" r="3.5"/><path d="M2.5 20c1-3.5 3.5-5.5 6.5-5.5s5.5 2 6.5 5.5"/><circle cx="17" cy="9" r="2.5"/><path d="M16 14.5c2.6 0 4.6 1.8 5.5 4.5"/>',
  users:'<circle cx="12" cy="8" r="4"/><path d="M4 21c1.5-4 4.5-6 8-6s6.5 2 8 6"/>',
  xcodes:'<path d="M14 3l7 7-11 11H3v-7z"/><path d="M12 5l7 7"/>',
  backends:'<rect x="3" y="3" width="18" height="7" rx="2"/><rect x="3" y="14" width="18" height="7" rx="2"/><path d="M7 6.5h.01M7 17.5h.01"/>',
  logs:'<path d="M4 5h16M4 10h16M4 15h10M4 20h7"/>',
  settings:'<circle cx="12" cy="12" r="3"/><path d="M19.4 15a1.7 1.7 0 0 0 .3 1.8l.1.1a2 2 0 1 1-2.8 2.8l-.1-.1a1.7 1.7 0 0 0-1.8-.3 1.7 1.7 0 0 0-1 1.5V21a2 2 0 1 1-4 0v-.1a1.7 1.7 0 0 0-1.1-1.5 1.7 1.7 0 0 0-1.8.3l-.1.1a2 2 0 1 1-2.8-2.8l.1-.1a1.7 1.7 0 0 0 .3-1.8 1.7 1.7 0 0 0-1.5-1H3a2 2 0 1 1 0-4h.1a1.7 1.7 0 0 0 1.5-1.1 1.7 1.7 0 0 0-.3-1.8l-.1-.1a2 2 0 1 1 2.8-2.8l.1.1a1.7 1.7 0 0 0 1.8.3H9a1.7 1.7 0 0 0 1-1.5V3a2 2 0 1 1 4 0v.1a1.7 1.7 0 0 0 1 1.5 1.7 1.7 0 0 0 1.8-.3l.1-.1a2 2 0 1 1 2.8 2.8l-.1.1a1.7 1.7 0 0 0-.3 1.8V9a1.7 1.7 0 0 0 1.5 1H21a2 2 0 1 1 0 4h-.1a1.7 1.7 0 0 0-1.5 1z"/>',
  play:'<path d="M7 4v16l13-8z"/>', camera:'<path d="M3 7h4l2-3h6l2 3h4v13H3z"/><circle cx="12" cy="13" r="4"/>',
  rec:'<circle cx="12" cy="12" r="7"/>', stop:'<rect x="6" y="6" width="12" height="12" rx="2"/>', x:'<path d="M6 6l12 12M18 6L6 18"/>',
  ext:'<path d="M14 4h6v6M20 4l-9 9M18 14v6H4V6h6"/>', plus:'<path d="M12 5v14M5 12h14"/>', refresh:'<path d="M20 11a8 8 0 1 0-2.3 5.7M20 4v7h-7"/>',
  phone:'<rect x="7" y="2" width="10" height="20" rx="2.5"/><path d="M11 18h2"/>', upload:'<path d="M12 16V4M7 9l5-5 5 5"/><path d="M4 16v4h16v-4"/>',
  copy:'<rect x="9" y="9" width="11" height="11" rx="2"/><path d="M5 15V5a1 1 0 0 1 1-1h10"/>', out:'<path d="M15 4h4v16h-4M10 8l-4 4 4 4M6 12h10"/>'
}[n] || "");
const svg = n => `<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">${icon(n)}</svg>`;
// copyable shows a value with a copy button (tokens, links, commands)
const copyable = (v, pre = false) => `<div class="copy">${pre ? `<pre>${esc(v)}</pre>` : `<code>${esc(v)}</code>`}<button class="btn ghost" data-copy="${esc(v)}" title="copy">${svg("copy")}</button></div>`;
document.addEventListener("click", e => {
  const b = e.target.closest("[data-copy]"); if (!b) return;
  navigator.clipboard?.writeText(b.dataset.copy).then(() => toast("Copied", "ok"), () => toast("Copy failed: select and copy by hand", "bad"));
});

// ---------- state ----------
const S = {info: null, me: null, timers: [], es: null, route: [], sessionsTab: "live"};
const can = p => !!(S.me && (S.me.perms || []).includes(p));
function every(ms, fn) {
  const safe = async () => { try { await fn(); conn(null); } catch (e) { conn(e); } };
  safe(); S.timers.push(setInterval(safe, ms));
}
function conn(e) {
  const el = $("#conn"); if (!el) return;
  if (!e || e.status === 403) { el.style.display = "none"; return; }
  const m = String(e.message || e);
  el.textContent = /fetch|network|refused/i.test(m) ? "Graftdeck is not answering" : m.slice(0, 120);
  el.style.display = "";
}
const R = () => Math.max(1000, (S.info && S.info.refresh_ms) || 5000);
function clearPage() {
  S.timers.forEach(clearInterval); S.timers = []; if (S.es) { S.es.close(); S.es = null; }
  if (S.onResize) { removeEventListener("resize", S.onResize); S.onResize = null; }
  document.documentElement.classList.remove("stage"); document.body.classList.remove("menu-open");
}
// appName is what a session runs: the uploaded file's or repository's name, else the project folder's
const appName = s => s.stats?.source || (s.project ? s.project.split("/").pop() : "no app");
// The menu: everyone sees what their role allows; the installation's admins also see the Installation section.
const NAV = [
  ["home", "Home", "view"], ["sessions", "Sessions", "view"], ["agents", "AI agents", "view"], ["team", "Team", "view"],
  ["-", "Installation", "instance"],
  ["backends", "Engines", "instance"], ["devices", "Simulators", "instance"], ["xcodes", "Xcode", "instance"],
  ["users", "Users & organizations", "instance"], ["logs", "Logs", "instance"], ["settings", "Settings", "instance"]];
const PAGES = Object.fromEntries(NAV.filter(n => n[0] !== "-").map(n => [n[0], n[1]]).concat([["account", "Your account"]]));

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

// ---------- signing in ----------
function authCard(title, sub, body) {
  $("#auth").innerHTML = `<div class="auth-card card"><div class="brand"><div class="logo">G</div><div><b>${esc(S.name || "Graftdeck")}</b><small>iOS simulators for people and AI agents</small></div></div>
    <h1>${esc(title)}</h1>${sub ? `<div class="hint" style="margin-bottom:14px">${sub}</div>` : ""}<form id="af" autocomplete="on">${body}<div id="aMsg" class="hint bad-text" role="alert"></div></form></div>`;
}
const field = (id, label, type = "text", attrs = "") => `<label class="f">${esc(label)}<input id="${id}" type="${type}" ${attrs}></label>`;
function authErr(e) { $("#aMsg").textContent = e.message || e; }
function showAuth(kind, arg) {
  clearPage();
  $(".app").hidden = true; $("#auth").hidden = false;
  if (kind === "setup") {
    authCard("Create the owner account", `First visit of this installation. The setup code is in <code>panel.token</code> in Graftdeck's home folder on the machine it runs on (the installer printed it too).`,
      field("aCode", "Setup code", "password", 'autocomplete="off" required') + field("aName", "Your name", "text", 'autocomplete="name"') +
      field("aEmail", "E-mail", "email", 'autocomplete="email" required') + field("aPw", "Password (at least 10 characters)", "password", 'autocomplete="new-password" minlength="10" required') +
      field("aOrg", "Team or organization name", "text", 'placeholder="My team"') + `<button class="btn primary wide" type="submit">Create account</button>`);
    const code = new URLSearchParams(location.search).get("setup"); if (code) $("#aCode").value = code;
    $("#af").onsubmit = async e => { e.preventDefault(); try {
      await api("/api/auth/setup", {method: "POST", body: {code: $("#aCode").value.trim(), name: $("#aName").value, email: $("#aEmail").value, password: $("#aPw").value, org: $("#aOrg").value}});
      history.replaceState(null, "", location.pathname + "#/home"); boot(); } catch (x) { authErr(x); } };
  } else if (kind === "invite") {
    authCard("You are invited", "", `<div id="invInfo" class="empty"><span class="spin"></span></div>`);
    (async () => {
      let r; try { r = await api("/api/auth/invite", {method: "POST", body: {secret: arg}}); } catch (x) { $("#invInfo").innerHTML = `<div class="bad-text">${esc(x.message)}</div><a class="btn" href="#/login">Sign in</a>`; return; }
      const i = r.invite;
      const head = `<div class="hint" style="margin-bottom:12px"><b>${esc(i.by)}</b> invites you to <b>${esc(i.org_name)}</b> as <b>${esc(i.role)}</b>. The invitation expires ${dt(i.expires)}.</div>`;
      if (r.signed_in) {
        $("#invInfo").outerHTML = head + `<div class="hint">You are signed in as ${esc(r.you)}.</div><button class="btn primary wide" type="submit">Join ${esc(i.org_name)}</button>`;
      } else {
        $("#invInfo").outerHTML = head + field("aName", "Your name", "text", 'autocomplete="name"') +
          field("aEmail", "E-mail", "email", `autocomplete="email" required ${i.email ? `value="${esc(i.email)}" readonly` : ""}`) +
          field("aPw", "Choose a password (at least 10 characters)", "password", 'autocomplete="new-password" minlength="10" required') +
          `<button class="btn primary wide" type="submit">Create account and join</button><div class="hint" style="margin-top:10px">Already have an account here? <a href="#/login?next=invite/${esc(arg)}">Sign in first</a>, then open the link again.</div>`;
      }
      $("#af").onsubmit = async e => { e.preventDefault(); try {
        const b = {secret: arg}; if (!r.signed_in) Object.assign(b, {name: $("#aName").value, email: $("#aEmail").value, password: $("#aPw").value});
        await api("/api/auth/invite/accept", {method: "POST", body: b}); toast("Welcome to " + i.org_name, "ok");
        history.replaceState(null, "", location.pathname + "#/home"); boot(); } catch (x) { authErr(x); } };
    })();
  } else if (kind === "reset") {
    authCard("Set a new password", "", `<div id="rsInfo" class="empty"><span class="spin"></span></div>`);
    (async () => {
      let r; try { r = await api("/api/auth/reset", {method: "POST", body: {secret: arg}}); } catch (x) { $("#rsInfo").innerHTML = `<div class="bad-text">${esc(x.message)}</div>`; return; }
      $("#rsInfo").outerHTML = `<div class="hint" style="margin-bottom:12px">For <b>${esc(r.email)}</b>. Every browser signed in to this account is signed out.</div>` +
        field("aPw", "New password (at least 10 characters)", "password", 'autocomplete="new-password" minlength="10" required') + `<button class="btn primary wide" type="submit">Set password</button>`;
      $("#af").onsubmit = async e => { e.preventDefault(); try {
        await api("/api/auth/reset/use", {method: "POST", body: {secret: arg, password: $("#aPw").value}}); toast("Password set: sign in", "ok"); location.hash = "#/login"; } catch (x) { authErr(x); } };
    })();
  } else if (kind === "authorize") {
    authCard("Connect an AI agent", "", `<div id="azInfo" class="empty"><span class="spin"></span></div>`);
    (async () => {
      let r; try { r = await api("/api/oauth/consent", {method: "POST", body: {query: arg}}); } catch (x) { $("#azInfo").innerHTML = `<div class="bad-text">${esc(x.message)}</div>`; return; }
      const cur = S.me.org?.id;
      $("#azInfo").outerHTML = `<div class="hint" style="margin-bottom:12px"><b>${esc(r.client)}</b> wants to use Graftdeck as you (${esc(S.me.user?.email || "")}): open sessions, run apps and drive its simulators.
          ${r.loopback ? `It runs on your computer (it answers at ${esc(r.redirect_host)}). Approve only if you just started it.` : `It answers at <b>${esc(r.redirect_host)}</b>.`}</div>
        <label class="f">In organization<select id="azO">${(r.orgs || []).map(o => `<option value="${esc(o.id)}" ${o.id === cur ? "selected" : ""}>${esc(o.name)} (${esc(o.role)})</option>`).join("")}</select></label>
        <label class="f">With at most the role<select id="azR"><option value="viewer">viewer: watch only</option><option value="developer" selected>developer: run apps, drive its own sessions</option><option value="admin">admin: every session of the organization</option></select></label>
        <label class="f">For<select id="azD"><option value="1">1 day</option><option value="7">7 days</option><option value="30" selected>${Math.min(30, r.max_days)} days</option></select></label>
        <div class="row"><button class="btn ghost" type="button" id="azNo">Deny</button><span style="flex:1"></span><button class="btn primary" type="submit">Allow</button></div>
        <div class="hint">You can revoke it at any time on the AI agents page.</div>`;
      const decide = async approve => { try {
        const d = await api("/api/oauth/decide", {method: "POST", body: {query: arg, approve, org: $("#azO")?.value, role: $("#azR")?.value, days: +($("#azD")?.value || 30)}});
        $("#auth").innerHTML = `<div class="auth-card card"><h1>${approve ? "Connected" : "Denied"}</h1><div class="hint">${approve ? "Return to your agent: it is signed in." : "Nothing was shared."} You can close this tab.</div></div>`;
        location.href = d.redirect; } catch (x) { authErr(x); } };
      $("#af").onsubmit = e => { e.preventDefault(); decide(true); }; $("#azNo").onclick = () => decide(false);
    })();
  } else {
    authCard("Sign in", "", field("aEmail", "E-mail", "email", 'autocomplete="username" required autofocus') + field("aPw", "Password", "password", 'autocomplete="current-password" required') +
      `<button class="btn primary wide" type="submit">Sign in</button><div class="hint" style="margin-top:12px">Forgot your password? Ask an admin of this installation for a reset link (Users page), or run <code>graftdeck users reset you@example.com</code> on its machine.</div>`);
    $("#af").onsubmit = async e => { e.preventDefault(); try {
      await api("/api/auth/login", {method: "POST", body: {email: $("#aEmail").value, password: $("#aPw").value}});
      const next = new URLSearchParams(location.hash.slice(location.hash.indexOf("?") + 1)).get("next");
      location.hash = next ? "#/" + next : "#/home"; boot(); } catch (x) { authErr(x); } };
  }
}

// ---------- chrome: nav, organization, account, meters ----------
function renderNav() {
  const cur = S.route[0] || "home";
  const live = S.info?.counts?.live ?? "";
  $("#nav").innerHTML = NAV.filter(([k, , p]) => can(p)).map(([k, l]) => k === "-" ? `<div class="navhead">${esc(l)}</div>` :
    `<a href="#/${k}" class="${k === cur ? "on" : ""}">${svg(k)}${esc(l)}${k === "sessions" && live !== "" && live > 0 ? `<span class="cnt">${live}</span>` : ""}</a>`).join("");
}
function renderAccount() {
  const me = S.me; if (!me) return;
  const orgs = me.orgs || [];
  $("#orgSel").innerHTML = orgs.length > 1 || me.instance_admin ? `<select id="orgPick" title="organization" aria-label="organization">${orgs.map(o => `<option value="${esc(o.id)}" ${o.id === me.org?.id ? "selected" : ""}>${esc(o.name)}</option>`).join("")}
      ${me.org && !orgs.some(o => o.id === me.org.id) ? `<option value="${esc(me.org.id)}" selected>${esc(me.org.name)} (as admin)</option>` : ""}</select>` : `<span class="orgname">${esc(me.org?.name || "")}</span>`;
  const pick = $("#orgPick"); if (pick) pick.onchange = async () => { try { await api("/api/me/org", {method: "POST", body: {org: pick.value}}); await loadMe(); route(); } catch (e) { toast(e.message, "bad"); } };
  $("#userBtn").innerHTML = `<span class="avatar">${esc((me.user?.name || me.user?.email || "?")[0].toUpperCase())}</span><span class="uname">${esc(me.user?.name || me.user?.email || me.name)}</span><span class="chip">${esc(me.role || "")}</span>`;
}
$("#userBtn").onclick = () => { location.hash = "#/account"; };
// on a phone the menu folds into a button; picking a page closes it
$("#menuBtn").onclick = () => { const open = document.body.classList.toggle("menu-open"); $("#menuBtn").setAttribute("aria-expanded", open); };
$("#nav").addEventListener("click", e => { if (e.target.closest("a")) document.body.classList.remove("menu-open"); });
function meter(el, label, pct, text) {
  el.innerHTML = `${label} <span class="bar"><i style="width:${Math.max(0, Math.min(100, pct || 0)).toFixed(0)}%"></i></span> ${text}`;
}
async function refreshInfo() {
  if (!S.me || !$("#auth").hidden) return; // nothing to refresh behind a sign-in, invitation or reset page
  try {
    S.info = await api("/api/info");
    const i = S.info;
    $("#brandName").textContent = i.name; $("#logo").textContent = (i.name || "G")[0];
    $("#brandVer").textContent = "v" + i.version; document.title = i.name + " · " + (PAGES[S.route[0] || "home"] || "");
    const admin = can("instance");
    ["#mCPU", "#mMEM", "#mDISK"].forEach(s => $(s).hidden = !admin);
    if (i.host && admin) {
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
$("#signOut").onclick = async () => { try { await api("/api/auth/logout", {method: "POST"}); } catch (e) {} S.me = null; location.hash = "#/login"; showAuth("login"); };

// ---------- router ----------
async function loadMe() { S.me = await api("/api/me"); renderAccount(); }
function route() {
  clearPage();
  const h = location.hash.replace(/^#\/?/, "");
  const [path] = h.split("?");
  S.route = (path || "home").split("/").map(decodeURIComponent);
  const p = S.route[0];
  if (p === "authorize") { const q = h.slice(h.indexOf("?") + 1); if (!S.me) { location.hash = "#/login?next=" + encodeURIComponent("authorize?" + q); return; } return showAuth("authorize", q); }
  if (["invite", "reset", "setup", "login"].includes(p)) { if (p === "invite" || p === "reset") return showAuth(p, S.route[1]); if (S.me) { location.hash = "#/home"; return; } return showAuth(p); }
  if (!S.me) return boot();
  $(".app").hidden = false; $("#auth").hidden = true;
  const pages = {home: pageHome, sessions: pageSessions, agents: pageAgents, team: pageTeam, account: pageAccount,
    devices: pageDevices, xcodes: pageXcodes, backends: pageBackends, users: pageUsers, logs: pageLogs, settings: pageSettings};
  const need = (NAV.find(n => n[0] === p) || [])[2];
  const fn = pages[p] && (!need || can(need)) ? pages[p] : pageHome;
  $("#title").textContent = PAGES[fn === pageHome ? "home" : p] || "Home"; $("#subtitle").textContent = "";
  renderNav();
  fn();
}
addEventListener("hashchange", route);
async function boot() {
  const r0 = (location.hash.replace(/^#\/?/, "").split("/")[0] || "").split("?")[0];
  if (r0 === "invite" || r0 === "reset" || r0 === "authorize") { try { S.me = await api("/api/me"); renderAccount(); } catch (e) { S.me = null; } return route(); }
  let st; try { st = await api("/api/auth/state"); } catch (e) { $("#auth").hidden = false; $("#auth").innerHTML = `<div class="auth-card card"><h1>Graftdeck is not answering</h1><div class="hint">${esc(e.message)}</div></div>`; return; }
  S.name = st.name;
  if (st.setup_needed) return showAuth("setup");
  if (!st.signed_in) return showAuth("login");
  try { await loadMe(); } catch (e) { return showAuth("login"); }
  await refreshInfo();
  if (!location.hash || ["#/login", "#/setup", "#/"].includes(location.hash.split("?")[0])) history.replaceState(null, "", location.pathname + "#/home");
  route();
}
boot();

// ---------- home ----------
function pageHome() {
  const me = S.me, first = (me.user?.name || "").split(" ")[0];
  $("#subtitle").textContent = me.org ? me.org.name : "";
  $("#page").innerHTML = `<div class="hero"><div><h2 class="hello">${first ? "Hi " + esc(first) + "." : "Welcome."}</h2>
      <div class="hint">Run an iOS app on a simulator, watch it live, and let AI agents do the same: everything they do is recorded.</div></div></div>
    ${can("use") ? `<div class="grid g2 actions">
      <button class="action" id="hRun">${svg("play")}<span><b>Run an app</b><small>Pick the app, a device and an iOS version. It builds, installs and opens; you get the live screen.</small></span></button>
      <button class="action" id="hSim">${svg("phone")}<span><b>Open a simulator</b><small>An empty device with its live screen: install from a link, try the system, hand it to an agent.</small></span></button></div>`
      : `<div class="card"><div class="hint">You are a <b>viewer</b> in ${esc(me.org?.name || "this organization")}: you can watch sessions and their history. Ask an admin for the developer role to run apps.</div></div>`}
    <div id="hSetup"></div>
    <div class="grid g2"><div class="card" id="hMine"><h2>Your sessions</h2></div><div class="card" id="hTeam"><h2>Team's live sessions</h2></div></div>`;
  if ($("#hRun")) { $("#hRun").onclick = () => runDialog(true); $("#hSim").onclick = () => runDialog(false); }
  const row = s => `<tr class="click" onclick="location.hash='#/sessions/${esc(s.id)}'"><td>${pill(s.state)}</td><td class="nw"><b>${esc(s.device)}</b><div class="hint">${esc(appName(s))}</div></td>
    <td class="nw">${esc(s.actor.kind === "agent" ? "🤖 " : "")}${esc(s.actor.name)}</td><td class="muted small nw">${ago(s.created)}</td></tr>`;
  every(R(), async () => {
    const all = await api("/api/sessions?live=1");
    const mine = all.filter(s => s.mine), others = all.filter(s => !s.mine);
    $("#hMine").innerHTML = `<h2>Your sessions</h2>` + (mine.length ? `<table>${mine.map(row).join("")}</table>` : `<div class="empty">No live session of yours.${can("use") ? " Run an app or open a simulator above." : ""}</div>`);
    $("#hTeam").innerHTML = `<h2>Team's live sessions</h2>` + (others.length ? `<table>${others.map(row).join("")}</table>` : `<div class="empty">Nobody else has a live session. Agents' sessions show here too.</div>`);
    if (can("instance")) setupChecklist();
  });
}

// The installation's first steps, for its admins, until each is done.
async function setupChecklist() {
  const el = $("#hSetup"); if (!el) return;
  let tok = {agent: [], personal: []}, org = {members: []}, hist = [];
  try { [tok, org, hist] = await Promise.all([api("/api/tokens"), api("/api/org"), api("/api/sessions")]); } catch (e) {}
  const bs = S.info?.backends || [];
  const steps = [
    [bs.some(b => !(b.health || {}).error), "An engine is ready", bs.length ? bs.map(b => b.name + ((b.health || {}).error ? " (not answering)" : "")).join(", ") : "none configured", "#/backends"],
    [hist.length > 0, "Run a first app", "Run an app above: it opens a simulator and shows its live screen.", "#/home"],
    [tok.agent.length + tok.personal.length > 0, "Connect an AI agent", "One command for Claude Code, Codex, Gemini CLI or any MCP client.", "#/agents"],
    [(org.members || []).length > 1, "Invite your team", "Send a link; they choose their own password.", "#/team"]];
  if (steps.every(s => s[0])) { el.innerHTML = ""; return; }
  el.innerHTML = `<div class="card"><h2>Getting started<span class="sp"></span><span class="muted small">${steps.filter(s => s[0]).length} of ${steps.length}</span></h2>
    <div class="steps">${steps.map(([ok, t, d, href]) => `<a class="step ${ok ? "done" : ""}" href="${href}"><span class="tick">${ok ? "✓" : ""}</span><span><b>${esc(t)}</b><small>${esc(d)}</small></span></a>`).join("")}</div></div>`;
}

// ---------- run an app / open a simulator ----------
async function runDialog(withApp) {
  const m = document.createElement("div"); m.className = "modal";
  m.innerHTML = `<div class="card" role="dialog" aria-modal="true" aria-labelledby="rdT"><h2 id="rdT">${withApp ? "Run an app" : "Open a simulator"}</h2><div class="empty"><span class="spin"></span> reading the engines…</div></div>`;
  document.body.appendChild(m);
  m.onclick = e => { if (e.target === m) m.remove(); };
  let o;
  try {
    o = await api("/api/options");
    for (let i = 0; i < 6 && o.backends.some(b => b.models_checking && !(b.models || []).length); i++) { await new Promise(r => setTimeout(r, 1500)); o = await api("/api/options"); }
  } catch (e) { m.querySelector(".card").innerHTML = `<h2>Cannot start</h2><div class="hint bad-text">${esc(e.message)}</div>`; return; }
  const models = b => (o.backends.find(x => x.name === b) || {}).models || [];
  const runtimes = b => (o.backends.find(x => x.name === b) || {}).runtimes || [];
  const multi = o.backends.length > 1;
  m.querySelector(".card").innerHTML = `<h2>${withApp ? "Run an app" : "Open a simulator"}</h2>
    ${withApp ? `<div class="srcs" role="radiogroup" aria-label="Where the app comes from">${(o.sources || [{id: "server", label: "A project on the server"}]).map((s, i) =>
      `<label class="srccard"><input type="radio" name="src" value="${esc(s.id)}" ${i === 0 ? "checked" : ""}><span><b>${esc(s.label)}</b><small>${esc(s.hint || "")}</small></span></label>`).join("")}</div>
      <div id="srcBox"></div>` : ""}
    <div class="grid g2">
      <label class="f">Device<select id="rdD"></select></label>
      <label class="f">iOS version<select id="rdV"></select></label></div>
    ${multi ? `<label class="f">Engine<select id="rdB">${o.backends.map(b => `<option ${b.default ? "selected" : ""}>${esc(b.name)}</option>`).join("")}</select></label>` : ""}
    <div class="hint">A device that was off takes a few minutes to start; the session shows up at once and follows it.</div>
    <div class="row" style="justify-content:flex-end;margin-top:12px"><button class="btn ghost" id="rdC">Cancel</button><button class="btn primary" id="rdO">${svg(withApp ? "play" : "phone")}${withApp ? "Run" : "Open"}</button></div>`;
  const be = () => multi ? $("#rdB", m).value : o.backends[0]?.name;
  const fill = () => {
    const ms = models(be()); $("#rdD", m).innerHTML = (ms.length ? ms : [o.default_device]).map(d => `<option ${d === o.default_device ? "selected" : ""}>${esc(d)}</option>`).join("");
    const rs = runtimes(be()); $("#rdV", m).innerHTML = rs.length ? rs.map((r, i) => `<option value="${esc(r.build || "")}" ${i === 0 ? "selected" : ""}>${esc(r.name)}${r.build ? " (" + esc(r.build) + ")" : ""}</option>`).join("") : `<option value="">${esc((o.backends.find(x => x.name === be()) || {}).runtime_note || "the engine's newest")}</option>`;
  };
  fill(); if (multi) $("#rdB", m).onchange = fill;
  const drawSrc = () => {
    if (!withApp) return;
    const src = m.querySelector("input[name=src]:checked").value;
    const box = $("#srcBox", m);
    if (src === "server") box.innerHTML = o.projects.length ? `<label class="f">Project<select id="rdP">${o.projects.map(p => `<option>${esc(p)}</option>`).join("")}</select></label>`
      : `<div class="hint">No project on the server yet${can("instance") ? ` (folder <code>${esc(o.projects_dir)}</code>)` : ""}. Upload one instead.</div>`;
    else if (src === "upload") box.innerHTML = `<label class="f">Your app: a project folder as .zip, or a built .app (zipped) or .ipa<input type="file" id="rdF" accept=".zip,.ipa,.tar,.tgz,.gz"></label><div id="rdProg" class="hint"></div>`;
    else if (src === "git") box.innerHTML = `<label class="f">Git repository (https)<input type="url" id="rdG" placeholder="https://github.com/you/app.git"></label><label class="f">Branch or tag (optional)<input type="text" id="rdGB" placeholder="main"></label>`;
  };
  m.querySelectorAll("input[name=src]").forEach(r => r.onchange = drawSrc); drawSrc();
  $("#rdC", m).onclick = () => m.remove();
  $("#rdO", m).onclick = async () => {
    const btn = $("#rdO", m); btn.disabled = true;
    try {
      const body = {backend: be(), device: $("#rdD", m).value, runtime: $("#rdV", m).value, run: withApp};
      if (withApp) {
        const src = m.querySelector("input[name=src]:checked").value;
        if (src === "server") { if (!$("#rdP", m)) throw new Error("pick a project"); body.project = $("#rdP", m).value; }
        if (src === "upload") { const f = $("#rdF", m).files[0]; if (!f) throw new Error("choose a file"); body.upload = await uploadFile(f, $("#rdProg", m)); }
        if (src === "git") { body.git = $("#rdG", m).value.trim(); body.git_ref = $("#rdGB", m).value.trim(); if (!body.git) throw new Error("enter the repository's address"); }
      }
      const j = await api("/api/sessions", {method: "POST", body});
      m.remove(); toast((withApp ? "Starting " : "Opening ") + body.device + "…", "ok"); location.hash = "#/sessions/" + j.session_id;
    } catch (e) { toast(e.message, "bad"); btn.disabled = false; }
  };
}

// uploadFile sends a file in chunks; a chunk that fails is retried from where the server says it stopped.
async function uploadFile(f, prog) {
  const st = await api("/api/uploads", {method: "POST", body: {name: f.name, size: f.size}});
  const url = st.url, chunk = st.chunk || (8 << 20);
  let off = 0, tries = 0;
  while (off < f.size) {
    const end = Math.min(f.size, off + Math.min(chunk, 16 << 20));
    try {
      const r = await fetch(url, {method: "PUT", headers: {"Upload-Offset": String(off), "Content-Type": "application/octet-stream"}, body: f.slice(off, end)});
      const nxt = r.headers.get("Upload-Offset");
      if (!r.ok && r.status !== 409) throw new Error((await r.json().catch(() => ({}))).error || r.statusText);
      off = nxt != null ? +nxt : end; tries = 0;
    } catch (e) {
      if (++tries > 5) throw e;
      await new Promise(r => setTimeout(r, 1000 * tries));
      try { off = (await api(url)).received; } catch (x) {}
    }
    if (prog) prog.textContent = `uploading ${f.name}: ${(100 * off / f.size).toFixed(0)}% of ${mb(f.size / 1048576)}`;
  }
  if (prog) prog.textContent = "uploaded " + f.name;
  return st.upload.id;
}

// ---------- sessions ----------
function pageSessions() {
  const id = S.route[1];
  $("#page").innerHTML = `<div class="split"><div class="card"><h2>Sessions<span class="sp"></span>${can("use") ? `<button class="btn primary" id="sNew">${svg("plus")}New</button>` : ""}</h2>
      <div class="row" style="margin-bottom:10px"><div class="tabs" style="margin:0;border:none"><button data-t="live">Live</button><button data-t="all">History</button></div><input type="search" id="sQ" placeholder="filter" aria-label="filter sessions" style="flex:1"></div>
      <div class="list" id="sList"></div></div>
    <div class="card" id="sDetail">${id ? "" : `<div class="empty">Pick a session to see its live screen, apps, timeline, logs and media.</div>`}</div></div>`;
  if ($("#sNew")) $("#sNew").onclick = () => runDialog(true);
  document.querySelectorAll("[data-t]").forEach(b => { b.classList.toggle("on", b.dataset.t === S.sessionsTab); b.onclick = () => { S.sessionsTab = b.dataset.t; route(); }; });
  $("#sQ").oninput = () => drawList();
  let list = [];
  const drawList = () => {
    const q = $("#sQ").value.toLowerCase();
    const l = list.filter(s => !q || JSON.stringify([s.id, s.backend, s.device, s.actor, s.state, s.project]).toLowerCase().includes(q));
    $("#sList").innerHTML = l.length ? l.map(s => `<div class="item ${s.id === id ? "sel" : ""}" onclick="location.hash='#/sessions/${esc(s.id)}'">
      <div class="t"><b>${esc(s.device)}</b>${pill(s.state)}</div>
      <div class="m">${esc(appName(s))} · ${esc(s.actor.kind === "agent" ? "agent " : "")}${esc(s.actor.name)}${s.mine ? " (you)" : ""} · ${ago(s.created)}</div></div>`).join("") : `<div class="empty">none</div>`;
  };
  every(R(), async () => { list = await api("/api/sessions" + (S.sessionsTab === "live" ? "?live=1" : "")); drawList(); });
  if (id) sessionDetail(id, S.route[2] || "live");
}

async function sessionDetail(id, tab) {
  let d;
  try { d = await api("/api/sessions/" + encodeURIComponent(id)); } catch (e) { $("#sDetail").innerHTML = `<div class="empty">${esc(e.message)}</div>`; return; }
  const s = d.session, caps = d.caps || {}, live = ["ready"].includes(s.state), drive = d.can_drive;
  $("#subtitle").textContent = s.device + " · " + s.id;
  const tabs = [["live", "Live screen"], ["apps", "Apps"], ["timeline", "Timeline"], ["logs", "Logs"], ["media", "Media"], ["overview", "Details"]];
  if (S.info?.allow_exec) tabs.push(["console", "Console"]);
  const rec = s.stats && s.stats.recording;
  // the live screen gets the whole width and the window's height: one scrolling area (the device page's own), not two
  const stage = tab === "live" && s.state === "ready";
  document.documentElement.classList.toggle("stage", stage);
  $("#sDetail").innerHTML = `<div class="row dhead" style="margin-bottom:12px">${stage ? `<a class="btn ghost back" href="#/sessions" title="all sessions">← Sessions</a>` : ""}<div><div class="row"><b>${esc(s.device)}</b>${pill(s.state)}${drive ? "" : '<span class="chip">watch only</span>'}</div>
      <div class="hint">${esc(appName(s))} · opened by ${esc(s.actor.kind === "agent" ? "agent " : "")}${esc(s.actor.name)}${d.mine ? " (you)" : ""} ${ago(s.created)} · ${esc(s.backend)}</div>
      ${s.reason ? `<div class="hint" style="color:${s.state === "closed" ? "var(--muted)" : "var(--bad)"}">${esc(s.reason)}</div>` : ""}</div>
      <span style="flex:1"></span>
      <div class="row">${live && drive ? `<button class="btn primary" id="aRun" ${s.project ? "" : "disabled title='no app in this session'"}>${svg("play")}Build &amp; run</button>
        <button class="btn" id="aShot">${svg("camera")}Screenshot</button>
        ${caps.record ? `<button class="btn" id="aRec">${svg(rec ? "stop" : "rec")}${rec ? "Stop recording" : "Record"}</button>` : ""}` : ""}
        ${drive && ["ready", "lost", "preparing"].includes(s.state) ? `<button class="btn danger" id="aDown">${svg("x")}Close</button>` : ""}</div></div>
    <div class="tabs" role="tablist">${tabs.map(([k, l]) => `<button role="tab" aria-selected="${k === tab}" class="${k === tab ? "on" : ""}" onclick="location.hash='#/sessions/${esc(id)}/${k}'">${l}</button>`).join("")}</div>
    <div id="tab"></div>`;
  const act = async (fn, okMsg) => { try { const r = await fn(); if (okMsg) toast(okMsg, "ok"); return r; } catch (e) { toast(e.message, "bad"); } };
  if ($("#aRun")) $("#aRun").onclick = () => act(() => api(`/api/sessions/${id}/run`, {method: "POST", body: {}}), "Building… the timeline follows it");
  if ($("#aShot")) $("#aShot").onclick = () => act(() => api(`/api/sessions/${id}/screenshot`, {method: "POST"}), "Screenshot saved (Media)");
  if ($("#aRec")) $("#aRec").onclick = async () => { await act(() => api(`/api/sessions/${id}/record/${rec ? "stop" : "start"}`, {method: "POST", body: {}}), rec ? "Recording saved (Media)" : "Recording…"); route(); };
  if ($("#aDown")) $("#aDown").onclick = () => { if (confirm("Close this session? Its simulator is released; its history stays.")) act(() => api(`/api/sessions/${id}/down`, {method: "POST"}), "Closing…").then(() => setTimeout(route, 1500)); };
  ({live: tabLive, overview: tabOverview, apps: tabApps, timeline: tabTimeline, logs: tabLogs, media: tabMedia, console: tabConsole}[tab] || tabLive)(id, d);
}

async function tabLive(id, d) {
  const s = d.session, el = $("#tab");
  if (s.state === "preparing") { el.innerHTML = `<div class="empty"><span class="spin"></span> The simulator is starting. A device that was off takes a few minutes; the timeline shows each step.</div>`;
    S.timers.push(setTimeout(() => { if (location.hash.includes(id)) route(); }, 8000)); return; }
  if (s.state !== "ready") { el.innerHTML = `<div class="empty">The live screen is there while the session is ready (it is ${esc(s.state)}).</div>`; return; }
  if (!d.caps.live) {
    el.innerHTML = `<div class="hint" style="margin-bottom:8px">${esc(s.backend)} has no live screen with touch; this view refreshes a screenshot.</div><div class="shots"><img id="lvImg" alt="screen"></div>`;
    if (!d.can_drive) return;
    const shot = async () => { try { const r = await api(`/api/sessions/${id}/screenshot`, {method: "POST"}); $("#lvImg").src = `/api/sessions/${id}/files/screenshots/${encodeURIComponent(r.file)}`; } catch (e) {} };
    every(8000, shot); return;
  }
  el.innerHTML = `<div class="empty"><span class="spin"></span> opening the screen…</div>`;
  try {
    const r = await api(`/api/sessions/${id}/live`);
    el.innerHTML = `<div class="live-wrap"><div class="row"><span class="hint">${r.control ? "Touch, type and use the buttons here; an agent on this session sees the same device." : "Watch only: the session's owner or an admin drives it."} Link expires ${tm(r.expires)}.</span><span style="flex:1"></span><a class="btn" href="${esc(r.url)}" target="_blank" rel="noopener">${svg("ext")}Open in a new tab</a></div>
      <iframe class="live-frame" title="live screen of ${esc(s.device)}" src="${esc(r.url)}" allow="clipboard-read; clipboard-write; fullscreen" referrerpolicy="no-referrer"></iframe></div>`;
    // the frame takes the window's remaining height, so the page itself does not scroll under it
    const fit = () => { const f = el.querySelector(".live-frame"); if (!f) return; const top = f.getBoundingClientRect().top;
      f.style.height = Math.max(420, innerHeight - top - (innerWidth <= 760 ? 8 : 20)) + "px"; };
    fit(); S.onResize = fit; addEventListener("resize", fit);
  } catch (e) { el.innerHTML = `<div class="empty">${esc(e.message)}</div>`; }
}

// ---------- AI agents ----------
function pageAgents() {
  $("#subtitle").textContent = "connect Claude Code, Codex, Gemini CLI or any MCP client";
  const url = location.origin + "/mcp";
  $("#page").innerHTML = `<div class="card"><h2>1 · Make a token</h2>
      <div class="hint" style="margin-bottom:10px">An agent signs in with a token. A <b>personal</b> token acts as you (your role, your sessions). ${can("tokens") ? "An <b>agent</b> token is a separate team member with its own role (for a shared bot or CI)." : ""} A token is shown once; revoke it here at any time.</div>
      <div class="row"><input type="text" id="tkL" placeholder="name, e.g. claude-laptop" aria-label="token name">
        ${can("tokens") ? `<select id="tkK" aria-label="kind"><option value="personal">personal (acts as you)</option><option value="agent">agent (its own role)</option></select>
        <select id="tkR" aria-label="role"><option value="developer">developer</option><option value="viewer">viewer</option>${can("manage") ? '<option value="admin">admin</option>' : ""}</select>` : ""}
        <select id="tkT" aria-label="expiry"><option value="1">1 day</option><option value="7">7 days</option><option value="30" selected>30 days</option></select>
        <button class="btn primary" id="tkC">Create token</button></div>
      <div id="tkNew"></div></div>
    <div class="card"><h2>2 · Add Graftdeck to your agent</h2><div class="hint" style="margin-bottom:10px">Replace <code>TOKEN</code> with the token. The MCP address is <code>${esc(url)}</code>.</div>
      <div class="tabs" id="clTabs"></div><div id="clBody"></div></div>
    <div class="grid g2"><div class="card"><h2>Your tokens</h2><div id="tkMine"></div></div>${can("tokens") ? `<div class="card"><h2>Agent tokens of ${esc(S.me.org?.name || "the organization")}</h2><div id="tkAgents"></div></div>` : ""}</div>
    <div class="card"><h2>What an agent can do<span class="sp"></span><span class="muted small" id="agN"></span></h2><div id="agTools" class="small"><span class="spin"></span></div></div>
    ${can("instance") ? `<div class="card"><h2>Agents seen by the engines</h2><div id="agList"></div></div>` : ""}`;
  const clients = [
    ["Claude Code", `claude mcp add --transport http graftdeck ${url} --header "Authorization: Bearer TOKEN"`],
    ["Codex", `# ~/.codex/config.toml\n[mcp_servers.graftdeck]\nurl = "${url}"\nbearer_token_env_var = "GRAFTDECK_TOKEN"\n\n# then: export GRAFTDECK_TOKEN=TOKEN`],
    ["Gemini CLI", `# ~/.gemini/settings.json\n{"mcpServers": {"graftdeck": {"httpUrl": "${url}",\n  "headers": {"Authorization": "Bearer TOKEN"}}}}`],
    ["VS Code", `// .vscode/mcp.json\n{"servers": {"graftdeck": {"type": "http", "url": "${url}",\n  "headers": {"Authorization": "Bearer TOKEN"}}}}`],
    ["Any MCP client", `Transport: Streamable HTTP\nURL:       ${url}\nHeader:    Authorization: Bearer TOKEN`]];
  if (can("instance")) clients.push(["On this machine (stdio)", `claude mcp add graftdeck -- graftdeck mcp`]);
  let cur = 0;
  const drawCl = () => {
    $("#clTabs").innerHTML = clients.map(([n], i) => `<button class="${i === cur ? "on" : ""}" data-cl="${i}">${esc(n)}</button>`).join("");
    $("#clBody").innerHTML = copyable(clients[cur][1], true);
    document.querySelectorAll("[data-cl]").forEach(b => b.onclick = () => { cur = +b.dataset.cl; drawCl(); });
  };
  drawCl();
  const tokRow = t => `<tr><td><b>${esc(t.label)}</b>${t.client ? ` <span class="chip">${esc(t.client)}</span>` : ""}</td><td><span class="chip">${esc(t.role || S.me.role)}</span></td><td class="small">${t.expires ? "until " + dt(t.expires) : "no expiry"}</td>
    <td class="small muted">${t.last_used ? "used " + ago(t.last_used) : "never used"}</td><td><button class="btn danger" data-rv="${esc(t.id)}">Revoke</button></td></tr>`;
  const tokens = async () => {
    const r = await api("/api/tokens");
    $("#tkMine").innerHTML = r.personal.length ? `<table>${r.personal.map(tokRow).join("")}</table>` : `<div class="hint">None yet.</div>`;
    if ($("#tkAgents")) $("#tkAgents").innerHTML = r.agent.length ? `<table>${r.agent.map(t => tokRow(t).replace("</b>", "</b><div class='hint'>by " + esc(t.by || "") + "</div>")).join("")}</table>` : `<div class="hint">None yet.</div>`;
    document.querySelectorAll("[data-rv]").forEach(b => b.onclick = async () => { if (!confirm("Revoke this token? Its agent loses access at once.")) return; try { await api(`/api/tokens/${b.dataset.rv}/revoke`, {method: "POST"}); tokens(); } catch (e) { toast(e.message, "bad"); } });
  };
  tokens();
  $("#tkC").onclick = async () => {
    try {
      const kind = $("#tkK") ? $("#tkK").value : "personal";
      const r = await api("/api/tokens", {method: "POST", body: {kind, label: $("#tkL").value.trim(), role: kind === "agent" ? $("#tkR").value : "", ttl_days: +$("#tkT").value}});
      $("#tkNew").innerHTML = `<div class="card newtok"><b>Token "${esc(r.record.label)}"</b> <span class="hint">shown once: copy it now</span>${copyable(r.token)}</div>`;
      clients.forEach(c => c[1] = c[1].split("TOKEN").join(r.token)); drawCl();
      $("#tkL").value = ""; tokens();
    } catch (e) { toast(e.message, "bad"); }
  };
  (async () => {
    try {
      const tools = await api("/api/agents/tools");
      const own = tools.filter(t => !t.device), dev = tools.filter(t => t.device);
      $("#agN").textContent = `${tools.length} tools with your role`;
      $("#agTools").innerHTML = `<table>${own.map(t => `<tr><td class="mono nw">${esc(t.name)}</td><td class="muted">${esc(t.description)}</td></tr>`).join("")}</table>
        ${dev.length ? `<details style="margin-top:8px"><summary>${dev.length} device tools (tap, type, swipe, read the screen…) on the agent's own session</summary><div class="row" style="margin-top:8px">${dev.map(t => `<span class="chip" title="${esc(t.description)}">${esc(t.name)}</span>`).join(" ")}</div></details>` : ""}`;
    } catch (e) { $("#agTools").textContent = e.message; }
  })();
  if ($("#agList")) every(3 * R(), async () => {
    const a = await api("/api/agents");
    $("#agList").innerHTML = (a.agents || []).length ? `<table><tr><th>Caller</th><th>Engine</th><th>Calls</th><th>Failed</th><th>Top tools</th><th>Last</th></tr>${a.agents.map(x => `<tr><td>${esc(x.who)}</td><td>${esc(x.backend)}</td><td>${x.calls}</td><td>${x.failed ? `<span class="bad-text">${x.failed}</span>` : 0}</td><td class="small">${Object.entries(x.tools).sort((p, q) => q[1] - p[1]).slice(0, 4).map(([k, v]) => esc(k) + " ×" + v).join(", ")}</td><td class="muted small">${ago(x.last)}</td></tr>`).join("")}</table>`
      : `<div class="empty">No device tool calls recorded yet.${(a.errors || []).length ? "<br>" + esc(a.errors.join("; ")) : ""}</div>`;
  });
}

// ---------- team ----------
function pageTeam() {
  $("#subtitle").textContent = S.me.org?.name || "";
  const roleHelp = {viewer: "watches sessions and their history", developer: "runs apps, drives own sessions, makes personal tokens",
    admin: "also every session, members, invitations, agent tokens", owner: "also renames the organization and manages owners"};
  $("#page").innerHTML = `${can("members") ? `<div class="card"><h2>Invite someone</h2>
      <div class="hint" style="margin-bottom:10px">Make a link and send it (chat, e-mail). Whoever opens it chooses a password and joins with the role you pick. Useful on a private network too (NetBird, Tailscale, a LAN): the link uses the address this panel was opened at.</div>
      <div class="row"><select id="ivR" aria-label="role">${["viewer", "developer", "admin"].concat(can("org") ? ["owner"] : []).map(r => `<option ${r === "developer" ? "selected" : ""} value="${r}">${r}</option>`).join("")}</select>
        <input type="email" id="ivE" placeholder="their e-mail (optional: only they may use it)" style="flex:1" aria-label="e-mail">
        <select id="ivT" aria-label="expiry"><option value="1">1 day</option><option value="7" selected>7 days</option><option value="30">30 days</option></select><button class="btn primary" id="ivC">Make link</button></div>
      <div class="hint" id="ivHelp" style="margin-top:6px"></div><div id="ivNew"></div></div>` : ""}
    <div class="card"><h2>Members<span class="sp"></span><span class="muted small" id="tmN"></span></h2><div id="tmL"></div></div>
    ${can("members") ? `<div class="grid g2"><div class="card"><h2>Open invitations</h2><div id="ivL"></div></div><div class="card"><h2>Activity</h2><div id="auL" class="small"></div></div></div>` : ""}
    <div class="card"><h2>Organization</h2><div id="orgBox"></div></div>`;
  const help = () => { if ($("#ivHelp")) $("#ivHelp").textContent = "A " + $("#ivR").value + " " + roleHelp[$("#ivR").value] + "."; };
  if ($("#ivR")) { $("#ivR").onchange = help; help();
    $("#ivC").onclick = async () => { try {
      const r = await api("/api/org/invites", {method: "POST", body: {role: $("#ivR").value, email: $("#ivE").value.trim(), ttl_days: +$("#ivT").value}});
      $("#ivNew").innerHTML = `<div class="card newtok"><b>Invitation link</b> <span class="hint">send it to the person; it works once, until ${dt(r.invite.expires)}</span>${copyable(r.url)}</div>`; $("#ivE").value = ""; draw();
    } catch (e) { toast(e.message, "bad"); } }; }
  const draw = async () => {
    const o = await api("/api/org");
    $("#tmN").textContent = o.members.length + " members · " + o.live_sessions + " live sessions";
    const myId = S.me.user?.id;
    $("#tmL").innerHTML = `<table><tr><th>Name</th><th>E-mail</th><th>Role</th><th>Last sign-in</th><th></th></tr>${o.members.map(x => `<tr><td><b>${esc(x.name || "—")}</b>${x.user === myId ? ' <span class="chip">you</span>' : ""}${x.disabled ? ' <span class="chip">disabled</span>' : ""}</td><td>${esc(x.email)}</td>
      <td>${can("members") && x.user !== myId && (x.role !== "owner" || can("org")) ? `<select data-role="${esc(x.user)}" aria-label="role of ${esc(x.email)}">${["viewer", "developer", "admin"].concat(can("org") ? ["owner"] : []).map(r => `<option ${r === x.role ? "selected" : ""}>${r}</option>`).join("")}</select>` : `<span class="chip">${esc(x.role)}</span>`}</td>
      <td class="small muted">${x.last_login ? ago(x.last_login) : "never"}</td>
      <td>${can("members") && x.user !== myId && (x.role !== "owner" || can("org")) ? `<button class="btn danger" data-rm="${esc(x.user)}">Remove</button>` : ""}</td></tr>`).join("")}</table>
      <div class="hint" style="margin-top:8px">${Object.entries(roleHelp).map(([k, v]) => `<b>${k}</b>: ${esc(v)}`).join(" · ")}</div>`;
    document.querySelectorAll("[data-role]").forEach(sel => sel.onchange = async () => { try { await api(`/api/org/members/${sel.dataset.role}`, {method: "PUT", body: {role: sel.value}}); toast("Role changed", "ok"); } catch (e) { toast(e.message, "bad"); draw(); } });
    document.querySelectorAll("[data-rm]").forEach(b => b.onclick = async () => { if (!confirm("Remove this member from " + (S.me.org?.name || "the organization") + "? Their personal tokens stop working here.")) return; try { await api(`/api/org/members/${b.dataset.rm}`, {method: "DELETE"}); draw(); } catch (e) { toast(e.message, "bad"); } });
    if ($("#ivL")) {
      const iv = await api("/api/org/invites");
      $("#ivL").innerHTML = iv.length ? `<table>${iv.map(i => `<tr><td><span class="chip">${esc(i.role)}</span></td><td>${esc(i.email || "anyone with the link")}</td><td class="small muted">by ${esc(i.by)} · until ${dt(i.expires)}</td><td><button class="btn danger" data-iv="${esc(i.id)}">Revoke</button></td></tr>`).join("")}</table>` : `<div class="hint">None.</div>`;
      document.querySelectorAll("[data-iv]").forEach(b => b.onclick = async () => { try { await api(`/api/org/invites/${b.dataset.iv}/revoke`, {method: "POST"}); draw(); } catch (e) { toast(e.message, "bad"); } });
      const au = await api("/api/audit?limit=40");
      $("#auL").innerHTML = au.length ? `<table>${au.map(a => `<tr><td class="muted nw">${ago(a.ts)}</td><td>${esc(a.actor_name)}</td><td class="mono nw">${esc(a.action)}</td><td class="muted">${esc(a.target || "")} ${esc(Object.entries(a.detail || {}).map(([k, v]) => k + "=" + v).join(" "))}</td></tr>`).join("")}</table>` : `<div class="hint">Nothing yet.</div>`;
    }
    $("#orgBox").innerHTML = `<div class="kv"><div>name</div><div>${can("org") ? `<span class="row"><input type="text" id="orgN" value="${esc(o.org.name)}" aria-label="organization name"><button class="btn" id="orgSave">Rename</button></span>` : esc(o.org.name)}</div>
      <div>your role</div><div>${esc(o.your_role)}</div><div>live sessions</div><div>${o.live_sessions}${o.org.limits?.live_sessions ? " of at most " + o.org.limits.live_sessions : ""}</div><div>created</div><div>${dt(o.org.created)}</div></div>
      ${S.me.user && o.your_role !== "owner" ? `<button class="btn ghost" id="orgLeave" style="margin-top:10px">${svg("out")}Leave ${esc(o.org.name)}</button>` : ""}`;
    if ($("#orgSave")) $("#orgSave").onclick = async () => { try { await api("/api/org", {method: "PUT", body: {name: $("#orgN").value}}); await loadMe(); toast("Renamed", "ok"); } catch (e) { toast(e.message, "bad"); } };
    if ($("#orgLeave")) $("#orgLeave").onclick = async () => { if (!confirm("Leave " + o.org.name + "?")) return; try { await api("/api/me/leave", {method: "POST"}); await loadMe(); location.hash = "#/home"; } catch (e) { toast(e.message, "bad"); } };
  };
  draw();
}

// ---------- your account ----------
function pageAccount() {
  const u = S.me.user || {};
  $("#subtitle").textContent = u.email || "";
  $("#page").innerHTML = `<div class="grid g2"><div class="card"><h2>Profile</h2>
      <label class="f">Name<input type="text" id="acN" value="${esc(u.name || "")}" autocomplete="name"></label><div class="kv"><div>e-mail</div><div>${esc(u.email || "")}</div><div>role here</div><div>${esc(S.me.role || "")}${S.me.instance_admin ? " · admin of this installation" : ""}</div></div>
      <button class="btn" id="acSave" style="margin-top:10px">Save</button></div>
    <div class="card"><h2>Password</h2><form id="pwF"><label class="f">Current password<input type="password" id="pwC" autocomplete="current-password" required></label>
      <label class="f">New password (at least 10 characters)<input type="password" id="pwN" autocomplete="new-password" minlength="10" required></label>
      <button class="btn" type="submit">Change password</button><div class="hint">Other browsers signed in to your account are signed out.</div></form></div></div>
    <div class="card"><h2>Where you are signed in</h2><div id="brL"></div></div>
    <div class="card"><h2>Organizations</h2>${(S.me.orgs || []).map(o => `<div class="row" style="padding:4px 0"><b>${esc(o.name)}</b><span class="chip">${esc(o.role)}</span>${o.id === S.me.org?.id ? '<span class="hint">current</span>' : ""}</div>`).join("")}</div>`;
  $("#acSave").onclick = async () => { try { await api("/api/me", {method: "PUT", body: {name: $("#acN").value}}); await loadMe(); toast("Saved", "ok"); } catch (e) { toast(e.message, "bad"); } };
  $("#pwF").onsubmit = async e => { e.preventDefault(); try { await api("/api/me/password", {method: "POST", body: {current: $("#pwC").value, new: $("#pwN").value}}); $("#pwF").reset(); toast("Password changed", "ok"); route(); } catch (x) { toast(x.message, "bad"); } };
  (async () => {
    const l = await api("/api/me/browsers");
    $("#brL").innerHTML = `<table>${l.map(b => `<tr><td>${esc(b.agent.replace(/\(.*?\)/g, "").slice(0, 60) || "browser")}${b.current ? ' <span class="chip">this browser</span>' : ""}</td><td class="mono small">${esc(b.ip)}</td><td class="small muted">signed in ${ago(b.created)} · seen ${ago(b.last_seen)}</td>
      <td>${b.current ? "" : `<button class="btn danger" data-br="${esc(b.id)}">Sign out</button>`}</td></tr>`).join("")}</table>`;
    document.querySelectorAll("[data-br]").forEach(b => b.onclick = async () => { try { await api(`/api/me/browsers/${b.dataset.br}/end`, {method: "POST"}); route(); } catch (e) { toast(e.message, "bad"); } });
  })();
}

// ---------- users and organizations (installation admins) ----------
function pageUsers() {
  $("#subtitle").textContent = "every account and organization of this installation";
  $("#page").innerHTML = `<div class="card"><h2>Add a person</h2><div class="hint" style="margin-bottom:10px">Makes the account and a one-time link where its person sets a password (or invite them from the Team page instead).</div>
      <div class="row"><input type="email" id="nuE" placeholder="e-mail" aria-label="e-mail"><input type="text" id="nuN" placeholder="name" aria-label="name"><select id="nuO" aria-label="organization"></select>
        <select id="nuR" aria-label="role"><option>viewer</option><option selected>developer</option><option>admin</option><option>owner</option></select><button class="btn primary" id="nuC">Add</button></div><div id="nuNew"></div></div>
    <div class="card"><h2>Users</h2><div id="usL"></div></div>
    <div class="card"><h2>Organizations<span class="sp"></span><input type="text" id="noN" placeholder="new organization" aria-label="new organization name"><button class="btn" id="noC">${svg("plus")}Create</button></h2><div id="orL"></div></div>
    <div class="card"><h2>Activity of the whole installation</h2><div id="auAll" class="small"></div></div>`;
  const draw = async () => {
    const [users, orgs, au] = await Promise.all([api("/api/admin/users"), api("/api/admin/orgs"), api("/api/audit?all=1&limit=60")]);
    $("#nuO").innerHTML = orgs.map(o => `<option value="${esc(o.id)}" ${o.id === S.me.org?.id ? "selected" : ""}>${esc(o.name)}</option>`).join("");
    const myId = S.me.user?.id;
    $("#usL").innerHTML = `<table><tr><th>Name</th><th>E-mail</th><th>Organizations</th><th>Admin</th><th>Last sign-in</th><th></th></tr>${users.map(u => `<tr><td><b>${esc(u.name || "—")}</b>${u.disabled ? ' <span class="chip">disabled</span>' : ""}</td><td>${esc(u.email)}</td>
      <td class="small">${(u.orgs || []).map(o => esc(o.name) + " (" + esc(o.role) + ")").join(", ") || '<span class="muted">none</span>'}</td>
      <td><input type="checkbox" data-adm="${esc(u.id)}" ${u.instance_admin ? "checked" : ""} ${u.id === myId ? "disabled" : ""} aria-label="installation admin"></td><td class="small muted">${u.last_login ? ago(u.last_login) : "never"}</td>
      <td class="row">${u.id === myId ? "" : `<button class="btn" data-rs="${esc(u.id)}">Reset link</button><button class="btn" data-dis="${esc(u.id)}" data-v="${!u.disabled}">${u.disabled ? "Enable" : "Disable"}</button><button class="btn danger" data-del="${esc(u.id)}">Delete</button>`}</td></tr>`).join("")}</table>`;
    $("#orL").innerHTML = `<table><tr><th>Name</th><th>Members</th><th>Live sessions</th><th>Limit of live sessions</th><th></th></tr>${orgs.map(o => `<tr><td><b>${esc(o.name)}</b></td><td>${o.members}</td><td>${o.live_sessions}</td>
      <td><span class="row"><input type="number" min="0" value="${o.limits?.live_sessions || 0}" data-lim="${esc(o.id)}" style="width:80px" aria-label="limit"><span class="hint">0 = none</span></span></td>
      <td class="row"><button class="btn" data-go="${esc(o.id)}">Open</button>${orgs.length > 1 ? `<button class="btn danger" data-odel="${esc(o.id)}">Delete</button>` : ""}</td></tr>`).join("")}</table>`;
    $("#auAll").innerHTML = au.length ? `<table>${au.map(a => `<tr><td class="muted nw">${ago(a.ts)}</td><td>${esc(a.actor_name)}</td><td class="mono nw">${esc(a.action)}</td><td class="muted">${esc(a.target || "")}</td><td class="mono small muted">${esc(a.ip || "")}</td></tr>`).join("")}</table>` : `<div class="hint">Nothing yet.</div>`;
    const on = (sel, fn) => document.querySelectorAll(sel).forEach(fn);
    on("[data-adm]", c => c.onchange = async () => { try { await api(`/api/admin/users/${c.dataset.adm}`, {method: "PUT", body: {instance_admin: c.checked}}); toast("Saved", "ok"); } catch (e) { toast(e.message, "bad"); draw(); } });
    on("[data-dis]", b => b.onclick = async () => { try { await api(`/api/admin/users/${b.dataset.dis}`, {method: "PUT", body: {disabled: b.dataset.v === "true"}}); draw(); } catch (e) { toast(e.message, "bad"); } });
    on("[data-del]", b => b.onclick = async () => { if (!confirm("Delete this account? It cannot be undone.")) return; try { await api(`/api/admin/users/${b.dataset.del}`, {method: "DELETE"}); draw(); } catch (e) { toast(e.message, "bad"); } });
    on("[data-rs]", b => b.onclick = async () => { try { const r = await api(`/api/admin/users/${b.dataset.rs}/reset`, {method: "POST"}); $("#nuNew").innerHTML = `<div class="card newtok"><b>Password link</b> <span class="hint">one use, 24 hours</span>${copyable(r.url)}</div>`; scrollTo(0, 0); } catch (e) { toast(e.message, "bad"); } });
    on("[data-lim]", i => i.onchange = async () => { try { await api(`/api/admin/orgs/${i.dataset.lim}`, {method: "PUT", body: {limits: {live_sessions: +i.value}}}); toast("Limit saved", "ok"); } catch (e) { toast(e.message, "bad"); } });
    on("[data-go]", b => b.onclick = async () => { try { await api("/api/me/org", {method: "POST", body: {org: b.dataset.go}}); await loadMe(); location.hash = "#/team"; } catch (e) { toast(e.message, "bad"); } });
    on("[data-odel]", b => b.onclick = async () => { if (!confirm("Delete this organization with its members' access and tokens? Sessions history stays on disk.")) return; try { await api(`/api/admin/orgs/${b.dataset.odel}`, {method: "DELETE"}); await loadMe(); draw(); } catch (e) { toast(e.message, "bad"); } });
  };
  $("#nuC").onclick = async () => { try {
    const r = await api("/api/admin/users", {method: "POST", body: {email: $("#nuE").value.trim(), name: $("#nuN").value, org: $("#nuO").value, role: $("#nuR").value}});
    $("#nuNew").innerHTML = `<div class="card newtok"><b>Send this link to ${esc($("#nuE").value)}</b> <span class="hint">they set their password there (one use, 24 hours)</span>${copyable(r.url)}</div>`; $("#nuE").value = $("#nuN").value = ""; draw();
  } catch (e) { toast(e.message, "bad"); } };
  $("#noC").onclick = async () => { try { await api("/api/admin/orgs", {method: "POST", body: {name: $("#noN").value}}); $("#noN").value = ""; await loadMe(); draw(); } catch (e) { toast(e.message, "bad"); } };
  draw();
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

// ---------- xcode ----------
// jobBox follows long jobs (downloads, installs) with their log until they end.
function jobBox(el, ids, onEnd) {
  const draw = async () => {
    const rows = [];
    for (const id of ids()) { try { rows.push(await api("/api/jobs/" + id)); } catch (e) {} }
    el.innerHTML = rows.length ? rows.map(j => `<div class="job"><div class="row">${pill(j.state)}<b>${esc(j.title)}</b><span class="muted small">${ago(j.started)}${j.ended ? " · took " + dur(new Date(j.ended) - new Date(j.started)) : ""}</span></div>
      ${j.error ? `<div class="hint bad-text">${esc(j.error)}</div>` : ""}${(j.log || []).length ? `<pre class="joblog">${esc(j.log.slice(-60).join("\n"))}</pre>` : ""}</div>`).join("") : `<div class="hint">Downloads and installs you start on this page show their progress here.</div>`;
    rows.filter(j => j.state !== "running" && !j._seen).forEach(j => { j._seen = 1; if (onEnd) onEnd(j); });
  };
  every(3000, draw);
}
function pageXcodes() {
  $("#subtitle").textContent = "Xcode versions and simulator runtimes of every engine";
  $("#page").innerHTML = `<div class="card" id="xcUse"><h2>Xcode in use</h2></div>
    <div class="card"><h2>Running and recent<span class="sp"></span></h2><div id="xcJobs"><div class="hint">Downloads and installs you start here show their progress here.</div></div></div>
    <div class="card" id="xcLib"><h2>Xcode library</h2></div>
    <div id="xcRt"></div><div id="xcB"></div>`;
  S.vjobs = S.vjobs || [];
  const track = j => { S.vjobs.unshift(j.id); S.vjobs = S.vjobs.slice(0, 6); toast(j.title + "…", "ok"); };
  jobBox($("#xcJobs"), () => S.vjobs, () => { slowRefresh(); });
  let x = null;
  const slowRefresh = async () => { x = await api("/api/xcodes"); drawUse(); drawLib(); };
  const drawUse = () => {
    $("#xcUse").innerHTML = `<h2>Xcode in use</h2><div class="hint" style="margin-bottom:10px">Each engine builds with its own Xcode, listed here. To change it, add an Xcode to the library below and install it on the engine${x.backends.some(b => b.can?.apple_account) ? ", or let the engine download one with its Apple Account" : ""}.</div>
      <table><tr><th>Engine</th><th>Xcode / SDK</th><th>Runtimes</th><th>Where it comes from</th><th></th></tr>${x.backends.map(b => { const v = (b.toolchain || {}).value || {};
        return `<tr><td class="nw"><b>${esc(b.backend)}</b></td><td>${esc(v.xcode || (b.toolchain || {}).error || "checking…")}</td><td>${esc((v.runtimes || []).map(r => r.name + (r.build ? " (" + r.build + ")" : "")).join(", ") || "—")}</td>
          <td class="muted small">${esc(v.xcode_source || "")}</td><td class="nw">${b.can?.apple_account ? `<button class="btn" data-acct="${esc(b.backend)}">Apple Account</button>` : ""}</td></tr>`; }).join("")}</table><div id="xcAcct"></div>`;
    document.querySelectorAll("[data-acct]").forEach(btn => btn.onclick = async () => {
      const el = $("#xcAcct"); el.innerHTML = `<div class="empty"><span class="spin"></span></div>`;
      try {
        const a = await api(`/api/engines/${btn.dataset.acct}/account`);
        el.innerHTML = `<div class="card sub"><h2>${esc(btn.dataset.acct)} · Apple Account</h2><pre>${esc(a.status || a.error || "")}</pre><div class="hint">${esc(a.hint || "")}</div>
          <div class="row" style="margin-top:10px"><input type="text" id="dlV" placeholder="Xcode version, e.g. 27.2 (empty: the newest)" aria-label="Xcode version"><button class="btn primary" id="dlGo">Download and install</button></div>
          <div class="hint">The engine downloads the .xip from developer.apple.com with its own sign-in, checks Apple's signature and builds its SDK. Several GB; it can take an hour.</div></div>`;
        $("#dlGo").onclick = async () => { try { track(await api(`/api/engines/${btn.dataset.acct}/xcode/download`, {method: "POST", body: {version: $("#dlV").value.trim()}})); } catch (e) { toast(e.message, "bad"); } };
      } catch (e) { el.innerHTML = `<div class="hint bad-text">${esc(e.message)}</div>`; }
    });
  };
  const drawLib = () => {
    const inst = x.backends.filter(b => b.can?.install_xcode);
    $("#xcLib").innerHTML = `<h2>Xcode library<span class="sp"></span><span class="mono small muted" style="text-transform:none;letter-spacing:0">${esc(x.folder)}</span></h2>
      <div class="hint" style="margin-bottom:10px">Xcode files (<code>Xcode_&lt;version&gt;.xip</code>) kept on this machine, ready to install on an engine. Download Xcode from <a href="https://developer.apple.com/download/all/?q=xcode" target="_blank" rel="noopener">developer.apple.com</a> with your Apple account, then add it here. Graftdeck never redistributes Apple files.</div>
      <div class="tabs" id="addTabs"><button data-add="up" class="on">Upload</button><button data-add="url">From a link</button><button data-add="path">From this machine</button></div>
      <div id="addBox"></div>
      ${x.xips.length ? `<table style="margin-top:12px"><tr><th>Version</th><th>File</th><th>Size</th><th></th></tr>${x.xips.map(f => `<tr><td><b>${esc(f.version)}</b></td><td class="mono small">${esc(f.file.split("/").pop())}</td><td>${(f.size / 1e9).toFixed(1)} GB</td>
        <td class="row">${inst.map(b => `<button class="btn" data-inst="${esc(b.backend)}" data-f="${esc(f.file.split("/").pop())}">Install on ${esc(b.backend)}</button>`).join("")}<button class="btn danger" data-del="${esc(f.file.split("/").pop())}">Delete</button></td></tr>`).join("")}</table>`
        : `<div class="hint" style="margin-top:10px">The library is empty. That is fine: the engines above already have their Xcode.</div>`}
      ${inst.length ? "" : `<div class="hint" style="margin-top:8px">No engine here installs an Xcode from the library; each one has its own Xcode.</div>`}`;
    const add = k => {
      document.querySelectorAll("[data-add]").forEach(b => b.classList.toggle("on", b.dataset.add === k));
      const box = $("#addBox");
      if (k === "up") { box.innerHTML = `<div class="row"><input type="file" id="xpF" accept=".xip" aria-label="Xcode .xip file"><button class="btn primary" id="xpGo">${svg("upload")}Upload</button></div><div class="hint" id="xpP">Up to ${x.max_xip_mb} MB. A broken connection resumes where it stopped.</div>`;
        $("#xpGo").onclick = async () => { const f = $("#xpF").files[0]; if (!f) return toast("choose the .xip", "bad");
          try { await uploadXip(f, $("#xpP")); toast(f.name + " is in the library", "ok"); slowRefresh(); } catch (e) { toast(e.message, "bad"); } }; }
      if (k === "url") { box.innerHTML = `<div class="row"><input type="url" id="xuU" placeholder="https://…/Xcode_27.2.xip" style="flex:1" aria-label="address"><input type="text" id="xuN" placeholder="Xcode_27.2.xip (if the address has another name)" aria-label="file name"><button class="btn primary" id="xuGo">Download</button></div><div class="hint">An address you can download from without signing in (your own mirror or storage). Apple's site needs a sign-in: use Upload or the engine's Apple Account.</div>`;
        $("#xuGo").onclick = async () => { try { track(await api("/api/xcodes/add", {method: "POST", body: {url: $("#xuU").value.trim(), name: $("#xuN").value.trim()}})); } catch (e) { toast(e.message, "bad"); } }; }
      if (k === "path") { box.innerHTML = `<div class="row"><input type="text" id="xpPath" placeholder="/path/on/this/machine/Xcode_27.2.xip" style="flex:1" aria-label="path"><button class="btn primary" id="xpPGo">Copy into the library</button></div><div class="hint">A file you already put on this machine (scp, a USB disk).</div>`;
        $("#xpPGo").onclick = async () => { try { track(await api("/api/xcodes/add", {method: "POST", body: {path: $("#xpPath").value.trim()}})); } catch (e) { toast(e.message, "bad"); } }; }
    };
    document.querySelectorAll("[data-add]").forEach(b => b.onclick = () => add(b.dataset.add)); add("up");
    document.querySelectorAll("[data-inst]").forEach(b => b.onclick = async () => {
      if (!confirm(`Install ${b.dataset.f} on ${b.dataset.inst}? The engine then builds with this Xcode (its current one is replaced). It takes a while.`)) return;
      try { track(await api(`/api/engines/${b.dataset.inst}/xcode/install`, {method: "POST", body: {file: b.dataset.f}})); } catch (e) { toast(e.message, "bad"); } });
    document.querySelectorAll("[data-del]").forEach(b => b.onclick = async () => { if (!confirm("Delete " + b.dataset.del + " from the library?")) return; try { await api(`/api/xcodes/files/${encodeURIComponent(b.dataset.del)}`, {method: "DELETE"}); slowRefresh(); } catch (e) { toast(e.message, "bad"); } });
  };
  const drawRuntimes = async () => {
    const xs = await api("/api/xcodes");
    const rt = $("#xcRt"); rt.innerHTML = "";
    for (const b of xs.backends.filter(b => b.can?.runtimes)) {
      const card = document.createElement("div"); card.className = "card"; rt.appendChild(card);
      card.innerHTML = `<h2>Simulator runtimes · ${esc(b.backend)}<span class="sp"></span><label class="row small" style="text-transform:none;letter-spacing:0"><input type="checkbox" class="rtBeta"> betas</label><button class="btn ghost rtR" title="read again">${svg("refresh")}</button></h2><div class="rtL"><div class="empty"><span class="spin"></span> reading the catalogue…</div></div>`;
      const draw = async fresh => {
        const r = await api(`/api/engines/${b.backend}/runtimes${fresh ? "?fresh=1" : ""}`); const c = r.catalog || {};
        if (!c.value) { card.querySelector(".rtL").innerHTML = c.error ? `<div class="hint bad-text">${esc(c.error)}</div>` : `<div class="empty"><span class="spin"></span> reading the catalogue…</div>`; if (!c.error) setTimeout(() => draw(false), 4000); return; }
        const beta = card.querySelector(".rtBeta").checked;
        const l = c.value.filter(x => x.installed || beta || !x.beta).sort((p, q) => (q.installed - p.installed) || q.build.localeCompare(p.build));
        card.querySelector(".rtL").innerHTML = `<div class="hint" style="margin-bottom:8px">From Apple's servers, no Apple ID needed. A runtime is about 8 GB; downloading takes minutes to an hour. New devices use the newest installed one.</div>
          <table><tr><th>iOS</th><th>Build</th><th>Size</th><th></th></tr>${l.map(x => `<tr><td><b>${esc(x.name)}</b>${x.installed ? ' <span class="chip">installed</span>' : ""}</td><td class="mono">${esc(x.build)}</td><td>${esc(x.size || "")}</td>
          <td class="row">${x.installed ? `<button class="btn" data-rt="check-delete" data-b="${esc(x.build)}">What would deleting remove?</button><button class="btn danger" data-rt="delete" data-b="${esc(x.build)}">Delete</button>` : `<button class="btn" data-rt="fetch" data-b="${esc(x.build)}">Download</button>`}</td></tr>`).join("")}</table>`;
        card.querySelectorAll("[data-rt]").forEach(btn => btn.onclick = async () => {
          if (btn.dataset.rt === "delete" && !confirm(`Delete runtime ${btn.dataset.b} from ${b.backend}? Devices on it stop working. Check first what it removes.`)) return;
          if (btn.dataset.rt === "fetch" && !confirm(`Download runtime ${btn.dataset.b} (about 8 GB) on ${b.backend}?`)) return;
          try { track(await api(`/api/engines/${b.backend}/runtimes/${btn.dataset.b}/${btn.dataset.rt}`, {method: "POST"})); } catch (e) { toast(e.message, "bad"); } });
      };
      card.querySelector(".rtBeta").onchange = () => draw(false); card.querySelector(".rtR").onclick = () => draw(true);
      draw(false);
    }
  };
  slowRefresh(); drawRuntimes();
  S.timers.push(setInterval(() => { slowRefresh().catch(() => {}); }, 4 * R()));
  (async () => { const xs = await api("/api/xcodes"); $("#xcB").innerHTML = `<div class="grid g2">${xs.backends.map(b => toolchainCard(b.backend, b.toolchain)).join("")}</div>`; })();
}
async function uploadXip(f, prog) {
  const st = await api("/api/xcodes/uploads", {method: "POST", body: {name: f.name, size: f.size}});
  let off = 0, tries = 0; const chunk = st.chunk || (16 << 20);
  while (off < f.size) {
    const end = Math.min(f.size, off + Math.min(chunk, 16 << 20));
    try {
      const r = await fetch(st.url, {method: "PUT", headers: {"Upload-Offset": String(off), "Content-Type": "application/octet-stream"}, body: f.slice(off, end)});
      if (!r.ok && r.status !== 409) throw new Error((await r.json().catch(() => ({}))).error || r.statusText);
      off = +(r.headers.get("Upload-Offset") ?? end); tries = 0;
    } catch (e) { if (++tries > 8) throw e; await new Promise(r => setTimeout(r, 1500 * tries)); try { off = (await api(st.url)).received; } catch (x) {} }
    prog.textContent = `uploading ${f.name}: ${(100 * off / f.size).toFixed(1)}% of ${(f.size / 1e9).toFixed(2)} GB`;
  }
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
// What an engine's own console is for (shown on its card): Graftdeck covers everyday work; the console is for the
// engine's own settings.
const CONSOLE_USE = {
  x86sim: "x86sim's own panel: every device on the machine, pre-translation, feature sets, GPU and memory per device, limits, pools, its Apple Account sign-in (only from a browser on its machine) and its updates. Everyday work (running apps, live screens, agents) does not need it.",
  xnulinux: "The hosted macOS itself: its screen, the module and service state, the host kernel's log about it. Watch only: Graftdeck cannot type or click into it yet (xnulinux's input path showed no effect when tried)."};
function pageBackends() {
  const one = S.route[1];
  $("#subtitle").textContent = one ? one : "the engines that run the simulators";
  $("#page").innerHTML = `<div id="bk"></div>`;
  every(3 * R(), async () => {
    const bs = (await api("/api/backends")).filter(b => !one || b.name === one);
    $("#bk").innerHTML = `<div class="grid ${one ? "" : "g2"}">${bs.map(b => {
      const h = b.health || {}, v = h.value || {};
      return `<div class="card"><h2><a href="#/backends/${esc(b.name)}">${esc(b.name)}</a>${b.default ? ' <span class="chip">default</span>' : ""}<span class="sp"></span>${h.error ? pill("error") : pill(h.checking && !h.value ? "checking" : "ready")}</h2>
        ${h.error ? `<div class="hint bad-text" style="margin-bottom:8px">${esc(h.error)}</div>` : ""}
        <div class="kv">${Object.entries(v).map(([k, x]) => `<div>${esc(k)}</div><div>${esc(x)}</div>`).join("")}</div>
        <div class="row" style="margin-top:10px">${Object.entries(b.caps || {}).filter(([, on]) => on).map(([k]) => `<span class="chip">${esc(k.replace("_", " "))}</span>`).join(" ")}</div>
        <div class="hint" style="margin-top:10px">${esc(CONSOLE_USE[b.name] || "")}</div>
        <div class="row" style="margin-top:12px">${b.device_ui || b.caps?.hosted ? `<button class="btn primary" data-con="${esc(b.name)}">${svg("ext")}Open ${esc(b.name)} console</button>` : ""}
          <a class="btn" href="#/xcodes">Xcode &amp; runtimes</a><a class="btn" href="#/devices">Simulators</a>${one ? "" : `<a class="btn ghost" href="#/backends/${esc(b.name)}">Details</a>`}</div></div>`;
    }).join("")}</div>`;
    document.querySelectorAll("[data-con]").forEach(btn => btn.onclick = () => openConsole(btn.dataset.con, bs.find(b => b.name === btn.dataset.con)));
  });
  if (one) {
    const ex = document.createElement("div"); ex.id = "bkEx"; $("#page").appendChild(ex);
    const drawEx = async () => {
      let r; try { r = await api(`/api/backends/${encodeURIComponent(one)}/extras`); } catch (e) { ex.innerHTML = `<div class="card"><div class="hint">${esc(e.message)}</div></div>`; return; }
      const v = r.value || {};
      let h = "";
      if (v.hosted) h += hostedCard(one, v.hosted);
      if (v.check) h += `<div class="card"><h2>Host check<span class="sp"></span>${v.check.ready ? pill("ready") : pill("not ready")}</h2>${(v.check.checks || []).map(c =>
        `<div class="check"><span>${pill(c.level === "ok" ? "ok" : c.level)}</span><b>${esc(c.name)}</b><span class="muted">${esc(String(c.detail || "").replace(/\u0000/g, ""))}${c.fix ? `<div class="fx">→ ${esc(c.fix)}</div>` : ""}</span></div>`).join("")}</div>`;
      if (v.state) { const st = v.state, u = st.update || {}, a = (st.aot || {}).progress || {};
        h += `<div class="card"><h2>Version and pre-translation</h2><div class="kv"><div>version</div><div>${esc(u.version)} (${esc(u.channel)})${u.release ? " · update available: " + esc(JSON.stringify(u.release)) : ""}${u.error ? ` · <span class="bad-text">${esc(u.error)}</span>` : ""}</div>
          <div>self-update</div><div>${u.supported ? "supported (from its console)" : "not on this install (update the package)"}</div><div>AOT image</div><div>${esc(a.state || "")} ${esc(a.message || "")}</div>
          <div>running devices</div><div>${esc(st.running)} · ${mb(st.memory_mb)} in use</div><div>setup needed</div><div>${st.setup_needed ? "yes: open its console's Setup page" : "no"}</div></div></div>`; }
      if (v.links) h += `<div class="card"><h2>Access links<span class="sp"></span></h2><div class="hint" style="margin-bottom:8px">Every link into ${esc(one)}'s device UI and MCP. Graftdeck makes its own (graftdeck-…) for live screens and closes them with the session.</div>${v.links.length ? `<table><tr><th>Label</th><th>Role</th><th>Device</th><th>Expires</th><th></th></tr>${v.links.map(l =>
        `<tr><td>${esc(l.label)}</td><td><span class="chip">${esc(l.role)}</span></td><td class="mono small">${esc(l.phone || "every device")}</td><td class="small">${l.expires ? dt(l.expires * 1000) : "never"}</td><td><button class="btn danger" data-lk="${esc(l.id)}">Revoke</button></td></tr>`).join("")}</table>` : `<div class="hint">none</div>`}</div>`;
      if (v.limits) { const L = v.limits, set = L.settings || {};
        h += `<div class="card"><h2>Limits</h2><div class="hint" style="margin-bottom:8px">Host-wide limits and per-device caps (x86sim's settings; change them in its console).</div>
          <table><tr><th>Setting</th><th>Value</th><th>Default</th><th>What it does</th></tr>${Object.entries(set).map(([k, x]) => `<tr><td class="mono">${esc(k)}</td><td class="mono">${esc((L.config || {})[k] ?? "")}</td><td class="mono">${esc(x.default)}</td><td class="muted small">${esc(x.tip)}</td></tr>`).join("")}</table></div>`; }
      if (v.pools) h += `<div class="card"><h2>Pools</h2>${v.pools.length ? `<pre>${esc(JSON.stringify(v.pools, null, 2))}</pre>` : `<div class="hint">No pool. A pool keeps devices booted so sessions start in seconds.</div>`}</div>`;
      h += securityCard(one);
      if ((v.errors || []).length) h += `<div class="card"><div class="hint bad-text">${v.errors.map(esc).join("<br>")}</div></div>`;
      if (!v.hosted && !v.check && !(v.errors || []).length && r.checking) { ex.innerHTML = `<div class="card"><div class="empty"><span class="spin"></span> reading ${esc(one)}'s state…</div></div>`; return; }
      const key = JSON.stringify(v).replace(/"screen_updated":"[^"]*"/, "");
      if (ex.dataset.key === key) return;
      ex.dataset.key = key; ex.innerHTML = h;
      ex.querySelectorAll("[data-lk]").forEach(b => b.onclick = async () => { if (!confirm("Revoke this link?")) return; try { await api(`/api/backends/${encodeURIComponent(one)}/links/${b.dataset.lk}/revoke`, {method: "POST"}); delete ex.dataset.key; drawEx(); } catch (e) { toast(e.message, "bad"); } });
      const img = $("#hostedImg");
      if (img) { const tick = () => { if (document.body.contains(img)) img.src = `/api/backends/${encodeURIComponent(one)}/screen?ts=` + Date.now(); }; tick(); S.timers.push(setInterval(tick, 2000)); }
    };
    every(R(), drawEx);
  }
}

// openConsole shows an engine's own console over the whole window: x86sim's panel through Graftdeck's relay, or
// the hosted macOS's screen with its state and log. Esc or "Back" returns.
async function openConsole(name, b) {
  const ov = document.createElement("div"); ov.className = "console";
  ov.innerHTML = `<div class="conbar"><button class="btn" id="conBack">← Back to Graftdeck</button><b>${esc(name)} console</b><span class="hint" id="conHint"></span><span style="flex:1"></span><span id="conExt"></span></div><div class="conbody"><div class="empty"><span class="spin"></span></div></div>`;
  document.body.appendChild(ov); document.body.style.overflow = "hidden";
  const timers = [];
  const close = () => { timers.forEach(clearInterval); ov.remove(); document.body.style.overflow = ""; removeEventListener("keydown", esc_); };
  const esc_ = e => { if (e.key === "Escape" && !ov.querySelector("iframe:focus")) close(); };
  addEventListener("keydown", esc_); $("#conBack", ov).onclick = close;
  const body = ov.querySelector(".conbody");
  if (b && b.device_ui) {
    try {
      const r = await api(`/api/backends/${encodeURIComponent(name)}/ui`);
      $("#conHint", ov).textContent = "through Graftdeck's relay · link expires " + tm(r.expires);
      $("#conExt", ov).innerHTML = `<a class="btn" href="${esc(r.url)}" target="_blank" rel="noopener">${svg("ext")}New tab</a>`;
      body.innerHTML = `<iframe title="${esc(name)} console" src="${esc(r.url)}" allow="clipboard-read; clipboard-write; fullscreen" referrerpolicy="no-referrer"></iframe>`;
    } catch (e) { body.innerHTML = `<div class="empty bad-text">${esc(e.message)}</div>`; }
    return;
  }
  $("#conHint", ov).textContent = "the hosted macOS: watch only";
  body.innerHTML = `<div class="hosted"><div class="screen"><img id="conImg" alt="hosted macOS screen"></div><div class="side"><div class="card"><h2>State</h2><div id="conSt"><span class="spin"></span></div></div><div class="card"><h2>Kernel log<span class="sp"></span><button class="btn ghost" id="conLR">${svg("refresh")}</button></h2><pre id="conLog" class="joblog" style="max-height:none;height:46vh"></pre></div></div></div>`;
  const img = $("#conImg", ov);
  const tick = () => { img.src = `/api/backends/${encodeURIComponent(name)}/screen?ts=` + Date.now(); };
  tick(); timers.push(setInterval(tick, 1500));
  const st = async () => { try { const r = await api(`/api/backends/${encodeURIComponent(name)}/extras`); const h = (r.value || {}).hosted || {};
    $("#conSt", ov).innerHTML = `<div class="kv"><div>macOS</div><div>${esc(h.guest_os || "—")}</div><div>state</div><div>${h.guest_reachable ? pill("running") : pill(h.module_loaded ? "not answering" : "off")}</div><div>up</div><div>${esc(h.guest_uptime || "—")}</div>
      <div>Linux host</div><div>${esc(h.linux_host || "")}</div><div>free memory</div><div>${mb(h.linux_mem_available_mb)} of ${mb(h.linux_mem_total_mb)}</div><div>service</div><div>${esc(h.service || "started by hand")}</div><div>screen</div><div>${esc(h.screen || "")}</div></div>`; } catch (e) { $("#conSt", ov).textContent = e.message; } };
  const lg = async () => { try { const r = await api(`/api/backends/${encodeURIComponent(name)}/log?lines=300`); const el = $("#conLog", ov); el.textContent = r.log || "(empty)"; el.scrollTop = el.scrollHeight; } catch (e) { $("#conLog", ov).textContent = e.message; } };
  st(); lg(); timers.push(setInterval(st, 8000)); $("#conLR", ov).onclick = lg;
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
