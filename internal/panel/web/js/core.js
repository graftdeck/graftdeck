"use strict";
// Graftdeck panel, shared code: helpers, the dialog and menu, the menu bar and the router. docs/UI.md describes the
// screens. Every area is its own file in js/ and registers its page with page(); boot.js starts the app.
// Routes: #/devices[/<id>[/<tab>]], #/together[/<id>/<id>], #/apps, #/automation, #/agents, #/team[/<tab>], #/account, and for the installation's
// admins #/versions[/<engine>], #/engines[/<name>[/<tab>]], #/settings[/<tab>]. Signed out: js/auth.js.

// ---------- helpers ----------
const $ = (s, el = document) => el.querySelector(s);
const $$ = (s, el = document) => [...el.querySelectorAll(s)];
const esc = s => String(s ?? "").replace(/[&<>"']/g, c => ({"&": "&amp;", "<": "&lt;", ">": "&gt;", "\"": "&quot;", "'": "&#39;"}[c]));
class HTTPError extends Error { constructor(msg, status) { super(msg); this.status = status; } }
async function api(path, opts = {}) {
  const o = {...opts, headers: {...(opts.headers || {})}};
  if (o.body && typeof o.body !== "string" && !(o.body instanceof Blob)) { o.body = JSON.stringify(o.body); o.headers["Content-Type"] = "application/json"; }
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
  setTimeout(() => d.remove(), kind === "bad" ? 9000 : 4000);
}
const ago = t => { if (!t || String(t).startsWith("0001")) return "never"; const s = (Date.now() - new Date(t)) / 1000; if (s < 45) return "just now";
  if (s < 3600) return Math.round(s / 60) + " min ago"; if (s < 86400) return Math.round(s / 3600) + " h ago";
  if (s < 86400 * 30) return Math.round(s / 86400) + " d ago"; return new Date(t).toLocaleDateString(); };
const until = t => { if (!t) return ""; const s = (new Date(t) - Date.now()) / 1000; if (s <= 0) return "expired";
  if (s < 3600) return "in " + Math.max(1, Math.round(s / 60)) + " min"; if (s < 86400) return "in " + Math.round(s / 3600) + " h"; return "in " + Math.round(s / 86400) + " d"; };
const tm = t => t ? new Date(t).toLocaleTimeString([], {hour: "2-digit", minute: "2-digit", second: "2-digit", hour12: false}) : "";
const cap = s => { s = String(s || ""); return s ? s[0].toUpperCase() + s.slice(1) : s; };
const dt = t => t ? new Date(t).toLocaleString([], {dateStyle: "medium", timeStyle: "short"}) : "";
const when = t => `<span title="${esc(dt(t))}">${esc(ago(t))}</span>`;
const dur = ms => ms == null ? "" : ms < 1000 ? ms + " ms" : ms < 90000 ? Math.round(ms / 1000) + " s" : (ms / 60000).toFixed(1) + " min";
const mb = v => v == null ? "" : v >= 1024 ? (v / 1024).toFixed(1) + " GB" : Math.round(v) + " MB";
const bytes = v => v == null ? "" : v >= 1 << 30 ? (v / (1 << 30)).toFixed(1) + " GB" : v >= 1 << 20 ? Math.round(v / (1 << 20)) + " MB" : Math.max(1, Math.round(v / 1024)) + " KB";
const initial = s => esc((String(s || "?").trim()[0] || "?").toUpperCase());
// the Graftdeck mark: a device made of two joined halves (docs/brand); its colours follow the theme
const LOGO_MARK = '<svg class="mark" viewBox="0 0 64 64" aria-hidden="true"><g transform="translate(-1 1.5)"><path class="mark-ink" d="M34.25 6H25A9 9 0 0 0 16 15V49A9 9 0 0 0 25 58H27.5Z"></path><path class="mark-accent" d="M37.25 6H39A9 9 0 0 1 48 15V49A9 9 0 0 1 39 58H30.5Z" transform="translate(2 -3)"></path></g></svg>';
const ICONS = {
  phone: '<rect x="7" y="2" width="10" height="20" rx="2.5"/><path d="M11 18h2"/>',
  box: '<path d="M21 8l-9-5-9 5v8l9 5 9-5z"/><path d="M3 8l9 5 9-5M12 13v8"/>',
  bot: '<rect x="4" y="7" width="16" height="12" rx="3"/><path d="M12 3v4M9 12h.01M15 12h.01M9 16h6"/>',
  team: '<circle cx="9" cy="8" r="3.5"/><path d="M2.5 20c1-3.5 3.5-5.5 6.5-5.5s5.5 2 6.5 5.5"/><circle cx="17" cy="9" r="2.5"/><path d="M16 14.5c2.6 0 4.6 1.8 5.5 4.5"/>',
  layers: '<path d="M12 3l9 5-9 5-9-5z"/><path d="M3 13l9 5 9-5"/>',
  book: '<path d="M4 5a2 2 0 0 1 2-2h13v16H6a2 2 0 0 0-2 2z"/><path d="M4 21V5M8 7h7"/>',
  server: '<rect x="3" y="3" width="18" height="7" rx="2"/><rect x="3" y="14" width="18" height="7" rx="2"/><path d="M7 6.5h.01M7 17.5h.01"/>',
  gear: '<circle cx="12" cy="12" r="3"/><path d="M12 2v3M12 19v3M2 12h3M19 12h3M4.9 4.9l2.1 2.1M17 17l2.1 2.1M4.9 19.1L7 17M17 7l2.1-2.1"/>',
  user: '<circle cx="12" cy="8" r="4"/><path d="M4 21c1.5-4 4.5-6 8-6s6.5 2 8 6"/>',
  play: '<path d="M7 4v16l13-8z"/>', stop: '<rect x="6" y="6" width="12" height="12" rx="2"/>', rec: '<circle cx="12" cy="12" r="7"/>',
  camera: '<path d="M3 7h4l2-3h6l2 3h4v13H3z"/><circle cx="12" cy="13" r="4"/>',
  x: '<path d="M6 6l12 12M18 6L6 18"/>', plus: '<path d="M12 5v14M5 12h14"/>', check: '<path d="M5 12.5l4.5 4.5L19 7.5"/>',
  more: '<circle cx="5" cy="12" r="1.2"/><circle cx="12" cy="12" r="1.2"/><circle cx="19" cy="12" r="1.2"/>',
  back: '<path d="M15 5l-7 7 7 7"/>', right: '<path d="M9 5l7 7-7 7"/>', down: '<path d="M5 9l7 7 7-7"/>',
  refresh: '<path d="M20 11a8 8 0 1 0-2.3 5.7M20 4v7h-7"/>', ext: '<path d="M14 4h6v6M20 4l-9 9M18 14v6H4V6h6"/>',
  upload: '<path d="M12 16V4M7 9l5-5 5 5"/><path d="M4 16v4h16v-4"/>', download: '<path d="M12 4v12M7 11l5 5 5-5"/><path d="M4 20h16"/>',
  copy: '<rect x="9" y="9" width="11" height="11" rx="2"/><path d="M5 15V5a1 1 0 0 1 1-1h10"/>',
  out: '<path d="M15 4h4v16h-4M10 8l-4 4 4 4M6 12h10"/>', trash: '<path d="M4 7h16M9 7V4h6v3M6 7l1 13h10l1-13"/>',
  link: '<path d="M10 14a4 4 0 0 0 5.7 0l3-3a4 4 0 0 0-5.7-5.7l-1 1"/><path d="M14 10a4 4 0 0 0-5.7 0l-3 3a4 4 0 0 0 5.7 5.7l1-1"/>',
  mail: '<rect x="3" y="5" width="18" height="14" rx="2"/><path d="M3 7l9 6 9-6"/>', key: '<circle cx="8" cy="15" r="4"/><path d="M11 12l9-9M16 7l3 3"/>',
  search: '<circle cx="11" cy="11" r="6.5"/><path d="M16 16l5 5"/>', info: '<circle cx="12" cy="12" r="9"/><path d="M12 11v6M12 7.5h.01"/>',
  warn: '<path d="M12 3l10 18H2z"/><path d="M12 10v5M12 18h.01"/>', share: '<circle cx="6" cy="12" r="2.5"/><circle cx="18" cy="6" r="2.5"/><circle cx="18" cy="18" r="2.5"/><path d="M8.2 10.8l7.6-3.6M8.2 13.2l7.6 3.6"/>',
  theme: '<circle cx="12" cy="12" r="8"/><path d="M12 4a8 8 0 0 0 0 16z" fill="currentColor"/>', clock: '<circle cx="12" cy="12" r="9"/><path d="M12 7v5l3 2"/>',
  screen: '<rect x="3" y="4" width="18" height="12" rx="2"/><path d="M8 20h8M12 16v4"/>', terminal: '<rect x="3" y="4" width="18" height="16" rx="2"/><path d="M7 9l3 3-3 3M13 15h4"/>',
  folder: '<path d="M3 6h7l2 2h9v11H3z"/>', git: '<circle cx="6" cy="6" r="2.5"/><circle cx="6" cy="18" r="2.5"/><circle cx="18" cy="9" r="2.5"/><path d="M6 8.5v7M18 11.5c0 3-4 3.5-9.5 4"/>',
  expand: '<path d="M4 9V4h5M20 9V4h-5M4 15v5h5M20 15v5h-5"/>', shrink: '<path d="M9 4v5H4M15 4v5h5M9 20v-5H4M15 20v-5h5"/>',
  file: '<path d="M6 3h8l4 4v14H6z"/><path d="M14 3v4h4"/>', list: '<path d="M4 6h16M4 12h16M4 18h10"/>', bolt: '<path d="M13 2L5 13h6l-1 9 8-11h-6z"/>',
  nfc: '<circle cx="5.5" cy="12" r="1.1"/><path d="M8 9.5a3.5 3.5 0 0 1 0 5M11.5 7a6.5 6.5 0 0 1 0 10M15 4.5a9.5 9.5 0 0 1 0 15"/>'
};
const ic = n => `<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">${ICONS[n] || ""}</svg>`;
// chip shows a state in a person's words: a session that is "ready" is "running" to the one using it
const STATE = {ready: ["running", "ok"], running: ["running", "ok"], Booted: ["on", "ok"], done: ["done", "ok"], preparing: ["opening", "warn"], starting: ["starting", "warn"],
  closing: ["closing", "warn"], lost: ["device lost", "bad"], failed: ["failed", "bad"], closed: ["closed", ""], off: ["off", ""], Shutdown: ["off", ""], checking: ["checking", "info"]};
const chip = (s, text) => { const [t, c] = STATE[s] || [s, "info"]; return `<span class="chip ${c}"><span class="dot"></span>${esc(text || t)}</span>`; };
const tag = (t, c = "") => `<span class="chip ${c}">${esc(t)}</span>`;
const skel = (n = 3) => `<div class="list">${'<div class="skel"></div>'.repeat(n)}</div>`;
const empty = (title, text = "", action = "") => `<div class="empty"><b>${esc(title)}</b>${text ? `<div>${text}</div>` : ""}${action}</div>`;
// copyable shows a value with a copy button (links, commands, tokens)
const copyable = (v, pre = false) => `<div class="copy">${pre ? `<pre>${esc(v)}</pre>` : `<code>${esc(v)}</code>`}<button class="btn" type="button" data-copy="${esc(v)}" title="Copy" aria-label="Copy">${ic("copy")}</button></div>`;
document.addEventListener("click", e => {
  const b = e.target.closest("[data-copy]"); if (!b) return;
  const done = () => { b.innerHTML = ic("check"); setTimeout(() => { b.innerHTML = ic("copy"); }, 1500); toast("Copied"); };
  if (navigator.clipboard) navigator.clipboard.writeText(b.dataset.copy).then(done, () => toast("Could not copy: select the text and copy it", "bad"));
  else toast("Select the text and copy it", "bad");
});
// phead is a page's header: title, one line under it, actions on the right, an optional way back
const phead = (title, {sub = "", actions = "", back = null} = {}) => `${back ? `<a class="back" href="${esc(back[0])}">${ic("back")}${esc(back[1])}</a>` : ""}
  <div class="phead"><div><h1>${esc(title)}</h1>${sub ? `<div class="sub">${sub}</div>` : ""}</div>${actions ? `<div class="actions">${actions}</div>` : ""}</div>`;
const tabsHTML = (base, tabs, cur) => `<div class="tabs" role="tablist">${tabs.map(([id, label]) => `<a role="tab" href="${esc(base + (id ? "/" + encodeURIComponent(id) : ""))}" class="${id === cur ? "on" : ""}" aria-selected="${id === cur}">${esc(label)}</a>`).join("")}</div>`;
const meterHTML = (label, pct, text) => `<div class="meter"><span style="min-width:52px">${esc(label)}</span><span class="bar"><i class="${pct > 85 ? "hot" : ""}" style="width:${Math.max(0, Math.min(100, pct || 0)).toFixed(0)}%"></i></span><b>${esc(text)}</b></div>`;

// ---------- state ----------
const S = {info: null, me: null, name: "", route: [], query: new URLSearchParams(), timers: [], leave: []};
const can = p => !!(S.me && (S.me.perms || []).includes(p));
const R = () => Math.max(1000, (S.info && S.info.refresh_ms) || 5000);
// every runs fn now and then every ms while this page shows
function every(ms, fn) {
  const safe = async () => { try { await fn(); conn(null); } catch (e) { conn(e); } };
  safe(); S.timers.push(setInterval(safe, ms));
}
const onLeave = fn => S.leave.push(fn);
function clearPage() {
  S.timers.forEach(clearInterval); S.timers = [];
  S.leave.forEach(f => { try { f(); } catch (e) {} }); S.leave = [];
  closeMenu(); $$(".overlay").forEach(o => o.remove());
  document.documentElement.classList.remove("has-max"); if (document.fullscreenElement) document.exitFullscreen().catch(() => {});
}
function conn(e) {
  const el = $("#conn"); if (!el) return;
  if (!e || e.status === 403 || e.status === 404) { el.hidden = true; return; }
  const m = String(e.message || e);
  el.textContent = /fetch|network|refused/i.test(m) ? "Graftdeck is not answering. Retrying…" : m.slice(0, 140);
  el.hidden = false;
}

// ---------- dialog ----------
// openDialog shows a dialog (a sheet on phones). It returns {el, close, result}: result(html) replaces the form with
// what was made (a link, a command) and a Done button.
function openDialog({title, body, footer = "", size = "", onClose = null}) {
  const ov = document.createElement("div"); ov.className = "overlay";
  ov.innerHTML = `<div class="dialog ${size}" role="dialog" aria-modal="true" aria-label="${esc(title)}"><header><h2>${esc(title)}</h2><button class="btn ghost icon" type="button" data-close aria-label="Close">${ic("x")}</button></header>
    <div class="dbody">${body}</div><footer ${footer ? "" : "hidden"}>${footer}</footer></div>`;
  document.body.appendChild(ov);
  const before = document.activeElement;
  const d = {el: $(".dialog", ov), closed: false};
  const key = e => { if (e.key === "Escape" && !$(".menu")) d.close(); };
  d.close = () => { if (d.closed) return; d.closed = true; ov.remove(); document.removeEventListener("keydown", key); if (onClose) onClose(); if (before && before.focus) before.focus(); };
  d.result = (html, done = "Done") => { $(".dbody", d.el).innerHTML = html; const f = $("footer", d.el); f.hidden = false; f.innerHTML = `<button class="btn primary" type="button" data-close>${esc(done)}</button>`; };
  document.addEventListener("keydown", key);
  ov.addEventListener("mousedown", e => { if (e.target === ov) d.close(); });
  ov.addEventListener("click", e => { if (e.target.closest("[data-close]")) d.close(); });
  const f = $("[autofocus]", ov) || $(".dbody :is(input, textarea):read-write, .dbody select", ov); if (f) f.focus();
  return d;
}
// formDialog is a dialog with one form. submit(form, dialog) does the work: an error it throws shows in the dialog;
// returning false keeps the dialog open (after dialog.result showed what was made).
function formDialog({title, body, ok = "Save", size = "", danger = false, submit, onClose = null}) {
  const d = openDialog({title, size, onClose, body: `<form novalidate>${body}</form>`,
    footer: `<span class="msg" role="alert"></span><button class="btn" type="button" data-close>Cancel</button><button class="btn primary ${danger ? "danger solid" : ""}" type="button" data-ok>${esc(ok)}</button>`});
  const form = $("form", d.el), msg = $(".msg", d.el);
  const run = async e => {
    if (e) e.preventDefault();
    const okB = $("[data-ok]", d.el); if (!okB || okB.disabled) return;
    if (!form.checkValidity()) { form.reportValidity(); return; }
    okB.disabled = true; msg.textContent = "";
    try { if (await submit(form, d) !== false) d.close(); } catch (x) { msg.textContent = x.message || String(x); okB.disabled = false; }
  };
  form.onsubmit = run; $("[data-ok]", d.el).onclick = run;
  return d;
}
// ask is a yes/no question before something that cannot be undone
const ask = (title, text, ok = "Delete") => new Promise(res => {
  let yes = false;
  const d = openDialog({title, body: `<p class="muted">${text}</p>`, onClose: () => res(yes),
    footer: `<button class="btn" type="button" data-close>Cancel</button><button class="btn danger solid" type="button" data-yes>${esc(ok)}</button>`});
  $("[data-yes]", d.el).onclick = () => { yes = true; d.close(); };
});
// fval reads a form control by name
const fval = (form, name) => { const el = form.elements[name]; return el ? (el.type === "checkbox" ? el.checked : String(el.value).trim()) : ""; };
const field = (label, control, hint = "") => `<label class="field"><span>${esc(label)}</span>${control}${hint ? `<div class="hint">${hint}</div>` : ""}</label>`;
const choices = (name, opts, cur, col = false) => `<div class="choices ${col ? "col" : ""}" role="radiogroup">${opts.map(([v, title, text]) =>
  `<label class="choice"><input type="radio" name="${esc(name)}" value="${esc(v)}" ${v === cur ? "checked" : ""}><b>${esc(title)}</b>${text ? `<span>${esc(text)}</span>` : ""}</label>`).join("")}</div>`;

// ---------- menu ----------
function closeMenu() { $$(".menu").forEach(m => m.remove()); document.removeEventListener("mousedown", menuAway, true); document.removeEventListener("keydown", menuKey, true); }
function menuAway(e) { if (!e.target.closest(".menu")) closeMenu(); }
function menuKey(e) { if (e.key === "Escape") { e.stopPropagation(); closeMenu(); } }
// openMenu shows items under the button: {label, icon, run, href, danger, tick}, "-" for a line, {head} for a label
function openMenu(anchor, items) {
  const open = $(".menu"); closeMenu(); if (open && open._anchor === anchor) return;
  const m = document.createElement("div"); m.className = "menu"; m.setAttribute("role", "menu"); m._anchor = anchor;
  items.filter(Boolean).forEach(it => {
    if (it === "-") { m.insertAdjacentHTML("beforeend", '<div class="sep"></div>'); return; }
    if (it.head) { m.insertAdjacentHTML("beforeend", `<div class="label">${esc(it.head)}</div>`); return; }
    const b = document.createElement(it.href ? "a" : "button"); if (it.href) b.href = it.href; else b.type = "button";
    b.setAttribute("role", "menuitem"); if (it.danger) b.className = "danger";
    b.innerHTML = `${it.icon ? ic(it.icon) : ""}<span>${esc(it.label)}</span>${it.tick ? `<span class="tick">${ic("check")}</span>` : ""}`;
    b.addEventListener("click", () => { closeMenu(); if (it.run) it.run(); });
    m.appendChild(b);
  });
  document.body.appendChild(m);
  const r = anchor.getBoundingClientRect(), w = m.offsetWidth, h = m.offsetHeight;
  m.style.left = Math.max(8, Math.min(innerWidth - w - 8, r.right - w < 8 ? r.left : r.right - w)) + "px";
  m.style.top = (r.bottom + h + 8 > innerHeight && r.top - h - 6 > 0 ? r.top - h - 6 : r.bottom + 6) + "px";
  setTimeout(() => { document.addEventListener("mousedown", menuAway, true); document.addEventListener("keydown", menuKey, true); }, 0);
  const first = $("button, a", m); if (first) first.focus();
}
// a "⋯" button whose menu is built when it opens: <button data-menu="key"> and MENUS[key](button) → items
const MENUS = {};
document.addEventListener("click", e => {
  const b = e.target.closest("[data-menu]"); if (!b) return;
  e.preventDefault(); e.stopPropagation();
  const make = MENUS[b.dataset.menu]; if (make) openMenu(b, make(b));
});
const moreBtn = (menu, data = {}, label = "More") => `<button class="btn ghost icon" type="button" data-menu="${esc(menu)}" ${Object.entries(data).map(([k, v]) => `data-${k}="${esc(v)}"`).join(" ")} aria-label="${esc(label)}" aria-haspopup="menu">${ic("more")}</button>`;

// ---------- full screen ----------
// maximize puts one element over the whole window, and over the whole screen where the browser allows it. Leaving
// is its own button, or Esc: in the browser's full screen Esc always leaves, so a page that needs Esc for itself
// (the hosted macOS) offers it as a key to send.
function maximize(el, on) {
  el.classList.toggle("max", on); document.documentElement.classList.toggle("has-max", on);
  el.dispatchEvent(new CustomEvent("maxchange", {detail: on}));
  const root = document.documentElement;
  if (on && root.requestFullscreen && !document.fullscreenElement) root.requestFullscreen().catch(() => {});
  if (!on && document.fullscreenElement) document.exitFullscreen().catch(() => {});
}
const unmaxAll = () => $$(".max").forEach(el => { el.classList.remove("max"); el.dispatchEvent(new CustomEvent("maxchange", {detail: false})); document.documentElement.classList.remove("has-max"); });
document.addEventListener("fullscreenchange", () => { if (!document.fullscreenElement) unmaxAll(); });
document.addEventListener("keydown", e => { if (e.key === "Escape" && !document.fullscreenElement && $(".max") && !$(".overlay") && !$(".menu") && !e.target.closest(".hostscreen")) unmaxAll(); });

// ---------- theme ----------
function setTheme(t) {
  if (t) document.documentElement.dataset.theme = t; else delete document.documentElement.dataset.theme;
  try { if (t) localStorage.setItem("graftdeck-theme", t); else localStorage.removeItem("graftdeck-theme"); } catch (e) {}
}
const theme = () => { try { return localStorage.getItem("graftdeck-theme") || ""; } catch (e) { return ""; } };
setTheme(theme());

// ---------- pages and the menu bar ----------
// The menu: everyone sees what their role allows; the installation's admins also see Admin.
const PAGES = {};
const page = (name, def) => { PAGES[name] = def; };
const NAV = [["devices", "phone"], ["apps", "box"], ["automation", "bolt"], ["agents", "bot"], ["team", "team"], ["docs", "book"], ["-", "Admin"], ["versions", "layers"], ["engines", "server"], ["settings", "gear"]];
// addresses of the earlier panel keep working
const MOVED = {home: "devices", sessions: "devices", xcodes: "versions", backends: "engines", simulators: "devices", users: "settings/people", logs: "settings/logs"};
const MOVED_TAB = {live: "", timeline: "activity", media: "files", details: "info", console: "info"};
const allowed = n => PAGES[n] && can(PAGES[n].perm || "view");
function renderNav() {
  const cur = S.route[0], live = S.info?.counts?.live || 0;
  const items = NAV.filter(([k]) => k === "-" ? can("instance") : allowed(k));
  $("#nav").innerHTML = items.map(([k, i]) => k === "-" ? `<div class="head">${esc(i)}</div>` :
    `<a href="#/${esc(encodeURIComponent(k))}" class="${k === cur ? "on" : ""}" ${k === cur ? 'aria-current="page"' : ""}>${ic(i)}${esc(PAGES[k].title)}${k === "devices" && live ? `<span class="count" title="running">${live}</span>` : ""}</a>`).join("");
  const main = items.filter(([k]) => k !== "-").slice(0, 4);
  $("#tabbar").innerHTML = main.map(([k, i]) => `<a href="#/${esc(encodeURIComponent(k))}" class="${k === cur ? "on" : ""}">${ic(i)}${esc(PAGES[k].short || PAGES[k].title)}</a>`).join("") +
    `<button type="button" id="moreTab" class="${main.some(([k]) => k === cur) ? "" : "on"}" aria-haspopup="menu">${ic("more")}More</button>`;
  $("#moreTab").onclick = e => openMenu(e.currentTarget, [
    ...items.filter(([k]) => k !== "-").slice(4).map(([k, i]) => ({label: PAGES[k].title, icon: i, href: "#/" + encodeURIComponent(k)})), items.length > 5 ? "-" : null, ...meItems()]);
}
function renderMe() {
  const me = S.me; if (!me) return;
  const name = me.user?.name || me.user?.email || me.name || "";
  $("#meBtn").innerHTML = `<span class="avatar">${initial(name)}</span><span class="who"><b class="trunc">${esc(name)}</b><span class="trunc">${esc(me.org?.name || "")}${me.role ? " · " + esc(me.role) : ""}</span></span>${ic("more")}`;
}
function meItems() {
  const me = S.me || {}, orgs = [...(me.orgs || [])];
  if (me.org && !orgs.some(o => o.id === me.org.id)) orgs.push({id: me.org.id, name: me.org.name + " (as admin)"});
  const t = theme();
  return [{label: "Your account", icon: "user", href: "#/account"},
    ...(orgs.length > 1 ? ["-", {head: "Organization"}, ...orgs.map(o => ({label: o.name, tick: o.id === me.org?.id, run: () => switchOrg(o.id)}))] : []),
    "-", {head: "Theme"}, {label: "Same as the system", tick: !t, run: () => setTheme("")}, {label: "Light", tick: t === "light", run: () => setTheme("light")}, {label: "Dark", tick: t === "dark", run: () => setTheme("dark")},
    "-", {label: "Sign out", icon: "out", run: signOut}];
}
async function switchOrg(id) { try { await api("/api/me/org", {method: "POST", body: {org: id}}); await loadMe(); location.hash = "#/devices"; route(); } catch (e) { toast(e.message, "bad"); } }
async function signOut() { try { await api("/api/auth/logout", {method: "POST"}); } catch (e) {} S.me = null; location.hash = "#/login"; showAuth("login"); }
$("#meBtn").onclick = e => openMenu(e.currentTarget, meItems());

async function refreshInfo() {
  if (!S.me || !$("#auth").hidden) return; // nothing to refresh behind a sign-in, invitation or reset page
  try {
    S.info = await api("/api/info");
    $("#brandName").textContent = S.info.name;
    renderNav(); conn(null);
  } catch (e) { conn(e); }
}
setTimeout(function tick() { refreshInfo().finally(() => setTimeout(tick, R())); }, 5000);

// ---------- router ----------
async function loadMe() { S.me = await api("/api/me"); renderMe(); }
const go = h => { if (location.hash === h) route(); else location.hash = h; };
function route() {
  clearPage();
  const h = location.hash.replace(/^#\/?/, "");
  const [path, q = ""] = h.split("?");
  let parts = (path || "devices").split("/").map(decodeURIComponent);
  if (parts[0] === "authorize") { if (!S.me) { location.hash = "#/login?next=" + encodeURIComponent("authorize?" + q); return; } return showAuth("authorize", q); }
  if (["invite", "reset", "setup", "login"].includes(parts[0])) { if (parts[0] === "invite" || parts[0] === "reset") return showAuth(parts[0], parts[1]); if (S.me) { location.hash = "#/devices"; return; } return showAuth(parts[0]); }
  if (!S.me) return boot();
  if (MOVED[parts[0]]) { // an address of the earlier panel
    const rest = parts.slice(1); if (parts[0] === "sessions" && rest[1] in MOVED_TAB) rest[1] = MOVED_TAB[rest[1]];
    history.replaceState(null, "", location.pathname + location.search + "#/" + [MOVED[parts[0]], ...rest.filter(Boolean).map(encodeURIComponent)].join("/") + (q ? "?" + q : "")); return route();
  }
  if (!allowed(parts[0]) && parts[0] !== "account") parts = ["devices"];
  S.route = parts; S.query = new URLSearchParams(q);
  $(".app").hidden = false; $("#auth").hidden = true;
  const def = PAGES[parts[0]];
  document.title = def.title + " · " + (S.info?.name || S.name || "Graftdeck");
  renderNav(); scrollTo(0, 0);
  $("#page").innerHTML = "";
  Promise.resolve(def.render(parts.slice(1), S.query)).catch(e => { $("#page").innerHTML = `<div class="page">${empty("This page could not load", esc(e.message || e))}</div>`; });
}
addEventListener("hashchange", route);
async function boot() {
  const r0 = (location.hash.replace(/^#\/?/, "").split("/")[0] || "").split("?")[0];
  if (r0 === "invite" || r0 === "reset" || r0 === "authorize") { try { await loadMe(); } catch (e) { S.me = null; } return route(); }
  let st; try { st = await api("/api/auth/state"); } catch (e) { $("#auth").hidden = false; $("#auth").innerHTML = `<div class="auth-card card"><h1>Graftdeck is not answering</h1><p class="lead">${esc(e.message)}</p></div>`; return; }
  S.name = st.name;
  if (st.setup_needed) return showAuth("setup");
  if (!st.signed_in) {
    showAuth("login");
    if (st.cookie_conflict) authErr("Conflicting sign-in cookies. If this repeats, clear cookies for this site and its parent domain, then sign in again.");
    return;
  }
  try { await loadMe(); } catch (e) { return showAuth("login"); }
  await refreshInfo();
  if (!location.hash || ["#/login", "#/setup", "#/"].includes(location.hash.split("?")[0])) history.replaceState(null, "", location.pathname + "#/devices");
  route();
}
