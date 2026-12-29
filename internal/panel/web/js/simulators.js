"use strict";
// Devices: what is running and its history, the "New device" dialog, and one device's screen (the device
// on the left, activity, logs, apps, files and info on the right).

// appName is what a simulator runs: the uploaded file's or repository's name, else the project folder's
const appName = s => { if (s.stats?.source) return s.stats.source.replace(/\.(app\.zip|zip|ipa|apk|tar\.gz|tgz|tar|git)$/i, ""); const n = s.project ? s.project.split("/").pop() : "";
  return n === "src" ? s.stats?.prebuilt_bundle || s.stats?.app || "Uploaded app" : n; }; // "src" is where an upload unpacks
const simTitle = s => appName(s) || (s.backend === "android" ? "Empty emulator" : "Empty simulator");
const actorName = s => (s.mine ? "You" : s.actor?.name || "") + (s.actor?.kind === "agent" ? " (agent)" : "");
const live = s => ["ready", "preparing", "closing", "release_pending", "lost"].includes(s.state);

// uploadFile sends a file in chunks; a chunk that fails is retried from where the server says it stopped
async function uploadFile(f, tick) {
  const st = await api("/api/uploads", {method: "POST", body: {name: f.name, size: f.size}});
  const chunk = Math.min(st.chunk || (8 << 20), 16 << 20); let off = 0, tries = 0;
  for (;;) {
    const end = Math.min(f.size, off + chunk);
    try {
      const r = await fetch(st.url, {method: "PUT", headers: {"Upload-Offset": String(off), "Content-Type": "application/octet-stream"}, body: f.slice(off, end)});
      if (!r.ok && r.status !== 409) throw new Error((await r.json().catch(() => ({}))).error || r.statusText);
      const nxt = r.headers.get("Upload-Offset"); off = nxt != null ? +nxt : end;
      tick?.(off / f.size);
      if (off === f.size) {
        const result = r.ok ? await r.json() : await api(st.url);
        if (result.done) return result.id;
        throw new Error("The upload is still being completed.");
      }
      tries = 0;
    } catch (e) {
      if (++tries > 5) throw e;
      await new Promise(r => setTimeout(r, 1000 * tries));
      const state = await api(st.url).catch(() => null);
      if (state) {
        off = state.received;
        if (state.done) { tick?.(1); return state.id; }
      }
    }
  }
}
// thumb gives a small picture of a running simulator's screen for its card, renewed every few seconds
const THUMBS = new Map();
async function thumb(id) {
  const t = THUMBS.get(id); if (t && Date.now() - t.at < 15000) return t.url;
  THUMBS.set(id, {url: t?.url || "", at: Date.now()});
  try { const r = await fetch(`/api/sessions/${encodeURIComponent(id)}/thumb`); if (!r.ok || !(r.headers.get("content-type") || "").startsWith("image/")) return t?.url || "";
    const url = URL.createObjectURL(await r.blob()); if (t?.url) URL.revokeObjectURL(t.url); THUMBS.set(id, {url, at: Date.now()}); return url; } catch (e) { return t?.url || ""; }
}
const DEVICE_BUILD ="Built for a real iPhone. It may not start in a simulator: build it for the simulator, or add the project instead.";

// Where another version comes from: an admin goes to the page that adds it, anyone else reads how (and asks an admin
// or their agent); both get the guide, whose "Ask your agent" prompts do it for them.
function versionHelp(engine, admin) {
  if (engine.name === "android") {
    return `${admin ? '<a href="#/engines/android">Switch the Android engine</a> · ' : ""}<a href="#/docs/android">Google's Emulator, Cuttlefish and other Android versions</a>`;
  }
  if (engine.name !== "x86sim") return "";
  return `${admin ? `<a href="#/versions/${esc(encodeURIComponent(engine.name))}">Add an iOS version</a> · ` : ""}<a href="#/docs/ios-versions">Which iOS versions work${admin ? "" : " and how an admin adds one"}</a>`;
}

function runtimeField(engine, admin) {
  if (engine.name === "android") {
    if (engine.android_emulator && engine.runtimes?.length) {
      const hint = (admin ? '<a href="#/versions/android">Add an Android version</a> · ' : "") + versionHelp(engine, admin);
      return field("Android version", `<select class="input" name="runtime">${engine.runtimes.map(r =>
        `<option value="${esc(r.build)}">${esc(r.label)}</option>`).join("")}</select>`, hint);
    }
    const label = engine.runtime_note || (engine.runtime_checking ? "Checking…" : "Android image required");
    const hint = engine.runtime_missing && admin ? '<a href="#/versions/android">Open Platforms › Android</a>' :
      engine.runtime_error ? esc(engine.runtime_error) : (engine.android_emulator ? "" : "Every Android device runs this one image. The screen size comes from the model. ") + versionHelp(engine, admin);
    return field("Android version", `<input class="input" value="${esc(label)}" readonly>`, hint);
  }
  if (engine.runtimes?.length) {
    return field("iOS version", `<select class="input" name="runtime"><option value="">Engine default</option>${engine.runtimes.map(r =>
      // x86sim's names carry the build already ("iOS 27.2 (24B8117)")
      `<option value="${esc(r.build)}">${esc(r.name)}${String(r.name).includes(r.build) ? "" : ` (${esc(r.build)})`}</option>`).join("")}</select>`, versionHelp(engine, admin));
  }
  const label = engine.runtime_missing ? "Download an iOS runtime" : engine.runtime_note ||
    (engine.runtime_checking ? "Checking…" : "Could not read installed runtimes");
  const hint = engine.runtime_missing && admin ? `<a href="#/versions/${esc(encodeURIComponent(engine.name))}">${engine.name === "xnulinux" ? "Open Platforms › macOS" : "Open Platforms › iOS"}</a>` :
    engine.runtime_note ? "The engine chooses the version for new simulators." : esc(engine.runtime_error || "");
  return field("iOS version", `<input class="input" value="${esc(label)}" readonly>`, hint);
}

function simulatorPlatform(source, option, file) {
  if (source === "lib") return option?.dataset.plat || (option?.dataset.kind === "app" ? "simulator" : "");
  if (source === "upload" && file) {
    if (/\.apk$/i.test(file.name)) return "android";
    if (/\.(ipa|app(?:\.zip)?)$/i.test(file.name)) return "ios";
  }
  return "";
}

function simulatorAppProblem(engine, platform) {
  if (platform === "android" && engine.name !== "android") return "Choose Android for an APK or Android project.";
  if (platform && platform !== "android" && engine.name === "android") return "Android requires an APK or Gradle project. Choose iOS for this app.";
  if (platform === "device" && !engine.device_builds) return "Built for a real iPhone. Select an engine that can convert device builds, build for the simulator, or upload the project.";
  return "";
}

const devicePlatform = b => b.platform || (b.name === "android" ? "android" : "ios");
const devicePlatformLabel = platform => platform === "android" ? "Android" : "iOS";

function preferredEngine(backends, remembered) {
  return backends.find(b => b.name === remembered) || backends.find(b => b.platform_default) ||
    backends.find(b => b.default) || backends[0];
}

function devicePreferences(value) {
  const user = typeof S !== "undefined" && S.me?.user?.id;
  if (!user) return {};
  const key = "graftdeck-new-device:" + user;
  try {
    if (value) localStorage.setItem(key, JSON.stringify(value));
    else return JSON.parse(localStorage.getItem(key)) || {};
  } catch (e) {}
  return {};
}

function readyDeviceHint(engine, model, runtime) {
  const p = engine.pool;
  if (!p || p.ready <= 0 || p.model !== model || !model) return "";
  if (runtime && p.runtime !== runtime && !engine.runtimes?.some(r => r.build === runtime && r.name === p.runtime)) return "";
  return "A ready device is waiting: it opens in seconds.";
}

function preparingText(preparing) {
  const waiting = preparing?.waiting;
  if (waiting) {
    const label = {"android device": "a free Android device", iphone: "a free iPhone", "organization limit": "a live session slot"}[waiting.for];
    if (label) {
      const position = Number.isSafeInteger(waiting.ahead) && waiting.ahead >= 0 ? `${waiting.ahead} ahead` : waiting.for === "iphone" ? "x86sim queue" : "";
      return `Waiting for ${label}${position ? " · " + position : ""}`;
    }
  }
  const {state, chunks_done: done, chunks_total: total} = preparing || {};
  if (!["running", "paused", "idle"].includes(state)) return "";
  const progress = Number.isSafeInteger(done) && Number.isSafeInteger(total) && done >= 0 && done <= total && total > 0
    ? ` (${done} of ${total} parts)` : "";
  return `iOS is still being prepared on this engine${progress}. Devices are slow until it finishes.`;
}

function showEnginePreparing(el, preparing) {
  const text = preparingText(preparing);
  if (el.textContent !== text) el.textContent = text;
  el.hidden = !text;
}

// newDevice: pick the app (or none), the device and the image; it opens the device's screen at once
async function newDevice(preset = {}) {
  let selected;
  const d = formDialog({title: "New device", ok: "Open", size: "lg", body: `<div class="empty small"><span class="spin"></span></div>`,
    submit: async f => {
      if (!selected) throw new Error("Device options are still loading.");
      const item = selectItem(), {src, file, inputs} = item;
      const body = {...inputs, run: src !== "none" && src !== "saved"};
      if (src === "saved" && !body.state) throw new Error("Pick a saved state.");
      if (src === "lib" && !body.upload) throw new Error("Pick an app.");
      if (src === "server" && !body.project) throw new Error("Pick a project.");
      if (src === "git" && !body.git) throw new Error("Enter the repository's address.");
      await item.pending;
      if (d.closed) return false;
      if (item !== selectItem()) throw new Error("The app changed. Open the device again.");
      if (src === "upload") {
        if (!file) throw new Error("Choose a file.");
        const bar = $(".progress", f); bar.hidden = false;
        body.upload = await (item.upload ||= uploadFile(file, p => { $("i", bar).style.width = (100 * p).toFixed(1) + "%"; })
          .catch(e => { delete item.upload; throw e; }));
        const platform = await inspect({upload: body.upload}, item.controller.signal);
        if (d.closed) return false;
        if (item !== selectItem()) throw new Error("The app changed. Open the device again.");
        if (platform) follow(platform, item);
      }
      if (src !== "saved") {
        const problem = simulatorAppProblem(eng(), item.platform);
        if (problem) throw new Error(problem);
        Object.assign(body, {backend: eng().name, device: fval(f, "device"), runtime: fval(f, "runtime")});
        if (canSkipPool(eng()) && fval(f, "own")) body.pool = false;
      }
      const j = await api("/api/sessions", {method: "POST", body});
      if (src !== "saved") {
        const p = devicePlatform(o.backends.find(b => b.name === body.backend));
        devicePreferences({platform: p, engines: {...preferences.engines, [p]: body.backend}, models: {...preferences.models, [body.backend]: body.device}});
      }
      go("#/devices/" + encodeURIComponent(j.session_id));
    }});
  let o, apps = [], states = [];
  try {
    [o, apps] = await Promise.all([api("/api/options"), api("/api/apps").then(r => (r.apps || []).filter(a => !a.error), () => [])]);
    o.backends ||= [];
    if (o.backends.some(b => b.saved_states)) states = await api("/api/states").then(r => r.states || [], () => []);
    for (let i = 0; !d.closed && i < 6 && o.backends.some(b => b.runtime_checking || b.models_checking && !(b.models || []).length); i++) { await new Promise(r => setTimeout(r, 1500)); o = await api("/api/options"); }
  } catch (e) { if (!d.closed) $("form", d.el).innerHTML = `<p class="bad-text">${esc(e.message)}</p>`; return; }
  if (d.closed) return;
  if (!o.backends.length) { $("form", d.el).innerHTML = empty("No device engine is enabled"); return; }
  const preferences = devicePreferences();
  const platforms = ["ios", "android"].filter(p => o.backends.some(b => devicePlatform(b) === p));
  const initialPlatform = [preset.state && "ios", preferences.platform, o.default_platform, ...platforms].find(p => platforms.includes(p));
  const has = id => (o.sources || []).some(s => s.id === id);
  const srcs = [...(apps.length ? [["lib", "From Apps", "an app you added"]] : []), ["upload", "Upload", ".apk, .ipa, .app or project (.zip)"], ...(has("git") ? [["git", "Git repository", "an https address"]] : []),
    ...(has("server") && (o.projects || []).length ? [["server", "On the server", "a project folder"]] : []), ["none", "No app", "an empty device"],
    ...(states.length ? [["saved", "Start from a saved state", "apps, data and settings"]] : [])];
  const start = states.some(s => s.id === preset.state) ? "saved" : apps.some(a => a.id === preset.app) ? "lib" : "none";
  $("form", d.el).innerHTML = `<div class="field"><span>Platform</span>${choices("platform", platforms.map(p => [p, devicePlatformLabel(p)]), initialPlatform)}</div>
    <div id="nsEngine">${field("Engine", '<select class="input" name="backend"></select>')}</div>
    <div id="nsTarget"><div class="fields2">${field("Device model", `<select class="input" name="device" aria-describedby="nsReady"></select><div class="hint" id="nsReady" aria-live="polite" hidden></div>`)}<div id="nsRuntime"></div></div></div>
    <p class="muted small" id="nsPreparing" role="status" hidden></p>
    <div class="field"><span>App or project</span>${choices("src", srcs, start)}</div>
    ${states.length ? `<div data-src="saved">${field("Saved state", `<select class="input" name="state">${states.map(s => `<option value="${esc(s.id)}" ${s.id === preset.state ? "selected" : ""}>${esc(s.title)} · ${esc(s.model)} · iOS ${esc(s.ios_version)}</option>`).join("")}</select>`)}</div>` : ""}
    <div data-src="lib">${field("Which app", `<select class="input" name="app">${apps.map(a => `<option value="${esc(a.id)}" data-plat="${esc(a.platform || "")}" data-kind="${esc(a.kind || "")}" ${a.id === preset.app ? "selected" : ""}>${esc(a.title || a.name)}${a.kind === "project" ? " (project)" : a.platform === "device" ? " (device build)" : ""}</option>`).join("")}</select>`)}</div>
    <div data-src="upload">${field("File", `<input class="input" name="file" type="file" accept=".apk,.zip,.ipa,.tar,.tgz,.gz" style="padding:6px">`, "An .apk, an .ipa, a built .app (zipped), or a project folder as .zip. It is kept under Apps.")}<div class="progress" hidden style="margin-bottom:14px"><i style="width:0"></i></div></div>
    <div data-src="git"><div class="fields2">${field("Repository", `<input class="input" name="git" type="url" placeholder="https://github.com/you/app.git">`)}${field("Branch or tag", `<input class="input" name="git_ref" placeholder="main">`)}</div></div>
    <div data-src="server">${field("Project", `<select class="input" name="project">${(o.projects || []).map(p => `<option>${esc(p)}</option>`).join("")}</select>`)}</div>
    <div class="banner warn" id="nsDev" hidden>${ic("warn")}<span>${DEVICE_BUILD}</span></div>
    <label class="check" id="nsOwn" hidden><input type="checkbox" name="own">Device of its own (needed to save a state)</label>`;
  const f = $("form", d.el), be = () => fval(f, "backend"), eng = () => o.backends.find(x => x.name === be()) || {};
  const canSkipPool = b => b.name === "x86sim" && b.saved_states;
  const enginesFor = p => o.backends.filter(b => devicePlatform(b) === p);
  const platform = () => fval(f, "platform");
  const chooseRadio = (name, value) => {
    const radio = $$("[name=" + name + "]", f).find(r => r.value === value);
    if (radio) radio.checked = true;
  };
  const preparation = $("#nsPreparing", f), showPreparing = () => showEnginePreparing(preparation, eng().preparing);
  const hint = () => {
    const el = $("#nsReady", f);
    el.textContent = eng().preparing?.waiting || canSkipPool(eng()) && fval(f, "own") ? "" : readyDeviceHint(eng(), fval(f, "device"), fval(f, "runtime"));
    el.hidden = !el.textContent;
  };
  let lastEngine;
  const fill = () => {
    const def = eng().default_device || o.default_device;
    const ms = (eng().models || []).length ? eng().models : [def].filter(Boolean);
    const remembered = preferences.models?.[be()], current = fval(f, "device");
    const model = lastEngine === be() && ms.includes(current) ? current : ms.includes(remembered) ? remembered : def;
    const notes = eng().model_notes || {};
    f.elements.device.innerHTML = ms.map(m => `<option value="${esc(m)}" ${m === model ? "selected" : ""}>${esc(m)}${notes[m] ? " — " + esc(notes[m]) : ""}</option>`).join("");
    lastEngine = be();
    $("#nsOwn", f).hidden = !canSkipPool(eng()) || selected?.src === "saved";
    $("#nsRuntime", f).innerHTML = runtimeField(eng(), can("instance"));
    if (f.elements.runtime) f.elements.runtime.onchange = hint;
    hint();
    showPreparing();
  };
  const showProblem = () => {
    const app = selected?.platform;
    const problem = simulatorAppProblem(eng(), app), note = problem || (app === "device" ? DEVICE_BUILD : "");
    $("#nsDev", f).hidden = !note;
    $("#nsDev span", f).textContent = note;
    $("#nsDev", f).className = "banner " + (problem ? "bad" : "warn");
  };
  const pickEngine = (p, match) => {
    chooseRadio("platform", p);
    const candidates = enginesFor(p);
    const chosen = match || preferredEngine(candidates, preferences.engines?.[p]);
    f.elements.backend.innerHTML = candidates.map(b =>
      `<option value="${esc(b.name)}">${esc(b.label || b.name)}</option>`).join("");
    f.elements.backend.value = chosen?.name || "";
    $("#nsEngine", f).hidden = candidates.length < 2;
    const saved = $$("[name=src]", f).find(r => r.value === "saved");
    if (saved) saved.closest("label").hidden = p !== "ios";
    fill();
  };
  const follow = (app, item) => {
    item.platform = app;
    if (app && !item.manual) {
      const p = app === "android" ? "android" : "ios";
      const candidates = enginesFor(p).filter(b => !simulatorAppProblem(b, app));
      const match = preferredEngine(candidates, preferences.engines?.[p]);
      if (match && match.name !== be()) pickEngine(p, match);
    }
    showProblem();
  };
  const inspect = (body, signal) => api("/api/apps/platform", {method: "POST", body, signal}).then(x => x.platform, () => "");
  const sourceInputs = src => src === "saved" ? {state: fval(f, "state")} : src === "lib" ? {upload: fval(f, "app")} : src === "server" ? {project: fval(f, "project")} :
    src === "git" ? {git: fval(f, "git"), git_ref: fval(f, "git_ref")} : {};
  const selectItem = () => {
    const src = f.elements.src.value, inputs = sourceInputs(src), file = src === "upload" ? f.elements.file.files[0] : null;
    const key = JSON.stringify([src, inputs]);
    if (selected?.key === key && selected.file === file) return selected;
    selected?.controller.abort();
    const item = selected = {src, inputs, key, file, controller: new AbortController()};
    $$("[data-src]", f).forEach(el => { el.hidden = el.dataset.src !== src; });
    $("#nsTarget", f).hidden = src === "saved";
    if (src === "saved") pickEngine("ios", enginesFor("ios").find(b => b.saved_states));
    else $("#nsOwn", f).hidden = !canSkipPool(eng());
    follow(simulatorPlatform(src, f.elements.app?.selectedOptions?.[0], file), item);
    if (inputs.project) {
      item.pending = inspect(inputs, item.controller.signal).then(platform => {
        // A response may arrive after another source or folder was chosen.
        if (!d.closed && item === selected && key === JSON.stringify([src, sourceInputs(src)])) follow(platform, item);
      });
    }
    return item;
  };
  let preparationPoll;
  const pollPreparation = async () => {
    if (d.closed || !f.isConnected) return;
    try {
      const latest = await api("/api/options");
      if (d.closed || !f.isConnected) return;
      for (const engine of o.backends) engine.preparing = latest.backends.find(b => b.name === engine.name)?.preparing;
      hint();
      showPreparing();
    } catch (e) {
      if (!d.closed && f.isConnected) conn(e);
    } finally {
      if (!d.closed && f.isConnected) schedulePreparation();
    }
  };
  const schedulePreparation = () => { preparationPoll = setTimeout(pollPreparation, R()); };
  const close = d.close;
  d.close = () => { clearTimeout(preparationPoll); selected?.controller.abort(); close(); };
  $$("[name=src]", f).forEach(r => r.onchange = selectItem);
  for (const name of ["app", "file", "project", "git", "git_ref"]) f.elements[name].onchange = selectItem;
  if (f.elements.state) f.elements.state.onchange = selectItem;
  f.elements.device.onchange = hint;
  f.elements.own.onchange = hint;
  $$("[name=platform]", f).forEach(r => r.onchange = () => {
    if (selected.src === "saved" && platform() === "android") { chooseRadio("src", "none"); selectItem(); }
    selected.manual = true;
    pickEngine(platform()); showProblem();
  });
  f.elements.backend.onchange = () => {
    if (selected.src === "saved" && !eng().saved_states) { chooseRadio("src", "none"); selectItem(); }
    selected.manual = true; fill(); showProblem();
  };
  pickEngine(initialPlatform); selectItem(); schedulePreparation();
  if (f.isConnected) $("[name=platform]:checked", f)?.focus();
}

// ---------- the list ----------
// Everyone sees what is ready and, while an engine is still being prepared (after an install), that it is: without
// it a viewer's Devices page was simply empty for the first half hour.
function readyDevicesHTML(backends, mayOpen) {
  const shown = backends.filter(b => b.pool || preparingText(b.preparing));
  return `<div class="shead"><h2>Ready devices</h2></div><div class="list">${shown.length ? shown.map(b => {
    const p = b.pool, unit = devicePlatform(b) === "android" ? "emulator" : "simulator", prep = preparingText(b.preparing);
    const counts = p ? [`${p.ready} ${unit}${p.ready === 1 ? "" : "s"} ready`, p.filling > 0 ? `${p.filling} starting` : "", p.model, p.runtime] : [];
    return `<div class="row" style="--cols:minmax(0,1fr) auto"><div class="main"><div class="t"><b>${esc(b.label || b.name)}</b>
      ${counts.length ? `<span class="s">${esc(counts.filter(Boolean).join(" · "))}</span>` : ""}${prep ? `<span class="s">${esc(prep)}</span>` : ""}</div></div>
      <div class="act">${mayOpen && p?.ready > 0 ? `<button class="btn sm" data-ready="${esc(b.name)}">Open</button>` : ""}</div></div>`;
  }).join("") : empty("No ready pools")}</div>`;
}

async function openReadyDevice(button) {
  button.disabled = true;
  try {
    const job = await api("/api/sessions", {method: "POST", body: {backend: button.dataset.ready, ready: true}});
    go("#/devices/" + encodeURIComponent(job.session_id));
  } catch (e) {
    toast(e.message, "bad");
    button.disabled = false;
  }
}

function simList(parts, q) {
  const hist = q.get("view") === "history";
  $("#page").innerHTML = `<div class="page">${phead("Devices", {actions: can("use") ? `<button class="btn primary" id="simNew">${ic("plus")}<span class="lbl">New device</span></button>` : ""})}
    <div id="simSetup"></div>${hist ? "" : '<div id="readyDevices" style="margin-bottom:18px"></div>'}
    <div style="display:flex;gap:10px;align-items:center;flex-wrap:wrap;margin-bottom:14px"><div class="seg"><a href="#/devices" class="${hist ? "" : "on"}">Running</a><a href="#/devices?view=history" class="${hist ? "on" : ""}">History</a></div>
      <label class="check small" id="simMineL" hidden><input type="checkbox" id="simMine">Only mine</label><span class="sp"></span><a class="btn sm" id="simPair" href="#/together" hidden>${ic("phone")}Side by side</a>${hist ? `<input class="input search" id="simQ" type="search" placeholder="Search" aria-label="Search the history">` : ""}</div>
    <div id="simL">${skel(3)}</div></div>`;
  if ($("#simNew")) $("#simNew").onclick = () => newDevice();
  let list = [];
  const draw = () => {
    const mineOnly = $("#simMine").checked, query = ($("#simQ")?.value || "").toLowerCase();
    $("#simMineL").hidden = !list.some(s => !s.mine);
    $("#simPair").hidden = hist || list.filter(s => s.state === "ready").length < 2;
    const l = list.filter(s => (hist ? !live(s) : live(s)) && (!mineOnly || s.mine) && (!query || [simTitle(s), s.device, s.actor?.name, s.state, s.backend].join(" ").toLowerCase().includes(query)));
    if (!l.length) { $("#simL").innerHTML = `<div class="list">${hist ? empty("Nothing here yet", "Devices you close show up here with their logs and recordings.")
      : empty("No device is running", can("use") ? "Open a device to run your app." : "You can watch devices your team opens.")}</div>`;
      return; }
    $("#simL").innerHTML = hist ? `<div class="list"><div class="row head" style="--cols:minmax(0,2fr) minmax(0,1fr) 110px 110px"><div>App</div><div>Opened by</div><div>When</div><div>Ended</div></div>${l.map(s =>
        `<a class="row" href="#/devices/${esc(encodeURIComponent(s.id))}" style="--cols:minmax(0,2fr) minmax(0,1fr) 110px 110px"><div class="main"><div class="t"><b>${esc(simTitle(s))}</b><span class="s">${esc(s.device)}<span class="only-s"> · ${esc(actorName(s))} · ${esc(ago(s.created))}</span></span></div></div>
          <div class="c">${esc(actorName(s))}</div><div class="c">${when(s.created)}</div><div class="c">${chip(s.state)}</div></a>`).join("")}</div>`
      : `<div class="cards">${l.map(s => `<a class="card simcard" href="#/devices/${esc(encodeURIComponent(s.id))}"><span class="thumb" data-thumb="${s.state === "ready" ? esc(s.id) : ""}">${THUMBS.get(s.id)?.url ? `<img src="${esc(THUMBS.get(s.id).url)}" alt="">` : ic("phone")}</span>
          <div class="body"><b class="trunc">${esc(simTitle(s))}</b><span class="s trunc">${esc(s.device)}</span><span class="sp"></span>${chip(s.state)}<span class="s trunc">${esc(nowStep(s) || actorName(s) + " · " + ago(s.created))}</span></div></a>`).join("")}</div>`;
    $$("[data-thumb]").forEach(el => { if (el.dataset.thumb) thumb(el.dataset.thumb).then(url => { if (url && el.isConnected && $("img", el)?.src !== url) el.innerHTML = `<img src="${esc(url)}" alt="">`; }); });
  };
  $("#simMine").onchange = draw; if ($("#simQ")) $("#simQ").oninput = draw;
  every(R(), async () => { list = await api("/api/sessions" + (hist ? "" : "?live=1")); draw(); });
  if (!hist) {
    const ready = $("#readyDevices");
    every(R(), async () => {
      const result = await api("/api/options?ready=1");
      if (!ready.isConnected) return;
      const html = readyDevicesHTML(result.backends || [], can("use"));
      if (ready.dataset.html === html || $("[data-ready]:disabled", ready)) return;
      ready.dataset.html = html;
      ready.innerHTML = html;
      $$("[data-ready]", ready).forEach(b => b.onclick = () => openReadyDevice(b));
    });
  }
  if (can("instance") && !hist) {
    const el = $("#simSetup");
    every(3 * R(), () => setupStrip(el));
  }
}
// The installation's first steps, for its admins, until each is done.
async function setupStrip(el) {
  const [bs, tok, org, hist] = await Promise.all([api("/api/backends"), api("/api/tokens"), api("/api/org"), api("/api/sessions")]);
  // Right after the service starts, the engines' first checks are still running: listing their steps as not done
  // then sent people to install Xcode and iOS they already had (seen 12 Dec 2026). Wait for a first answer.
  const unchecked = x => x?.checking && (!x.checked || String(x.checked).startsWith("0001"));
  if (bs.some(b => unchecked(b.health) || unchecked(b.toolchain))) {
    if (el.isConnected && !el.innerHTML) el.innerHTML = `<div class="banner">${ic("info")}<div>Checking the engines…</div></div>`;
    return;
  }
  const healthy = bs.filter(b => engState(b) === "ready");
  const hasRuntime = b => !b.toolchain?.error && (b.name === "android"
    ? (b.toolchain?.value?.runtimes || []).some(r => r.name === "Android")
    : installedIOS(b.toolchain?.value).length > 0);
  const usable = healthy.filter(hasRuntime);
  const sdk = b => !b.toolchain?.error && b.toolchain?.value?.sdk_ready === true;
  const engine = usable.find(sdk) || usable[0] || healthy[0] || bs.find(b => b.default) || bs[0];
  const suffix = engine ? "/" + encodeURIComponent(engine.name) : "";
  const android = engine?.name === "android";
  const steps = [[healthy.length > 0, "Check the engine host", "#/engines" + suffix],
    [usable.length > 0, android ? "Set up the Android image" : "Download an iOS runtime", "#/versions" + suffix],
    ...(android ? [] : [[engine && sdk(engine), "Install Xcode (every simulator needs its parts)", "#/versions" + suffix]]),
    [hist.some(s => s.stats?.app_launched === true || s.stats?.app && !s.stats.crash), "Run a first app", "#/devices"],
    [(tok.agent || []).length + (tok.personal || []).length > 0, "Connect an agent", "#/agents"], [(org.members || []).length > 1, "Invite your team", "#/team"]];
  const left = steps.filter(s => !s[0]);
  if (!el.isConnected) return;
  // The owner could not close this banner (12 Dec 2026). Hidden steps stay hidden in this browser; a step that becomes
  // undone later brings it back.
  const hidden = setupHidden();
  if (left.length && left.every(s => hidden.includes(s[1]))) { el.innerHTML = ""; return; }
  el.innerHTML = left.length ? `<div class="banner">${ic("info")}<div><b>Finish setting up</b> · ${steps.length - left.length} of ${steps.length} done
    <ul>${left.map(([, label, link]) => `<li><a href="${esc(link)}">${esc(label)}</a></li>`).join("")}</ul></div>
    <button class="btn ghost icon sm" type="button" aria-label="Hide these setup steps" title="Hide" data-hide-setup>${ic("x")}</button></div>` : "";
  el.querySelector?.("[data-hide-setup]")?.addEventListener("click", () => {
    try { localStorage.setItem(SETUP_HIDDEN, JSON.stringify(left.map(s => s[1]))); } catch (e) {}
    el.innerHTML = "";
  });
}

const SETUP_HIDDEN = "graftdeck-setup-hidden";
// setupHidden: the setup steps this browser chose to hide (none when storage is unavailable)
const setupHidden = () => { try { return JSON.parse(localStorage.getItem(SETUP_HIDDEN)) || []; } catch (e) { return []; } };

// ---------- one simulator ----------
const STEP = {device: "Start the device", copy: "Copy the app", build: "Build", install: "Install", launch: "Open the app"};
// nowStep is the step a simulator is on while it opens or runs, for its card
const nowStep = s => { const p = (s.progress || []).find(x => x.state === "now"); return p ? (STEP[p.id] || p.id) + "…" : ""; };
const stepsHTML = p => `<div class="steps">${p.filter(s => s.state !== "skipped").map(s => `<div class="step ${s.state}"><span class="n">${s.state === "done" ? ic("check") : s.state === "failed" ? ic("x") : s.state === "now" ? '<span class="spin"></span>' : ""}</span>
  <span>${esc(STEP[s.id] || s.id)}${s.note ? `<span class="faint small" style="display:block;font-weight:400">${esc(s.note)}</span>` : ""}</span><span class="d">${s.ms ? dur(s.ms) : ""}</span></div>`).join("")}</div>`;

// The current screen stays interactive while its successor connects. Only the
// new frame on the expected relay origin can announce that it is ready.
function liveScreen(el, id, device) {
  const path = `/api/sessions/${encodeURIComponent(id)}/live`;
  let current, pending, slot, renewal, timeout, stopped = false;
  const wait = $("[data-wait]", el);
  const discard = () => {
    clearTimeout(timeout);
    window.removeEventListener("message", message);
    pending?.remove();
    pending = null;
  };
  const retry = error => {
    discard();
    if (stopped || !el.isConnected) return;
    if (!current) wait.textContent = error.message;
    renewal = setTimeout(open, 3000);
  };
  const message = event => {
    if (pending && event.source === pending.contentWindow && event.origin === new URL(pending.src).origin && event.data === "graftdeck-live") {
      pending.showScreen();
    }
  };
  async function open() {
    if (stopped || !el.isConnected) return;
    const started = performance.now(), next = slot === "a" ? "b" : "a";
    try {
      const r = await api(path + (current ? "?renew=" + next : ""), {method: "POST"});
      if (stopped || !el.isConnected) return;
      const left = r.ttl_seconds * 1000 - (performance.now() - started);
      if (!(left > 0)) throw new Error("The live link expired.");
      const frame = document.createElement("iframe");
      frame.title = "Screen of " + device;
      // autoplay: the screen's Sound button starts the device's audio inside the frame (it may be another origin)
      frame.allow = "clipboard-read; clipboard-write; fullscreen; autoplay";
      frame.referrerPolicy = "no-referrer";
      frame.src = r.url + (theme() ? (r.url.includes("?") ? "&" : "?") + "theme=" + encodeURIComponent(theme()) : "");
      // Keep the same dimensions for the decoder without hiding the outgoing screen.
      frame.style.cssText = "position:absolute;inset:0;opacity:0;pointer-events:none";
      frame.inert = true;
      pending = frame;
      const renewAt = performance.now() + left * 0.8;
      frame.showScreen = () => {
        if (pending !== frame || stopped || !el.isConnected) return;
        const previous = slot, focused = current && document.activeElement === current;
        pending = null;
        discard();
        frame.inert = false;
        frame.style.cssText = "";
        current?.remove();
        wait.remove();
        current = frame;
        slot = next;
        if (focused) frame.focus({preventScroll: true});
        if (previous) api(path + "?retire=" + previous, {method: "POST"}).catch(e => toast(e.message, "bad"));
        renewal = setTimeout(open, Math.max(100, Math.min(2147483647, renewAt - performance.now())));
      };
      if (r.viewer) window.addEventListener("message", message);
      else frame.onload = frame.showScreen; // the engine's own UI has no readiness protocol
      timeout = setTimeout(() => retry(new Error("Waiting for the live screen…")), Math.min(30000, left));
      el.appendChild(frame);
    } catch (e) { retry(e); }
  }
  open();
  return () => { stopped = true; clearTimeout(renewal); discard(); current?.remove(); };
}

async function simOne(id, tab0) {
  let d = await api("/api/sessions/" + encodeURIComponent(id));
  const TABS = [["activity", "Activity"], ["logs", "Logs"], ["apps", "Apps"], ["files", "Files"], ...(d.caps?.tests && d.session.project ? [["tests", "Tests"]] : []), ["inspect", "Inspect"], ["info", "Info"], ...(S.info?.allow_exec && d.session.backend !== "android" ? [["shell", "Shell"]] : [])];
  let tab = TABS.some(t => t[0] === tab0) ? tab0 : "activity", key = "", liveFor = "", stopScreen;
  onLeave(() => { liveFor = ""; stopScreen?.(); });
  $("#page").innerHTML = `<div id="simHead"></div><div class="simbody"><div class="stagewrap" id="simWrap"><div class="maxbar"><button class="btn sm" id="simUnmax">${ic("shrink")}Exit full screen</button><b class="trunc">${esc(simTitle(d.session))}</b><span class="muted small trunc">${esc(d.session.device)}</span></div><p class="muted small" id="simPreparing" role="status" style="padding:8px 12px" hidden></p><div class="stage" id="simStage"></div></div>
    <div class="simside"><div class="tabs" role="tablist">${TABS.map(([k, l]) => `<button type="button" role="tab" data-tab="${k}">${l}</button>`).join("")}</div><div class="pane" id="simPane"></div></div></div>`;
  document.title = simTitle(d.session) + " · " + (S.info?.name || "Graftdeck");
  const act = async (fn, ok) => { try { const r = await fn(); if (ok) toast(ok); refresh(); return r; } catch (e) { toast(e.message, "bad"); } };
  const head = () => {
    const s = d.session, drive = d.can_drive, on = s.state === "ready", rec = s.stats && s.stats.recording;
    $("#simHead").innerHTML = `<div class="simhead"><a class="btn ghost icon" href="#/devices" aria-label="Back to Devices">${ic("back")}</a>
      <div class="t"><b class="trunc" style="display:block">${esc(simTitle(s))}</b><span class="trunc">${esc(s.device)} · ${esc(actorName({...s, mine: d.mine}))} · ${esc(ago(s.created))}</span></div>${chip(s.state)}${on && !drive ? tag("watch only") : ""}${on && s.control ? tag(d.control_mine ? "you have it" : s.control.name + " has it") : ""}
      <div class="actions">${on && drive ? `<button class="btn ${s.control ? "primary" : ""}" id="aControl" title="${s.control ? "Agents can act on this device again" : "Agents can look but not act until you hand it back"}">${ic("user")}<span class="lbl">${s.control ? "Hand back" : "Take over"}</span></button>
        ${s.project ? `<button class="btn" id="aRun" title="Build, install and open the app again">${ic("play")}<span class="lbl">Run again</span></button>` : ""}
        <button class="btn" id="aShot" title="Screenshot">${ic("camera")}<span class="lbl">Screenshot</span></button>
        ${d.caps?.saved_states ? `<button class="btn" id="aSaveState">Save state</button>` : ""}
        ${d.caps?.record ? `<button class="btn ${rec ? "danger" : ""}" id="aRec" title="${rec ? "Stop recording" : "Record the screen"}">${ic(rec ? "stop" : "rec")}<span class="lbl">${rec ? "Stop recording" : "Record"}</span></button>` : ""}
        ${d.caps?.live ? `<button class="btn" id="aShare" title="A link to this screen">${ic("share")}<span class="lbl">Share</span></button>` : ""}
        ${biometricButton(d)}
        ${typeof nfcButton === "function" ? nfcButton(d) : ""}` : ""}
        <a class="btn" id="aExport" href="${esc(exportURL(id))}" download title="Activity and logs in one file to share, secrets masked">${ic("download")}<span class="lbl">Export</span></a>
        ${on ? `<button class="btn icon" id="aMax" title="Full screen" aria-label="Full screen">${ic("expand")}</button>` : ""}
        ${drive && ["ready", "lost", "preparing"].includes(s.state) ? `<button class="btn danger" id="aStop">${ic("stop")}<span class="lbl">Stop</span></button>` : ""}</div></div>
      ${on && s.control ? `<div class="banner" role="status">${ic("user")}<span><b>${d.control_mine ? "You have" : esc(s.control.name) + " has"} this device until ${esc(tm(s.control.until))}.</b> Agents can look but not act. A test that was already running finishes.</span></div>` : ""}`;
    if ($("#aControl")) $("#aControl").onclick = async () => {
      if (s.control && !d.control_mine && !await ask("Hand this device back?", `${s.control.name} took it over. Agents will be able to act on it again.`, "Hand back")) return;
      act(() => api(`/api/sessions/${encodeURIComponent(id)}/control`, {method: s.control ? "DELETE" : "POST"}), s.control ? "Agents can act again" : "The device is yours");
    };
    if ($("#aBiometric")) bindBiometric(id, d, $("#aBiometric"));
    if ($("#aNfc") && typeof bindNfc === "function") bindNfc(id, d, $("#aNfc"));
    if ($("#aRun")) $("#aRun").onclick = () => act(() => api(`/api/sessions/${encodeURIComponent(id)}/run`, {method: "POST", body: {}}), "Running again…");
    if ($("#aShot")) $("#aShot").onclick = () => act(() => api(`/api/sessions/${encodeURIComponent(id)}/screenshot`, {method: "POST"}), "Screenshot saved under Files");
    if ($("#aSaveState")) $("#aSaveState").onclick = () => formDialog({title: "Save state",
      body: field("Title", '<input class="input" name="title" required>') +
        '<p class="muted small">Your organization can start simulators with this device’s apps, accounts and settings. The clipboard is cleared and the device restarts after copying.</p><p class="muted small" role="status" hidden>Saving and restarting the device. This can take several minutes.</p>',
      submit: async f => {
        const status = $('[role="status"]', f); status.hidden = false;
        try {
          const state = await api(`/api/sessions/${encodeURIComponent(id)}/state`, {method: "POST", body: {title: fval(f, "title")}});
          toast(`State saved · ${bytes(state.size_bytes)}`); refresh();
        } finally { status.hidden = true; }
      }});
    if ($("#aRec")) $("#aRec").onclick = () => act(() => api(`/api/sessions/${encodeURIComponent(id)}/record/${rec ? "stop" : "start"}`, {method: "POST", body: {}}), rec ? "Recording saved under Files" : "Recording…");
    if ($("#aShare")) $("#aShare").onclick = async () => { try { const r = await api(`/api/sessions/${encodeURIComponent(id)}/live?role=view`, {method: "POST"});
      openDialog({title: "Share this screen", body: `<p style="margin-bottom:10px">Anyone with this link can watch this simulator until ${esc(tm(r.expires))}. No account needed.</p>${copyable(r.url)}`, footer: `<button class="btn primary" type="button" data-close>Done</button>`});
    } catch (e) { toast(e.message, "bad"); } };
    if ($("#aExport")) $("#aExport").onclick = () => toast("Preparing the export…");
    if ($("#aMax")) $("#aMax").onclick = () => maximize($("#simWrap"), true);
    if ($("#aStop")) $("#aStop").onclick = async () => { if (await ask("Stop this simulator?", "The device is released. Its activity, logs and files stay in the history.", "Stop")) act(() => api(`/api/sessions/${encodeURIComponent(id)}/down`, {method: "POST"}), "Stopping…"); };
  };
  const stage = async () => {
    const s = d.session, el = $("#simStage"), prog = d.progress || [], jobs = (d.jobs || []).filter(j => j.kind !== "test"), job = jobs.slice(-1)[0];
    const crash = s.stats?.crash, running = jobs.some(j => j.state === "running");
    const failedJob = !running && job && job.state === "failed" ? job : null;
    if (s.state === "ready" && d.caps?.live) {
      const note = crash ? `<div class="banner bad" style="position:absolute;left:12px;right:12px;top:12px;z-index:2;margin:0">${ic("warn")}<span><b>The app closed right after it opened.</b> ${esc(crash)}</span><button class="btn sm" data-goto="logs">Log</button></div>`
        : failedJob ? `<div class="banner bad" style="position:absolute;left:12px;right:12px;top:12px;z-index:2;margin:0">${ic("warn")}<span><b>${esc(failedJob.title)} failed.</b> ${esc((failedJob.error || "").slice(0, 300))}</span><button class="btn sm" data-goto="activity">Details</button></div>`
        : running && prog.length ? `<div class="card" style="position:absolute;right:12px;top:12px;z-index:2;padding:10px 14px;min-width:240px">${stepsHTML(prog)}</div>` : "";
      const frame = id + ":" + d.can_drive;
      if (liveFor !== frame) { // Keep the frame through ordinary polls.
        stopScreen?.();
        liveFor = frame;
        el.innerHTML = `<div id="simNote"></div><div class="center" data-wait style="text-align:center"><span class="spin"></span></div>`;
        stopScreen = liveScreen(el, id, s.device);
      }
      if ($("#simNote")) $("#simNote").innerHTML = note;
      return;
    }
    stopScreen?.(); stopScreen = null; liveFor = "";
    if (s.state === "ready") { // an engine without a live screen: a picture that refreshes
      if (!$("#simShot")) { el.innerHTML = `<div class="center" style="max-width:420px;text-align:center"><img id="simShot" alt="Screen" style="max-width:100%;border-radius:18px;border:1px solid var(--line)"><p class="faint small" style="margin-top:10px">This engine has no live screen. The picture refreshes every few seconds.</p></div>`;
        if (d.can_drive) every(8000, async () => { const r = await api(`/api/sessions/${encodeURIComponent(id)}/screenshot`, {method: "POST"}); if ($("#simShot")) $("#simShot").src = `/api/sessions/${encodeURIComponent(id)}/files/screenshots/${encodeURIComponent(r.file)}`; }); }
      return;
    }
    const closing = ["closing", "release_pending"].includes(s.state);
    if (s.state === "preparing" || closing) {
      el.innerHTML = `<div class="center"><h2 style="margin-bottom:4px">${closing ? "Stopping…" : "Opening " + esc(s.device) + "…"}</h2>
        ${closing || !d.preparing?.waiting ? `<p class="muted" style="margin-bottom:16px">${closing ? "The device is being released." : "A device that was off takes a few minutes."}</p>` : ""}${prog.length ? stepsHTML(prog) : '<span class="spin"></span>'}</div>`;
      return;
    }
    const why = s.reason || failedJob?.error || "";
    el.innerHTML = `<div class="center"><h2 style="margin-bottom:6px">${s.state === "failed" ? "This simulator could not open" : s.state === "lost" ? "The device stopped" : "This simulator is closed"}</h2>
      ${why ? `<p class="${s.state === "closed" ? "muted" : "bad-text"}" style="margin-bottom:14px;overflow-wrap:anywhere">${esc(why.slice(0, 600))}</p>` : ""}${prog.length && s.state === "failed" ? stepsHTML(prog) : ""}
      <p class="faint small" style="margin-top:14px">Its activity, logs and files are on the right.</p>
      ${can("use") ? `<button class="btn" id="simAgain" style="margin-top:14px">${ic("plus")}New device</button>` : ""}</div>`;
    if ($("#simAgain")) $("#simAgain").onclick = () => newDevice();
  };
  const pane = () => {
    $$("[data-tab]").forEach(b => { b.classList.toggle("on", b.dataset.tab === tab); b.setAttribute("aria-selected", b.dataset.tab === tab); });
    if (S.es) { S.es.close(); S.es = null; }
    S.paneTimers = (S.paneTimers || []).filter(t => { clearInterval(t); return false; });
    ({activity: paneActivity, logs: paneLogs, apps: paneApps, files: paneFiles, tests: (id, _d, el) => paneTests(id, () => d, el), inspect: paneInspect, info: paneInfo, shell: paneShell}[tab])(id, d, $("#simPane"));
  };
  const setTab = (t, query = "") => { tab = t; history.replaceState(null, "", location.pathname + location.search + `#/devices/${encodeURIComponent(id)}/${encodeURIComponent(t)}${query}`); S.query = new URLSearchParams(query.replace(/^\?/, "")); pane(); };
  $("#simUnmax").onclick = () => maximize($("#simWrap"), false);
  S.simTab = setTab;
  $$("[data-tab]").forEach(b => b.onclick = () => setTab(b.dataset.tab));
  $("#page").addEventListener("click", e => { const g = e.target.closest("[data-goto]"); if (g) setTab(g.dataset.goto, g.dataset.query || ""); });
  const preparation = $("#simPreparing");
  const draw = () => { const s = d.session, k = JSON.stringify([s.state, s.reason, s.stats?.recording, s.stats?.crash, d.progress, (d.jobs || []).map(j => j.state), d.can_drive, s.control, d.control_mine, !!d.preparing?.waiting]); showEnginePreparing(preparation, d.preparing); if (k === key) return; key = k; head(); stage(); };
  const refresh = async () => {
    const state = d.session.state;
    d = await api("/api/sessions/" + encodeURIComponent(id)); draw();
    if (tab === "logs" && d.session.state !== state) pane();
  };
  onLeave(() => { if (S.es) { S.es.close(); S.es = null; } (S.paneTimers || []).forEach(clearInterval); S.paneTimers = []; });
  draw(); pane();
  S.timers.push(setInterval(() => refresh().then(() => conn(null), conn), R()));
}
// exportURL downloads one session's activity and logs as a zip (secrets masked on the server): every role that sees it.
const exportURL = id => `/api/sessions/${encodeURIComponent(id)}/export`;
// paneEvery polls for the open tab only
const paneEvery = (ms, fn) => { const safe = () => Promise.resolve(fn()).catch(() => {}); safe(); (S.paneTimers = S.paneTimers || []).push(setInterval(safe, ms)); };

function paneActivity(id, d, el) {
  el.innerHTML = `<div style="display:flex;gap:14px;margin-bottom:10px"><label class="check small"><input type="checkbox" id="tlAgent" checked>Agent calls</label><label class="check small"><input type="checkbox" id="tlAll">Details</label></div><div id="tlL">${skel(3)}</div>`;
  let last = [];
  const draw = () => {
    const ag = $("#tlAgent").checked, det = $("#tlAll").checked;
    const rows = last.filter(e => ag || (e.source === "graftdeck" && !String(e.event).startsWith("tool."))).slice().reverse();
    $("#tlL").innerHTML = rows.length ? `<div class="tl">${rows.map(e => {
      const f = Object.assign({}, e.fields || {}); delete f.msg;
      const extra = activityDetail(f), who = e.actor && !/^system/.test(e.actor) ? e.actor.replace(/^(human|agent):/, "") : "";
      return `<div class="when">${esc(tm(e.ts))}</div><div class="what ${e.ok === false || e.level === "ERROR" ? "bad" : ""}"><b>${esc(cap(e.msg || e.event))}</b>${e.duration_ms ? ` <span>· ${dur(e.duration_ms)}</span>` : ""}${who ? ` <span>· ${esc(who)}</span>` : ""}
        ${extra ? `<div class="muted small">${esc(det || extra.length < 220 ? extra : extra.slice(0, 220) + " …")}</div>` : ""}${det ? `<div class="mono faint" style="font-size:11.5px">${esc(e.event)} ${esc(JSON.stringify(f))}</div>` : ""}</div>`; }).join("")}</div>` : empty("Nothing yet");
  };
  $("#tlAgent").onchange = draw; $("#tlAll").onchange = draw;
  paneEvery(R(), async () => { last = await api(`/api/sessions/${encodeURIComponent(id)}/timeline`); draw(); });
}

// An activity row's detail: a failed build or test names its first error line first (12 Dec 2026: the rows showed only
// the end of the log, cut in the middle of a path, and never why).
function activityDetail(f) {
  return [f.first_error, f.first_error && f.err && f.err.includes(f.first_error) ? "" : f.err, f.reason, f.bundle_id, f.file].filter(Boolean).join(" · ");
}

const LOG_PAGE_CHARS = 2 << 20;

function paneLogs(id, d, el) {
  const idLabel = d.session.backend === "android" ? "Package name" : "Bundle id";
  const app = S.query.get("app") || d.session.stats?.app || d.session.stats?.prebuilt_bundle || "";
  const streamable = d.session.state === "ready" && d.caps?.applog;
  // Follow the app in front (however it was opened) unless a link asked for one app's log.
  const front = streamable && d.caps?.foreground, frontFirst = front && !S.query.get("app");
  const logs = (d.files?.logs || []).slice().sort((a, b) => new Date(b.time) - new Date(a.time));
  const saved = logs.filter(f => /^app-.*\.log$/.test(f.name)), builds = logs.filter(f => /^(build|test)-.*\.log$/.test(f.name));
  const options = (files, withName) => files.map(f => `<option value="${esc(f.name)}">${withName ? esc(f.name) + " · " : ""}${esc(dt(f.time))} · ${bytes(f.bytes)}</option>`).join("");
  el.innerHTML = `<div class="seg" style="margin-bottom:10px"><button type="button" data-lg="app" class="on">App</button><button type="button" data-lg="build">Build</button></div>
    <div data-lgb="app">${front ? `<label class="check small" style="margin-bottom:10px"><input type="checkbox" id="lgFront"${frontFirst ? " checked" : ""}>Follow the app in front, every log level (debug included)</label>` : ""}${streamable ? `<div id="lgById" style="display:flex;gap:8px;margin-bottom:10px"${frontFirst ? " hidden" : ""}><input class="input" id="lgB" value="${esc(app)}" placeholder="${idLabel}, e.g. com.example.app" aria-label="${idLabel}"><button class="btn" id="lgShow">Show</button><button class="btn" id="lgFollow">Follow</button></div>` : ""}
      ${saved.length ? `<select class="input" id="lgSaved" aria-label="Saved app logs" style="margin-bottom:10px">${streamable ? '<option value="" disabled selected>Saved app logs</option>' : ""}${options(saved, true)}</select>` : streamable ? "" : '<p class="muted">No saved app logs.</p>'}</div>
    <div data-lgb="build" hidden>${builds.length ? `<select class="input" id="lgF" aria-label="Build and test logs" style="margin-bottom:10px">${options(builds, false)}</select>` : `<p class="muted">No build yet.</p>`}</div>
    <pre class="log" id="lgOut" hidden></pre>`;
  const out = $("#lgOut", el), appFile = $("#lgSaved", el), buildFile = $("#lgF", el), bundle = $("#lgB", el), frontBox = $("#lgFront", el);
  const base = `/api/sessions/${encodeURIComponent(id)}`;
  let revision = 0;
  const stopStream = () => {
    if (S.es) { S.es.close(); S.es = null; }
  };
  const showFile = async select => {
    if (!select?.value) return;
    stopStream();
    const request = ++revision;
    out.hidden = false; out.textContent = "";
    try {
      const r = await fetch(`${base}/files/logs/${encodeURIComponent(select.value)}`);
      if (!r.ok) throw new Error("Could not read the saved log.");
      const content = await r.text();
      if (request === revision) { out.textContent = content; out.scrollTop = out.scrollHeight; }
    } catch {
      if (request === revision) out.textContent = "Could not read the saved log.";
    }
  };
  const open = query => {
    stopStream();
    revision++;
    if (appFile) appFile.value = "";
    out.hidden = false; out.textContent = "";
    const es = S.es = new EventSource(`${base}/applog?${query}`);
    es.onmessage = m => {
      const atEnd = out.scrollTop + out.clientHeight >= out.scrollHeight - 30;
      out.textContent += JSON.parse(m.data) + "\n";
      // A debug-level follow can run for hours: keep the newest 2 MB on the page.
      if (out.textContent.length > LOG_PAGE_CHARS) out.textContent = out.textContent.slice(-LOG_PAGE_CHARS * 3 / 4);
      if (atEnd) out.scrollTop = out.scrollHeight;
    };
    es.addEventListener("end", m => { const v = JSON.parse(m.data); if (v !== "end") out.textContent += "\n[" + v + "]\n"; es.close(); });
    es.onerror = () => es.close();
  };
  const stream = follow => {
    const b = bundle.value.trim(); if (!b) return toast("Enter the app's " + idLabel.toLowerCase(), "bad");
    open(`bundle=${encodeURIComponent(b)}&lines=400${follow ? "&follow=1" : ""}`);
  };
  const followFront = () => open("foreground=1&lines=400");
  const showApp = () => appFile?.value ? showFile(appFile) : frontBox?.checked ? followFront() : bundle?.value.trim() && stream(false);
  if (frontBox) frontBox.onchange = () => {
    $("#lgById", el).hidden = frontBox.checked;
    if (frontBox.checked) followFront(); else { stopStream(); out.hidden = true; }
  };
  $$("[data-lg]", el).forEach(b => b.onclick = () => {
    $$("[data-lg]", el).forEach(x => x.classList.toggle("on", x === b));
    $$("[data-lgb]", el).forEach(x => { x.hidden = x.dataset.lgb !== b.dataset.lg; });
    stopStream(); revision++; out.hidden = true;
    return b.dataset.lg === "build" ? showFile(buildFile) : showApp();
  });
  if (buildFile) buildFile.onchange = () => showFile(buildFile);
  if (appFile) appFile.onchange = () => showFile(appFile);
  if (streamable) { $("#lgShow", el).onclick = () => stream(false); $("#lgFollow", el).onclick = () => stream(true); }
  showApp();
}

function paneApps(id, d, el) {
  if (d.session.state !== "ready") { el.innerHTML = empty("Not running", "Apps are listed while the simulator runs."); return; }
  if (!d.caps?.apps) { el.innerHTML = empty("This engine cannot list apps"); return; }
  el.innerHTML = `<div style="display:flex;gap:10px;align-items:center;margin-bottom:10px"><input class="input" id="apQ" type="search" placeholder="Search" aria-label="Search apps"><label class="check small nowrap"><input type="checkbox" id="apSys">System apps</label></div><div id="apL">${skel(3)}</div>`;
  let apps = [];
  const draw = () => {
    const q = $("#apQ").value.toLowerCase(), sys = $("#apSys").checked, mine = d.session.stats?.app || d.session.stats?.prebuilt_bundle;
    const l = apps.filter(a => (sys || a.type !== "System") && (!q || (a.name + a.bundle_id).toLowerCase().includes(q)));
    $("#apL").innerHTML = l.length ? `<div class="list">${l.map(a => `<div class="row" style="--cols:minmax(0,1fr) auto;padding:6px 12px"><div class="main"><div class="t"><b>${esc(a.name)}${a.bundle_id === mine ? ' <span class="faint" style="font-weight:400">· yours</span>' : ""}</b><span class="s">${esc(a.bundle_id)}${a.version ? " · " + esc(a.version) : ""}</span></div></div>
      <div class="act">${d.can_drive ? `<button class="btn sm" data-open="${esc(a.bundle_id)}">Open</button>${moreBtn("simapp", {bundle: a.bundle_id, type: a.type})}` : ""}</div></div>`).join("")}</div>` : empty(sys ? "No app found" : "No app installed yet", sys ? "" : "Apps you install show up here.");
    $$("[data-open]", el).forEach(b => b.onclick = () => doApp(b.dataset.open, "launch"));
  };
  const load = async () => { try { apps = await api(`/api/sessions/${encodeURIComponent(id)}/apps`); draw(); } catch (e) { $("#apL").innerHTML = empty("Could not read the apps", esc(e.message)); } };
  const doApp = async (bundle, action) => { try { await api(`/api/sessions/${encodeURIComponent(id)}/apps/${encodeURIComponent(bundle)}/${encodeURIComponent(action)}`, {method: "POST"}); toast({launch: "Opened", terminate: "Stopped", uninstall: "Uninstalled"}[action] + " " + bundle); if (action === "uninstall") load(); } catch (e) { toast(e.message, "bad"); } };
  MENUS.simapp = b => [{label: "Stop the app", icon: "stop", run: () => doApp(b.dataset.bundle, "terminate")},
    d.caps?.applog ? {label: "Show its log", icon: "list", run: () => S.simTab("logs", "?app=" + encodeURIComponent(b.dataset.bundle))} : null,
    b.dataset.type === "User" ? "-" : null, b.dataset.type === "User" ? {label: "Uninstall", icon: "trash", danger: true, run: async () => { if (await ask("Uninstall " + b.dataset.bundle + "?", "The app and its data are removed from this simulator.", "Uninstall")) doApp(b.dataset.bundle, "uninstall"); }} : null];
  $("#apQ").oninput = draw; $("#apSys").onchange = draw; load();
}

function paneFiles(id, d, el) {
  paneEvery(2 * R(), async () => {
    const f = (await api("/api/sessions/" + encodeURIComponent(id))).files || {}, shots = (f.screenshots || []).slice().reverse(), recs = (f.recordings || []).slice().reverse();
    const k = shots.length + ":" + recs.length; if (el.dataset.k === k) return; el.dataset.k = k;
    const url = (kind, n) => `/api/sessions/${encodeURIComponent(id)}/files/${encodeURIComponent(kind)}/${encodeURIComponent(n)}`;
    el.innerHTML = !shots.length && !recs.length ? empty("No files yet", "Screenshots and recordings you take are kept here.") :
      `${recs.length ? `<h3 style="margin-bottom:8px">Recordings</h3>${recs.map(r => `<div style="margin-bottom:12px"><video controls preload="metadata" src="${esc(url("recordings", r.name))}" style="width:100%;border-radius:8px;background:#000"></video>
        <div class="small muted" style="display:flex;gap:8px"><span>${esc(dt(r.time))}</span><span class="sp"></span><a href="${esc(url("recordings", r.name))}?download=1">Download</a></div></div>`).join("")}` : ""}
      ${shots.length ? `<h3 style="margin:${recs.length ? 16 : 0}px 0 8px">Screenshots</h3><div style="display:grid;grid-template-columns:repeat(auto-fill,minmax(96px,1fr));gap:8px">${shots.map(s => `<a href="${esc(url("screenshots", s.name))}" target="_blank" rel="noopener" title="${esc(dt(s.time))}"><img loading="lazy" src="${esc(url("screenshots", s.name))}" alt="Screenshot ${esc(dt(s.time))}" style="width:100%;border-radius:8px;border:1px solid var(--line);display:block"></a>`).join("")}</div>` : ""}`;
  });
}

function paneInfo(id, d, el) {
  const s = d.session, row = (k, v) => v ? `<dt>${esc(k)}</dt><dd>${v}</dd>` : "";
  el.innerHTML = `<dl class="kv" style="grid-template-columns:110px minmax(0,1fr)">${row("State", chip(s.state) + (s.reason ? ` <span class="muted">${esc(s.reason)}</span>` : ""))}${row("Device", esc(s.device))}${row("Engine", esc(s.backend) + (s.versions?.[s.backend] ? " " + esc(s.versions[s.backend]) : ""))}
      ${row("App", esc(appName(s)))}${row(s.backend === "android" ? "Package name" : "Bundle id", esc(s.stats?.app || s.stats?.prebuilt_bundle || ""))}${row("Opened by", esc(s.actor?.name || "") + (s.actor?.kind === "agent" ? " (agent)" : ""))}
      ${row("Opened", esc(dt(s.created)))}${row("Ready", esc(dt(s.ready)))}${row("Last used", esc(dt(s.last_active)))}${row("Closed", esc(dt(s.closed)))}</dl>
    <details style="margin-top:16px"><summary class="muted small" style="cursor:pointer">For troubleshooting</summary><dl class="kv mono" style="grid-template-columns:110px minmax(0,1fr);margin-top:10px;font-size:12px">
      ${row("Session", esc(s.id))}${row("Device id", esc(s.endpoints?.device || ""))}${row("Project", esc(s.project || ""))}${row("Workspace", esc(s.endpoints?.workspace || ""))}
      ${Object.entries(s.stats || {}).map(([k, v]) => row(k, esc(typeof v === "object" ? JSON.stringify(v) : v))).join("")}</dl></details>
    ${(d.jobs || []).length ? `<h3 style="margin:18px 0 8px">What the panel did</h3><div class="tl">${d.jobs.slice().reverse().map(j => `<div class="when">${esc(tm(j.started))}</div><div class="what ${j.state === "failed" ? "bad" : ""}"><b>${esc(j.title)}</b> <span>· ${j.ended ? dur(new Date(j.ended) - new Date(j.started)) : "running"}</span>${j.error ? `<div class="muted small">${esc(j.error.slice(0, 400))}</div>` : ""}</div>`).join("")}</div>` : ""}`;
}

function paneShell(id, d, el) {
  el.innerHTML = `<p class="muted small" style="margin-bottom:8px">One command in the ${esc(d.session.backend)} engine. It is recorded in the activity.</p>
    <form id="cxF" style="display:flex;gap:8px"><input class="input mono" id="cxC" placeholder="Command" aria-label="Command"><button class="btn primary" type="submit">Run</button></form><pre class="log" id="cxO" style="margin-top:10px" hidden></pre>`;
  $("#cxF").onsubmit = async e => { e.preventDefault(); const o = $("#cxO"); o.hidden = false; o.textContent = "…";
    try { const r = await api(`/api/sessions/${encodeURIComponent(id)}/exec`, {method: "POST", body: {cmd: $("#cxC").value}}); o.textContent = `exit ${r.exit}\n${r.output}`; } catch (x) { o.textContent = x.message; } };
}

page("devices", {title: "Devices", perm: "view", render(parts, q) { return parts[0] ? simOne(parts[0], parts[1]) : simList(parts, q); }});

function paneTests(id, current, el) {
  const path = `/api/sessions/${encodeURIComponent(id)}/test`;
  const s = current().session, built = Boolean(s.stats?.prebuilt_app), android = s.backend === "android";
  el.innerHTML = `<form id="testsForm" hidden>
    ${built ? `<div class="field"><label>App path (optional)<input class="input" name="app" placeholder="${android ? "app.apk" : "MyApp.app"}"></label></div>
    <div class="field"><label>${android ? "Test APK path" : "Test bundle path (optional)"}<input class="input" name="test_bundle" placeholder="${android ? "test.apk" : "MyAppUITests-Runner.app"}" ${android ? "required" : ""}></label></div>` : ""}
    ${!android && !built ? '<div class="field"><label>Scheme (optional)<input class="input" name="scheme"></label></div>' : ""}
    ${!android ? '<details><summary>Test selection</summary><div class="field"><label>Target (optional)<input class="input" name="target"></label></div></details>'
      : '<details><summary>Runner</summary><div class="field"><label>Component (optional)<input class="input" name="component" placeholder="com.example.test/androidx.test.runner.AndroidJUnitRunner"></label></div></details>'}
    <button class="btn primary" type="submit">Run tests</button>
    </form><div id="testsResult" aria-live="polite"></div><details id="testsLog" hidden><summary>Test log</summary><pre class="log"></pre></details>`;
  const form = $("#testsForm", el), display = $("#testsResult", el), log = $("#testsLog", el);
  const button = $("button", form);
  let submitting = false, revision = 0, resultKey;
  const refresh = async () => {
    const version = ++revision;
    const {result, job} = await api(path);
    if (!display.isConnected || version !== revision) return;
    const d = current(), running = job?.state === "running";
    form.hidden = !d.can_drive || d.session.state !== "ready";
    button.disabled = submitting || running;
    const error = job?.state === "failed" ? job.error : result?.error;
    const key = JSON.stringify([result?.id, error, running]);
    if (key !== resultKey) {
      resultKey = key;
      const file = name => `${path}/${encodeURIComponent(result.id)}/${encodeURIComponent(name)}`;
      display.innerHTML = `${running ? '<p role="status">Running tests…</p>' : ""}${error ? `<p class="bad">${esc(error)}</p>` : ""}
        ${result ? `<p><b>${esc(result.passed)} passed · ${esc(result.failed)} failed · ${esc(result.skipped)} skipped</b> · ${esc(dur(result.duration_ms))}</p>
        ${result.log_truncated ? '<p class="muted">The test log reached its size limit.</p>' : ""}
        ${result.partial ? '<p class="muted">The run stopped early: these are the tests that had finished, read from its log.</p>' : ""}
        ${result.junit ? `<a class="btn sm" href="${file(result.junit)}" download>JUnit XML</a>` : ""}
        <div class="list">${result.failures.map(f => `<div class="field"><b>${esc([f.class, f.test].filter(Boolean).join("."))}</b>
          ${f.file ? `<div class="muted small">${esc(f.file)}${f.line ? ":" + esc(f.line) : ""}</div>` : ""}
          <div style="white-space:pre-wrap;overflow-wrap:anywhere">${esc(f.message)}</div></div>`).join("")}</div>
        ${(result.screenshots || []).map((name, i) => `<a class="btn sm" href="${file(name)}" target="_blank" rel="noopener">Screenshot ${i + 1}</a>`).join(" ")}`
        : !running && !error ? '<p class="muted">No test runs yet.</p>' : ""}`;
    }
    const content = (job?.log || []).join("\n");
    $("pre", log).textContent = content;
    log.hidden = !content && !result?.log;
    let full = $(".test-full-log", log);
    if (full) full.remove();
    if (!running && result?.log) {
      full = document.createElement("a");
      full.className = "test-full-log btn sm";
      full.href = `/api/sessions/${encodeURIComponent(id)}/files/logs/${encodeURIComponent(result.log)}`;
      full.textContent = "Open saved log";
      log.appendChild(full);
    }
  };
  form.onsubmit = async e => {
    e.preventDefault();
    if (button.disabled) return;
    submitting = button.disabled = true;
    try {
      await api(path, {method: "POST", body: Object.fromEntries(new FormData(form))});
    } catch (e) { toast(e.message, "bad"); }
    finally {
      submitting = false;
      await refresh().catch(e => toast(e.message, "bad"));
    }
  };
  paneEvery(R(), refresh);
}
