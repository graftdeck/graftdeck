"use strict";
// Team: members and invitations in one list, what happened, the team itself. Also "Your account".

const ROLES = [["viewer", "Viewer", "Watches devices and their history"], ["developer", "Developer", "Runs apps and drives their own devices"],
  ["admin", "Admin", "Manages the team and every device"], ["owner", "Owner", "Also renames the team and manages owners"]];
const rolesFor = () => ROLES.filter(r => r[0] !== "owner" || can("org") || can("instance"));

// invitePerson is the one way to add a person: it ends with a link to send. From Team it invites into this team;
// from Settings › People (teams given) an admin picks the team and the account is made at once.
function invitePerson({teams = null, done = null} = {}) {
  const admin = !!teams;
  formDialog({title: admin ? "Add a person" : "Invite to " + (S.me.org?.name || "the team"), ok: "Create link",
    body: `<p class="muted small" style="margin-bottom:12px">Invitation links open at <code>${esc(S.me.panel_url)}</code></p>` + field("E-mail", `<input class="input" name="email" type="email" ${admin ? "required" : ""} placeholder="name@example.com" autocomplete="off">`, admin ? "" : "Optional. With an address, only that person can use the link.") +
      (admin ? field("Name", `<input class="input" name="name" autocomplete="off">`) : "") +
      (admin && teams.length > 1 ? field("Team", `<select class="input" name="org">${teams.map(o => `<option value="${esc(o.id)}" ${o.id === S.me.org?.id ? "selected" : ""}>${esc(o.name)}</option>`).join("")}</select>`) : "") +
      `<div class="field"><span>Role</span>${choices("role", rolesFor(), "developer", true)}</div>` +
      (admin ? "" : field("The link works for", `<select class="input" name="days"><option value="1">1 day</option><option value="7" selected>7 days</option><option value="30">30 days</option></select>`)),
    submit: async (f, d) => {
      const email = fval(f, "email");
      const r = admin ? await api("/api/admin/users", {method: "POST", body: {email, name: fval(f, "name"), org: fval(f, "org") || teams[0]?.id, role: f.elements.role.value}})
        : await api("/api/org/invites", {method: "POST", body: {role: f.elements.role.value, email, ttl_days: +fval(f, "days")}});
      const validFor = admin ? "24 hours" : dt(r.invite?.expires);
      const mail = `mailto:${encodeURIComponent(email)}?subject=${encodeURIComponent("Your invitation to " + (S.info?.name || "Graftdeck"))}&body=${encodeURIComponent("Open this link to choose your password and sign in:\n\n" + r.url + "\n")}`;
      d.result(`<p style="margin-bottom:10px">Send this link to <b>${esc(email || "the person")}</b>. They choose their password there.</p>${copyable(r.url)}
        <p class="faint small" style="margin-top:8px">It works once, ${admin ? "for " + validFor : "until " + esc(validFor)}.</p>
        ${email ? `<a class="btn" style="margin-top:12px" href="${esc(mail)}">${ic("mail")}Write an e-mail</a>` : ""}`);
      if (done) done();
      return false;
    }});
}
function passwordLink(uid, email) {
  api(`/api/admin/users/${encodeURIComponent(uid)}/reset`, {method: "POST"}).then(r => {
    openDialog({title: "Password link", body: `<p style="margin-bottom:10px">Send this link to <b>${esc(email)}</b>. They set a new password there.</p>${copyable(r.url)}<p class="faint small" style="margin-top:8px">It works once, for 24 hours.</p>`,
      footer: `<button class="btn primary" type="button" data-close>Done</button>`});
  }, e => toast(e.message, "bad"));
}

// what happened, as a sentence
const AUDIT = {
  "setup": () => "set up this installation", "login": () => "signed in", "logout": () => "signed out", "login.failed": a => "failed to sign in as " + a.target,
  "invite.create": a => `invited ${a.detail?.email || "someone"} as ${a.detail?.role || "member"}`, "invite.accept": a => `joined as ${a.detail?.role || "member"}`, "invite.revoke": () => "revoked an invitation",
  "member.role": a => `made ${a.target} ${a.detail?.role || ""}`, "member.remove": a => `removed ${a.target} from the team`, "member.leave": () => "left the team",
  "token.create": a => `created the token "${a.target}"`, "token.revoke": a => `revoked the token "${a.target}"`, "oauth.approve": a => `connected the agent ${a.target}`,
  "org.create": a => `created the team ${a.target}`, "org.rename": a => `renamed the team to ${a.detail?.name || a.target}`, "org.delete": a => `deleted the team ${a.target}`, "org.limits": a => `changed the limits of ${a.target}`,
  "password.change": () => "changed their password", "user.create": a => `added ${a.target}`, "user.delete": a => `deleted the account ${a.target}`, "user.disable": a => `${a.detail?.disabled === "false" ? "enabled" : "disabled"} ${a.target}`,
  "user.admin": a => `changed the admin right of ${a.target}`, "user.reset_link": a => `made a password link for ${a.target}`,
  "xcode.add": a => `added ${a.target} to the Xcode files`, "xcode.delete": a => `deleted ${a.target}`, "xcode.download": a => `started downloading Xcode ${a.target}`, "xcode.install": a => `installed ${a.target}`
};
const auditLine = a => (AUDIT[a.action] ? AUDIT[a.action](a) : a.action.replace(/[._]/g, " ") + (a.target ? " " + a.target : ""));
const activityHTML = l => l.length ? `<div class="list">${l.map(a => `<div class="row" style="--cols:minmax(0,1fr) auto"><div class="main"><span class="avatar">${initial(a.actor_name)}</span>
  <div class="t"><span><b style="display:inline">${esc(a.actor_name)}</b> ${esc(auditLine(a))}</span><span class="s only-s">${esc(ago(a.ts))}</span></div></div><div class="c nowrap">${when(a.ts)}</div></div>`).join("")}</div>` : empty("Nothing yet");

const SECRET_NAME = /^[A-Za-z][A-Za-z0-9_.-]{0,63}$/;
const byteLen = s => typeof TextEncoder !== "undefined" ? new TextEncoder().encode(s).length : s.length;
const ttlText = sec => {
  if (!sec) return "";
  if (sec % 3600 === 0) return (sec / 3600) + " h";
  if (sec % 60 === 0) return sec >= 3600 ? Math.floor(sec / 3600) + " h " + ((sec % 3600) / 60) + " min" : (sec / 60) + " min";
  return sec + " s";
};

function addCITrustDialog(done) {
  return formDialog({title: "Add CI trust rule", ok: "Add rule", size: "lg",
    body: `<p class="muted small" style="margin-bottom:12px">Allow a GitHub Actions workflow to exchange its OIDC token for a short-lived agent token.</p>` +
      field("Repository", `<input class="input" name="repository" required placeholder="owner/name" autocomplete="off">`, "GitHub repository as owner/name.") +
      `<div class="fields2">${field("Role", `<select class="input" name="role"><option value="developer" selected>Developer</option><option value="viewer">Viewer</option></select>`, "A CI token never manages the organization.")}` +
      `${field("Max token lifetime (seconds)", `<input class="input" name="max_ttl_seconds" type="number" min="300" max="86400" value="10800" required>`, "300 to 86400 (5 min to 24 h).")}</div>` +
      `<div class="fields2">${field("Ref (optional)", `<input class="input mono" name="ref" placeholder="refs/heads/main" autocomplete="off">`, "Exact ref or prefix ending in *.")}` +
      `${field("Environment (optional)", `<input class="input" name="environment" placeholder="staging" autocomplete="off">`, "Exact deployment environment name.")}</div>` +
      field("Workflow (optional)", `<input class="input mono" name="workflow" placeholder="owner/name/.github/workflows/ci.yml@refs/heads/main" autocomplete="off">`, "job_workflow_ref; may end in *.") +
      `<div class="fields2">${field("Repository ID (optional)", `<input class="input mono" name="repository_id" inputmode="numeric" autocomplete="off">`)}${field("Owner ID (optional)", `<input class="input mono" name="repository_owner_id" inputmode="numeric" autocomplete="off">`)}</div>` +
      `<p class="faint small" style="margin-top:-6px">GitHub numeric IDs (both or neither). Leave blank to pin at first sign-in.</p>`,
    submit: async f => {
      const body = {repository: fval(f, "repository"), role: fval(f, "role") || "developer"};
      const ttl = fval(f, "max_ttl_seconds");
      if (ttl !== "") body.max_ttl_seconds = Number(ttl);
      for (const k of ["repository_id", "repository_owner_id", "ref", "environment", "workflow"]) {
        const v = fval(f, k);
        if (v) body[k] = v;
      }
      await api("/api/org/ci-trusts", {method: "POST", body});
      toast("Rule added");
      if (done) done();
    }});
}

async function teamCISignIn(el, act) {
  const cols = "minmax(0,1.6fr) minmax(0,1.8fr) 90px 100px 110px auto";
  const draw = async () => {
    let data;
    try { data = await api("/api/org/ci-trusts"); } catch (e) {
      if (act) act.innerHTML = "";
      el.innerHTML = `<div class="list">${empty("CI sign-in unavailable", esc(e.message || String(e)))}</div>`;
      return;
    }
    const rules = data.rules || [];
    if (act) {
      act.innerHTML = `<button class="btn primary" type="button" id="ciAdd">${ic("plus")}<span class="lbl">Add rule</span></button>`;
      const btn = $("#ciAdd", act) || $("#ciAdd");
      if (btn) btn.onclick = () => addCITrustDialog(draw);
    }
    const info = `<div class="card" style="margin-bottom:16px"><div class="cbody">
      <p class="muted small" style="margin-bottom:12px">GitHub Actions workflows request an OIDC token with this audience and exchange it at this URL.</p>
      <dl class="kv">
        <dt>Audience</dt><dd>${data.audience ? copyable(data.audience) : '<span class="muted">Not set (configure panel.public_url or agents.ci_audience)</span>'}</dd>
        <dt>Exchange URL</dt><dd>${data.exchange ? copyable(data.exchange) : '<span class="muted">Not set</span>'}</dd>
        ${data.issuer ? `<dt>Issuer</dt><dd class="mono">${esc(data.issuer)}</dd>` : ""}
      </dl></div></div>`;
    const rows = rules.length ? `<div class="list"><div class="row head" style="--cols:${cols}"><div>Repository</div><div>Scope</div><div>Role</div><div>Max lifetime</div><div>Created</div><div></div></div>
      ${rules.map(r => {
        const pin = r.repository_id || r.repository_owner_id
          ? `ID ${esc(r.repository_id || "")}${r.repository_owner_id ? " · owner " + esc(r.repository_owner_id) : ""}`
          : "Pinned at first sign-in";
        const scopeParts = [
          r.ref && `Ref: ${r.ref}`,
          r.environment && `Environment: ${r.environment}`,
          r.workflow && `Workflow: ${r.workflow}`,
        ].filter(Boolean);
        const scopeHTML = scopeParts.length
          ? scopeParts.map(p => `<div class="trunc" title="${esc(p)}">${esc(p)}</div>`).join("")
          : '<span class="faint">Any</span>';
        const life = ttlText(r.max_ttl_seconds);
        return `<div class="row" style="--cols:${cols}">
          <div class="main"><div class="t"><b class="mono">${esc(r.repository)}</b>
            <span class="s">${pin}<span class="only-s"> · ${esc(cap(r.role || ""))}${life ? " · " + esc(life) : ""}${scopeParts.length ? " · " + esc(scopeParts.join(" · ")) : ""}</span></span></div></div>
          <div class="c">${scopeHTML}</div>
          <div class="c">${esc(cap(r.role || ""))}</div>
          <div class="c">${esc(life)}</div>
          <div class="c">${when(r.created)}</div>
          <div class="act"><button class="btn sm danger" type="button" data-ci-del="${esc(r.id)}" data-repo="${esc(r.repository)}">Delete</button></div>
        </div>`;
      }).join("")}</div>`
      : `<div class="list">${empty("No CI trust rules", "Add a rule to let a GitHub Actions workflow sign in without a stored token.", `<button class="btn primary" type="button" id="ciAddEmpty">${ic("plus")}Add rule</button>`)}</div>`;
    el.innerHTML = info + rows;
    const emptyAdd = $("#ciAddEmpty", el);
    if (emptyAdd) emptyAdd.onclick = () => addCITrustDialog(draw);
    $$("[data-ci-del]", el).forEach(b => b.onclick = async () => {
      if (!await ask("Delete rule for " + b.dataset.repo + "?", "Workflows matching only this rule can no longer sign in, and active tokens it issued are revoked.", "Delete")) return;
      try {
        const res = await api(`/api/org/ci-trusts/${encodeURIComponent(b.dataset.ciDel)}`, {method: "DELETE"});
        const n = res?.revoked_tokens ?? 0;
        toast(`Rule deleted · ${n} token${n === 1 ? "" : "s"} revoked`);
        draw();
      } catch (e) { toast(e.message, "bad"); }
    });
  };
  await draw();
}

function addSecretDialog(done, initialName = "") {
  return formDialog({title: "Add or replace secret", ok: "Save",
    body: field("Name", `<input class="input mono" name="name" value="${esc(initialName)}" required pattern="[A-Za-z][A-Za-z0-9_.-]{0,63}" maxlength="64" autocomplete="off" spellcheck="false" placeholder="e.g. demo_password">`, "A letter, then up to 63 letters, digits, _ . or -.") +
      field("Value", `<input class="input" name="value" type="password" required maxlength="4096" autocomplete="new-password"${initialName ? " autofocus" : ""}>`, "8 to 4096 bytes of text. Stored encrypted and never shown again."),
    submit: async f => {
      const name = fval(f, "name");
      const valEl = f.elements.value;
      const value = valEl ? String(valEl.value) : "";
      try {
        if (!SECRET_NAME.test(name)) throw new Error("A secret's name starts with a letter and has at most 64 letters, digits, _ . or -.");
        if (byteLen(value.trim()) < 8 || byteLen(value) > 4096) throw new Error("A secret's value must be 8 to 4096 bytes of text (not counting spaces at either end).");
        const res = await api(`/api/org/secrets/${encodeURIComponent(name)}`, {method: "PUT", body: {value}});
        toast(res?.replaced ? `Replaced "${name}"` : `Saved "${name}"`);
        if (done) done();
      } finally {
        if (valEl) valEl.value = "";
      }
    }});
}

async function teamSecrets(el, act) {
  const cols = "minmax(0,2fr) minmax(0,1fr) 120px 120px auto";
  const note = `<p class="muted small" style="margin-bottom:12px">Agents type a secret only into a password field with <code>device_type_secret</code>. Values are never shown.</p>`;
  const draw = async () => {
    let data;
    try { data = await api("/api/org/secrets"); } catch (e) {
      if (act) act.innerHTML = "";
      el.innerHTML = note + `<div class="list">${empty(e.status === 501 ? "Secrets unavailable" : "Could not read secrets", esc(e.message || (e.status === 501 ? "The secrets vault did not open on this Graftdeck." : String(e))))}</div>`;
      return;
    }
    const secrets = data.secrets || [];
    if (act) {
      act.innerHTML = `<button class="btn primary" type="button" id="secAdd">${ic("plus")}<span class="lbl">Add or replace</span></button>`;
      const btn = $("#secAdd", act) || $("#secAdd");
      if (btn) btn.onclick = () => addSecretDialog(draw);
    }
    const list = secrets.length ? `<div class="list"><div class="row head" style="--cols:${cols}"><div>Name</div><div>Added by</div><div>Created</div><div>Updated</div><div></div></div>
      ${secrets.map(s => `<div class="row" style="--cols:${cols}">
        <div class="main"><div class="t"><b class="mono">${esc(s.name)}</b>
          <span class="s only-s">${esc(s.by || "")}${s.updated ? " · updated " + esc(ago(s.updated)) : ""}</span></div></div>
        <div class="c">${esc(s.by || "")}</div>
        <div class="c">${when(s.created)}</div>
        <div class="c">${when(s.updated)}</div>
        <div class="act"><button class="btn sm" type="button" data-sec-edit="${esc(s.name)}">Replace</button><button class="btn sm danger" type="button" data-sec-del="${esc(s.name)}">Delete</button></div>
      </div>`).join("")}</div>`
      : `<div class="list">${empty("No secrets yet", "Add a secret so agents can type it into password fields without seeing it.", `<button class="btn primary" type="button" id="secAddEmpty">${ic("plus")}Add or replace</button>`)}</div>`;
    el.innerHTML = note + list;
    const emptyAdd = $("#secAddEmpty", el);
    if (emptyAdd) emptyAdd.onclick = () => addSecretDialog(draw);
    $$("[data-sec-edit]", el).forEach(b => b.onclick = () => addSecretDialog(draw, b.dataset.secEdit));
    $$("[data-sec-del]", el).forEach(b => b.onclick = async () => {
      if (!await ask("Delete secret " + b.dataset.secDel + "?", "Agents can no longer type this secret into devices.", "Delete")) return;
      try {
        await api(`/api/org/secrets/${encodeURIComponent(b.dataset.secDel)}`, {method: "DELETE"});
        toast(`Deleted "${b.dataset.secDel}"`);
        draw();
      } catch (e) { toast(e.message, "bad"); }
    });
  };
  await draw();
}

page("team", {title: "Team", perm: "view", render(parts) {
  const manage = can("members"), tokens = can("tokens");
  const tabs = [["", "Members"], ...(manage ? [["activity", "Activity"]] : []), ...(tokens ? [["ci", "CI sign-in"], ["secrets", "Secrets"]] : []), ["team", "Settings"]];
  const tab = tabs.some(t => t[0] === parts[0]) ? parts[0] : "";
  $("#page").innerHTML = `<div class="page">${phead("Team", {sub: esc(S.me.org?.name || ""), actions: `<span id="tmAct">${manage && !["ci", "secrets"].includes(tab) ? `<button class="btn primary" id="tmInvite">${ic("plus")}<span class="lbl">Invite</span></button>` : ""}</span>`})}
    ${tabsHTML("#/team", tabs, tab)}<div id="tmBody">${skel(4)}</div></div>`;
  const body = $("#tmBody"), act = $("#tmAct");
  const members = async () => {
    const [o, iv] = await Promise.all([api("/api/org"), manage ? api("/api/org/invites") : []]);
    const me = S.me.user?.id, mine = x => x.user === me, canEdit = x => manage && !mine(x) && (x.role !== "owner" || can("org"));
    body.innerHTML = `<div class="list"><div class="row head" style="--cols:minmax(0,2fr) 150px 120px 40px"><div>Person</div><div>Role</div><div>Last signed in</div><div></div></div>
      ${o.members.map(x => `<div class="row" style="--cols:minmax(0,2fr) 150px 120px 40px"><div class="main"><span class="avatar">${initial(x.name || x.email)}</span><div class="t"><b>${esc(x.name || x.email)}${mine(x) ? ' <span class="faint" style="font-weight:400">(you)</span>' : ""}</b>
          <span class="s">${esc(x.email)}${x.disabled ? " · disabled" : ""}<span class="only-s"> · ${esc(x.role)}</span></span></div></div>
        <div class="c">${canEdit(x) ? `<select class="input" data-role="${esc(x.user)}" aria-label="Role of ${esc(x.email)}">${rolesFor().map(r => `<option value="${r[0]}" ${r[0] === x.role ? "selected" : ""}>${r[1]}</option>`).join("")}</select>` : esc(ROLES.find(r => r[0] === x.role)?.[1] || x.role)}</div>
        <div class="c">${when(x.last_login)}</div><div class="act">${canEdit(x) ? moreBtn("member", {uid: x.user, name: x.name || x.email}) : ""}</div></div>`).join("")}
      ${iv.map(i => `<div class="row" style="--cols:minmax(0,2fr) 150px 120px 40px"><div class="main"><span class="avatar" style="background:var(--raised);color:var(--text-2)">${ic("mail")}</span><div class="t"><b>${esc(i.email || "Anyone with the link")}</b>
          <span class="s">Invited by ${esc(i.by)} · expires ${esc(until(i.expires))}</span></div></div>
        <div class="c">${esc(ROLES.find(r => r[0] === i.role)?.[1] || i.role)}</div><div class="c">${tag("invited", "info")}</div><div class="act">${moreBtn("invite", {iid: i.id})}</div></div>`).join("")}</div>`;
    $$("[data-role]", body).forEach(sel => sel.onchange = async () => { try { await api(`/api/org/members/${encodeURIComponent(sel.dataset.role)}`, {method: "PUT", body: {role: sel.value}}); toast("Role changed"); } catch (e) { toast(e.message, "bad"); members(); } });
  };
  MENUS.member = b => [{label: "Remove from the team", icon: "trash", danger: true, run: async () => {
    if (!await ask("Remove " + b.dataset.name + "?", "They lose access to this team and their tokens stop working here.", "Remove")) return;
    try { await api(`/api/org/members/${encodeURIComponent(b.dataset.uid)}`, {method: "DELETE"}); members(); } catch (e) { toast(e.message, "bad"); } }}];
  MENUS.invite = b => [{label: "Revoke the invitation", icon: "trash", danger: true, run: async () => { try { await api(`/api/org/invites/${encodeURIComponent(b.dataset.iid)}/revoke`, {method: "POST"}); members(); } catch (e) { toast(e.message, "bad"); } }}];
  if ($("#tmInvite")) $("#tmInvite").onclick = () => invitePerson({done: () => { if (!tab) members(); }});
  if (tab === "activity") return api("/api/audit?limit=80").then(l => { body.innerHTML = activityHTML(l); });
  if (tab === "ci") return teamCISignIn(body, act);
  if (tab === "secrets") return teamSecrets(body, act);
  if (tab === "team") return api("/api/org").then(o => {
    body.innerHTML = `<div class="card"><div class="cbody"><form id="orgF" style="max-width:420px">${field("Team name", `<input class="input" name="name" value="${esc(o.org.name)}" ${can("org") ? "" : "readonly"} required>`)}
        ${can("org") ? `<button class="btn" type="submit">Save</button>` : ""}</form></div></div>
      <div class="card"><div class="cbody"><dl class="kv"><dt>Your role</dt><dd>${esc(ROLES.find(r => r[0] === o.your_role)?.[1] || o.your_role)}</dd>
        <dt>Devices running</dt><dd>${o.live_sessions}${o.org.limits?.live_sessions ? " of " + o.org.limits.live_sessions + " allowed" : ""}</dd><dt>Created</dt><dd>${esc(dt(o.org.created))}</dd></dl></div></div>
      ${S.me.user && o.your_role !== "owner" ? `<div class="card"><div class="cbody" style="display:flex;align-items:center;gap:12px"><div class="sp"><b>Leave this team</b><div class="muted small">You lose access to its devices and apps.</div></div><button class="btn danger" id="orgLeave">Leave</button></div></div>` : ""}`;
    $("#orgF").onsubmit = async e => { e.preventDefault(); try { await api("/api/org", {method: "PUT", body: {name: fval(e.target, "name")}}); await loadMe(); toast("Saved"); route(); } catch (x) { toast(x.message, "bad"); } };
    if ($("#orgLeave")) $("#orgLeave").onclick = async () => { if (!await ask("Leave " + o.org.name + "?", "An admin has to invite you again to come back.", "Leave")) return; try { await api("/api/me/leave", {method: "POST"}); await loadMe(); go("#/devices"); } catch (e) { toast(e.message, "bad"); } };
  });
  return members();
}});

page("account", {title: "Your account", perm: "view", async render() {
  const u = S.me.user || {};
  $("#page").innerHTML = `<div class="page" style="max-width:680px">${phead("Your account", {sub: esc(u.email || "")})}
    <div class="card"><div class="chead"><h2>Profile</h2></div><div class="cbody"><form id="acF">${field("Name", `<input class="input" name="name" value="${esc(u.name || "")}" autocomplete="name">`)}
      ${field("E-mail", `<input class="input" value="${esc(u.email || "")}" readonly>`)}<button class="btn" type="submit">Save</button></form></div></div>
    <div class="card"><div class="chead"><h2>Password</h2></div><div class="cbody"><form id="pwF">${field("Current password", `<input class="input" name="cur" type="password" autocomplete="current-password" required>`)}
      ${field("New password", `<input class="input" name="new" type="password" autocomplete="new-password" minlength="10" required>`, "At least 10 characters. Other browsers signed in to your account are signed out.")}
      <button class="btn" type="submit">Change password</button></form></div></div>
    <div class="card"><div class="chead"><h2>Where you are signed in</h2></div><div id="brL">${skel(1)}</div></div></div>`;
  $("#acF").onsubmit = async e => { e.preventDefault(); try { await api("/api/me", {method: "PUT", body: {name: fval(e.target, "name")}}); await loadMe(); toast("Saved"); } catch (x) { toast(x.message, "bad"); } };
  $("#pwF").onsubmit = async e => { e.preventDefault(); try { await api("/api/me/password", {method: "POST", body: {current: fval(e.target, "cur"), new: fval(e.target, "new")}}); toast("Password changed"); route(); } catch (x) { toast(x.message, "bad"); } };
  const l = await api("/api/me/browsers");
  const what = a => { const os = /Windows|Mac OS X|Android|iPhone|iPad|Linux/.exec(a)?.[0]?.replace("Mac OS X", "macOS") || "", br = /Edg|Firefox|Chrome|Safari/.exec(a)?.[0]?.replace("Edg", "Edge") || "Browser"; return br + (os ? " on " + os : ""); };
  $("#brL").outerHTML = `<div class="list" id="brL">${l.map(b => `<div class="row" style="--cols:minmax(0,1fr) auto"><div class="main"><div class="t"><b>${esc(what(b.agent || ""))}${b.current ? ' <span class="faint" style="font-weight:400">(this browser)</span>' : ""}</b>
    <span class="s">${esc(b.ip)} · signed in ${esc(ago(b.created))} · last seen ${esc(ago(b.last_seen))}</span></div></div><div class="act">${b.current ? "" : `<button class="btn sm" data-br="${esc(b.id)}">Sign out</button>`}</div></div>`).join("")}</div>`;
  $$("[data-br]").forEach(b => b.onclick = async () => { try { await api(`/api/me/browsers/${encodeURIComponent(b.dataset.br)}/end`, {method: "POST"}); route(); } catch (e) { toast(e.message, "bad"); } });
}});
