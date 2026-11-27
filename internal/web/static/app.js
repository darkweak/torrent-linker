"use strict";
// TorrentLinker-NG web UI. The page only displays state and sends orders:
// every scan, search, reseed and verification runs on the server.

const $ = (s, root = document) => root.querySelector(s);
const $$ = (s, root = document) => [...root.querySelectorAll(s)];
const esc = (v) => String(v ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[c]);

let session = {};
let timer = null;
let cache = { indexers: [], clients: [], folders: [] };

// ---------- helpers ----------
async function api(method, path, body) {
  const opt = { method, headers: { "X-TL": "1" } };
  if (body !== undefined) {
    opt.headers["Content-Type"] = "application/json";
    opt.body = JSON.stringify(body);
  }
  const res = await fetch(path.replace(/^\//, ""), opt);
  let data = null;
  try { data = await res.json(); } catch { /* empty */ }
  if (res.status === 401 && path !== "/api/login") { showLogin(); throw new Error("connexion requise"); }
  if (!res.ok) throw new Error((data && data.error) || `HTTP ${res.status}`);
  return data;
}

function toast(msg, kind = "") {
  const el = document.createElement("div");
  el.className = "toast " + kind;
  el.textContent = msg;
  $("#toasts").appendChild(el);
  setTimeout(() => el.remove(), kind === "bad" ? 7000 : 3500);
}

async function act(fn, ok) {
  try {
    const r = await fn();
    if (ok) toast(ok, "ok");
    return r;
  } catch (e) {
    toast(e.message, "bad");
    throw e;
  }
}

function size(n) {
  if (!n || n < 0) return "—";
  const u = ["o", "Ko", "Mo", "Go", "To", "Po"];
  let i = 0;
  while (n >= 1024 && i < u.length - 1) { n /= 1024; i++; }
  return `${n.toFixed(n >= 100 || i === 0 ? 0 : 1)} ${u[i]}`;
}
const speed = (n) => (n > 0 ? size(n) + "/s" : "—");

function ago(t) {
  if (!t) return "jamais";
  const ts = typeof t === "number" ? t * 1000 : Date.parse(t);
  if (!ts || ts < 0 || new Date(ts).getFullYear() < 2000) return "jamais";
  const d = (Date.now() - ts) / 1000;
  if (d < 0) return "dans " + dur(-d);
  if (d < 45) return "à l'instant";
  return "il y a " + dur(d);
}
function dur(s) {
  if (s < 90) return Math.round(s) + " s";
  if (s < 5400) return Math.round(s / 60) + " min";
  if (s < 129600) return Math.round(s / 3600) + " h";
  return Math.round(s / 86400) + " j";
}
function clock(t) {
  const d = new Date(t * 1000);
  const today = new Date().toDateString() === d.toDateString();
  return today ? d.toLocaleTimeString("fr-FR", { hour: "2-digit", minute: "2-digit" }) : d.toLocaleDateString("fr-FR", { day: "2-digit", month: "2-digit" });
}
const base = (p) => String(p).split("/").filter(Boolean).pop() || p;
const parent = (p) => String(p).split("/").slice(0, -1).join("/") || "/";

const ITEM_STATES = { orphan: ["Orphelin", "warn"], seeded: ["En partage", "ok"], partial: ["Partiellement partagé", "info"], unknown: ["Inconnu", ""] };
const CAND = {
  review: ["À valider", "accent"], queued: ["En file", "info"], verifying: ["Vérification", "info"], seeding: ["En partage", "ok"],
  verified_partial: ["Partiel vérifié", "ok"], rejected: ["Rejeté", "bad"], failed: ["Échec", "bad"], already_present: ["Déjà présent", ""],
  removed: ["Retiré", ""], no_match: ["Sans correspondance", ""],
};
const KINDS = { movie: "Films", series: "Séries", music: "Musique", ebook: "Livres", game: "Jeux", "3d-model": "Modèles 3D", other: "Autre" };
const TSTATE = { seeding: ["Partage", "ok"], downloading: ["Téléchargement", "info"], paused: ["En pause", ""], checking: ["Vérification", "accent"], queued: ["En file", ""], error: ["Erreur", "bad"], missing: ["Fichiers manquants", "bad"] };
const badge = (map, k) => { const [l, c] = map[k] || [k, ""]; return `<span class="badge ${c}">${esc(l)}</span>`; };

function indexerName(id) { const x = cache.indexers.find((i) => i.id === id); return x ? x.name : `#${id}`; }

// ---------- auth ----------
function showLogin() {
  clearInterval(timer);
  $("#app").hidden = true;
  $("#login").hidden = false;
  const setup = session.needs_setup;
  $("#login-hint").textContent = setup ? "Bienvenue ! Choisissez le mot de passe de l'interface." : "";
  $("#login-confirm").hidden = !setup;
  $("#login-submit").textContent = setup ? "Créer le mot de passe" : "Se connecter";
  $("#login-password").autocomplete = setup ? "new-password" : "current-password";
  $("#login-password").focus();
}

$("#login-form").addEventListener("submit", async (e) => {
  e.preventDefault();
  const pw = $("#login-password").value;
  $("#login-error").textContent = "";
  try {
    if (session.needs_setup) {
      if (pw !== $("#login-confirm").value) throw new Error("les mots de passe diffèrent");
      await api("POST", "/api/setup", { password: pw });
    } else {
      await api("POST", "/api/login", { password: pw });
    }
    $("#login-password").value = $("#login-confirm").value = "";
    await boot();
  } catch (err) {
    $("#login-error").textContent = err.message;
  }
});

$("#logout").addEventListener("click", async () => {
  await api("POST", "/api/logout");
  session = await api("GET", "/api/session");
  showLogin();
});

// ---------- theme ----------
function applyTheme() {
  let t = localStorage.getItem("tl-theme");
  if (!t) t = matchMedia("(prefers-color-scheme: dark)").matches ? "dark" : "light";
  document.documentElement.dataset.theme = t;
}
$("#theme-toggle").addEventListener("click", () => {
  localStorage.setItem("tl-theme", document.documentElement.dataset.theme === "dark" ? "light" : "dark");
  applyTheme();
});
applyTheme();

// ---------- drawer ----------
function openDrawer(html) {
  $("#drawer-body").innerHTML = html;
  $("#drawer").hidden = false;
}
function closeDrawer() { $("#drawer").hidden = true; drawerRefresh = null; }
let drawerRefresh = null;
$("#drawer-close").addEventListener("click", closeDrawer);
$("#drawer").addEventListener("click", (e) => { if (e.target.id === "drawer") closeDrawer(); });
document.addEventListener("keydown", (e) => { if (e.key === "Escape") closeDrawer(); });

// ---------- router ----------
const routes = { "": dashboard, library, review, uploads, torrents, search, settings };

async function route() {
  clearInterval(timer);
  closeDrawer();
  const [name, ...rest] = location.hash.replace(/^#\/?/, "").split("/");
  $$("nav a").forEach((a) => a.classList.toggle("active", a.dataset.route === (name || "dashboard")));
  const view = routes[name] || dashboard;
  try {
    await view(rest);
  } catch (e) {
    if (e.message !== "connexion requise") $("#view").innerHTML = `<div class="card error">${esc(e.message)}</div>`;
  }
}
window.addEventListener("hashchange", route);
$$("nav a").forEach((a) => a.addEventListener("click", closeDrawer));

function every(ms, fn) {
  clearInterval(timer);
  timer = setInterval(() => { if (!document.hidden && $("#drawer").hidden) fn().catch(() => {}); }, ms);
}

async function loadRefs() {
  const [indexers, clients, folders] = await Promise.all([api("GET", "/api/indexers"), api("GET", "/api/clients"), api("GET", "/api/folders")]);
  cache = { indexers, clients, folders };
}

// ---------- dashboard ----------
async function dashboard() {
  await loadRefs();
  const render = async () => {
    const d = await api("GET", "/api/dashboard");
    updateSide(d);
    const it = d.items, c = d.candidates;
    const totalItems = Object.values(it).reduce((a, b) => a + b, 0);
    const reseeded = (c.seeding || 0) + (c.verified_partial || 0);
    const verifying = (c.queued || 0) + (c.verifying || 0);
    const setup = [];
    if (!cache.clients.length) setup.push(`<a href="#/settings/clients">ajoutez un client torrent</a>`);
    if (!cache.indexers.length) setup.push(`<a href="#/settings/indexers">ajoutez un indexeur Torznab</a>`);
    if (!cache.folders.length) setup.push(`<a href="#/settings/folders">ajoutez un dossier de bibliothèque</a>`);
    $("#view").innerHTML = `
      <div class="page-head"><div><h1>Tableau de bord</h1><p class="muted">Tout le travail se fait sur le serveur : vous pouvez fermer cette page.</p></div>
        <div class="right row gap"><button class="btn" id="b-refresh">Rafraîchir les clients</button><button class="btn primary" id="b-scan">Scanner la bibliothèque</button></div></div>
      ${setup.length ? `<div class="callout warn">Pour commencer : ${setup.join(", ")}.</div>` : ""}
      <div class="stats">
        <div class="stat" data-href="#/library"><div class="n">${totalItems}</div><div class="l">éléments en bibliothèque</div></div>
        <div class="stat warn" data-href="#/library/orphan"><div class="n">${it.orphan || 0}</div><div class="l">orphelins (à partager)</div></div>
        <div class="stat ok" data-href="#/library/seeded"><div class="n">${it.seeded || 0}</div><div class="l">déjà en partage</div></div>
        <div class="stat accent" data-href="#/review"><div class="n">${c.review || 0}</div><div class="l">correspondances à valider</div></div>
        <div class="stat" data-href="#/review/verifying"><div class="n">${verifying}</div><div class="l">en vérification</div></div>
        <div class="stat ok" data-href="#/review/seeding"><div class="n">${reseeded}</div><div class="l">remis en partage</div></div>
        <div class="stat accent" data-href="#/uploads"><div class="n">${(d.uploads.ready || 0) + (d.uploads.existing || 0)}</div><div class="l">uploads C411 à relire</div></div>
      </div>
      <div class="grid cols-2">
        <div class="card"><h2>Indexeurs</h2>${indexersTable(d)}</div>
        <div class="card"><h2>Clients torrent</h2>${clientsList(d.clients)}
          <h3>Moteur</h3><div class="small">${d.scan.scanning ? "Scan en cours…" : "Dernier scan : " + ago(d.scan.last_scan)} · Couverture calculée ${ago(d.scan.last_coverage)}</div></div>
      </div>
      <div class="card" style="margin-top:16px"><h2>Activité</h2>${feed(d.activity)}</div>`;
    $$(".stat[data-href]").forEach((el) => el.addEventListener("click", () => (location.hash = el.dataset.href)));
    $("#b-scan").onclick = () => act(() => api("POST", "/api/scan"), "Scan lancé");
    $("#b-refresh").onclick = () => act(() => api("POST", "/api/refresh"), "Rafraîchissement demandé");
  };
  await render();
  every(5000, render);
}

function indexersTable(d) {
  if (!d.indexers.length) return `<div class="empty">Aucun indexeur.</div>`;
  return `<div class="table-wrap" style="box-shadow:none"><table><thead><tr><th>Indexeur</th><th class="num">À chercher</th><th class="num">Faites</th><th>Activité</th></tr></thead><tbody>
  ${d.indexers.map((x) => {
    const s = d.indexer_status[x.id] || {};
    const blocked = s.blocked_until && Date.parse(s.blocked_until) > Date.now();
    let activity = !x.enabled ? `<span class="badge">désactivé</span>` : blocked ? `<span class="badge warn">en pause ${ago(s.blocked_until)}</span>` : s.current ? `<span class="ellipsis small" title="${esc(s.current)}">⌕ ${esc(s.current)}</span>` : `<span class="muted small">au repos</span>`;
    if (x.last_error) activity += `<div class="small error" title="${esc(x.last_error)}">${esc(x.last_error.slice(0, 90))}</div>`;
    return `<tr><td><b>${esc(x.name)}</b><div class="tiny muted">${x.tracker_hosts.length ? esc(x.tracker_hosts.join(", ")) : "tracker pas encore identifié"}</div></td>
      <td class="num">${s.queue ?? 0}</td><td class="num">${s.done ?? 0}${s.errors ? ` <span class="badge bad">${s.errors}</span>` : ""}</td><td style="max-width:260px">${activity}</td></tr>`;
  }).join("")}</tbody></table></div>`;
}

function clientsList(list) {
  if (!list.length) return `<div class="empty">Aucun client.</div>`;
  return list.map((c) => `<div class="list-row"><div class="grow"><b>${esc(c.name)}</b> <span class="muted small">${esc(c.version || c.kind)}</span>
    ${c.error ? `<div class="small error">${esc(c.error)}</div>` : `<div class="small muted">${c.torrents} torrents · ↑ ${speed(c.up_speed)} · ↓ ${speed(c.dl_speed)} · lu ${ago(c.refreshed)}</div>`}</div>
    ${c.error ? `<span class="badge bad">hors ligne</span>` : `<span class="badge ok">connecté</span>`}</div>`).join("");
}

function feed(list) {
  if (!list || !list.length) return `<div class="empty">Rien pour l'instant.</div>`;
  return `<ul class="feed">${list.map((a) => `<li><span class="lvl ${esc(a.level)}"></span><time>${clock(a.at)}</time><span>${esc(a.message)}${a.item_id ? ` <a href="#" data-item="${a.item_id}">voir</a>` : ""}</span></li>`).join("")}</ul>`;
}

document.addEventListener("click", (e) => {
  const a = e.target.closest("[data-item]");
  if (a) { e.preventDefault(); itemDrawer(+a.dataset.item); }
});

function updateSide(d) {
  const review = (d.candidates && d.candidates.review) || 0;
  $("#nav-review").hidden = !review;
  $("#nav-review").textContent = review;
  const ups = d.uploads ? (d.uploads.ready || 0) + (d.uploads.existing || 0) : 0;
  $("#nav-uploads").hidden = !ups;
  $("#nav-uploads").textContent = ups;
  const busy = d.scan.scanning || Object.values(d.indexer_status || {}).some((s) => s.current);
  $("#engine-state").innerHTML = `<span class="dot ${busy ? "busy" : ""}"></span>${d.scan.scanning ? "Scan en cours" : busy ? "Recherches en cours" : "Moteur au repos"}`;
}

// ---------- library ----------
let libState = { folder: "", state: "", q: "", source: "", offset: 0 };
async function library(args) {
  await loadRefs();
  if (args[0]) libState = { ...libState, state: args[0], offset: 0 };
  $("#view").innerHTML = `
    <div class="page-head"><div><h1>Bibliothèque</h1><p class="muted">Chaque élément est comparé aux torrents des indexeurs, puis remis en partage sans toucher aux fichiers.</p></div>
      <button class="btn right" id="b-scan">Scanner</button></div>
    <div class="toolbar">
      <input type="search" id="f-q" placeholder="Filtrer par nom…" value="${esc(libState.q)}">
      <select id="f-folder"><option value="">Tous les dossiers</option>${cache.folders.map((f) => `<option value="${f.id}" ${String(f.id) === String(libState.folder) ? "selected" : ""}>${esc(f.path)}</option>`).join("")}</select>
      <select id="f-state"><option value="">Tous les états</option>${Object.entries(ITEM_STATES).map(([k, [l]]) => `<option value="${k}" ${k === libState.state ? "selected" : ""}>${l}</option>`).join("")}</select>
      <select id="f-source"><option value="">Toutes origines</option><option value="library" ${libState.source === "library" ? "selected" : ""}>Bibliothèque</option><option value="client" ${libState.source === "client" ? "selected" : ""}>Torrents du client (cross-seed)</option></select>
      <span class="muted small right" id="count"></span>
    </div>
    <div id="items"></div>`;
  const reload = async () => {
    const q = new URLSearchParams({ folder: libState.folder, state: libState.state, q: libState.q, source: libState.source, offset: libState.offset, limit: 100 });
    const d = await api("GET", "/api/items?" + q);
    $("#count").textContent = `${d.total} élément(s)`;
    if (!d.items.length) { $("#items").innerHTML = `<div class="card empty">Aucun élément${cache.folders.length ? "" : ` — <a href="#/settings/folders">ajoutez un dossier</a>`}.</div>`; return; }
    $("#items").innerHTML = `<div class="table-wrap"><table><thead><tr><th>Élément</th><th>Type</th><th class="num">Taille</th><th>État</th><th>Recherches</th><th>Correspondances</th></tr></thead><tbody>
      ${d.items.map((i) => `<tr class="click" data-id="${i.id}"><td class="name"><span class="ellipsis" title="${esc(i.path)}"><b>${esc(base(i.path))}</b></span><span class="ellipsis tiny muted">${esc(parent(i.path))}${i.within ? " · épisode d'un pack" : ""}${i.source === "client" ? " · torrent du client" : ""}</span></td>
        <td class="small">${esc(KINDS[i.kind] || i.kind)}</td><td class="num">${size(i.size)}</td>
        <td>${badge(ITEM_STATES, i.state)}${i.covered.length ? `<div class="tiny muted">${esc(i.covered.map(indexerName).join(", "))}</div>` : ""}</td>
        <td class="small">${i.pending ? `<span class="badge info">${i.pending} en attente</span> ` : ""}${i.searched ? `${i.searched} faite(s)` : i.pending ? "" : "—"}${i.last_error ? ` <span class="badge bad" title="${esc(i.last_error)}">erreur</span>` : ""}</td>
        <td>${i.review ? `<span class="badge accent">${i.review} à valider</span> ` : ""}${i.reseeded ? `<span class="badge ok">${i.reseeded} remis</span>` : ""}${!i.review && !i.reseeded ? `<span class="muted small">${i.candidates || "—"}</span>` : ""}</td></tr>`).join("")}
      </tbody></table></div>
      <div class="pager"><button class="btn small" id="prev" ${libState.offset ? "" : "disabled"}>← Précédent</button><span class="small muted">${libState.offset + 1}–${libState.offset + d.items.length} / ${d.total}</span><button class="btn small" id="next" ${libState.offset + 100 < d.total ? "" : "disabled"}>Suivant →</button></div>`;
    $$("#items tr[data-id]").forEach((tr) => tr.addEventListener("click", () => itemDrawer(+tr.dataset.id)));
    $("#prev").onclick = () => { libState.offset = Math.max(0, libState.offset - 100); reload(); };
    $("#next").onclick = () => { libState.offset += 100; reload(); };
  };
  let debounce;
  $("#f-q").addEventListener("input", (e) => { clearTimeout(debounce); debounce = setTimeout(() => { libState.q = e.target.value; libState.offset = 0; reload(); }, 250); });
  for (const [id, key] of [["#f-folder", "folder"], ["#f-state", "state"], ["#f-source", "source"]]) {
    $(id).addEventListener("change", (e) => { libState[key] = e.target.value; libState.offset = 0; reload(); });
  }
  $("#b-scan").onclick = () => act(() => api("POST", "/api/scan"), "Scan lancé");
  await reload();
  every(15000, reload);
}

async function itemDrawer(id) {
  if (!cache.indexers.length) await loadRefs();
  await loadUploadCats();
  const render = async () => {
    const d = await api("GET", "/api/items/" + id);
    const i = d.item;
    const files = Object.entries(i.files || {}).sort();
    openDrawer(`
      <h1 style="padding-right:30px;word-break:break-word">${esc(base(i.path))}</h1>
      <p class="muted small" style="word-break:break-all">${esc(i.path)}</p>
      <dl class="kv" style="margin:14px 0">
        <dt>État</dt><dd>${badge(ITEM_STATES, i.state)} ${i.covered.length ? `<span class="small muted">sur ${esc(i.covered.map(indexerName).join(", "))}</span>` : ""}</dd>
        <dt>Type</dt><dd>${esc(KINDS[i.kind] || i.kind)}${i.source === "client" ? " · données d'un torrent du client" : ""}</dd>
        <dt>Taille</dt><dd>${size(i.size)} · ${files.length} fichier(s)</dd>
        ${i.within ? `<dt>Pack</dt><dd>${esc(i.within)}</dd>` : ""}
      </dl>
      <details><summary class="small">Fichiers</summary><div class="files" style="margin-top:8px">${files.map(([p, s]) => `<div><span>${esc(p)}</span><span>${size(s)}</span></div>`).join("")}</div></details>
      <h3>Recherche</h3>
      <div class="row gap"><input class="grow" id="override" placeholder="Requête automatique (titre, année, saison…)" value="${esc(i.query_override)}"><button class="btn primary" id="b-search">Rechercher maintenant</button></div>
      <p class="help">Laissez vide pour la requête automatique (identifiants IMDb/TMDb des .nfo, puis nom). La recherche est faite en arrière-plan, au rythme de chaque indexeur.</p>
      ${d.searches.length ? `<div class="table-wrap" style="margin-top:10px;box-shadow:none"><table><thead><tr><th>Indexeur</th><th>État</th><th>Dernière</th><th>Prochaine</th><th class="num">Résultats</th></tr></thead><tbody>
        ${d.searches.map((s) => `<tr><td>${esc(indexerName(s.indexer_id))}</td><td>${searchState(s, i)}</td><td class="small">${ago(s.last_at)}</td><td class="small">${s.state === "done" || s.state === "pending" || s.state === "forced" ? (s.next_at > Date.now() / 1000 ? ago(s.next_at) : "dès que possible") : "—"}</td><td class="num">${s.results}</td></tr>`).join("")}
      </tbody></table></div>` : ""}
      ${i.source === "library" ? `<h3>Upload C411</h3><div class="row gap wrap" id="up-box"><span class="small muted">Créer une nouvelle release C411 à partir de ces fichiers (brouillon à relire).</span>
        <select id="up-cat"><option value="0">Catégorie automatique</option>${UPCATS.map((c) => `<option value="${c.id}">${esc(c.label)}</option>`).join("")}</select>
        <button class="btn" id="b-upload">Préparer l'upload</button></div>` : ""}
      <h3>Torrents trouvés (${d.candidates.length})</h3>
      ${d.candidates.length ? d.candidates.map((c) => candidateCard(c, false)).join("") : `<div class="empty">Aucun pour l'instant.</div>`}`);
    $("#b-search").onclick = async () => {
      await act(() => api("POST", `/api/items/${id}/search`, { query: $("#override").value }), "Recherche programmée");
      render();
    };
    if ($("#b-upload")) $("#b-upload").onclick = async () => {
      $("#b-upload").disabled = true;
      $("#b-upload").textContent = "Analyse des fichiers…";
      try {
        const u = await act(() => api("POST", `/api/items/${id}/upload`, { category: +$("#up-cat").value }));
        uploadEditor(u.id);
      } catch { $("#b-upload").disabled = false; $("#b-upload").textContent = "Préparer l'upload"; }
    };
    bindCandidateActions($("#drawer-body"), render);
  };
  drawerRefresh = render;
  await render();
}

function searchState(s, item) {
  if (item.covered.includes(s.indexer_id) && s.state !== "forced") return `<span class="badge ok">déjà en partage</span>`;
  const m = { forced: ["demandée", "accent"], pending: ["en attente", "info"], searching: ["en cours", "accent"], done: ["faite", "ok"], error: ["erreur", "bad"], skipped: ["ignorée", ""] }[s.state] || [s.state, ""];
  return `<span class="badge ${m[1]}" title="${esc(s.error)}">${m[0]}</span>${s.error ? `<div class="tiny error">${esc(s.error.slice(0, 80))}</div>` : ""}`;
}

function candidateCard(c, withItem) {
  const m = c.match;
  let pairs = "";
  if (m) {
    const rows = Object.entries(m.pairs || {}).sort().map(([t, l]) => `<span title="${esc(t)}">${esc(t)}</span><span class="arrow">→</span><span title="${esc(l)}">${t === l ? `<span class="muted">même chemin</span>` : esc(l)}</span>`);
    (m.absent || []).forEach((t) => rows.push(`<span class="absent">${esc(t)}</span><span class="arrow">✗</span><span class="absent">absent localement</span>`));
    (m.skipped || []).forEach((t) => rows.push(`<span class="skipped">${esc(t)}</span><span class="arrow">–</span><span class="skipped">ignoré</span>`));
    pairs = `<details style="margin-top:8px"><summary class="small">Correspondance des fichiers (${Object.keys(m.pairs || {}).length})</summary><div class="pairs" style="margin-top:8px">${rows.join("")}</div></details>`;
  }
  const actions = [];
  if (c.status === "review") actions.push(`<button class="btn small primary" data-cand="${c.id}" data-act="accept">Valider et injecter</button>`, `<button class="btn small danger" data-cand="${c.id}" data-act="reject">Rejeter</button>`);
  if (["failed", "rejected", "removed"].includes(c.status) && m) actions.push(`<button class="btn small" data-cand="${c.id}" data-act="accept">Réessayer</button>`);
  if (c.status === "verified_partial") actions.push(`<button class="btn small" data-cand="${c.id}" data-act="start">Démarrer quand même</button>`);
  const cov = Math.round((c.coverage || 0) * 100);
  return `<div class="cand"><div class="cand-head"><div class="grow"><div class="t">${esc(c.title)}</div>
      <div class="small muted">${esc(c.indexer_name)} · ${size(c.size)}${c.seeders >= 0 ? ` · ${c.seeders} seeders` : ""} · ${ago(c.updated_at)}${c.details_url && /^https?:/.test(c.details_url) ? ` · <a href="${esc(c.details_url)}" target="_blank" rel="noopener noreferrer">fiche</a>` : ""}</div>
      ${withItem ? `<div class="small" style="margin-top:4px">Élément : <a href="#" data-item="${c.item_id}">${esc(base(c.item_path))}</a></div>` : ""}</div>
    <div style="text-align:right">${badge(CAND, c.status)}${m ? `<div class="tiny muted" style="margin-top:4px"><span class="meter ${cov < 100 ? "warn" : ""}"><span style="width:${cov}%"></span></span> ${cov}%</div>` : ""}</div></div>
    ${c.reason ? `<div class="small muted" style="margin-top:6px">${esc(c.reason)}</div>` : ""}${pairs}
    ${actions.length ? `<div class="form-actions" style="margin-top:10px">${actions.join("")}</div>` : ""}</div>`;
}

function bindCandidateActions(root, after) {
  $$("[data-cand]", root).forEach((b) => b.addEventListener("click", async () => {
    b.disabled = true;
    const msg = { accept: "Ajouté à la file d'injection", reject: "Rejeté (ne sera plus proposé)", start: "Torrent démarré" }[b.dataset.act];
    try { await act(() => api("POST", `/api/candidates/${b.dataset.cand}/${b.dataset.act}`), msg); } finally { after && after(); }
  }));
}

// ---------- review ----------
async function review(args) {
  await loadRefs();
  const tab = args[0] || "review";
  const tabs = [["review", "À valider"], ["verifying", "En cours"], ["seeding", "En partage"], ["verified_partial", "Partiels vérifiés"], ["rejected", "Rejetés"], ["failed", "Échecs"], ["already_present", "Déjà présents"]];
  const render = async () => {
    const d = await api("GET", "/api/dashboard");
    updateSide(d);
    const counts = d.candidates;
    const statuses = tab === "verifying" ? ["queued", "verifying"] : [tab];
    const lists = await Promise.all(statuses.map((s) => api("GET", "/api/candidates?status=" + s)));
    const list = lists.flat();
    $("#view").innerHTML = `
      <div class="page-head"><div><h1>Correspondances</h1><p class="muted">Torrents dont les fichiers correspondent à vos données. Les correspondances complètes sont injectées automatiquement si l'option est active.</p></div></div>
      <div class="tabs">${tabs.map(([k, l]) => `<a href="#/review/${k}" class="${k === tab ? "active" : ""}">${l}<span class="count">${k === "verifying" ? (counts.queued || 0) + (counts.verifying || 0) : counts[k] || 0}</span></a>`).join("")}</div>
      ${tab === "review" && list.length > 1 ? `<div class="toolbar"><button class="btn" id="accept-all">Valider les ${list.filter((c) => c.coverage >= 0.999).length} correspondances complètes</button></div>` : ""}
      <div id="cands">${list.length ? list.map((c) => candidateCard(c, true)).join("") : `<div class="card empty">Rien ici.</div>`}</div>`;
    bindCandidateActions($("#cands"), render);
    const all = $("#accept-all");
    if (all) all.onclick = async () => {
      all.disabled = true;
      for (const c of list.filter((c) => c.coverage >= 0.999)) await api("POST", `/api/candidates/${c.id}/accept`).catch(() => {});
      toast("Ajoutées à la file d'injection", "ok");
      render();
    };
  };
  await render();
  every(8000, render);
}

// ---------- torrents ----------
let torState = { group: "indexer", q: "", state: "" };
async function torrents() {
  $("#view").innerHTML = `
    <div class="page-head"><div><h1>Torrents</h1><p class="muted">Vue combinée de tous vos clients.</p></div><button class="btn right" id="b-refresh">Rafraîchir</button></div>
    <div class="toolbar">
      <input type="search" id="t-q" placeholder="Filtrer…" value="${esc(torState.q)}">
      <select id="t-state"><option value="">Tous les états</option>${Object.entries(TSTATE).map(([k, [l]]) => `<option value="${k}" ${k === torState.state ? "selected" : ""}>${l}</option>`).join("")}</select>
      <label class="small muted">Grouper par <select id="t-group">${[["indexer", "Tracker"], ["category", "Catégorie"], ["client", "Client"], ["state", "État"], ["none", "Aucun"]].map(([k, l]) => `<option value="${k}" ${k === torState.group ? "selected" : ""}>${l}</option>`).join("")}</select></label>
      <span class="muted small right" id="t-count"></span>
    </div><div id="t-list"></div>`;
  const render = async () => {
    const all = await api("GET", "/api/torrents");
    const q = torState.q.toLowerCase();
    const list = all.filter((t) => (!q || t.name.toLowerCase().includes(q) || (t.tags || []).join(" ").toLowerCase().includes(q)) && (!torState.state || t.state === torState.state));
    const totalUp = list.reduce((a, t) => a + t.up_speed, 0);
    $("#t-count").textContent = `${list.length} torrent(s) · ${size(list.reduce((a, t) => a + t.size, 0))} · ↑ ${speed(totalUp)}`;
    const key = (t) => ({ indexer: t.indexer || t.tracker_host || "Tracker inconnu", category: t.category || "Sans catégorie", client: t.client, state: (TSTATE[t.state] || [t.state])[0], none: "" })[torState.group];
    const groups = new Map();
    list.sort((a, b) => a.name.localeCompare(b.name)).forEach((t) => { const k = key(t); if (!groups.has(k)) groups.set(k, []); groups.get(k).push(t); });
    if (!list.length) { $("#t-list").innerHTML = `<div class="card empty">Aucun torrent.</div>`; return; }
    $("#t-list").innerHTML = `<div class="table-wrap"><table><thead><tr><th>Nom</th><th>Client</th><th>État</th><th class="num">Taille</th><th class="num">Ratio</th><th class="num">↑</th><th class="num">↓</th><th></th></tr></thead><tbody>
      ${[...groups.entries()].sort((a, b) => a[0].localeCompare(b[0])).map(([g, ts]) => `${torState.group !== "none" ? `<tr class="group"><td colspan="8">${esc(g)} <span class="muted">· ${ts.length} · ${size(ts.reduce((a, t) => a + t.size, 0))}</span></td></tr>` : ""}
        ${ts.map((t) => `<tr><td class="name"><span class="ellipsis" title="${esc(t.name)}">${esc(t.name)}</span><span class="ellipsis tiny muted">${esc(t.save_path)}${(t.tags || []).length ? " · " + esc(t.tags.join(", ")) : ""}</span></td>
          <td class="small">${esc(t.client)}</td><td>${badge(TSTATE, t.state)}${t.progress < 1 ? ` <span class="tiny muted">${(t.progress * 100).toFixed(1)}%</span>` : ""}${t.error ? `<div class="tiny error">${esc(t.error)}</div>` : ""}</td>
          <td class="num">${size(t.size)}</td><td class="num">${t.ratio.toFixed(2)}</td><td class="num small">${speed(t.up_speed)}</td><td class="num small">${speed(t.dl_speed)}</td>
          <td class="num"><button class="btn small ghost" data-t="${esc(t.hash)}" data-c="${t.client_id}" data-a="${t.state === "paused" ? "start" : "stop"}">${t.state === "paused" ? "▶" : "❚❚"}</button><button class="btn small ghost" data-t="${esc(t.hash)}" data-c="${t.client_id}" data-a="recheck" title="Vérifier">↻</button><button class="btn small ghost danger" data-t="${esc(t.hash)}" data-c="${t.client_id}" data-a="remove" title="Retirer (les fichiers sont conservés)">✕</button></td></tr>`).join("")}`).join("")}
      </tbody></table></div>`;
    $$("[data-t]").forEach((b) => b.addEventListener("click", async () => {
      if (b.dataset.a === "remove" && !confirm("Retirer ce torrent du client ? Les fichiers sur le disque sont conservés.")) return;
      await act(() => api("POST", "/api/torrents/action", { client_id: +b.dataset.c, hash: b.dataset.t, action: b.dataset.a }), "Demande envoyée");
      setTimeout(render, 1500);
    }));
  };
  let debounce;
  $("#t-q").addEventListener("input", (e) => { clearTimeout(debounce); debounce = setTimeout(() => { torState.q = e.target.value; render(); }, 200); });
  $("#t-state").onchange = (e) => { torState.state = e.target.value; render(); };
  $("#t-group").onchange = (e) => { torState.group = e.target.value; render(); };
  $("#b-refresh").onclick = async () => { await api("POST", "/api/refresh"); toast("Rafraîchissement demandé"); setTimeout(render, 2500); };
  await render();
  every(10000, render);
}

// ---------- manual search ----------
async function search() {
  await loadRefs();
  $("#view").innerHTML = `
    <div class="page-head"><div><h1>Recherche</h1><p class="muted">Recherche manuelle sur vos indexeurs ; envoyez un résultat directement à un client.</p></div></div>
    <form class="card" id="s-form"><div class="form-grid">
      <label class="field" style="grid-column:1/-1">Recherche<input id="s-q" required placeholder="Titre, année…"></label>
      <label class="field">Mode<select id="s-mode"><option value="search">Général</option><option value="movie">Films</option><option value="tvsearch">Séries</option><option value="music">Musique</option><option value="book">Livres</option></select></label>
      <label class="field">Catégories Torznab (optionnel)<input id="s-cats" placeholder="ex. 2000,5000"></label>
    </div>
    <div class="row gap wrap" style="margin-top:12px">${cache.indexers.filter((x) => x.enabled).map((x) => `<label class="check small"><input type="checkbox" class="s-ix" value="${x.id}" checked><span>${esc(x.name)}</span></label>`).join("") || `<span class="muted">Aucun indexeur actif.</span>`}</div>
    <div class="form-actions"><button class="btn primary">Rechercher</button><span class="muted small" id="s-status"></span></div></form>
    <div id="s-results" style="margin-top:16px"></div>`;
  $("#s-form").addEventListener("submit", async (e) => {
    e.preventDefault();
    const ids = $$(".s-ix:checked").map((c) => c.value).join(",");
    $("#s-status").textContent = "Recherche…";
    try {
      const r = await api("GET", "/api/search?" + new URLSearchParams({ q: $("#s-q").value, mode: $("#s-mode").value, cats: $("#s-cats").value, indexers: ids }));
      const errs = Object.entries(r.errors).map(([k, v]) => `${k} : ${v}`);
      $("#s-status").textContent = `${r.results.length} résultat(s)` + (errs.length ? " · " + errs.join(" · ") : "");
      $("#s-results").innerHTML = r.results.length ? `<div class="table-wrap"><table><thead><tr><th>Titre</th><th>Indexeur</th><th class="num">Taille</th><th class="num">S / L</th><th>Date</th><th></th></tr></thead><tbody>
        ${r.results.map((x, i) => `<tr><td class="name"><span class="ellipsis" title="${esc(x.title)}">${esc(x.title)}</span>${x.freeleech ? `<span class="badge ok">freeleech</span>` : ""}${x.in_client ? ` <span class="badge">dans ${esc(x.in_client)}</span>` : ""}</td>
          <td class="small">${esc(x.indexer)}</td><td class="num">${size(x.size)}</td><td class="num">${x.seeders >= 0 ? x.seeders : "?"} / ${x.leechers >= 0 ? x.leechers : "?"}</td>
          <td class="small">${x.published_at && !x.published_at.startsWith("0001") ? ago(x.published_at) : "—"}</td>
          <td class="num"><button class="btn small" data-grab="${i}">Envoyer</button>${x.details_url && /^https?:/.test(x.details_url) ? ` <a class="small" href="${esc(x.details_url)}" target="_blank" rel="noopener noreferrer">fiche</a>` : ""}</td></tr>`).join("")}</tbody></table></div>` : "";
      $$("[data-grab]").forEach((b) => b.addEventListener("click", () => grabDialog(r.results[+b.dataset.grab])));
    } catch (err) {
      $("#s-status").textContent = err.message;
    }
  });
}

function grabDialog(x) {
  openDrawer(`<h1>Envoyer au client</h1><p class="muted" style="word-break:break-word">${esc(x.title)} · ${size(x.size)}</p>
    <div class="form-grid" style="margin-top:16px">
      <label class="field">Client<select id="g-client">${cache.clients.filter((c) => c.enabled).map((c) => `<option value="${c.id}">${esc(c.name)}</option>`).join("")}</select></label>
      <label class="field">Catégorie<input id="g-cat" placeholder="celle du client par défaut"></label>
      <label class="field" style="grid-column:1/-1">Dossier de téléchargement (vu par TorrentLinker)<input id="g-path" placeholder="dossier par défaut des réglages ou du client"></label>
      <label class="check"><input type="checkbox" id="g-paused"><span>Ajouter en pause</span></label>
    </div>
    <div class="form-actions"><button class="btn primary" id="g-go">Envoyer</button></div>`);
  $("#g-go").onclick = async () => {
    await act(() => api("POST", "/api/grab", { token: x.token, client_id: +$("#g-client").value, category: $("#g-cat").value, save_path: $("#g-path").value, paused: $("#g-paused").checked }), "Envoyé au client");
    closeDrawer();
  };
}

// ---------- settings ----------
async function settings(args) {
  const tab = args[0] || "folders";
  const tabs = [["folders", "Bibliothèque"], ["clients", "Clients torrent"], ["indexers", "Indexeurs"], ["engine", "Moteur"], ["upload", "Upload C411"], ["account", "Compte"]];
  $("#view").innerHTML = `<div class="page-head"><div><h1>Réglages</h1></div></div>
    <div class="tabs">${tabs.map(([k, l]) => `<a href="#/settings/${k}" class="${k === tab ? "active" : ""}">${l}</a>`).join("")}</div><div id="s-body"></div>`;
  await loadRefs();
  await ({ folders: settingsFolders, clients: settingsClients, indexers: settingsIndexers, engine: settingsEngine, upload: settingsUpload, account: settingsAccount }[tab] || settingsFolders)();
}

const DEPTHS = [[-1, "Automatique (détection films, saisons, épisodes)"], [0, "Le dossier entier est un élément"], [1, "Chaque entrée du dossier"], [2, "Deux niveaux (ex. Artiste/Album)"], [3, "Trois niveaux"]];

async function settingsFolders() {
  const list = cache.folders;
  $("#s-body").innerHTML = `
    <div class="card"><h2>Dossiers de bibliothèque</h2>
      ${list.length ? list.map((f) => `<div class="list-row"><div class="grow"><b class="mono">${esc(f.path)}</b>
        <div class="small muted">${esc(KINDS[f.kind] || f.kind)} · ${esc((DEPTHS.find((d) => d[0] === f.depth) || [0, "profondeur " + f.depth])[1])} · ${f.items} élément(s) · scanné ${ago(f.last_scan)}${f.enabled ? "" : " · désactivé"}</div>
        ${f.last_error ? `<div class="small error">${esc(f.last_error)}</div>` : ""}</div>
        <button class="btn small" data-edit="${f.id}">Modifier</button><button class="btn small danger" data-del="${f.id}">Retirer</button></div>`).join("") : `<div class="empty">Aucun dossier.</div>`}
    </div>
    <div class="card" style="margin-top:16px"><h2 id="f-title">Ajouter un dossier</h2>
      <div class="form-grid">
        <label class="field" style="grid-column:1/-1">Chemin (tel que vu par TorrentLinker, ex. /data/films)
          <div class="row gap"><input class="grow mono" id="f-path" placeholder="/data/films"><button class="btn" type="button" id="f-browse">Parcourir…</button></div>
          <div id="f-picker" class="picker" hidden></div></label>
        <label class="field">Contenu<select id="f-kind">${Object.entries(KINDS).map(([k, l]) => `<option value="${k}">${l}</option>`).join("")}</select></label>
        <label class="field">Découpage en éléments<select id="f-depth">${DEPTHS.map(([d, l]) => `<option value="${d}" ${d === 1 ? "selected" : ""}>${l}</option>`).join("")}</select></label>
        <label class="check" style="align-self:end"><input type="checkbox" id="f-enabled" checked><span>Actif</span></label>
      </div>
      <div class="form-actions"><button class="btn primary" id="f-save">Ajouter</button><button class="btn ghost" id="f-cancel" hidden>Annuler</button></div></div>`;
  let editing = 0;
  const fill = (f) => {
    editing = f ? f.id : 0;
    $("#f-title").textContent = f ? "Modifier le dossier" : "Ajouter un dossier";
    $("#f-save").textContent = f ? "Enregistrer" : "Ajouter";
    $("#f-cancel").hidden = !f;
    $("#f-path").value = f ? f.path : "";
    $("#f-kind").value = f ? f.kind : "movie";
    $("#f-depth").value = f ? f.depth : 1;
    $("#f-enabled").checked = f ? f.enabled : true;
  };
  fill(null);
  $$("[data-edit]").forEach((b) => (b.onclick = () => { fill(list.find((f) => f.id === +b.dataset.edit)); $("#f-path").scrollIntoView({ behavior: "smooth" }); }));
  $$("[data-del]").forEach((b) => (b.onclick = async () => {
    if (!confirm("Retirer ce dossier de la bibliothèque ? Aucun fichier n'est supprimé.")) return;
    await act(() => api("DELETE", "/api/folders/" + b.dataset.del), "Dossier retiré");
    settings(["folders"]);
  }));
  $("#f-cancel").onclick = () => fill(null);
  $("#f-browse").onclick = () => browse($("#f-path").value || "/");
  async function browse(p) {
    const d = await act(() => api("GET", "/api/fs?path=" + encodeURIComponent(p)));
    $("#f-path").value = d.path;
    $("#f-picker").hidden = false;
    $("#f-picker").innerHTML = (d.path !== "/" ? `<div data-p="${esc(d.parent)}">⬑ ..</div>` : "") + d.dirs.map((x) => `<div data-p="${esc((d.path === "/" ? "" : d.path) + "/" + x)}">📁 ${esc(x)}</div>`).join("");
    $$("#f-picker [data-p]").forEach((el) => (el.onclick = () => browse(el.dataset.p)));
  }
  $("#f-save").onclick = async () => {
    const body = { path: $("#f-path").value, kind: $("#f-kind").value, depth: +$("#f-depth").value, enabled: $("#f-enabled").checked };
    await act(() => api(editing ? "PUT" : "POST", "/api/folders" + (editing ? "/" + editing : ""), body), "Enregistré, scan lancé");
    settings(["folders"]);
  };
}

const CLIENT_KINDS = { qbittorrent: ["qBittorrent", "http://qbittorrent:8080"], transmission: ["Transmission", "http://transmission:9091"], deluge: ["Deluge (interface web)", "http://deluge:8112"] };
const LAYOUTS = [["auto", "Automatique (renommer si possible, sinon liens)"], ["rename", "Renommer dans le client (qBittorrent, Deluge)"], ["symlink", "Dossier de liens symboliques"], ["hardlink", "Dossier de liens physiques"]];

async function settingsClients() {
  const list = cache.clients;
  $("#s-body").innerHTML = `
    <div class="card"><h2>Clients torrent</h2>
      ${list.length ? list.map((c) => `<div class="list-row"><div class="grow"><b>${esc(c.name)}</b> <span class="muted small">${esc(CLIENT_KINDS[c.kind]?.[0] || c.kind)} · ${esc(c.url)}${c.version ? " · " + esc(c.version) : ""}</span>
        ${c.last_error ? `<div class="small error">${esc(c.last_error)}</div>` : ""}<div class="tiny muted">${c.mappings.length ? c.mappings.map((m) => `${esc(m.local)} ⇄ ${esc(m.remote)}`).join(" · ") : "aucune correspondance de chemins"}</div></div>
        ${c.enabled ? "" : `<span class="badge">désactivé</span>`}<button class="btn small" data-edit="${c.id}">Modifier</button><button class="btn small danger" data-del="${c.id}">Supprimer</button></div>`).join("") : `<div class="empty">Aucun client.</div>`}
    </div>
    <div class="card" style="margin-top:16px"><h2 id="c-title">Ajouter un client</h2>
      <div class="form-grid">
        <label class="field">Nom<input id="c-name" placeholder="qBittorrent"></label>
        <label class="field">Logiciel<select id="c-kind">${Object.entries(CLIENT_KINDS).map(([k, [l]]) => `<option value="${k}">${l}</option>`).join("")}</select></label>
        <label class="field" style="grid-column:span 2">Adresse<input id="c-url"></label>
        <label class="field" id="c-user-f">Utilisateur<input id="c-user" autocomplete="off"></label>
        <label class="field">Mot de passe<input id="c-pass" type="password" autocomplete="new-password"></label>
        <label class="field" style="grid-column:span 2">Disposition des reseeds<select id="c-layout">${LAYOUTS.map(([k, l]) => `<option value="${k}">${l}</option>`).join("")}</select></label>
        <label class="field">Catégorie / label (optionnel)<input id="c-cat"></label>
        <label class="check" style="align-self:end"><input type="checkbox" id="c-enabled" checked><span>Actif</span></label>
      </div>
      <h3>Correspondance des chemins</h3>
      <p class="help" style="margin-bottom:8px">Si le client tourne dans un autre conteneur, indiquez où il voit les mêmes dossiers. Ex. <span class="mono">/data/films</span> ici ⇄ <span class="mono">/downloads/films</span> dans le client.</p>
      <div id="c-maps"></div><button class="btn small" type="button" id="c-addmap">+ Ajouter une correspondance</button>
      <div class="form-actions"><button class="btn primary" id="c-save">Ajouter</button><button class="btn" id="c-test">Tester la connexion</button><button class="btn ghost" id="c-cancel" hidden>Annuler</button><span class="small" id="c-result"></span></div></div>`;
  let editing = 0;
  const mapRow = (m = { local: "", remote: "" }) => {
    const row = document.createElement("div");
    row.className = "mapping-row";
    row.innerHTML = `<input class="mono m-local" placeholder="Chemin ici (TorrentLinker)" value="${esc(m.local)}"><input class="mono m-remote" placeholder="Chemin dans le client" value="${esc(m.remote)}"><button class="btn small ghost danger" type="button">✕</button>`;
    row.querySelector("button").onclick = () => row.remove();
    $("#c-maps").appendChild(row);
  };
  const fill = (c) => {
    editing = c ? c.id : 0;
    $("#c-title").textContent = c ? "Modifier le client" : "Ajouter un client";
    $("#c-save").textContent = c ? "Enregistrer" : "Ajouter";
    $("#c-cancel").hidden = !c;
    $("#c-name").value = c ? c.name : "";
    $("#c-kind").value = c ? c.kind : "qbittorrent";
    $("#c-url").value = c ? c.url : "";
    $("#c-url").placeholder = CLIENT_KINDS[$("#c-kind").value][1];
    $("#c-user").value = c ? c.username : "";
    $("#c-pass").value = c ? c.password : "";
    $("#c-layout").value = c ? c.layout : "auto";
    $("#c-cat").value = c ? c.category : "";
    $("#c-enabled").checked = c ? c.enabled : true;
    $("#c-maps").innerHTML = "";
    (c ? c.mappings : []).forEach(mapRow);
    $("#c-result").textContent = "";
    $("#c-user-f").hidden = $("#c-kind").value === "deluge";
  };
  $("#c-kind").onchange = () => { $("#c-url").placeholder = CLIENT_KINDS[$("#c-kind").value][1]; $("#c-user-f").hidden = $("#c-kind").value === "deluge"; };
  fill(null);
  const body = () => ({
    name: $("#c-name").value || CLIENT_KINDS[$("#c-kind").value][0], kind: $("#c-kind").value, url: $("#c-url").value, username: $("#c-user").value, password: $("#c-pass").value,
    layout: $("#c-layout").value, category: $("#c-cat").value, enabled: $("#c-enabled").checked,
    mappings: $$(".mapping-row").map((r) => ({ local: $(".m-local", r).value.trim(), remote: $(".m-remote", r).value.trim() })).filter((m) => m.local || m.remote),
  });
  $("#c-addmap").onclick = () => mapRow();
  $("#c-cancel").onclick = () => fill(null);
  $$("[data-edit]").forEach((b) => (b.onclick = () => { fill(list.find((c) => c.id === +b.dataset.edit)); $("#c-name").scrollIntoView({ behavior: "smooth" }); }));
  $$("[data-del]").forEach((b) => (b.onclick = async () => {
    if (!confirm("Supprimer ce client de TorrentLinker ? Ses torrents ne sont pas touchés.")) return;
    await act(() => api("DELETE", "/api/clients/" + b.dataset.del), "Client supprimé");
    settings(["clients"]);
  }));
  $("#c-test").onclick = async () => {
    $("#c-result").textContent = "Test…";
    try {
      const r = await api("POST", "/api/clients/test", { ...body(), id: editing });
      $("#c-result").innerHTML = `<span class="badge ok">OK</span> ${esc(r.version)}, ${r.torrents} torrents` + (r.unmapped_paths && r.unmapped_paths.length ? `<div class="small muted" style="margin-top:4px">Dossiers du client introuvables ici (ajoutez une correspondance) : <span class="mono">${esc(r.unmapped_paths.join(", "))}</span></div>` : "");
    } catch (e) {
      $("#c-result").innerHTML = `<span class="error">${esc(e.message)}</span>`;
    }
  };
  $("#c-save").onclick = async () => {
    await act(() => api(editing ? "PUT" : "POST", "/api/clients" + (editing ? "/" + editing : ""), body()), "Client enregistré");
    settings(["clients"]);
  };
}

async function settingsIndexers() {
  const list = cache.indexers;
  $("#s-body").innerHTML = `
    <div class="card"><h2>Indexeurs Torznab</h2>
      ${list.length ? list.map((x) => `<div class="list-row"><div class="grow"><b>${esc(x.name)}</b> <span class="muted small mono">${esc(x.url)}</span>
        <div class="tiny muted">1 requête / ${x.min_interval} s${x.hourly_limit ? ` · max ${x.hourly_limit}/h` : ""} · tracker : ${x.tracker_hosts.length ? esc(x.tracker_hosts.join(", ")) : "identifié au premier .torrent"}${x.last_ok ? " · OK " + ago(x.last_ok) : ""}</div>
        ${x.last_error ? `<div class="small error">${esc(x.last_error)}</div>` : ""}</div>
        ${x.enabled ? "" : `<span class="badge">désactivé</span>`}<button class="btn small" data-edit="${x.id}">Modifier</button><button class="btn small danger" data-del="${x.id}">Supprimer</button></div>`).join("") : `<div class="empty">Aucun indexeur.</div>`}
    </div>
    <div class="grid cols-2" style="margin-top:16px">
    <div class="card"><h2 id="i-title">Ajouter un indexeur</h2>
      <div class="form-grid">
        <label class="field">Nom<input id="i-name" placeholder="Mon tracker"></label>
        <label class="field">Clé API<input id="i-key" type="password" autocomplete="off"></label>
        <label class="field" style="grid-column:1/-1">URL Torznab<input id="i-url" class="mono" placeholder="https://tracker.example/api/torznab ou http://prowlarr:9696/1/api"></label>
        <label class="field">Intervalle entre requêtes (s)<input id="i-int" type="number" min="0.5" step="0.5" value="3"></label>
        <label class="field">Maximum par heure (0 = illimité)<input id="i-hour" type="number" min="0" value="0"></label>
        <label class="field" style="grid-column:1/-1">Domaines du tracker (annonces), séparés par des virgules<input id="i-hosts" class="mono" placeholder="appris automatiquement"></label>
        <label class="check"><input type="checkbox" id="i-enabled" checked><span>Actif</span></label>
      </div>
      <p class="help">Les domaines d'annonce permettent de savoir quels torrents du client appartiennent déjà à cet indexeur (pour ne pas rechercher ce qui est déjà partagé dessus).</p>
      <div class="form-actions"><button class="btn primary" id="i-save">Ajouter</button><button class="btn" id="i-test">Tester</button><button class="btn ghost" id="i-cancel" hidden>Annuler</button><span class="small" id="i-result"></span></div></div>
    <div class="card"><h2>Importer depuis Prowlarr ou Jackett</h2>
      <div class="form-grid">
        <label class="field">Source<select id="imp-kind"><option value="prowlarr">Prowlarr</option><option value="jackett">Jackett</option></select></label>
        <label class="field">Adresse<input id="imp-url" placeholder="http://prowlarr:9696"></label>
        <label class="field" style="grid-column:1/-1">Clé API<input id="imp-key" type="password" autocomplete="off"></label>
      </div>
      <div class="form-actions"><button class="btn" id="imp-list">Lister</button><button class="btn primary" id="imp-save">Importer tous</button></div>
      <div id="imp-out" class="small" style="margin-top:10px"></div></div></div>`;
  let editing = 0;
  const fill = (x) => {
    editing = x ? x.id : 0;
    $("#i-title").textContent = x ? "Modifier l'indexeur" : "Ajouter un indexeur";
    $("#i-save").textContent = x ? "Enregistrer" : "Ajouter";
    $("#i-cancel").hidden = !x;
    $("#i-name").value = x ? x.name : "";
    $("#i-url").value = x ? x.url : "";
    $("#i-key").value = x ? x.apikey : "";
    $("#i-int").value = x ? x.min_interval : 3;
    $("#i-hour").value = x ? x.hourly_limit : 0;
    $("#i-hosts").value = x ? x.tracker_hosts.join(", ") : "";
    $("#i-enabled").checked = x ? x.enabled : true;
    $("#i-result").textContent = "";
  };
  fill(null);
  const body = () => ({ id: editing, name: $("#i-name").value, url: $("#i-url").value, apikey: $("#i-key").value, min_interval: +$("#i-int").value, hourly_limit: +$("#i-hour").value,
    tracker_hosts: $("#i-hosts").value.split(",").map((s) => s.trim()).filter(Boolean), enabled: $("#i-enabled").checked, categories: (list.find((x) => x.id === editing) || {}).categories || {} });
  $("#i-cancel").onclick = () => fill(null);
  $$("[data-edit]").forEach((b) => (b.onclick = () => fill(list.find((x) => x.id === +b.dataset.edit))));
  $$("[data-del]").forEach((b) => (b.onclick = async () => {
    if (!confirm("Supprimer cet indexeur ?")) return;
    await act(() => api("DELETE", "/api/indexers/" + b.dataset.del), "Indexeur supprimé");
    settings(["indexers"]);
  }));
  $("#i-test").onclick = async () => {
    $("#i-result").textContent = "Test…";
    try {
      const b = body();
      const r = await api("POST", "/api/indexers/test", b);
      $("#i-result").innerHTML = `<span class="badge ok">OK</span> ${esc(r.modes.join(", "))} · ${r.categories} catégories`;
    } catch (e) {
      $("#i-result").innerHTML = `<span class="error">${esc(e.message)}</span>`;
    }
  };
  $("#i-save").onclick = async () => {
    await act(() => api(editing ? "PUT" : "POST", "/api/indexers" + (editing ? "/" + editing : ""), body()), "Indexeur enregistré");
    settings(["indexers"]);
  };
  const imp = (save) => api("POST", "/api/indexers/import", { kind: $("#imp-kind").value, url: $("#imp-url").value, apikey: $("#imp-key").value, save });
  $("#imp-list").onclick = async () => {
    const r = await act(() => imp(false));
    $("#imp-out").innerHTML = r.length ? r.map((d) => `<div>• ${esc(d.name)} <span class="mono muted">${esc(d.url)}</span></div>`).join("") : "Aucun indexeur torrent actif.";
  };
  $("#imp-save").onclick = async () => {
    const r = await act(() => imp(true));
    toast(`${r.added} indexeur(s) ajouté(s)`, "ok");
    settings(["indexers"]);
  };
}

async function settingsEngine() {
  const s = await api("GET", "/api/settings");
  const clients = cache.clients;
  $("#s-body").innerHTML = `
    <div class="card"><h2>Automatisation</h2><div class="form-grid">
      <label class="check"><input type="checkbox" id="e-auto" ${s.auto_inject ? "checked" : ""}><span>Injecter automatiquement les correspondances complètes<small>Elles sont toujours vérifiées par le client à 100 % avant de partager.</small></span></label>
      <label class="check"><input type="checkbox" id="e-autop" ${s.auto_inject_partial ? "checked" : ""}><span>Injecter aussi les correspondances partielles<small>Sinon elles attendent votre validation.</small></span></label>
      <label class="check"><input type="checkbox" id="e-partial" ${s.search_partial ? "checked" : ""}><span>Chercher des correspondances partielles<small>Torrents plus gros que l'élément (ex. pack de saison incomplet). Plus de requêtes.</small></span></label>
      <label class="check"><input type="checkbox" id="e-cross" ${s.cross_seed ? "checked" : ""}><span>Cross-seed entre indexeurs<small>Chercher sur chaque indexeur ce qui n'y est pas encore partagé, même si un autre tracker le partage.</small></span></label>
      <label class="check"><input type="checkbox" id="e-crossc" ${s.cross_seed_from_client ? "checked" : ""}><span>Inclure les torrents du client hors bibliothèque<small>Leurs données deviennent des éléments à cross-seeder.</small></span></label>
    </div></div>
    <div class="card" style="margin-top:16px"><h2>Rythme</h2><div class="form-grid">
      <label class="field">Scan de la bibliothèque (minutes)<input type="number" id="e-scan" min="5" value="${s.scan_interval_min}"></label>
      <label class="field">Lecture des clients (secondes)<input type="number" id="e-client" min="15" value="${s.client_refresh_sec}"></label>
      <label class="field">Relancer une recherche après (jours)<input type="number" id="e-research" min="1" value="${s.research_days}"></label>
    </div></div>
    <div class="card" style="margin-top:16px"><h2>Correspondance et vérification</h2><div class="form-grid">
      <label class="field">Tolérance sur la taille totale (%)<input type="number" id="e-tol" min="0" max="50" step="0.5" value="${(s.size_tolerance * 100).toFixed(1)}"></label>
      <label class="field">Couverture minimale d'un partiel (%)<input type="number" id="e-cov" min="1" max="100" value="${Math.round(s.min_partial_coverage * 100)}"></label>
      <label class="field">Vérification locale avant l'ajout<select id="e-verify"><option value="spot">Échantillon de pièces (recommandé)</option><option value="full">Toutes les pièces (lit tout le fichier)</option><option value="none">Aucune (seul le client vérifie)</option></select></label>
      <label class="field" style="grid-column:1/-1">Fichiers ignorés (motifs, un par ligne)<textarea id="e-ignore" rows="4" class="mono">${esc((s.ignore || []).join("\n"))}</textarea></label>
    </div></div>
    <div class="card" style="margin-top:16px"><h2>Ajout au client</h2><div class="form-grid">
      <label class="field">Client des reseeds<select id="e-client-id"><option value="0">Premier client actif</option>${clients.map((c) => `<option value="${c.id}" ${c.id === s.reseed_client_id ? "selected" : ""}>${esc(c.name)}</option>`).join("")}</select></label>
      <label class="field">Étiquettes ajoutées (virgules)<input id="e-tags" value="${esc((s.tags || []).join(", "))}"></label>
      <label class="field" style="grid-column:1/-1">Dossier de liens (hors bibliothèque, visible par le client)<input id="e-links" class="mono" value="${esc(s.link_dir)}" placeholder="/data/.torrentlinker-links"></label>
      <label class="field" style="grid-column:1/-1">Dossier de téléchargement par défaut (recherche manuelle)<input id="e-dl" class="mono" value="${esc(s.download_dir)}" placeholder="celui du client"></label>
    </div><p class="help">Le dossier de liens sert quand les noms du torrent diffèrent des vôtres et que le client ne sait pas renommer (Transmission), ou pour les correspondances partielles. Pour des liens physiques, il doit être sur le même disque que la bibliothèque.</p></div>
    <div class="form-actions"><button class="btn primary" id="e-save">Enregistrer</button></div>`;
  $("#e-verify").value = s.local_verify;
  $("#e-save").onclick = async () => {
    const body = {
      ...s, auto_inject: $("#e-auto").checked, auto_inject_partial: $("#e-autop").checked, search_partial: $("#e-partial").checked, cross_seed: $("#e-cross").checked,
      cross_seed_from_client: $("#e-crossc").checked, scan_interval_min: +$("#e-scan").value, client_refresh_sec: +$("#e-client").value, research_days: +$("#e-research").value,
      size_tolerance: +$("#e-tol").value / 100, min_partial_coverage: +$("#e-cov").value / 100, local_verify: $("#e-verify").value,
      ignore: $("#e-ignore").value.split("\n").map((x) => x.trim()).filter(Boolean), reseed_client_id: +$("#e-client-id").value,
      tags: $("#e-tags").value.split(",").map((x) => x.trim()).filter(Boolean), link_dir: $("#e-links").value.trim(), download_dir: $("#e-dl").value.trim(),
    };
    await act(() => api("PUT", "/api/settings", body), "Réglages enregistrés");
  };
}

async function settingsAccount() {
  if (session.password_from_env || session.no_auth) {
    $("#s-body").innerHTML = `<div class="card"><h2>Compte</h2><p class="muted">${session.no_auth ? "L'authentification est désactivée (TL_AUTH=none) : protégez l'accès par votre proxy." : "Le mot de passe est défini par l'environnement du conteneur (TL_WEB_PASSWORD, _FILE ou _HASH)."}</p></div>`;
    return;
  }
  $("#s-body").innerHTML = `<div class="card" style="max-width:480px"><h2>Changer le mot de passe</h2>
    <div class="grid"><label class="field">Mot de passe actuel<input type="password" id="p-cur" autocomplete="current-password"></label>
    <label class="field">Nouveau mot de passe<input type="password" id="p-new" autocomplete="new-password"></label></div>
    <div class="form-actions"><button class="btn primary" id="p-save">Changer</button></div></div>`;
  $("#p-save").onclick = () => act(() => api("POST", "/api/password", { current: $("#p-cur").value, new: $("#p-new").value }), "Mot de passe changé");
}

// ---------- uploads C411 ----------
let UPCATS = [];
async function loadUploadCats() { if (!UPCATS.length) UPCATS = await api("GET", "/api/upload/categories"); }
const catLabel = (c, s) => { const cat = UPCATS.find((x) => x.id === c); const sub = cat && cat.subs.find((x) => x.id === s); return cat ? cat.label + (sub ? " › " + sub.label : "") : String(c); };
const UPSTATUS = { ready: ["Prêt", "ok"], existing: ["Similaires sur C411", "warn"], blocked: ["Bloqué", "bad"], sending: ["Envoi…", "info"], sent: ["Brouillon créé", "ok"], failed: ["Échec", "bad"], dismissed: ["Ignoré", ""] };

async function uploads(args) {
  await loadUploadCats();
  const tab = args[0] || "review";
  const settings = await api("GET", "/api/upload/settings");
  const tabs = [["review", "À relire"], ["blocked", "Bloqués"], ["sent", "Envoyés"], ["dismissed", "Ignorés"]];
  const render = async () => {
    const d = await api("GET", "/api/dashboard");
    updateSide(d);
    const c = d.uploads || {};
    const list = await api("GET", "/api/uploads?status=" + tab);
    $("#view").innerHTML = `
      <div class="page-head"><div><h1>Uploads C411</h1><p class="muted">Les éléments qu'aucun torrent de C411 ne couvre deviennent des releases à envoyer : nom conforme, .nfo, description et règles vérifiées. Rien n'est publié : un brouillon est créé sur C411, que vous relisez et publiez vous-même.</p></div>
        <button class="btn right" id="b-prep">Préparer maintenant</button></div>
      ${!settings.enabled ? `<div class="callout warn">L'upload est désactivé. <a href="#/settings/upload">Configurez-le</a> (indexeur C411, adresse d'annonce, clé API avec le droit <span class="mono">drafts:rw</span>).</div>` : ""}
      ${settings.enabled && !settings.mediainfo ? `<div class="callout warn">MediaInfo n'est pas installé : les uploads vidéo et audio seront bloqués.</div>` : ""}
      ${settings.auto_send ? `<div class="callout">Envoi automatique actif : les uploads prêts (aucune règle bloquante, rien de similaire sur C411) sont envoyés en brouillon sans relecture.</div>` : ""}
      <div class="tabs">${tabs.map(([k, l]) => `<a href="#/uploads/${k}" class="${k === tab ? "active" : ""}">${l}<span class="count">${k === "review" ? (c.ready || 0) + (c.existing || 0) + (c.failed || 0) + (c.sending || 0) : c[k] || 0}</span></a>`).join("")}</div>
      <div id="u-list">${list.length ? `<div class="table-wrap"><table><thead><tr><th>Release</th><th>Catégorie</th><th class="num">Taille</th><th>État</th><th>Points d'attention</th></tr></thead><tbody>
        ${list.map((u) => `<tr class="click" data-up="${u.id}"><td class="name"><span class="ellipsis mono" title="${esc(u.name)}">${esc(u.name)}</span><span class="ellipsis tiny muted">${esc(u.item_path)}</span></td>
          <td class="small">${esc(catLabel(u.category, u.sub))}</td><td class="num">${size(u.size)}</td>
          <td>${badge(UPSTATUS, u.status)}${u.progress != null ? ` <span class="tiny muted">${Math.round(u.progress * 100)}%</span>` : ""}${u.draft_id ? `<div class="tiny muted">brouillon n°${u.draft_id}</div>` : ""}</td>
          <td class="small">${u.refusals.length ? `<span class="badge bad">${u.refusals.length} refus</span> ` : ""}${u.existing.length ? `<span class="badge warn">${u.existing.length} similaire(s)</span> ` : ""}${u.warnings.length ? `<span class="badge">${u.warnings.length} à vérifier</span>` : ""}${u.error ? `<div class="tiny error">${esc(u.error)}</div>` : ""}</td></tr>`).join("")}
        </tbody></table></div>` : `<div class="card empty">Rien ici.</div>`}</div>`;
    $$("[data-up]").forEach((tr) => tr.addEventListener("click", () => uploadEditor(+tr.dataset.up)));
    $("#b-prep").onclick = () => act(() => api("POST", "/api/uploads/prepare"), "Préparation lancée en arrière-plan");
  };
  await render();
  every(6000, render);
}

async function uploadEditor(id) {
  await loadUploadCats();
  let u = await api("GET", "/api/uploads/" + id);
  let types = [];
  try { types = await api("GET", `/api/uploads/${id}/options`); } catch (e) { types = null; }
  let shown = u.status;
  const draw = () => {
    const locked = u.status === "sent" || u.status === "sending";
    const cat = UPCATS.find((c) => c.id === u.category) || UPCATS[0];
    const issues = (list, cls) => list.length ? `<ul class="issues ${cls}">${list.map((i) => `<li>${esc(i.text)}</li>`).join("")}</ul>` : "";
    const opts = types === null ? `<p class="small error">Options C411 indisponibles (clé API ou réseau).</p>` : types.map((t) => {
      const chosen = u.options[t.id] || [];
      if (t.multiple) return `<div class="field"><span class="small muted">${esc(t.name)}${t.required ? " *" : ""}</span><div class="row gap wrap">${t.values.map((v) => `<label class="check small"><input type="checkbox" data-opt="${t.id}" value="${v.id}" ${chosen.includes(v.id) ? "checked" : ""} ${locked ? "disabled" : ""}><span>${esc(v.label)}</span></label>`).join("")}</div></div>`;
      return `<label class="field">${esc(t.name)}${t.required ? " *" : ""}<select data-opt="${t.id}" ${locked ? "disabled" : ""}><option value="">—</option>${t.values.map((v) => `<option value="${v.id}" ${chosen[0] === v.id ? "selected" : ""}>${esc(v.label)}</option>`).join("")}</select></label>`;
    }).join("");
    openDrawer(`
      <div class="row gap" style="padding-right:30px">${badge(UPSTATUS, u.status)}<span class="small muted ellipsis">${esc(u.item_path)}</span></div>
      <label class="field" style="margin-top:12px">Nom de la release<input id="u-name" class="mono" value="${esc(u.name)}" ${locked ? "disabled" : ""}></label>
      ${u.suggested && u.suggested !== u.name ? `<p class="help">Suggestion : <a href="#" id="u-sugg" class="mono">${esc(u.suggested)}</a></p>` : ""}
      ${u.tmdb ? `<p class="help">TMDb : ${esc(u.tmdb.title)}${u.tmdb.original_title && u.tmdb.original_title !== u.tmdb.title ? ` (${esc(u.tmdb.original_title)})` : ""} ${esc(u.tmdb.year || "")}</p>` : ""}
      <div class="form-grid" style="margin-top:12px">
        <label class="field">Catégorie<select id="u-cat" ${locked ? "disabled" : ""}>${UPCATS.map((c) => `<option value="${c.id}" ${c.id === u.category ? "selected" : ""}>${esc(c.label)}</option>`).join("")}</select></label>
        <label class="field">Sous-catégorie<select id="u-sub" ${locked ? "disabled" : ""}>${cat.subs.map((s) => `<option value="${s.id}" ${s.id === u.sub ? "selected" : ""}>${esc(s.label)}</option>`).join("")}</select></label>
        <label class="field">Team / source<input id="u-team" value="${esc(u.team)}" placeholder="celle du nom, sinon NOTAG" ${locked ? "disabled" : ""}></label>
      </div>
      ${u.status === "sending" ? `<div class="callout">Création du torrent et envoi du brouillon… <span class="meter" style="width:200px"><span style="width:${Math.round((u.progress || 0) * 100)}%"></span></span> ${Math.round((u.progress || 0) * 100)}%</div>` : ""}
      ${u.status === "sent" ? `<div class="callout">Brouillon n°${u.draft_id} enregistré sur C411 et torrent mis en partage. Relisez-le, ajoutez l'image et publiez-le depuis vos brouillons sur C411.</div>` : ""}
      ${u.error ? `<div class="callout warn">${esc(u.error)}</div>` : ""}
      ${u.refusals.length ? `<h3>Règles bloquantes</h3>${issues(u.refusals, "bad")}` : ""}
      ${u.existing.length ? `<h3>Déjà sur C411 (à vérifier : doublon ?)</h3><div class="files">${u.existing.map((x) => `<div><span>${x.url && /^https?:/.test(x.url) ? `<a href="${esc(x.url)}" target="_blank" rel="noopener noreferrer">${esc(x.title)}</a>` : esc(x.title)}</span><span>${size(x.size)} · ${x.seeders} S</span></div>`).join("")}</div>` : ""}
      ${u.warnings.length ? `<h3>À vérifier par vous</h3>${issues(u.warnings, "warn")}` : ""}
      <h3>Options C411</h3><div class="form-grid">${opts}</div>
      <details style="margin-top:12px"><summary class="small">Fichiers du torrent (${u.files.length})</summary><div class="files" style="margin-top:8px">${u.files.map((f) => `<div><span>${esc(f.torrent_path)}</span><span>${size(f.size)}</span></div>`).join("")}</div></details>
      <h3>NFO</h3><textarea id="u-nfo" class="mono" rows="14" style="width:100%" ${locked ? "disabled" : ""}>${esc(u.nfo)}</textarea>
      <h3>Description (BBCode)</h3><textarea id="u-desc" class="mono" rows="12" style="width:100%" ${locked ? "disabled" : ""}>${esc(u.description)}</textarea>
      <div class="form-actions">
        ${locked ? "" : `<button class="btn" id="u-save">Enregistrer</button><button class="btn" id="u-refresh">Régénérer</button>
        <button class="btn primary" id="u-send" ${u.refusals.length ? "disabled title='Une règle bloque cet upload'" : ""}>Créer le torrent et envoyer le brouillon</button>
        ${u.status === "dismissed" ? `<button class="btn ghost" id="u-restore">Restaurer</button>` : `<button class="btn ghost danger" id="u-dismiss">Ignorer</button>`}`}
      </div>`);
    if (shown !== u.status) { $(".drawer-panel").scrollTop = 0; shown = u.status; }
    if (locked) return;
    $("#u-cat").onchange = () => { const c = UPCATS.find((x) => x.id === +$("#u-cat").value); $("#u-sub").innerHTML = c.subs.map((s) => `<option value="${s.id}">${esc(s.label)}</option>`).join(""); };
    if ($("#u-sugg")) $("#u-sugg").onclick = (e) => { e.preventDefault(); $("#u-name").value = u.suggested; };
    const collect = () => {
      const options = {};
      $$("[data-opt]").forEach((el) => {
        const k = el.dataset.opt;
        if (el.type === "checkbox") { if (el.checked) (options[k] = options[k] || []).push(+el.value); }
        else if (el.value) options[k] = [+el.value];
      });
      return { name: $("#u-name").value.trim(), category: +$("#u-cat").value, sub: +$("#u-sub").value, team: $("#u-team").value.trim(), options, nfo: $("#u-nfo").value, description: $("#u-desc").value };
    };
    const save = async () => {
      const body = collect();
      const rebuilt = body.name !== u.name || body.category !== u.category || body.sub !== u.sub || body.team !== u.team;
      if (rebuilt) { delete body.nfo; delete body.description; }
      u = await api("PUT", "/api/uploads/" + id, body);
      if (rebuilt) types = await api("GET", `/api/uploads/${id}/options`).catch(() => null);
      return rebuilt;
    };
    $("#u-save").onclick = async () => { const rebuilt = await act(save, "Enregistré"); if (rebuilt !== undefined) draw(); };
    $("#u-refresh").onclick = async () => {
      if (!confirm("Régénérer le nom, le NFO et la description à partir des fichiers ? Vos modifications seront perdues.")) return;
      u = await act(() => api("POST", `/api/uploads/${id}/refresh`), "Régénéré");
      draw();
    };
    $("#u-send").onclick = async () => {
      if (!confirm("Le torrent va être créé à partir de vos fichiers (avec votre adresse d'annonce), un BROUILLON enregistré sur C411 (non publié), puis le torrent mis en partage.\n\nVous devrez relire et publier le brouillon sur C411. Continuer ?")) return;
      await act(save);
      await act(() => api("POST", `/api/uploads/${id}/send`), "Envoi lancé");
      const poll = async () => {
        u = await api("GET", "/api/uploads/" + id);
        if ($("#drawer").hidden) return;
        draw();
        if (u.status === "sending") setTimeout(poll, 1000);
      };
      poll();
    };
    if ($("#u-dismiss")) $("#u-dismiss").onclick = async () => { await act(() => api("POST", `/api/uploads/${id}/dismiss`), "Ignoré"); closeDrawer(); route(); };
    if ($("#u-restore")) $("#u-restore").onclick = async () => { await act(() => api("POST", `/api/uploads/${id}/restore`), "Restauré"); closeDrawer(); route(); };
  };
  draw();
}

async function settingsUpload() {
  const s = await api("GET", "/api/upload/settings");
  $("#s-body").innerHTML = `
    <div class="callout">TorrentLinker prépare une release C411 pour chaque élément de votre bibliothèque qu'aucun torrent de C411 ne couvre : nom conforme aux règles, fichiers du torrent, .nfo (MediaInfo pour la vidéo), description BBCode, options de catégorie, règles bloquantes et points à vérifier, releases similaires déjà présentes. À l'envoi, il crée le torrent (privé, <span class="mono">source=C411</span>, taille de pièce du barème C411), enregistre un <b>brouillon</b> sur C411 et met le torrent en partage. La publication reste manuelle, sur C411.</div>
    <div class="card"><h2>Connexion à C411</h2><div class="form-grid">
      <label class="check"><input type="checkbox" id="u-enabled" ${s.enabled ? "checked" : ""}><span>Activer l'upload vers C411</span></label>
      <label class="field">Indexeur C411<select id="u-ix"><option value="0">—</option>${cache.indexers.map((x) => `<option value="${x.id}" ${x.id === s.indexer_id ? "selected" : ""}>${esc(x.name)}</option>`).join("")}</select></label>
      <label class="field">Adresse de l'API<input id="u-base" class="mono" value="${esc(s.api_base)}"></label>
      <label class="field" style="grid-column:1/-1">Adresse d'annonce personnelle (contient votre passkey)<input id="u-announce" type="password" class="mono" value="${esc(s.announce)}" placeholder="https://c411.org/announce/…" autocomplete="off"></label>
      <label class="field">Clé API avec le droit drafts:rw<input id="u-key" type="password" value="${esc(s.apikey)}" placeholder="celle de l'indexeur" autocomplete="off"></label>
      <label class="field">Clé TMDb (optionnelle : titre français, synopsis, affiche)<input id="u-tmdb" type="password" value="${esc(s.tmdb_key)}" autocomplete="off"></label>
      <label class="field">Team par défaut<input id="u-team" value="${esc(s.team)}" placeholder="vide : celle du nom, sinon NOTAG"></label>
    </div><p class="help">« Introuvable sur C411 » veut dire : recherché sur cet indexeur sans aucune correspondance. MediaInfo : ${s.mediainfo ? `<span class="badge ok">installé</span>` : `<span class="badge bad">absent</span>`}</p></div>
    <div class="card" style="margin-top:16px"><h2>Automatisation</h2><div class="form-grid">
      <label class="check"><input type="checkbox" id="u-auto" ${s.auto_prepare ? "checked" : ""}><span>Préparer automatiquement les uploads<small>.nfo, nom, description et vérifications, en arrière-plan. Rien n'est envoyé.</small></span></label>
      <label class="check"><input type="checkbox" id="u-send" ${s.auto_send ? "checked" : ""}><span>Envoyer automatiquement les brouillons<small>Seulement les uploads sans règle bloquante, sans release similaire et avec les options obligatoires. Le brouillon reste à publier sur C411. Les points « à vérifier » ne sont alors relus par personne.</small></span></label>
    </div></div>
    <div class="form-actions"><button class="btn primary" id="u-save">Enregistrer</button></div>`;
  $("#u-save").onclick = () => act(() => api("PUT", "/api/upload/settings", {
    enabled: $("#u-enabled").checked, indexer_id: +$("#u-ix").value, api_base: $("#u-base").value.trim(), announce: $("#u-announce").value,
    apikey: $("#u-key").value, tmdb_key: $("#u-tmdb").value, team: $("#u-team").value.trim(), auto_prepare: $("#u-auto").checked, auto_send: $("#u-send").checked,
  }), "Réglages enregistrés");
}

// ---------- boot ----------
async function boot() {
  session = await api("GET", "/api/session");
  if (!session.authenticated) return showLogin();
  $("#login").hidden = true;
  $("#app").hidden = false;
  $("#version").textContent = "TorrentLinker-NG " + (session.version || "");
  $("#logout").hidden = !!session.no_auth;
  route();
}
boot();
