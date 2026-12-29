"use strict";
// Side by side: two running devices' live screens next to each other, and one recorded test on both at the same time,
// compared step by step (POST /api/together). #/together/<session>/<session>.

const platformName = s => s.backend === "android" ? "Android" : "iOS";
const pickName = s => `${platformName(s)} · ${simTitle(s)} · ${s.device}`;

// togetherPair is the two devices the page shows: the address's, else an iPhone and an Android device where there are.
function togetherPair(list, parts) {
  const named = parts.map(id => list.find(s => s.id === id)).filter(Boolean);
  const first = named[0] || list.find(s => platformName(s) === "iOS") || list[0];
  const rest = list.filter(s => s !== first);
  return [first, named.find(s => s !== first) || rest.find(s => platformName(s) !== platformName(first)) || rest[0]];
}

// togetherTable shows every step with what each device made of it; a step they did not agree on is marked.
function togetherTable(steps, devices) {
  const cell = (d, i) => {
    const r = d?.results[i];
    if (!r) return d?.state === "running" && d.results.length === i ? '<span class="spin"></span>' : '<span class="faint">–</span>';
    return r.ok ? `<span class="ok-text">✓</span> ${esc(dur(r.ms))}` : `<span class="bad-text">✗ failed</span>`;
  };
  return `<table class="together"><thead><tr><th>Step</th>${devices.map(d => `<th>${esc(d ? d.name : "")}</th>`).join("")}</tr></thead><tbody>${steps.map((st, i) => {
    const done = devices.map(d => d?.results[i]).filter(Boolean), differs = done.some(r => r.ok) && done.some(r => !r.ok);
    return `<tr${differs ? ' class="differs"' : ""}><td>${st.step}. ${esc(st.what)}</td>${devices.map(d => `<td>${cell(d, i)}</td>`).join("")}</tr>`;
  }).join("")}</tbody></table>`;
}

// togetherVerdict says how the run went, and for each device that failed: where, why, and the screen at that moment.
function togetherVerdict(devices, again) {
  const known = devices.filter(Boolean);
  if (known.some(d => d.state === "running")) return '<p role="status"><span class="spin"></span> Running on ' + known.filter(d => d.state === "running").map(d => esc(d.name)).join(" and ") + "…</p>";
  if (known.length && known.every(d => d.state === "passed")) return `<div class="banner" role="status">${ic("check")}<b>Passed on ${known.map(d => esc(d.name)).join(" and ")}</b></div>`;
  return known.filter(d => d.state === "failed").map(d => {
    const shot = String(d.failed?.screenshot?.url || ""), [error, ...rest] = String(d.failed?.error || "").split("\n");
    const more = rest.join("\n").trim() + (d.failed?.before ? `${rest.length ? "\n\n" : ""}The step before it answered:\n${d.failed.before}` : "");
    return `<div class="banner bad stopped" role="status">${ic("warn")}<div><b>${esc(d.name)} stopped at step ${esc(d.failed?.step)}</b><div>${esc(error)}</div>
      ${shot.startsWith("/api/sessions/") ? `<a href="${esc(shot)}" target="_blank" rel="noopener">What its screen showed</a>` : ""}
      ${more ? `<details><summary>Details</summary><pre class="log">${esc(more)}</pre></details>` : ""}
      ${again ? `<button class="btn sm" type="button" data-again="${esc(d.session)}">Run again on ${esc(d.name)}</button>` : ""}</div></div>`;
  }).join("");
}

// askVars asks for the values of a script's variables (what was typed as a secret is never in the script itself).
const askVars = names => new Promise(done => {
  if (!names?.length) return done({});
  let vars = null;
  formDialog({title: "Values for this test", ok: "Run", onClose: () => done(vars), body: '<p class="muted small" style="margin-bottom:10px">The recording leaves out what was typed into these. They are not saved.</p>' +
    names.map(n => field(n, `<input class="input" name="${esc(n)}" type="${/PASS|SECRET|TOKEN|PIN|KEY/.test(n) ? "password" : "text"}" autocomplete="off">`)).join(""),
  submit: async f => { vars = Object.fromEntries(names.map(n => [n, f.elements[n].value])); }});
});

async function together(parts) {
  const el = $("#page"), list = (await api("/api/sessions?live=1")).filter(s => s.state === "ready");
  if (list.length < 2) {
    el.innerHTML = `<div class="page">${phead("Side by side", {back: ["#/devices", "Devices"]})}<div class="list">${empty("Two running devices are needed", "Open an iPhone and an Android device, for example.", '<a class="btn primary" href="#/devices" style="margin-top:12px">Devices</a>')}</div></div>`;
    return;
  }
  const pair = togetherPair(list, parts), ids = pair.map(s => s.id);
  // "iOS" and "Android"; two of one platform go by their place
  const names = platformName(pair[0]) === platformName(pair[1]) ? ["Left", "Right"] : pair.map(platformName);
  const drive = pair.every(s => s.can_drive);
  el.innerHTML = `<div id="simHead"><div class="simhead"><a class="btn ghost icon" href="#/devices" aria-label="Back to Devices">${ic("back")}</a><div class="t"><b>Side by side</b><span>Two live screens, and one test on both</span></div></div></div>
    <div class="simbody pair">${pair.map((s, i) => `<section class="pairside" aria-label="${esc(names[i])}"><div class="pairhead"><select class="input" data-side="${i}" aria-label="${i ? "Right" : "Left"} device">${list.map(o => `<option value="${esc(o.id)}"${o === s ? " selected" : ""}>${esc(pickName(o))}</option>`).join("")}</select><a class="btn ghost icon" href="#/devices/${esc(encodeURIComponent(s.id))}" title="Open this device's page" aria-label="Open this device's page">${ic("ext")}</a></div>
      <div class="stage" data-stage="${i}"><div class="center" data-wait style="text-align:center"><span class="spin"></span></div></div></section>`).join("")}
    <div class="simside"><div class="pane"><h2>Same test on both</h2><p class="muted small" style="margin:4px 0 12px">Use one device through an agent or its Inspect tab: every tap is recorded. Then run those steps on both at the same time.</p>
      <form id="pairForm">${field("Test", `<select class="input" name="source">${pair.map((s, i) => `<option value="${esc(s.id)}">What was done on ${esc(names[i])}</option>`).join("")}<option value="file">A Graftdeck replay file…</option></select>`)}
      <input class="input" type="file" name="file" accept=".json,application/json" aria-label="Replay file" hidden>
      <button class="btn primary" ${drive ? "" : "disabled"}>${ic("play")}Run on both</button>${drive ? "" : '<p class="muted small">You can watch these devices; running a test needs both to be yours to use.</p>'}</form>
      <div id="pairResult" aria-live="polite" style="margin-top:14px"></div></div></div></div>`;
  const stop = pair.map((s, i) => liveScreen($(`[data-stage="${i}"]`, el), s.id, s.device));
  onLeave(() => stop.forEach(f => f()));
  $$("[data-side]", el).forEach(sel => sel.onchange = () => {
    const next = [...ids], i = Number(sel.dataset.side);
    if (sel.value === ids[1 - i]) next.reverse(); else next[i] = sel.value;
    go("#/together/" + next.map(encodeURIComponent).join("/"));
  });

  const form = $("#pairForm", el), button = $("button", form), out = $("#pairResult", el), runs = new Map();
  let steps = [], last = null, busy = false;
  const draw = () => {
    const devices = ids.map((id, i) => runs.has(id) ? {...runs.get(id), name: names[i]} : null);
    button.disabled = busy || !drive;
    out.innerHTML = steps.length ? togetherVerdict(devices, !busy && last) + togetherTable(steps, devices) : "";
    $$("[data-again]", out).forEach(b => b.onclick = () => run([b.dataset.again], last));
  };
  // a run of one device alone (again) keeps the other's results from the run before
  const show = result => { steps = result.steps; result.devices.forEach(d => runs.set(d.session, d)); draw(); };
  const follow = async job => {
    busy = true;
    try {
      while (form.isConnected) {
        job = await api("/api/jobs/" + encodeURIComponent(job.id));
        if (job.result && form.isConnected) show(job.result);
        if (job.state !== "running") break;
        await new Promise(r => setTimeout(r, 700));
      }
    } finally { busy = false; draw(); }
  };
  const run = async (sessions, test) => {
    if (busy) return;
    busy = true; button.disabled = true;
    try {
      const job = await api("/api/together", {method: "POST", body: {sessions, script: test.script, vars: test.vars}});
      last = test;
      if (sessions.length > 1) runs.clear();
      await follow(job);
    } catch (e) {
      busy = false; draw();
      out.insertAdjacentHTML("afterbegin", `<div class="banner bad" role="alert">${ic("warn")}<span style="white-space:pre-wrap;overflow-wrap:anywhere">${esc(e.message)}</span></div>`);
    }
  };
  form.elements.source.onchange = () => { form.elements.file.hidden = form.elements.source.value !== "file"; };
  form.onsubmit = async e => {
    e.preventDefault();
    try {
      const source = form.elements.source.value, file = form.elements.file.files[0];
      if (source === "file" && !file) throw new Error("Choose a replay file: Inspect › Export as test › Graftdeck makes one.");
      const script = source === "file" ? JSON.parse(await file.text()) : await api(`/api/sessions/${encodeURIComponent(source)}/test-export?format=graftdeck`);
      const vars = await askVars(script.vars);
      if (vars) run([...ids], {script, vars});
    } catch (e) { toast(e.message, "bad"); }
  };
  // the last run of these two, also after the page was left: the newest first, an older one only for a device it lacks
  const jobs = (await api("/api/jobs")).filter(j => j.kind === "together").slice(0, 8);
  for (const j of jobs) {
    if (!form.isConnected || busy || ids.every(id => runs.has(id))) return;
    const job = await api("/api/jobs/" + encodeURIComponent(j.id)), r = job.result;
    if (!r?.devices.every(d => ids.includes(d.session)) || steps.length && JSON.stringify(r.steps) !== JSON.stringify(steps)) continue;
    if (job.state === "running") { await follow(job); continue; }
    steps = r.steps;
    r.devices.forEach(d => { if (!runs.has(d.session)) runs.set(d.session, d); });
    draw();
  }
}
page("together", {title: "Side by side", perm: "view", render(parts) { return together(parts); }});
