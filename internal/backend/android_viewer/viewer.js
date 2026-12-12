"use strict";

const screen = document.querySelector("#screen");
const video = document.querySelector("#video");
const status = document.querySelector("#status");
const form = document.querySelector("form");
const text = document.querySelector("#text");
const query = new URLSearchParams(location.search);
query.delete("theme");
const endpoint = name => name + "?" + query;
let frameURL, driving = false, start, pending = Promise.resolve(), surface = screen, announced = false;
let videoLive = false, screenshots = false;
const sleep = ms => new Promise(resolve => setTimeout(resolve, ms));

// The first picture on img (screenshots) or canvas (video) shows it, hides the other, and tells the panel once.
function showing(el) {
  surface = el;
  screen.hidden = el !== screen;
  video.hidden = el !== video;
  form.hidden = !driving;
  status.hidden = true;
  if (!announced) {
    announced = true;
    const parentOrigin = document.referrer ? new URL(document.referrer).origin : "*";
    if (parent !== window) parent.postMessage("graftdeck-live", parentOrigin);
  }
}

function expired() {
  screen.hidden = video.hidden = form.hidden = true;
  status.hidden = false;
  status.textContent = "This screen link expired or was revoked.";
}

// Screenshots: about one frame every two seconds on a Cuttlefish without a GPU, so only without WebCodecs.
async function refresh() {
  if (videoLive) { screenshots = false; return; } // the video took over
  let next;
  try {
    const r = await fetch(endpoint("screen"), {signal: AbortSignal.timeout(12000)});
    if (r.status === 404) return expired();
    if (!r.ok) throw new Error("Waiting for the Android screen…");
    driving = r.headers.get("X-Graftdeck-Control") === "1";
    next = URL.createObjectURL(await r.blob());
    const probe = new Image();
    probe.src = next;
    await probe.decode();
    if (videoLive) { URL.revokeObjectURL(next); screenshots = false; return; }
    screen.src = next;
    showing(screen);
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

async function stream() {
  const abort = new AbortController();
  const firstPicture = setTimeout(() => abort.abort(), 20000);
  let decoder, shown = false, failed;
  try {
    const r = await fetch(endpoint("stream"), {signal: abort.signal});
    if (r.status === 404) return "expired";
    if (!r.ok || !r.body) throw new Error("no stream");
    driving = r.headers.get("X-Graftdeck-Control") === "1";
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
        if (!shown) {
          shown = true;
          videoLive = true;
          clearTimeout(firstPicture);
          video.dataset.w = w || video.width;
          video.dataset.h = h || video.height;
          showing(video);
        }
      },
      error: err => { failed = err; abort.abort(); },
    });
    const reader = r.body.getReader();
    let buf = new Uint8Array(0), started = false;
    for (;;) {
      const {value, done} = await reader.read();
      if (done) break;
      const joined = new Uint8Array(buf.length + value.length);
      joined.set(buf);
      joined.set(value, buf.length);
      buf = joined;
      while (buf.length >= 4) {
        const n = ((buf[0] << 24) | (buf[1] << 16) | (buf[2] << 8) | buf[3]) >>> 0;
        if (n === 0 || n > 64 << 20) throw new Error("the stream is broken");
        if (buf.length < 4 + n) break;
        const unit = buf.slice(4, 4 + n);
        buf = buf.slice(4 + n);
        const key = nalTypes(unit).some(([type]) => type === 5);
        if (!started) {
          if (!key) continue;
          const config = {codec: codecOf(unit), optimizeForLatency: true};
          if (config.codec === "" || !(await VideoDecoder.isConfigSupported(config)).supported) throw new Error("this browser cannot decode the stream");
          decoder.configure(config);
          started = true;
        }
        decoder.decode(new EncodedVideoChunk({type: key ? "key" : "delta", timestamp: Math.round(performance.now() * 1000), data: unit}));
      }
    }
  } catch (err) {
    throw failed || err;
  } finally {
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
  for (let failures = 0; ;) {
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

function send(event) {
  if (!driving) return;
  const dispatch = async () => {
    try {
      const r = await fetch(endpoint("input"), {
        method: "POST", headers: {"Content-Type": "application/json"},
        body: JSON.stringify(event), signal: AbortSignal.timeout(12000),
      });
      if (!r.ok) throw new Error(await r.text());
      status.hidden = true;
    } catch (err) {
      status.textContent = err.message;
      status.hidden = false;
    }
  };
  pending = pending.then(dispatch);
}

// Device pixels: the canvas carries the device's own size (the video may be scaled), the img its natural size.
function point(e) {
  const p = surface.getBoundingClientRect();
  const [w, h] = surface === video ? [Number(video.dataset.w), Number(video.dataset.h)] : [screen.naturalWidth, screen.naturalHeight];
  const coord = (x, size, pixels) => Math.min(pixels - 1, Math.max(0, Math.floor(x * pixels / size)));
  return [coord(e.clientX - p.left, p.width, w), coord(e.clientY - p.top, p.height, h)];
}
for (const el of [screen, video]) {
  el.addEventListener("pointerdown", e => {
    if (!driving || el !== surface || !e.isPrimary || e.button !== 0 || !el.getBoundingClientRect().width) return;
    start = {id: e.pointerId, point: point(e), time: performance.now()};
    el.setPointerCapture(e.pointerId);
  });
  el.addEventListener("pointerup", e => {
    if (!start || e.pointerId !== start.id) return;
    const [x1, y1] = start.point, [x2, y2] = point(e);
    const duration = Math.max(1, Math.min(5000, Math.round(performance.now() - start.time)));
    start = undefined;
    if (Math.hypot(x2 - x1, y2 - y1) <= 8 && duration < 500) send({type: "tap", x: x1, y: y1});
    else send({type: "swipe", x1, y1, x2, y2, duration_ms: duration});
  });
  el.addEventListener("pointercancel", e => { if (start?.id === e.pointerId) start = undefined; });
}
form.querySelectorAll("[data-key]").forEach(b => b.addEventListener("click", () => send({type: "key", key: b.dataset.key})));
form.addEventListener("submit", e => {
  e.preventDefault();
  if (text.value) send({type: "type", text: text.value});
  text.value = "";
});
window.addEventListener("keydown", e => {
  if (!driving || e.target === text || e.target.matches?.("button") || e.metaKey || e.ctrlKey || e.altKey) return;
  if (e.key.length === 1) send({type: "type", text: e.key});
  else if (["Enter", "Escape", "Backspace", "Delete", "Tab", "Home", "ArrowUp", "ArrowDown", "ArrowLeft", "ArrowRight"].includes(e.key)) send({type: "key", key: e.key});
  else return;
  e.preventDefault();
});
live();
