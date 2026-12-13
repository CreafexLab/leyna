// Leyna local UI. No third-party code, no browser storage. Values exist only
// in this page's memory: staged edits until published or discarded, and a
// single revealed field until it is remasked.
"use strict";

const S = {
  csrf: "", project: "", env: "dev", projects: [], st: null,
  pending: { set: new Map(), unset: new Set() },
  revealed: new Map(), revealSeconds: 20, view: "vars",
  histNext: "", mode: null, restoreVersion: "", dead: false,
};

const $ = (id) => document.getElementById(id);
const el = (tag, props = {}, ...kids) => {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(props)) {
    if (k === "class") e.className = v;
    else if (k === "text") e.textContent = v;
    else if (k.startsWith("on")) e.addEventListener(k.slice(2), v);
    else if (v !== undefined && v !== null && v !== false) e.setAttribute(k, v === true ? "" : v);
  }
  for (const c of kids) if (c != null) e.append(c);
  return e;
};
const label = () => `${S.project}/${S.env}`;
const envInfo = () => (S.projects.find((p) => p.name === S.project)?.envs || []).find((e) => e.name === S.env);

async function api(method, path, body) {
  if (S.dead) throw new Error("session ended");
  const r = await fetch(path, {
    method, cache: "no-store", credentials: "same-origin",
    headers: { "Content-Type": "application/json", "X-Leyna-CSRF": S.csrf },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  let j = {};
  try { j = await r.json(); } catch (_) { /* non-JSON */ }
  if (r.status === 401) {
    S.dead = true;
    notice("Session expired or invalid. Run `leyna ui` again for a new one-time link.", "bad");
  }
  if (!r.ok) {
    const e = new Error(j.error?.message || r.statusText);
    e.status = r.status; e.info = j.error || {};
    throw e;
  }
  return j;
}

function notice(text, kind = "") {
  const n = $("notice");
  n.hidden = !text;
  n.className = "notice " + kind;
  n.textContent = text || "";
}

function errText(e) {
  const i = e.info || {};
  let t = (i.category ? i.category + ": " : "") + (i.message || e.message);
  if (i.names?.length) t += "\nnames: " + i.names.join(", ");
  if (i.remediation) t += "\nhint: " + i.remediation;
  return t;
}

// ---------- bootstrap ----------
async function boot() {
  const m = location.hash.match(/^#k=([A-Za-z0-9_-]{20,})$/);
  // Remove the single-use token from the address bar and history at once.
  history.replaceState(null, "", location.pathname);
  try {
    let s;
    if (m) {
      const r = await fetch("/api/session", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ token: m[1] }), credentials: "same-origin" });
      s = await r.json();
      if (!r.ok) throw Object.assign(new Error(s.error?.message), { info: s.error || {} });
    } else {
      const r = await fetch("/api/session-info", { credentials: "same-origin", cache: "no-store" });
      s = await r.json();
      if (!r.ok) throw Object.assign(new Error(s.error?.message), { info: s.error || {} });
    }
    S.csrf = s.csrf; S.revealSeconds = s.revealSeconds || 20;
    S.project = s.project; S.env = s.env || "dev";
    const p = await api("GET", "/api/projects");
    S.projects = p.projects || [];
    if (!S.project && S.projects.length) S.project = S.projects[0].name;
    renderProjects();
    await load();
  } catch (e) {
    S.dead = true;
    notice(errText(e), "bad");
  }
}

// ---------- header ----------
function renderProjects() {
  const sel = $("project");
  sel.replaceChildren(...S.projects.map((p) => el("option", { value: p.name, text: p.name, selected: p.name === S.project })));
  if (!S.projects.length) notice("No trusted projects. Run `leyna init` in a project first.", "bad");
  renderEnvs();
}

function renderEnvs() {
  const box = $("envs");
  const envs = S.projects.find((p) => p.name === S.project)?.envs || [];
  box.replaceChildren(...envs.map((e) => el("button", {
    type: "button", role: "radio", "aria-checked": String(e.name === S.env),
    class: e.production ? "prod" + (e.name === S.env && S.st && !S.st.locked ? " open" : "") : "",
    title: e.production ? `${e.name}: production (locked by default)` : e.name,
    text: e.name,
    onclick: () => switchEnv(e.name),
  })));
  for (const c of ["cmp-left", "cmp-right"]) {
    const s = $(c), prev = s.value;
    s.replaceChildren(...envs.map((e) => el("option", { value: e.name, text: e.name + (e.production ? " (prod)" : "") })));
    s.value = prev || (c === "cmp-left" ? envs[0]?.name : envs[1]?.name || envs[0]?.name);
  }
}

function hasPending() { return S.pending.set.size + S.pending.unset.size > 0; }

function switchEnv(name) {
  if (name === S.env) return;
  if (hasPending() && !confirm("Discard staged changes for " + label() + "?")) return;
  clearPending();
  S.env = name;
  load();
}

$("project").addEventListener("change", (ev) => {
  if (hasPending() && !confirm("Discard staged changes for " + label() + "?")) { ev.target.value = S.project; return; }
  clearPending();
  S.project = ev.target.value; S.env = "dev";
  if (!(S.projects.find((p) => p.name === S.project)?.envs || []).some((e) => e.name === "dev")) {
    S.env = S.projects.find((p) => p.name === S.project)?.envs[0]?.name || "dev";
  }
  load();
});

function renderHead() {
  const st = S.st;
  const h = $("head");
  if (!st) { h.replaceChildren(el("span", { class: "state state-loading", text: "loading…" })); return; }
  const parts = [el("span", { class: "state state-" + st.access, text: st.access })];
  if (st.head?.version) parts.push(" · published revision ", el("code", { text: st.head.version }));
  else if (st.access === "unpublished") parts.push(" · nothing published yet");
  parts.push(" · ", el("span", { class: "mono", text: st.resource }));
  if (st.production && !st.locked) parts.push(" ", el("button", { type: "button", class: "link", text: "lock again", onclick: relock }));
  h.replaceChildren(...parts);
  const prod = !!st.production;
  document.body.classList.toggle("prod", prod);
  $("prod-banner").hidden = !prod;
  $("prod-banner").textContent = prod ? `PRODUCTION · ${label()} · ${st.locked ? "locked" : "unlocked for reading — every write needs typed confirmation"}` : "";
  document.title = (prod ? "PROD · " : "") + label() + " · Leyna";
}

// ---------- load ----------
async function load() {
  S.st = null; remaskAll(); renderEnvs(); renderHead();
  try {
    S.st = await api("GET", `/api/state?project=${encodeURIComponent(S.project)}&env=${encodeURIComponent(S.env)}`);
    if (S.st.error) notice(errText({ info: S.st.error }), "bad"); else if (!S.dead) notice("");
  } catch (e) {
    S.st = { access: "error", resource: "", names: [] };
    notice(errText(e), "bad");
  }
  renderEnvs(); renderHead(); renderVars();
  if (S.view === "history") loadHistory(true);
}

async function relock() {
  try { await api("POST", "/api/lock", { project: S.project, env: S.env }); } catch (_) { /* ignore */ }
  clearPending(); load();
}

// ---------- variables ----------
function clearPending() { S.pending.set.clear(); S.pending.unset.clear(); updatePendingUI(); }

function updatePendingUI() {
  const n = S.pending.set.size + S.pending.unset.size;
  $("pending-count").textContent = n ? `${n} staged change${n > 1 ? "s" : ""} (not published)` : "";
  $("review").disabled = !n; $("discard").disabled = !n;
}

function renderVars() {
  const st = S.st || {};
  const locked = !!st.locked;
  $("locked").hidden = !locked;
  $("vars-body").hidden = locked;
  if (locked) {
    $("locked-label").textContent = label();
    $("unlock-expected").textContent = label();
    $("unlock-input").value = "";
    updatePendingUI();
    return;
  }
  const q = $("search").value.trim().toLowerCase();
  const names = new Map((st.names || []).map((n) => [n.name, n]));
  for (const k of S.pending.set.keys()) if (!names.has(k)) names.set(k, { name: k, present: false, staged: true });
  const rows = [];
  for (const n of [...names.values()].sort((a, b) => a.name.localeCompare(b.name))) {
    if (q && !n.name.toLowerCase().includes(q)) continue;
    rows.push(row(n));
  }
  $("rows").replaceChildren(...rows);
  const empty = $("empty");
  empty.hidden = rows.length > 0;
  empty.textContent = st.access === "ok" || st.access === "unpublished" ? (q ? "No names match." : "No variables yet. Add one or import a file.") : "";
  $("add").disabled = !["ok", "unpublished"].includes(st.access);
  updatePendingUI();
}

function row(n) {
  const tags = [];
  if (n.required) tags.push(el("span", { class: "tag req", text: "required" }));
  if (n.required && !n.present && !n.staged) tags.push(el("span", { class: "tag missing", text: "missing" }));
  if (n.present && n.empty) tags.push(el("span", { class: "tag empty", text: "empty" }));
  if (n.reserved) tags.push(el("span", { class: "tag reserved", text: "reserved name" }));
  let pend = "";
  const staged = S.pending.set.has(n.name), removed = S.pending.unset.has(n.name);
  if (removed) pend = el("span", { class: "pend-removed", text: "remove" });
  else if (staged) pend = el("span", { class: n.present ? "pend-changed" : "pend-added", text: n.present ? "edit" : "add" });
  const val = el("td", { class: "val", id: "val-" + n.name });
  if (staged) val.append(el("span", { class: "muted", text: "•••••• (new value staged)" }));
  else if (n.present) val.append(el("span", { class: "muted", text: "••••••" }));
  else val.append(el("span", { class: "muted", text: "—" }));
  const acts = el("td", { class: "acts" });
  if (n.present && !staged && !removed) acts.append(el("button", { type: "button", class: "link", text: "reveal", "aria-label": "Reveal " + n.name, onclick: () => reveal(n.name) }));
  if (!removed) acts.append(el("button", { type: "button", class: "link", text: "edit", "aria-label": "Edit " + n.name, onclick: () => openEdit(n.name) }));
  if (staged || removed) acts.append(el("button", { type: "button", class: "link", text: "undo", "aria-label": "Undo change to " + n.name, onclick: () => { S.pending.set.delete(n.name); S.pending.unset.delete(n.name); renderVars(); } }));
  else if (n.present) acts.append(el("button", { type: "button", class: "link", text: "delete", "aria-label": "Delete " + n.name, onclick: () => { S.pending.unset.add(n.name); renderVars(); } }));
  return el("tr", { class: removed ? "removed" : "" }, el("td", { class: "name", text: n.name }), el("td", {}, ...tags), val, el("td", {}, pend), acts);
}

async function reveal(name) {
  try {
    const r = await api("POST", "/api/reveal", { project: S.project, env: S.env, version: S.st.head.version, name });
    const cell = $("val-" + name);
    if (!cell) return;
    cell.replaceChildren(el("span", { text: r.value === "" ? "(empty)" : r.value }));
    clearTimeout(S.revealed.get(name));
    S.revealed.set(name, setTimeout(() => remask(name), (r.maskAfterSeconds || S.revealSeconds) * 1000));
  } catch (e) { notice(errText(e), "bad"); }
}

function remask(name) {
  clearTimeout(S.revealed.get(name));
  S.revealed.delete(name);
  const cell = $("val-" + name);
  if (cell) cell.replaceChildren(el("span", { class: "muted", text: "••••••" }));
}
function remaskAll() { for (const k of [...S.revealed.keys()]) remask(k); }
window.addEventListener("blur", remaskAll);
document.addEventListener("visibilitychange", () => { if (document.hidden) remaskAll(); });

$("search").addEventListener("input", renderVars);
$("discard").addEventListener("click", () => { clearPending(); renderVars(); });
$("add").addEventListener("click", () => openEdit(""));

// ---------- edit dialog ----------
let editing = "";
function openEdit(name) {
  editing = name;
  $("edit-title").textContent = name ? "Edit " + name : "Add variable";
  $("edit-name").value = name;
  $("edit-name").readOnly = !!name;
  $("edit-value").value = S.pending.set.get(name) ?? "";
  $("edit-value").placeholder = name && !S.pending.set.has(name) ? "Enter the new value (the current value is not prefilled)" : "";
  $("edit-dlg").showModal();
  (name ? $("edit-value") : $("edit-name")).focus();
}
$("edit-cancel").addEventListener("click", () => { $("edit-value").value = ""; $("edit-dlg").close(); });
$("edit-dlg").addEventListener("close", () => { $("edit-value").value = ""; });
$("edit-form").addEventListener("submit", (ev) => {
  const name = $("edit-name").value.trim();
  if (!/^[A-Za-z_][A-Za-z0-9_]*$/.test(name)) { ev.preventDefault(); $("edit-name").focus(); return; }
  S.pending.set.set(name, $("edit-value").value);
  S.pending.unset.delete(name);
  $("edit-value").value = "";
  renderVars();
});

// ---------- review & publish ----------
function changeBody(confirmText) {
  return {
    project: S.project, env: S.env, base: S.st.head || { version: "", token: "" },
    set: Object.fromEntries(S.pending.set), unset: [...S.pending.unset], confirm: confirmText || "",
  };
}

function renderReview(p, title, goText) {
  const body = $("review-body");
  const list = (lbl, xs, cls) => xs?.length ? el("div", {}, el("strong", { class: cls, text: `${lbl} (${xs.length})` }), el("ul", { class: "review-list" }, ...xs.map((x) => el("li", { text: x })))) : null;
  body.replaceChildren(
    el("div", { class: "review-target" + (p.production ? " prod" : ""), text: `${p.production ? "PRODUCTION  " : ""}${p.target}  →  ${p.resource}` }),
    el("p", { class: "muted", text: p.base ? `Based on published revision ${p.base}. Values are compared in memory; only names are listed.` : "Initial publication: nothing is published yet." }),
    list("Added", p.summary.added, "pend-added"), list("Changed", p.summary.changed, "pend-changed"), list("Removed", p.summary.removed, "pend-removed"),
    el("p", { class: "muted", text: `Unchanged: ${p.summary.unchanged.length}` }),
    p.report?.missing?.length ? el("p", { class: "pend-removed", text: "Required names still missing (runtime readers will refuse this revision): " + p.report.missing.join(", ") }) : null,
  );
  $("review-title").textContent = title;
  const typed = p.production || S.mode === "restore";
  $("review-confirm-wrap").hidden = !typed;
  $("review-expected").textContent = p.target;
  $("review-confirm").value = "";
  $("review-go").textContent = goText + " to " + p.target;
  $("review-go").className = p.production ? "danger" : "primary";
  $("review-dlg").classList.toggle("prod", !!p.production);
  $("review-go").disabled = p.noop;
  if (p.noop) body.append(el("p", { text: "No changes: the result equals the published revision." }));
  $("review-dlg").showModal();
  (typed ? $("review-confirm") : $("review-go")).focus();
}

$("review").addEventListener("click", async () => {
  S.mode = "publish";
  try { renderReview(await api("POST", "/api/preview", changeBody()), "Review publication", "Publish"); }
  catch (e) { handleWriteError(e); }
});
$("review-cancel").addEventListener("click", () => $("review-dlg").close());
$("review-form").addEventListener("submit", async (ev) => {
  ev.preventDefault();
  const typed = !$("review-confirm-wrap").hidden;
  const confirmText = typed ? $("review-confirm").value.trim() : $("review-expected").textContent;
  if (typed && confirmText !== $("review-expected").textContent) { $("review-confirm").focus(); return; }
  $("review-go").disabled = true;
  try {
    let r;
    if (S.mode === "restore") r = await api("POST", "/api/restore", { project: S.project, env: S.env, version: S.restoreVersion, base: S.st.head || { version: "", token: "" }, confirm: confirmText });
    else r = await api("POST", "/api/publish", changeBody(confirmText));
    $("review-dlg").close();
    clearPending();
    notice(r.published ? `Published ${label()} revision ${r.head.version}. Running processes keep old values until restarted; production hosts pick it up on their next poll.` : "No changes were needed.", "ok");
    await load();
    if (S.view === "history") loadHistory(true);
  } catch (e) {
    $("review-dlg").close();
    handleWriteError(e);
  } finally { $("review-go").disabled = false; }
});

function handleWriteError(e) {
  if (e.status === 409) {
    const n = $("notice");
    notice(errText(e) + "\nYour staged changes are kept in this page.", "bad");
    n.append(el("div", {}, el("button", { type: "button", class: "primary", text: "Reload and review again", onclick: async () => { await load(); if (S.mode === "publish" && hasPending()) $("review").click(); } })));
    return;
  }
  notice(errText(e), "bad");
}

// ---------- unlock ----------
$("unlock-form").addEventListener("submit", async (ev) => {
  ev.preventDefault();
  try {
    await api("POST", "/api/unlock", { project: S.project, env: S.env, confirm: $("unlock-input").value.trim() });
    await load();
  } catch (e) { notice(errText(e), "bad"); }
});

// ---------- compare ----------
$("cmp-run").addEventListener("click", async () => {
  const l = $("cmp-left").value, r = $("cmp-right").value;
  $("cmp-head").textContent = `${l} vs ${r}`;
  $("cmp-status").textContent = "comparing…";
  try {
    const res = await api("GET", `/api/compare?project=${encodeURIComponent(S.project)}&left=${encodeURIComponent(l)}&right=${encodeURIComponent(r)}`);
    const msgs = [];
    if (res.leftError) msgs.push(`${l} unavailable: ${res.leftError.category}: ${res.leftError.message}`);
    if (res.rightError) msgs.push(`${r} unavailable: ${res.rightError.category}: ${res.rightError.message}`);
    if (res.leftVersion || res.rightVersion) msgs.push(`${l} @ ${res.leftVersion || "—"}, ${r} @ ${res.rightVersion || "—"}`);
    $("cmp-status").textContent = msgs.join(" · ");
    const human = { same: "same", different: "different", only_left: `only in ${l}`, only_right: `only in ${r}`, inaccessible: "inaccessible" };
    $("cmp-rows").replaceChildren(...res.entries.map((e) => el("tr", {}, el("td", { class: "name", text: e.name }), el("td", { class: "cmp-" + e.state, text: human[e.state] || e.state }))));
  } catch (e) { $("cmp-status").textContent = ""; notice(errText(e), "bad"); }
});

// ---------- history ----------
async function loadHistory(reset) {
  if (reset) { S.histNext = ""; $("hist-rows").replaceChildren(); }
  if (S.st?.locked) { $("hist-rows").replaceChildren(el("tr", {}, el("td", { colspan: 5, class: "muted", text: "Unlock production to view its history." }))); return; }
  try {
    const p = await api("GET", `/api/history?project=${encodeURIComponent(S.project)}&env=${encodeURIComponent(S.env)}&cursor=${encodeURIComponent(S.histNext)}`);
    for (const r of p.revisions || []) {
      const acts = el("td", { class: "acts" });
      if (!r.current && r.state === "enabled") acts.append(el("button", { type: "button", class: "link", text: "preview restore", onclick: () => previewRestore(r.version) }));
      $("hist-rows").append(el("tr", {}, el("td", { class: "mono", text: r.version }), el("td", { text: new Date(r.created).toLocaleString() }), el("td", { text: r.state }), el("td", { text: r.current ? "current (published)" : "" }), acts));
    }
    S.histNext = p.next || "";
    $("hist-more").hidden = !S.histNext;
  } catch (e) { notice(errText(e), "bad"); }
}
$("hist-more").addEventListener("click", () => loadHistory(false));

async function previewRestore(version) {
  S.mode = "restore"; S.restoreVersion = version;
  try {
    const p = await api("POST", "/api/restore/preview", { project: S.project, env: S.env, version, base: S.st.head || { version: "", token: "" } });
    renderReview(p, `Restore contents of version ${version} as a new revision`, "Restore");
  } catch (e) { handleWriteError(e); }
}

// ---------- import ----------
$("imp-parse").addEventListener("click", async () => {
  try {
    const r = await api("POST", "/api/parse", { text: $("imp-text").value, format: $("imp-format").value });
    if ($("imp-mode").value === "replace") for (const n of S.st?.names || []) if (n.present && !(n.name in r.entries)) S.pending.unset.add(n.name);
    for (const [k, v] of Object.entries(r.entries)) { S.pending.set.set(k, v); S.pending.unset.delete(k); }
    $("imp-text").value = "";
    notice(`Staged ${r.names.length} names from the import. Review the changes on the Variables tab before publishing.`, "ok");
    showView("vars");
  } catch (e) { notice(errText(e), "bad"); }
});

// ---------- tabs & keyboard ----------
function showView(v) {
  S.view = v;
  for (const b of document.querySelectorAll('[role="tab"]')) {
    const on = b.dataset.view === v;
    b.setAttribute("aria-selected", String(on));
    b.tabIndex = on ? 0 : -1;
    $("view-" + b.dataset.view).hidden = !on;
  }
  if (v === "history") loadHistory(true);
  renderVars();
}
for (const b of document.querySelectorAll('[role="tab"]')) {
  b.addEventListener("click", () => showView(b.dataset.view));
  b.addEventListener("keydown", (ev) => {
    const tabs = [...document.querySelectorAll('[role="tab"]')];
    const i = tabs.indexOf(b);
    if (ev.key === "ArrowRight" || ev.key === "ArrowLeft") {
      const n = tabs[(i + (ev.key === "ArrowRight" ? 1 : tabs.length - 1)) % tabs.length];
      n.focus(); showView(n.dataset.view);
    }
  });
}
document.addEventListener("keydown", (ev) => {
  const t = ev.target.tagName;
  if (ev.key === "/" && !["INPUT", "TEXTAREA", "SELECT"].includes(t) && !document.querySelector("dialog[open]")) {
    ev.preventDefault(); showView("vars"); $("search").focus();
  }
});
window.addEventListener("beforeunload", (ev) => { if (hasPending()) { ev.preventDefault(); ev.returnValue = ""; } });

$("logout").addEventListener("click", async () => {
  try { await api("POST", "/api/logout", {}); } catch (_) { /* ignore */ }
  clearPending(); S.dead = true;
  notice("Session ended. Close this tab; run `leyna ui` for a new session.", "ok");
});

boot();
