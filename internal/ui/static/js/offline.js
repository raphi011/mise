// Offline use on the page: a queue for grocery writes, and what a page
// shows while there is no connection. The copies of pages are the service
// worker's business (sw.js); the queue works without one.
//
// Checking off, putting back, removing and adding always go through the
// queue, so they show at once and none is lost or counted twice. Each has
// an ID the server remembers. Queued changes are laid over the list the
// server rendered, again after every patch, and taken away when the server
// has answered. Only the server knows how amounts, categories and merging
// work: an add shows as typed until then.

const root = document.documentElement;
const viewer = root.dataset.viewer ?? "";
const region = document.getElementById("groceries-live");
const list = document.querySelector(".groceries")?.dataset.list;

// ---- Storage ----

const FORMAT = 1; // of queued operations and of the Mise-Op header
const SEND_TIMEOUT = 15000;
const RETRY = 30000;

let db = null;

function openDB() {
  return new Promise((resolve, reject) => {
    const req = indexedDB.open("mise", 1);
    req.onupgradeneeded = () => req.result.createObjectStore("ops", { keyPath: "seq", autoIncrement: true });
    req.onsuccess = () => {
      // Another tab deleting the database must not wait for this one.
      req.result.onversionchange = () => req.result.close();
      resolve(req.result);
    };
    req.onerror = () => reject(req.error);
  });
}

// tx runs work on the store and resolves to what it returned (or to the
// result, if that is a request) once the change is saved. Browsers close
// databases under a page (Safari after a time in the background), so it
// opens the database again once; if that fails too there is no queue any
// more and changes are sent directly.
async function tx(mode, work) {
  if (!db) throw new Error("no storage");
  try {
    return await run(mode, work);
  } catch (err) {
    if (err?.name === "QuotaExceededError") throw err;
    try {
      db.close();
      db = await openDB();
      return await run(mode, work);
    } catch (again) {
      db = null;
      throw again;
    }
  }
}

function run(mode, work) {
  return new Promise((resolve, reject) => {
    const t = db.transaction("ops", mode);
    const out = work(t.objectStore("ops"));
    t.oncomplete = () => resolve(out instanceof IDBRequest ? out.result : out);
    t.onerror = t.onabort = () => reject(t.error);
  });
}

// An operation: {seq, v, viewer, id, rev, kind, list, entry, name, fields,
// state, attempted, created, error}. rev counts changes made after it may
// have been sent. ops mirrors the stored ones of this viewer, in order.
let ops = [];
let unsaved = []; // shown already; being stored, or without storage

async function reload() {
  const stored = await tx("readonly", (s) => s.getAll());
  ops = [...stored.filter((op) => op.viewer === viewer), ...unsaved];
}

// change replaces the operation with what fn makes of it (null deletes it)
// and returns that. It reads the stored one, which another tab may be
// sending.
async function change(op, fn) {
  let next = null;
  if (!op.seq) {
    next = fn(op);
    const replace = (list) => list.flatMap((o) => (o.id !== op.id ? [o] : next ? [next] : []));
    unsaved = replace(unsaved);
    ops = replace(ops);
    return next;
  }
  await tx("readwrite", (s) => {
    const get = s.get(op.seq);
    get.onsuccess = () => {
      next = get.result ? fn(get.result) : null;
      if (next) s.put(next);
      else s.delete(op.seq);
    };
  });
  await reload();
  tabs?.postMessage("ops");
  return next;
}

const tabs = "BroadcastChannel" in window ? new BroadcastChannel("mise-ops") : null;

// newID is a random UUID. crypto.randomUUID needs HTTPS.
function newID() {
  const b = crypto.getRandomValues(new Uint8Array(16));
  b[6] = (b[6] & 0x0f) | 0x40;
  b[8] = (b[8] & 0x3f) | 0x80;
  const hex = [...b].map((x) => x.toString(16).padStart(2, "0")).join("");
  return hex.replace(/^(.{8})(.{4})(.{4})(.{4})(.{12})$/, "$1-$2-$3-$4-$5");
}

// ---- Connection ----

// up is whether mise was reachable last. The browser's own idea of being
// online only says there is a network.
let up = navigator.onLine && root.dataset.savedWhy !== "offline";
let savedAt = Number(root.dataset.savedAt ?? 0);
let fresh = savedAt || Date.now();
// kept are the addresses this device has copies of, for marking links.
let kept = new Set();

function setUp(now) {
  const changed = up !== now;
  up = now;
  if (changed && up) {
    if (document.querySelector("[data-offline-page]") && firstRetry()) {
      location.reload();
      return;
    }
    // Datastar reopens live streams when a page becomes visible; do not
    // wait for its next retry.
    document.dispatchEvent(new Event("visibilitychange"));
    wantRefresh();
  }
  if (up) flush();
  if (!changed) return;
  render();
  netChanged();
}

// firstRetry reports whether this page may load itself again: once per
// address, until it has loaded. mise can be reachable while one page is
// not, and would be asked for it over and over.
const RETRIED = "mise.retried";
function retried() {
  try {
    return JSON.parse(sessionStorage.getItem(RETRIED) ?? "[]");
  } catch {
    return null;
  }
}

function firstRetry() {
  const list = retried();
  const here = location.pathname + location.search;
  if (!list || list.includes(here)) return false;
  try {
    sessionStorage.setItem(RETRIED, JSON.stringify([...list, here].slice(-50)));
  } catch {
    return false; // could not tell the next time
  }
  return true;
}

function loaded() {
  const list = retried();
  const here = location.pathname + location.search;
  if (list?.includes(here)) sessionStorage.setItem(RETRIED, JSON.stringify(list.filter((u) => u !== here)));
}

let probing = null;
function probe() {
  probing ??= fetch("/manifest.webmanifest", { cache: "no-store", signal: AbortSignal.timeout?.(5000) })
    // A hotel's sign-in page answers too, but not with this.
    .then((res) => res.ok && (res.headers.get("content-type") ?? "").startsWith("application/manifest+json"))
    .catch(() => false)
    .then((ok) => {
      probing = null;
      setUp(ok);
    });
  return probing;
}

// ---- Sending ----

let flushing = null;
let flushAgain = false;
let retryTimer = 0;

// flush sends what is queued. It resolves when that is done or cannot go
// on, also when it was under way already.
function flush() {
  if (!db || !viewer || !up) return flushing ?? Promise.resolve();
  flushAgain = true;
  flushing ??= flushAll();
  return flushing;
}

async function flushAll() {
  await null; // so flushing is set before this ends
  const work = async () => {
    await reload();
    for (let op = next(); op && up; op = next()) if (!(await send(op))) return;
  };
  while (flushAgain) {
    flushAgain = false;
    try {
      // One tab sends at a time, so changes arrive in order.
      await (navigator.locks ? navigator.locks.request("mise-ops", work) : work());
    } catch (err) {
      console.warn("mise: sending queued changes", err);
    }
    render();
  }
  flushing = null; // right after the last look at flushAgain
}

const next = () => ops.find((op) => op.seq && !op.error);

function opHeader(op) {
  return [FORMAT, op.id, op.rev].concat(op.kind === "add" ? op.state : []).join(":");
}

const opURL = (op) => (op.kind === "add" ? `/groceries/lists/${op.list}/entries` : `/groceries/entries/${op.entry}/${op.kind}`);

const post = async (op) => {
  const res = await fetch(opURL(op), {
    method: "POST",
    headers: { "Datastar-Request": "true", "Mise-Op": opHeader(op), "Mise-Viewer": viewer },
    body: new URLSearchParams(op.fields),
    signal: AbortSignal.timeout?.(SEND_TIMEOUT),
  });
  return { res, patches: readPatches(await res.text()), result: res.headers.get("mise-op-result") };
};

const took = (result) => result === "applied" || result === "repeat";

// send sends one operation and reports whether to go on with the next. An
// operation leaves the queue only on an answer from mise itself.
async function send(queued) {
  const op = await change(queued, (o) => ({ ...o, attempted: true }));
  if (!op) return true;
  let answer;
  try {
    answer = await post(op);
  } catch {
    setUp(false);
    return false;
  }
  const { res, patches, result } = answer;
  const who = res.headers.get("mise-viewer");
  if (who === "none") {
    location.href = "/signin?next=" + encodeURIComponent(location.pathname + location.search);
    return false;
  }
  if (!who || res.status === 502 || res.status === 503 || res.status === 504) {
    setUp(false);
    return false;
  }
  if (who !== viewer) {
    // Another household or account since; the new page clears up.
    location.reload();
    return false;
  }
  if (res.status >= 500 || res.status === 408 || res.status === 429) {
    clearTimeout(retryTimer);
    retryTimer = setTimeout(flush, RETRY);
    return false;
  }

  const recent = Date.now() - op.created < 8000;
  const here = op.list === list && region;
  if (op.kind === "add" && op.state !== "removed" && !took(result) && result !== "gone") {
    await rejected(op, patches, here && recent);
    return true;
  }
  // The saved copy first: closed before that, mise still has the change in
  // the queue and shows it from there.
  await keepRegion(op.list, patches);
  // Changed again while it was on its way: send that too.
  const left = await change(op, (o) => (o.rev === op.rev ? null : o));
  if (took(result)) {
    if (here && !left) apply(patches, recent);
  } else if (result === "gone" && op.kind === "add") {
    // Its list is. There is no page left to correct it on.
    if (op.state !== "removed") flash("listGone", op.name);
  } else if (here && recent && result === "gone") {
    apply(patches, true);
  } else {
    flash(result === "gone" ? "gone" : "failed", op.name);
  }
  render();
  return true;
}

const addText = (op) => op.fields.find(([k]) => k === "text")?.[1] || op.name;

// giveBack puts what was typed back into the add field. It reports false
// when there is something else in it by now.
function giveBack(op) {
  const input = document.getElementById("add-input");
  if (op.kind !== "add" || op.list !== list || !input || input.value !== "") return false;
  setField(addText(op));
  return true;
}

// short is text that fits the bar.
const short = (text) => (text.length > 40 ? text.slice(0, 40).trimEnd() + "…" : text);

// rejected keeps an add the server will not take, for correction: in the
// add field if that is still empty, else in the list of waiting ones.
async function rejected(op, patches, recent) {
  if (recent && giveBack(op)) {
    await change(op, () => null);
    apply(patches, true);
    return;
  }
  const doc = new DOMParser().parseFromString(patches.map((p) => p.args.elements ?? "").join(""), "text/html");
  const message = doc.getElementById("add-error")?.textContent.trim();
  await change(op, (o) => ({ ...o, error: message || word("failed", { name: op.name }) }));
}

// sendNow sends a change that could not be stored. When that fails as well
// the change is given up, but not what was typed.
async function sendNow(op) {
  let answer = null;
  try {
    if (up) answer = await post(op);
  } catch {
    // No connection.
  }
  if (answer && took(answer.result)) {
    await change(op, () => null);
    apply(answer.patches, true);
    return;
  }
  if (op.kind === "add" && answer?.result !== "gone") {
    await rejected(op, answer?.patches ?? [], true);
  } else {
    await change(op, () => null);
  }
  if (answer?.result !== "invalid") flash("failed", op.name);
}

// ---- Patches ----

// readPatches reads the events of a Datastar answer.
function readPatches(text) {
  return text.split(/\n\n+/).flatMap((block) => {
    const lines = block.split("\n");
    const type = lines.find((l) => l.startsWith("event: "))?.slice(7);
    if (!type?.startsWith("datastar-patch-")) return [];
    const args = {};
    for (const l of lines) {
      if (!l.startsWith("data: ")) continue;
      const [, key, value] = /^data: (\S*) ?(.*)$/.exec(l);
      args[key] = key in args ? args[key] + "\n" + value : value;
    }
    return [{ type, args }];
  });
}

// patch hands an event to Datastar the way its own requests do.
function patch(type, args) {
  document.dispatchEvent(new CustomEvent("datastar-fetch", { detail: { type, el: document.body, argsRaw: args } }));
}

// apply applies an answer: the list, and what is about the change itself
// (its Undo, the sheet it came from) only while it is fresh. Signals are
// left out: the add field was cleared when the add was queued.
function apply(patches, recent) {
  for (const p of patches) {
    if (p.type !== "datastar-patch-elements") continue;
    if (recent || isRegion(p)) patch(p.type, p.args);
  }
}

const isRegion = (p) => p.type === "datastar-patch-elements" && Boolean(p.args.elements?.startsWith('<div id="groceries-live"'));

// keepRegion puts the list a patch carries into this device's copies of
// its page, so they show at once what the server last said.
let keeping = Promise.resolve();
function keepRegion(id, patches) {
  const html = patches.findLast?.(isRegion)?.args.elements;
  if (html && viewer && "offline" in root.dataset && "caches" in window) {
    keeping = keeping.then(() => putRegion(id, html)).catch(() => {}); // the next refresh has it
  }
  return keeping;
}

async function putRegion(id, html) {
  const name = "mise-pages-" + viewer;
  // Opening would bring back what a sign-out deleted.
  if (!(await caches.has(name))) return;
  const cache = await caches.open(name);
  for (const key of [`/groceries/lists/${id}`, "/groceries"]) {
    const res = await cache.match(key);
    if (!res) continue;
    const doc = new DOMParser().parseFromString(await res.text(), "text/html");
    const old = doc.getElementById("groceries-live");
    if (!old || doc.querySelector(".groceries")?.dataset.list !== id) continue;
    old.outerHTML = html;
    const headers = new Headers(res.headers);
    headers.set("mise-saved-at", String(Date.now()));
    await cache.put(key, new Response("<!DOCTYPE html>" + doc.documentElement.outerHTML, { headers }));
  }
}

function setField(text) {
  patch("datastar-patch-signals", { signals: JSON.stringify({ add: text, _opts: [], _sel: -1, _for: "" }) });
}

// ---- Queueing ----

const OP_PATH = /^\/groceries\/(?:entries\/([\w-]+)\/(check|uncheck|remove)|lists\/([\w-]+)\/entries)$/;

const queueable = (form) => Boolean(db && list && "offline" in root.dataset && OP_PATH.test(form.getAttribute("action") ?? ""));

const byEntry = (id) => region?.querySelector(`[data-entry="${CSS.escape(id)}"]`);
const byCart = (id) => region?.querySelector(`[data-cart-entry="${CSS.escape(id)}"]`);

async function queue(op) {
  op = { v: FORMAT, viewer, id: newID(), rev: 1, attempted: false, created: Date.now(), list, fields: [], ...op };
  // Show it now; the stored one takes its place.
  unsaved = [...unsaved, op];
  ops = [...ops, op];
  render();
  try {
    await tx("readwrite", (s) => {
      s.add({ ...op });
    });
    unsaved = unsaved.filter((o) => o !== op);
    await reload();
    tabs?.postMessage("ops");
  } catch (err) {
    console.warn("mise: queue a change", err);
    await sendNow(op);
  }
  render();
  // Without a connection an add lands below the list, maybe out of sight.
  if (!up && op.kind === "add") document.querySelector("#waiting li:last-child")?.scrollIntoView({ block: "nearest" });
  flush();
}

// queueForm queues what form would send. It reports false for an add
// without text, which the server answers.
function queueForm(form, submitter) {
  const [, entry, kind, target] = OP_PATH.exec(form.getAttribute("action"));
  if (entry) {
    const el = byEntry(entry) ?? byCart(entry);
    queue({ kind, entry, name: el?.dataset.name ?? el?.textContent.trim() ?? form.dataset.name ?? "" });
    form.closest("dialog")?.close();
    return true;
  }
  const data = new FormData(form, submitter);
  const text = (data.get("text") ?? "").trim();
  const name = submitter?.dataset.itemName ?? text;
  if (!name) return false;
  queue({ kind: "add", list: target, name, state: "open", fields: [...data].map(([k, v]) => [k, String(v)]) });
  const input = document.getElementById("add-input");
  if (form.contains(input)) {
    setField("");
    // Overtake suggestions still being fetched for the old text.
    if (up) input.dispatchEvent(new Event("input", { bubbles: true }));
    const error = document.getElementById("add-error");
    if (error) error.textContent = "";
  }
  return true;
}

// ---- What the queue shows ----

function clone(id) {
  return document.getElementById(id).content.firstElementChild.cloneNode(true);
}

function label(el, name) {
  for (const n of [el, ...el.querySelectorAll("[data-label]")]) {
    if (n.dataset.label) n.setAttribute("aria-label", n.dataset.label.replace("{name}", name));
  }
}

function hide(el) {
  if (el.hidden) return;
  el.hidden = true;
  el.dataset.overlayHidden = "";
}

function count(el, by) {
  if (!el || by === 0) return;
  el.dataset.overlayText = el.textContent;
  el.textContent = el.textContent.replace(/\d+/, (n) => String(Math.max(0, Number(n) + by)));
}

// overlay lays the queued check-offs, put-backs and removals over the list
// the server rendered. It first undoes what it did before, so it can run at
// any time; a patch that came in between has undone some of that itself.
// Without either a new list or other changes there is nothing to do.
let laid = "";
let patched = false;
function overlay() {
  if (!region) return;
  const want = new Map();
  for (const op of ops) if (op.entry) want.set(op.entry, op.kind);
  const now = JSON.stringify([...want]);
  if (now === laid && !patched) return;
  laid = now;
  patched = false;
  for (const el of region.querySelectorAll("[data-overlay]")) el.remove();
  for (const el of region.querySelectorAll("[data-overlay-hidden]")) {
    el.hidden = false;
    delete el.dataset.overlayHidden;
  }
  for (const el of region.querySelectorAll("[data-overlay-text]")) {
    el.textContent = el.dataset.overlayText;
    delete el.dataset.overlayText;
  }

  let open = 0;
  let cart = 0;
  for (const [id, kind] of want) {
    const row = byEntry(id);
    const chip = byCart(id);
    if (row && kind !== "uncheck") {
      hide(row);
      open--;
      if (kind === "check") {
        cartList().append(cartChip(id, row.dataset.name));
        cart++;
      }
    } else if (chip && kind !== "check") {
      hide(chip);
      cart--;
      if (kind === "uncheck") {
        putBack(chip);
        open++;
      }
    }
  }
  for (const group of region.querySelectorAll(".list-group")) {
    const items = group.querySelectorAll("li");
    const visible = [...items].filter((li) => !li.hidden).length;
    if (items.length > 0 && visible === 0) hide(group);
    const n = group.querySelector(".list-group__count");
    if (n) count(n, visible - Number(n.textContent));
  }
  count(region.querySelector("[data-open-count]"), open);
  count(region.querySelector("[data-tab-count]"), open);
  const inCart = region.querySelector("[data-cart-count]");
  count(inCart, cart);
  if (inCart && cart > 0 && inCart.hidden) {
    inCart.hidden = false;
    inCart.dataset.overlayShown = "";
  } else if (inCart && "overlayShown" in inCart.dataset && cart <= 0) {
    inCart.hidden = true;
    delete inCart.dataset.overlayShown;
  }
}

function cartList() {
  let cart = region.querySelector("[data-cart]");
  if (!cart) {
    cart = clone("waiting-cart");
    cart.dataset.overlay = "";
    const groups = region.querySelectorAll("[data-group]:not([data-cart-entry])");
    (groups[groups.length - 1] ?? region.querySelector(".list-meta")).after(cart);
  }
  return cart.querySelector("ul");
}

function cartChip(id, name) {
  const li = clone("waiting-chip");
  li.dataset.overlay = "";
  li.dataset.name = name;
  li.dataset.overlayEntry = id;
  li.querySelector("form").setAttribute("action", `/groceries/entries/${id}/uncheck`);
  li.querySelector("[data-chip-name]").textContent = name;
  label(li, name);
  return li;
}

// putBack shows the row the server sent along with a cart chip, in its
// category's group.
function putBack(chip) {
  const row = chip.querySelector("template").content.firstElementChild.cloneNode(true);
  row.dataset.overlay = "";
  row.removeAttribute("id"); // the server's row will have it
  let group = region.querySelector(`section[data-group="${CSS.escape(chip.dataset.group)}"]`);
  if (!group) {
    group = clone("waiting-group");
    group.dataset.overlay = "";
    group.dataset.group = chip.dataset.group;
    group.querySelector("h2").textContent = chip.dataset.groupName;
    region.querySelector("[data-cart]").before(group);
  }
  group.querySelector("ul").append(row);
}

const watcher = new MutationObserver(() => {
  patched = true;
  lay();
});

// lay updates the page to the queue without watching its own changes.
function lay() {
  watcher.disconnect();
  overlay();
  waiting();
  mark();
  keepFocus();
  if (region) watcher.observe(region, { childList: true, subtree: true, attributes: true, characterData: true });
}

// ---- Focus ----

// Changing the list can take away the control that has the focus. at is
// where it was: the entry, and those after it.
let at = null;
const ITEM = "[data-entry], [data-cart-entry], [data-overlay-entry], [data-op]";
const itemID = (li) => li.dataset.entry ?? li.dataset.cartEntry ?? li.dataset.overlayEntry ?? li.dataset.op;
const visible = (el) => el.isConnected && el.getClientRects().length > 0;

document.addEventListener("focusin", (e) => {
  const li = e.target.closest?.("#groceries-live li, #waiting li");
  if (!li?.matches(ITEM)) {
    at = null;
    return;
  }
  const items = [...document.querySelectorAll(ITEM)].filter(visible);
  const row = li.matches(".entry");
  const i = items.indexOf(li);
  // The next of its kind, or else the one before.
  const near = [...items.slice(i + 1), ...items.slice(0, Math.max(i, 0)).reverse()].filter((o) => o.matches(".entry") === row);
  at = { el: e.target, row, more: e.target.matches(".entry__more"), ids: [itemID(li), ...near.map(itemID)] };
});

// keepFocus moves the focus on when its control is gone: to the same one of
// a new rendering, else to its neighbour's, else to the entry wherever it is.
function keepFocus() {
  if (!at || visible(at.el) || (document.activeElement && document.activeElement !== document.body && document.activeElement !== at.el)) return;
  const items = [...document.querySelectorAll(ITEM)].filter(visible);
  const target =
    at.ids.map((id) => items.find((li) => itemID(li) === id && li.matches(".entry") === at.row)).find(Boolean) ??
    items.find((li) => itemID(li) === at.ids[0]);
  if (!target) return;
  const same = at.more && itemID(target) === at.ids[0] ? target.querySelector(".entry__more:not([hidden])") : null;
  (same ?? target.querySelector("button:not([disabled]):not([hidden])"))?.focus({ preventScroll: true });
}

// waiting lists the adds that have not reached the server. Online they
// take a moment only, which is not worth showing.
let waitingTimer = 0;
function waiting() {
  const box = document.getElementById("waiting");
  if (!box) return;
  clearTimeout(waitingTimer);
  const adds = ops.filter((op) => op.kind === "add" && op.list === list && op.state !== "removed");
  const shown = adds.filter((op) => op.error || !up || Date.now() - op.created > 600);
  if (shown.length < adds.length) waitingTimer = setTimeout(waiting, 650);
  const ul = box.querySelector("[data-waiting-list]");
  for (const li of [...ul.children]) if (!shown.some((op) => op.id === li.dataset.op)) li.remove();
  shown.forEach((op, i) => {
    let li = [...ul.children].find((el) => el.dataset.op === op.id);
    if (!li) {
      li = clone("waiting-row");
      li.dataset.op = op.id;
      li.querySelector(".entry__name").textContent = op.name;
      label(li, op.name);
    }
    if (ul.children[i] !== li) ul.insertBefore(li, ul.children[i] ?? null);
    li.classList.toggle("entry--checked", op.state === "checked");
    li.classList.toggle("entry--error", Boolean(op.error));
    if (op.error) li.querySelector("[data-waiting-note]").textContent = op.error;
    const check = li.querySelector("[data-waiting-check]");
    check.setAttribute("aria-pressed", String(op.state === "checked"));
    check.disabled = Boolean(op.error);
    li.querySelector("[data-waiting-edit]").hidden = !op.error;
  });
  box.hidden = shown.length === 0;
}

async function waitingClick(e) {
  const li = e.target.closest("#waiting [data-op]");
  const button = e.target.closest("button");
  if (!li || !button) return;
  const op = ops.find((o) => o.id === li.dataset.op);
  if (!op || !(op.seq || op.error)) return; // still being stored
  // What may have been sent already is changed by a newer revision.
  const newer = (o, state) => ({ ...o, state, rev: o.attempted ? o.rev + 1 : o.rev });
  if ("waitingCheck" in button.dataset) {
    await change(op, (o) => newer(o, o.state === "checked" ? "open" : "checked"));
  } else if ("waitingRemove" in button.dataset) {
    await change(op, (o) => (o.attempted && !o.error ? newer(o, "removed") : null));
  } else if ("waitingEdit" in button.dataset) {
    await change(op, () => null);
    setField(addText(op));
    document.getElementById("add-input").focus();
  }
  render();
  flush();
}

// ---- The bar ----

const bar = document.getElementById("offline-bar");
let note = "";
let noteTimer = 0;

function word(key, vars = {}) {
  const text = bar?.dataset[`${key}Text`] ?? "";
  return Object.entries(vars).reduce((s, [k, v]) => s.replace(`{${k}}`, v), text);
}

// flash shows a note in the bar for a moment.
function flash(key, name = "") {
  note = word(key, { name });
  clearTimeout(noteTimer);
  noteTimer = setTimeout(() => {
    note = "";
    showBar();
  }, 4000);
  showBar();
}

function when(ms) {
  const at = new Date(ms);
  const today = at.toDateString() === new Date().toDateString();
  return at.toLocaleString(root.lang || undefined, today ? { timeStyle: "short" } : { dateStyle: "medium", timeStyle: "short" });
}

// failed is the first add that was not taken and is not on this page, where
// the list of waiting ones shows it.
const failed = () => ops.find((op) => op.error && !(op.list === list && document.getElementById("waiting")));

function showBar() {
  if (!bar) return;
  const parts = [];
  const bad = note ? null : failed();
  let reloadable = false;
  if (note) {
    parts.push(note);
  } else {
    if (!up) {
      parts.push(word("saved", { t: when(fresh) }));
    } else if (savedAt) {
      parts.push(root.dataset.savedWhy === "slow" ? word("slow", { t: when(savedAt) }) : word("back"));
      reloadable = true;
    }
    if (bad) parts.push(bad.error.includes(bad.name) ? bad.error : `${word("rejected", { name: short(bad.name) })}: ${bad.error}`);
    const n = ops.filter((op) => !op.error && (!up || Date.now() - op.created > 3000)).length;
    if (n > 0) parts.push(n === 1 ? word("waitingOne") : word("waiting", { n: String(n) }));
  }
  const text = parts.join(" · ");
  const el = bar.querySelector("[data-bar-text]");
  // Unchanged text is not set again, or it would be read out again.
  if (el.textContent !== text) el.textContent = text;
  const link = bar.querySelector("[data-bar-reload]");
  link.hidden = !reloadable;
  link.href = location.pathname + location.search;
  const edit = bar.querySelector("[data-bar-edit]");
  edit.hidden = !bad;
  if (bad) edit.href = `/groceries/lists/${bad.list}`;
  bar.querySelector("[data-bar-discard]").hidden = !bad;
  bar.hidden = text === "";
}

bar?.querySelector("[data-bar-discard]").addEventListener("click", async () => {
  const bad = failed();
  if (bad) await change(bad, () => null);
  render();
});

function render() {
  lay();
  showBar();
  if (leaving && ops.length === 0) leaving();
}

// ---- What needs a connection ----

const path = (a) => {
  const url = new URL(a.href, location.href);
  if (url.pathname.endsWith("/cook")) url.searchParams.delete("step");
  return url.pathname + url.search;
};

// needsNet reports whether el does nothing useful without a connection.
function needsNet(el) {
  if (el.closest(".entry__more, #waiting, #offline-bar, [data-cook-go]")) return false;
  if (el.closest(".stepper")) return true;
  if (el.matches("button")) {
    const form = el.type === "submit" ? el.form : null;
    return Boolean(form) && form.method !== "dialog" && form.id !== "search-form" && !queueable(form);
  }
  const action = el.getAttribute("data-on:click__prevent") ?? "";
  if (/@get|@post|\$shown/.test(action)) return true;
  const href = el.getAttribute("href") ?? "";
  return href.startsWith("/") && !kept.has(path(el));
}

// mark greys out what needs a connection while there is none.
function mark() {
  if (up) {
    for (const el of document.querySelectorAll("[data-needs-net]")) {
      el.removeAttribute("data-needs-net");
      el.removeAttribute("aria-disabled");
      if (el.matches(".stepper__input")) el.readOnly = false;
    }
    return;
  }
  for (const el of document.querySelectorAll("main a, main button, .assistant a, .assistant button, .cook a, .cook button, .nav a, dialog a, dialog button, .stepper__input")) {
    if (el.hasAttribute("data-needs-net") || !needsNet(el)) continue;
    el.setAttribute("data-needs-net", "");
    el.setAttribute("aria-disabled", "true");
    if (el.matches(".stepper__input")) el.readOnly = true;
  }
}

async function netChanged() {
  if (up) return;
  try {
    const cache = await caches.open("mise-pages-" + viewer);
    kept = new Set(["/"]);
    for (const res of await cache.keys()) {
      if (!(await cache.match(res)).headers.has("mise-skip")) kept.add(new URL(res.url).pathname);
    }
  } catch {
    kept = new Set(); // no copies without HTTPS
  }
  for (const el of document.querySelectorAll("a[data-needs-net]")) {
    el.removeAttribute("data-needs-net");
    el.removeAttribute("aria-disabled");
  }
  mark();
  search();
}

function stop(e) {
  e.preventDefault();
  e.stopImmediatePropagation();
}

// Runs before Datastar's and app.js's handlers.
document.addEventListener(
  "submit",
  (e) => {
    const form = e.target;
    if (queueable(form)) {
      if (queueForm(form, e.submitter) || !up) stop(e);
      return;
    }
    if (!up && form.method !== "dialog") {
      stop(e);
      if (form.id !== "search-form") flash("needs");
      return;
    }
    if (LEAVES.test(form.getAttribute("action") ?? "") && ops.length > 0 && !("leave" in form.dataset)) {
      stop(e);
      leave(form);
    }
  },
  true,
);

document.addEventListener(
  "click",
  (e) => {
    if (up || !(e.target instanceof Element)) return;
    const more = e.target.closest(".entry__more[href]");
    if (more) {
      stop(e);
      entrySheet(more.closest("[data-entry]"));
    } else if (e.target.closest("[data-needs-net]")) {
      stop(e);
      flash("needs");
    }
  },
  true,
);

document.addEventListener("click", waitingClick);

// entrySheet offers what can be done to an entry without a connection.
function entrySheet(row) {
  const dialog = clone("waiting-entry");
  dialog.querySelector("h2").textContent = row.dataset.name;
  dialog.querySelector("form").setAttribute("action", `/groceries/entries/${row.dataset.entry}/remove`);
  dialog.querySelector("[data-entry-close]").addEventListener("click", () => dialog.close());
  dialog.addEventListener("close", () => dialog.remove());
  document.body.append(dialog);
  dialog.showModal();
}

// ---- Leaving ----

// Signing out and changing household delete what is on the device.
const LEAVES = /^\/signout$|^\/settings\/households\/[^/]+\/(switch|leave)$|^\/invite\/[^/]+$/;

// leaving answers the open question once nothing is left to lose.
let leaving = null;
const LEAVE_WAIT = 4000;

async function leave(form) {
  if ("leaves" in form.dataset) return; // a second click
  form.dataset.leaves = "";
  await Promise.race([flush(), new Promise((resolve) => setTimeout(resolve, LEAVE_WAIT))]);
  if (ops.length > 0 && document.getElementById("offline-leave")) {
    const ok = await new Promise((resolve) => {
      const dialog = clone("offline-leave");
      dialog.addEventListener("click", (e) => {
        const answer = e.target.closest("[data-leave]")?.dataset.leave;
        if (answer) dialog.close(answer);
      });
      dialog.addEventListener("close", () => {
        dialog.remove();
        resolve(dialog.returnValue === "yes");
      });
      document.body.append(dialog);
      dialog.showModal();
      leaving = () => dialog.close("yes");
    });
    leaving = null;
    delete form.dataset.leaves;
    if (!ok) return;
  }
  form.dataset.leave = "";
  form.requestSubmit();
}

// clearOthers deletes what viewers other than this page's queued.
async function clearOthers() {
  await tx("readwrite", (s) => {
    s.openCursor().onsuccess = (e) => {
      const cursor = e.target.result;
      if (!cursor) return;
      if (cursor.value.viewer !== viewer) cursor.delete();
      cursor.continue();
    };
  });
}

// signedOut deletes everything private. The service worker does so too; it
// may not have seen this page load.
async function signedOut() {
  navigator.serviceWorker?.controller?.postMessage({ type: "signed-out" });
  if ("caches" in window) {
    for (const name of await caches.keys()) if (/^mise-(pages|photos|meta)/.test(name)) await caches.delete(name);
  }
}

// ---- Search ----

const fold = (s) =>
  s
    .normalize("NFD")
    .replace(/\p{M}/gu, "")
    .toLowerCase();

// search answers the recipe search from the kept index.
async function search() {
  const input = document.getElementById("search-input");
  const box = document.getElementById("search-results");
  if (!input || !box || up) return;
  let index;
  try {
    const cache = await caches.open("mise-pages-" + viewer);
    index = await (await cache.match("/offline/index")).json();
  } catch {
    return;
  }
  document.querySelector("[data-recent]")?.setAttribute("hidden", "");
  const words = fold(input.value).split(/\s+/).filter(Boolean);
  const hits = index.recipes.filter((r) => {
    const text = fold([r.name, ...(r.tags ?? [])].join(" "));
    return words.every((w) => text.includes(w));
  });
  const ul = document.createElement("ul");
  ul.className = "list";
  ul.setAttribute("role", "list");
  ul.append(...hits.map(hit));
  const p = document.createElement("p");
  p.className = "muted";
  p.setAttribute("role", "status");
  p.textContent = `${word("search")} (${hits.length})`;
  box.replaceChildren(p, ...(hits.length > 0 ? [ul] : []));
}

function hit(r) {
  const li = document.createElement("li");
  const a = document.createElement("a");
  a.className = "list__link hit";
  a.href = r.url;
  let tile;
  if (r.photo) {
    tile = document.createElement("img");
    tile.className = "tile";
    tile.src = r.photo;
    tile.alt = "";
    tile.loading = "lazy";
  } else {
    tile = document.createElement("span");
    tile.className = `tile avatar--${r.tint}`;
    tile.setAttribute("aria-hidden", "true");
    tile.textContent = [...r.name.trim()][0]?.toUpperCase() ?? "";
  }
  const text = document.createElement("span");
  text.className = "list__text";
  const name = document.createElement("span");
  name.className = "hit__name";
  name.textContent = r.name;
  text.append(name);
  if (r.meta) {
    const meta = document.createElement("span");
    meta.className = "muted";
    meta.textContent = r.meta;
    text.append(meta);
  }
  a.append(tile, text);
  li.append(a);
  return li;
}

document.addEventListener(
  "input",
  (e) => {
    if (up || e.target.id !== "search-input") return;
    e.stopImmediatePropagation();
    search();
  },
  true,
);

// ---- Keeping copies current ----

let refreshTimer = 0;
let refreshed = 0;
let worker = null; // the registration, once there is an active one

// wantRefresh asks the service worker to update its copies, soon and not
// too often.
function wantRefresh() {
  if (!viewer || !("offline" in root.dataset) || !("serviceWorker" in navigator) || navigator.connection?.saveData) return;
  if (refreshTimer) return;
  refreshTimer = setTimeout(refresh, Math.max(3000, refreshed + 20000 - Date.now()));
}

function refresh() {
  clearTimeout(refreshTimer);
  refreshTimer = 0;
  if (!up || !worker) return;
  refreshed = Date.now();
  worker.active?.postMessage({ type: "refresh" });
}

// A page that is hidden may not come back, so it asks now; the worker goes
// on without it.
const hideRefresh = () => {
  if (refreshTimer) refresh();
};
document.addEventListener("visibilitychange", () => {
  if (document.visibilityState === "hidden") hideRefresh();
});
window.addEventListener("pagehide", hideRefresh);

if (viewer && "serviceWorker" in navigator) {
  navigator.serviceWorker.ready.then((reg) => {
    worker = reg;
    // On a first visit it may start after the page asked.
    if (!refreshed) wantRefresh();
  });
}

document.addEventListener("datastar-fetch", (e) => {
  switch (e.detail.type) {
    case "datastar-patch-elements":
      // The assistant's stream says nothing about the page.
      if (e.detail.el.closest?.("#assistant")) break;
      // The page's live stream is through: what it shows is current.
      fresh = Date.now();
      if (savedAt && e.detail.el !== document.body) {
        savedAt = 0;
        showBar();
      }
      if (list) keepRegion(list, [{ type: e.detail.type, args: e.detail.argsRaw }]);
      wantRefresh();
      break;
    case "retrying":
    case "retries-failed":
      if (up) probe();
      break;
  }
});

// ---- Start ----

window.addEventListener("online", probe);
window.addEventListener("offline", () => setUp(false));
document.addEventListener("visibilitychange", (e) => {
  if (!e.isTrusted || document.visibilityState !== "visible") return;
  if (up) flush();
  else probe();
});
window.addEventListener("focus", () => (up ? flush() : probe()));
setInterval(() => {
  if (!up && document.visibilityState === "visible") probe();
}, 10000);
tabs?.addEventListener("message", async () => {
  if (!db) return;
  await reload();
  render();
});

window.mise = {
  ...window.mise,
  opHeaders: () => ({ "Mise-Op": `${FORMAT}:${newID()}:1` }),
  // Whether changes are queued; before the storage is open, and without
  // any, Datastar sends them.
  queueing: () => db !== null,
};

async function start() {
  const page = document.querySelector("[data-offline-page]");
  if (!page) loaded();
  if (page && /^\/recipes\/[^/]+(\/cook)?$/.test(location.pathname) && location.search) {
    const base = page.querySelector("[data-offline-base]");
    base.querySelector("a").href = location.pathname;
    base.hidden = false;
  }
  const input = document.getElementById("search-input");
  if (savedAt && input) input.value = new URL(location.href).searchParams.get("q") ?? "";

  const out = location.pathname === "/signin" && !viewer;
  if (out) await signedOut().catch(() => {});
  if (!viewer && !out) return;
  try {
    db = await openDB();
    await clearOthers();
    await reload();
  } catch {
    db = null; // no storage here (a private window); changes are sent directly
  }
  if (out) return;
  render();
  if (!up) {
    netChanged();
    probe();
  }
  flush();
  wantRefresh();
}

start();
