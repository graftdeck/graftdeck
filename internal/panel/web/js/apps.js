"use strict";
// Apps: what the team uploaded (an .apk, .ipa, a built .app, a project). Add one by button or by dropping a file on the
// page; run it on a new simulator with one click.

const APP_KIND = a => a.error ? ["Not recognized", "bad"] : a.kind === "project" ? ["Project", ""] : a.platform === "android" ? ["Android APK", "ok"] : a.platform === "device" ? ["Device build", "warn"] : ["Simulator app", "ok"];

page("apps", {title: "Apps", perm: "view", render() {
  const use = can("use"), actions = use ? `<input type="file" id="apFile" accept=".apk,.zip,.ipa,.tar,.tgz,.gz" hidden><button class="btn primary" id="apAdd">${ic("plus")}<span class="lbl">Add app</span></button>` : "";
  $("#page").innerHTML = `<div class="page" id="apPage">${phead("Apps", {actions})}
    ${use ? `<div id="apUp"></div><div id="apL">${skel(3)}</div><p class="faint small" id="apNote" style="margin-top:10px"></p>` : ""}
    <section style="margin-top:20px" aria-labelledby="apStatesTitle"><h2 id="apStatesTitle">Saved states</h2><div id="apStates">${skel(2)}</div></section></div>`;
  const states = $("#apStates");
  const drawStates = async () => {
    try {
      const {states: rows} = await api("/api/states");
      states.innerHTML = rows.length ? `<div class="list">${rows.map(s => `<div class="row" style="--cols:minmax(0,1fr) auto"><div class="main"><div class="t"><b>${esc(s.title)}</b>
        <span class="s">${esc(s.model)} · iOS ${esc(s.ios_version)} · ${bytes(s.size_bytes)} · ${esc(s.saved_by)} · ${esc(dt(s.saved_at))}</span></div></div>
        <div class="act">${use ? `<button class="btn sm" data-start-state="${esc(s.id)}">Open</button><button class="btn sm danger" data-delete-state="${esc(s.id)}">Delete</button>` : ""}</div></div>`).join("")}</div>` : empty("No saved states yet");
      $$("[data-start-state]", states).forEach(b => b.onclick = () => newSimulator({state: b.dataset.startState}));
      $$("[data-delete-state]", states).forEach(b => b.onclick = async () => {
        if (!await ask("Delete this saved state?", "Simulators opened from it keep running.")) return;
        try { await api(`/api/states/${encodeURIComponent(b.dataset.deleteState)}`, {method: "DELETE"}); await drawStates(); }
        catch (e) { toast(e.message, "bad"); }
      });
    } catch (e) { states.innerHTML = empty("Saved states unavailable", esc(e.message)); }
  };
  if (!use) return drawStates();
  const cols = "minmax(0,2fr) 130px 90px minmax(0,1fr) auto";
  const draw = async () => {
    let r; try { r = await api("/api/apps"); } catch (e) { $("#apL").innerHTML = `<div class="list">${empty("The apps could not be read", esc(e.message))}</div>`; return; }
    const apps = r.apps || [];
    $("#apNote").textContent = apps.length && r.keep_days ? `An app nobody runs for ${r.keep_days} days is removed.` : "";
    $("#apL").innerHTML = apps.length ? `<div class="list"><div class="row head" style="--cols:${cols}"><div>App</div><div>Kind</div><div>Size</div><div>Added</div><div></div></div>${apps.map(a => { const [k, c] = APP_KIND(a);
      return `<div class="row" style="--cols:${cols}"><div class="main"><span class="avatar" style="border-radius:8px;background:var(--raised);color:var(--text-2)">${ic(a.kind === "project" ? "folder" : "box")}</span><div class="t"><b>${esc(a.title || a.name)}</b>
          <span class="s">${esc(a.error || a.bundle_id || a.name)}${a.version ? " · " + esc(a.version) : ""}<span class="only-s"> · ${esc(k)}</span></span></div></div>
        <div class="c">${tag(k, c)}</div><div class="c">${bytes(a.size)}</div><div class="c">${esc(a.mine ? "You" : a.owner_name || "")} · ${esc(ago(a.created))}</div>
        <div class="act">${a.error ? "" : `<button class="btn sm" data-run="${esc(a.id)}">${ic("play")}Run</button>`}${a.can_delete ? moreBtn("app", {aid: a.id, title: a.title || a.name}) : ""}</div></div>`; }).join("")}</div>`
      : `<div class="drop" id="apDrop"><b>No app yet</b>Drop an .apk, an .ipa, a built .app (zipped) or a project folder as .zip here, or use "Add app".</div>`;
    $$("[data-run]").forEach(b => b.onclick = () => newSimulator({app: b.dataset.run}));
    if ($("#apDrop")) $("#apDrop").onclick = () => $("#apFile").click();
  };
  const upload = async file => {
    const el = $("#apUp");
    el.innerHTML = `<div class="card" style="margin-bottom:12px"><div class="cbody" style="padding:12px 16px"><div style="display:flex;gap:10px;align-items:center;margin-bottom:8px"><span class="spin"></span><b class="trunc">${esc(file.name)}</b><span class="sp"></span><span class="faint small" id="apPct">0%</span></div><div class="progress"><i style="width:0"></i></div></div></div>`;
    try { await uploadFile(file, p => { if (!$("#apPct")) return; $("#apPct").textContent = (100 * p).toFixed(0) + "% of " + bytes(file.size); $(".progress i", el).style.width = (100 * p).toFixed(1) + "%"; }); toast(file.name + " added"); }
    catch (e) { toast(e.message, "bad"); }
    if ($("#apUp")) { $("#apUp").innerHTML = ""; draw(); }
  };
  MENUS.app = b => [{label: "Delete", icon: "trash", danger: true, run: async () => { if (!await ask("Delete " + b.dataset.title + "?", "Simulators that already run it keep running.")) return; try { await api(`/api/apps/${encodeURIComponent(b.dataset.aid)}`, {method: "DELETE"}); draw(); } catch (e) { toast(e.message, "bad"); } }}];
  $("#apAdd").onclick = () => $("#apFile").click();
  $("#apFile").onchange = e => { const f = e.target.files[0]; e.target.value = ""; if (f) upload(f); };
  // dropping a file anywhere on the page adds it
  const pg = $("#apPage"), over = on => { const d = $("#apDrop"); if (d) d.classList.toggle("over", on); };
  pg.ondragover = e => { e.preventDefault(); over(true); }; pg.ondragleave = () => over(false);
  pg.ondrop = e => { e.preventDefault(); over(false); const f = e.dataTransfer?.files?.[0]; if (f) upload(f); };
  return Promise.all([draw(), drawStates()]);
}});
