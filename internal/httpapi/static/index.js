const $ = (id) => document.getElementById(id);
const form = $("form");
const text = $("text");
const max = Number(form.dataset.max);
let created;

const setStatus = (msg, bad) => {
  $("status").textContent = msg;
  $("status").classList.toggle("bad", !!bad);
};

const byteLength = () => new TextEncoder().encode(text.value).length;

const updateSize = () => {
  const n = byteLength();
  $("size").textContent = n ? `${n.toLocaleString()} / ${max.toLocaleString()} bytes` : "";
};

text.addEventListener("input", updateSize);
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
  text.value = await file.text();
  updateSize();
});

form.addEventListener("submit", async (e) => {
  e.preventDefault();
  if (!text.value) return setStatus("Nothing to share yet.", true);
  if (byteLength() > max) return setStatus("The text is larger than the upload limit.", true);

  const headers = { "Content-Type": "text/plain; charset=utf-8", "X-Expire-After": $("ttl").value };
  if ($("burn").checked) headers["X-Burn-After-Read"] = "true";
  const token = $("token");
  if (token) headers.Authorization = `Bearer ${token.value}`;

  setStatus("Creating link…");
  try {
    const res = await fetch("/documents", { method: "POST", headers, body: text.value });
    const body = await res.json();
    if (!res.ok) throw new Error(body.error || res.statusText);
    show(body, $("burn").checked);
    setStatus("");
  } catch (err) {
    setStatus(`Upload failed: ${err.message}`, true);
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
  $("result").scrollIntoView({ behavior: "smooth" });
}

$("copy-link").addEventListener("click", async (e) => {
  if (await copyText($("link").value)) flash(e.target, "Copied");
});

$("delete").addEventListener("click", async () => {
  const res = await fetch(`/documents/${created.key}`, {
    method: "DELETE",
    headers: { Authorization: `Bearer ${created.delete_token}` },
  });
  if (!res.ok) return setStatus("Delete failed.", true);
  $("result").hidden = true;
  setStatus("Paste deleted.");
});
