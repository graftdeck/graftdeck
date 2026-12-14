"use strict";
// Platforms (admins): the selected engine's runtime and toolchain, with progress for downloads and installs.

// waitJob polls a job until it ends
async function waitJob(id, tick) {
  for (;;) { const j = await api("/api/jobs/" + encodeURIComponent(id)); if (tick) tick(j); if (j.state !== "running") return j; await new Promise(r => setTimeout(r, 1500)); }
}
async function fetchAndroidImage(engine) {
  const job = await api(`/api/engines/${encodeURIComponent(engine)}/image/fetch`, {method: "POST"});
  toast(job.title + "…");
  return waitJob(job.id);
}
const jobPct = j => { const m = /(\d+(?:\.\d+)?)\s?%/.exec((j.log || []).slice(-1)[0] || ""); return m ? Math.min(100, +m[1]) : null; };
// jobStrip shows the long jobs of the given kinds: running ones, and those that ended in the last minutes
function jobStrip(el, kinds, onEnd) {
  const seen = new Set(), open = new Set(); let first = true;
  every(3000, async () => {
    const all = (await api("/api/jobs")).filter(j => kinds.some(k => j.kind.startsWith(k)) && !j.kind.endsWith("check-delete") && (j.state === "running" || Date.now() - new Date(j.ended) < 10 * 60000));
    all.filter(j => j.state !== "running" && !seen.has(j.id)).forEach(j => { seen.add(j.id); if (!first && onEnd) onEnd(j); });
    first = false;
    const full = await Promise.all(all.slice(0, 5).map(j => api("/api/jobs/" + encodeURIComponent(j.id)).catch(() => j)));
    el.innerHTML = full.map(j => { const p = jobPct(j), last = (j.log || []).slice(-1)[0] || "";
      return `<div class="card" style="margin-bottom:10px"><div class="cbody" style="padding:12px 16px"><div style="display:flex;align-items:center;gap:10px">${j.state === "running" ? '<span class="spin"></span>' : chip(j.state)}<b class="trunc">${esc(j.title)}</b><span class="sp"></span>
        <span class="faint small nowrap">${j.ended ? "took " + dur(new Date(j.ended) - new Date(j.started)) : "started " + esc(ago(j.started))}</span><button class="btn ghost sm" data-joblog="${esc(j.id)}">${open.has(j.id) ? "Hide" : "Details"}</button></div>
        ${j.state === "running" && p != null ? `<div class="progress" style="margin-top:10px"><i style="width:${p}%"></i></div>` : ""}
        ${j.error ? `<div class="bad-text small" style="margin-top:8px">${esc(j.error)}</div>` : j.state === "running" && last ? `<div class="faint small trunc" style="margin-top:6px">${esc(last)}</div>` : ""}
        ${open.has(j.id) ? `<pre class="log" style="margin-top:10px;max-height:240px">${esc((j.log || []).slice(-80).join("\n") || "No output yet.")}</pre>` : ""}</div></div>`; }).join("");
    $$("[data-joblog]", el).forEach(b => b.onclick = () => { const id = b.dataset.joblog; if (open.has(id)) open.delete(id); else open.add(id); });
  });
}
const xipResumeKey = f => "graftdeck:xip:" + JSON.stringify([f.name, f.size, f.lastModified]);
function xipUploadID(f) {
  try { return sessionStorage.getItem(xipResumeKey(f)); } catch (e) { return null; }
}
function xipResumeHint(input, button, label, resumeLabel) {
  input.onchange = () => {
    const file = input.files[0];
    const resume = file && xipUploadID(file);
    $("[data-xip-resume]", input.form).textContent = resume ? "An earlier upload of this file can resume in this tab." : "";
    button.textContent = resume ? resumeLabel : label;
  };
}

// uploadXip keeps the server's progress when the same file is chosen again in this tab.
async function uploadXip(f, tick) {
  const key = xipResumeKey(f), id = xipUploadID(f);
  let url = id ? "/api/xcodes/uploads/" + encodeURIComponent(id) : "", off = 0, tries = 0, chunk = 16 << 20;
  if (url) {
    try {
      const saved = await api(url);
      if (saved.name === f.name && saved.size === f.size && saved.received < f.size) off = saved.received;
      else url = "";
    } catch (e) { if (e.status !== 404) throw e; url = ""; }
  }
  if (!url) {
    const st = await api("/api/xcodes/uploads", {method: "POST", body: {name: f.name, size: f.size}});
    url = st.url;
    chunk = Math.min(st.chunk || chunk, chunk);
    try { sessionStorage.setItem(key, st.upload.id); } catch (e) {}
  }
  tick(off / f.size);
  while (off < f.size) {
    const end = Math.min(f.size, off + chunk);
    try {
      const r = await fetch(url, {method: "PUT", headers: {"Upload-Offset": String(off), "Content-Type": "application/octet-stream"}, body: f.slice(off, end)});
      if (!r.ok && r.status !== 409) throw new Error((await r.json().catch(() => ({}))).error || r.statusText);
      const next = +(r.headers.get("Upload-Offset") ?? end);
      if (r.status === 409 && (next === off || next === f.size)) throw new Error("Could not finish the upload.");
      off = next; tries = 0;
    } catch (e) {
      if (++tries > 8) throw e;
      await new Promise(r => setTimeout(r, 1500 * tries));
      try { const saved = await api(url); if (saved.received < f.size) off = saved.received; } catch (x) {}
    }
    tick(off / f.size);
  }
  try { sessionStorage.removeItem(key); } catch (e) {}
}
const xipName = f => f.file.split("/").pop();
const xcodeStatus = tc => tc.error ? "Could not read the Xcode version" : tc.value?.xcode ||
  (tc.checking && !tc.value ? "Checking…" : "No Xcode version reported");

// addXcodeFile: a .xip into the library by upload, from a link, or from a path on this machine
function addXcodeFile(x, done) {
  const d = formDialog({title: "Add an Xcode file", ok: "Add",
    body: `<p class="muted small" style="margin-bottom:12px">An <code>Xcode_&lt;version&gt;.xip</code> from <a href="https://developer.apple.com/download/all/?q=xcode" target="_blank" rel="noopener">developer.apple.com</a>, downloaded with your Apple account.</p>
      ${choices("how", [["up", "Upload", "from this computer"], ["url", "From a link", "an address that needs no sign-in"], ["path", "On the server", "a file already on this machine"]], "up")}
      <div data-how="up">${field("File", `<input class="input" name="file" type="file" accept=".xip" style="padding:6px">`, `Up to ${Math.round(x.max_xip_mb / 1024)} GB. Choose the same file again in this tab to resume.`)}<p class="hint" data-xip-resume></p><div class="progress" hidden><i style="width:0"></i></div></div>
      <div data-how="url" hidden>${field("Address", `<input class="input" name="url" type="url" placeholder="https://…/Xcode_27.2.xip">`)}${field("File name", `<input class="input" name="name" placeholder="Xcode_27.2.xip">`, "Only when the address ends in another name.")}</div>
      <div data-how="path" hidden>${field("Path", `<input class="input" name="path" placeholder="/path/to/Xcode_27.2.xip">`)}</div>`,
    submit: async f => {
      const how = f.elements.how.value;
      if (how === "up") {
        const file = f.elements.file.files[0]; if (!file) throw new Error("Choose the .xip file.");
        const bar = $(".progress", f); bar.hidden = false;
        await uploadXip(file, p => { $("i", bar).style.width = (100 * p).toFixed(1) + "%"; });
        toast(file.name + " added");
      } else {
        const body = how === "url" ? {url: fval(f, "url"), name: fval(f, "name")} : {path: fval(f, "path")};
        if (!body.url && !body.path) throw new Error(how === "url" ? "Enter the address." : "Enter the path.");
        const j = await api("/api/xcodes/add", {method: "POST", body}); toast(j.title + "…");
      }
      done();
    }});
  const input = $("[name=file]", d.el), button = $("[data-ok]", d.el);
  xipResumeHint(input, button, "Add", "Resume upload");
  $$("[name=how]", d.el).forEach(r => r.onchange = () => {
    $$("[data-how]", d.el).forEach(b => { b.hidden = b.dataset.how !== r.value; });
    if (r.value === "up") input.onchange(); else button.textContent = "Add";
  });
}

// changeXcode: put another Xcode on an engine, from a file in the library or with the engine's Apple Account
async function changeXcode(b, x, done) {
  const ways = [];
  if (b.can?.install_xcode) { ways.push(["up", "Upload a file", "an Xcode .xip from your computer"]); if (x.xips.length) ways.push(["lib", "A file already here", "from the Xcode files on this machine"]); }
  if (b.can?.apple_account) ways.push(["acct", "Apple Account", "the engine downloads it itself"]);
  const d = formDialog({title: "Change Xcode on " + b.backend, ok: "Install",
    body: `${ways.length > 1 ? choices("way", ways, ways[0][0]) : `<input type="hidden" name="way" value="${ways[0][0]}">`}
      <div data-way="up">${field("Xcode file", `<input class="input" name="upfile" type="file" accept=".xip" style="padding:6px">`, `Xcode_&lt;version&gt;.xip from <a href="https://developer.apple.com/download/all/?q=xcode" target="_blank" rel="noopener">developer.apple.com</a>, downloaded with your Apple account. Up to ${Math.round(x.max_xip_mb / 1024)} GB. Choose the same file again in this tab to resume.`)}<p class="hint" data-xip-resume></p><div class="progress" hidden style="margin-bottom:14px"><i style="width:0"></i></div></div>
      <div data-way="lib" hidden>${field("Xcode file", `<select class="input" name="file">${x.xips.map(f => `<option value="${esc(xipName(f))}">Xcode ${esc(f.version)} · ${(f.size / 1e9).toFixed(1)} GB</option>`).join("")}</select>`)}</div>
      <div data-way="acct" hidden><div id="acctBox" class="muted small"><span class="spin"></span></div>${field("Xcode version", `<input class="input" name="version" placeholder="27.2">`, "Empty for the newest.")}</div>
      <p class="faint small">The engine builds with this Xcode from then on. It takes a while; running simulators keep working.</p>`,
    submit: async f => {
      const way = f.elements.way.value; let file = fval(f, "file");
      if (way === "up") { // the file goes into this machine's Xcode files first, then onto the engine
        const up = f.elements.upfile.files[0]; if (!up) throw new Error("Choose the .xip file.");
        const bar = $(".progress", f); bar.hidden = false;
        await uploadXip(up, p => { $("i", bar).style.width = (100 * p).toFixed(1) + "%"; });
        const now = ((await api("/api/xcodes")).xips || []).map(xipName), had = new Set(x.xips.map(xipName));
        file = now.find(n => n === up.name) || now.find(n => !had.has(n)) || "";
        if (!file) throw new Error("The file was uploaded but is not among the Xcode files. Is its name Xcode_<version>.xip?");
      }
      const j = way === "acct" ? await api(`/api/engines/${encodeURIComponent(b.backend)}/xcode/download`, {method: "POST", body: {version: fval(f, "version")}})
        : await api(`/api/engines/${encodeURIComponent(b.backend)}/xcode/install`, {method: "POST", body: {file}});
      toast(j.title + "…"); done();
    }});
  const input = $("[name=upfile]", d.el), button = $("[data-ok]", d.el);
  xipResumeHint(input, button, "Upload and install", "Resume upload and install");
  const show = w => { $$("[data-way]", d.el).forEach(el => { el.hidden = el.dataset.way !== w; }); if (w === "up") input.onchange(); else button.textContent = w === "acct" ? "Download and install" : "Install"; };
  $$("input[name=way][type=radio]", d.el).forEach(r => r.onchange = () => show(r.value)); show(ways[0][0]);
  if (b.can?.apple_account) api(`/api/engines/${encodeURIComponent(b.backend)}/account`).then(a => { const box = $("#acctBox", d.el); if (box) box.innerHTML = `<pre class="log" style="margin-bottom:10px">${esc(a.status || a.error || "")}</pre>${a.hint ? `<p style="margin-bottom:12px">${esc(a.hint)}</p>` : ""}`; },
    e => { const box = $("#acctBox", d.el); if (box) box.textContent = e.message; });
}

// removeRuntime first asks the engine what the removal takes with it, then removes
async function removeRuntime(engine, r, done) {
  let ready = false;
  const d = openDialog({title: "Remove " + r.name + "?", body: `<div id="rmInfo" class="muted"><span class="spin"></span> Checking what this removes…</div>`,
    footer: `<button class="btn" type="button" data-close>Cancel</button><button class="btn danger solid" type="button" id="rmGo" disabled>Remove</button>`});
  try {
    const j = await waitJob((await api(`/api/engines/${encodeURIComponent(engine)}/runtimes/${encodeURIComponent(r.build)}/check-delete`, {method: "POST"})).id);
    if (d.closed) return;
    $("#rmInfo", d.el).innerHTML = j.state === "failed" ? `<p class="bad-text">${esc(j.error || "The check failed.")}</p>` :
      `<p style="margin-bottom:10px">Simulators on this version stop working. The engine reports:</p><pre class="log" style="max-height:220px">${esc((j.log || []).join("\n") || "Nothing else is removed.")}</pre>`;
    ready = j.state !== "failed";
  } catch (e) { if (!d.closed) $("#rmInfo", d.el).innerHTML = `<p class="bad-text">${esc(e.message)}</p>`; }
  if (d.closed) return;
  $("#rmGo", d.el).disabled = !ready;
  $("#rmGo", d.el).onclick = async () => { try { const j = await api(`/api/engines/${encodeURIComponent(engine)}/runtimes/${encodeURIComponent(r.build)}/delete`, {method: "POST"}); toast(j.title + "…"); d.close(); done(); } catch (e) { toast(e.message, "bad"); } };
}

// The overview reports an empty image_build for the Emulator, whose image is managed by the Android SDK.
const androidEngineKind = o => o?.image_build ? "Cuttlefish" : o?.image_build === "" ? "Emulator" : "";

function androidPlatform(engine, el, jobs, overview, showTabs) {
  const base = `/api/engines/${encodeURIComponent(engine)}`;
  const imagesURL = base + "/images";
  let last, fetching = false;
  const changing = new Set();
  jobStrip(jobs, ["image.fetch", "image.install", "image.remove"]);
  const refresh = async () => {
    let o;
    try { o = overview || await api(base + "/overview"); } catch (err) {
      if (el.isConnected && !last) el.innerHTML = empty("Could not read Android setup", esc(err.message));
      throw err;
    }
    overview = null;
    if (!el.isConnected) return;
    const kind = androidEngineKind(o), emulator = kind === "Emulator";
    const catalogue = emulator ? await api(imagesURL).catch(err => ({installed_error: err.message})) : null;
    if (!el.isConnected) return;
    const build = catalogue?.default || o.image_build || o.health?.facts?.build, t = o.toolchain || {};
    const unavailable = t.error ? "check failed" : t.checking ? "checking…" : "not reported";
    const key = JSON.stringify([kind, build, t.checks, t.error, !t.checks && unavailable, catalogue, [...changing]]);
    if (key === last) return;
    last = key;
    showTabs(kind);
    const checks = new Map((t.checks || []).map(c => [c.name, c]));
    const row = (label, c, {ready = "ready", missing = "missing", manual = "review", fix = false} = {}) => `<div class="row" style="--cols:minmax(0,1fr) auto;row-gap:6px">
      <div style="min-width:0;overflow-wrap:anywhere"><b>${esc(label)}</b>${c?.detail ? `<div class="muted small" style="white-space:pre-line">${esc(c.detail)}</div>` : ""}</div>
      ${c?.status === "ok" ? tag(ready, "ok") : c?.status === "missing" ? tag(missing, "warn") : tag(c ? manual : unavailable)}
      ${fix && c?.fix ? `<div style="grid-column:1 / -1">${copyable(c.fix, true)}</div>` : ""}</div>`;
    const scrcpy = `<div class="list">${row("scrcpy server", checks.get("scrcpy server"), {ready: "verified", missing: "unavailable", manual: "disabled"})}</div>`;
    const action = label => `<button type="button" class="btn sm" id="vFetchImage" ${fetching ? "disabled" : ""}>${label}</button>`;
    const sdkChecks = emulator ? `<div class="shead"><h2>Emulator SDK checks</h2></div><div class="list">
      ${[["SDK root", "SDK root"], ["emulator", "Emulator"], ["platform-tools/adb", "Platform tools (ADB)"], ["Android SDK licences", "SDK licences"]]
        .map(([name, label]) => row(label, checks.get(name), {fix: true})).join("")}</div>` : "";
    const installed = catalogue?.installed || [], available = catalogue?.available || {};
    const installedPackages = new Set(installed.map(image => image.build));
    const offered = (available.value || []).filter(image => !installedPackages.has(image.build));
    const imageRow = (image, verb) => `<div class="row" style="--cols:minmax(0,1fr) auto">
      <div style="min-width:0;overflow-wrap:anywhere"><b>${esc(image.label)}</b><div class="muted small">${esc(image.build)}</div></div>
      ${verb === "Remove" && image.build === catalogue.default ? tag("Default", "ok") : `<button type="button" class="btn sm"
        data-image-package="${esc(image.build)}" data-image-action="${verb.toLowerCase()}" aria-label="${verb} ${esc(image.label)}"
        ${changing.has(image.build) ? "disabled" : ""}>${verb}</button>`}</div>`;
    const imageMessage = message => `<div class="row muted small">${esc(message)}</div>`;
    const images = emulator && catalogue.supported !== false ? `<div class="shead"><h2>Installed Android images</h2></div><div class="list">
      ${catalogue.installed_error ? imageMessage(catalogue.installed_error) : installed.map(image => imageRow(image, "Remove")).join("") || imageMessage("No installed images.")}</div>
      <div class="shead"><h2>Available Android images</h2></div><div class="list">
      ${offered.map(image => imageRow(image, "Install")).join("")}
      ${available.error ? imageMessage(available.error) : available.checking ? imageMessage("Checking the SDK catalogue…") : offered.length ? "" : imageMessage("No additional images available.")}</div>
      <p class="muted small">If installation requires a licence, review the <a href="https://developer.android.com/studio/terms">Android SDK License Agreement</a> and accept it on the engine host.</p>` : "";
    el.innerHTML = `${t.error ? `<div class="banner bad">${ic("warn")}<span>${esc(t.error)}</span></div>` : ""}
      <div class="shead"><h2>${emulator ? "Android system image" : "Android image"}</h2><span class="sp"></span>${kind === "Cuttlefish" ? action("Fetch or update") : ""}</div>
      <div class="list">${row(build || (emulator ? "System image package" : "Image build"), checks.get("Android image"), {fix: emulator})}</div>
      ${images}
      <div class="shead"><h2>Live screen</h2><span class="sp"></span>${emulator ? action("Verify or fetch scrcpy server") : ""}</div>${scrcpy}
      ${sdkChecks}
      <div class="shead"><h2>Android SDK for source builds</h2></div><div class="card"><div class="cbody muted small">
          Install the SDK command-line tools, the platform and the build-tools your project needs. Set <code>backend.android.sdk_dir</code> on the Android host.
          Review and accept the licences yourself. Graftdeck never accepts licences.
          ${copyable("sdkmanager --licenses", true)}</div></div>`;
    const button = $("#vFetchImage", el);
    if (button) button.onclick = async () => {
      fetching = button.disabled = true;
      try { await fetchAndroidImage(engine); } catch (err) { toast(err.message, "bad"); }
      finally {
        fetching = false;
        const current = $("#vFetchImage", el);
        if (current) current.disabled = false;
      }
    };
    $$("[data-image-package]", el).forEach(button => button.onclick = async () => {
      const {imagePackage, imageAction} = button.dataset;
      if (changing.has(imagePackage)) return;
      if (imageAction === "remove" && !await ask("Remove this Android image?", esc(imagePackage), "Remove")) return;
      if (changing.has(imagePackage)) return;
      changing.add(imagePackage);
      button.disabled = true;
      try {
        const job = await api(`${imagesURL}/${encodeURIComponent(imagePackage)}/${imageAction}`, {method: "POST"});
        toast(job.title + "…");
        await waitJob(job.id);
      } catch (err) { toast(err.message, "bad"); }
      finally {
        changing.delete(imagePackage);
        last = undefined;
        if (el.isConnected) await refresh().catch(err => toast(err.message, "bad"));
      }
    });
  };
  every(R(), refresh);
}

const PLATFORMS_TITLE = "Platforms";
page("versions", {title: PLATFORMS_TITLE, perm: "instance", async render(parts) {
  $("#page").innerHTML = `<div class="page">${phead(PLATFORMS_TITLE)}${skel(3)}</div>`;
  const route = S.route, active = () => S.route === route;
  const x = await api("/api/xcodes");
  if (!active()) return;
  const names = x.backends.map(b => b.backend);
  const dflt = (S.info?.backends || []).find(e => e.default)?.name;
  const cur = names.includes(parts[0]) ? parts[0] : (names.includes(dflt) ? dflt : names[0]);
  if (!cur) { $("#page").innerHTML = `<div class="page">${phead(PLATFORMS_TITLE)}${empty("No engine is set up", "Add an engine in Settings first.")}</div>`; return; }
  const android = names.includes("android") ? await api("/api/engines/android/overview").catch(() => null) : null;
  if (!active()) return;
  const label = (name, kind) => {
    if (name === "android") return kind ? "Android · " + kind : "Android";
    if (name === "x86sim") return "iOS · x86sim";
    if (name === "xnulinux") return "macOS · xnulinux";
    return name;
  };
  $("#page").innerHTML = `<div class="page"><div id="vHead"></div><div id="vJobs"></div>${cur === "android" ?
    `<div id="vAndroid">${skel(3)}</div>` : '<div id="vXcode"></div><div id="vRt"></div><div id="vFiles"></div>'}<div id="vAgent"></div></div>`;
  if (typeof agentHelp === "function") agentHelp($("#vAgent"), cur === "android" ? ["android"] : cur === "x86sim" ? ["xcode", "ios-versions"] : []);
  const head = $("#vHead");
  let shownKind;
  const showTabs = kind => {
    if (kind === shownKind) return;
    shownKind = kind;
    head.innerHTML = names.length > 1 ? phead(PLATFORMS_TITLE) + tabsHTML("#/versions", names.map(n => [n, label(n, kind)]), cur) :
      phead(PLATFORMS_TITLE, {sub: esc(label(cur, kind))});
    $("[aria-selected=true]", head)?.scrollIntoView({block: "nearest", inline: "nearest"});
  };
  showTabs(androidEngineKind(android));
  if (cur === "android") return androidPlatform(cur, $("#vAndroid"), $("#vJobs"), android, showTabs);
  applePlatform(cur, x, active);
}});

function applePlatform(cur, x, active) {
  const st = {platform: "iOS", betas: false, catalog: null, error: ""};
  const b = () => x.backends.find(e => e.backend === cur) || {};
  const reload = async () => { x = await api("/api/xcodes"); if (active()) { drawXcode(); drawFiles(); } };
  const drawXcode = () => {
    const e = b(), tc = e.toolchain || {}, v = tc.value || {}, change = e.can?.install_xcode || e.can?.apple_account;
    $("#vXcode").innerHTML = `<div class="shead"><h2>Xcode</h2></div><div class="list"><div class="row" style="--cols:minmax(0,1fr) auto"><div class="main"><div class="t">
      <b>${esc(xcodeStatus(tc))}</b><span class="s">${tc.error ? esc(tc.error) : v.xcode ? "In use on " + esc(cur) : ""}</span></div></div>
      <div class="act">${change ? `<button class="btn" id="vChange">${tc.value && !v.sdk_ready ? "Install SDK" : "Change Xcode"}</button>` : ""}</div></div></div>`;
    if ($("#vChange")) $("#vChange").onclick = () => changeXcode(e, x, reload);
  };
  const drawFiles = () => {
    const inst = x.backends.filter(e => e.can?.install_xcode);
    $("#vFiles").innerHTML = `<div class="shead"><h2>Xcode files on this machine</h2><span class="sp"></span><button class="btn sm" id="vAdd">${ic("plus")}Add file</button></div>
      ${x.xips.length ? `<div class="list">${x.xips.map(f => `<div class="row" style="--cols:minmax(0,1fr) 90px auto"><div class="main"><div class="t"><b>Xcode ${esc(f.version)}</b><span class="s">${esc(xipName(f))}<span class="only-s"> · ${(f.size / 1e9).toFixed(1)} GB</span></span></div></div>
        <div class="c">${(f.size / 1e9).toFixed(1)} GB</div><div class="act">${moreBtn("xip", {file: xipName(f)})}</div></div>`).join("")}</div>` : `<div class="list">${empty("No Xcode file", "Needed only to change an engine's Xcode.").replace('class="empty"', 'class="empty small"')}</div>`}`;
    $("#vAdd").onclick = () => addXcodeFile(x, reload);
    MENUS.xip = btn => [...inst.map(e => ({label: "Install on " + e.backend, icon: "download", run: async () => { try { const j = await api(`/api/engines/${encodeURIComponent(e.backend)}/xcode/install`, {method: "POST", body: {file: btn.dataset.file}}); toast(j.title + "…"); } catch (err) { toast(err.message, "bad"); } }})),
      {label: "Delete the file", icon: "trash", danger: true, run: async () => { if (!await ask("Delete " + btn.dataset.file + "?", "The engines keep the Xcode they already installed.")) return; try { await api(`/api/xcodes/files/${encodeURIComponent(btn.dataset.file)}`, {method: "DELETE"}); reload(); } catch (err) { toast(err.message, "bad"); } }}];
  };
  const drawRt = () => {
    const e = b(), el = $("#vRt"), v = (e.toolchain || {}).value || {};
    if (!e.can?.runtimes) { // an engine that cannot change its versions: show what it has
      el.innerHTML = `<div class="shead"><h2>Simulator versions</h2></div><div class="list">${(v.runtimes || []).length ? v.runtimes.map(r => `<div class="row" style="--cols:minmax(0,1fr) auto"><div class="main"><div class="t"><b>${esc(r.name)}</b><span class="s">${esc(r.build || "")}${r.devices ? " · " + esc(r.devices) + " devices" : ""}</span></div></div><div class="act">${r.note === "not available" ? tag("unavailable", "warn") : tag("installed", "ok")}</div></div>`).join("") : empty("None reported").replace('class="empty"', 'class="empty small"')}</div>`;
      return;
    }
    const c = st.catalog, plats = c ? [...new Set(c.map(r => r.name.split(" ")[0]))] : [];
    if (c && !plats.includes(st.platform)) st.platform = plats[0] || "iOS";
    const rows = c ? c.filter(r => r.name.startsWith(st.platform + " ") && (r.installed || st.betas || !r.beta)).sort((p, q) => (q.installed - p.installed) || q.build.localeCompare(p.build, undefined, {numeric: true})) : [];
    const row = r => `<div class="row" style="--cols:minmax(0,1fr) 110px 90px auto"><div class="main"><div class="t"><b>${esc(r.name)}${r.beta ? ' <span class="faint" style="font-weight:400">beta</span>' : ""}</b><span class="s only-s">${esc(r.size || "")}</span></div></div>
      <div class="c mono">${esc(r.build)}</div><div class="c">${esc(r.size || "")}</div>
      <div class="act">${r.installed ? `${tag("installed", "ok")}${moreBtn("rt", {build: r.build})}` : `<button class="btn sm" data-get="${esc(r.build)}">${ic("download")}Download</button>`}</div></div>`;
    el.innerHTML = `<div class="shead"><h2>Simulator versions</h2><span class="sp"></span>
        ${plats.length > 1 ? `<div class="seg">${plats.map(p => `<button type="button" data-plat="${esc(p)}" class="${p === st.platform ? "on" : ""}">${esc(p)}</button>`).join("")}</div>` : ""}
        <span style="display:inline-flex;align-items:center;gap:8px"><label class="check small"><input type="checkbox" id="vBeta" ${st.betas ? "checked" : ""}>Betas</label><button class="btn ghost icon sm" id="vFresh" title="Read Apple's list again" aria-label="Read Apple's list again">${ic("refresh")}</button></span></div>
      ${st.error ? `<div class="banner bad">${ic("warn")}<span>${esc(st.error)}</span></div>` : ""}
      ${!c ? (st.error ? "" : skel(3)) : rows.length ? `<div class="list">${rows.map(row).join("")}</div>` : `<div class="list">${empty("No " + st.platform + " version here").replace('class="empty"', 'class="empty small"')}</div>`}`;
    $$("[data-plat]", el).forEach(p => p.onclick = () => { st.platform = p.dataset.plat; drawRt(); });
    $("#vBeta").onchange = ev => { st.betas = ev.target.checked; drawRt(); };
    $("#vFresh").onclick = () => { st.catalog = null; drawRt(); loadRt(true); };
    $$("[data-get]", el).forEach(g => g.onclick = async () => { const r = c.find(q => q.build === g.dataset.get);
      const d = openDialog({title: "Download " + r.name + "?", body: `<p class="muted">${esc(r.size || "About 8 GB")} from Apple, onto ${esc(cur)}. It can take from minutes to an hour.</p>`,
        footer: `<button class="btn" type="button" data-close>Cancel</button><button class="btn primary" type="button" id="dlGo">Download</button>`});
      $("#dlGo", d.el).onclick = async () => { try { const j = await api(`/api/engines/${encodeURIComponent(cur)}/runtimes/${encodeURIComponent(r.build)}/fetch`, {method: "POST"}); toast(j.title + "…"); d.close(); } catch (err) { toast(err.message, "bad"); } }; });
    MENUS.rt = btn => [{label: "Remove", icon: "trash", danger: true, run: () => removeRuntime(cur, c.find(q => q.build === btn.dataset.build), () => {})}];
  };
  const loadRt = async fresh => {
    if (!active() || !b().can?.runtimes) return;
    try {
      const r = (await api(`/api/engines/${encodeURIComponent(cur)}/runtimes${fresh ? "?fresh=1" : ""}`)).catalog || {};
      if (r.value) { st.catalog = r.value; st.error = ""; } else if (r.error) st.error = r.error; else if (active()) setTimeout(() => loadRt(false), 4000);
    } catch (e) { st.error = e.message; }
    if (active()) drawRt();
  };
  drawXcode(); drawRt(); drawFiles(); loadRt(false);
  // an engine still answering its first check: ask again until it has
  S.timers.push(setInterval(() => { if (b().toolchain?.checking && !b().toolchain.value && !$(".overlay")) reload().then(() => { if (active()) drawRt(); }).catch(() => {}); }, 2 * R()));
  jobStrip($("#vJobs"), ["xcode.", "runtime."], () => { reload(); loadRt(true); });
}
