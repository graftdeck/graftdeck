"use strict";
// Agents: connect an AI agent (the dialog ends with the finished command, token included), see what is connected,
// revoke it. The list of tools opens on request.

// how each client is told about Graftdeck; T stands for the token
const CLIENTS = [
  ["claude", "Claude Code", (u, t) => `claude mcp add --transport http graftdeck ${u} --header "Authorization: Bearer ${t}"`, "Run this in a terminal, then start a new Claude Code session: a running one loads MCP servers only when it starts. Add -s user to use Graftdeck in every folder."],
  ["codex", "Codex", (u, t) => `# add to ~/.codex/config.toml\n[mcp_servers.graftdeck]\nurl = "${u}"\nbearer_token_env_var = "GRAFTDECK_TOKEN"\n# builds and test runs can take longer than Codex's 300 s default\ntool_timeout_sec = 3600\n\n# Bash (in the shell that starts Codex)\nexport GRAFTDECK_TOKEN=${t}\n\n# PowerShell (in the shell that starts Codex)\n$env:GRAFTDECK_TOKEN = "${t}"`, "Add the block to Codex's settings and set the variable for your shell."],
  ["gemini", "Gemini CLI", (u, t) => `{"mcpServers": {"graftdeck": {"httpUrl": "${u}",\n  "headers": {"Authorization": "Bearer ${t}"}}}}`, "Merge this into ~/.gemini/settings.json."],
  ["vscode", "VS Code", (u, t) => `{"servers": {"graftdeck": {"type": "http", "url": "${u}",\n  "headers": {"Authorization": "Bearer ${t}"}}}}`, "Save this as .vscode/mcp.json in your project."],
  ["other", "Another client", (u, t) => `Transport: Streamable HTTP\nURL:       ${u}\nHeader:    Authorization: Bearer ${t}`, "Any MCP client that speaks Streamable HTTP."]];

function connectAgent(done) {
  const url = S.me.panel_url + "/mcp", team = can("tokens");
  formDialog({title: "Connect an agent", ok: "Create", size: "lg",
    body: `<div class="field"><span>Agent</span>${choices("client", CLIENTS.map(c => [c[0], c[1], ""]), "claude")}</div>
      <div class="fields2">${field("Name", `<input class="input" name="label" placeholder="e.g. claude-laptop" required maxlength="60">`, "So you can tell it apart later.")}
        ${field("Works for", `<select class="input" name="days"><option value="1">1 day</option><option value="7">7 days</option><option value="30" selected>30 days</option></select>`)}</div>
      ${team ? `<div class="field"><span>It acts as</span>${choices("kind", [["personal", "You", "your role, your devices"], ["agent", "A team agent", "its own role, for a shared bot or CI"]], "personal")}</div>
        <div data-kind="agent" hidden>${field("Role", `<select class="input" name="role"><option value="developer">Developer: runs apps, drives its own devices</option><option value="viewer">Viewer: watches only</option>${can("manage") ? '<option value="admin">Admin: drives every device on the team</option>' : ""}</select>`)}</div>` : ""}`,
    submit: async (f, d) => {
      const kind = team ? f.elements.kind.value : "personal", c = CLIENTS.find(x => x[0] === f.elements.client.value);
      const r = await api("/api/tokens", {method: "POST", body: {kind, label: fval(f, "label"), role: kind === "agent" ? fval(f, "role") : "", ttl_days: +fval(f, "days")}});
      d.result(`<p style="margin-bottom:10px"><b>${esc(c[1])}</b> · ${esc(c[3])}</p>${copyable(c[2](url, r.token), true)}
        <p class="faint small" style="margin-top:8px">The token is shown only now. If you lose it, connect the agent again.</p>`);
      done(); return false;
    }});
  $$("[name=kind]").forEach(r => r.onchange = () => { $("[data-kind=agent]").hidden = r.value !== "agent" || !r.checked; });
}
async function showTools() {
  const d = openDialog({title: "What agents can do", size: "lg", body: `<input class="input" id="tlQ" type="search" placeholder="Search" aria-label="Search the tools" style="margin-bottom:12px"><div id="tlBody">${skel(4)}</div>`});
  let tools = []; try { tools = await api("/api/agents/tools"); } catch (e) { $("#tlBody", d.el).innerHTML = `<p class="bad-text">${esc(e.message)}</p>`; return; }
  const draw = () => { const q = $("#tlQ", d.el).value.toLowerCase(), l = tools.filter(t => !q || (t.name + " " + t.description).toLowerCase().includes(q));
    $("#tlBody", d.el).innerHTML = l.length ? `<div class="list">${l.map(t => `<div class="row" style="--cols:minmax(0,1fr);min-height:0;padding:8px 14px"><div><b class="mono">${esc(t.name)}</b><div class="muted small">${esc(t.description)}</div></div></div>`).join("")}</div>` : empty("No tool matches"); };
  $("#tlQ", d.el).oninput = draw; draw();
}

// The engine names a caller by the key it used. Graftdeck reaches the engine with the engine's own main key, for
// every agent it lets through, so that row is Graftdeck itself, not a token someone made here.
const engineCaller = who => /^owner token/i.test(who || "") ? "Through Graftdeck (the engine's own key)" : who;

page("agents", {title: "Agents", perm: "view", render() {
  $("#page").innerHTML = `<div class="page">${phead("Agents", {sub: "AI agents that use the devices for you", actions: can("use") ? `<button class="btn primary" id="agNew">${ic("plus")}<span class="lbl">Connect an agent</span></button>` : ""})}
    <p class="muted small" style="margin-bottom:12px">MCP address <code>${esc(S.me.panel_url)}/mcp</code></p>
    <div id="agL">${skel(2)}</div>
    <div class="shead"><h2>What agents can do</h2><span class="sp"></span><button class="btn sm" id="agTools">See the tools</button></div>
    <div class="list"><div class="row" style="--cols:minmax(0,1fr)"><div class="muted">Open a device, build and run an app, tap and type, read the screen, take screenshots and recordings, read logs. Everything an agent does shows in the device's activity.</div></div></div>
    ${can("instance") ? `<div class="shead"><h2>Calls on the engines</h2></div><div id="agCalls">${skel(1)}</div>` : ""}</div>`;
  const cols = "minmax(0,2fr) 130px 120px 110px 40px";
  const draw = async () => {
    const r = await api("/api/tokens"), all = [...(r.personal || []).map(t => ({...t, mine: true})), ...(can("tokens") ? (r.agent || []) : [])];
    $("#agL").innerHTML = all.length ? `<div class="list"><div class="row head" style="--cols:${cols}"><div>Agent</div><div>Role</div><div>Last used</div><div>Expires</div><div></div></div>${all.map(t =>
      `<div class="row" style="--cols:${cols}"><div class="main"><span class="avatar" style="background:var(--raised);color:var(--text-2)">${ic("bot")}</span><div class="t"><b>${esc(t.label)}</b>
        <span class="s">${t.mine ? "Acts as you" : "Team agent" + (t.by ? " · added by " + esc(t.by) : "")}${t.client ? " · " + esc(t.client) : ""}<span class="only-s"> · used ${esc(ago(t.last_used))}</span></span></div></div>
        <div class="c">${esc(cap(t.role || S.me.role || ""))}</div><div class="c">${when(t.last_used)}</div><div class="c">${t.expires ? esc(until(t.expires)) : "never"}</div><div class="act">${moreBtn("token", {tid: t.id, label: t.label})}</div></div>`).join("")}</div>`
      : `<div class="list">${empty("No agent connected", "Connect Claude Code, Codex, Gemini CLI or any MCP client with one command.", can("use") ? `<button class="btn primary" id="agNew2">${ic("plus")}Connect an agent</button>` : "")}</div>`;
    if ($("#agNew2")) $("#agNew2").onclick = () => connectAgent(draw);
  };
  MENUS.token = b => [{label: "Disconnect", icon: "trash", danger: true, run: async () => { if (!await ask("Disconnect " + b.dataset.label + "?", "The agent loses access at once.", "Disconnect")) return; try { await api(`/api/tokens/${encodeURIComponent(b.dataset.tid)}/revoke`, {method: "POST"}); draw(); } catch (e) { toast(e.message, "bad"); } }}];
  if ($("#agNew")) $("#agNew").onclick = () => connectAgent(draw);
  $("#agTools").onclick = showTools;
  if ($("#agCalls")) every(3 * R(), async () => {
    const a = await api("/api/agents");
    $("#agCalls").innerHTML = (a.agents || []).length ? `<div class="list"><div class="row head" style="--cols:minmax(0,2fr) 90px 90px 120px"><div>Agent</div><div>Calls</div><div>Failed</div><div>Last call</div></div>${a.agents.map(x =>
      `<div class="row" style="--cols:minmax(0,2fr) 90px 90px 120px"><div class="main"><div class="t"><b>${esc(engineCaller(x.who))}</b><span class="s">${esc(Object.entries(x.tools || {}).sort((p, q) => q[1] - p[1]).slice(0, 3).map(([k, v]) => k + " ×" + v).join(", "))}</span></div></div>
        <div class="c">${x.calls}</div><div class="c ${x.failed ? "bad-text" : ""}">${x.failed || 0}</div><div class="c">${when(x.last)}</div></div>`).join("")}</div>` : `<div class="list">${empty("No calls yet").replace('class="empty"', 'class="empty small"')}</div>`;
  });
  return draw();
}});
