"use strict";

const $ = (id) => document.getElementById(id);
const pages = [...document.querySelectorAll("[data-page]")];
const labels = { movie: "Movies", show: "Shows", music: "Music" };
const uploadKinds = { Movies: "movie", Shows: "show", Music: "music", all: "all" };
const chunkSize = 4 * 1024 * 1024;
const pageSize = 36;
const queue = [];
const selectedPaths = new Set();
const state = {
  session: {},
  status: null,
  items: null,
  page: "",
  kind: "",
  limit: pageSize,
  transfer: null,
  waking: false,
  wakeLock: null,
  settingsBusy: false,
  player: null,
  playerItem: null,
  agents: [],
  ai: {},
};

function element(tag, className, value) {
  const node = document.createElement(tag);
  if (className) node.className = className;
  if (value != null) node.textContent = value;
  return node;
}

function icon(name) {
  const svg = document.createElementNS("http://www.w3.org/2000/svg", "svg");
  const use = document.createElementNS(svg.namespaceURI, "use");
  svg.setAttribute("aria-hidden", "true");
  use.setAttribute("href", "#" + name + "-icon");
  svg.append(use);
  return svg;
}

function note(id, message = "", error = false) {
  const target = $(id);
  target.textContent = message;
  target.dataset.error = error ? "true" : "false";
}

async function api(path, options = {}) {
  const headers = { Accept: "application/json", ...options.headers };
  let body = options.body;
  if (options.json) {
    headers["Content-Type"] = "application/json";
    body = JSON.stringify(options.json);
  }
  const response = await fetch(path, {
    method: options.method || "GET",
    headers,
    body,
    signal: options.signal,
    credentials: "same-origin",
    cache: "no-store",
  });
  const value = await response.json().catch(() => null);
  if (!response.ok) {
    const error = new Error(value?.error || "The server returned " + response.status + ".");
    error.status = response.status;
    throw error;
  }
  return value || {};
}

function readLocal(key, fallback) {
  try { return JSON.parse(localStorage.getItem(key)) ?? fallback; } catch (_) { return fallback; }
}

function saveLocal(key, value) {
  try { localStorage.setItem(key, JSON.stringify(value)); } catch (_) { /* Private browsing can block storage. */ }
}

function setTheme(dark) {
  document.documentElement.dataset.theme = dark ? "dark" : "light";
  $("theme").setAttribute("aria-pressed", String(dark));
  saveLocal("openflix-theme", dark);
}

setTheme(readLocal("openflix-theme", false));
$("theme").addEventListener("click", () => setTheme(document.documentElement.dataset.theme !== "dark"));

function displayBytes(value) {
  if (!Number.isFinite(value) || value < 0) return "Unavailable";
  const units = ["B", "KiB", "MiB", "GiB", "TiB", "PiB"];
  let unit = 0;
  while (value >= 1024 && unit < units.length - 1) {
    value /= 1024;
    unit += 1;
  }
  return new Intl.NumberFormat(undefined, { maximumFractionDigits: unit ? 1 : 0 }).format(value) + " " + units[unit];
}

function mediaTitle(item) {
  const filename = item.name || item.path?.split("/").at(-1) || "Untitled";
  return filename.replace(/\.[A-Za-z0-9]{2,5}$/, "").replace(/_/g, " ");
}

function accountView() {
  const openServer = state.session.edition === "openserver";
  const product = openServer ? "OpenServer" : "OpenFlix";
  const setup = !state.session.initialized;
  document.title = product;
  $("product-name").textContent = product;
  $("product-subtitle").hidden = !openServer;
  $("agents-link").hidden = !openServer;
  $("loader").hidden = true;
  $("shell").hidden = !state.session.authenticated;
  $("sign-in").hidden = state.session.authenticated;
  $("entry-title").textContent = setup ? "Set up " + product : "Sign in to " + product;
  $("entry-copy").textContent = setup ? "Create an admin password for this server." : "Enter the admin password for this server.";
  $("entry-confirm-field").hidden = !setup;
  $("entry-confirm").required = setup;
  $("entry-password").autocomplete = setup ? "new-password" : "current-password";
  $("entry-submit").textContent = setup ? "Create password" : "Sign in";
  $("stop-server").hidden = !state.session.local;
}

async function openApp() {
  try {
    state.session = await api("/api/session");
    accountView();
    if (state.session.authenticated) {
      await refreshStatus();
      await route();
    }
  } catch (error) {
    const loader = $("loader");
    loader.hidden = false;
    loader.replaceChildren(element("p", null, "Could not open the app. " + error.message));
    const retry = element("button", null, "Try again");
    retry.type = "button";
    retry.addEventListener("click", openApp);
    loader.append(retry);
  }
}

$("sign-in-form").addEventListener("submit", async (event) => {
  event.preventDefault();
  const password = $("entry-password").value;
  const setup = !state.session.initialized;
  if (setup && password !== $("entry-confirm").value) {
    note("entry-note", "The passwords don’t match.", true);
    return;
  }
  $("entry-submit").disabled = true;
  try {
    await api(setup ? "/api/setup" : "/api/login", { method: "POST", json: { password } });
    event.target.reset();
    note("entry-note");
    await openApp();
    if (setup && !state.status?.directory) location.hash = "settings";
  } catch (error) {
    note("entry-note", error.message, true);
  } finally {
    $("entry-submit").disabled = false;
  }
});

$("sign-out").addEventListener("click", async () => {
  if (state.transfer) return;
  try {
    await api("/api/logout", { method: "POST" });
    releasePlayer();
    state.items = null;
    state.status = null;
    state.agents = [];
    state.ai = {};
    queue.length = 0;
    selectedPaths.clear();
    renderQueue();
    $("agents-workspace").replaceChildren();
    await openApp();
  } catch (error) {
    window.alert(error.message);
  }
});

function locationRoute() {
  const hash = location.hash.slice(1) || "library";
  if (hash.startsWith("player/")) return { page: "player", id: hash.slice(7) };
  if (pages.some((page) => page.id === hash) && hash !== "player") return { page: hash };
  return { page: "library" };
}

async function route() {
  if (!state.session.authenticated) return;
  const current = locationRoute();
  if (current.page === "agents" && state.session.edition !== "openserver") {
    location.hash = "library";
    return;
  }
  state.page = current.page;
  if (current.page !== "player" || state.playerItem?.id !== current.id) releasePlayer();

  for (const page of pages) page.hidden = page.id !== current.page;
  for (const link of $("navigation").querySelectorAll("a")) {
    const section = current.page === "player" ? "library" : current.page;
    if (link.hash === "#" + section) link.setAttribute("aria-current", "page");
    else link.removeAttribute("aria-current");
  }

  document.title = $(current.page + "-title")?.textContent + " · " + $("product-name").textContent;
  if (current.page === "status" || current.page === "settings") refreshStatus();
  if (current.page === "agents") loadAI();
  if (current.page === "upload") renderQueue();
  if (current.page !== "library" && current.page !== "player") return;
  try {
    await loadLibrary();
    if (locationRoute().page !== current.page) return;
    if (current.page === "player" && locationRoute().id === current.id) openPlayer(current.id);
    else if (current.page === "library") renderLibrary();
  } catch (error) {
    note(current.page === "player" ? "player-note" : "library-note", error.message, true);
  }
}

window.addEventListener("hashchange", () => {
  window.scrollTo(0, 0);
  route();
});

async function loadLibrary() {
  if (state.items !== null) return;
  if (!state.status?.directory) {
    state.items = [];
    return;
  }
  const response = await api("/api/library");
  state.items = Array.isArray(response.items) ? response.items : [];
}

function card(item) {
  const title = mediaTitle(item);
  const link = element("a", "card");
  link.href = "#player/" + encodeURIComponent(item.id);
  link.title = title;
  const cover = element("span", "cover " + item.kind);
  if (item.poster) {
    const image = element("img");
    image.src = "/api/poster/" + encodeURIComponent(item.id);
    image.loading = "lazy";
    image.alt = "";
    image.addEventListener("error", () => image.replaceWith(icon(item.kind === "music" ? "music" : "film")));
    cover.append(image);
  } else {
    cover.append(icon(item.kind === "music" ? "music" : "film"));
  }
  const info = element("span", "card-info");
  info.append(element("strong", null, title), element("small", null, item.folder || labels[item.kind] || "Media"));
  link.append(cover, info);
  return link;
}

function appendRow(title, items, more) {
  const row = element("section", "library-row");
  const header = element("div", "panel-head");
  header.append(element("h2", null, title));
  if (more) {
    const button = element("button", "quiet", "See all");
    button.type = "button";
    button.setAttribute("aria-label", "See all " + title.toLowerCase());
    button.addEventListener("click", more);
    header.append(button);
  }
  const cards = element("div", "cards");
  for (const item of items) cards.append(card(item));
  row.append(header, cards);
  $("library-items").append(row);
}

function renderLibrary() {
  const all = state.items || [];
  const count = all.length;
  const recent = all.slice().sort((first, second) => timestamp(second.modified) - timestamp(first.modified));
  const featured = recent[0];
  $("library-count").textContent = count ? count + (count === 1 ? " title" : " titles") : "";
  $("library-hero").hidden = false;
  $("hero-kind").textContent = featured ? "Recently added" : "";
  $("hero-title").textContent = featured ? mediaTitle(featured) : "Your media starts here";
  $("hero-copy").textContent = featured ? labels[featured.kind] || "Media" :
    state.status?.directory ? "Upload movies, shows, or music to this library." : "Choose a media folder to get started.";
  $("hero-action").lastElementChild.textContent = featured ? "Play" : state.status?.directory ? "Add media" : "Choose media folder";
  $("hero-action").onclick = () => {
    location.hash = featured ? "player/" + encodeURIComponent(featured.id) : state.status?.directory ? "upload" : "settings";
  };

  $("library-tools").hidden = !count;
  $("library-items").replaceChildren();
  $("library-more").hidden = true;
  note("library-note");
  if (!count) return;
  for (const tab of $("media-tabs").querySelectorAll("[data-kind]")) {
    tab.setAttribute("aria-pressed", String(uploadKinds[tab.dataset.kind] === state.kind || (!tab.dataset.kind && !state.kind)));
  }

  const filter = $("folder");
  const previousFolder = filter.value;
  const folders = [...new Set(all.filter((item) => !state.kind || state.kind === "all" || item.kind === state.kind).map((item) => item.folder).filter(Boolean))].sort();
  filter.replaceChildren(new Option("All folders", ""), ...folders.map((folder) => new Option(folder, folder)));
  if (folders.includes(previousFolder)) filter.value = previousFolder;
  filter.hidden = folders.length === 0;
  const search = $("search").value.trim().toLocaleLowerCase();
  const browsing = !state.kind && !search && !filter.value && $("sort").value === "recent";
  if (browsing) {
    appendRow("Recently added", recent.slice(0, 8));
    for (const [kind, category] of Object.entries(labels)) {
      const matches = recent.filter((item) => item.kind === kind);
      if (matches.length) appendRow(category, matches.slice(0, 8), matches.length > 8 ? () => selectCategory(kind) : null);
    }
    const collections = [...new Set(recent.map((item) => item.folder).filter(Boolean))].slice(0, 4);
    for (const folder of collections) {
      const matches = recent.filter((item) => item.folder === folder);
      if (matches.length > 1) appendRow(folder, matches.slice(0, 8), () => {
        filter.value = folder;
        state.limit = pageSize;
        renderLibrary();
      });
    }
    return;
  }

  const matches = recent.filter((item) =>
    (!state.kind || state.kind === "all" || item.kind === state.kind) &&
    (!filter.value || item.folder === filter.value) &&
    (!search || [mediaTitle(item), item.path, item.folder].some((text) => text?.toLocaleLowerCase().includes(search))));
  if ($("sort").value === "title") {
    matches.sort((a, b) => mediaTitle(a).localeCompare(mediaTitle(b), undefined, { numeric: true, sensitivity: "base" }));
  }
  if (!matches.length) {
    note("library-note", "No titles match this search.");
    return;
  }
  const listTitle = filter.value || labels[state.kind] || (search ? "Search results" : "All media");
  appendRow(listTitle, matches.slice(0, state.limit));
  $("library-more").hidden = state.limit >= matches.length;
  $("show-more").textContent = "Show " + Math.min(pageSize, matches.length - state.limit) + " more";
}

function timestamp(value) {
  if (typeof value === "number") return value;
  return Date.parse(value) || 0;
}

function selectCategory(kind) {
  state.kind = kind;
  $("folder").value = "";
  state.limit = pageSize;
  renderLibrary();
}

$("media-tabs").addEventListener("click", (event) => {
  const button = event.target.closest("[data-kind]");
  if (button) selectCategory(uploadKinds[button.dataset.kind] || "");
});
for (const id of ["search", "folder", "sort"]) {
  $(id).addEventListener(id === "search" ? "input" : "change", () => {
    state.limit = pageSize;
    renderLibrary();
  });
}
$("show-more").addEventListener("click", () => {
  state.limit += pageSize;
  renderLibrary();
  $("show-more").focus();
});

function rememberPosition(item, player) {
  if (!item || !Number.isFinite(player.duration) || player.duration <= 0 || !Number.isFinite(player.currentTime)) return;
  const progress = readLocal("openflix-progress", {});
  const id = item.id + "|" + item.modified;
  if (player.currentTime > 5 && player.currentTime < player.duration - 3) {
    progress[id] = player.currentTime;
  } else {
    delete progress[id];
  }
  saveLocal("openflix-progress", Object.fromEntries(Object.entries(progress).slice(-500)));
}

function releasePlayer() {
  if (!state.player) return;
  rememberPosition(state.playerItem, state.player);
  state.player.pause();
  state.player.removeAttribute("src");
  state.player.replaceChildren();
  state.player.load();
  $("media-frame").replaceChildren();
  state.player = null;
  state.playerItem = null;
  note("player-note");
}

function openPlayer(encodedID) {
  let id;
  try { id = decodeURIComponent(encodedID); } catch (_) { id = ""; }
  const item = state.items?.find((entry) => entry.id === id);
  if (!item) {
    $("player-title").textContent = "Title unavailable";
    $("player-details").textContent = "";
    document.querySelector(".playback-actions").hidden = true;
    note("player-note", "The title couldn’t be found on the current drive.", true);
    return;
  }
  if (state.playerItem?.id === item.id) return;
  const music = item.kind === "music";
  const title = mediaTitle(item);
  $("player-title").textContent = title;
  $("player-details").textContent = [labels[item.kind], item.folder, displayBytes(item.size)].filter(Boolean).join(" · ");
  document.title = title + " · OpenFlix";
  document.querySelector(".playback-actions").hidden = false;
  const frame = $("media-frame");
  frame.classList.toggle("audio-frame", music);
  const player = document.createElement(music ? "audio" : "video");
  player.controls = true;
  player.preload = "metadata";
  player.setAttribute("aria-label", title);
  if (!music) {
    player.playsInline = true;
    if (item.poster) player.poster = "/api/poster/" + encodeURIComponent(id);
  }
  const url = "/api/media/" + encodeURIComponent(id);
  player.src = url;
  if (item.captions && !music) {
    const track = element("track");
    track.kind = "subtitles";
    track.label = "Subtitles";
    track.src = "/api/captions/" + encodeURIComponent(id);
    player.append(track);
  }
  $("download").href = url;
  $("download").download = item.path?.split("/").at(-1) || item.name || title;
  const rate = readLocal("openflix-speed", "1");
  $("speed").value = [...$("speed").options].some((option) => option.value === rate) ? rate : "1";
  player.playbackRate = Number($("speed").value);
  player.addEventListener("loadedmetadata", () => {
    const saved = readLocal("openflix-progress", {})[id + "|" + item.modified];
    if (Number.isFinite(saved) && saved > 5 && saved < player.duration - 3) {
      player.currentTime = saved;
    }
  });
  let lastSaved = 0;
  player.addEventListener("timeupdate", () => {
    if (Date.now() - lastSaved < 5000) return;
    rememberPosition(item, player);
    lastSaved = Date.now();
  });
  player.addEventListener("pause", () => rememberPosition(item, player));
  player.addEventListener("ended", () => rememberPosition(item, player));
  player.addEventListener("error", () => {
    if (state.player === player) note("player-note", "This copy couldn’t play in your browser. You can download the original file.", true);
  });
  state.player = player;
  state.playerItem = item;
  if (music) frame.append(icon("music"));
  frame.append(player);
}

$("speed").addEventListener("change", () => {
  if (state.player) state.player.playbackRate = Number($("speed").value);
  saveLocal("openflix-speed", $("speed").value);
});
$("restart").addEventListener("click", () => {
  if (state.player) state.player.currentTime = 0;
});
window.addEventListener("pagehide", () => {
  if (state.player) rememberPosition(state.playerItem, state.player);
});

function queuePath(file, category, subfolder, relativePath = "") {
  const parts = [category];
  if (subfolder) parts.push(subfolder.replaceAll("\\", "/").replace(/^\/+|\/+$/g, ""));
  parts.push((relativePath || file.name).replaceAll("\\", "/"));
  return parts.filter(Boolean).join("/");
}

function addFile(file, destination, relativePath) {
  const path = queuePath(file, destination.category, destination.folder, relativePath);
  if (selectedPaths.has(path)) return;
  selectedPaths.add(path);
  queue.push({ path, size: file.size, file, status: "queued", detail: "" });
}

function selectionDestination() {
  return { category: $("upload-kind").value, folder: $("upload-folder").value.trim() };
}

function renderQueue() {
  const total = queue.length;
  const counts = { queued: 0, uploading: 0, saved: 0, duplicate: 0, failed: 0 };
  for (const item of queue) counts[item.status] += 1;
  $("queue-total").textContent = total ? total + (total === 1 ? " file" : " files") : "";
  $("queue-empty").hidden = total > 0;
  $("start-upload").disabled = !counts.queued || !!state.transfer || !state.status?.drive?.present;
  $("stop-upload").hidden = !state.transfer;
  $("clear-upload").disabled = !total || !!state.transfer;
  $("sign-out").disabled = !!state.transfer;
  $("stop-server").disabled = !!state.transfer;
  const shown = ["uploading", "failed", "queued", "saved", "duplicate"]
    .flatMap((status) => queue.filter((item) => item.status === status)).slice(0, 28);
  const list = $("queue-items");
  list.replaceChildren();
  for (const item of shown) {
    const row = element("li");
    const title = element("div", "item-main");
    title.append(element("strong", null, item.path), element("small", null, item.detail || displayBytes(item.size)));
    const label = item.status === "duplicate" ? "Skipped" : item.status;
    row.append(title, element("span", "item-state " + item.status, label));
    list.append(row);
  }
  if (total > shown.length) list.append(element("li", "muted", total - shown.length + " more in queue"));
  if (!state.status?.drive?.present && !state.transfer) {
    note("upload-note", state.status?.directory ? "Media storage is unavailable. Reconnect the drive to upload." : "Choose a dedicated media folder in Management before uploading.");
  }
}

for (const id of ["pick-files", "pick-folder"]) {
  $(id).addEventListener("change", (event) => {
    const input = event.target;
    const destination = selectionDestination();
    for (const file of input.files) addFile(file, destination, file.webkitRelativePath);
    input.value = "";
    renderQueue();
  });
}

const drop = $("drop-zone");
let dropDepth = 0;
for (const eventName of ["dragenter", "dragover", "dragleave", "drop"]) {
  drop.addEventListener(eventName, (event) => {
    event.preventDefault();
    if (eventName === "dragenter") dropDepth += 1;
    if (eventName === "dragleave") dropDepth -= 1;
    if (eventName === "drop") dropDepth = 0;
    drop.dataset.over = String(dropDepth > 0);
    if (eventName === "dragover") event.dataTransfer.dropEffect = "copy";
  });
}
for (const eventName of ["dragover", "drop"]) {
  document.addEventListener(eventName, (event) => {
    if (event.dataTransfer?.types.includes("Files")) event.preventDefault();
  });
}

async function readEntry(entry, destination, prefix) {
  if (entry.isFile) {
    const file = await new Promise((resolve, reject) => entry.file(resolve, reject));
    addFile(file, destination, prefix + file.name);
    return;
  }
  if (!entry.isDirectory) return;
  const reader = entry.createReader();
  while (true) {
    const batch = await new Promise((resolve, reject) => reader.readEntries(resolve, reject));
    if (!batch.length) break;
    for (const child of batch) await readEntry(child, destination, prefix + entry.name + "/");
  }
}

drop.addEventListener("drop", async (event) => {
  const dt = event.dataTransfer;
  const destination = selectionDestination();
  const entries = [...dt.items].filter((item) => item.kind === "file").map((item) => ({
    entry: item.webkitGetAsEntry?.(),
    file: item.getAsFile(),
  }));
  const files = [...dt.files];
  try {
    if (entries.some(({ entry }) => entry)) {
      for (const { entry, file } of entries) {
        if (entry) await readEntry(entry, destination, "");
        else if (file) addFile(file, destination);
      }
    } else {
      for (const file of files) addFile(file, destination);
    }
  } catch (_) {
    note("upload-note", "A dropped folder couldn’t be read. Use Add folder to try it again.", true);
  } finally {
    renderQueue();
  }
});

async function requestWakeLock() {
  if (!state.transfer || state.waking || state.wakeLock || !$("keep-awake").checked || !navigator.wakeLock || document.hidden) return;
  state.waking = true;
  try {
    const lock = await navigator.wakeLock.request("screen");
    if (!state.transfer || !$("keep-awake").checked) {
      await lock.release();
      return;
    }
    state.wakeLock = lock;
    lock.addEventListener("release", () => {
      if (state.wakeLock === lock) state.wakeLock = null;
    });
  } catch (_) {
    /* Permission and browser power behavior are independent of the transfer. */
  } finally {
    state.waking = false;
  }
}

function releaseWakeLock() {
  const lock = state.wakeLock;
  state.wakeLock = null;
  lock?.release().catch(() => {});
}
$("keep-awake").addEventListener("change", () => {
  if ($("keep-awake").checked) requestWakeLock();
  else releaseWakeLock();
});
document.addEventListener("visibilitychange", requestWakeLock);
window.addEventListener("beforeunload", (event) => {
  if (!state.transfer) return;
  event.preventDefault();
  event.returnValue = "";
});

async function uploadFile(item, signal) {
  const progress = $("upload-progress");
  const started = await api("/api/upload/start", {
    method: "POST",
    json: { path: item.path, size: item.size },
    signal,
  });
  if (started.duplicate) return "duplicate";
  if (!started.id) throw new Error("The server didn’t open this transfer.");
  const endpoint = "/api/upload/" + encodeURIComponent(started.id);
  try {
    let offset = 0;
    while (offset < item.size) {
      const end = Math.min(offset + chunkSize, item.size);
      const part = item.file.slice(offset, end);
      const result = await api(endpoint + "?offset=" + offset, {
        method: "PUT",
        body: part,
        headers: { "Content-Type": "application/octet-stream" },
        signal,
      });
      if (result.offset !== end) throw new Error("The server reported an unexpected byte count.");
      offset = end;
      progress.value = offset / item.size * 100;
    }
    const result = await api(endpoint, { method: "POST", signal });
    return result.duplicate ? "duplicate" : "saved";
  } catch (error) {
    await api(endpoint, { method: "DELETE", signal: AbortSignal.timeout(5000) }).catch(() => {});
    throw error;
  }
}

$("start-upload").addEventListener("click", async () => {
  if (state.transfer || !state.status?.drive?.present) return;
  const controller = new AbortController();
  const progress = $("upload-progress");
  state.transfer = controller;
  progress.hidden = false;
  renderQueue();
  requestWakeLock();
  let saved = 0;
  let duplicates = 0;
  let failed = 0;
  try {
    for (let index = 0; index < queue.length && !controller.signal.aborted; index += 1) {
      const item = queue[index];
      if (item.status !== "queued") continue;
      item.status = "uploading";
      progress.value = 0;
      note("upload-note", "Uploading " + item.path);
      renderQueue();
      try {
        item.status = await uploadFile(item, controller.signal);
        if (item.status === "saved") saved += 1;
        else duplicates += 1;
      } catch (error) {
        if (controller.signal.aborted) {
          item.status = "queued";
          item.detail = "";
        } else {
          item.status = "failed";
          item.detail = error.message;
          failed += 1;
        }
      }
      if (item.status !== "queued") {
        item.file = null;
        selectedPaths.delete(item.path);
      }
    }
  } finally {
    releaseWakeLock();
    state.transfer = null;
    state.items = null;
    progress.hidden = true;
    renderQueue();
    const result = [saved + " saved", duplicates + " skipped", failed + " failed"].join(" · ");
    note("upload-note", (controller.signal.aborted ? "Batch stopped. " : "") + result, failed > 0);
    refreshStatus();
  }
});
$("stop-upload").addEventListener("click", () => state.transfer?.abort());
$("clear-upload").addEventListener("click", () => {
  if (state.transfer) return;
  queue.length = 0;
  selectedPaths.clear();
  note("upload-note");
  renderQueue();
});

function metric(label, value, className = "") {
  const wrapper = element("div", "panel");
  wrapper.append(element("p", "metric-label", label), element("p", "metric-value " + className, value));
  return wrapper;
}

function uptime(seconds) {
  if (!Number.isFinite(seconds) || seconds < 0) return "Unavailable";
  const mins = Math.floor(seconds / 60);
  const days = Math.floor(mins / 1440);
  const hours = Math.floor(mins / 60) % 24;
  if (days) return days + "d " + hours + "h";
  if (hours) return hours + "h " + (mins % 60) + "m";
  return mins ? mins + "m" : "Under a minute";
}

function renderDrive(id, drive) {
  const target = $(id);
  target.replaceChildren();
  if (!drive?.present) {
    target.append(element("p", "muted", state.status?.directory ? "Drive unavailable" : "No media folder selected"));
    return;
  }
  if (!(drive.total > 0) || !Number.isFinite(drive.free)) {
    target.append(element("p", "muted", "Drive usage unavailable"));
    return;
  }
  const used = Math.max(0, drive.total - drive.free);
  const gauge = element("progress", "drive-track");
  gauge.value = used;
  gauge.max = drive.total;
  gauge.setAttribute("aria-label", "Space used on dedicated drive");
  const labels = element("div", "drive-labels");
  labels.append(element("span", null, displayBytes(used) + " used"), element("span", null, displayBytes(drive.free) + " free"));
  target.append(gauge, labels);
}

function renderStatus() {
  const { version, domain, domainActive, directory, drive, online, uptimeSeconds } = state.status || {};
  $("status-cards").replaceChildren(
    metric("Server", online ? "Online" : "Unavailable", online ? "online" : ""),
    metric("Version", version || state.session.version || "Unavailable"),
    metric("Uptime", uptime(uptimeSeconds)),
    metric("Domain", domainActive || (domain ? "Setup pending" : "Local only")),
  );
  $("status-summary").textContent = domainActive ? "Custom hostname enabled" : "Local access";
  $("drive-status-path").textContent = directory || "";
  $("drive-path").placeholder = navigator.platform?.startsWith("Win") ? "D:\\Media" : "/path/to/media";
  if (document.activeElement !== $("drive-path")) $("drive-path").value = directory || "";
  if (document.activeElement !== $("domain")) $("domain").value = domain || "";
  renderDrive("drive-status-usage", drive);
  renderDrive("drive-settings-usage", drive);
  if (state.page === "upload") renderQueue();
}

async function refreshStatus() {
  try {
    const latest = await api("/api/status");
    if (state.status && latest.directory !== state.status.directory) state.items = null;
    state.status = latest;
    renderStatus();
    note("status-note");
  } catch (error) {
    note("status-note", error.message, true);
  }
}

$("refresh-status").addEventListener("click", refreshStatus);
$("stop-server").addEventListener("click", async () => {
  if (!state.session.local || state.transfer || !window.confirm("Stop the local server? Open the program again to restart it.")) return;
  try {
    await api("/api/stop", { method: "POST" });
    note("status-note", "Server stopped. Open the program again to restart it.");
    $("status-cards").replaceChildren(metric("Server", "Stopped"));
    $("stop-server").disabled = true;
  } catch (error) {
    note("status-note", error.message, true);
  }
});

async function saveSettings(values, noteID) {
  if (state.settingsBusy) return;
  state.settingsBusy = true;
  const buttons = [$("drive-form"), $("domain-form")].map((form) => form.querySelector("button"));
  for (const button of buttons) button.disabled = true;
  try {
    await api("/api/settings", { method: "POST", json: {
      directory: state.status?.directory || "",
      domain: state.status?.domain || "",
      ...values,
    }});
    await refreshStatus();
    note(noteID, noteID === "drive-note" ? "Media folder saved." :
      state.status?.domainActive === values.domain || !values.domain ? "Domain settings saved." :
        "Domain saved. Enable it when you restart the app.");
  } catch (error) {
    note(noteID, error.message, true);
  } finally {
    for (const button of buttons) button.disabled = false;
    state.settingsBusy = false;
  }
}

$("drive-form").addEventListener("submit", (event) => {
  event.preventDefault();
  if (state.transfer) {
    note("drive-note", "Finish or stop the current batch before changing drives.", true);
    return;
  }
  saveSettings({ directory: $("drive-path").value.trim() }, "drive-note");
});

$("domain-form").addEventListener("submit", (event) => {
  event.preventDefault();
  saveSettings({ domain: $("domain").value.trim().toLowerCase() }, "domain-note");
});

$("password-form").addEventListener("submit", async (event) => {
  event.preventDefault();
  const form = event.target;
  const button = form.querySelector("button");
  button.disabled = true;
  try {
    await api("/api/password", { method: "POST", json: { currentPassword: $("current-password").value, password: $("new-password").value } });
    form.reset();
    note("password-note", "Password changed. Other devices will need to sign in again.");
  } catch (error) {
    note("password-note", error.message, true);
  } finally {
    button.disabled = false;
  }
});

function formField(id, caption, tag = "input", options = {}) {
  const label = element("label", null, caption);
  label.htmlFor = id;
  const control = element(tag);
  control.id = id;
  Object.assign(control, options);
  return [label, control];
}

function submitButton(label) {
  const button = element("button", "primary", label);
  button.type = "submit";
  return button;
}

function sectionPanel(title) {
  const panel = element("section", "panel");
  panel.append(element("h2", null, title));
  return panel;
}

function providerPanel() {
  const panel = sectionPanel("Model connection");
  const form = element("form");
  const [endpointLabel, endpoint] = formField("ai-endpoint", "Provider URL", "input", {
    type: "url", placeholder: "http://127.0.0.1:11434/v1", required: true, value: state.ai.endpoint || "",
  });
  const [modelLabel, model] = formField("ai-model", "Model", "input", {
    type: "text", placeholder: "e.g. llama3.2", required: true, value: state.ai.model || "",
  });
  const [keyLabel, key] = formField("ai-key", "API key", "input", {
    type: "password", autocomplete: "off", placeholder: state.ai.keySet ? "Key set for this session" : "Optional for local models",
  });
  const clear = element("input");
  clear.type = "checkbox";
  const clearLabel = element("label", "checkbox-row");
  clearLabel.append(clear, "Remove the current key");
  clearLabel.hidden = !state.ai.keySet;
  const save = submitButton("Save connection");
  const status = element("p", "status");
  status.setAttribute("role", "status");
  form.append(endpointLabel, endpoint, modelLabel, model, keyLabel, key,
    element("p", "hint", "Keys are kept in memory while the server runs. Chat messages go to the configured provider."),
    clearLabel, save, status);
  panel.append(form);
  form.addEventListener("submit", async (event) => {
    event.preventDefault();
    save.disabled = true;
    try {
      const payload = { endpoint: endpoint.value.trim(), model: model.value.trim() };
      if (key.value) payload.apiKey = key.value;
      if (clear.checked) payload.clearKey = true;
      if (payload.apiKey && payload.clearKey) throw new Error("Enter a replacement key or select Remove key.");
      state.ai = await api("/api/ai", { method: "PUT", json: payload });
      key.value = "";
      clear.checked = false;
      clearLabel.hidden = !state.ai.keySet;
      key.placeholder = state.ai.keySet ? "Key set for this session" : "Optional for local models";
      status.textContent = "Connection saved.";
      status.dataset.error = "false";
    } catch (error) {
      status.textContent = error.message;
      status.dataset.error = "true";
    } finally {
      save.disabled = false;
    }
  });
  return panel;
}

function agentsPanel(chatOptions) {
  const panel = sectionPanel("Agents");
  const list = element("ul", "item-list agent-list");
  const form = element("form");
  const [nameLabel, name] = formField("agent-name", "Name", "input", { required: true, maxlength: 80, placeholder: "e.g. Library assistant" });
  const [promptLabel, prompt] = formField("agent-prompt", "Instructions", "textarea", {
    required: true, maxlength: 8000, placeholder: "Describe how this agent should answer.",
  });
  const actions = element("div", "agent-actions");
  const save = submitButton("Create agent");
  const cancel = element("button", "quiet", "Cancel edit");
  cancel.type = "button";
  cancel.hidden = true;
  const status = element("p", "status");
  status.setAttribute("role", "status");
  let editID = "";
  actions.append(save, cancel);
  form.append(nameLabel, name, promptLabel, prompt, actions, status);
  panel.append(list, form);

  function endEdit() {
    editID = "";
    form.reset();
    save.textContent = "Create agent";
    cancel.hidden = true;
  }

  function render() {
    list.replaceChildren();
    const selected = chatOptions.value;
    chatOptions.replaceChildren(new Option("Default assistant", ""));
    for (const agent of state.agents) {
      chatOptions.add(new Option(agent.name, agent.id));
      const item = element("li");
      const edit = element("button", null, "Edit");
      const remove = element("button", "danger quiet", "Delete");
      edit.type = "button";
      remove.type = "button";
      edit.setAttribute("aria-label", "Edit " + agent.name);
      remove.setAttribute("aria-label", "Delete " + agent.name);
      edit.addEventListener("click", () => {
        editID = agent.id;
        name.value = agent.name;
        prompt.value = agent.prompt;
        save.textContent = "Save changes";
        cancel.hidden = false;
        name.focus();
      });
      remove.addEventListener("click", async () => {
        if (!window.confirm("Delete the agent " + agent.name + "?")) return;
        remove.disabled = true;
        try {
          await api("/api/agents?id=" + encodeURIComponent(agent.id), { method: "DELETE" });
          state.agents = state.agents.filter((candidate) => candidate.id !== agent.id);
          if (editID === agent.id) endEdit();
          render();
          status.textContent = "Agent deleted.";
          status.dataset.error = "false";
        } catch (error) {
          status.textContent = error.message;
          status.dataset.error = "true";
          remove.disabled = false;
        }
      });
      const controls = element("div", "agent-actions");
      controls.append(edit, remove);
      item.append(element("strong", "item-main", agent.name), controls);
      list.append(item);
    }
    if (state.agents.some((agent) => agent.id === selected)) chatOptions.value = selected;
  }

  cancel.addEventListener("click", endEdit);
  form.addEventListener("submit", async (event) => {
    event.preventDefault();
    save.disabled = true;
    try {
      const payload = { name: name.value.trim(), prompt: prompt.value.trim() };
      if (editID) payload.id = editID;
      const agent = await api("/api/agents", { method: editID ? "PUT" : "POST", json: payload });
      if (editID) {
        state.agents = state.agents.map((candidate) => candidate.id === editID ? agent : candidate);
      } else {
        state.agents.push(agent);
      }
      status.textContent = editID ? "Agent updated." : "Agent created.";
      status.dataset.error = "false";
      endEdit();
      render();
    } catch (error) {
      status.textContent = error.message;
      status.dataset.error = "true";
    } finally {
      save.disabled = false;
    }
  });
  render();
  return panel;
}

function chatPanel(choices) {
  const panel = sectionPanel("Test a conversation");
  const form = element("form");
  const agentLabel = element("label", null, "Agent");
  agentLabel.htmlFor = "chat-agent";
  const [label, message] = formField("chat-message", "Message", "textarea", { required: true, maxlength: 12000 });
  const send = submitButton("Send to model");
  const reply = element("p", "ai-reply");
  const status = element("p", "status");
  status.setAttribute("role", "status");
  reply.setAttribute("aria-live", "polite");
  form.append(agentLabel, choices, label, message, send, status, reply);
  panel.append(form);
  form.addEventListener("submit", async (event) => {
    event.preventDefault();
    send.disabled = true;
    status.textContent = "Waiting for model…";
    status.dataset.error = "false";
    reply.textContent = "";
    try {
      const payload = { message: message.value };
      if (choices.value) payload.agentId = choices.value;
      const response = await api("/api/ai/chat", { method: "POST", json: payload });
      status.textContent = "";
      reply.textContent = response.reply || "";
    } catch (error) {
      status.textContent = error.message;
      status.dataset.error = "true";
    } finally {
      send.disabled = false;
    }
  });
  return panel;
}

async function loadAI() {
  if ($("agents-workspace").childElementCount) return;
  try {
    const [config, result] = await Promise.all([api("/api/ai"), api("/api/agents")]);
    if (!state.session.authenticated || state.session.edition !== "openserver") return;
    state.ai = config;
    state.agents = Array.isArray(result.agents) ? result.agents : [];
    const choices = element("select");
    choices.id = "chat-agent";
    const wrap = element("div", "agents-layout");
    const administration = element("div", "agent-area");
    administration.append(providerPanel(), agentsPanel(choices));
    wrap.append(administration, chatPanel(choices));
    $("agents-workspace").replaceChildren(wrap);
    note("agents-note");
  } catch (error) {
    note("agents-note", error.message, true);
  }
}

openApp();
