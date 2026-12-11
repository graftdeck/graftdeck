"use strict";
// Signed-out pages: first setup, sign in, an invitation, a password reset, and an agent asking to connect.

function authCard(title, lead, body) {
  $("#auth").innerHTML = `<div class="auth-card card"><div class="brand"><div class="mark">${initial(S.name || "G")}</div><b>${esc(S.name || "Graftdeck")}</b></div>
    <h1>${esc(title)}</h1>${lead ? `<p class="lead">${lead}</p>` : '<p class="lead"></p>'}<form id="af" autocomplete="on">${body}<div id="aMsg" class="bad-text small" role="alert" style="margin-top:10px"></div></form></div>`;
}
const afield = (id, label, type = "text", attrs = "", hint = "") => field(label, `<input class="input" id="${id}" type="${type}" ${attrs}>`, hint);
const authErr = e => { $("#aMsg").textContent = e.message || e; };
const PW = 'autocomplete="new-password" minlength="10" required';
function authSubmit(fn) {
  $("#af").onsubmit = async e => {
    e.preventDefault(); const b = $("#af button[type=submit]"); if (b) b.disabled = true; $("#aMsg").textContent = "";
    try { await fn(); } catch (x) { authErr(x); if (b) b.disabled = false; }
  };
}
function showAuth(kind, arg) {
  clearPage();
  $(".app").hidden = true; $("#auth").hidden = false;
  if (kind === "setup") {
    authCard("Create the owner account", "This is the first visit to this installation.",
      afield("aCode", "Setup code", "password", 'autocomplete="off" required', "In the file <code>panel.token</code> in Graftdeck's home folder. The installer printed it too.") +
      afield("aName", "Your name", "text", 'autocomplete="name" required') + afield("aEmail", "E-mail", "email", 'autocomplete="email" required') +
      afield("aPw", "Password", "password", PW, "At least 10 characters.") + afield("aOrg", "Team name", "text", 'placeholder="My team"') +
      `<button class="btn primary wide" type="submit">Create account</button>`);
    const code = new URLSearchParams(location.search).get("setup"); if (code) { $("#aCode").value = code; $("#aCode").closest(".field").hidden = true; }
    authSubmit(async () => {
      await api("/api/auth/setup", {method: "POST", body: {code: $("#aCode").value.trim(), name: $("#aName").value, email: $("#aEmail").value, password: $("#aPw").value, org: $("#aOrg").value}});
      history.replaceState(null, "", location.pathname + "#/simulators"); boot();
    });
  } else if (kind === "invite") {
    authCard("You are invited", "", `<div id="invInfo" class="empty small"><span class="spin"></span></div>`);
    (async () => {
      let r; try { r = await api("/api/auth/invite", {method: "POST", body: {secret: arg}}); } catch (x) { $("#invInfo").innerHTML = `<div class="bad-text">${esc(x.message)}</div><a class="btn" href="#/login">Sign in</a>`; return; }
      const i = r.invite;
      $(".auth-card h1").textContent = "Join " + i.org_name;
      $(".auth-card .lead").innerHTML = `${esc(i.by)} invited you as <b>${esc(i.role)}</b>.`;
      if (r.signed_in) {
        $("#invInfo").outerHTML = `<p class="muted" style="margin-bottom:14px">You are signed in as ${esc(r.you)}.</p><button class="btn primary wide" type="submit">Join</button>`;
      } else {
        $("#invInfo").outerHTML = afield("aName", "Your name", "text", 'autocomplete="name" required') +
          afield("aEmail", "E-mail", "email", `autocomplete="email" required ${i.email ? `value="${esc(i.email)}" readonly` : ""}`) +
          afield("aPw", "Choose a password", "password", PW, "At least 10 characters.") +
          `<button class="btn primary wide" type="submit">Create account</button><p class="foot">Already have an account here? <a href="#/login?next=invite/${esc(encodeURIComponent(arg))}">Sign in</a> and open the link again.</p>`;
      }
      authSubmit(async () => {
        const b = {secret: arg}; if (!r.signed_in) Object.assign(b, {name: $("#aName").value, email: $("#aEmail").value, password: $("#aPw").value});
        await api("/api/auth/invite/accept", {method: "POST", body: b}); toast("Welcome to " + i.org_name);
        history.replaceState(null, "", location.pathname + "#/simulators"); boot();
      });
    })();
  } else if (kind === "reset") {
    authCard("Set a new password", "", `<div id="rsInfo" class="empty small"><span class="spin"></span></div>`);
    (async () => {
      let r; try { r = await api("/api/auth/reset", {method: "POST", body: {secret: arg}}); } catch (x) { $("#rsInfo").innerHTML = `<div class="bad-text">${esc(x.message)}</div>`; return; }
      $(".auth-card .lead").innerHTML = `For ${esc(r.email)}. Other browsers signed in to this account are signed out.`;
      $("#rsInfo").outerHTML = afield("aPw", "New password", "password", PW, "At least 10 characters.") + `<button class="btn primary wide" type="submit">Set password</button>`;
      authSubmit(async () => { await api("/api/auth/reset/use", {method: "POST", body: {secret: arg, password: $("#aPw").value}}); toast("Password set. Sign in."); location.hash = "#/login"; });
    })();
  } else if (kind === "authorize") {
    authCard("Connect an AI agent", "", `<div id="azInfo" class="empty small"><span class="spin"></span></div>`);
    (async () => {
      let r; try { r = await api("/api/oauth/consent", {method: "POST", body: {query: arg}}); } catch (x) { $("#azInfo").innerHTML = `<div class="bad-text">${esc(x.message)}</div>`; return; }
      const cur = S.me.org?.id;
      $(".auth-card .lead").innerHTML = `<b>${esc(r.client)}</b> wants to use Graftdeck as you (${esc(S.me.user?.email || "")}).
        ${r.loopback ? "It runs on your computer. Allow it only if you just started it." : `It answers at <b>${esc(r.redirect_host)}</b>.`}`;
      $("#azInfo").outerHTML = ((r.orgs || []).length > 1 ? field("Organization", `<select class="input" id="azO">${r.orgs.map(o => `<option value="${esc(o.id)}" ${o.id === cur ? "selected" : ""}>${esc(o.name)}</option>`).join("")}</select>`) : `<input type="hidden" id="azO" value="${esc(cur || "")}">`) +
        `<div class="field"><span>It may</span>${choices("azR", [["viewer", "Watch", "see simulators and their history"], ["developer", "Run apps", "open simulators and drive its own"], ["admin", "Manage", "drive every simulator of the team"]], "developer", true)}</div>` +
        field("For", `<select class="input" id="azD"><option value="1">1 day</option><option value="7">7 days</option><option value="${Math.min(30, r.max_days)}" selected>${Math.min(30, r.max_days)} days</option></select>`, "You can disconnect it at any time under Agents.") +
        `<div class="fields2"><button class="btn" type="button" id="azNo">Deny</button><button class="btn primary" type="submit">Allow</button></div>`;
      const decide = async approve => {
        const d = await api("/api/oauth/decide", {method: "POST", body: {query: arg, approve, org: $("#azO")?.value, role: $("#af").elements.azR?.value, days: +($("#azD")?.value || 30)}});
        $("#auth").innerHTML = `<div class="auth-card card"><h1>${approve ? "Connected" : "Denied"}</h1><p class="lead">${approve ? "Go back to your agent: it is signed in." : "Nothing was shared."} You can close this tab.</p></div>`;
        location.href = d.redirect;
      };
      authSubmit(() => decide(true)); $("#azNo").onclick = () => decide(false).catch(authErr);
    })();
  } else {
    authCard("Sign in", "", afield("aEmail", "E-mail", "email", 'autocomplete="username" required autofocus') + afield("aPw", "Password", "password", 'autocomplete="current-password" required') +
      `<button class="btn primary wide" type="submit">Sign in</button><p class="foot">Forgot your password? An admin of this installation can send you a reset link.</p>`);
    authSubmit(async () => {
      await api("/api/auth/login", {method: "POST", body: {email: $("#aEmail").value, password: $("#aPw").value}});
      const next = new URLSearchParams(location.hash.slice(location.hash.indexOf("?") + 1)).get("next");
      location.hash = next ? "#/" + next : "#/simulators"; boot();
    });
  }
}
