"use strict";
// The public guide site: the same Markdown and renderer (docs.js) as the panel's Docs page, read from guides/ next to
// this page. scripts/site-build.sh puts the files together; the Pages workflow publishes them.

// What docs.js expects from the panel
const esc = s => String(s ?? "").replaceAll("&", "&amp;").replaceAll("<", "&lt;").replaceAll(">", "&gt;").replaceAll('"', "&quot;").replaceAll("'", "&#39;");
const ic = name => name === "copy" ? `<svg viewBox="0 0 24 24" width="16" height="16" aria-hidden="true"><rect x="9" y="9" width="11" height="11" rx="2" fill="none" stroke="currentColor" stroke-width="2"/><path d="M5 15V5a2 2 0 0 1 2-2h10" fill="none" stroke="currentColor" stroke-width="2"/></svg>` : "";
const allowed = () => false; // no panel pages here
function page() {} // docs.js registers the panel page; this site routes itself

const REPO = "https://github.com/graftdeck/graftdeck";
// the README's demo (docs/screens/demo.gif); the site plays the same recording as a video
const DEMO = "A 68-second run of Graftdeck on Linux (WSL 2 on one Windows 11 PC), shown in a browser window on a Linux desktop: an iPhone opened from the browser panel and used by touch, an app built, run and tapped over MCP, a person taking the iPhone over while the agent's tap is refused and handing it back, the same app on an Android device with its live log, XCTest and Maestro results, Platforms, Engines, connecting an agent, team CI sign-in and secrets, the Inspect tab's locators with an agent exporting an Appium test, and the HelloAgent Appium test unlocking the app with Face ID through Graftdeck's WebDriver gateway";
let guides = [], release = "";

async function loadGuides() {
  if (!guides.length) {
    guides = await (await fetch("guides/index.json", {cache: "no-cache"})).json();
    // the newest release tag when the site was built (release candidates included: GitHub's "latest" skips them)
    release = await fetch("release.json", {cache: "no-cache"}).then(r => r.ok ? r.json() : {}).then(r => r.tag || "", () => "");
  }
  return guides;
}

function overview() {
  const download = release ? `${REPO}/releases/download/${release}` : `${REPO}/releases/latest/download`;
  return `<section class="hero">
    <picture><source media="(prefers-color-scheme: dark)" srcset="mark-dark.svg"><img src="mark.svg" alt="" width="72" height="72"></picture>
    <h1>iOS and Android devices for teams and AI agents</h1>
    <p class="lead">Self-hosted on a Linux server or a Windows PC. No Mac required.</p>
    <p class="cta"><a class="btn primary" href="#/docs/getting-started">Get started</a> <a class="btn" href="${REPO}/releases">Download</a></p>
  </section>
  <section class="demo">
    <video src="demo.mp4" autoplay muted loop playsinline preload="auto" aria-label="${esc(DEMO)}"><img src="demo.gif" alt="${esc(DEMO)}"></video>
    <p class="muted">Recorded with Graftdeck running on Linux (WSL 2 on one Windows 11 PC), sped up where marked; the MCP calls come from a script with an agent token, and the Appium test is the shipped HelloAgent example.</p>
  </section>
  <section class="cards">
    <div class="card"><h3>Ready devices</h3><p>iPhones through x86sim and Android devices through Google's Emulator or Cuttlefish wait in pools, so a session is ready in under a second.</p></div>
    <div class="card"><h3>Agents over MCP</h3><p>Claude Code, Codex and any MCP client open devices, build and run apps, read the screen as text, tap and run tests. Several agents work at once, one device each.</p></div>
    <div class="card"><h3>An Appium device farm</h3><p>Point Appium and WebDriver suites at Graftdeck: each session gets a pool device with WebDriverAgent or UiAutomator2. Inspect gives locators, and Face ID and fingerprints are simulated.</p></div>
    <div class="card"><h3>One panel for the team</h3><p>Watch and take over the same live screen in a browser, follow the app's logs, export a session, and share devices between organizations safely.</p></div>
  </section>
  <section class="install">
    <h2>Install</h2>
    <p>Windows (PowerShell, sets up WSL2):</p>
    ${docCode(`irm ${download}/install.ps1 | iex`)}
    <p>Linux:</p>
    ${docCode(`curl -fsSLO ${download}/install.sh && bash install.sh`)}
    <p class="muted">${release ? `These install ${esc(release)}, the newest release; its installer installs that release.` : "The newest release's installer installs that release."} The installers check every download against the Graftdeck release key. The <a href="#/docs/getting-started">getting started guide</a> walks through the questions they ask.</p>
  </section>
  <section><h2>Guides</h2><div id="guideList" class="list"></div></section>`;
}

async function render() {
  const main = document.getElementById("page");
  // a heading link inside the guide (#ask-your-agent): scroll to it, the page stays
  const inPage = !location.hash.startsWith("#/") && location.hash.length > 1 && document.getElementById(decodeURIComponent(location.hash.slice(1)));
  if (inPage) { inPage.scrollIntoView(); return; }
  const [, route, name] = (location.hash.match(/^#\/([a-z]+)?\/?([a-z0-9-]+)?/) || []);
  try {
    const list = await loadGuides();
    if (route !== "docs") {
      main.innerHTML = overview();
      document.getElementById("guideList").innerHTML = list.map(g => `<a class="row" href="#/docs/${esc(g.name)}"><b>${esc(g.title)}</b><span>${esc(g.about)}</span></a>`).join("");
      document.title = "Graftdeck";
      window.scrollTo(0, 0);
      return;
    }
    const g = list.find(x => x.name === name);
    if (!g) {
      main.innerHTML = `<h1>Guides</h1><div class="list">${list.map(x => `<a class="row" href="#/docs/${esc(x.name)}"><b>${esc(x.title)}</b><span>${esc(x.about)}</span></a>`).join("")}</div>`;
      document.title = "Guides · Graftdeck";
      return;
    }
    const md = await (await fetch(`guides/${encodeURIComponent(g.name)}.md`, {cache: "no-cache"})).text();
    main.innerHTML = `<div class="doc-layout"><nav class="doc-nav" aria-label="Guides">${list.map(x => `<a href="#/docs/${esc(x.name)}"${x.name === g.name ? ' class="on" aria-current="page"' : ""}>${esc(x.title)}</a>`).join("")}</nav>
      <article class="doc">${renderGuide(md)}<p class="muted edit"><a href="${REPO}/blob/main/docs/guide/${esc(g.name)}.md">View this guide on GitHub</a></p></article></div>`;
    document.title = `${g.title} · Graftdeck`;
    window.scrollTo(0, 0);
  } catch (e) {
    main.innerHTML = `<p>The guides could not be loaded (${esc(e.message)}). They are also on <a href="${REPO}/tree/main/docs/guide">GitHub</a>.</p>`;
  }
}

document.addEventListener("click", e => {
  const b = e.target.closest("[data-copy]");
  if (!b) return;
  navigator.clipboard?.writeText(b.dataset.copy).then(() => { b.classList.add("done"); setTimeout(() => b.classList.remove("done"), 1200); });
});
window.addEventListener("hashchange", render);
window.addEventListener("DOMContentLoaded", render);
