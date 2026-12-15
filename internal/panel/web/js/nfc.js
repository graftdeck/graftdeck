"use strict";
// Android NFC menu on the device page: status & capabilities per engine, Present/Remove NDEF tag,
// live status polling with expiry countdown, events and decoded writes, and Cuttlefish APDU sender.

const NFC_MAX_RECORDS = 16;
const NFC_MAX_PAYLOAD_BYTES = 8192;
const NFC_MAX_URI_BYTES = 2048;
const NFC_MAX_LANG_LEN = 8;
const NFC_MIN_SECONDS = 1;
const NFC_MAX_SECONDS = 300;
const NFC_DEFAULT_SECONDS = 30;
const NFC_MIN_APDUS = 1;
const NFC_MAX_APDUS = 32;
const NFC_MIN_APDU_BYTES = 4;
const NFC_MAX_APDU_BYTES = 261;
const NFC_POLL_MS = 2000;
const NFC_TICK_MS = 1000;
const NFC_HELLO_EXAMPLE = "00A4040007F04744444E4643\n80010000";

const NFC_ENGINE_LABELS = {
  cuttlefish: "Cuttlefish",
  emulator: "Emulator",
  physical: "Physical phone",
  x86sim: "iOS Simulator",
};

let activeNfcDialog = null;

// ---------- encoding & validation helpers ----------

function nfcUtf8Bytes(str) {
  return new TextEncoder().encode(String(str ?? ""));
}

function nfcUtf8ToBase64(str) {
  const bytes = nfcUtf8Bytes(str);
  let bin = "";
  for (let i = 0; i < bytes.length; i++) bin += String.fromCharCode(bytes[i]);
  return btoa(bin);
}

function nfcDecodeBase64(b64) {
  const s = String(b64 ?? "");
  if (!s) return {text: "", hex: "", binary: false};
  try {
    const bin = atob(s);
    const bytes = new Uint8Array(bin.length);
    for (let i = 0; i < bin.length; i++) bytes[i] = bin.charCodeAt(i);
    let hex = "";
    for (let i = 0; i < bytes.length; i++) hex += bytes[i].toString(16).padStart(2, "0").toUpperCase();
    try {
      const text = new TextDecoder("utf-8", {fatal: true}).decode(bytes);
      if (!/[\x00-\x08\x0b\x0c\x0e-\x1f\x7f]/.test(text)) {
        return {text, hex, binary: false};
      }
    } catch (e) {}
    return {text: "", hex, binary: true};
  } catch (e) {
    return {text: "", hex: "", binary: false, raw: s};
  }
}

function nfcHexAsciiPreview(hex) {
  if (!hex || hex.length % 2 !== 0) return "";
  let out = "";
  for (let i = 0; i < hex.length; i += 2) {
    const b = parseInt(hex.slice(i, i + 2), 16);
    if (!(b >= 0x20 && b <= 0x7e)) return "";
    out += String.fromCharCode(b);
  }
  return out;
}

function nfcNormalizeUid(raw) {
  const trimmed = String(raw ?? "").trim();
  if (!trimmed) return "";
  const clean = trimmed.replace(/[\s:]+/g, "");
  if (!/^[0-9a-fA-F]+$/.test(clean) || clean.length % 2 !== 0) {
    throw new Error("UID must be valid hex (4, 7, or 10 bytes).");
  }
  const byteLen = clean.length / 2;
  if (byteLen !== 4 && byteLen !== 7 && byteLen !== 10) {
    throw new Error("UID must be 4, 7, or 10 bytes (8, 14, or 20 hex characters).");
  }
  return clean.toUpperCase();
}

function nfcValidateAndBuildTag({uid = "", records = [], writable = true, seconds = NFC_DEFAULT_SECONDS, pkg = ""}) {
  const cleanUid = nfcNormalizeUid(uid);

  let sec = NFC_DEFAULT_SECONDS;
  const rawSec = String(seconds ?? "").trim();
  if (rawSec !== "") {
    if (!/^\d+$/.test(rawSec)) {
      throw new Error("Duration must be a whole number from 1 to 300 seconds.");
    }
    sec = Number(rawSec);
    if (!Number.isSafeInteger(sec) || sec < NFC_MIN_SECONDS || sec > NFC_MAX_SECONDS) {
      throw new Error("Duration must be a whole number from 1 to 300 seconds.");
    }
  }

  const targetPkg = String(pkg ?? "").trim();
  if (/\s/.test(targetPkg)) {
    throw new Error("Package name cannot contain spaces.");
  }

  if (!Array.isArray(records)) {
    throw new Error("Records must be a list.");
  }
  if (records.length > NFC_MAX_RECORDS) {
    throw new Error(`At most ${NFC_MAX_RECORDS} NDEF records are allowed.`);
  }

  const ndef = [];
  let totalPayload = 0;

  for (let i = 0; i < records.length; i++) {
    const rec = records[i] || {};
    const num = i + 1;
    if (rec.kind === "text") {
      const lang = String(rec.lang ?? "").trim() || "en";
      if (lang.length > NFC_MAX_LANG_LEN || !/^[A-Za-z]{1,8}(?:-[A-Za-z0-9]{1,8})*$/.test(lang)) {
        throw new Error(`Record #${num}: language must be an IANA tag up to ${NFC_MAX_LANG_LEN} characters (for example, en or en-US).`);
      }
      const text = String(rec.text ?? "");
      totalPayload += nfcUtf8Bytes(text).length;
      ndef.push({kind: "text", text, lang});
    } else if (rec.kind === "uri") {
      const uri = String(rec.uri ?? "").trim();
      if (!uri) {
        throw new Error(`Record #${num}: enter a URL or URI.`);
      }
      const uriBytes = nfcUtf8Bytes(uri).length;
      if (uriBytes > NFC_MAX_URI_BYTES) {
        throw new Error(`Record #${num}: URI must be at most 2 KiB (${NFC_MAX_URI_BYTES} bytes).`);
      }
      totalPayload += uriBytes;
      ndef.push({kind: "uri", uri});
    } else if (rec.kind === "mime") {
      const mime = String(rec.mime ?? "").trim();
      if (!mime || !/^[^/\s]+\/[^/\s]+$/.test(mime)) {
        throw new Error(`Record #${num}: enter a MIME type like application/json.`);
      }
      const payload = String(rec.payload ?? "");
      totalPayload += nfcUtf8Bytes(payload).length;
      ndef.push({kind: "mime", mime, data_base64: nfcUtf8ToBase64(payload)});
    } else {
      throw new Error(`Record #${num}: unsupported record type.`);
    }
  }

  if (totalPayload > NFC_MAX_PAYLOAD_BYTES) {
    throw new Error(`Total NDEF payload is ${totalPayload} bytes (limit is 8 KiB / ${NFC_MAX_PAYLOAD_BYTES} bytes).`);
  }

  const tagObj = {ndef, writable: Boolean(writable)};
  if (cleanUid) tagObj.uid = cleanUid;
  const body = {tag: tagObj, seconds: sec};
  if (targetPkg) body.package = targetPkg;
  return body;
}

function nfcParseApdus(raw) {
  const lines = String(raw ?? "")
    .split(/\r?\n/)
    .map(l => l.trim())
    .filter(Boolean);
  if (lines.length < NFC_MIN_APDUS) {
    throw new Error("Enter at least one hex APDU.");
  }
  if (lines.length > NFC_MAX_APDUS) {
    throw new Error(`At most ${NFC_MAX_APDUS} APDUs can be sent at once.`);
  }
  return lines.map((line, i) => {
    const hex = line.replace(/[\s:]+/g, "").toUpperCase();
    if (!/^[0-9A-F]+$/.test(hex) || hex.length % 2 !== 0) {
      throw new Error(`APDU #${i + 1} must be valid hex with an even number of characters.`);
    }
    const byteLen = hex.length / 2;
    if (byteLen < NFC_MIN_APDU_BYTES) {
      throw new Error(`APDU #${i + 1} must be at least ${NFC_MIN_APDU_BYTES} bytes (${NFC_MIN_APDU_BYTES * 2} hex characters).`);
    }
    if (byteLen > NFC_MAX_APDU_BYTES) {
      throw new Error(`APDU #${i + 1} must be at most ${NFC_MAX_APDU_BYTES} bytes (${NFC_MAX_APDU_BYTES * 2} hex characters).`);
    }
    return hex;
  });
}

// ---------- formatting helpers ----------

function nfcEngineLabel(engine) {
  return NFC_ENGINE_LABELS[engine] || (engine ? cap(engine) : "Android");
}

function nfcFormatCountdown(expiresAt, nowMs = Date.now()) {
  if (!expiresAt) return {expired: false, text: "", leftMs: Infinity};
  const exp = Date.parse(expiresAt);
  if (!Number.isFinite(exp)) return {expired: false, text: "", leftMs: Infinity};
  const leftMs = exp - nowMs;
  if (leftMs <= 0) return {expired: true, text: "Expired", leftMs: 0};
  const secs = Math.ceil(leftMs / 1000);
  if (secs < 60) return {expired: false, text: `${secs} s left`, leftMs};
  const mins = Math.floor(secs / 60);
  const rem = secs % 60;
  return {expired: false, text: rem ? `${mins} min ${rem} s left` : `${mins} min left`, leftMs};
}

function nfcSortNewestFirst(items) {
  if (!Array.isArray(items) || !items.length) return [];
  return items
    .map((item, idx) => ({item, idx, t: item && item.time ? Date.parse(item.time) : NaN}))
    .sort((a, b) => {
      const af = Number.isFinite(a.t), bf = Number.isFinite(b.t);
      if (af && bf && b.t !== a.t) return b.t - a.t;
      if (af !== bf) return bf ? 1 : -1;
      return b.idx - a.idx;
    })
    .map(x => x.item);
}

function nfcFormatRecordHTML(rec) {
  if (!rec || typeof rec !== "object") return `<span class="faint">—</span>`;
  if (rec.kind === "text") {
    const lang = rec.lang ? ` · ${esc(rec.lang)}` : "";
    return `<span class="chip plain">Text${lang}</span><span class="nfc-rec-val">${esc(rec.text ?? "")}</span>`;
  }
  if (rec.kind === "uri") {
    return `<span class="chip plain">URL</span><code class="nfc-rec-val">${esc(rec.uri ?? "")}</code>`;
  }
  if (rec.kind === "mime" || rec.kind === "external") {
    const label = rec.kind === "mime"
      ? `MIME${rec.mime ? " · " + esc(rec.mime) : ""}`
      : `External${rec.type ? " · " + esc(rec.type) : ""}`;
    const dec = nfcDecodeBase64(rec.data_base64);
    const valHTML = dec.raw !== undefined
      ? `<code class="nfc-rec-val">${esc(dec.raw)}</code>`
      : dec.binary
        ? `<code class="nfc-rec-val">${esc(dec.hex)}</code><span class="faint small">hex</span>`
        : dec.text !== ""
          ? `<code class="nfc-rec-val">${esc(dec.text)}</code>`
          : `<span class="faint small">(empty)</span>`;
    return `<span class="chip plain">${label}</span>${valHTML}`;
  }
  return `<span class="chip plain">${esc(rec.kind || "Record")}</span><code class="nfc-rec-val">${esc(JSON.stringify(rec))}</code>`;
}

function nfcEventDetail(ev) {
  const kind = String(ev?.event || "");
  if (kind === "delivered") {
    const action = ev.action ? String(ev.action).replace(/^android\.nfc\.action\./, "") : "";
    return {label: "Delivered", cls: "", detail: [ev.package, ev.activity, action].filter(Boolean).join(" · ")};
  }
  if (kind === "read") {
    const parts = [ev.package, ev.bytes != null ? `${ev.bytes} B` : "", ev.detail].filter(Boolean);
    return {label: "Read", cls: "", detail: parts.join(" · ")};
  }
  if (kind === "library") {
    return {label: "Library", cls: "", detail: ev.package || ""};
  }
  if (kind === "write") {
    const count = Array.isArray(ev.ndef) ? `${ev.ndef.length} record${ev.ndef.length === 1 ? "" : "s"}` : "";
    const parts = [ev.bytes != null ? `${ev.bytes} B` : "", count].filter(Boolean);
    return {label: "Write", cls: "", detail: parts.join(" · ")};
  }
  if (kind === "transceive") {
    const text = ev.command && ev.response ? `${ev.command} → ${ev.response}` : (ev.command || ev.response || "");
    return {label: "Transceive", cls: "", detail: text};
  }
  if (kind === "error") {
    return {label: "Error", cls: "bad", detail: ev.error || ev.message || ""};
  }
  const rest = Object.entries(ev || {})
    .filter(([k]) => k !== "time" && k !== "event" && k !== "id")
    .map(([k, v]) => `${k}: ${typeof v === "object" ? JSON.stringify(v) : v}`);
  return {label: kind ? cap(kind) : "Event", cls: "", detail: rest.join(" · ")};
}

function nfcCapChipHTML(label, supported, testId) {
  return supported
    ? `<span class="chip ok" data-test="${esc(testId)}" data-supported="true"><span class="dot"></span>${esc(label)}</span>`
    : `<span class="chip plain" data-test="${esc(testId)}" data-supported="false">${esc(label)} unavailable</span>`;
}

function nfcHeaderHTML(status) {
  const sup = status?.supported || {};
  const note = status?.note || (status?.engine === "x86sim" ? "NFC on iPhones comes later." : "");
  return `<div class="nfc-head-row">
      <div class="nfc-head-meta">
        <span class="chip info" data-test="nfc-engine">${esc(nfcEngineLabel(status?.engine))}</span>
        ${nfcCapChipHTML("Tag", Boolean(sup.tag), "nfc-cap-tag")}
        ${nfcCapChipHTML("Tag I/O", Boolean(sup.tag_io), "nfc-cap-tag-io")}
        ${nfcCapChipHTML("APDU", Boolean(sup.apdu), "nfc-cap-apdu")}
      </div>
      <button class="btn sm" type="button" id="nfcRefresh" data-test="nfc-refresh">${ic("refresh")}Refresh</button>
    </div>
    ${note ? `<p class="nfc-note muted small" data-test="nfc-note">${esc(note)}</p>` : ""}`;
}

function nfcStatusHTML(status, nowMs = Date.now()) {
  const active = status?.tag || null;
  const events = nfcSortNewestFirst(status?.events || []);
  const writes = nfcSortNewestFirst(status?.writes || []);
  const parts = [];

  if (active) {
    const cd = nfcFormatCountdown(active.expires_at, nowMs);
    const ndef = Array.isArray(active.ndef) ? active.ndef : [];
    const recsHTML = ndef.length
      ? `<ul class="nfc-rec-summary">${ndef.map(r => `<li>${nfcFormatRecordHTML(r)}</li>`).join("")}</ul>`
      : `<div class="faint small">Blank tag (no NDEF records)</div>`;
    parts.push(`<div class="nfc-active card" data-test="nfc-active-tag">
      <div class="nfc-active-head">
        <span class="chip ${cd.expired ? "" : "ok"}" id="nfcActiveChip" data-test="nfc-active-state"><span class="dot"></span>${cd.expired ? "Expired" : "Presented"}</span>
        ${active.uid ? `<code data-test="nfc-active-uid">${esc(active.uid)}</code>` : ""}
        <span class="chip plain">${active.writable === false ? "read-only" : "writable"}</span>
        ${cd.text ? `<span class="nfc-countdown muted small" id="nfcCountdown" data-test="nfc-countdown">${esc(cd.text)}</span>` : ""}
      </div>
      ${recsHTML}
    </div>`);
  }

  if (active || events.length || status?.supported?.tag) {
    const eventsBody = events.length
      ? `<div class="tl nfc-events" data-test="nfc-events">${events.map(ev => {
          const info = nfcEventDetail(ev);
          const extraWrites = ev?.event === "write" && Array.isArray(ev.ndef) && ev.ndef.length
            ? `<ul class="nfc-rec-summary compact">${ev.ndef.map(r => `<li>${nfcFormatRecordHTML(r)}</li>`).join("")}</ul>`
            : "";
          return `<div class="when">${esc(tm(ev?.time))}</div><div class="what ${info.cls}" data-test="nfc-event" data-event-kind="${esc(ev?.event || "")}"><b>${esc(info.label)}</b>${info.detail ? `<div class="muted small">${esc(info.detail)}</div>` : ""}${extraWrites}</div>`;
        }).join("")}</div>`
      : `<p class="faint small" data-test="nfc-events-empty">No NFC events yet.</p>`;
    parts.push(`<div class="nfc-block"><h3 class="nfc-sub">Events</h3>${eventsBody}</div>`);
  }

  if (writes.length || (active && status?.supported?.tag_io)) {
    const writesBody = writes.length
      ? `<div class="nfc-writes" data-test="nfc-writes">${writes.map(w => {
          const ndef = Array.isArray(w?.ndef) ? w.ndef : [];
          const recList = ndef.length
            ? `<ul class="nfc-rec-summary">${ndef.map(r => `<li>${nfcFormatRecordHTML(r)}</li>`).join("")}</ul>`
            : `<div class="faint small">Blank tag (no NDEF records)</div>`;
          return `<div class="nfc-write-item" data-test="nfc-write"><div class="faint small">${esc(tm(w?.time))}</div>${recList}</div>`;
        }).join("")}</div>`
      : `<p class="faint small" data-test="nfc-writes-empty">No writes yet.</p>`;
    parts.push(`<div class="nfc-block"><h3 class="nfc-sub">Decoded writes</h3>${writesBody}</div>`);
  }

  return parts.join("");
}

function nfcRecordRowHTML(rec, idx) {
  const num = idx + 1;
  let fieldsHTML = "";
  if (rec.kind === "text") {
    fieldsHTML = `<input class="input nfc-lang-input" type="text" maxlength="${NFC_MAX_LANG_LEN}" value="${esc(rec.lang ?? "en")}" placeholder="en" aria-label="Record ${num} language" data-test="nfc-record-lang">
      <input class="input nfc-grow" type="text" value="${esc(rec.text ?? "")}" placeholder="Text payload" aria-label="Record ${num} text" data-test="nfc-record-text">`;
  } else if (rec.kind === "uri") {
    fieldsHTML = `<input class="input nfc-grow" type="text" value="${esc(rec.uri ?? "")}" placeholder="https://graftdeck.dev/nfc" aria-label="Record ${num} URL" data-test="nfc-record-uri">`;
  } else {
    fieldsHTML = `<input class="input nfc-mime-input" type="text" value="${esc(rec.mime ?? "application/json")}" placeholder="application/json" aria-label="Record ${num} MIME type" data-test="nfc-record-mime">
      <input class="input nfc-grow mono" type="text" value="${esc(rec.payload ?? "")}" placeholder="Text payload" aria-label="Record ${num} MIME payload" data-test="nfc-record-payload">`;
  }
  const kindLabel = rec.kind === "uri" ? "URL" : rec.kind === "mime" ? "MIME" : "Text";
  return `<div class="nfc-record" data-test="nfc-record" data-record-kind="${esc(rec.kind)}" data-record-index="${idx}">
    <span class="chip plain nfc-rec-kind">${esc(kindLabel)}</span>
    <div class="nfc-rec-fields">${fieldsHTML}</div>
    <button class="btn ghost icon sm" type="button" data-test="nfc-record-remove" data-record-remove="${idx}" aria-label="Remove record ${num}" title="Remove record">${ic("x")}</button>
  </div>`;
}

function nfcApduResultsHTML(apdus, res) {
  const responses = Array.isArray(res?.responses) ? res.responses : [];
  const sws = Array.isArray(res?.status_words) ? res.status_words : [];
  const count = Math.max(apdus.length, responses.length);
  if (!count) return "";
  return `<div class="nfc-apdu-list">${Array.from({length: count}, (_, i) => {
    const cmd = apdus[i] || "";
    const resp = String(responses[i] ?? "").toUpperCase();
    const sw = String(sws[i] ?? (resp.length >= 4 ? resp.slice(-4) : "")).toUpperCase();
    const swCls = sw === "9000" ? "ok" : /^6[123]/.test(sw) ? "warn" : sw ? "bad" : "";
    const dataHex = sw && resp.length > 4 && resp.endsWith(sw) ? resp.slice(0, -4) : "";
    const ascii = nfcHexAsciiPreview(dataHex);
    return `<div class="nfc-apdu-row" data-test="nfc-apdu-row">
      <div class="nfc-apdu-line"><span class="faint small">#${i + 1}</span><code class="nfc-apdu-cmd" data-test="nfc-apdu-cmd">${esc(cmd)}</code></div>
      <div class="nfc-apdu-line">
        <span class="faint small">→</span>
        <code class="nfc-apdu-resp" data-test="nfc-apdu-resp">${esc(resp || "—")}</code>
        ${ascii ? `<span class="muted small" data-test="nfc-apdu-ascii">${esc(ascii)}</span>` : ""}
        ${sw ? `<span class="chip ${swCls} mono" data-test="nfc-apdu-sw">${esc(sw)}</span>` : ""}
      </div>
    </div>`;
  }).join("")}</div>`;
}

// ---------- controller & dialog ----------

function mountNfc(id, d, el) {
  if (typeof el._nfcCleanup === "function") el._nfcCleanup();

  if (!d || !d.can_drive) {
    el.innerHTML = `<div class="empty small" data-test="nfc-no-control"><b>NFC needs control of the session</b><div>Only someone who can drive this device can use NFC.</div></div>`;
    return {cleanup() {}, ready: Promise.resolve()};
  }
  if (d.session?.backend !== "android") {
    el.innerHTML = `<div class="empty small" data-test="nfc-ios"><b>NFC on iPhones comes later</b><div>NFC is available on Android sessions.</div></div>`;
    return {cleanup() {}, ready: Promise.resolve()};
  }

  const base = `/api/sessions/${encodeURIComponent(id)}/nfc`;
  const defaultPkg = d.session?.stats?.app || d.session?.stats?.prebuilt_bundle || "";

  let status = null;
  let headerKey = "";
  let sectionsKey = "";
  let records = [];
  let busyTag = false;
  let busyApdu = false;
  let pollTimer = null;
  let tickTimer = null;
  let reqSeq = 0;
  let disposed = false;

  const alive = () => !disposed && el.isConnected !== false;

  const stopPolling = () => {
    if (pollTimer) { clearTimeout(pollTimer); pollTimer = null; }
    if (tickTimer) { clearTimeout(tickTimer); tickTimer = null; }
  };

  const cleanup = () => {
    if (disposed) return;
    disposed = true;
    stopPolling();
    if (el._nfcCleanup === cleanup) delete el._nfcCleanup;
  };
  el._nfcCleanup = cleanup;

  el.innerHTML = `<div class="nfc" id="nfcRoot" data-test="nfc-panel">
    <div id="nfcHeader" data-test="nfc-header"><div class="empty small"><span class="spin"></span></div></div>
    <div id="nfcErr" data-test="nfc-error" hidden></div>
    <div id="nfcStatus" data-test="nfc-status"></div>
    <div id="nfcTagSection" data-test="nfc-tag-section" hidden></div>
    <div id="nfcApduSection" data-test="nfc-apdu-section" hidden></div>
  </div>`;

  const headerEl = $("#nfcHeader", el);
  const errEl = $("#nfcErr", el);
  const statusEl = $("#nfcStatus", el);
  const tagSection = $("#nfcTagSection", el);
  const apduSection = $("#nfcApduSection", el);

  const showBannerError = (target, msg, withRetry = false) => {
    if (!target) return;
    if (!msg) {
      target.hidden = true;
      target.innerHTML = "";
      return;
    }
    target.hidden = false;
    target.innerHTML = `<div class="banner bad nfc-banner" role="alert">${ic("warn")}<span>${esc(msg)}</span>${withRetry ? `<button class="btn sm" type="button" id="nfcRetry" data-test="nfc-retry">Retry</button>` : ""}</div>`;
    if (withRetry) {
      const retry = $("#nfcRetry", target);
      if (retry) retry.onclick = () => loadStatus();
    }
  };

  const syncTagButtons = () => {
    const presentBtn = $("#nfcPresent", tagSection);
    const removeBtn = $("#nfcRemove", tagSection);
    if (presentBtn) presentBtn.disabled = busyTag;
    if (removeBtn) removeBtn.disabled = busyTag || !status?.tag;
  };

  const syncRecordsFromDom = () => {
    $$('[data-test="nfc-record"]', tagSection).forEach(row => {
      const idx = Number(row.dataset.recordIndex);
      const rec = records[idx];
      if (!rec) return;
      if (rec.kind === "text") {
        const langEl = $('[data-test="nfc-record-lang"]', row);
        const textEl = $('[data-test="nfc-record-text"]', row);
        if (langEl) rec.lang = langEl.value;
        if (textEl) rec.text = textEl.value;
      } else if (rec.kind === "uri") {
        const uriEl = $('[data-test="nfc-record-uri"]', row);
        if (uriEl) rec.uri = uriEl.value;
      } else if (rec.kind === "mime") {
        const mimeEl = $('[data-test="nfc-record-mime"]', row);
        const payloadEl = $('[data-test="nfc-record-payload"]', row);
        if (mimeEl) rec.mime = mimeEl.value;
        if (payloadEl) rec.payload = payloadEl.value;
      }
    });
  };

  const renderRecords = (focusIndex = -1) => {
    const listEl = $("#nfcRecords", tagSection);
    const countEl = $("#nfcRecordCount", tagSection);
    if (!listEl) return;
    if (countEl) countEl.textContent = `${records.length} / ${NFC_MAX_RECORDS}`;
    const atLimit = records.length >= NFC_MAX_RECORDS;
    $$("[data-nfc-add]", tagSection).forEach(btn => { btn.disabled = atLimit; });
    listEl.innerHTML = records.length
      ? records.map((rec, idx) => nfcRecordRowHTML(rec, idx)).join("")
      : `<p class="faint small nfc-rec-empty">No records — presents a blank formatted NDEF tag.</p>`;

    $$('[data-test="nfc-record"]', listEl).forEach(row => {
      const idx = Number(row.dataset.recordIndex);
      const rec = records[idx];
      if (!rec) return;
      const bindInput = (sel, key) => {
        const input = $(sel, row);
        if (input) input.oninput = () => { rec[key] = input.value; };
      };
      if (rec.kind === "text") {
        bindInput('[data-test="nfc-record-lang"]', "lang");
        bindInput('[data-test="nfc-record-text"]', "text");
      } else if (rec.kind === "uri") {
        bindInput('[data-test="nfc-record-uri"]', "uri");
      } else if (rec.kind === "mime") {
        bindInput('[data-test="nfc-record-mime"]', "mime");
        bindInput('[data-test="nfc-record-payload"]', "payload");
      }
      const rmBtn = $('[data-test="nfc-record-remove"]', row);
      if (rmBtn) {
        rmBtn.onclick = () => {
          syncRecordsFromDom();
          records.splice(idx, 1);
          renderRecords();
        };
      }
    });

    if (focusIndex >= 0) {
      const row = $(`[data-record-index="${focusIndex}"]`, listEl);
      const focusTarget = row && ($('[data-test="nfc-record-text"], [data-test="nfc-record-uri"], [data-test="nfc-record-mime"]', row));
      if (focusTarget && typeof focusTarget.focus === "function") focusTarget.focus();
    }
  };

  const addRecord = kind => {
    syncRecordsFromDom();
    if (records.length >= NFC_MAX_RECORDS) return;
    if (kind === "text") records.push({kind: "text", lang: "en", text: ""});
    else if (kind === "uri") records.push({kind: "uri", uri: ""});
    else if (kind === "mime") records.push({kind: "mime", mime: "application/json", payload: ""});
    else return;
    renderRecords(records.length - 1);
  };

  const renderStatus = () => {
    if (!statusEl || !status) return;
    statusEl.innerHTML = nfcStatusHTML(status);
    syncTagButtons();
  };

  const runTick = () => {
    tickTimer = null;
    if (!alive() || !status || !status.tag) {
      stopPolling();
      return;
    }
    const cd = nfcFormatCountdown(status.tag.expires_at);
    const cdEl = $("#nfcCountdown", statusEl);
    if (cdEl) cdEl.textContent = cd.text;
    if (cd.expired) {
      const chipEl = $("#nfcActiveChip", statusEl);
      if (chipEl) {
        if (chipEl.classList) chipEl.classList.remove("ok");
        chipEl.innerHTML = '<span class="dot"></span>Expired';
      }
      stopPolling();
      return;
    }
    tickTimer = setTimeout(runTick, NFC_TICK_MS);
  };

  const runPoll = async () => {
    pollTimer = null;
    if (!alive() || !status || !status.tag) {
      stopPolling();
      return;
    }
    if (nfcFormatCountdown(status.tag.expires_at).expired) {
      stopPolling();
      renderStatus();
      return;
    }
    if (busyTag) {
      pollTimer = setTimeout(runPoll, NFC_POLL_MS);
      return;
    }
    const seq = ++reqSeq;
    try {
      const next = await api(base);
      if (!alive() || seq !== reqSeq) return;
      applyStatus(next);
    } catch (e) {
      if (!alive() || seq !== reqSeq) return;
      showBannerError(errEl, (e && e.message) || String(e) || "Could not refresh NFC status.", true);
      if (e && (e.status === 401 || e.status === 403 || e.status === 404)) {
        stopPolling();
        return;
      }
      if (status && status.tag && !nfcFormatCountdown(status.tag.expires_at).expired) {
        pollTimer = setTimeout(runPoll, NFC_POLL_MS);
      }
    }
  };

  const syncPolling = () => {
    stopPolling();
    if (!alive() || !status || !status.tag) return;
    const cd = nfcFormatCountdown(status.tag.expires_at);
    if (cd.expired) return;
    pollTimer = setTimeout(runPoll, NFC_POLL_MS);
    if (Number.isFinite(cd.leftMs)) {
      tickTimer = setTimeout(runTick, NFC_TICK_MS);
    }
  };

  const bindTagSection = () => {
    $$("[data-nfc-add]", tagSection).forEach(btn => {
      btn.onclick = () => addRecord(btn.dataset.nfcAdd);
    });
    renderRecords();

    const tagErr = $("#nfcTagErr", tagSection);
    const form = $("#nfcTagForm", tagSection);
    const removeBtn = $("#nfcRemove", tagSection);

    if (form) {
      form.onsubmit = async e => {
        if (e && typeof e.preventDefault === "function") e.preventDefault();
        if (busyTag) return;
        syncRecordsFromDom();
        showBannerError(tagErr, "");
        const uidEl = $("#nfcUid", tagSection);
        const writableEl = $("#nfcWritable", tagSection);
        const secondsEl = $("#nfcSeconds", tagSection);
        const pkgEl = $("#nfcPackage", tagSection);
        let body;
        try {
          body = nfcValidateAndBuildTag({
            uid: uidEl ? uidEl.value : "",
            records,
            writable: writableEl ? Boolean(writableEl.checked) : true,
            seconds: secondsEl ? secondsEl.value : NFC_DEFAULT_SECONDS,
            pkg: pkgEl ? pkgEl.value : "",
          });
        } catch (valErr) {
          showBannerError(tagErr, valErr.message || String(valErr));
          return;
        }
        busyTag = true;
        stopPolling();
        const seq = ++reqSeq;
        syncTagButtons();
        try {
          const next = await api(`${base}/tag`, {method: "POST", body});
          if (!alive() || seq !== reqSeq) return;
          applyStatus(next);
          toast("Tag presented");
        } catch (err) {
          if (!alive()) return;
          showBannerError(tagErr, (err && err.message) || String(err) || "Could not present tag.");
          syncPolling();
        } finally {
          busyTag = false;
          if (alive()) syncTagButtons();
        }
      };
    }

    if (removeBtn) {
      removeBtn.onclick = async () => {
        if (busyTag || removeBtn.disabled || !status?.tag) return;
        showBannerError(tagErr, "");
        busyTag = true;
        stopPolling();
        const seq = ++reqSeq;
        syncTagButtons();
        try {
          const next = await api(`${base}/tag`, {method: "DELETE"});
          if (!alive() || seq !== reqSeq) return;
          applyStatus(next);
          toast("Tag removed");
        } catch (err) {
          if (!alive()) return;
          showBannerError(tagErr, (err && err.message) || String(err) || "Could not remove tag.");
          syncPolling();
        } finally {
          busyTag = false;
          if (alive()) syncTagButtons();
        }
      };
    }
  };

  const bindApduSection = () => {
    const form = $("#nfcApduForm", apduSection);
    const input = $("#nfcApduInput", apduSection);
    const exBtn = $("#nfcApduExample", apduSection);
    const sendBtn = $("#nfcApduSend", apduSection);
    const apduErr = $("#nfcApduErr", apduSection);
    const resultsEl = $("#nfcApduResults", apduSection);

    if (exBtn && input) {
      exBtn.onclick = () => {
        input.value = NFC_HELLO_EXAMPLE;
        showBannerError(apduErr, "");
        if (typeof input.focus === "function") input.focus();
      };
    }

    if (form) {
      form.onsubmit = async e => {
        if (e && typeof e.preventDefault === "function") e.preventDefault();
        if (busyApdu) return;
        showBannerError(apduErr, "");
        let apdus;
        try {
          apdus = nfcParseApdus(input ? input.value : "");
        } catch (valErr) {
          showBannerError(apduErr, valErr.message || String(valErr));
          return;
        }
        busyApdu = true;
        if (sendBtn) sendBtn.disabled = true;
        try {
          const res = await api(`${base}/apdu`, {method: "POST", body: {apdus}});
          if (!alive()) return;
          if (resultsEl) {
            resultsEl.hidden = false;
            resultsEl.innerHTML = nfcApduResultsHTML(apdus, res);
          }
        } catch (err) {
          if (!alive()) return;
          showBannerError(apduErr, (err && err.message) || String(err) || "Could not send APDUs.");
        } finally {
          busyApdu = false;
          if (alive() && sendBtn) sendBtn.disabled = false;
        }
      };
    }
  };

  const renderSectionsIfNeeded = () => {
    const sup = status?.supported || {};
    const nextHeaderKey = JSON.stringify([status?.engine || "", status?.note || "", Boolean(sup.tag), Boolean(sup.tag_io), Boolean(sup.apdu)]);
    if (nextHeaderKey !== headerKey) {
      headerKey = nextHeaderKey;
      headerEl.innerHTML = nfcHeaderHTML(status);
      const refreshBtn = $("#nfcRefresh", headerEl);
      if (refreshBtn) refreshBtn.onclick = () => loadStatus();
    }

    const nextSectionsKey = JSON.stringify([
      Boolean(sup.tag),
      Boolean(sup.tag_io),
      Boolean(sup.apdu),
      !sup.tag ? (status?.engine || "") : "",
      !sup.tag ? (status?.note || "") : "",
    ]);
    if (nextSectionsKey === sectionsKey) return;
    sectionsKey = nextSectionsKey;

    tagSection.hidden = false;
    if (!sup.tag) {
      const reason = status?.note || (status?.engine === "x86sim" ? "NFC on iPhones comes later." : "Tag presentation is not supported on this engine.");
      tagSection.innerHTML = `<div class="empty small nfc-unavailable" data-test="nfc-tag-unavailable"><b>Tag presentation is unavailable</b><div>${esc(reason)}</div></div>`;
    } else {
      const pkgHint = defaultPkg ? `${defaultPkg} (optional)` : "com.example.app (optional)";
      tagSection.innerHTML = `<section class="card nfc-card">
        <div class="chead"><h3>Present a tag</h3></div>
        <div class="cbody">
          ${!sup.tag_io ? `<p class="muted small nfc-inline-note" data-test="nfc-tag-io-note">Read/write tag I/O needs Cuttlefish or the graftdeck-nfc library.</p>` : ""}
          <form id="nfcTagForm" data-test="nfc-tag-form" novalidate>
            <label class="field" for="nfcUid"><span>UID (optional, hex)</span>
              <input class="input mono" id="nfcUid" name="uid" type="text" placeholder="04A1B2C3D4E5F6" autocomplete="off" spellcheck="false" data-test="nfc-uid">
              <div class="hint">4, 7, or 10 bytes. Leave blank for a random 7-byte UID.</div>
            </label>
            <div class="field">
              <div class="nfc-rec-head">
                <span class="nfc-field-label">NDEF records</span>
                <span class="faint small" id="nfcRecordCount" data-test="nfc-record-count">0 / ${NFC_MAX_RECORDS}</span>
                <div class="nfc-rec-add">
                  <button class="btn sm" type="button" data-nfc-add="text" data-test="nfc-add-text">${ic("plus")}Text</button>
                  <button class="btn sm" type="button" data-nfc-add="uri" data-test="nfc-add-uri">${ic("plus")}URL</button>
                  <button class="btn sm" type="button" data-nfc-add="mime" data-test="nfc-add-mime">${ic("plus")}MIME</button>
                </div>
              </div>
              <div class="nfc-records" id="nfcRecords" data-test="nfc-records"></div>
              <div class="hint">At most ${NFC_MAX_RECORDS} records, 8 KiB total payload, 2 KiB per URI.</div>
            </div>
            <div class="fields2">
              <label class="field" for="nfcSeconds"><span>Seconds</span>
                <input class="input" id="nfcSeconds" name="seconds" type="number" min="${NFC_MIN_SECONDS}" max="${NFC_MAX_SECONDS}" step="1" value="${NFC_DEFAULT_SECONDS}" data-test="nfc-seconds">
                <div class="hint">1–300, default 30.</div>
              </label>
              <label class="field" for="nfcPackage"><span>Package (optional)</span>
                <input class="input mono" id="nfcPackage" name="package" type="text" placeholder="${esc(pkgHint)}" autocomplete="off" spellcheck="false" data-test="nfc-package">
                <div class="hint">Target app package on Emulator.</div>
              </label>
            </div>
            <div class="nfc-form-foot">
              <label class="check"><input type="checkbox" id="nfcWritable" name="writable" checked data-test="nfc-writable">Writable</label>
              <div class="nfc-form-actions">
                <button class="btn danger" type="button" id="nfcRemove" data-test="nfc-remove" disabled>Remove</button>
                <button class="btn primary" type="submit" id="nfcPresent" data-test="nfc-present">Present</button>
              </div>
            </div>
            <div id="nfcTagErr" data-test="nfc-tag-error" hidden></div>
          </form>
        </div>
      </section>`;
      bindTagSection();
    }

    if (sup.apdu) {
      apduSection.hidden = false;
      apduSection.innerHTML = `<section class="card nfc-card">
        <div class="chead">
          <h3>Send APDUs</h3>
          <span class="sp"></span>
          <button class="btn sm" type="button" id="nfcApduExample" data-test="nfc-apdu-example">HelloNFC ping</button>
        </div>
        <div class="cbody">
          <form id="nfcApduForm" data-test="nfc-apdu-form" novalidate>
            <label class="field" for="nfcApduInput"><span>Hex APDUs (one per line)</span>
              <textarea class="input" id="nfcApduInput" name="apdus" rows="4" spellcheck="false" placeholder="00A4040007F04744444E4643&#10;80010000" data-test="nfc-apdu-input"></textarea>
              <div class="hint">1–32 commands, each 4–261 bytes.</div>
            </label>
            <div class="nfc-form-foot">
              <span class="sp"></span>
              <button class="btn primary" type="submit" id="nfcApduSend" data-test="nfc-apdu-send">Send APDUs</button>
            </div>
            <div id="nfcApduErr" data-test="nfc-apdu-error" hidden></div>
            <div id="nfcApduResults" data-test="nfc-apdu-results" hidden></div>
          </form>
        </div>
      </section>`;
      bindApduSection();
    } else if (sup.tag) {
      apduSection.hidden = false;
      apduSection.innerHTML = `<p class="muted small nfc-apdu-note" data-test="nfc-apdu-unavailable">Send APDUs is unavailable on this engine — APDUs require Cuttlefish (Android 15+).</p>`;
    } else {
      apduSection.hidden = true;
      apduSection.innerHTML = "";
    }
  };

  const applyStatus = next => {
    status = next || {};
    showBannerError(errEl, "");
    renderSectionsIfNeeded();
    renderStatus();
    syncPolling();
  };

  const loadStatus = async () => {
    const seq = ++reqSeq;
    const refreshBtn = $("#nfcRefresh", headerEl);
    if (refreshBtn) refreshBtn.disabled = true;
    try {
      const next = await api(base);
      if (!alive() || seq !== reqSeq) return;
      applyStatus(next);
    } catch (e) {
      if (!alive() || seq !== reqSeq) return;
      const msg = (e && e.message) || String(e) || "Could not load NFC status.";
      if (!status) {
        headerEl.innerHTML = "";
        statusEl.innerHTML = "";
      }
      if (e && (e.status === 401 || e.status === 403 || e.status === 404)) stopPolling();
      showBannerError(errEl, msg, true);
    } finally {
      const btn = $("#nfcRefresh", headerEl);
      if (alive() && seq === reqSeq && btn) btn.disabled = false;
    }
  };

  return {cleanup, refresh: loadStatus, ready: loadStatus()};
}

function nfcButton(d) {
  if (!d || !d.can_drive || d.session?.backend !== "android") return "";
  if (d.session.state && d.session.state !== "ready") return "";
  return `<button class="btn" id="aNfc" type="button" title="NFC" aria-haspopup="dialog" data-test="nfc-button">${ic("nfc")}<span class="lbl">NFC</span></button>`;
}

function openNfc(id, d) {
  if (!d || !d.can_drive || d.session?.backend !== "android") return null;
  if (activeNfcDialog && !activeNfcDialog.closed) activeNfcDialog.close();
  let ctrl = null;
  const dlg = openDialog({
    title: "NFC",
    size: "lg",
    body: '<div id="nfcDialogBody"></div>',
    onClose: () => {
      if (ctrl) ctrl.cleanup();
      if (activeNfcDialog === dlg) activeNfcDialog = null;
    },
  });
  activeNfcDialog = dlg;
  const container = $("#nfcDialogBody", dlg.el);
  ctrl = mountNfc(id, d, container);
  if (typeof onLeave === "function") {
    onLeave(() => {
      if (activeNfcDialog === dlg && !dlg.closed) dlg.close();
      else if (ctrl) ctrl.cleanup();
    });
  }
  return {dialog: dlg, ctrl};
}

function bindNfc(id, d, button) {
  if (!button || !d || !d.can_drive || d.session?.backend !== "android") return;
  button.onclick = e => {
    if (e && typeof e.preventDefault === "function") e.preventDefault();
    if (e && typeof e.stopPropagation === "function") e.stopPropagation();
    if (button.disabled) return;
    openNfc(id, d);
  };
}
