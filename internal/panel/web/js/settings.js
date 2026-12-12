"use strict";
// Settings (admins of the installation): general, people, teams, activity, logs, and the configuration file.

const SET_TABS = [["", "General"], ["people", "People"], ["teams", "Teams"], ["activity", "Activity"], ["logs", "Logs"], ["advanced", "Advanced"]];

async function setGeneral(el) {
  const i = S.info || {}, c = await api("/api/config");
  el.innerHTML = `<div class="card"><div class="cbody"><dl class="kv"><dt>Name</dt><dd>${esc(i.name || "")}</dd><dt>Version</dt><dd>${esc(i.version || "")}</dd><dt>Address</dt><dd>${esc(location.origin)}</dd>
      <dt>Settings file</dt><dd class="mono">${esc(c.file || "")}</dd></dl></div></div>
    <div class="shead"><h2>Maintenance</h2></div>
    <div class="list"><div class="row" style="--cols:minmax(0,1fr) auto"><div class="main"><div class="t"><b>Restart Graftdeck</b><span class="s">Running devices keep running. The panel is back in a few seconds.</span></div></div><div class="act"><button class="btn" id="stRestart">Restart</button></div></div>
      <div class="row" style="--cols:minmax(0,1fr) minmax(0,340px)"><div class="main"><div class="t"><b>Update</b><span class="s">On the machine Graftdeck runs on. The old version is kept for a way back.</span></div></div><div>${copyable("graftdeck update")}</div></div>
      <div class="row" style="--cols:minmax(0,1fr) minmax(0,340px)"><div class="main"><div class="t"><b>Back up</b><span class="s">Accounts, settings and history into one file.</span></div></div><div>${copyable("graftdeck backup")}</div></div></div>
    <div class="shead"><h2>Devices</h2></div><div class="list"><div class="row" style="--cols:minmax(0,1fr) auto"><b>New device defaults</b><div class="act"><button class="btn" id="stDeviceDefaults">Change</button></div></div></div>`;
  $("#stDeviceDefaults").onclick = () => engineSettingsDialog(deviceDefaultsDialog);
  $("#stRestart").onclick = async () => { if (!await ask("Restart Graftdeck?", "Running devices keep running.", "Restart")) return; try { const r = await api("/api/restart", {method: "POST"}); toast("Restarting…"); waitBack(r.started); } catch (e) { toast(e.message, "bad"); } };
}
function waitBack(started = S.info?.started, onTimeout = () => toast("Could not confirm the restart", "bad")) {
  let n = 0, pending = false, done = false;
  const controller = new AbortController();
  const t = setInterval(async () => {
    if (++n > 60) { done = true; clearInterval(t); controller.abort(); onTimeout(); return; }
    if (pending) return;
    pending = true;
    try {
      const info = await api("/api/info", {signal: controller.signal});
      if (!done && info.started !== started) { clearInterval(t); S.info = info; toast("Graftdeck is back"); route(); }
    } catch (e) {} finally { pending = false; }
  }, 1500);
}

async function setPeople(el) {
  const cols = "minmax(0,2fr) minmax(0,1.4fr) 120px 40px";
  let orgs = [];
  const draw = async () => {
    const users = await api("/api/admin/users"); orgs = await api("/api/admin/orgs");
    const me = S.me.user?.id;
    el.innerHTML = `<div class="list"><div class="row head" style="--cols:${cols}"><div>Person</div><div>Teams</div><div>Last signed in</div><div></div></div>${users.map(u =>
      `<div class="row" style="--cols:${cols}"><div class="main"><span class="avatar">${initial(u.name || u.email)}</span><div class="t"><b>${esc(u.name || u.email)}${u.id === me ? ' <span class="faint" style="font-weight:400">(you)</span>' : ""}</b>
          <span class="s">${esc(u.email)}${u.instance_admin ? " · admin of this installation" : ""}${u.disabled ? " · disabled" : ""}</span></div></div>
        <div class="c">${(u.orgs || []).map(o => esc(o.name) + " (" + esc(o.role) + ")").join(", ") || "None"}</div><div class="c">${when(u.last_login)}</div>
        <div class="act">${u.id === me ? "" : moreBtn("user", {uid: u.id, email: u.email, admin: u.instance_admin ? "1" : "", off: u.disabled ? "1" : ""})}</div></div>`).join("")}</div>`;
  };
  const put = async (uid, body, msg) => { try { await api(`/api/admin/users/${encodeURIComponent(uid)}`, {method: "PUT", body}); toast(msg); draw(); } catch (e) { toast(e.message, "bad"); } };
  MENUS.user = b => [{label: "Password link", icon: "key", run: () => passwordLink(b.dataset.uid, b.dataset.email)},
    {label: b.dataset.admin ? "Remove the admin right" : "Make admin of the installation", icon: "gear", run: () => put(b.dataset.uid, {instance_admin: !b.dataset.admin}, "Saved")},
    {label: b.dataset.off ? "Enable the account" : "Disable the account", icon: b.dataset.off ? "check" : "stop", run: () => put(b.dataset.uid, {disabled: !b.dataset.off}, b.dataset.off ? "Enabled" : "Disabled")}, "-",
    {label: "Delete the account", icon: "trash", danger: true, run: async () => { if (!await ask("Delete " + b.dataset.email + "?", "The account is removed from every team. This cannot be undone.")) return; try { await api(`/api/admin/users/${encodeURIComponent(b.dataset.uid)}`, {method: "DELETE"}); draw(); } catch (e) { toast(e.message, "bad"); } }}];
  $("#stAct").innerHTML = `<button class="btn primary" id="stAdd">${ic("plus")}<span class="lbl">Add person</span></button>`;
  $("#stAdd").onclick = () => invitePerson({teams: orgs, done: draw});
  await draw();
}

async function setTeams(el) {
  const cols = "minmax(0,2fr) 100px 140px 140px 40px";
  let orgs = [];
  const draw = async () => {
    orgs = await api("/api/admin/orgs");
    el.innerHTML = `<div class="list"><div class="row head" style="--cols:${cols}"><div>Team</div><div>Members</div><div>Devices running</div><div>Limit</div><div></div></div>${orgs.map(o =>
      `<div class="row" style="--cols:${cols}"><div class="main"><div class="t"><b>${esc(o.name)}${o.id === S.me.org?.id ? ' <span class="faint" style="font-weight:400">(current)</span>' : ""}</b><span class="s only-s">${o.members} members · ${o.live_sessions} running</span></div></div>
        <div class="c">${o.members}</div><div class="c">${o.live_sessions}</div><div class="c">${o.limits?.live_sessions ? o.limits.live_sessions + " at once" : "No limit"}</div><div class="act">${moreBtn("team", {oid: o.id, name: o.name, limit: o.limits?.live_sessions || 0})}</div></div>`).join("")}</div>`;
  };
  MENUS.team = b => [{label: "Switch to this team", icon: "right", run: () => switchOrg(b.dataset.oid)},
    {label: "Set the limit", icon: "gear", run: () => formDialog({title: "Limit of " + b.dataset.name, body: field("Devices running at once", `<input class="input" name="n" type="number" min="0" value="${esc(b.dataset.limit)}">`, "0 for no limit."),
      submit: async f => { await api(`/api/admin/orgs/${encodeURIComponent(b.dataset.oid)}`, {method: "PUT", body: {limits: {live_sessions: +fval(f, "n")}}}); toast("Saved"); draw(); }})},
    orgs.length > 1 ? "-" : null, orgs.length > 1 ? {label: "Delete the team", icon: "trash", danger: true, run: async () => { if (!await ask("Delete " + b.dataset.name + "?", "Its members lose access and its tokens stop working. The history stays on disk.")) return; try { await api(`/api/admin/orgs/${encodeURIComponent(b.dataset.oid)}`, {method: "DELETE"}); await loadMe(); draw(); } catch (e) { toast(e.message, "bad"); } }} : null];
  $("#stAct").innerHTML = `<button class="btn primary" id="stNew">${ic("plus")}<span class="lbl">New team</span></button>`;
  $("#stNew").onclick = () => formDialog({title: "New team", ok: "Create", body: field("Name", `<input class="input" name="name" required maxlength="80">`),
    submit: async f => { await api("/api/admin/orgs", {method: "POST", body: {name: fval(f, "name")}}); await loadMe(); draw(); }});
  await draw();
}

function setLogs(el) {
  el.innerHTML = `<div style="display:flex;gap:8px;flex-wrap:wrap;margin-bottom:12px"><input class="input search" id="lq" type="search" placeholder="Search" aria-label="Search the log">
      <select class="input" id="ll" style="width:auto" aria-label="Level"><option value="">Every level</option><option value="ERROR">Errors</option><option value="WARN">Warnings</option><option value="INFO">Info</option><option value="DEBUG">Debug</option></select>
      <input class="input" id="lc" placeholder="Part, e.g. session, relay" aria-label="Part" style="max-width:200px"><span class="sp"></span><label class="check small"><input type="checkbox" id="lf" checked>Follow</label>
      <a class="btn sm" id="lx" download title="The matching lines in one file to share, secrets masked">${ic("download")}<span class="lbl">Export</span></a></div><div id="lo">${skel(5)}</div>`;
  const lvl = {ERROR: "bad", WARN: "warn"};
  // the lines shown and the Export file use the same filters
  const filters = () => ({q: $("#lq").value, level: $("#ll").value, component: $("#lc").value, session: S.query.get("session") || ""});
  const exportLink = () => { $("#lx").href = "/api/logs/export?" + new URLSearchParams(filters()); };
  $("#lx").onclick = () => { exportLink(); toast("Preparing the export…"); };
  exportLink();
  const load = async () => {
    if (!$("#lf").checked && $("#lo").dataset.done) return;
    const l = await api("/api/logs?" + new URLSearchParams({...filters(), limit: 300}));
    $("#lo").dataset.done = "1";
    $("#lo").innerHTML = l.length ? `<div class="list">${l.map(e => {
      const rest = Object.assign({}, e); ["ts", "level", "msg", "component", "event", "session_id", "actor", "duration_ms"].forEach(k => delete rest[k]);
      return `<div class="row" style="--cols:74px 70px minmax(0,1fr);min-height:0;padding:7px 14px;align-items:start"><div class="c mono nowrap" style="font-size:12px">${esc(tm(e.ts))}</div><div class="c">${lvl[e.level] ? tag(e.level.toLowerCase(), lvl[e.level]) : `<span class="faint small">${esc(e.component || "")}</span>`}</div>
        <div style="min-width:0;overflow-wrap:anywhere"><b style="font-weight:550">${esc(e.msg || e.event)}</b> <span class="faint small">${esc(lvl[e.level] ? e.component || "" : "")}${e.duration_ms ? " · " + dur(e.duration_ms) : ""}${e.actor ? " · " + esc(e.actor) : ""}</span>
          ${e.session_id ? ` <a class="small" href="#/devices/${esc(encodeURIComponent(e.session_id))}">device</a>` : ""}${Object.keys(rest).length ? `<div class="mono faint" style="font-size:11.5px">${esc(JSON.stringify(rest))}</div>` : ""}</div></div>`; }).join("")}</div>` : `<div class="list">${empty("No matching lines")}</div>`;
  };
  ["lq", "ll", "lc"].forEach(i => { $("#" + i).oninput = () => { delete $("#lo").dataset.done; exportLink(); load().catch(() => {}); }; });
  every(R(), load);
}

async function setAdvanced(el) {
  const c = await api("/api/config");
  el.innerHTML = `<div class="grid g2"><div class="card"><div class="chead"><h2>Settings file</h2><span class="sp"></span><span class="sub mono trunc">${esc(c.file)}</span></div><div class="cbody">
      <textarea class="input" id="cfgT" spellcheck="false" style="min-height:340px" aria-label="Settings file"></textarea>
      <p class="faint small" style="margin:8px 0 12px">Only the keys you change; everything else keeps its default. Saving checks the file first and keeps the old one as .bak. Changes apply after a restart.</p>
      <div style="display:flex;gap:8px;flex-wrap:wrap"><button class="btn" id="cfgV">Check</button><button class="btn" id="cfgS">Save</button><button class="btn primary" id="cfgSR">Save and restart</button></div><div id="cfgMsg" class="small" style="margin-top:10px"></div></div></div>
    <div class="card"><div class="chead"><h2>Settings in effect</h2><span class="sp"></span><span class="sub">defaults + file + environment</span></div><div class="cbody small" id="cfgE" style="max-height:520px;overflow:auto"></div></div></div>`;
  $("#cfgT").value = c.text || `// ${c.file}: only the keys you change; every other value is a built-in default.\n{\n}\n`;
  const tree = (o, path) => Object.entries(o || {}).map(([k, v]) => v && typeof v === "object" && !Array.isArray(v)
    ? `<details ${path ? "" : "open"}><summary class="mono" style="cursor:pointer;padding:2px 0">${esc(k)}</summary><div style="padding-left:16px">${tree(v, path + k + ".")}</div></details>`
    : `<div style="display:flex;gap:10px;padding:2px 0"><span class="mono muted">${esc(k)}</span><span class="mono" style="overflow-wrap:anywhere">${esc(JSON.stringify(v))}</span></div>`).join("");
  $("#cfgE").innerHTML = tree(c.effective, "");
  const msg = (t, bad) => { $("#cfgMsg").innerHTML = `<span class="${bad ? "bad-text" : "ok-text"}">${esc(t)}</span>`; };
  const put = async extra => { try { const r = await api("/api/config", {method: "PUT", body: {text: $("#cfgT").value, ...extra}}); msg(extra.dry_run ? "The file is valid." : "Saved " + r.file + (extra.restart ? ". Restarting…" : ". Restart to apply.")); if (extra.restart) waitBack(); } catch (e) { msg(e.message, true); } };
  $("#cfgV").onclick = () => put({dry_run: true}); $("#cfgS").onclick = () => put({}); $("#cfgSR").onclick = () => put({restart: true});
}

page("settings", {title: "Settings", perm: "instance", async render(parts) {
  const tab = SET_TABS.some(t => t[0] === parts[0]) ? parts[0] : "";
  $("#page").innerHTML = `<div class="page">${phead("Settings", {actions: `<span id="stAct"></span>`})}${tabsHTML("#/settings", SET_TABS, tab)}<div id="stBody">${skel(3)}</div></div>`;
  const el = $("#stBody");
  if (tab === "activity") return api("/api/audit?all=1&limit=120").then(l => { el.innerHTML = activityHTML(l); });
  return ({"": setGeneral, people: setPeople, teams: setTeams, logs: setLogs, advanced: setAdvanced}[tab])(el);
}});
