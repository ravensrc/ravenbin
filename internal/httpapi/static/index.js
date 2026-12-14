const $ = (id) => document.getElementById(id);
const form = $("form");
const text = $("text");
const max = Number(form.dataset.max);
let created;
let busy = false;
let sizeTimer;
function setBusy(value) {
  busy = value;
  form.setAttribute("aria-busy", String(value));
  for (const control of form.elements) control.disabled = value;
  $("delete").disabled = value;
}

const setStatus = (msg, bad) => {
  $("status").textContent = msg;
  $("status").classList.toggle("bad", !!bad);
};

const encoder = new TextEncoder();
const byteLength = () => encoder.encode(text.value).length;

const updateSize = () => {
  const n = byteLength();
  $("size").classList.toggle("bad", n > max);
  $("size").textContent = n ? `${n.toLocaleString()} / ${max.toLocaleString()} bytes` : "";
};

text.addEventListener("input", () => {
  clearTimeout(sizeTimer);
  sizeTimer = setTimeout(updateSize, 120);
});
updateSize();
text.addEventListener("keydown", (e) => {
  if (e.key === "Enter" && (e.ctrlKey || e.metaKey)) {
    e.preventDefault();
    form.requestSubmit();
  }
});
text.addEventListener("dragover", (e) => e.preventDefault());
text.addEventListener("drop", async (e) => {
  const file = e.dataTransfer.files[0];
  if (!file) return;
  e.preventDefault();
  if (file.size > max) return setStatus("That file is larger than the upload limit.", true);
  if (busy) return;
  setBusy(true);
  setStatus("Reading file…");
  try {
    text.value = await file.text();
    updateSize();
    setStatus("");
  } catch {
    setStatus("Could not read the file.", true);
  } finally {
    setBusy(false);
    text.focus();
  }
});

form.addEventListener("submit", async (e) => {
  e.preventDefault();
  if (busy) return;
  if (!text.value) return setStatus("Nothing to share yet.", true);
  if (byteLength() > max) return setStatus("The text is larger than the upload limit.", true);

  const headers = { "Content-Type": "text/plain; charset=utf-8", "X-Expire-After": $("ttl").value };
  if ($("burn").checked) headers["X-Burn-After-Read"] = "true";
  const token = $("token");
  if (token) headers.Authorization = `Bearer ${token.value}`;

  setBusy(true);
  setStatus("Creating link…");
  try {
    const res = await fetch("/documents", { method: "POST", headers, body: text.value, redirect: "error" });
    const body = await res.json();
    if (!res.ok) throw new Error(body.error || res.statusText);
    if (token) token.value = "";
    show(body, $("burn").checked);
    setStatus("");
  } catch (err) {
    setStatus(`Upload failed: ${err.message}`, true);
  } finally {
    setBusy(false);
  }
});

function show(body, burn) {
  created = body;
  // Use this page's origin for navigation; body.url may name a public host.
  const local = `/${body.key}`;
  $("link").value = body.url;
  $("open").href = local;
  $("delete-token").value = body.delete_token;
  $("token-row").hidden = !body.delete_token;
  const expires = new Date(body.expires_at).toLocaleString();
  $("result-note").textContent = [
    `Expires ${expires}.`,
    burn ? "It is destroyed after the first read." : "",
    body.deduplicated ? "Identical text was already stored, so this is the existing link; only its first uploader holds the delete token." : "",
  ].join(" ").trim();
  $("result").hidden = false;
  $("link").focus();
  $("link").select();
  $("result").scrollIntoView({ block: "nearest" });
}

$("copy-link").addEventListener("click", async (e) => {
  flash(e.target, await copyText($("link").value) ? "Copied" : "Copy failed");
});

$("delete").addEventListener("click", async () => {
  if (busy || !created) return;
  setBusy(true);
  setStatus("Deleting…");
  try {
    const res = await fetch("/documents/" + created.key, {
      method: "DELETE", redirect: "error",
      headers: { Authorization: "Bearer " + created.delete_token },
    });
    if (!res.ok) throw new Error((await res.json()).error || res.statusText);
    created = null;
    $("delete-token").value = "";
    $("result").hidden = true;
    setStatus("Paste deleted.");
  } catch (err) {
    setStatus("Delete failed: " + err.message, true);
  } finally {
    setBusy(false);
    if (!created) text.focus();
  }
});
