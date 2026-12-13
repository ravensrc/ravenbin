// Log viewer. Paste content is only ever inserted with textContent/text nodes.
const $ = (id) => document.getElementById(id);
const { key, burn, expires } = document.body.dataset;

const CHUNK = 500;         // lines per content-visibility block
const MAX_RENDER = 100000; // DOM budget; filtering still searches every line
const MAX_HIGHLIGHT = 4000; // longer lines are shown plain to keep regexes cheap

const ERROR_LINE = /\b(ERROR|FATAL|PANIC|CRITICAL|SEVERE)\b|^panic:|\blevel=(error|fatal|panic)\b|"level":\s*"(error|fatal|panic)"|\b\w+(Error|Exception):|^Traceback /;
const WARN_LINE = /\bWARN(ING)?\b|\blevel=warn(ing)?\b|"level":\s*"warn(ing)?"/;
const FRAME_LINE = /^\s+at \S|^goroutine \d+ \[|^\s+File "[^"]+", line \d+|^\t\S+\.go:\d+|^Caused by:|^\s+\.\.\. \d+ more/;
const TOKEN = new RegExp([
  /\b(?:ERROR|FATAL|PANIC|CRITICAL|SEVERE)\b/,
  /\bWARN(?:ING)?\b/,
  /\bINFO\b/,
  /\b(?:DEBUG|TRACE)\b/,
  /\d{4}-\d\d-\d\d[T ]\d\d:\d\d:\d\d(?:[.,]\d+)?(?:Z|[+-]\d\d:?\d\d)?/,
  /(?:[A-Za-z]:\\|\.{0,2}\/)?(?:[\w.@-]+[/\\])+[\w.@-]+(?::\d+){0,2}|\b[\w-]+\.(?:go|js|ts|py|java|rb|rs|c|cpp|h|php|kt|cs):\d+/,
].map((r) => `(${r.source})`).join("|"), "g");
const CLASSES = ["t-error", "t-warn", "t-info", "t-debug", "t-time", "t-path"];

let bytes;      // exact payload, for download
let source = ""; // decoded text, for copy
let lines = [];
let severity;   // per line: 3 error, 2 warning, 1 stack frame, 0 other
let visible = []; // indices of lines passing the filter
let offset = 0;  // first rendered position within visible
let selection = null;
let anchor = 0;
let job = 0;

const setStatus = (msg, bad) => {
  $("status").textContent = msg;
  $("status").classList.toggle("bad", !!bad);
};
const notice = (msg) => {
  $("notice").textContent = msg;
  $("notice").hidden = !msg;
};

function classify() {
  severity = new Uint8Array(lines.length);
  lines.forEach((line, i) => {
    const head = line.length > MAX_HIGHLIGHT ? line.slice(0, MAX_HIGHLIGHT) : line;
    if (FRAME_LINE.test(head)) severity[i] = 1;
    else if (ERROR_LINE.test(head)) severity[i] = 3;
    else if (WARN_LINE.test(head)) severity[i] = 2;
  });
}

function highlight(target, line) {
  if (line.length > MAX_HIGHLIGHT) {
    target.textContent = line;
    return;
  }
  let last = 0;
  for (const m of line.matchAll(TOKEN)) {
    const span = document.createElement("span");
    span.className = CLASSES[m.slice(1).findIndex((g) => g !== undefined)];
    span.textContent = m[0];
    target.append(line.slice(last, m.index), span);
    last = m.index + m[0].length;
  }
  target.append(line.slice(last) || (last ? "" : "\u200b"));
}

function row(i) {
  const n = i + 1;
  const el = document.createElement("div");
  el.id = `L${n}`;
  el.className = "line" + (severity[i] === 3 ? " error" : severity[i] === 2 ? " warn" : severity[i] === 1 ? " frame" : "");
  if (selection && n >= selection[0] && n <= selection[1]) el.classList.add("selected");
  const num = document.createElement("a");
  num.className = "ln";
  num.href = `#L${n}`;
  num.dataset.n = n;
  num.setAttribute("aria-label", `Line ${n}`);
  const txt = document.createElement("span");
  txt.className = "txt";
  highlight(txt, lines[i]);
  el.append(num, txt);
  return el;
}

// Renders in chunks, yielding between frames. done runs once target exists.
function render(target, done) {
  const current = ++job;
  const log = $("log");
  log.textContent = "";
  offset = 0;
  if (target) {
    const at = visible.indexOf(target - 1);
    if (at >= MAX_RENDER) offset = at - 1000;
  }
  const end = Math.min(visible.length, offset + MAX_RENDER);
  let pos = offset;
  const step = () => {
    if (current !== job) return;
    const started = performance.now();
    do {
      const chunk = document.createElement("div");
      chunk.className = "chunk";
      const stop = Math.min(pos + CHUNK, end);
      // Height estimate for off-screen chunks, so the scrollbar stays stable.
      chunk.style.containIntrinsicHeight = `auto ${(stop - pos) * 20}px`;
      for (; pos < stop; pos++) chunk.append(row(visible[pos]));
      log.append(chunk);
    } while (pos < end && performance.now() - started < 12);
    if (done && (!target || document.getElementById(`L${target}`) || pos >= end)) {
      done();
      done = null;
    }
    if (pos < end) requestAnimationFrame(step);
  };
  step();
  const clipped = visible.length > MAX_RENDER;
  $("count").textContent = `${visible.length.toLocaleString()} of ${lines.length.toLocaleString()} lines` +
    (clipped ? `, showing ${(offset + 1).toLocaleString()}–${end.toLocaleString()}` : "");
}

function applyFilter(target, done) {
  const needle = $("filter").value.toLowerCase();
  const min = Number($("level").value);
  visible = [];
  let inError = false; // stack frames belong to the line above them
  for (let i = 0; i < lines.length; i++) {
    if (severity[i] !== 1) inError = severity[i] === 3;
    const level = severity[i] === 1 && inError ? 3 : severity[i];
    if (level >= min && (!needle || lines[i].toLowerCase().includes(needle))) visible.push(i);
  }
  render(target, done);
}

function parseHash() {
  const m = /^#L(\d+)(?:-L?(\d+))?$/.exec(location.hash);
  if (!m) return null;
  const a = Number(m[1]);
  const b = Number(m[2] || m[1]);
  return [Math.max(1, Math.min(a, b)), Math.min(lines.length, Math.max(a, b))];
}

function paintSelection() {
  for (const el of document.querySelectorAll(".line.selected")) el.classList.remove("selected");
  if (!selection) return;
  for (let n = selection[0]; n <= selection[1]; n++) {
    document.getElementById(`L${n}`)?.classList.add("selected");
  }
}

function jumpToHash() {
  selection = parseHash();
  if (!selection || selection[0] > lines.length) {
    selection = null;
    paintSelection();
    return;
  }
  anchor = selection[0];
  const scroll = () => {
    paintSelection();
    // Keep the target clear of the sticky toolbar.
    document.documentElement.style.scrollPaddingTop = `${document.querySelector(".top").offsetHeight + 8}px`;
    document.getElementById(`L${anchor}`)?.scrollIntoView({ block: "start" });
  };
  const at = visible.indexOf(anchor - 1);
  if (at < 0) {
    $("filter").value = "";
    $("level").value = "0";
    applyFilter(anchor, scroll);
  } else if (!document.getElementById(`L${anchor}`)) {
    render(anchor, scroll);
  } else {
    scroll();
  }
}

$("log").addEventListener("click", (e) => {
  const link = e.target.closest(".ln");
  if (!link) return;
  e.preventDefault();
  const n = Number(link.dataset.n);
  if (e.shiftKey && anchor) {
    selection = [Math.min(anchor, n), Math.max(anchor, n)];
  } else {
    anchor = n;
    selection = [n, n];
  }
  const [a, b] = selection;
  history.replaceState(null, "", a === b ? `#L${a}` : `#L${a}-L${b}`);
  paintSelection();
});

let debounce;
$("filter").addEventListener("input", () => {
  clearTimeout(debounce);
  debounce = setTimeout(() => applyFilter(), 120);
});
$("level").addEventListener("change", () => applyFilter());
window.addEventListener("hashchange", jumpToHash);

$("wrap").addEventListener("click", () => {
  const on = document.body.classList.toggle("wrap");
  $("wrap").setAttribute("aria-pressed", String(on));
});
$("copy").addEventListener("click", async (e) => {
  flash(e.target, (await copyText(source)) ? "Copied" : "Copy failed");
});
$("download").addEventListener("click", () => {
  const a = document.createElement("a");
  a.href = URL.createObjectURL(new Blob([bytes], { type: "text/plain" }));
  a.download = `${key}.log`;
  a.click();
  setTimeout(() => URL.revokeObjectURL(a.href), 1000);
});

async function load() {
  setStatus("Loading…");
  try {
    const res = await fetch(`/raw/${key}`, burn === "true" ? { cache: "no-store" } : {});
    if (!res.ok) {
      const body = await res.json().catch(() => ({}));
      throw new Error(body.error || res.statusText);
    }
    bytes = await res.arrayBuffer();
    source = new TextDecoder().decode(bytes);
    lines = source.split("\n").map((l) => (l.endsWith("\r") ? l.slice(0, -1) : l));
    if (lines.length > 1 && lines[lines.length - 1] === "") lines.pop();
    classify();
    for (const id of ["copy", "download", "filter", "level"]) $(id).disabled = false;
    if (burn === "true") {
      $("gate").hidden = true;
      notice("Burned after reading: the server no longer has this paste. Copy or download it now.");
    }
    setStatus("");
    selection = parseHash();
    applyFilter(selection?.[0], jumpToHash);
  } catch (err) {
    setStatus(`Could not load the paste: ${err.message}`, true);
    if (burn === "true") $("reveal").disabled = false;
  }
}

function countdown() {
  if (burn === "true" && bytes) {
    $("countdown").textContent = "burned";
    return;
  }
  let s = Math.floor((Date.parse(expires) - Date.now()) / 1000);
  if (s <= 0) {
    $("countdown").textContent = "expired";
    return;
  }
  const d = Math.floor(s / 86400);
  const h = Math.floor((s % 86400) / 3600);
  const m = Math.floor((s % 3600) / 60);
  s %= 60;
  $("countdown").textContent = "expires in " + (d ? `${d}d ${h}h ${m}m` : h ? `${h}h ${m}m ${s}s` : `${m}m ${s}s`);
}

countdown();
setInterval(countdown, 1000);

if (burn === "true") {
  $("reveal").addEventListener("click", () => {
    $("reveal").disabled = true;
    load();
  });
} else {
  load();
}
