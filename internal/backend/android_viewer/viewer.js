"use strict";

const screen = document.querySelector("#screen");
const video = document.querySelector("#video");
const status = document.querySelector("#status");
const form = document.querySelector("form");
const text = document.querySelector("#text");
const toolbar = document.querySelector("#toolbar");
const screenshot = document.querySelector("#screenshot");
const sound = document.querySelector("#sound");
const query = new URLSearchParams(location.search);
const theme = query.get("theme");
if (theme === "light" || theme === "dark") document.documentElement.dataset.theme = theme;
query.delete("theme");
function endpoint(name, viewer = "") {
  const params = new URLSearchParams(query);
  if (viewer) params.set("v", viewer);
  return name + "?" + params;
}

let frameURL, pending = Promise.resolve(), surface = screen, announced = false;
let transport = "", viewer = "", driving = false, revoked = false, inputError = "";
let videoLive = false, screenshots = false, restartVideo;
const startupWait = Number(document.body.dataset.startTimeoutMs) || 0;
const inputTimeout = Math.max(12000, startupWait + 12000);
let samples = 0, fps = 0, sampledAt = performance.now();
const pointers = new Map();
const sleep = ms => new Promise(resolve => setTimeout(resolve, ms));

function updateStatus() {
  if (transport && !revoked) status.textContent = inputError || (transport + " · " + fps + " fps");
}

setInterval(() => {
  const now = performance.now();
  fps = Math.round(samples * 1000 / Math.max(1, now - sampledAt));
  samples = 0;
  sampledAt = now;
  updateStatus();
}, 1000);

function showing(el, mode, canDrive, id = "") {
  if (surface !== el || viewer !== id || transport !== mode || !canDrive) pointers.clear();
  if (transport !== mode) {
    samples = fps = 0;
    sampledAt = performance.now();
  }
  surface = el;
  transport = mode;
  driving = canDrive;
  viewer = id;
  screen.hidden = el !== screen;
  video.hidden = el !== video;
  toolbar.hidden = false;
  form.hidden = !driving;
  // sound comes from the scrcpy device server (a watch link hears it too)
  sound.hidden = mode !== "scrcpy";
  if (mode !== "scrcpy" && audio) soundOff();
  samples++;
  updateStatus();
  if (!announced) {
    announced = true;
    const parentOrigin = document.referrer ? new URL(document.referrer).origin : "*";
    if (parent !== window) parent.postMessage("graftdeck-live", parentOrigin);
  }
}

function expired() {
  revoked = true;
  driving = false;
  pointers.clear();
  screen.hidden = video.hidden = toolbar.hidden = form.hidden = true;
  status.textContent = "This screen link expired or was revoked.";
}

// Screenshots: about one frame every two seconds on a Cuttlefish without a GPU, so only without WebCodecs.
async function refresh() {
  if (revoked) return;
  if (videoLive) { screenshots = false; return; }
  let next;
  try {
    const r = await fetch(endpoint("screen"), {signal: AbortSignal.timeout(12000)});
    if (r.status === 404) return expired();
    if (!r.ok) throw new Error("Waiting for the Android screen…");
    const canDrive = r.headers.get("X-Graftdeck-Control") === "1";
    next = URL.createObjectURL(await r.blob());
    const probe = new Image();
    probe.src = next;
    await probe.decode();
    if (videoLive || revoked) { URL.revokeObjectURL(next); screenshots = false; return; }
    screen.src = next;
    showing(screen, "screenshots", canDrive);
    if (frameURL) URL.revokeObjectURL(frameURL);
    frameURL = next;
  } catch (err) {
    if (next) URL.revokeObjectURL(next);
    if (!frameURL) status.textContent = err.message;
  }
  setTimeout(refresh, document.hidden ? 1000 : 350);
}

// Live video: the device's own H.264 encoder through "stream" (a 4-byte big-endian length, then one Annex B picture
// with its parameter sets), decoded with WebCodecs onto the canvas.
function nalTypes(unit) {
  const types = [];
  for (let i = 0; i + 3 < unit.length; i++) {
    if (unit[i] === 0 && unit[i + 1] === 0 && unit[i + 2] === 1) types.push([unit[i + 3] & 0x1f, i + 3]);
  }
  return types;
}

function codecOf(unit) {
  // the SPS (type 7): profile, constraints and level name the decoder
  const sps = nalTypes(unit).find(([type]) => type === 7);
  if (!sps || sps[1] + 3 >= unit.length) return "";
  return "avc1." + [1, 2, 3].map(k => unit[sps[1] + k].toString(16).padStart(2, "0")).join("");
}

function viewerID() {
  return Array.from(crypto.getRandomValues(new Uint8Array(16)),
    byte => byte.toString(16).padStart(2, "0")).join("");
}

async function stream() {
  const abort = new AbortController();
  const firstPicture = setTimeout(() => abort.abort(), Math.max(20000, startupWait + 12000));
  let decoder, shown = false, failed, restarting = false;
  restartVideo = () => {
    restarting = true;
    abort.abort();
  };
  try {
    const id = viewerID();
    const r = await fetch(endpoint("stream", id), {signal: abort.signal});
    if (r.status === 404) return "expired";
    if (!r.ok || !r.body) throw new Error("no stream");
    const canDrive = r.headers.get("X-Graftdeck-Control") === "1";
    const mode = r.headers.get("X-Graftdeck-Transport") || "screenrecord";
    const [w, h] = (r.headers.get("X-Graftdeck-Screen") || "").split("x").map(Number);
    const ctx = video.getContext("2d");
    decoder = new VideoDecoder({
      output: frame => {
        if (video.width !== frame.displayWidth || video.height !== frame.displayHeight) {
          video.width = frame.displayWidth;
          video.height = frame.displayHeight;
        }
        ctx.drawImage(frame, 0, 0);
        frame.close();
        if (revoked) return;
        // scrcpy publishes the actual encoded size, including after rotation.
        // The legacy Android input command uses the device's pixel size.
        const swapped = w && h && ((w > h) !== (video.width > video.height));
        video.dataset.w = mode === "scrcpy" ? video.width : (swapped ? h : w) || video.width;
        video.dataset.h = mode === "scrcpy" ? video.height : (swapped ? w : h) || video.height;
        if (!shown) {
          shown = true;
          videoLive = true;
          clearTimeout(firstPicture);
          showing(video, mode, canDrive, id);
        } else {
          samples++;
        }
      },
      error: err => { failed = err; abort.abort(); },
    });
    const reader = r.body.getReader();
    const header = new Uint8Array(4);
    let unit, offset = 0, started = false, stamp = 0;
    for (;;) {
      const {value, done} = await reader.read();
      if (done) break;
      for (let i = 0; i < value.length;) {
        const target = unit || header;
        const n = Math.min(target.length - offset, value.length - i);
        target.set(value.subarray(i, i + n), offset);
        offset += n;
        i += n;
        if (offset < target.length) continue;
        offset = 0;
        if (!unit) {
          const size = new DataView(header.buffer).getUint32(0);
          if (!size || size > 64 << 20) throw new Error("the stream is broken");
          unit = new Uint8Array(size);
          continue;
        }
        const key = nalTypes(unit).some(([type]) => type === 5);
        if (!started) {
          if (!key) { unit = undefined; continue; }
          const config = {codec: codecOf(unit), optimizeForLatency: true};
          if (config.codec === "" || !(await VideoDecoder.isConfigSupported(config)).supported) throw new Error("this browser cannot decode the stream");
          decoder.configure(config);
          started = true;
        }
        stamp = Math.max(stamp + 1, Math.round(performance.now() * 1000));
        decoder.decode(new EncodedVideoChunk({type: key ? "key" : "delta", timestamp: stamp, data: unit}));
        unit = undefined;
      }
    }
  } catch (err) {
    if (restarting) return "ended";
    throw failed || err;
  } finally {
    restartVideo = undefined;
    if (videoLive) {
      driving = false;
      form.hidden = true;
      pointers.clear();
    }
    videoLive = false;
    clearTimeout(firstPicture);
    abort.abort();
    if (decoder && decoder.state !== "closed") decoder.close();
  }
  if (!shown) throw new Error("the stream ended before a picture");
  return "ended";
}

// Video while it works (a stream ends after three minutes and the next one opens). Without WebCodecs: screenshots.
// After three failed streams in a row screenshots fill in, and the video is tried again every 15 s: right after a
// device booted, its first streams can fail (seen 12 Dec 2026), and giving up for good left a 0.5 fps screen.
async function live() {
  if (!("VideoDecoder" in window && "EncodedVideoChunk" in window)) return refresh();
  for (let failures = 0; !revoked;) {
    try {
      if (await stream() === "expired") return expired();
      failures = 0;
    } catch (err) {
      failures++;
      console.warn("Android live stream ended:", err && (err.name + ": " + err.message));
      if (failures >= 3 && !screenshots && !videoLive) { screenshots = true; refresh(); }
      if (!announced) status.textContent = "Waiting for the Android screen…";
      await sleep(failures < 3 ? 1000 : 15000);
    }
  }
}

async function dispatch(event, mode, id) {
  try {
    const r = await fetch(endpoint("input", id), {
      method: "POST", headers: {"Content-Type": "application/json"},
      body: JSON.stringify(mode === "screenrecord" ? {...event, transport: mode} : event),
      signal: AbortSignal.timeout(inputTimeout),
    });
    if (r.status === 404) return expired();
    if (!r.ok) throw new Error((await r.text()).trim());
    inputError = "";
    updateStatus();
    return true;
  } catch (err) {
    inputError = err.message;
    updateStatus();
    return false;
  }
}

function send(event, mode = transport, id = viewer) {
  if (!driving) return Promise.resolve(false);
  pending = pending.then(() => !revoked && dispatch(event, mode, id));
  return pending;
}

function point(e) {
  const p = surface.getBoundingClientRect();
  const [w, h] = surface === video ? [Number(video.dataset.w), Number(video.dataset.h)] : [screen.naturalWidth, screen.naturalHeight];
  const coord = (x, size, pixels) => Math.min(pixels - 1, Math.max(0, Math.floor(x * pixels / size)));
  return {x: coord(e.clientX - p.left, p.width, w), y: coord(e.clientY - p.top, p.height, h), width: w, height: h};
}

function pointer(action, e, pos) {
  return {type: "pointer", action, pointer_id: e.pointerId, ...pos};
}

for (const el of [screen, video]) {
  el.addEventListener("pointerdown", e => {
    if (!driving || el !== surface || (!e.isPrimary && transport !== "scrcpy") || e.button !== 0 ||
        !el.getBoundingClientRect().width) return;
    const pos = point(e);
    const state = {pos, time: performance.now(), mode: transport, viewer};
    pointers.set(e.pointerId, state);
    el.setPointerCapture(e.pointerId);
    if (state.mode === "scrcpy") send(pointer("down", e, pos), state.mode, state.viewer);
  });
  el.addEventListener("pointermove", e => {
    const state = pointers.get(e.pointerId);
    if (!state || state.mode !== "scrcpy" || el !== surface) return;
    state.latest = pointer("move", e, point(e));
    if (state.queued) return;
    state.queued = true;
    // While a request is in flight, retain only the newest queued move.
    // Down and up stay ordered with respect to moves.
    pending = pending.then(() => {
      state.queued = false;
      if (!revoked && driving && viewer === state.viewer) return dispatch(state.latest, state.mode, state.viewer);
    });
  });
  const finish = (e, action) => {
    const state = pointers.get(e.pointerId);
    if (!state) return;
    pointers.delete(e.pointerId);
    if (state.mode === "scrcpy") {
      send(pointer(action, e, action === "cancel" ? state.pos : point(e)), state.mode, state.viewer);
    } else if (action === "up") {
      const {x: x1, y: y1} = state.pos, {x: x2, y: y2} = point(e);
      const duration = Math.max(1, Math.min(5000, Math.round(performance.now() - state.time)));
      if (Math.hypot(x2 - x1, y2 - y1) <= 8 && duration < 500) send({type: "tap", x: x1, y: y1}, state.mode, state.viewer);
      else send({type: "swipe", x1, y1, x2, y2, duration_ms: duration}, state.mode, state.viewer);
    }
  };
  el.addEventListener("pointerup", e => finish(e, "up"));
  el.addEventListener("pointercancel", e => finish(e, "cancel"));
  el.addEventListener("lostpointercapture", e => finish(e, "cancel"));
}

function download(url) {
  const a = document.createElement("a");
  a.href = url;
  a.download = "android-screen.png";
  a.click();
}
screenshot.addEventListener("click", () => {
  if (surface === screen) {
    if (frameURL) download(frameURL);
    return;
  }
  video.toBlob(blob => {
    if (!blob) return;
    const url = URL.createObjectURL(blob);
    download(url);
    setTimeout(() => URL.revokeObjectURL(url), 0);
  }, "image/png");
});
document.querySelector("#rotate").addEventListener("click", async () => {
  if (await send({type: "rotate"}) && transport === "screenrecord") restartVideo?.();
});
form.querySelectorAll("[data-key]").forEach(b => b.addEventListener("click", () => send({type: "key", key: b.dataset.key})));
async function sendText(type) {
  const value = text.value;
  if (value && await send({type, text: value}) && text.value === value) text.value = "";
}
form.addEventListener("submit", e => {
  e.preventDefault();
  sendText("type");
});
document.querySelector("#paste").addEventListener("click", () => sendText("paste"));
window.addEventListener("keydown", e => {
  if (!driving || e.isComposing || e.target === text || e.target.matches?.("button") || e.metaKey || e.ctrlKey || e.altKey) return;
  if (e.key === "Tab") return; // Let the keyboard reach the toolbar.
  if (Array.from(e.key).length === 1) send({type: "type", text: e.key});
  else if (["Enter", "Escape", "Backspace", "Delete", "Home", "ArrowUp", "ArrowDown", "ArrowLeft", "ArrowRight"].includes(e.key)) send({type: "key", key: e.key});
  else return;
  e.preventDefault();
});
// Sound: the device's Opus stream from "audio" (frames of a kind byte, a 4-byte big-endian length and the payload; kind
// 0 is the OpusHead, 1 an Opus packet), decoded by WebCodecs and played about 50 ms ahead. Browsers start audio only
// from a click, so it is off until then; scrcpy captures sound on Android 11 and later.
let audio = null;
function setSound(on, note = "") {
  sound.setAttribute("aria-pressed", String(on));
  sound.textContent = on ? "Sound off" : "Sound on";
  if (note) { inputError = note; updateStatus(); }
}
function soundOff(note = "") {
  const s = audio;
  audio = null;
  if (s) {
    s.abort.abort();
    if (s.decoder && s.decoder.state !== "closed") s.decoder.close();
    s.ctx.close();
  }
  setSound(false, note);
}
function playAudio(s, d) {
  const n = d.numberOfFrames, channels = Math.max(1, Math.min(2, d.numberOfChannels));
  const b = s.ctx.createBuffer(2, n, d.sampleRate);
  for (let c = 0; c < 2; c++) {
    const plane = new Float32Array(n);
    d.copyTo(plane, {planeIndex: Math.min(c, channels - 1), format: "f32-planar"});
    b.copyToChannel(plane, c);
  }
  d.close();
  const now = s.ctx.currentTime;
  if (s.next < now + 0.02 || s.next > now + 0.5) s.next = now + 0.05; // late or drifted: start again just ahead
  const src = s.ctx.createBufferSource();
  src.buffer = b;
  src.connect(s.ctx.destination);
  src.start(s.next);
  s.next += n / d.sampleRate;
}
async function soundOn() {
  if (!("AudioDecoder" in window && "EncodedAudioChunk" in window)) return setSound(false, "Sound needs HTTPS or this machine (WebCodecs)");
  const s = audio = {abort: new AbortController(), ctx: new AudioContext({sampleRate: 48000, latencyHint: "interactive"}), next: 0, decoder: null};
  setSound(true);
  try {
    const r = await fetch(endpoint("audio"), {signal: s.abort.signal});
    if (!r.ok) throw new Error((await r.text()).trim() || "no sound");
    const reader = r.body.getReader();
    let buf = new Uint8Array(0), at = 0;
    for (;;) {
      const {value, done} = await reader.read();
      if (done || audio !== s) break;
      const joined = new Uint8Array(buf.length + value.length);
      joined.set(buf);
      joined.set(value, buf.length);
      buf = joined;
      while (buf.length >= 5) {
        const n = new DataView(buf.buffer, buf.byteOffset, buf.byteLength).getUint32(1);
        if (buf.length < 5 + n) break;
        const kind = buf[0], payload = buf.slice(5, 5 + n);
        buf = buf.slice(5 + n);
        if (kind === 0) {
          if (s.decoder && s.decoder.state !== "closed") s.decoder.close();
          s.decoder = new AudioDecoder({output: d => audio === s ? playAudio(s, d) : d.close(), error: () => {}});
          s.decoder.configure({codec: "opus", sampleRate: 48000, numberOfChannels: 2, description: payload});
        } else if (s.decoder?.state === "configured") {
          s.decoder.decode(new EncodedAudioChunk({type: "key", timestamp: at, data: payload}));
          at += 20000;
        }
      }
    }
    if (audio === s) soundOff();
  } catch (e) {
    if (audio === s) soundOff(e.name === "AbortError" ? "" : "Sound: " + e.message);
  }
}
sound.addEventListener("click", () => audio ? soundOff() : soundOn());
live();
