// mise service worker: keeps copies of the viewer's pages, so mise opens
// without a connection. It handles page loads, hashed assets and recipe
// photos and leaves every other request alone, event streams included.
//
// The server decides what may be kept: it marks pages with Mise-Store, lists
// them in /offline/index, and names whom each response is for in
// Mise-Viewer. Copies are kept per viewer and deleted when that changes or
// the session ends ("none"). Page scripts must not rely on any of this.

const PAGES = "mise-pages-";
const PHOTOS = "mise-photos-";
const ASSETS = "mise-assets"; // public files, shared by viewers
const META = "mise-meta";
const VIEWER = "/viewer";
const INDEX = "/offline/index";
const FALLBACK = "/offline";

const PAGE_TIMEOUT = 3000;
const PHOTO_TIMEOUT = 4000;
const DAY = 24 * 60 * 60 * 1000;
const MAX_AGE = 7 * DAY;
const PARALLEL = 3;
// Copies that are only old or from another release are renewed this many at
// a time, so an update does not make every device load everything at once.
const RENEW = 40;

// epoch changes when copies are deleted, so work under way for the old
// viewer does not store more.
let epoch = 0;

self.addEventListener("install", () => self.skipWaiting());
self.addEventListener("activate", (event) => event.waitUntil(self.clients.claim()));

// ---- Viewer ----

// changing is the last change of viewer; nobody reads the viewer during one.
let changing = Promise.resolve();

async function readViewer() {
  // Opening would create it again after a sign-out.
  if (!(await caches.has(META))) return "";
  const res = await (await caches.open(META)).match(VIEWER);
  return res ? res.text() : "";
}

async function currentViewer() {
  await changing;
  return readViewer();
}

// setViewer notes whom a response was for and deletes everyone else's
// copies. It notes the viewer last: a worker stopped half way starts over.
function setViewer(viewer) {
  const change = async () => {
    if (viewer === (await readViewer())) return;
    epoch++;
    for (const name of await caches.keys()) {
      const mine = name === PAGES + viewer || name === PHOTOS + viewer;
      if ((name.startsWith(PAGES) || name.startsWith(PHOTOS)) && !mine) await caches.delete(name);
    }
    if (viewer === "none") await caches.delete(META);
    else await (await caches.open(META)).put(VIEWER, new Response(viewer));
  };
  const done = changing.then(change);
  changing = done.catch(() => {});
  return done;
}

// ---- Storing ----

// pageKey is the address a page is kept under, or null for one that is not:
// a filter, or a recipe at servings other than its own.
function pageKey(url) {
  const query = new URLSearchParams(url.search);
  // Cook mode renders every step; the page shows the one in the address.
  if (url.pathname.endsWith("/cook")) query.delete("step");
  // The page searches the kept index itself.
  if (url.pathname === "/recipes/search") return url.pathname;
  return [...query].length > 0 ? null : url.pathname;
}

// assetsOf lists the files a page loads: those in attributes, which text on
// the page cannot look like (its quotes are escaped), and fonts in styles,
// which it can.
function assetsOf(html) {
  const find = (re) => [...html.matchAll(re)].map((m) => m[1]);
  return { needed: new Set(find(/(?:src|href)="(\/static\/[\w./-]+)"/g)), maybe: new Set(find(/url\((\/static\/[\w./-]+)\)/g)) };
}

async function keepAssets(paths, needed) {
  const cache = await caches.open(ASSETS);
  for (const path of paths) {
    if (await cache.match(path)) continue;
    const res = await fetch(path);
    if (res.status === 404 && !needed) continue;
    if (!res.ok) throw new Error(`asset ${path}: ${res.status}`);
    const headers = new Headers(res.headers);
    headers.set("mise-saved-at", String(Date.now()));
    headers.delete("content-encoding");
    headers.delete("content-length");
    await cache.put(path, new Response(await res.blob(), { headers }));
  }
}

// keepPage stores a page the server marked, with the assets it names, so an
// old copy keeps working after an update. started is the epoch the page was
// asked for in. Without versions it keeps the copy's previous ones.
async function keepPage(key, res, started, versions) {
  const viewer = res.headers.get("mise-viewer");
  if (res.status !== 200 || res.redirected || !res.headers.get("mise-store") || !viewer || viewer === "none") return;
  const text = await res.text();
  const { needed, maybe } = assetsOf(text);
  await keepAssets(needed, true);
  await keepAssets(maybe, false);
  if (epoch !== started) return;
  const cache = await caches.open(PAGES + viewer);
  const before = versions ? null : (await cache.match(key))?.headers;
  const headers = new Headers(res.headers);
  headers.delete("content-encoding");
  headers.delete("content-length");
  headers.set("mise-saved-at", String(Date.now()));
  headers.set("mise-version", versions?.version ?? before?.get("mise-version") ?? "");
  headers.set("mise-app", versions?.app ?? before?.get("mise-app") ?? "");
  headers.set("mise-assets", [...needed, ...maybe].join(" "));
  if (epoch === started) await cache.put(key, new Response(text, { headers }));
  if (epoch !== started && viewer !== (await currentViewer())) await caches.delete(PAGES + viewer);
}

// ---- Answering ----

async function savedPage(key, why) {
  const viewer = await currentViewer();
  if (!viewer) return null;
  const res = await (await caches.open(PAGES + viewer)).match(key);
  if (!res || res.headers.has("mise-skip")) return null;
  const at = res.headers.get("mise-saved-at");
  const text = (await res.text()).replace(/<html/i, `<html data-saved-at="${at}" data-saved-why="${why}"`);
  return new Response(text, { headers: res.headers });
}

const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

// mise names the viewer in every answer but those of these addresses.
const ANONYMOUS = /^\/(?:s|api|static|\.well-known)\/|^\/(?:mcp|healthz|readyz|favicon\.ico|manifest\.webmanifest|sw\.js|oauth\/(?:token|register|revoke))$/;

// unreachable reports an error that comes from a proxy in front of mise
// while mise itself is down. A proxy asking to sign in is let through.
function unreachable(res, pathname) {
  if (res.headers.has("mise-viewer") || res.status < 400 || res.status === 401 || res.status === 403) return false;
  return !ANONYMOUS.test(pathname) || (res.status >= 502 && res.status <= 504);
}

// wrote is set when a form is posted, or a Datastar write that may answer with
// a redirect, which a page load follows. That page shows what the write did, maybe once only, so a saved copy will not do while the
// server is merely slow. It holds for one page load.
let wrote = 0;
const WROTE_FOR = 60 * 1000;

function servePage(event) {
  const url = new URL(event.request.url);
  const key = pageKey(url);
  const started = epoch;
  const patient = Date.now() - wrote < WROTE_FOR;
  wrote = 0;
  const network = fetch(event.request).then((res) => ({ res, copy: res.clone() }));
  event.waitUntil(
    network
      .then(async ({ copy }) => {
        const viewer = copy.headers.get("mise-viewer");
        if (viewer && (epoch === started || viewer === "none")) await setViewer(viewer);
        // This page may itself have been what changed the viewer.
        const now = epoch;
        if (key && viewer === (await currentViewer())) await keepPage(key, copy, now);
      })
      .catch(() => {}),
  );
  const answer = async () => {
    let res;
    try {
      ({ res } = await network);
      if (!unreachable(res, url.pathname)) return res;
    } catch {
      // No connection.
    }
    // The installed app starts at "/", which the server redirects.
    if (url.pathname === "/" && (await currentViewer())) return Response.redirect("/recipes", 302);
    const saved = (key && (await savedPage(key, "offline"))) || (await savedPage(FALLBACK, "offline"));
    return saved ?? res ?? Response.error();
  };
  if (patient) return answer();
  return Promise.race([
    answer(),
    sleep(PAGE_TIMEOUT).then(async () => (key && (await savedPage(key, "slow"))) || answer()),
  ]);
}

async function serveAsset(request) {
  const saved = await (await caches.open(ASSETS)).match(new URL(request.url).pathname);
  return saved ?? fetch(request);
}

// servePhoto answers from the kept small size: at once when that is what is
// asked for, else when the large one does not arrive.
async function servePhoto(request) {
  const { pathname } = new URL(request.url);
  const viewer = await currentViewer();
  const thumb = viewer && (await (await caches.open(PHOTOS + viewer)).match(pathname.replace(/[^/]+$/, "thumb")));
  if (!thumb) return fetch(request);
  if (pathname.endsWith("/thumb")) return thumb;
  const full = fetch(request).then((res) => (res.ok ? res : thumb));
  return Promise.race([full.catch(() => thumb), sleep(PHOTO_TIMEOUT).then(() => thumb)]);
}

self.addEventListener("fetch", (event) => {
  const { request } = event;
  const url = new URL(request.url);
  if (url.origin !== self.location.origin) return;
  // Grocery changes, which carry an operation, never redirect.
  if (request.method === "POST" && !request.headers.has("mise-op")) wrote = Date.now();
  if (request.method !== "GET") return;
  if (request.mode === "navigate") event.respondWith(servePage(event));
  else if (url.pathname.startsWith("/static/")) event.respondWith(serveAsset(request));
  else if (url.pathname.startsWith("/images/")) event.respondWith(servePhoto(request));
});

// ---- Refreshing ----

// refresh brings the copies up to date with the server's index.
async function refresh() {
  const started = epoch;
  const current = () => epoch === started;
  const known = await currentViewer();
  const kept = known ? await (await caches.open(PAGES + known)).match(INDEX) : undefined;
  // The first header makes an ended session a 401 rather than the sign-in
  // page.
  const headers = { "Datastar-Request": "true" };
  if (kept?.headers.get("etag")) headers["If-None-Match"] = kept.headers.get("etag");
  const res = await fetch(INDEX, { headers, cache: "no-store" });
  const viewer = res.headers.get("mise-viewer");
  // An answer from before a sign-out must not bring the old viewer back.
  if (!viewer || !current()) return;
  if (viewer !== (await currentViewer())) {
    await setViewer(viewer);
    return viewer === "none" ? undefined : refresh();
  }
  const same = res.status === 304 && kept;
  if (!res.ok && !same) return;
  const body = await (same ? kept : res).text();
  const index = JSON.parse(body);
  if (!current()) return;
  const pages = await caches.open(PAGES + viewer);
  if (!same) {
    const etag = res.headers.get("etag") ?? "";
    await pages.put(INDEX, new Response(body, { headers: { "Content-Type": "application/json", ETag: etag } }));
  }

  const listed = new Set(index.pages.map((p) => p.url));
  for (const request of await pages.keys()) {
    const { pathname } = new URL(request.url);
    // The plan is kept as last visited.
    if (!listed.has(pathname) && pathname !== INDEX && pathname !== "/plan") await pages.delete(request);
  }
  // Pages that show something else now come first; those that are only old
  // or made by another release still work and are renewed bit by bit.
  const stale = [];
  const renew = [];
  for (const page of index.pages) {
    const headers = (await pages.match(page.url))?.headers;
    if (headers?.get("mise-version") !== page.version) stale.push(page);
    else if (headers.get("mise-app") !== index.app || Date.now() - Number(headers.get("mise-saved-at")) > MAX_AGE) renew.push(page);
  }
  const load = async ({ url, version }) => {
    const versions = { version, app: index.app };
    const res = await fetch(url, { headers: { "Mise-Background": "1" }, cache: "no-store" });
    if (!current() || res.headers.get("mise-viewer") !== viewer) return;
    if (res.redirected && res.ok) {
      // No such page (a recipe without steps has no cook mode); remember it.
      const headers = { "mise-version": version, "mise-app": index.app, "mise-saved-at": String(Date.now()), "mise-skip": "1" };
      await pages.put(url, new Response("", { headers }));
      return;
    }
    await keepPage(url, res, started, versions);
  };
  await each([...stale, ...renew.slice(0, RENEW)], load, current);

  if (!current()) return;
  const photos = await caches.open(PHOTOS + viewer);
  const wanted = new Set(index.photos);
  for (const request of await photos.keys()) {
    const { pathname } = new URL(request.url);
    if (!wanted.delete(pathname)) await photos.delete(request);
  }
  const loadPhoto = async (url) => {
    const res = await fetch(url);
    if (res.ok && current()) await photos.put(url, res);
  };
  await each([...wanted], loadPhoto, current);
  await dropAssets(pages);
  if (!current() && viewer !== (await currentViewer())) {
    await caches.delete(PAGES + viewer);
    await caches.delete(PHOTOS + viewer);
  }
}

// each runs work on items, a few at a time, while going() holds. One that
// fails is left for the next refresh.
async function each(items, work, going) {
  const queue = [...items];
  const run = async () => {
    for (let item = queue.shift(); item !== undefined && going(); item = queue.shift()) {
      try {
        await work(item);
      } catch (err) {
        if (err?.name === "QuotaExceededError") queue.length = 0;
      }
    }
  };
  await Promise.all(Array.from({ length: PARALLEL }, run));
}

// dropAssets deletes files no kept page names any more. Fresh ones stay:
// a page being stored right now may be about to name them.
async function dropAssets(pages) {
  const used = new Set();
  for (const page of await pages.matchAll()) for (const a of (page.headers.get("mise-assets") ?? "").split(" ")) used.add(a);
  const assets = await caches.open(ASSETS);
  for (const request of await assets.keys()) {
    if (used.has(new URL(request.url).pathname)) continue;
    const res = await assets.match(request);
    if (Date.now() - Number(res?.headers.get("mise-saved-at") ?? 0) > DAY) await assets.delete(request);
  }
}

let running = null;
let again = false;

// refreshSoon runs a refresh, and one more after the current one when asked
// during it, which may have missed what changed.
function refreshSoon() {
  again = true;
  running ??= (async () => {
    while (again) {
      again = false;
      await refresh().catch(() => {}); // no connection; the page asks again
    }
  })().finally(() => (running = null));
  return running;
}

self.addEventListener("message", (event) => {
  switch (event.data?.type) {
    case "signed-out":
      event.waitUntil(setViewer("none"));
      break;
    case "refresh":
      event.waitUntil(refreshSoon());
      break;
  }
});
