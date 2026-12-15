"use strict";
const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");

const script = name => fs.readFileSync(`${__dirname}/web/js/${name}.js`, "utf8");

function decodeEntities(s) {
  return String(s ?? "")
    .replaceAll("&quot;", '"')
    .replaceAll("&#39;", "'")
    .replaceAll("&lt;", "<")
    .replaceAll("&gt;", ">")
    .replaceAll("&amp;", "&");
}

function parseAttrs(raw) {
  const attrs = {};
  const dataset = {};
  const classes = new Set();
  for (const [, name, val] of raw.matchAll(/\b([a-zA-Z0-9_-]+)(?:="([^"]*)")?/g)) {
    const v = val === undefined ? "" : decodeEntities(val);
    attrs[name] = v;
    if (name === "class") {
      for (const c of v.split(/\s+/).filter(Boolean)) classes.add(c);
    } else if (name.startsWith("data-")) {
      const key = name.slice(5).replace(/-([a-z])/g, (_, c) => c.toUpperCase());
      dataset[key] = v;
    }
  }
  return {attrs, dataset, classes};
}

function matchesSelector(node, sel) {
  const s = sel.trim();
  if (s.startsWith("#")) return node.attrs.id === s.slice(1);
  const attrEq = /^\[([a-zA-Z0-9_-]+)="([^"]*)"\]$/.exec(s);
  if (attrEq) return Object.hasOwn(node.attrs, attrEq[1]) && node.attrs[attrEq[1]] === attrEq[2];
  const attrHas = /^\[([a-zA-Z0-9_-]+)\]$/.exec(s);
  if (attrHas) return Object.hasOwn(node.attrs, attrHas[1]);
  return false;
}

const VOID_TAGS = new Set(["input", "br", "hr", "img", "meta", "link"]);

function fakeEl(tag = "div", parsed = null) {
  const {attrs = {}, dataset = {}, classes = new Set()} = parsed || {};
  const node = {
    tagName: tag.toUpperCase(),
    isConnected: true,
    attrs: {...attrs},
    dataset: {...dataset},
    hidden: Object.hasOwn(attrs, "hidden"),
    disabled: Object.hasOwn(attrs, "disabled"),
    checked: Object.hasOwn(attrs, "checked"),
    value: attrs.value || "",
    _text: "",
    focused: false,
    _innerHTML: "",
    _children: [],
    get textContent() {
      return node._text + node._children.map(c => c.textContent).join("");
    },
    set textContent(v) {
      node._text = String(v ?? "");
      node._children = [];
      node._innerHTML = "";
    },
    classList: {
      add(c) { classes.add(c); },
      remove(c) { classes.delete(c); },
      contains(c) { return classes.has(c); },
      toggle(c, force) {
        const on = force === undefined ? !classes.has(c) : Boolean(force);
        if (on) classes.add(c); else classes.delete(c);
        return on;
      },
    },
    focus() { node.focused = true; },
    setAttribute(k, v) {
      node.attrs[k] = String(v);
      if (k === "hidden") node.hidden = true;
      if (k === "disabled") node.disabled = true;
    },
    getAttribute(k) { return Object.hasOwn(node.attrs, k) ? node.attrs[k] : null; },
    removeAttribute(k) {
      delete node.attrs[k];
      if (k === "hidden") node.hidden = false;
      if (k === "disabled") node.disabled = false;
    },
    querySelectorAll(sel) {
      const parts = sel.split(",").map(p => p.trim()).filter(Boolean);
      const out = [];
      const walk = cur => {
        for (const ch of cur._children) {
          if (parts.some(p => matchesSelector(ch, p))) out.push(ch);
          walk(ch);
        }
      };
      walk(node);
      return out;
    },
    querySelector(sel) {
      return node.querySelectorAll(sel)[0] || null;
    },
  };

  Object.defineProperty(node, "innerHTML", {
    get() { return node._innerHTML; },
    set(html) {
      node._innerHTML = String(html ?? "");
      node._text = "";
      node._children = [];
      const stack = [node];
      const starts = [0];
      const tokenRe = /<\/([a-z][a-z0-9]*)\s*>|<([a-z][a-z0-9]*)\b([^>]*)>|([^<]+)/gi;
      for (const m of node._innerHTML.matchAll(tokenRe)) {
        const [, closeTag, openTag, rawAttrs, text] = m;
        if (closeTag) {
          const upper = closeTag.toUpperCase();
          for (let i = stack.length - 1; i > 0; i--) {
            if (stack[i].tagName === upper) {
              stack[i]._innerHTML = node._innerHTML.slice(starts[i], m.index);
              stack.length = i;
              starts.length = i;
              break;
            }
          }
        } else if (openTag) {
          const p = parseAttrs(rawAttrs || "");
          const child = fakeEl(openTag, p);
          stack[stack.length - 1]._children.push(child);
          const selfClosing = /\/\s*$/.test(rawAttrs || "") || VOID_TAGS.has(openTag.toLowerCase());
          if (!selfClosing) {
            stack.push(child);
            starts.push(m.index + m[0].length);
          }
        } else if (text) {
          const cur = stack[stack.length - 1];
          const decoded = decodeEntities(text);
          if (cur.tagName === "TEXTAREA") cur.value += decoded;
          cur._text += decoded;
        }
      }
    },
  });
  return node;
}

function createEnv(apiHandler, {now = Date.parse("2026-12-15T10:00:00Z")} = {}) {
  const calls = [];
  const toasts = [];
  const dialogs = [];
  const timers = new Map();
  let nextTimer = 1;
  let currentNow = now;

  class FakeDate extends Date {
    constructor(...args) {
      if (args.length === 0) super(currentNow);
      else super(...args);
    }
    static now() { return currentNow; }
  }

  const docNodes = {"#meBtn": fakeEl("button")};
  const ui = {
    Date: FakeDate,
    TextEncoder,
    TextDecoder,
    btoa,
    atob,
    URLSearchParams,
    document: {
      addEventListener() {},
      removeEventListener() {},
      documentElement: {dataset: {}, classList: {remove() {}}},
      querySelector: sel => docNodes[sel] || null,
      querySelectorAll: () => [],
    },
    addEventListener() {},
    removeEventListener() {},
    setTimeout(fn, ms) {
      const id = nextTimer++;
      timers.set(id, {id, fn, ms});
      return id;
    },
    clearTimeout(id) { timers.delete(id); },
    setInterval() { return 0; },
    clearInterval() {},
    _api(path, opts) {
      const method = opts?.method || "GET";
      const body = opts?.body !== undefined ? structuredClone(opts.body) : undefined;
      calls.push({method, path, body});
      return apiHandler(method, path, body);
    },
    _toast(msg, kind = "") { toasts.push({msg, kind}); },
    _openDialog(opts) {
      const el = fakeEl("div");
      el.innerHTML = opts.body || "";
      const dlg = {
        opts,
        el,
        closed: false,
        close() {
          if (dlg.closed) return;
          dlg.closed = true;
          if (opts.onClose) opts.onClose();
        },
      };
      dialogs.push(dlg);
      return dlg;
    },
  };
  vm.createContext(ui);
  for (const name of ["core", "inspector", "nfc"]) {
    vm.runInContext(script(name), ui, {filename: `${name}.js`});
  }
  timers.clear();
  vm.runInContext(
    "api = async (p, o) => _api(p, o); toast = (m, k) => _toast(m, k); openDialog = o => _openDialog(o);",
    ui,
  );

  return {
    ui,
    calls,
    toasts,
    dialogs,
    timers,
    get leaveHandlers() { return vm.runInContext("S.leave", ui); },
    advanceTime(ms) { currentNow += ms; },
    setNow(ts) { currentNow = typeof ts === "string" ? Date.parse(ts) : ts; },
    async fireTimersByDelay(ms) {
      const due = [...timers.values()].filter(t => t.ms === ms);
      for (const t of due) {
        if (!timers.has(t.id)) continue;
        timers.delete(t.id);
        await t.fn();
      }
      return due.length;
    },
  };
}

function cuttlefishStatus(overrides = {}) {
  return {
    engine: "cuttlefish",
    supported: {tag: true, apdu: true, tag_io: true},
    note: "Cuttlefish Casimir RF peer: full Type 4 NDEF tags, writes and HCE APDUs.",
    tag: null,
    events: [],
    writes: [],
    ...overrides,
  };
}

function emulatorStatus(overrides = {}) {
  return {
    engine: "emulator",
    supported: {tag: true, apdu: false, tag_io: false},
    note: "Emulator helper delivers NDEF intents; tag I/O needs graftdeck-nfc, APDUs need Cuttlefish.",
    tag: null,
    events: [],
    writes: [],
    ...overrides,
  };
}

function physicalStatus(overrides = {}) {
  return {
    engine: "physical",
    supported: {tag: false, apdu: false, tag_io: false},
    note: "Simulated NFC is unavailable on physical phones. Use Cuttlefish or Android Emulator.",
    tag: null,
    events: [],
    writes: [],
    ...overrides,
  };
}

test("NFC button, binding, mounting and device page toolbar enforce Android-only and control permission", async () => {
  const env = createEnv((method, path) => {
    assert.equal(`${method} ${path}`, "GET /api/sessions/and1/nfc");
    return cuttlefishStatus();
  });

  const androidDriver = {session: {id: "and1", backend: "android", state: "ready", device: "Pixel 8"}, can_drive: true};
  const androidViewer = {session: {id: "and1", backend: "android", state: "ready", device: "Pixel 8"}, can_drive: false};
  const androidClosed = {session: {id: "and1", backend: "android", state: "closed", device: "Pixel 8"}, can_drive: true};
  const iosDriver = {session: {id: "ios1", backend: "x86sim", state: "ready", device: "iPhone 16"}, can_drive: true};
  const xnuDriver = {session: {id: "ios2", backend: "xnulinux", state: "ready", device: "iPhone 16"}, can_drive: true};

  // Viewer, closed session and iOS sessions never show the NFC button or open NFC.
  assert.equal(env.ui.nfcButton(androidViewer), "");
  assert.equal(env.ui.nfcButton(androidClosed), "");
  assert.equal(env.ui.nfcButton(iosDriver), "");
  assert.equal(env.ui.nfcButton(xnuDriver), "");
  assert.equal(env.ui.openNfc("and1", androidViewer), null);
  assert.equal(env.ui.openNfc("ios1", iosDriver), null);

  for (const session of [androidViewer, iosDriver]) {
    const btn = fakeEl("button");
    env.ui.bindNfc(session.session.id, session, btn);
    assert.equal(btn.onclick, undefined);
  }

  // Direct mountNfc calls for viewer or iOS render clear messages and make zero API calls.
  const viewerEl = fakeEl("div");
  await env.ui.mountNfc("and1", androidViewer, viewerEl).ready;
  assert.match(viewerEl.innerHTML, /NFC needs control of the session/);
  assert.equal(viewerEl.querySelector('[data-test="nfc-no-control"]') !== null, true);

  const iosEl = fakeEl("div");
  await env.ui.mountNfc("ios1", iosDriver, iosEl).ready;
  assert.match(iosEl.innerHTML, /NFC on iPhones comes later/);
  assert.equal(iosEl.querySelector('[data-test="nfc-ios"]') !== null, true);
  assert.deepEqual(env.calls, []);

  // Android session with control renders the toolbar button and opens the dialog on click.
  const html = env.ui.nfcButton(androidDriver);
  assert.match(html, /id="aNfc"/);
  assert.match(html, /data-test="nfc-button"/);
  assert.match(html, /aria-haspopup="dialog"/);
  assert.match(html, /<svg[\s\S]*NFC/);

  const btn = fakeEl("button");
  env.ui.bindNfc("and1", androidDriver, btn);
  assert.equal(typeof btn.onclick, "function");
  btn.onclick();
  assert.equal(env.dialogs.length, 1);
  assert.equal(env.dialogs[0].opts.title, "NFC");
  await env.calls.length;
  assert.deepEqual(env.calls, [{method: "GET", path: "/api/sessions/and1/nfc", body: undefined}]);

  // Verify simulators.js simOne includes #aNfc on Android ready+can_drive and omits it on iOS.
  for (const [backend, expectNfc] of [["android", true], ["x86sim", false]]) {
    const nodes = Object.fromEntries(["page", "simHead", "simPreparing", "simStage", "simUnmax", "simPane", "aNfc", "aBiometric"].map(id => ["#" + id, {}]));
    nodes["#page"].addEventListener = () => {};
    const simUi = {
      document: {}, S: {timers: []}, page() {}, onLeave() {}, every() {}, $: sel => nodes[sel], $$: () => [],
      esc: x => String(x ?? ""), ic: String, chip: String, tag: String, ago: String, dt: () => "", can: () => false,
      conn: assert.ifError, R: () => 1, setInterval: () => 0,
      api: async () => ({session: {id: "s1", state: "ready", backend, device: "Phone"}, can_drive: true, caps: {live: true}}),
    };
    vm.runInNewContext(script("simulators"), simUi);
    vm.runInNewContext(script("inspector"), simUi);
    vm.runInNewContext(script("nfc"), simUi);
    simUi.liveScreen = () => () => {};
    await simUi.simOne("s1", "info");
    assert.equal(/id="aNfc"/.test(nodes["#simHead"].innerHTML), expectNfc, `backend=${backend}`);
    assert.match(nodes["#simHead"].innerHTML, /id="aBiometric"/);
  }
});

test("NFC menu renders capabilities, notes and sections appropriately per engine", async () => {
  // 1. Cuttlefish: tag, tag_io and apdu all enabled.
  {
    const env = createEnv(() => cuttlefishStatus());
    const el = fakeEl("div");
    await env.ui.mountNfc("c1", {session: {backend: "android"}, can_drive: true}, el).ready;

    assert.equal(el.querySelector('[data-test="nfc-engine"]').textContent, "Cuttlefish");
    assert.match(el.querySelector('[data-test="nfc-note"]').textContent, /Cuttlefish Casimir RF peer/);
    assert.equal(el.querySelector('[data-test="nfc-cap-tag"]').dataset.supported, "true");
    assert.equal(el.querySelector('[data-test="nfc-cap-tag-io"]').dataset.supported, "true");
    assert.equal(el.querySelector('[data-test="nfc-cap-apdu"]').dataset.supported, "true");
    assert.ok(el.querySelector("#nfcTagForm"), "Cuttlefish shows Present a tag");
    assert.ok(el.querySelector("#nfcApduForm"), "Cuttlefish shows Send APDUs");
    assert.equal(el.querySelector('[data-test="nfc-tag-io-note"]'), null);
    assert.equal(el.querySelector('[data-test="nfc-apdu-unavailable"]'), null);
  }

  // 2. Emulator: tag enabled, tag_io & apdu unavailable with reasons; Send APDUs hidden.
  {
    const env = createEnv(() => emulatorStatus());
    const el = fakeEl("div");
    await env.ui.mountNfc("e1", {session: {backend: "android"}, can_drive: true}, el).ready;

    assert.equal(el.querySelector('[data-test="nfc-engine"]').textContent, "Emulator");
    assert.match(el.querySelector('[data-test="nfc-note"]').textContent, /Emulator helper/);
    assert.equal(el.querySelector('[data-test="nfc-cap-tag"]').dataset.supported, "true");
    assert.equal(el.querySelector('[data-test="nfc-cap-tag-io"]').dataset.supported, "false");
    assert.equal(el.querySelector('[data-test="nfc-cap-apdu"]').dataset.supported, "false");
    assert.ok(el.querySelector("#nfcTagForm"), "Emulator shows Present a tag");
    assert.ok(el.querySelector('[data-test="nfc-tag-io-note"]'), "Emulator explains tag I/O limitation");
    assert.equal(el.querySelector("#nfcApduForm"), null, "Emulator hides Send APDUs form");
    assert.match(el.querySelector('[data-test="nfc-apdu-unavailable"]').textContent, /Cuttlefish/);
  }

  // 3. Physical phone: nothing supported; both forms hidden with reason.
  {
    const env = createEnv(() => physicalStatus());
    const el = fakeEl("div");
    await env.ui.mountNfc("p1", {session: {backend: "android"}, can_drive: true}, el).ready;

    assert.equal(el.querySelector('[data-test="nfc-engine"]').textContent, "Physical phone");
    assert.equal(el.querySelector('[data-test="nfc-cap-tag"]').dataset.supported, "false");
    assert.equal(el.querySelector('[data-test="nfc-cap-tag-io"]').dataset.supported, "false");
    assert.equal(el.querySelector('[data-test="nfc-cap-apdu"]').dataset.supported, "false");
    assert.equal(el.querySelector("#nfcTagForm"), null);
    assert.equal(el.querySelector("#nfcApduForm"), null);
    assert.match(el.querySelector('[data-test="nfc-tag-unavailable"]').textContent, /unavailable on physical phones/i);
  }

  // 4. x86sim response fallback: shows "NFC on iPhones comes later." and hides forms.
  {
    const env = createEnv(() => ({
      engine: "x86sim",
      supported: {tag: false, apdu: false, tag_io: false},
      note: "",
      tag: null,
      events: [],
      writes: [],
    }));
    const el = fakeEl("div");
    await env.ui.mountNfc("x1", {session: {backend: "android"}, can_drive: true}, el).ready;

    assert.equal(el.querySelector("#nfcTagForm"), null);
    assert.equal(el.querySelector("#nfcApduForm"), null);
    assert.match(el.querySelector('[data-test="nfc-tag-unavailable"]').textContent, /NFC on iPhones comes later/);
  }
});

test("Present and Remove tag send exact contract bodies, render newest-first events and decoded writes", async () => {
  const presentedAt = "2026-12-15T10:00:00Z";
  const expiresAt = "2026-12-15T10:02:00Z";
  let serverState = cuttlefishStatus();

  const env = createEnv((method, path, body) => {
    if (method === "GET" && path === "/api/sessions/a%20b/nfc") return structuredClone(serverState);
    if (method === "POST" && path === "/api/sessions/a%20b/nfc/tag") {
      serverState = cuttlefishStatus({
        tag: {
          id: "n1734251234-7",
          uid: body.tag.uid || "04112233445566",
          ndef: body.tag.ndef,
          writable: body.tag.writable,
          presented_at: presentedAt,
          expires_at: expiresAt,
        },
        events: [
          {time: "2026-12-15T10:00:01Z", event: "delivered", package: "dev.graftdeck.hellonfc", activity: ".MainActivity", action: "android.nfc.action.NDEF_DISCOVERED"},
          {time: "2026-12-15T10:00:02Z", event: "read", bytes: 42},
          {time: "2026-12-15T10:00:04Z", event: "write", bytes: 18, ndef: [{kind: "text", text: "written", lang: "en"}]},
          {time: "2026-12-15T10:00:05Z", event: "error", error: "transient RF glitch"},
        ],
        writes: [
          {time: "2026-12-15T10:00:03Z", ndef: [{kind: "mime", mime: "application/json", data_base64: "e30="}]},
          {time: "2026-12-15T10:00:04Z", ndef: [
            {kind: "text", text: "hello back", lang: "en"},
            {kind: "external", type: "example.com:item", data_base64: "AQI="},
          ]},
        ],
      });
      return structuredClone(serverState);
    }
    if (method === "DELETE" && path === "/api/sessions/a%20b/nfc/tag") {
      serverState = cuttlefishStatus({tag: null, events: serverState.events, writes: serverState.writes});
      return structuredClone(serverState);
    }
    assert.fail(`unexpected API call: ${method} ${path}`);
  });

  const el = fakeEl("div");
  const ctrl = env.ui.mountNfc("a b", {session: {backend: "android", stats: {app: "dev.graftdeck.hellonfc"}}, can_drive: true}, el);
  await ctrl.ready;

  // Initially no active tag -> Remove button disabled.
  assert.equal(el.querySelector("#nfcRemove").disabled, true);

  // 1. Present a blank tag (0 records, default seconds=30, default writable=true, optional uid & package omitted).
  await el.querySelector("#nfcTagForm").onsubmit({preventDefault() {}});
  assert.deepEqual(env.calls.at(-1), {
    method: "POST",
    path: "/api/sessions/a%20b/nfc/tag",
    body: {tag: {ndef: [], writable: true}, seconds: 30},
  });
  assert.equal(el.querySelector("#nfcRemove").disabled, false);

  // 2. Add Text, URL, MIME and a throwaway record, remove the throwaway, then submit full tag.
  el.querySelector('[data-test="nfc-add-text"]').onclick();
  el.querySelector('[data-test="nfc-add-uri"]').onclick();
  el.querySelector('[data-test="nfc-add-mime"]').onclick();
  el.querySelector('[data-test="nfc-add-text"]').onclick();
  assert.equal(el.querySelectorAll('[data-test="nfc-record"]').length, 4);

  const rowsBeforeRemove = el.querySelectorAll('[data-test="nfc-record"]');
  rowsBeforeRemove[0].querySelector('[data-test="nfc-record-lang"]').value = "tr";
  rowsBeforeRemove[0].querySelector('[data-test="nfc-record-text"]').value = "merhaba ğ";
  rowsBeforeRemove[1].querySelector('[data-test="nfc-record-uri"]').value = "https://graftdeck.dev/nfc";
  rowsBeforeRemove[2].querySelector('[data-test="nfc-record-mime"]').value = "application/json";
  rowsBeforeRemove[2].querySelector('[data-test="nfc-record-payload"]').value = '{"ok":true,"ch":"ğ"}';
  rowsBeforeRemove[3].querySelector('[data-test="nfc-record-remove"]').onclick();

  assert.equal(el.querySelectorAll('[data-test="nfc-record"]').length, 3);
  assert.equal(el.querySelector("#nfcRecordCount").textContent, "3 / 16");

  el.querySelector("#nfcUid").value = "04:a1:b2:c3:d4:e5:f6";
  el.querySelector("#nfcWritable").checked = false;
  el.querySelector("#nfcSeconds").value = "120";
  el.querySelector("#nfcPackage").value = "dev.graftdeck.hellonfc";

  await el.querySelector("#nfcTagForm").onsubmit({preventDefault() {}});
  const expectedMimeB64 = Buffer.from('{"ok":true,"ch":"ğ"}', "utf8").toString("base64");
  assert.deepEqual(env.calls.at(-1), {
    method: "POST",
    path: "/api/sessions/a%20b/nfc/tag",
    body: {
      tag: {
        uid: "04A1B2C3D4E5F6",
        ndef: [
          {kind: "text", text: "merhaba ğ", lang: "tr"},
          {kind: "uri", uri: "https://graftdeck.dev/nfc"},
          {kind: "mime", mime: "application/json", data_base64: expectedMimeB64},
        ],
        writable: false,
      },
      seconds: 120,
      package: "dev.graftdeck.hellonfc",
    },
  });

  // Active tag card shows UID, read-only badge and countdown (2 min left).
  assert.equal(el.querySelector('[data-test="nfc-active-uid"]').textContent, "04A1B2C3D4E5F6");
  assert.equal(el.querySelector("#nfcCountdown").textContent, "2 min left");
  assert.match(el.querySelector('[data-test="nfc-active-tag"]').innerHTML, /read-only/);

  // Events are ordered newest first (error -> write -> read -> delivered).
  const eventNodes = el.querySelectorAll('[data-test="nfc-event"]');
  assert.deepEqual(eventNodes.map(n => n.dataset.eventKind), ["error", "write", "read", "delivered"]);
  assert.match(eventNodes[0].innerHTML, /transient RF glitch/);
  assert.equal(eventNodes[0].classList.contains("bad"), true);
  assert.match(eventNodes[3].innerHTML, /dev\.graftdeck\.hellonfc[\s\S]*\.MainActivity[\s\S]*NDEF_DISCOVERED/);

  // Decoded writes are newest first and decode both UTF-8 JSON (e30= -> {}) and binary external (AQI= -> 0102).
  const writeNodes = el.querySelectorAll('[data-test="nfc-write"]');
  assert.equal(writeNodes.length, 2);
  assert.match(writeNodes[0].innerHTML, /hello back/);
  assert.match(writeNodes[0].innerHTML, /example\.com:item[\s\S]*0102/);
  assert.match(writeNodes[1].innerHTML, /application\/json[\s\S]*\{\}/);

  // 3. Remove tag calls DELETE and disables Remove button.
  await el.querySelector("#nfcRemove").onclick();
  assert.deepEqual(env.calls.at(-1), {method: "DELETE", path: "/api/sessions/a%20b/nfc/tag", body: undefined});
  assert.equal(el.querySelector('[data-test="nfc-active-tag"]'), null);
  assert.equal(el.querySelector("#nfcRemove").disabled, true);
  assert.equal(env.timers.size, 0, "timers stop after Remove");

  ctrl.cleanup();
});

test("Tag validation enforces contract hex UID lengths, seconds bounds, and NDEF limits", async () => {
  const env = createEnv(() => cuttlefishStatus());
  const {nfcNormalizeUid, nfcValidateAndBuildTag} = env.ui;

  // UID: 4, 7, 10 bytes allowed; everything else rejected.
  assert.equal(nfcNormalizeUid(""), "");
  assert.equal(nfcNormalizeUid("01020304"), "01020304");
  assert.equal(nfcNormalizeUid("04 a1 b2 c3 d4 e5 f6"), "04A1B2C3D4E5F6");
  assert.equal(nfcNormalizeUid("01:02:03:04:05:06:07:08:09:0a"), "0102030405060708090A");
  for (const badUid of ["04A1B", "04G1B2C3", "010203", "0102030405", "0102030405060708090A0B"]) {
    assert.throws(() => nfcNormalizeUid(badUid), /UID must be/);
  }

  // Seconds: 1..300 integers, default 30.
  assert.equal(nfcValidateAndBuildTag({seconds: ""}).seconds, 30);
  assert.equal(nfcValidateAndBuildTag({seconds: 1}).seconds, 1);
  assert.equal(nfcValidateAndBuildTag({seconds: 300}).seconds, 300);
  for (const badSec of [0, -1, 301, "12.5", "abc"]) {
    assert.throws(() => nfcValidateAndBuildTag({seconds: badSec}), /1 to 300/);
  }

  // Package cannot contain whitespace.
  assert.throws(() => nfcValidateAndBuildTag({pkg: "com.example app"}), /Package/);

  // Max 16 records.
  const sixteen = Array.from({length: 16}, () => ({kind: "text", lang: "en", text: "x"}));
  assert.equal(nfcValidateAndBuildTag({records: sixteen}).tag.ndef.length, 16);
  assert.throws(() => nfcValidateAndBuildTag({records: [...sixteen, {kind: "text", lang: "en", text: "x"}]}), /16 NDEF records/);

  // Max 2 KiB URI.
  const uri2k = "https://x.test/" + "a".repeat(2048 - 15);
  assert.equal(nfcValidateAndBuildTag({records: [{kind: "uri", uri: uri2k}]}).tag.ndef[0].uri.length, 2048);
  assert.throws(() => nfcValidateAndBuildTag({records: [{kind: "uri", uri: uri2k + "b"}]}), /2 KiB/);
  assert.throws(() => nfcValidateAndBuildTag({records: [{kind: "uri", uri: "   "}]}), /URL or URI/);

  // IANA language tag up to 8 chars.
  assert.equal(nfcValidateAndBuildTag({records: [{kind: "text", lang: "", text: "hi"}]}).tag.ndef[0].lang, "en");
  assert.equal(nfcValidateAndBuildTag({records: [{kind: "text", lang: "en-US", text: "hi"}]}).tag.ndef[0].lang, "en-US");
  assert.equal(nfcValidateAndBuildTag({records: [{kind: "text", lang: "zh-Hans", text: "hi"}]}).tag.ndef[0].lang, "zh-Hans");
  for (const badLang of ["en-US-123", "en US", "123", "-en"]) {
    assert.throws(() => nfcValidateAndBuildTag({records: [{kind: "text", lang: badLang, text: "hi"}]}), /IANA tag/);
  }

  // MIME type validation.
  assert.throws(() => nfcValidateAndBuildTag({records: [{kind: "mime", mime: "json", payload: "{}"}]}), /MIME type/);
  assert.throws(() => nfcValidateAndBuildTag({records: [{kind: "mime", mime: "", payload: "{}"}]}), /MIME type/);

  // Total 8 KiB payload limit (counting UTF-8 bytes).
  const ok8k = Array.from({length: 4}, () => ({kind: "text", lang: "en", text: "a".repeat(2048)}));
  assert.equal(nfcValidateAndBuildTag({records: ok8k}).tag.ndef.length, 4);
  assert.throws(
    () => nfcValidateAndBuildTag({records: [...ok8k, {kind: "text", lang: "en", text: "ğ"}]}),
    /8 KiB/,
  );

  // Invalid form submission shows inline alert without calling POST /nfc/tag.
  const el = fakeEl("div");
  const ctrl = env.ui.mountNfc("v1", {session: {backend: "android"}, can_drive: true}, el);
  await ctrl.ready;
  el.querySelector("#nfcUid").value = "BADHEX";
  await el.querySelector("#nfcTagForm").onsubmit({preventDefault() {}});
  assert.equal(env.calls.length, 1, "only initial GET ran; invalid form was not posted");
  const tagErr = el.querySelector("#nfcTagErr");
  assert.equal(tagErr.hidden, false);
  assert.match(tagErr.innerHTML, /role="alert"[\s\S]*UID must be valid hex/);

  // UI disables Add buttons once 16 records are added.
  for (let i = 0; i < 16; i++) el.querySelector('[data-test="nfc-add-text"]').onclick();
  assert.equal(el.querySelectorAll('[data-test="nfc-record"]').length, 16);
  assert.equal(el.querySelector('[data-test="nfc-add-text"]').disabled, true);
  assert.equal(el.querySelector('[data-test="nfc-add-uri"]').disabled, true);
  assert.equal(el.querySelector('[data-test="nfc-add-mime"]').disabled, true);
  ctrl.cleanup();
});

test("Send APDUs validates hex and contract limits, loads HelloNFC ping example, and renders responses", async () => {
  const env = createEnv((method, path, body) => {
    if (method === "GET" && path === "/api/sessions/c1/nfc") return cuttlefishStatus();
    if (method === "POST" && path === "/api/sessions/c1/nfc/apdu") {
      assert.deepEqual(body, {apdus: ["00A4040007F04744444E4643", "80010000"]});
      return {
        responses: ["9000", "504F4E479000"],
        status_words: ["9000", "9000"],
      };
    }
    assert.fail(`unexpected API call: ${method} ${path}`);
  });

  // Contract limit checks on nfcParseApdus.
  const {nfcParseApdus} = env.ui;
  assert.deepEqual(Array.from(nfcParseApdus("  00 a4 04 00 \n\n 80:01:00:00 ")), ["00A40400", "80010000"]);
  assert.equal(nfcParseApdus(Array(32).fill("00A40400").join("\n")).length, 32);
  assert.equal(nfcParseApdus("AA".repeat(261))[0].length, 522);
  assert.throws(() => nfcParseApdus("   \n  "), /at least one hex APDU/);
  assert.throws(() => nfcParseApdus(Array(33).fill("00A40400").join("\n")), /At most 32 APDUs/);
  assert.throws(() => nfcParseApdus("00A4040"), /even number/);
  assert.throws(() => nfcParseApdus("ZZ010203"), /valid hex/);
  assert.throws(() => nfcParseApdus("00A404"), /at least 4 bytes/);
  assert.throws(() => nfcParseApdus("AA".repeat(262)), /at most 261 bytes/);

  const el = fakeEl("div");
  const ctrl = env.ui.mountNfc("c1", {session: {backend: "android"}, can_drive: true}, el);
  await ctrl.ready;

  // Invalid APDU shows inline alert without posting.
  const input = el.querySelector("#nfcApduInput");
  input.value = "00A4";
  await el.querySelector("#nfcApduForm").onsubmit({preventDefault() {}});
  assert.equal(env.calls.length, 1);
  assert.equal(el.querySelector("#nfcApduErr").hidden, false);
  assert.match(el.querySelector("#nfcApduErr").innerHTML, /at least 4 bytes/);

  // HelloNFC ping example fills exact two commands and posts them.
  el.querySelector("#nfcApduExample").onclick();
  assert.equal(input.value, "00A4040007F04744444E4643\n80010000");
  assert.equal(el.querySelector("#nfcApduErr").hidden, true);

  await el.querySelector("#nfcApduForm").onsubmit({preventDefault() {}});
  const rows = el.querySelectorAll('[data-test="nfc-apdu-row"]');
  assert.equal(rows.length, 2);
  assert.equal(rows[0].querySelector('[data-test="nfc-apdu-cmd"]').textContent, "00A4040007F04744444E4643");
  assert.equal(rows[0].querySelector('[data-test="nfc-apdu-resp"]').textContent, "9000");
  assert.equal(rows[0].querySelector('[data-test="nfc-apdu-sw"]').textContent, "9000");
  assert.equal(rows[0].querySelector('[data-test="nfc-apdu-sw"]').classList.contains("ok"), true);
  assert.equal(rows[1].querySelector('[data-test="nfc-apdu-resp"]').textContent, "504F4E479000");
  assert.equal(rows[1].querySelector('[data-test="nfc-apdu-ascii"]').textContent, "PONG");
  assert.equal(rows[1].querySelector('[data-test="nfc-apdu-sw"]').textContent, "9000");

  // Non-9000 status words get warn (61xx/62xx/63xx) or bad styling.
  const mixedHTML = env.ui.nfcApduResultsHTML(["80010000", "80020000"], {
    responses: ["6110", "6A82"],
    status_words: ["6110", "6A82"],
  });
  assert.match(mixedHTML, /class="chip warn mono"[^>]*>6110</);
  assert.match(mixedHTML, /class="chip bad mono"[^>]*>6A82</);

  ctrl.cleanup();
});

test("Errors and XSS payloads are escaped and retry/recovery work without losing form state", async () => {
  const xss = '<img src=x onerror=alert(1)>';
  let failGet = true;
  let failPost = true;
  let failApdu = true;

  const env = createEnv((method, path) => {
    if (method === "GET" && path === "/api/sessions/s1/nfc") {
      if (failGet) throw new Error(`NFC backend down ${xss}`);
      return cuttlefishStatus({
        note: `Engine note ${xss}`,
        tag: {
          id: "t1",
          uid: xss,
          ndef: [{kind: "text", lang: "en", text: xss}],
          writable: true,
          presented_at: "2026-12-15T10:00:00Z",
          expires_at: "2026-12-15T10:00:30Z",
        },
        events: [{time: "2026-12-15T10:00:01Z", event: "error", error: xss}],
        writes: [{time: "2026-12-15T10:00:02Z", ndef: [{kind: "uri", uri: xss}]}],
      });
    }
    if (method === "POST" && path === "/api/sessions/s1/nfc/tag") {
      if (failPost) throw new Error(`Present failed ${xss}`);
      return cuttlefishStatus();
    }
    if (method === "POST" && path === "/api/sessions/s1/nfc/apdu") {
      if (failApdu) throw new Error(`APDU failed ${xss}`);
      return {responses: ["9000"], status_words: ["9000"]};
    }
    assert.fail(`unexpected call: ${method} ${path}`);
  });

  const el = fakeEl("div");
  const ctrl = env.ui.mountNfc("s1", {session: {backend: "android"}, can_drive: true}, el);
  await ctrl.ready;

  // Initial GET failure shows escaped error with Retry button.
  assert.equal(el.querySelector("#nfcErr").hidden, false);
  assert.match(el.querySelector("#nfcErr").innerHTML, /role="alert"[\s\S]*&lt;img src=x onerror=alert\(1\)&gt;/);
  assert.doesNotMatch(el.querySelector("#nfcErr").innerHTML, /<img\s+src=x/i);

  // Retry succeeds and escapes all XSS content in note, tag, events and writes.
  failGet = false;
  await el.querySelector("#nfcRetry").onclick();
  assert.equal(el.querySelector("#nfcErr").hidden, true);
  const fullHTML = el.querySelector("#nfcHeader").innerHTML + el.querySelector("#nfcStatus").innerHTML;
  assert.doesNotMatch(fullHTML, /<img\s+src=x/i);
  assert.match(fullHTML, /&lt;img src=x onerror=alert\(1\)&gt;/);

  // POST tag error displays escaped inline alert and preserves user UID input.
  el.querySelector("#nfcUid").value = "01020304";
  await el.querySelector("#nfcTagForm").onsubmit({preventDefault() {}});
  assert.equal(el.querySelector("#nfcTagErr").hidden, false);
  assert.doesNotMatch(el.querySelector("#nfcTagErr").innerHTML, /<img\s+src=x/i);
  assert.match(el.querySelector("#nfcTagErr").innerHTML, /Present failed &lt;img/);
  assert.equal(el.querySelector("#nfcUid").value, "01020304");
  assert.equal(el.querySelector("#nfcPresent").disabled, false);

  // POST APDU error displays escaped inline alert and preserves APDU input.
  el.querySelector("#nfcApduInput").value = "80010000";
  await el.querySelector("#nfcApduForm").onsubmit({preventDefault() {}});
  assert.equal(el.querySelector("#nfcApduErr").hidden, false);
  assert.doesNotMatch(el.querySelector("#nfcApduErr").innerHTML, /<img\s+src=x/i);
  assert.match(el.querySelector("#nfcApduErr").innerHTML, /APDU failed &lt;img/);
  assert.equal(el.querySelector("#nfcApduInput").value, "80010000");
  assert.equal(el.querySelector("#nfcApduSend").disabled, false);

  ctrl.cleanup();
});

test("Status polling refreshes while a tag is presented and stops on close, expiry, or removal", async () => {
  const t0 = Date.parse("2026-12-15T10:00:00Z");
  const expiresAt = new Date(t0 + 10000).toISOString();
  let pollCount = 0;
  let serverState = cuttlefishStatus({
    tag: {
      id: "t1",
      uid: "04A1B2C3D4E5F6",
      ndef: [{kind: "text", lang: "en", text: "hi"}],
      writable: true,
      presented_at: new Date(t0).toISOString(),
      expires_at: expiresAt,
    },
    events: [{time: "2026-12-15T10:00:00Z", event: "delivered", package: "dev.graftdeck.hellonfc"}],
  });
  let holdPollResolve = null;

  const env = createEnv((method, path) => {
    assert.equal(`${method} ${path}`, "GET /api/sessions/p1/nfc");
    pollCount++;
    if (holdPollResolve === "arm") {
      return new Promise(resolve => { holdPollResolve = resolve; });
    }
    return structuredClone(serverState);
  }, {now: t0});

  // 1. Open via openNfc: poll (2000ms) and countdown tick (1000ms) are scheduled.
  const opened = env.ui.openNfc("p1", {session: {backend: "android", state: "ready"}, can_drive: true});
  await opened.ctrl.ready;
  assert.equal(pollCount, 1);
  assert.equal(env.timers.size, 2);

  // User types into UID and APDU inputs; poll refreshes status without clearing user inputs.
  const body = opened.dialog.el;
  body.querySelector("#nfcUid").value = "01020304";
  body.querySelector("#nfcApduInput").value = "80010000";

  serverState.events.push({time: "2026-12-15T10:00:02Z", event: "read", bytes: 12});
  env.advanceTime(2000);
  await env.fireTimersByDelay(2000);
  assert.equal(pollCount, 2);
  assert.equal(body.querySelectorAll('[data-test="nfc-event"]').length, 2);
  assert.equal(body.querySelector("#nfcUid").value, "01020304", "poll must not overwrite form inputs");
  assert.equal(body.querySelector("#nfcApduInput").value, "80010000", "poll must not overwrite APDU input");

  // Countdown tick updates remaining seconds without calling the API.
  env.advanceTime(1000);
  await env.fireTimersByDelay(1000);
  assert.equal(pollCount, 2);
  assert.equal(body.querySelector("#nfcCountdown").textContent, "7 s left");

  // Closing the menu cancels all timers, and an in-flight poll resolving after close does not reschedule.
  holdPollResolve = "arm";
  const inFlight = env.fireTimersByDelay(2000);
  assert.equal(pollCount, 3);
  opened.dialog.close();
  assert.equal(env.timers.size, 0, "closing dialog stops polling and countdown immediately");
  holdPollResolve(structuredClone(serverState));
  await inFlight;
  assert.equal(env.timers.size, 0, "late poll response after close must not reschedule timers");

  // 2. Expiry stops polling and countdown cleanly.
  holdPollResolve = null;
  env.setNow(t0);
  const el2 = fakeEl("div");
  const ctrl2 = env.ui.mountNfc("p1", {session: {backend: "android"}, can_drive: true}, el2);
  await ctrl2.ready;
  assert.equal(env.timers.size, 2);
  env.advanceTime(10000);
  await env.fireTimersByDelay(1000);
  assert.equal(el2.querySelector("#nfcCountdown").textContent, "Expired");
  assert.equal(env.timers.size, 0, "tag expiry stops both countdown and status poll");
  ctrl2.cleanup();

  // 3. Poll returning tag: null stops polling automatically.
  env.setNow(t0);
  const el3 = fakeEl("div");
  const ctrl3 = env.ui.mountNfc("p1", {session: {backend: "android"}, can_drive: true}, el3);
  await ctrl3.ready;
  assert.equal(env.timers.size, 2);
  serverState.tag = null;
  env.advanceTime(2000);
  await env.fireTimersByDelay(2000);
  assert.equal(env.timers.size, 0, "server returning tag: null stops polling");
  assert.equal(el3.querySelector('[data-test="nfc-active-tag"]'), null);
  ctrl3.cleanup();

  // 4. Leaving the page via onLeave closes an open NFC dialog and stops its timers.
  env.setNow(t0);
  serverState.tag = {id: "t2", uid: "01020304", ndef: [], writable: true, presented_at: new Date(t0).toISOString(), expires_at: expiresAt};
  const opened2 = env.ui.openNfc("p1", {session: {backend: "android", state: "ready"}, can_drive: true});
  await opened2.ctrl.ready;
  assert.equal(env.timers.size, 2);
  env.leaveHandlers.at(-1)();
  assert.equal(opened2.dialog.closed, true);
  assert.equal(env.timers.size, 0, "navigating away stops polling");
});

test("Poll stops immediately on 403 or 404 errors", async () => {
  const t0 = Date.parse("2026-12-15T10:00:00Z");
  let step = 0;
  const env = createEnv(() => {
    step++;
    if (step === 1) {
      return cuttlefishStatus({
        tag: {
          id: "t1",
          uid: "01020304",
          ndef: [],
          writable: true,
          presented_at: new Date(t0).toISOString(),
          expires_at: new Date(t0 + 30000).toISOString(),
        },
      });
    }
    const err = new Error("session closed");
    err.status = 404;
    throw err;
  }, {now: t0});

  const el = fakeEl("div");
  const ctrl = env.ui.mountNfc("gone", {session: {backend: "android"}, can_drive: true}, el);
  await ctrl.ready;
  assert.equal(env.timers.size, 2);

  env.advanceTime(2000);
  await env.fireTimersByDelay(2000);
  assert.equal(env.timers.size, 0, "404 poll stops polling");
  assert.equal(el.querySelector("#nfcErr").hidden, false);
  assert.match(el.querySelector("#nfcErr").innerHTML, /session closed/);
  ctrl.cleanup();
});
