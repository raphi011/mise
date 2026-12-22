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

// epoch changes when copies are deleted, so work under way for the old
// viewer does not store more.
let epoch = 0;

self.addEventListener("install", () => self.skipWaiting());
self.addEventListener("activate", (event) => event.waitUntil(self.clients.claim()));

// ---- Viewer ----

async function currentViewer() {
  const res = await (await caches.open(META)).match(VIEWER);
  return res ? res.text() : "";
}

// setViewer notes whom a response was for and deletes everyone else's
// copies.
async function setViewer(viewer) {
  if (viewer === (await currentViewer())) return;
  epoch++;
  if (viewer === "none") {
    await caches.delete(META);
  } else {
    await (await caches.open(META)).put(VIEWER, new Response(viewer));
  }
  for (const name of await caches.keys()) {
    const mine = name === PAGES + viewer || name === PHOTOS + viewer;
    if ((name.startsWith(PAGES) || name.startsWith(PHOTOS)) && !mine) await caches.delete(name);
  }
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

async function keepAssets(paths) {
  const cache = await caches.open(ASSETS);
  for (const path of paths) {
    if (await cache.match(path)) continue;
    const res = await fetch(path);
    if (!res.ok) throw new Error(`asset ${path}: ${res.status}`);
    const headers = new Headers(res.headers);
    headers.set("mise-saved-at", String(Date.now()));
    headers.delete("content-encoding");
    headers.delete("content-length");
    await cache.put(path, new Response(await res.blob(), { headers }));
  }
}

// keepPage stores a page the server marked, with the assets it names, so an
// old copy keeps working after an update. Without a version it keeps the
// copy's previous one.
async function keepPage(key, res, version) {
  const started = epoch;
  const viewer = res.headers.get("mise-viewer");
  if (res.status !== 200 || res.redirected || !res.headers.get("mise-store") || !viewer || viewer === "none") return;
  const text = await res.text();
  const assets = [...new Set(text.match(/\/static\/[\w./-]+/g) ?? [])];
  await keepAssets(assets);
  const cache = await caches.open(PAGES + viewer);
  if (version === undefined) version = (await cache.match(key))?.headers.get("mise-version") ?? "";
  const headers = new Headers(res.headers);
  headers.delete("content-encoding");
  headers.delete("content-length");
  headers.set("mise-saved-at", String(Date.now()));
  headers.set("mise-version", version);
  headers.set("mise-assets", assets.join(" "));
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

// unreachable reports an answer that comes from a proxy in front of mise
// while mise itself is down.
const unreachable = (res) => res.status >= 502 && res.status <= 504 && !res.headers.has("mise-viewer");

function servePage(event) {
  const url = new URL(event.request.url);
  const key = pageKey(url);
  const started = epoch;
  const network = fetch(event.request).then((res) => ({ res, copy: res.clone() }));
  event.waitUntil(
    network
      .then(async ({ copy }) => {
        const viewer = copy.headers.get("mise-viewer");
        if (viewer && (epoch === started || viewer === "none")) await setViewer(viewer);
        if (key && viewer === (await currentViewer())) await keepPage(key, copy);
      })
      .catch(() => {}),
  );
  const answer = async () => {
    let res;
    try {
      ({ res } = await network);
      if (!unreachable(res)) return res;
    } catch {
      // No connection.
    }
    // The installed app starts at "/", which the server redirects.
    if (url.pathname === "/" && (await currentViewer())) return Response.redirect("/recipes", 302);
    const saved = (key && (await savedPage(key, "offline"))) || (await savedPage(FALLBACK, "offline"));
    return saved ?? res ?? Response.error();
  };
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
  if (request.method !== "GET" || url.origin !== self.location.origin) return;
  if (request.mode === "navigate") event.respondWith(servePage(event));
  else if (url.pathname.startsWith("/static/")) event.respondWith(serveAsset(request));
  else if (url.pathname.startsWith("/images/")) event.respondWith(servePhoto(request));
});

// ---- Refreshing ----

// refresh brings the copies up to date with the server's index.
async function refresh() {
  // The header makes an ended session a 401 rather than the sign-in page.
  const started = epoch;
  const res = await fetch(INDEX, { headers: { "Datastar-Request": "true" }, cache: "no-store" });
  const viewer = res.headers.get("mise-viewer");
  // An answer from before a sign-out must not bring the old viewer back.
  if (!viewer || epoch !== started) return;
  if (viewer !== (await currentViewer())) {
    await setViewer(viewer);
    return viewer === "none" ? undefined : refresh();
  }
  if (!res.ok) return;
  const body = await res.text();
  const index = JSON.parse(body);
  const pages = await caches.open(PAGES + viewer);
  await pages.put(INDEX, new Response(body, { headers: { "Content-Type": "application/json" } }));

  const listed = new Set(index.pages.map((p) => p.url));
  for (const request of await pages.keys()) {
    const { pathname } = new URL(request.url);
    // The plan is kept as last visited.
    if (!listed.has(pathname) && pathname !== INDEX && pathname !== "/plan") await pages.delete(request);
  }
  const stale = [];
  for (const page of index.pages) {
    const kept = await pages.match(page.url);
    const age = Date.now() - Number(kept?.headers.get("mise-saved-at") ?? 0);
    if (kept?.headers.get("mise-version") !== page.version || age > MAX_AGE) stale.push(page);
  }
  const load = async ({ url, version }) => {
    const res = await fetch(url, { headers: { "Mise-Background": "1" }, cache: "no-store" });
    if (epoch !== started || res.headers.get("mise-viewer") !== viewer) return;
    if (res.redirected && res.ok) {
      // No such page (a recipe without steps has no cook mode); remember it.
      const headers = { "mise-version": version, "mise-saved-at": String(Date.now()), "mise-skip": "1" };
      await pages.put(url, new Response("", { headers }));
      return;
    }
    await keepPage(url, res, version);
  };
  await each(stale, load);

  if (epoch !== started) return;
  const photos = await caches.open(PHOTOS + viewer);
  const wanted = new Set(index.photos);
  for (const request of await photos.keys()) {
    const { pathname } = new URL(request.url);
    if (!wanted.delete(pathname)) await photos.delete(request);
  }
  await each([...wanted], async (url) => {
    const res = await fetch(url);
    if (res.ok && epoch === started) await photos.put(url, res);
  });
  await dropAssets(pages);
  if (epoch !== started && viewer !== (await currentViewer())) {
    await caches.delete(PAGES + viewer);
    await caches.delete(PHOTOS + viewer);
  }
}

// each runs work on items, a few at a time. One that fails is left for the
// next refresh.
async function each(items, work) {
  const queue = [...items];
  const run = async () => {
    for (let item = queue.shift(); item !== undefined; item = queue.shift()) {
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
self.addEventListener("message", (event) => {
  if (event.data?.type === "signed-out") event.waitUntil(setViewer("none"));
  if (event.data?.type !== "refresh") return;
  running ??= refresh()
    .catch(() => {}) // no connection; the page asks again
    .finally(() => (running = null));
  event.waitUntil(running);
});
