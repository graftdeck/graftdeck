"use strict";
// Engines (admins): the machines that run devices. A card per engine; an engine's page has its checks, its
// devices and what only that engine has (x86sim: pre-translation and its own console; xnulinux: the macOS screen).

const engState = b => { const h = b.health || {}; return h.error ? "failed" : !h.checked || h.checked.startsWith("0001") ? "checking" : "ready"; };
const installedIOS = v => (v?.runtimes || []).filter(r => r.name.startsWith("iOS ") && r.note !== "not available");
const engChip = b => chip(engState(b), {failed: "not answering", ready: "ready", checking: "checking"}[engState(b)]);
const HEALTH_LABEL = {cvd: "Cuttlefish", adb: "ADB", "/dev/kvm": "KVM", build: "Image build",backend: "", host: "Host", macos: "macOS", runtimes: "Simulator versions", xcode: "Xcode", version: "Version", os: "System", cpus: "CPUs", memory: "Memory"};

function poolLine(name, engine) {
  const p = engine.pool;
  if (p) return esc([`${p.ready} of ${p.size} ready`, p.model, p.runtime, p.filling > 0 && `${p.filling} filling`,
    p.leased > 0 && `${p.leased} leased`, p.ready < p.size && p.note].filter(Boolean).join(" · "));
  if (!engine.pool_off || !can("instance")) return "";
  return name === "x86sim" || name === "android" ? `Off · <code>backend.${name}.pool.size</code>` : "Off";
}

function engineList() {
  $("#page").innerHTML = `<div class="page">${phead("Engines", {sub: "The machines that run devices", actions: can("instance") ? `<button class="btn primary" id="enAdd">${ic("plus")}<span class="lbl">Add engine</span></button>` : ""})}
    <div id="enHost"></div><div id="enL">${skel(2)}</div></div>`;
  if ($("#enAdd")) $("#enAdd").onclick = () => engineSettingsDialog(addEngineDialog);
  every(3 * R(), async () => {
    const [bs, devs, settings] = await Promise.all([api("/api/backends"), api("/api/devices").catch(() => []), api(ENGINE_SETTINGS).catch(() => null)]);
    const saved = settings ? settings.kinds.filter(k => k.enabled) : null;
    const pending = (saved || []).filter(k => !bs.some(b => b.name === k.backend));
    const leaving = name => saved && !saved.some(k => k.backend === name);
    const h = S.info?.host;
    $("#enHost").innerHTML = h ? `<div class="card" style="margin-bottom:16px"><div class="cbody" style="display:grid;gap:10px 28px;grid-template-columns:repeat(auto-fit,minmax(220px,1fr))">
      ${meterHTML("CPU", h.cpu_pct, h.cpu_pct.toFixed(0) + "%")}${meterHTML("Memory", h.mem_total_mb ? 100 * h.mem_used_mb / h.mem_total_mb : 0, mb(h.mem_used_mb) + " of " + mb(h.mem_total_mb))}
      ${meterHTML("Disk", h.disk_total_gb ? 100 * (1 - h.disk_free_gb / h.disk_total_gb) : 0, h.disk_free_gb.toFixed(0) + " GB free")}</div></div>` : "";
    $("#enL").innerHTML = bs.length ? `<div class="cards" style="grid-template-columns:repeat(auto-fill,minmax(min(320px,100%),1fr))">${bs.map(b => {
      const v = (b.health || {}).value || {}, d = (devs.find(x => x.backend === b.name) || {}).devices || [], on = d.filter(x => x.device.running).length;
      const facts = Object.entries(v).filter(([k]) => HEALTH_LABEL[k]).map(([k, x]) => `<dt>${esc(HEALTH_LABEL[k])}</dt><dd>${esc(x)}</dd>`).join("");
      const pool = poolLine(b.name, b);
      return `<a class="card simcard" href="#/engines/${esc(encodeURIComponent(b.name))}"><div class="top"><span class="ico">${ic("server")}</span><div style="min-width:0"><b>${esc(b.label || b.name)}</b><span class="s">${b.default ? "Installation default" : "Available for new devices"}</span></div><span class="sp"></span>${engChip(b)}</div>
        ${(b.health || {}).error ? `<div class="bad-text small" style="overflow-wrap:anywhere">${esc(b.health.error.slice(0, 260))}</div>` : facts ? `<dl class="kv small" style="grid-template-columns:130px minmax(0,1fr);gap:4px 12px">${facts}</dl>` : ""}
        ${pool ? `<div class="small muted" style="overflow-wrap:anywhere">Ready devices · ${pool}</div>` : ""}
        ${leaving(b.name) ? `<div class="small warn-text">Removed: it stops after Graftdeck restarts.</div>` : ""}
        <div class="foot">${on} running · ${d.length} device${d.length === 1 ? "" : "s"}</div></a>`; }).join("")}${pending.map(k => `<div class="card simcard"><div class="top"><span class="ico">${ic("server")}</span><div style="min-width:0"><b>${esc(k.label)}</b><span class="s">Saved · starts after Graftdeck restarts</span></div><span class="sp"></span>${tag("waiting", "warn")}</div>
        <div class="small muted">${esc(ENGINE_GUIDE[k.id]?.text || "")}</div>
        <div class="foot"><span class="sp"></span><button type="button" class="btn sm" data-rm="${esc(k.backend)}" data-label="${esc(k.label)}">Remove</button></div></div>`).join("")}</div>` : `<div class="list">${empty("No engine is set up", "Choose Add engine to get started.")}</div>`;
    $$("[data-rm]", $("#enL")).forEach(b => b.onclick = () => removeEngine(b.dataset.rm, b.dataset.label));
  });
}

const ENGINE_SETTINGS = "/api/engine-settings";

// removeEngine takes an engine out of the settings; it stops at the next restart. Nothing on its machine is deleted.
async function removeEngine(name, label) {
  if (!await ask(`Remove ${label}?`, "Graftdeck stops using this engine after a restart. Close its devices and turn off its ready devices first. Nothing on the engine’s machine is deleted, and you can add it again later.", "Remove")) return;
  try {
    const r = await api(ENGINE_SETTINGS + "/remove", {method: "POST", body: {backend: name}});
    savedEngineSettings(openDialog({title: "Engine removed", body: ""}), r);
  } catch (e) { toast(e.message, "bad"); }
}

async function engineSettingsDialog(open) {
  try { open(await api(ENGINE_SETTINGS)); } catch (e) { toast(e.message, "bad"); }
}

const SETUP_FIELDS = {
  cuttlefish: [["build", "Cuttlefish build"], ["image_dir", "Image directory"], ["sdk_dir", "SDK directory for Gradle (optional)"]],
  emulator: [["sdk_root", "Android SDK root"], ["system_image", "System image package"], ["sdk_dir", "SDK directory for Gradle (optional)"]],
  xnulinux: [["host", "Hosted macOS host"], ["user", "SSH user"], ["key_file", "SSH private key path (optional)"],
    ["jump", "SSH jump host or alias (optional)"], ["linux_host", "xnulinux Linux host or alias (optional)"]],
};

function engineSetupFields(data, kind) {
  if (kind === "x86sim") return '<p class="muted small">Uses the configured x86sim command and workspace. Run the host checks to see the SDK and runtime setup.</p>';
  return (SETUP_FIELDS[kind] || []).map(([name, label]) =>
    field(label, `<input class="input" name="${esc(name)}" value="${esc(data[kind]?.[name] || "")}">`)).join("");
}

function setupChecksHTML(checks) {
  return checks?.length ? `<div class="list">${checks.map(c => `<div class="row engine-check" style="--cols:minmax(0,1fr)"><div>
    <b>${esc(c.name)}</b> · ${esc(c.status)}${c.detail ? `<div class="muted small">${esc(c.detail)}</div>` : ""}${c.fix ? copyable(c.fix, true) : ""}</div></div>`).join("")}</div>`
    : '<p class="muted small">No checks were reported.</p>';
}

function savedEngineSettings(d, r) {
  const manual = `<div${r.can_restart ? " hidden" : ""} id="engManual"><p class="muted small">Run on the Graftdeck host to apply.</p>${copyable(r.restart_command, true)}</div>`;
  d.result(`<p>Settings saved. Restart Graftdeck to apply them.</p>
    ${r.can_restart ? '<p class="muted small">Let any device opens, builds and engine jobs finish first.</p><button type="button" class="btn primary" id="engRestart">Restart Graftdeck</button><p role="status" id="engRestartStatus"></p>' : ""}
    ${manual}`);
  const button = $("#engRestart", d.el);
  if (!button) return;
  const status = $("#engRestartStatus", d.el);
  const fallback = message => {
    status.textContent = message;
    $("#engManual", d.el).hidden = false;
    button.disabled = false;
  };
  button.onclick = async () => {
    button.disabled = true;
    try {
      const res = await api("/api/restart", {method: "POST"});
      status.textContent = "Restarting…";
      waitBack(res.started, () => fallback("Could not confirm the restart."));
    } catch (e) { fallback(e.message); }
  };
}

// What each engine is for and what it needs, in the words of someone choosing one.
const ENGINE_GUIDE = {
  x86sim: {best: true, text: "iPhone and iPad simulators on this x86-64 machine. You bring your own Xcode archive (.xip); everything else downloads itself.",
    next: ["Check host shows what this machine still needs.", "After the restart, finish Setup under Platforms › iOS (Xcode and an iOS version)."]},
  cuttlefish: {best: true, text: "Android virtual devices from Google’s AOSP images. The image (about 3 GB) downloads itself. Needs KVM.",
    next: ["Check host shows what this machine still needs (KVM, Cuttlefish).", "After the restart, fetch the Android image under Platforms › Android."]},
  emulator: {text: "Google’s Android Emulator, as in Android Studio, with Google Play images. You install the Android SDK and accept its licence yourself.",
    next: ["Install the SDK packages and accept the licence with the commands Check host shows.", "Enter where the SDK is and which system image to use."]},
  xnulinux: {experimental: true, text: "Real macOS and Xcode on a separate arm64 Linux machine (Apple Silicon or an ARM server), reached over SSH.",
    next: ["That machine must already run xnulinux with a macOS disk made on a Mac.", "Enter its SSH details; Graftdeck never stores a password."]},
};

// xnulinux runs on arm64 Linux itself; anywhere else it is reached over SSH on a machine of its own
const xnulinuxHere = data => !data.host_arch || (data.host_os || "linux") === "linux" && data.host_arch === "arm64";
const hostName = data => `${{linux: "Linux", darwin: "macOS", windows: "Windows"}[data.host_os] || data.host_os || "Linux"} on ${data.host_arch === "amd64" ? "x86-64" : data.host_arch}`;

function engineChoice(data, kind) {
  const using = data.kinds.find(k => k.enabled && k.backend === kind.backend && k.id !== kind.id);
  if (kind.enabled) return {state: "In use", tone: "ok"};
  if (kind.blocked && using) return {state: "Replaces " + using.label, tone: "warn", replaces: using};
  if (kind.id === "xnulinux" && !xnulinuxHere(data)) return {state: "Needs another machine", tone: "warn"};
  return {state: ENGINE_GUIDE[kind.id]?.best ? "Recommended" : ENGINE_GUIDE[kind.id]?.experimental ? "Experimental" : "Available", tone: ""};
}

// engineAbout says, for the chosen engine, what happens and what has to be true first.
function engineAbout(data, kind) {
  const choice = engineChoice(data, kind), guide = ENGINE_GUIDE[kind.id] || {next: []};
  const steps = [...guide.next], pool = choice.replaces && data.pools?.find(p => p.backend === kind.backend);
  let warn = "";
  if (kind.id === "xnulinux" && !xnulinuxHere(data)) {
    warn = `This machine runs ${esc(hostName(data))}, so xnulinux cannot run here. Add it only if you have a separate arm64 Linux machine (or a Linux VM on an Apple Silicon Mac) that already runs xnulinux.`;
  }
  if (choice.replaces) {
    const open = data.open_devices?.[kind.backend] || 0;
    warn = `This installation runs one Android engine. Switching replaces ${esc(choice.replaces.label)}: its devices go away and every new Android device uses ${esc(kind.label)}.`;
    steps.unshift(...[
      pool?.size ? `Turn off ready devices for ${choice.replaces.label} (Pool size 0) and restart Graftdeck.` : "",
      open ? `Close the ${open} open Android device${open === 1 ? "" : "s"}.` : ""].filter(Boolean));
  }
  steps.push("Save, then restart Graftdeck to start the engine.");
  if (choice.replaces) steps.push("Set ready devices again after the switch, under Engines › Android › Pool size.");
  return `${warn ? `<div class="banner warn">${ic("warn")}<span>${warn}</span></div>` : ""}
    <ol class="small muted" style="margin:0 0 14px;padding-left:20px;display:grid;gap:4px">${steps.map(s => `<li>${esc(s)}</li>`).join("")}</ol>
    ${pool?.size ? `<button type="button" class="btn sm" id="engPoolOff" style="margin-bottom:14px">Turn off ${esc(choice.replaces.label)} ready devices</button>` : ""}`;
}

// changedSettings is the request body for an engine kind: only the fields that differ from what is saved.
function changedSettings(data, f, kind) {
  const body = {kind};
  for (const [name] of SETUP_FIELDS[kind] || []) {
    const value = fval(f, name);
    if (value !== (data[kind]?.[name] || "")) body[name] = value;
  }
  return body;
}

// editEngineDialog changes the settings of an engine in use; they apply after a restart, once nothing of it runs.
function editEngineDialog(data, backend) {
  const kind = data.kinds.find(k => k.enabled && k.backend === backend);
  if (!kind || !SETUP_FIELDS[kind.id]) return toast("This engine has no settings to change here", "bad");
  let check;
  const d = formDialog({title: kind.label + " settings", ok: "Save settings", size: "lg",
    body: `<p class="muted small" style="margin-top:0">Saved settings apply after Graftdeck restarts. Close this engine’s devices and turn off its ready devices (Pool size 0) first.</p>
      <div id="engFields">${engineSetupFields(data, kind.id)}</div>
      <div class="shead"><h2>Host checks</h2><span class="sp"></span><button type="button" class="btn sm" id="engCheck">Check host</button></div><div id="engChecks" aria-live="polite"></div>`,
    submit: async (f, d) => { savedEngineSettings(d, await api(ENGINE_SETTINGS, {method: "POST", body: changedSettings(data, f, kind.id)})); return false; }});
  const f = $("form", d.el), out = $("#engChecks", f), button = $("#engCheck", f);
  const reset = () => { check?.abort(); out.textContent = ""; button.disabled = false; };
  button.onclick = async () => {
    reset();
    const controller = check = new AbortController();
    button.disabled = true;
    out.textContent = "Checking host…";
    try {
      const r = await api(ENGINE_SETTINGS + "/check", {method: "POST", body: changedSettings(data, f, kind.id), signal: controller.signal});
      if (!controller.signal.aborted) out.innerHTML = setupChecksHTML(r.checks);
    } catch (e) { if (!controller.signal.aborted) out.textContent = e.message; }
    finally { if (check === controller) button.disabled = false; }
  };
  $("#engFields", f).oninput = reset;
  const close = d.close;
  d.close = () => { check?.abort(); close(); };
  onLeave(() => check?.abort());
}

function addEngineDialog(data) {
  const usable = data.kinds.filter(k => !k.enabled);
  if (!usable.length) return openDialog({title: "Add engine", body: '<p>Every engine is in use. To change one, open it under Engines and choose Settings.</p>',
    footer: '<button type="button" class="btn primary" data-close>Done</button>'});
  let check;
  const request = f => {
    const kind = fval(f, "kind"), body = changedSettings(data, f, kind);
    if (data.kinds.find(k => k.id === kind)?.blocked) body.switch = true;
    return body;
  };
  const card = k => {
    const c = engineChoice(data, k), g = ENGINE_GUIDE[k.id] || {};
    return `<label class="choice"><input type="radio" name="kind" value="${esc(k.id)}" ${k.enabled ? "disabled" : ""}>
      <b>${esc(k.label)} ${tag(c.state, c.tone)}</b><span>${esc(g.text || "")}</span></label>`;
  };
  const d = formDialog({title: "Add engine", ok: "Save engine", size: "lg",
    body: `<p class="muted small" style="margin-top:0">An engine is the software that runs devices. Pick what you want to run; Graftdeck checks this machine before anything is saved.</p>
      <div class="choices col" role="radiogroup" aria-label="Engine" id="engKinds">${data.kinds.map(card).join("")}</div>
      <div id="engAbout"></div><div id="engFields"></div>
      <div class="shead"><h2>Host checks</h2><span class="sp"></span><button type="button" class="btn sm" id="engCheck">Check host</button></div><div id="engChecks" aria-live="polite"></div>`,
    submit: async (f, d) => { savedEngineSettings(d, await api(ENGINE_SETTINGS, {method: "POST", body: request(f)})); return false; }});
  const f = $("form", d.el), fields = $("#engFields", f), out = $("#engChecks", f), button = $("#engCheck", f), about = $("#engAbout", f);
  const reset = () => { check?.abort(); out.textContent = ""; button.disabled = false; };
  const probe = async () => {
    reset();
    const controller = check = new AbortController();
    button.disabled = true;
    out.textContent = "Checking host…";
    try {
      const r = await api(ENGINE_SETTINGS + "/check", {method: "POST", body: request(f), signal: controller.signal});
      if (!controller.signal.aborted) out.innerHTML = setupChecksHTML(r.checks);
    } catch (e) { if (!controller.signal.aborted) out.textContent = e.message; }
    finally { if (check === controller) button.disabled = false; }
  };
  const fill = () => {
    const kind = data.kinds.find(k => k.id === fval(f, "kind")), ok = $("[data-ok]", d.el);
    if (ok) ok.disabled = !kind;
    if (!kind) { // nothing is chosen for the operator when every choice replaces something or needs another machine
      about.innerHTML = '<p class="muted small">Pick an engine above to see what it needs.</p>';
      fields.innerHTML = "";
      return reset();
    }
    about.innerHTML = engineAbout(data, kind);
    if (ok) ok.textContent = kind.blocked ? "Switch to " + kind.label.replace(/^Android · /, "") : "Save engine";
    const off = $("#engPoolOff", about);
    if (off) off.onclick = () => { d.close(); engineSettingsDialog(fresh => poolSizeDialog(fresh, kind.backend)); };
    fields.innerHTML = engineSetupFields(data, kind.id);
    probe();
  };
  const close = d.close;
  d.close = () => { check?.abort(); close(); };
  onLeave(() => check?.abort());
  f.elements.kind.value = usable.find(k => engineChoice(data, k).tone !== "warn")?.id || "";
  $("#engKinds", f).onchange = fill;
  fields.oninput = reset;
  button.onclick = probe;
  fill();
}

function poolMemoryText(data, backend, size) {
  const {ios_mib: ios, android_mib: android, reserve_mib: reserve} = data.pool_memory;
  const total = reserve + data.pools.reduce((n, p) => n + (p.backend === backend ? size : p.size) * (p.backend === "android" ? android : ios), 0);
  const gib = mib => (mib / 1024).toLocaleString(undefined, {maximumFractionDigits: 2}) + " GiB";
  const hint = `Allow ${gib(ios)} per iPhone simulator, ${gib(android)} per Android emulator and ${gib(reserve)} for the host.`;
  if (!data.host_memory_mib) return hint;
  return `${hint} If all pools share this host, the estimate is ${gib(total)} of ${gib(data.host_memory_mib)} RAM.${total > data.host_memory_mib ? " Reduce pool sizes if they share this host." : ""}`;
}

function poolSizeDialog(data, backend) {
  const pool = data.pools?.find(p => p.backend === backend);
  if (!pool) { toast("This engine has no configurable pool", "bad"); return; }
  const d = formDialog({title: "Pool size · " + pool.label, body:
    field("Devices to keep ready", `<input class="input" name="size" type="number" min="0" ${pool.max ? `max="${esc(pool.max)}"` : ""} value="${esc(pool.size)}" required>`, "Set zero to turn the pool off.") +
    `<p id="engMemory" class="muted small">${esc(poolMemoryText(data, backend, pool.size))}</p>`,
    submit: async (f, d) => {
      const r = await api(ENGINE_SETTINGS + "/pools", {method: "PUT", body: {backend, size: Number(fval(f, "size"))}});
      savedEngineSettings(d, r);
      return false;
    }});
  const f = $("form", d.el);
  f.elements.size.oninput = () => { $("#engMemory", f).textContent = poolMemoryText(data, backend, Number(fval(f, "size"))); };
}

function deviceDefaultsDialog(data) {
  const ios = data.kinds.filter(k => k.enabled && k.platform === "ios"), android = data.kinds.some(k => k.enabled && k.platform === "android");
  const defaults = data.defaults;
  const option = (value, label, current) => `<option value="${esc(value)}" ${value === current ? "selected" : ""}>${esc(label)}</option>`;
  const select = (name, values) => `<select class="input" name="${name}">${values.map(([value, label]) => option(value, label, defaults[name])).join("")}</select>`;
  formDialog({title: "New device defaults", body:
    field("Platform", select("platform", [["", "Follow default engine"], ...(ios.length ? [["ios", "iOS"]] : []), ...(android ? [["android", "Android"]] : [])])) +
    (ios.length ? field("iOS engine", select("ios_engine", [["", "Auto"], ...ios.map(k => [k.id, k.label])])) +
      field("iOS model", `<input class="input" name="ios_model" value="${esc(defaults.ios_model)}" required>`) : "") +
    (android ? field("Android model", select("android_model", Object.keys(data.android_models).map(m => [m, m]))) : ""),
    submit: async (f, d) => {
      const body = Object.fromEntries(Object.keys(defaults).filter(k => f.elements[k] && fval(f, k) !== defaults[k]).map(k => [k, fval(f, k)]));
      if (!Object.keys(body).length) throw new Error("Change at least one default.");
      const r = await api(ENGINE_SETTINGS + "/defaults", {method: "PUT", body});
      savedEngineSettings(d, r);
      return false;
    }});
}

async function engineOne(name, tab0) {
  const bs = await api("/api/backends"), b = bs.find(x => x.name === name);
  if (!b) { $("#page").innerHTML = `<div class="page">${phead("Engines", {back: ["#/engines", "Engines"]})}${empty("No engine called " + name)}</div>`; return; }
  const TABS = [["", "Overview"], ["devices", "Devices"], ...(ENGINE_TABS[name] || []).filter(t => !t[2] || t[2](b)).map(t => [t[0], t[1]])];
  const tab = TABS.some(t => t[0] === tab0) ? tab0 : "";
  const actions = (["android", "xnulinux"].includes(name) && can("instance") ? `<button class="btn" id="enEdit">${ic("gear")}<span class="lbl">Settings</span></button>` : "") +
    (["x86sim", "android"].includes(name) && can("instance") ? `<button class="btn" id="enPool">Pool size</button>` : "") +
    (can("instance") ? `<button class="btn" id="enRemove">${ic("trash")}<span class="lbl">Remove</span></button>` : "") +
    (b.device_ui ? `<button class="btn" id="enCon">${ic("ext")}<span class="lbl">Its own console</span></button>` : "");
  $("#page").innerHTML = `<div class="page">${phead(b.label || name, {back: ["#/engines", "Engines"], sub: engChip(b), actions})}
    ${tabsHTML("#/engines/" + encodeURIComponent(name), TABS, tab || "")}<div id="enImageJobs"></div><div id="enBody">${skel(3)}</div></div>`;
  if ($("#enEdit")) $("#enEdit").onclick = () => engineSettingsDialog(data => editEngineDialog(data, name));
  if ($("#enPool")) $("#enPool").onclick = () => engineSettingsDialog(data => poolSizeDialog(data, name));
  if ($("#enCon")) $("#enCon").onclick = () => engineConsole(name);
  if ($("#enRemove")) $("#enRemove").onclick = () => removeEngine(name, b.label || name);
  const el = $("#enBody");
  if (tab === "devices") return engDevices(name, b, el);
  const extra = (ENGINE_TABS[name] || []).find(t => t[0] === tab);
  if (extra) return extra[3](name, b, el);
  return engOverview(name, b, el);
}
// tabs only one engine has: [route, label, shown when, render]
const ENGINE_TABS = {xnulinux: [["macos", "macOS", b => b.caps?.hosted, engMac], ["log", "Log", b => b.caps?.hosted, engLog]]};

function engOverview(name, b, el) {
  if (name === "android") jobStrip($("#enImageJobs"), ["image.fetch"], () => { delete el.dataset.key; });
  const base = `/api/engines/${encodeURIComponent(name)}`;
  const act = async (a, msg) => { try { await api(`${base}/pretranslation/${encodeURIComponent(a)}`, {method: "POST"}); toast(msg); delete el.dataset.key; } catch (e) { toast(e.message, "bad"); } };
  const small = h => h.replace('class="empty"', 'class="empty small"');
  every(2 * R(), async () => {
    const [o, x] = await Promise.all([api(base + "/overview"), api(`/api/backends/${encodeURIComponent(name)}/extras`).catch(() => ({}))]);
    const h = o.health || {}, t = o.toolchain || {}, host = o.host || {}, cap = (o.capacity || {}).value, p = o.pretranslation || {}, links = (x.value || {}).links;
    const pool = poolLine(name, o);
    const key = JSON.stringify([h.error, h.ok, h.checking, t.error, t.checking, t.checks, t.xcode, t.version, t.runtimes, host, cap, p, links, o.setup_url, o.image_build, pool]);
    if (el.dataset.key === key || $(".overlay")) return; el.dataset.key = key;
    const problems = t.problems || [], used = host.memory_mb ? host.memory_mb - host.free_mb : 0;
    const checkLabel = t.error ? "check failed" : t.checking && !t.checks ? "checking" : problems.length ? problems.length + " to review" : t.checks?.length ? "complete" : "no results";
    const setup = o.setup_url && (!h.ok || !installedIOS(t).length) ? `<div class="banner">${ic("info")}<span>For first-run Setup, open x86sim’s own page at <code>${esc(o.setup_url)}</code> in a browser on the engine’s machine, or use <code>${esc(o.setup_forward)}</code> and open that address locally.
      On the engine’s machine you can also run <code>x86sim aot setup check</code> and <code>x86sim aot setup install-darling</code>. Install Darling from Setup and sign in to your Apple Account in Settings using x86sim’s own browser page on the engine’s machine.</span></div>` : "";
    const pre = !p.supported ? "" : (() => {
      const run = p.state === "running", parts = p.chunks_total ? `${p.chunks_done} of ${p.chunks_total} parts` : "", left = p.stale + p.missing;
      const can = a => (p.actions || []).includes(a);
      const waiting = p.state === "idle" && !p.device && !can("start") && p.message;
      const line = p.stalled ? `Stuck: no progress for ${dur(p.stalled_for_ms || 0)}. Installs wait for it; stop it and start again.` : run ? `Updating · ${parts}${p.eta_ms ? " · about " + dur(p.eta_ms) + " left" : ""}` :
        p.state === "paused" ? "Paused" : waiting || (left ? `${left} of ${p.total} parts need an update` : "Up to date");
      return `<div class="shead"><h2>Pre-translation</h2><span class="sp"></span>${tag(p.stalled ? "stuck" : run ? "updating" : waiting ? "waiting" : left ? "behind" : "up to date", p.stalled ? "bad" : run || waiting ? "info" : left ? "warn" : "ok")}</div>
        <div class="list"><div class="row" style="--cols:minmax(0,1fr) auto"><div class="main"><div class="t" style="width:100%"><b>${esc(line)}</b>
          <span class="s" style="white-space:normal">Apps start faster once the system's code is translated ahead of time.${p.auto ? " It updates by itself when something changes." : ""}${p.error ? " " + esc(p.error) : ""}</span>
          ${run && p.chunks_total ? `<div class="progress" style="margin-top:8px"><i style="width:${(100 * p.chunks_done / p.chunks_total).toFixed(0)}%"></i></div>` : ""}</div></div>
          <div class="act">${can("stop") ? `<button class="btn sm danger" data-pre="stop">Stop</button>` : ""}${can("start") && left ? `<button class="btn sm" data-pre="start">Update now</button>` : ""}</div></div></div>`; })();
    el.innerHTML = `${h.error ? `<div class="banner bad">${ic("warn")}<span>${esc(h.error)}</span></div>` : ""}
      <div class="card"><div class="cbody" style="display:grid;gap:18px 32px;grid-template-columns:repeat(auto-fit,minmax(260px,1fr))">
        <dl class="kv" style="grid-template-columns:110px minmax(0,1fr)">${t.version ? `<dt>Version</dt><dd>${esc(t.version)}</dd>` : ""}${host.os ? `<dt>Runs on</dt><dd>${esc(host.os)}${host.cpus ? " · " + host.cpus + " CPUs" : ""}</dd>` : ""}
          ${t.xcode ? `<dt>Xcode</dt><dd>${esc(t.xcode)} · <a href="#/versions/${esc(encodeURIComponent(name))}">change</a></dd>` : ""}
          ${(t.runtimes || []).length ? `<dt>${name === "android" ? "Android image" : "Simulator versions"}</dt><dd>${esc(t.runtimes.map(r => name === "android" ? r.build || r.name : r.name).join(", "))}</dd>` : ""}
          ${pool ? `<dt>Ready devices</dt><dd>${pool}</dd>` : ""}</dl>
        <div style="display:flex;flex-direction:column;gap:10px">${host.memory_mb ? meterHTML("Memory", 100 * used / host.memory_mb, mb(host.free_mb) + " free") : ""}
          ${cap && cap.cpus ? meterHTML("Load", 100 * cap.load / cap.cpus, cap.load.toFixed(1) + " of " + cap.cpus) : ""}
          ${cap ? `<div class="small muted">${cap.running} running${cap.starting ? ", " + cap.starting + " starting" : ""}${cap.waiting ? ", " + cap.waiting + " waiting" : ""} · ${cap.can_start ? "room for " + cap.room_for + " more" : "no room for another one now"}</div>` : ""}</div></div></div>
      ${o.image_build ? `<div class="shead"><h2>Android image</h2><span class="sp"></span><button class="btn sm" id="enFetchImage">Fetch or update</button></div>
        <div class="list"><div class="row"><span class="mono small">${esc(o.image_build)}</span></div></div>` : ""}
      ${pre}
      <div class="shead"><h2>Set-up</h2><span class="sp"></span>${tag(checkLabel, checkLabel === "complete" ? "ok" : "")}</div>
      ${setup}
      ${problems.length ? `<div class="list">${problems.map(c => `<div class="row" style="--cols:24px minmax(0,1fr);min-height:44px;align-items:start;padding:10px 16px"><span class="faint">${ic("info")}</span>
          <div style="min-width:0"><b style="font-weight:550">${esc(c.name)}</b> · ${esc(c.name === "iOS SDK" ? "from your Xcode: every simulator needs its parts, source builds its SDK" : c.status)}${c.detail ? `<div class="muted small" style="overflow-wrap:anywhere">${esc(c.detail)}</div>` : ""}${c.fix ? `<div class="small mono" style="margin-top:3px;overflow-wrap:anywhere">${esc(c.fix)}</div>` : ""}</div></div>`).join("")}</div>`
        : `<div class="list">${small(empty(t.error ? "Could not check" : checkLabel === "checking" ? "Checking…" : t.checks?.length ? "Toolchain checks passed" : "No toolchain checks reported", esc(t.error || "")))}</div>`}
      ${links ? `<details style="margin-top:22px"><summary class="muted small" style="cursor:pointer">Links into this engine (${links.length})</summary><div class="list" style="margin-top:8px">${links.length ? links.map(l => `<div class="row" style="--cols:minmax(0,1fr) 110px auto"><div class="main"><div class="t"><b>${esc(l.label || "Link")}</b><span class="s">${esc(l.phone ? "One device" : "Every device")} · ${esc(l.role === "view" ? "watch" : "use")}</span></div></div>
          <div class="c">${l.expires ? esc(until(l.expires * 1000)) : "no end"}</div><div class="act"><button class="btn sm" data-lk="${esc(l.id)}">Revoke</button></div></div>`).join("") : small(empty("None"))}</div></details>` : ""}`;
    if ($("#enFetchImage", el)) $("#enFetchImage", el).onclick = async e => {
      e.currentTarget.disabled = true;
      try {
        await fetchAndroidImage(name);
      } catch (err) { toast(err.message, "bad"); }
      finally { delete el.dataset.key; }
    };
    $$("[data-pre]", el).forEach(btn => btn.onclick = async () => { if (btn.dataset.pre === "stop" && !await ask("Stop the pre-translation?", "It can be started again at any time.", "Stop")) return; act(btn.dataset.pre, btn.dataset.pre === "stop" ? "Stopping…" : "Updating…"); });
    $$("[data-lk]", el).forEach(k => k.onclick = async () => { try { await api(`/api/backends/${encodeURIComponent(name)}/links/${encodeURIComponent(k.dataset.lk)}/revoke`, {method: "POST"}); delete el.dataset.key; toast("Revoked"); } catch (e) { toast(e.message, "bad"); } });
  });
}

function engDevices(name, b, el) {
  const cols = "minmax(0,2fr) 110px 90px 100px minmax(0,1fr) auto";
  every(R(), async () => {
    const mine = ((await api("/api/devices")).find(x => x.backend === name)) || {}, l = mine.devices || [];
    if ($(".menu")) return; // a menu is open on a row: do not redraw under it
    el.innerHTML = mine.error ? `<div class="banner bad">${ic("warn")}<span>${esc(mine.error)}</span></div>` : l.length ? `<div class="list"><div class="row head" style="--cols:${cols}"><div>Device</div><div>State</div><div>CPU</div><div>Memory</div><div>Used by</div><div></div></div>${l.map(x => { const dv = x.device, s = x.session;
      return `<div class="row" style="--cols:${cols}"><div class="main"><span class="avatar" style="border-radius:8px;background:var(--raised);color:var(--text-2)">${ic("phone")}</span><div class="t"><b>${esc(dv.model || dv.id)}</b><span class="s">${esc(dv.os || "")}${dv.uptime_ms && dv.running ? " · up " + dur(dv.uptime_ms) : ""}<span class="only-s"> · ${dv.running ? "on" : "off"}</span></span></div></div>
        <div class="c">${chip(dv.running ? "Booted" : "off")}</div><div class="c">${dv.running ? dv.cpu_pct.toFixed(0) + "%" : ""}</div><div class="c">${dv.running ? mb(dv.memory_mb) : ""}</div>
        <div class="c">${s ? `<a href="#/devices/${esc(encodeURIComponent(s.id))}">${esc(s.actor?.name || "A session")}</a>` : "Nobody"}</div>
        <div class="act">${mine.caps?.device_control ? `<button class="btn sm ${dv.running ? "danger" : ""}" data-dv="${dv.running ? "stop" : "start"}" data-id="${esc(dv.id)}" data-used="${s ? "1" : ""}">${dv.running ? "Stop" : "Start"}</button>` : ""}</div></div>`; }).join("")}</div>`
      : `<div class="list">${empty("No device", "Devices appear when someone opens a device.")}</div>`;
    $$("[data-dv]", el).forEach(btn => btn.onclick = async () => {
      if (btn.dataset.dv === "stop" && !await ask("Stop this device?", btn.dataset.used ? "A session is using it and will show as lost." : "Nobody is using it.", "Stop")) return;
      try { await api(`/api/devices/${encodeURIComponent(name)}/${encodeURIComponent(btn.dataset.id)}/${encodeURIComponent(btn.dataset.dv)}`, {method: "POST"}); toast(btn.dataset.dv === "stop" ? "Stopping…" : "Starting…"); } catch (e) { toast(e.message, "bad"); } });
  });
}

// the macOS that xnulinux hosts: its screen and its state
function canStopHosted(name, b, hosted) {
  if (!can("instance")) return false;
  if (hosted?.stop != null) return !!hosted.stop;
  const mode = hosted?.host_mode || b?.host_mode || "";
  if (mode) return mode === "vmapple";
  return name === "xnulinux";
}

async function engMac(name, b, el) {
  const base = `/api/backends/${encodeURIComponent(name)}`;
  let hosted = {}; try { hosted = await api(base + "/hosted"); } catch (e) {}
  const showStop = canStopHosted(name, b, hosted);
  el.innerHTML = `<div class="grid" style="grid-template-columns:minmax(0,1fr) minmax(260px,320px)" id="macGrid"><div id="macWrap">
      <div class="mactools" id="macTools">${hosted.input ? `<button class="btn sm" id="macType">${ic("terminal")}Type text</button><button class="btn sm" data-menu="mackeys" aria-haspopup="menu">Send keys${ic("down")}</button>` : ""}<span class="sp"></span>${showStop ? `<button class="btn sm danger" type="button" id="macStop">${ic("stop")}Stop macOS</button>` : ""}<button class="btn sm" id="macMax">${ic("expand")}<span>Full screen</span></button></div>
      <div class="banner bad" id="macErr" role="alert" hidden></div>
      <div class="hostscreen" id="macScreen" tabindex="0" aria-label="The macOS screen"><img id="macImg" alt="" draggable="false"></div><p class="faint small only-win" id="macHint" style="margin-top:8px"></p></div>
    <div class="card"><div class="cbody"><dl class="kv" id="macSt" style="grid-template-columns:110px minmax(0,1fr)"><dt>State</dt><dd><span class="spin"></span></dd></dl></div></div></div>`;
  const wrap = $("#macWrap");
  $("#macMax").onclick = () => maximize(wrap, !wrap.classList.contains("max"));
  wrap.addEventListener("maxchange", e => { $("#macMax").innerHTML = e.detail ? `${ic("shrink")}<span>Exit full screen</span>` : `${ic("expand")}<span>Full screen</span>`; if (e.detail) $("#macScreen").focus(); });
  if (innerWidth <= 860) $("#macGrid").style.gridTemplateColumns = "minmax(0,1fr)";
  const stopBtn = $("#macStop"), errEl = $("#macErr");
  if (stopBtn) stopBtn.onclick = async () => {
    if (stopBtn.disabled) return;
    if (!await ask("Stop macOS?", "Shuts down the hosted macOS cleanly. Close any open sessions first; the next session starts macOS again.", "Stop macOS")) return;
    stopBtn.disabled = true;
    if (errEl) { errEl.hidden = true; errEl.innerHTML = ""; }
    try {
      await api(base + "/hosted/stop", {method: "POST"});
      toast("macOS stopped");
    } catch (e) {
      const msg = e.message || String(e);
      if (errEl) { errEl.innerHTML = `${ic("warn")}<span>${esc(msg)}</span>`; errEl.hidden = false; }
      toast(msg, "bad");
    } finally {
      stopBtn.disabled = false;
    }
  };
  const img = $("#macImg"), box = $("#macScreen");
  // the picture: about once a second (the hosted system renews it that often), quicker for a moment after input
  let alive = true, fastUntil = 0, timer = 0; onLeave(() => { alive = false; clearTimeout(timer); });
  const next = () => { if (alive) timer = setTimeout(tick, Date.now() < fastUntil ? 300 : 1000); };
  const tick = () => { if (!alive) return; if (document.visibilityState !== "visible") return next(); img.src = base + (hosted.frame ? "/hosted/frame" : "/screen") + "?ts=" + Date.now(); };
  img.onload = img.onerror = next; tick();
  const fact = (k, v) => v ? `<dt>${k}</dt><dd>${esc(v)}</dd>` : "";
  every(4000, async () => { const h = ((await api(base + "/extras")).value || {}).hosted; if (!h) return; // still being read
    $("#macSt").innerHTML = `<dt>State</dt><dd>${chip(h.guest_reachable ? "running" : "off", h.guest_reachable ? "running" : h.module_loaded ? "not answering" : "off")}</dd>${fact("macOS", h.guest_os)}${fact("Up for", (/up\s+([^,]+)/.exec(h.guest_uptime || "") || [])[1] || h.guest_uptime)}
      ${fact("Runs on", h.linux_host)}${fact("Memory", h.linux_mem_total_mb ? mb(h.linux_mem_available_mb) + " free of " + mb(h.linux_mem_total_mb) : "")}${fact("Screen", h.screen)}`; });
  if (!hosted.input) { $("#macHint").textContent = "Watch only: this engine takes no mouse or keyboard from here."; return; }
  $("#macHint").textContent = "Click the screen to use the mouse and the keyboard in macOS. The picture follows about a second behind.";
  // events go out in order, one request at a time; moves that pile up collapse into the latest
  let queue = [], sending = false, warned = 0;
  const flush = async () => {
    if (sending || !queue.length) return; sending = true; const batch = queue; queue = [];
    try { await api(base + "/hosted/input", {method: "POST", body: {events: batch}}); fastUntil = Date.now() + 2500; }
    catch (e) { if (Date.now() - warned > 5000) { warned = Date.now(); toast(e.message, "bad"); } }
    sending = false; if (queue.length) flush();
  };
  const push = ev => { const last = queue[queue.length - 1]; if (ev.type === "move" && last && last.type === "move") queue[queue.length - 1] = ev; else queue.push(ev); flush(); };
  const at = e => { const r = img.getBoundingClientRect(); return {x: Math.max(0, Math.min(img.naturalWidth - 1, Math.round((e.clientX - r.left) * img.naturalWidth / r.width))),
    y: Math.max(0, Math.min(img.naturalHeight - 1, Math.round((e.clientY - r.top) * img.naturalHeight / r.height)))}; };
  const BTN = ["left", "middle", "right"]; let held = null, lastMove = 0, lastWheel = 0; const keys = new Set();
  box.style.cursor = "default"; box.style.touchAction = "none";
  box.addEventListener("pointerdown", e => { if (!img.naturalWidth) return; e.preventDefault(); box.focus(); try { box.setPointerCapture(e.pointerId); } catch (x) {} held = BTN[e.button] || "left"; push({type: "down", ...at(e), button: held}); });
  box.addEventListener("pointermove", e => { if (!held || Date.now() - lastMove < 80) return; lastMove = Date.now(); push({type: "move", ...at(e)}); });
  const lift = e => { if (!held) return; push({type: "up", ...(e.clientX != null ? at(e) : {}), button: held}); held = null; };
  box.addEventListener("pointerup", lift); box.addEventListener("pointercancel", lift);
  box.addEventListener("contextmenu", e => e.preventDefault());
  box.addEventListener("wheel", e => { e.preventDefault(); if (Date.now() - lastWheel < 60 || !e.deltaY) return; lastWheel = Date.now(); push({type: "scroll", ...at(e), dy: Math.sign(e.deltaY)}); }, {passive: false});
  box.addEventListener("keydown", e => { e.preventDefault(); if (e.repeat || !e.code) return; keys.add(e.code); push({type: "key", keys: [e.code], press: "down"}); });
  box.addEventListener("keyup", e => { e.preventDefault(); if (!keys.delete(e.code)) return; push({type: "key", keys: [e.code], press: "up"}); });
  // leaving the screen lets go of what is held, so no key stays down in macOS
  box.addEventListener("blur", () => { keys.forEach(k => push({type: "key", keys: [k], press: "up"})); keys.clear(); if (held) { push({type: "up", button: held}); held = null; } });
  $("#macType").onclick = () => formDialog({title: "Type text in macOS", ok: "Type", body: field("Text", `<textarea class="input" name="text" required style="min-height:90px;font-family:var(--font);font-size:14px"></textarea>`, "Typed where the cursor is, on a US keyboard layout."),
    submit: async f => { await api(base + "/hosted/input", {method: "POST", body: {events: [{type: "text", text: f.elements.text.value}]}}); fastUntil = Date.now() + 2500; }});
  const combo = (label, k) => ({label, run: () => push({type: "key", keys: k})});
  MENUS.mackeys = () => [combo("Spotlight (⌘ Space)", ["cmd", "space"]), combo("Switch app (⌘ Tab)", ["cmd", "tab"]), combo("Close window (⌘ W)", ["cmd", "w"]), combo("Quit app (⌘ Q)", ["cmd", "q"]), "-",
    combo("Copy (⌘ C)", ["cmd", "c"]), combo("Paste (⌘ V)", ["cmd", "v"]), combo("Select all (⌘ A)", ["cmd", "a"]), "-", combo("Escape", ["escape"]), combo("Return", ["return"])];
}
function engLog(name, b, el) {
  el.innerHTML = `<div style="display:flex;margin-bottom:10px"><span class="sp"></span><button class="btn sm" id="lgR">${ic("refresh")}Read again</button></div><pre class="log" id="lgK" style="max-height:70vh"></pre>`;
  const load = async () => { try { const r = await api(`/api/backends/${encodeURIComponent(name)}/log?lines=400`); const p = $("#lgK"); p.textContent = r.log || "Empty."; p.scrollTop = p.scrollHeight; } catch (e) { $("#lgK").textContent = e.message; } };
  $("#lgR").onclick = load; return load();
}
// engineConsole shows the engine's own panel over the whole window, through Graftdeck's relay. Esc or Back returns.
async function engineConsole(name) {
  const ov = document.createElement("div"); ov.className = "overlay"; ov.style.cssText = "padding:0;place-items:stretch;background:var(--bg)";
  ov.innerHTML = `<div style="display:flex;flex-direction:column;width:100%;height:100%"><div class="simhead"><button class="btn" id="conBack">${ic("back")}Back</button><div class="t"><b>${esc(name)}</b><span>Its own console: devices, inspector and network tools</span></div></div><div class="stage" id="conBody" style="flex:1"><div class="center" style="text-align:center"><span class="spin"></span></div></div></div>`;
  document.body.appendChild(ov);
  const close = () => { ov.remove(); removeEventListener("keydown", key); }, key = e => { if (e.key === "Escape") close(); };
  addEventListener("keydown", key); $("#conBack", ov).onclick = close; onLeave(close);
  try { const r = await api(`/api/backends/${encodeURIComponent(name)}/ui`, {method: "POST"}); $("#conBody", ov).innerHTML = `<iframe title="${esc(name)} console" src="${esc(r.url)}" allow="clipboard-read; clipboard-write; fullscreen" referrerpolicy="no-referrer"></iframe>`; }
  catch (e) { $("#conBody", ov).innerHTML = `<div class="center"><p class="bad-text">${esc(e.message)}</p></div>`; }
}

page("engines", {title: "Engines", perm: "instance", render(parts) { return parts[0] ? engineOne(parts[0], parts[1]) : engineList(); }});
