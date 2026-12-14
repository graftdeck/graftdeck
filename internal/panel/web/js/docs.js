"use strict";
// Docs: the user guides of docs/guide (built into the server, the same files GitHub shows), rendered from Markdown.
// The renderer is small and escapes everything: guides are trusted repository files, but nothing in them may become
// HTML or a script. Code blocks get a Copy button (the "Ask your agent" prompts are made to be pasted). Links: another
// guide opens here, a panel page (#/...) shows only for those whose role opens it, and a file of the repository opens
// on GitHub.

const DOCS_REPO = "https://github.com/graftdeck/graftdeck/blob/main/docs/";
// The public guide site, built from the same docs/guide files on every change (.github/workflows/pages.yml).
const DOCS_SITE = "https://graftdeck.github.io/graftdeck/";

// docLink turns a guide's link target into [href, external], or null when it is dropped (any scheme but http(s)).
function docLink(href) {
  const h = String(href || "").trim();
  if (/^https?:\/\//i.test(h)) return [h, true];
  if (h.startsWith("#/")) {
    const page = decodeURIComponent(h.slice(2).split(/[/?]/)[0] || "");
    return allowed(page) ? [h, false] : null;
  }
  if (h.startsWith("#")) return [h, false];
  const guide = h.match(/^(?:\.\/)?([a-z0-9-]+)\.md(#[\w-]*)?$/);
  if (guide) return ["#/docs/" + guide[1], false];
  // a path segment never starts with a dot, so ../ cannot climb out of the repository
  const root = h.match(/^\.\.\/\.\.\/((?:[\w-][\w.-]*\/)*[\w-][\w.-]*)(#[\w-]*)?$/);
  if (root) return [DOCS_REPO.replace(/docs\/$/, "") + root[1] + (root[2] || ""), true];
  const repo = h.match(/^\.\.\/((?:[\w-][\w.-]*\/)*[\w-][\w.-]*\.md)(#[\w-]*)?$/);
  if (repo) return [DOCS_REPO + repo[1] + (repo[2] || ""), true];
  return null;
}

// inline: code spans, links, bold and emphasis on already escaped text
function docInline(text) {
  const codes = [];
  let s = esc(text).replace(/`([^`]+)`/g, (_, c) => { codes.push(c); return `\u0000${codes.length - 1}\u0000`; });
  s = s.replace(/\[([^\]]+)\]\(([^)\s]+)\)/g, (_, label, href) => {
    const raw = href.replace(/&amp;/g, "&").replace(/&#39;/g, "'").replace(/&quot;/g, '"');
    const l = docLink(raw);
    if (!l) return `<span class="doc-nolink" title="Needs a role that opens this page">${label}</span>`;
    return `<a href="${esc(l[0])}"${l[1] ? ' target="_blank" rel="noopener noreferrer"' : ""}>${label}</a>`;
  });
  // <https://...> autolinks (escaped by now): http(s) only, like every other link
  s = s.replace(/&lt;(https?:\/\/[^\s]+?)&gt;/gi, (_, href) => {
    const raw = href.replace(/&amp;/g, "&");
    return `<a href="${esc(raw)}" target="_blank" rel="noopener noreferrer">${href}</a>`;
  });
  s = s.replace(/\*\*([^*]+)\*\*/g, "<b>$1</b>").replace(/(^|[\s(])\*([^*\s][^*]*)\*/g, "$1<i>$2</i>");
  return s.replace(/\u0000(\d+)\u0000/g, (_, i) => `<code>${codes[+i]}</code>`);
}

// docCode is a code block with a Copy button
const docCode = code => `<div class="doc-code"><pre><code>${esc(code)}</code></pre><button class="btn sm" type="button" data-copy="${esc(code)}" title="Copy" aria-label="Copy">${ic("copy")}</button></div>`;

// guidePrompts are the fenced blocks of a guide's "## Ask your agent" section, as written
function guidePrompts(md) {
  const text = String(md || "").replace(/\r\n/g, "\n"), start = text.search(/^## Ask your agent[ \t]*$/m);
  if (start < 0) return [];
  let part = text.slice(start).replace(/^## Ask your agent[ \t]*\n/, "");
  const end = part.search(/^## /m);
  if (end >= 0) part = part.slice(0, end);
  return [...part.matchAll(/^```[\w-]*\n([\s\S]*?)\n```[ \t]*$/gm)].map(m => m[1]);
}

// agentHelp fills el with the "Ask your agent" prompts of the named guides and a link to each guide: the pages where a
// person adds Xcode, a version or an engine offer the same work as a prompt for their agent. Nothing shows when the
// guides cannot be read.
async function agentHelp(el, names) {
  if (!el || !names.length) return;
  try {
    const guides = await Promise.all(names.map(n => api("/api/docs/" + encodeURIComponent(n))));
    const parts = guides.map(g => ({g, prompts: guidePrompts(g.markdown)})).filter(x => x.prompts.length);
    if (!el.isConnected || !parts.length) return;
    el.innerHTML = `<div class="shead"><h2>Or let your agent do it</h2></div><div class="card doc agent-help">${parts.map(({g, prompts}) =>
      `<p><b>${esc(g.title)}</b> · <a href="#/docs/${esc(encodeURIComponent(g.name))}">Read the guide</a></p>${prompts.map(docCode).join("")}`).join("")}
      <p class="muted small">Paste a prompt into Claude Code, Codex or another agent connected to Graftdeck (an admin token for admin work).</p></div>`;
  } catch (e) { /* the page works without it */ }
}

// renderGuide turns a guide's Markdown into HTML: headings, paragraphs, lists, tables, quotes and fenced code.
function renderGuide(md) {
  const lines = String(md || "").replace(/<!--[\s\S]*?-->/g, "").replace(/\r\n/g, "\n").split("\n");
  const out = [];
  let para = [], list = null;
  const flush = () => {
    if (para.length) { out.push(`<p>${docInline(para.join(" "))}</p>`); para = []; }
    // a numbered list that a code block interrupted goes on with its own numbers (start), as on GitHub
    if (list) { out.push(`<${list.tag}${list.start > 1 ? ` start="${list.start}"` : ""}>${list.items.map(i => `<li>${docInline(i)}</li>`).join("")}</${list.tag}>`); list = null; }
  };
  for (let i = 0; i < lines.length; i++) {
    const line = lines[i];
    const fence = line.match(/^\s*(```+|~~~+)\s*([\w-]*)\s*$/);
    if (fence) {
      flush();
      const body = [];
      for (i++; i < lines.length && !lines[i].trim().startsWith(fence[1]); i++) body.push(lines[i]);
      out.push(docCode(body.join("\n")));
      continue;
    }
    const h = line.match(/^(#{1,4})\s+(.+)$/);
    if (h) {
      flush();
      const n = Math.min(4, h[1].length + 1), id = h[2].toLowerCase().replace(/[^\w\s-]/g, "").trim().replace(/\s+/g, "-");
      out.push(`<h${n} id="${esc(id)}">${docInline(h[2])}</h${n}>`);
      continue;
    }
    if (/^\s*\|.*\|\s*$/.test(line) && i + 1 < lines.length && /^\s*\|[\s:|-]+\|\s*$/.test(lines[i + 1])) {
      flush();
      const cells = l => l.trim().replace(/^\||\|$/g, "").split("|").map(c => c.trim());
      const head = cells(line), rows = [];
      for (i += 2; i < lines.length && /^\s*\|.*\|\s*$/.test(lines[i]); i++) rows.push(cells(lines[i]));
      i--;
      out.push(`<div class="doc-table"><table><thead><tr>${head.map(c => `<th>${docInline(c)}</th>`).join("")}</tr></thead><tbody>${rows.map(r => `<tr>${r.map(c => `<td>${docInline(c)}</td>`).join("")}</tr>`).join("")}</tbody></table></div>`);
      continue;
    }
    const item = line.match(/^\s*([-*]|\d+[.)])\s+(.*)$/);
    if (item) {
      const tag = /\d/.test(item[1]) ? "ol" : "ul";
      if (para.length) { out.push(`<p>${docInline(para.join(" "))}</p>`); para = []; }
      if (list && list.tag !== tag) flush();
      if (!list) list = {tag, items: [], start: tag === "ol" ? parseInt(item[1], 10) : 0};
      list.items.push(item[2]);
      continue;
    }
    if (list && /^\s{2,}\S/.test(line)) { list.items[list.items.length - 1] += " " + line.trim(); continue; }
    const quote = line.match(/^>\s?(.*)$/);
    if (quote) { flush(); out.push(`<blockquote>${docInline(quote[1])}</blockquote>`); continue; }
    if (!line.trim()) { flush(); continue; }
    if (list) flush();
    para.push(line.trim());
  }
  flush();
  return out.join("\n");
}

page("docs", {title: "Docs", perm: "view", async render(parts) {
  const name = parts[0] || "";
  $("#page").innerHTML = `<div class="page">${phead("Docs", {sub: "Step-by-step guides, each with a prompt you can give your agent instead"})}<div id="docBody">${skel(4)}</div></div>`;
  const body = $("#docBody");
  const {guides} = await api("/api/docs");
  if (!name) {
    // the same guides are on the guide site, where someone who has not installed Graftdeck yet (or a colleague) can read them
    body.innerHTML = (guides.length ? `<div class="list">${guides.map(g => `<a class="row" style="--cols:minmax(0,1fr) auto" href="#/docs/${esc(encodeURIComponent(g.name))}"><div class="main"><div class="t"><b>${esc(g.title)}</b></div></div><div class="act">${ic("book")}</div></a>`).join("")}</div>` : empty("No guides")) +
      `<p class="muted doc-public">These guides are also on the web at <a href="${esc(DOCS_SITE)}" target="_blank" rel="noopener noreferrer">graftdeck.github.io/graftdeck</a>, for anyone who has not installed Graftdeck yet.</p>`;
    return;
  }
  const g = await api("/api/docs/" + encodeURIComponent(name));
  document.title = g.title + " · Docs";
  body.innerHTML = `<div class="doc-layout"><nav class="doc-nav" aria-label="Guides">${guides.map(x => `<a href="#/docs/${esc(encodeURIComponent(x.name))}" class="${x.name === name ? "on" : ""}"${x.name === name ? ' aria-current="page"' : ""}>${esc(x.title)}</a>`).join("")}</nav>
    <article class="doc card">${renderGuide(g.markdown)}</article></div>`;
}});
