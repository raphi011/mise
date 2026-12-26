// mise: small enhancements that need no server round trip. Every feature
// here has a plain HTML fallback; storage can be unavailable (private
// windows, blocked site data), so every access is guarded.

const RECENT_KEY = "mise.recentSearches";
const RECENT_MAX = 6;

function readRecent() {
  try {
    const v = JSON.parse(localStorage.getItem(RECENT_KEY) || "[]");
    return Array.isArray(v) ? v.filter((t) => typeof t === "string") : [];
  } catch {
    return [];
  }
}

function saveRecent(term) {
  term = (term || "").trim();
  if (!term) return;
  const list = [term, ...readRecent().filter((t) => t.toLowerCase() !== term.toLowerCase())].slice(0, RECENT_MAX);
  try {
    localStorage.setItem(RECENT_KEY, JSON.stringify(list));
  } catch {
    // Not stored; recent searches are a convenience.
  }
}

// Recent searches show while the search field is empty.
function renderRecent() {
  const box = document.querySelector("[data-recent]");
  const input = document.getElementById("search-input");
  if (!box || !input) return;
  const list = box.querySelector("[data-recent-list]");
  const terms = readRecent();
  list.replaceChildren(
    ...terms.map((term) => {
      const li = document.createElement("li");
      const b = document.createElement("button");
      b.type = "button";
      b.className = "chip";
      b.dataset.recentTerm = term;
      b.textContent = term;
      li.append(b);
      return li;
    }),
  );
  box.hidden = terms.length === 0 || input.value.trim() !== "";
}

// ---- Editor ----

const isGroup = (row) => row.hasAttribute("data-row-group");

// groupRows returns a group's heading and the ingredients below it.
function groupRows(heading) {
  const rows = [heading];
  for (let li = heading.nextElementSibling; li && !isGroup(li); li = li.nextElementSibling) rows.push(li);
  return rows;
}

// moveRow moves an ingredient by one row, past a heading into the next
// group, or a heading with its ingredients past the group next to it. Above
// a heading, ingredients without one join its group one by one. The server
// does the same without JavaScript (moveRow in recipe_edit.go).
function moveRow(li, up) {
  const prev = li.previousElementSibling;
  if (up) {
    if (!prev) return;
    let before = prev;
    if (isGroup(li)) {
      while (before && !isGroup(before)) before = before.previousElementSibling;
    }
    if (isGroup(li) && before) before.before(...groupRows(li));
    else prev.before(li);
    return;
  }
  const rows = isGroup(li) ? groupRows(li) : [li];
  const next = rows.at(-1).nextElementSibling;
  if (!next) return;
  (isGroup(li) ? groupRows(next).at(-1) : next).after(...rows);
}

// refreshRows updates which move buttons are usable after rows change.
function refreshRows(rows) {
  const items = [...rows.querySelectorAll(":scope > [data-row]")];
  const lastGroup = items.findLast(isGroup);
  items.forEach((li, i) => {
    li.querySelector('[data-row-move="up"]').disabled = i === 0;
    li.querySelector('[data-row-move="down"]').disabled = i === items.length - 1 || li === lastGroup;
  });
}

// labelRow names a row's buttons after what is typed in it.
function labelRow(li) {
  const name = li.querySelector("input[name=ing_name]").value.trim();
  const amount = li.querySelector("input[name=ing_amount]").value.trim();
  for (const btn of li.querySelectorAll("[data-row-move]")) {
    const { label, labelUnnamed } = btn.dataset;
    btn.setAttribute("aria-label", !name && labelUnnamed ? labelUnnamed : label.replace("%s", () => name || amount));
  }
}

// addGroup appends an empty heading, for the ingredients added after it.
function addGroup(rows) {
  const li = document.getElementById("group-template").content.firstElementChild.cloneNode(true);
  const input = li.querySelector("input[name=ing_name]");
  const key = li.querySelector("input[name=ing_key]");
  key.value += "n" + Date.now().toString(36) + Math.random().toString(36).slice(2, 8);
  input.id = "ing-name-" + key.value;
  li.querySelector("label").htmlFor = input.id;
  for (const btn of li.querySelectorAll("[data-row-move]")) btn.value = btn.dataset.rowMove + ":" + key.value;
  rows.append(li);
  refreshRows(rows);
  input.focus();
}

// renumberSteps keeps step numbers, ids, labels and move buttons in order.
function renumberSteps(steps) {
  const items = [...steps.querySelectorAll(":scope > [data-step]")];
  items.forEach((li, i) => {
    const n = String(i + 1);
    li.querySelector("[data-step-n]").textContent = n;
    const relabel = (el) => (el.textContent = el.textContent.replace(/\d+/, n));
    const rename = (btn, action) => {
      btn.value = action + ":" + i;
      btn.setAttribute("aria-label", btn.getAttribute("aria-label").replace(/\d+/, n));
    };
    const area = li.querySelector("textarea");
    area.id = "step-" + i;
    const label = li.querySelector("[data-step-label]");
    label.htmlFor = area.id;
    relabel(label);
    const timer = li.querySelector("input[name=step_timer]");
    timer.id = "step-timer-" + i;
    const timerLabel = li.querySelector("[data-step-timer-label]");
    timerLabel.htmlFor = timer.id;
    relabel(timerLabel);
    rename(li.querySelector("[data-step-remove]"), "step-remove");
    const up = li.querySelector('[data-step-move="up"]');
    const down = li.querySelector('[data-step-move="down"]');
    rename(up, "step-up");
    rename(down, "step-down");
    up.disabled = i === 0;
    down.disabled = i === items.length - 1;
  });
}

// dragSteps reorders steps by dragging a step's grip. The neighbours move
// around the dragged step, which stays in the document and so keeps the
// pointer.
function dragSteps(steps) {
  steps.classList.add("step-rows--sortable");
  let dragged = null;
  const end = () => {
    if (!dragged) return;
    dragged.classList.remove("step-row--dragging");
    dragged = null;
    renumberSteps(steps);
  };
  steps.addEventListener("pointerdown", (e) => {
    const grip = e.target.closest("[data-step-grip]");
    if (!grip || e.button !== 0) return;
    e.preventDefault();
    dragged = grip.closest("[data-step]");
    dragged.classList.add("step-row--dragging");
    grip.setPointerCapture(e.pointerId);
  });
  steps.addEventListener("pointermove", (e) => {
    if (!dragged) return;
    const middle = (el) => {
      const r = el.getBoundingClientRect();
      return r.top + r.height / 2;
    };
    const before = dragged.previousElementSibling;
    for (let prev = before; prev && e.clientY < middle(prev); prev = dragged.previousElementSibling) {
      dragged.after(prev);
    }
    for (let next = dragged.nextElementSibling; next && e.clientY > middle(next); next = dragged.nextElementSibling) {
      dragged.before(next);
    }
    if (dragged.previousElementSibling !== before) renumberSteps(steps);
  });
  steps.addEventListener("pointerup", end);
  steps.addEventListener("pointercancel", end);
}

// Steps are added, moved and removed in place; without JavaScript the
// buttons submit the form and the server does the same.
function setupSteps() {
  const fields = document.querySelector("[data-steps-fields]");
  if (!fields) return;
  const steps = fields.querySelector("[data-steps]");
  const template = document.getElementById("step-template");
  renumberSteps(steps);
  dragSteps(steps);
  fields.addEventListener("click", (e) => {
    const add = e.target.closest("[data-step-add]");
    const rm = e.target.closest("[data-step-remove]");
    const move = e.target.closest("[data-step-move]");
    if (move) {
      e.preventDefault();
      const li = move.closest("[data-step]");
      if (move.dataset.stepMove === "up") {
        if (li.previousElementSibling) li.previousElementSibling.before(li);
      } else if (li.nextElementSibling) {
        li.nextElementSibling.after(li);
      }
      renumberSteps(steps);
      if (!move.disabled) move.focus();
      else li.querySelector("textarea").focus();
    } else if (add) {
      e.preventDefault();
      const li = template.content.firstElementChild.cloneNode(true);
      steps.append(li);
      renumberSteps(steps);
      li.querySelector("textarea").focus();
    } else if (rm) {
      e.preventDefault();
      const li = rm.closest("[data-step]");
      const next = li.nextElementSibling || li.previousElementSibling;
      li.remove();
      renumberSteps(steps);
      (next ? next.querySelector("textarea") : fields.querySelector("[data-step-add]")).focus();
    }
  });
}

function setupRows() {
  const rows = document.querySelector("[data-rows]");
  if (!rows) return;
  refreshRows(rows);
  // Rows appended by the server (typed ingredient lines).
  new MutationObserver(() => refreshRows(rows)).observe(rows, { childList: true });
  document.querySelector("[data-group-add]").addEventListener("click", (e) => {
    e.preventDefault();
    addGroup(rows);
  });
  rows.addEventListener("input", (e) => labelRow(e.target.closest("[data-row]")));
  // Enter after a group's name goes on to its ingredients. Saving here would
  // drop a group that has none yet.
  rows.addEventListener("keydown", (e) => {
    if (e.key !== "Enter" || e.isComposing || e.target.name !== "ing_name" || !e.target.closest("[data-row-group]")) return;
    e.preventDefault();
    document.getElementById("ing-new").focus();
  });
  rows.addEventListener("click", (e) => {
    const btn = e.target.closest("[data-row-move]");
    if (!btn) return;
    e.preventDefault();
    const li = btn.closest("[data-row]");
    switch (btn.dataset.rowMove) {
      case "up":
        moveRow(li, true);
        break;
      case "down":
        moveRow(li, false);
        break;
      case "remove": {
        const next = li.nextElementSibling || li.previousElementSibling;
        li.remove();
        (next ? next.querySelector("input[name=ing_name]") : document.getElementById("ing-new")).focus();
        return;
      }
    }
    refreshRows(rows);
    if (!btn.disabled) btn.focus();
    else li.querySelector("input[name=ing_name]").focus();
  });
}

function setupPhoto() {
  const box = document.querySelector("[data-photo]");
  if (!box) return;
  const input = box.querySelector("input[type=file]");
  const img = box.querySelector("[data-photo-preview]");
  const empty = box.querySelector("[data-photo-empty]");
  const error = box.querySelector("[data-photo-error]");
  let url = null;
  input.addEventListener("change", () => {
    const file = input.files && input.files[0];
    error.textContent = "";
    if (!file) return;
    if (file.size > Number(input.dataset.max)) {
      error.textContent = input.dataset.tooLarge;
      input.value = "";
      return;
    }
    if (url) URL.revokeObjectURL(url);
    url = URL.createObjectURL(file);
    img.src = url;
    img.hidden = false;
    if (empty) empty.hidden = true;
  });
}

// ---- Cook mode ----

// clock formats seconds as m:ss, or h:mm:ss from an hour (as ui.Clock).
function clock(seconds) {
  seconds = Math.max(0, Math.ceil(seconds));
  const h = Math.floor(seconds / 3600);
  const m = Math.floor(seconds / 60) % 60;
  const s = String(seconds % 60).padStart(2, "0");
  return h ? `${h}:${String(m).padStart(2, "0")}:${s}` : `${m}:${s}`;
}

// beep plays three short tones. The audio context is created on the tap
// that starts a timer, since browsers only allow sound after a gesture.
let audio = null;
function unlockAudio() {
  if (audio || !window.AudioContext) return;
  try {
    audio = new AudioContext();
  } catch {
    audio = null;
  }
}
function beep() {
  if (!audio) return;
  audio.resume().catch(() => {});
  for (let i = 0; i < 3; i++) {
    const t = audio.currentTime + i * 0.4;
    const osc = audio.createOscillator();
    const gain = audio.createGain();
    osc.frequency.value = 880;
    gain.gain.setValueAtTime(0.25, t);
    gain.gain.exponentialRampToValueAtTime(0.001, t + 0.3);
    osc.connect(gain).connect(audio.destination);
    osc.start(t);
    osc.stop(t + 0.3);
  }
}

// Timers of a recipe's cook mode by step: {end} running, {left} paused,
// {done}. They keep their end times in the session, so a reload or a detour
// to another recipe keeps them.
const COOK_TIMERS = "mise.cook.";
const unsaved = {}; // by recipe, where the session keeps nothing

function loadTimers(recipe) {
  try {
    return unsaved[recipe] || JSON.parse(sessionStorage.getItem(COOK_TIMERS + recipe) || "{}") || {};
  } catch {
    return {};
  }
}

function saveTimers(recipe, timers) {
  try {
    sessionStorage.setItem(COOK_TIMERS + recipe, JSON.stringify(timers));
  } catch {
    // Timers still run; they just don't survive a reload.
    unsaved[recipe] = timers;
  }
}

// ringTimers marks the running timers that are over as done, sounds the
// alarm for them and returns their steps.
function ringTimers(recipe, timers) {
  const over = Object.keys(timers).filter((i) => timers[i].end && timers[i].end <= Date.now());
  if (over.length === 0) return over;
  const first = firstToRing(over.map((i) => [recipe, i, timers[i].end].join(":")));
  for (const i of over) timers[i] = { done: true };
  saveTimers(recipe, timers);
  // Vibration needs a tap on the page first (not so after a reload).
  if (navigator.vibrate && navigator.userActivation?.hasBeenActive !== false) navigator.vibrate([300, 150, 300, 150, 300]);
  if (first) beep();
  return over;
}

// firstToRing reports whether no other tab sounds the alarm for these timers:
// a duplicated tab has the same ones. A tab that may not play sound leaves
// it to the others.
const COOK_RANG = "mise.cookRang";
function firstToRing(timers) {
  if (audio?.state !== "running") return true;
  try {
    const rang = JSON.parse(localStorage.getItem(COOK_RANG) || "[]");
    const fresh = timers.filter((t) => !rang.includes(t));
    if (fresh.length > 0) localStorage.setItem(COOK_RANG, JSON.stringify([...rang, ...fresh].slice(-20)));
    return fresh.length > 0;
  } catch {
    return true;
  }
}

// COOKS keeps whose cook mode was opened, by recipe, and its name, so that
// other pages can ring for its timers.
const COOKS = "mise.cooks";

function cooks() {
  try {
    const all = JSON.parse(sessionStorage.getItem(COOKS) || "{}") || {};
    const viewer = document.documentElement.dataset.viewer || "";
    return Object.fromEntries(Object.entries(all).filter(([, c]) => c.viewer === viewer));
  } catch {
    return {};
  }
}

function saveCooks(all) {
  try {
    sessionStorage.setItem(COOKS, JSON.stringify(all));
  } catch {
    // Timers only ring in cook mode then.
  }
}

// forgetTimers drops a recipe's timers.
function forgetTimers(recipe) {
  const { [recipe]: _, ...others } = cooks();
  saveCooks(others);
  delete unsaved[recipe];
  try {
    sessionStorage.removeItem(COOK_TIMERS + recipe);
  } catch {
    // Nothing was kept.
  }
}

// A step in cook mode can link to another recipe. COOK_BACK keeps, by the
// recipe that was opened, where cook mode was left, for a link back to it:
// for a few hours, and only for the member who was cooking. A recipe opened
// from there on leads back to the same place, or to the cook mode it was
// opened from, which in turn leads back to the first.
const COOK_BACK = "mise.cookBack";
const COOK_BACK_FOR = 6 * 60 * 60 * 1000;

function cookBacks() {
  let backs;
  try {
    backs = JSON.parse(sessionStorage.getItem(COOK_BACK) || "{}") || {};
  } catch {
    return {};
  }
  const viewer = document.documentElement.dataset.viewer || "";
  return Object.fromEntries(Object.entries(backs).filter(([, b]) => b.viewer === viewer && Date.now() - b.at < COOK_BACK_FOR));
}

function saveCookBacks(backs) {
  try {
    if (Object.keys(backs).length > 0) sessionStorage.setItem(COOK_BACK, JSON.stringify(backs));
    else sessionStorage.removeItem(COOK_BACK);
  } catch {
    // The browser's Back still leads there.
  }
}

// endCooking drops the links back to a recipe's cook mode.
function endCooking(recipe) {
  saveCookBacks(Object.fromEntries(Object.entries(cookBacks()).filter(([, b]) => b.cook !== recipe)));
}

// clearCooking forgets all cooking, for the next one to sign in on this tab.
function clearCooking() {
  try {
    for (const key of Object.keys(sessionStorage)) if ([COOK_BACK, COOKS].includes(key) || key.startsWith(COOK_TIMERS)) sessionStorage.removeItem(key);
    localStorage.removeItem(COOK_RANG);
  } catch {
    // Nothing was kept.
  }
}

document.addEventListener("submit", (e) => {
  if (new URL(e.target.action, location.href).pathname === "/signout") clearCooking();
});

// inThisTab reports whether a click on a link leaves the page, rather than
// opening another tab.
function inThisTab(e) {
  return !e.metaKey && !e.ctrlKey && !e.shiftKey;
}

// A recipe opened from a step on a page with a way back takes it along. In
// cook mode, setupCook notes that page itself.
document.addEventListener("click", (e) => {
  const link = e.target.closest("[data-recipe-link]");
  if (!link || !inThisTab(e) || document.querySelector("[data-cook]")) return;
  const backs = cookBacks();
  const back = backs[document.querySelector("[data-cook-back]")?.dataset.cookBack];
  if (back) saveCookBacks({ ...backs, [link.dataset.recipeLink]: { ...back, at: Date.now() } });
});

// shownTimer picks the timer the way back shows: one that is over, first of
// the recipe it leads to and else of those further back, or the next to ring.
// rang are the recipes a timer rang for on this page.
function shownTimer(back, all, rang) {
  const way = [];
  const backs = cookBacks();
  for (let b = back; b && !way.includes(b.cook); b = backs[b.cook]) way.push(b.cook);
  const over = [...way, ...rang].find((id) => Object.values(loadTimers(id)).some((t) => t.done));
  if (over) return { id: over };
  const ends = Object.keys(all).flatMap((id) => Object.values(loadTimers(id)).flatMap((t) => (t.end ? [{ id, end: t.end }] : [])));
  return ends.sort((a, b) => a.end - b.end)[0];
}

function setupCookBack() {
  // A signed-out page: the session may have ended without a sign-out here.
  if (!document.documentElement.dataset.viewer) clearCooking();
  // Drops what is too old or someone else's.
  saveCookBacks(cookBacks());
  const link = document.querySelector("[data-cook-back]");
  const back = link && cookBacks()[link.dataset.cookBack];
  if (!back) return;
  const { label, done, alert, cookBack: here } = link.dataset;
  link.href = back.href;
  link.hidden = false;

  const name = link.querySelector("[data-cook-back-name]");
  const time = link.querySelector("[data-cook-back-time]");
  const put = (el, text) => {
    if (el.textContent !== text) el.textContent = text;
  };
  // Every recipe's timers ring here, but for those cook mode runs itself.
  const others = () => {
    const all = { [back.cook]: { name: back.name }, ...cooks() };
    if (document.querySelector("[data-cook]")) delete all[here];
    return all;
  };
  const rang = [];
  const tick = () => {
    const all = others();
    // Read each time: the browser's Back can show this page as it was left.
    for (const [id, cook] of Object.entries(all)) {
      for (const i of ringTimers(id, loadTimers(id))) {
        rang.push(id);
        put(document.querySelector("[data-cook-back-announce]"), alert.replace("{n}", String(Number(i) + 1)).replace("{name}", () => cook.name));
      }
    }
    const timer = shownTimer(back, all, rang);
    // Another recipe's timer goes by its name.
    const whose = timer && timer.id !== back.cook && all[timer.id] ? " · " + all[timer.id].name : "";
    put(name, label.replace("{name}", () => back.name) + whose);
    time.hidden = !timer;
    if (timer) put(time, timer.end ? clock((timer.end - Date.now()) / 1000) : done);
  };
  tick();
  const ticking = setInterval(tick, 250);
  document.addEventListener("visibilitychange", tick);
  if (Object.keys(others()).some((id) => Object.values(loadTimers(id)).some((t) => t.end))) {
    // The tap that started the timer was on another page. Some browsers want
    // one here too before they allow sound.
    unlockAudio();
    for (const type of ["pointerdown", "keydown"]) document.addEventListener(type, () => audio?.resume().catch(() => {}), { once: true });
  }

  // The recipe may have been deleted meanwhile.
  fetch(back.href, { method: "HEAD" })
    .then((res) => {
      if (res.status !== 404) return;
      clearInterval(ticking);
      document.removeEventListener("visibilitychange", tick);
      link.hidden = true;
      // The way back from there is the way back from here now.
      const before = cookBacks()[back.cook];
      endCooking(back.cook);
      forgetTimers(back.cook);
      if (before && before.cook !== here) {
        saveCookBacks({ ...cookBacks(), [here]: before });
        setupCookBack();
      }
    })
    .catch(() => {}); // no connection
}

// Cook mode shows one step at a time, keeps the screen awake while the
// page is visible, and runs step timers.
function setupCook() {
  const root = document.querySelector("[data-cook]");
  if (!root) return;
  const label = (name, vars) => Object.entries(vars).reduce((s, [k, v]) => s.replace("{" + k + "}", v), root.dataset[name]);
  const recipe = root.dataset.cook;
  const steps = [...root.querySelectorAll("[data-cook-step]")];
  const announce = root.querySelector("[data-cook-announce]");

  // Steps. The server renders the requested one visible.
  let current = Math.max(0, steps.findIndex((s) => !s.classList.contains("cook__step--off")));
  if (document.documentElement.dataset.savedAt) {
    // A saved copy is always at the first step; the address has the step.
    const n = Number(new URL(location.href).searchParams.get("step"));
    if (n >= 1 && n <= steps.length) current = n - 1;
    steps.forEach((s, j) => s.classList.toggle("cook__step--off", j !== current));
  }
  const goTo = (i) => {
    if (i < 0 || i >= steps.length) return;
    current = i;
    steps.forEach((s, j) => s.classList.toggle("cook__step--off", j !== i));
    render();
    const url = new URL(location.href);
    url.searchParams.set("step", String(i + 1));
    history.replaceState(history.state, "", url); // the assistant keeps its step there
    steps[i].querySelector(".cook__count").focus();
  };

  saveCooks({
    ...cooks(),
    [recipe]: { name: root.querySelector(".cook__name").textContent, viewer: document.documentElement.dataset.viewer || "" },
  });

  // Back here, by whatever way, the links back to here have done their job.
  endCooking(recipe);
  const leaveBy = (link) => {
    const url = new URL(location.href);
    url.searchParams.set("step", String(current + 1));
    const back = {
      cook: recipe,
      href: url.pathname + url.search,
      name: root.querySelector(".cook__name").textContent,
      viewer: document.documentElement.dataset.viewer || "",
      at: Date.now(),
    };
    saveCookBacks({ ...cookBacks(), [link.dataset.recipeLink]: back });
  };

  // Wake lock: browsers drop it when the page is hidden; take it again
  // when it is visible.
  const badge = root.querySelector("[data-wake]");
  let lock = null;
  const wake = async () => {
    if (lock || !("wakeLock" in navigator) || document.visibilityState !== "visible") return;
    try {
      lock = await navigator.wakeLock.request("screen");
      badge.hidden = false;
      lock.addEventListener("release", () => {
        lock = null;
        badge.hidden = true;
      });
    } catch {
      // Not allowed here (e.g. plain HTTP); the badge stays hidden.
    }
  };

  let timers = loadTimers(recipe);
  const controls = [...root.querySelectorAll("[data-timer]")];
  const seconds = (box) => Number(box.dataset.seconds);
  const left = (i, box) => {
    const t = timers[i];
    if (!t) return seconds(box);
    if (t.done) return 0;
    if (t.end) return (t.end - Date.now()) / 1000;
    return t.left;
  };
  const render = () => {
    for (const box of controls) {
      const i = box.dataset.timer;
      const t = timers[i];
      const rest = left(i, box);
      let text;
      if (!t) text = label("cookStart", { t: clock(seconds(box)) });
      else if (t.done) text = label("cookDone", {});
      else if (t.end) text = label("cookPause", { t: clock(rest) });
      else text = label("cookResume", { t: clock(rest) });
      box.querySelector("[data-timer-label]").textContent = text;
      box.querySelector("[data-timer-reset]").hidden = !t || t.done;
      box.classList.toggle("cook-timer--running", !!(t && t.end));
      box.classList.toggle("cook-timer--done", !!(t && t.done));
      // Chips are for other steps' timers; the current step shows its own.
      const chip = root.querySelector(`[data-chip="${i}"]`);
      chip.hidden = !t || Number(i) === current;
      chip.classList.toggle("cook-chip--done", !!(t && t.done));
      chip.querySelector("[data-chip-time]").textContent = t && t.done ? root.dataset.cookChipDone : clock(rest);
    }
  };
  const tick = () => {
    // Read each time: the browser's Back can show this page as it was left,
    // after a timer rang elsewhere.
    timers = loadTimers(recipe);
    for (const i of ringTimers(recipe, timers)) announce.textContent = label("cookAlert", { n: String(Number(i) + 1) });
    render();
  };

  root.addEventListener("click", (e) => {
    const go = e.target.closest("[data-cook-go]");
    if (go) {
      e.preventDefault();
      goTo(Number(go.dataset.cookGo));
      return;
    }
    const link = e.target.closest("[data-recipe-link]");
    if (link) {
      // Opened in a new tab, cook mode is still here.
      if (inThisTab(e)) leaveBy(link);
      return;
    }
    const box = e.target.closest("[data-timer]");
    if (!box) return;
    const i = box.dataset.timer;
    const t = timers[i];
    if (e.target.closest("[data-timer-reset]")) {
      delete timers[i];
    } else if (e.target.closest("[data-timer-toggle]")) {
      unlockAudio();
      if (!t) timers[i] = { end: Date.now() + seconds(box) * 1000 };
      else if (t.done) delete timers[i];
      else if (t.end) timers[i] = { left: (t.end - Date.now()) / 1000 };
      else timers[i] = { end: Date.now() + t.left * 1000 };
    } else {
      return;
    }
    saveTimers(recipe, timers);
    render();
  });
  // Done leaves cook mode; its timers go with it.
  root.querySelector("[data-cook-finish]")?.addEventListener("submit", () => {
    endCooking(recipe);
    forgetTimers(recipe);
  });
  document.addEventListener("visibilitychange", () => {
    wake();
    tick();
  });

  window.addEventListener("pageshow", () => endCooking(recipe));

  controls.forEach((box) => (box.hidden = false));
  wake();
  tick();
  setInterval(tick, 250);
}

// ---- Installing ----

const INSTALL_HINT_KEY = "mise.installHint";

// Chromium fires beforeinstallprompt when the app is installable; keeping
// the event lets the hint's Install button open the browser's dialog.
let installPrompt = null;
window.addEventListener("beforeinstallprompt", (e) => {
  e.preventDefault();
  installPrompt = e;
});
window.addEventListener("appinstalled", () => {
  installPrompt = null;
});

function isStandalone() {
  return window.matchMedia("(display-mode: standalone)").matches || navigator.standalone === true;
}

function isIOS() {
  // iPadOS reports itself as a Mac; touch points tell them apart.
  return /iPhone|iPad|iPod/.test(navigator.userAgent) || (navigator.platform === "MacIntel" && navigator.maxTouchPoints > 1);
}

function hintShown() {
  try {
    return localStorage.getItem(INSTALL_HINT_KEY) !== null;
  } catch {
    // Without storage the hint could not keep its promise to ask once.
    return true;
  }
}

// installHint opens the add-to-home-screen hint the server sent after a
// cleared cart, once per device and only on a phone browser that can
// install the app; otherwise it removes it.
function installHint(dialog) {
  let platform = null;
  if (!isStandalone() && !hintShown()) {
    if (isIOS()) platform = "ios";
    else if (installPrompt && window.matchMedia("(pointer: coarse)").matches) platform = "prompt";
  }
  if (!platform) {
    dialog.remove();
    return;
  }
  try {
    localStorage.setItem(INSTALL_HINT_KEY, new Date().toISOString());
  } catch {
    // Checked above; nothing to do.
  }
  dialog.dataset.platform = platform;
  dialog.querySelector("[data-install-prompt]").addEventListener("click", async () => {
    const prompt = installPrompt;
    installPrompt = null;
    dialog.close();
    if (prompt) await prompt.prompt();
  });
  dialog.showModal();
}

function registerServiceWorker() {
  // With offline use turned off, installed service workers fetch their
  // replacement by themselves, which removes them.
  if (!("serviceWorker" in navigator) || !("offline" in document.documentElement.dataset)) return;
  navigator.serviceWorker.register("/sw.js").catch(() => {
    // Not installable here (e.g. plain HTTP on a LAN address); the app
    // works the same while it has a connection.
  });
}

// ---- Meal plan: selection ----

// The plan keeps its selection in Datastar signals ($_sel holds "m:<meal>"
// or "r:<recipe>" keys, never both kinds); these helpers work out what a
// click selects, what a drag carries and what the Delete key removes.
// Selectable items carry their key in data-sel. Without JavaScript none of
// this exists: every meal has its menu, every suggestion its add sheet.

// selAnchor is the item a Shift-click selects a range from.
let selAnchor = null;

function shown(el) {
  return el.getClientRects().length > 0;
}

// editing reports whether a key press belongs to a field, the assistant or
// an open dialog.
function editing(e) {
  if (e.target.closest?.("input, textarea, select, [contenteditable], #assistant")) return true;
  return document.querySelector("dialog[open]") !== null;
}

// dragImage shows a dragged selection as the grabbed item with a count.
// The copy loses its data attributes so Datastar leaves it alone.
function dragImage(e, el, count) {
  const ghost = el.cloneNode(true);
  for (const node of [ghost, ...ghost.querySelectorAll("*")]) {
    for (const a of [...node.attributes]) {
      if (a.name.startsWith("data-") || a.name === "id") node.removeAttribute(a.name);
    }
  }
  ghost.classList.add("drag-ghost");
  ghost.style.width = `${el.offsetWidth}px`;
  const badge = document.createElement("span");
  badge.className = "drag-ghost__count";
  badge.textContent = String(count);
  ghost.append(badge);
  document.body.append(ghost);
  e.dataTransfer.setDragImage(ghost, e.offsetX, e.offsetY);
  setTimeout(() => ghost.remove(), 0);
}

const plan = {
  // selecting reports whether a click selects rather than opens: with
  // Ctrl, Cmd or Shift, or any tap on a meal in select mode.
  selecting(e, el, mode) {
    if (mode) return el.dataset.sel.startsWith("m:");
    return e.metaKey || e.ctrlKey || e.shiftKey;
  },

  // select returns the selection after a click on el: Shift adds the range
  // from the last clicked item, in the order the page shows them; otherwise
  // the item is toggled. Selecting another kind starts over.
  select(e, el, sel) {
    const key = el.dataset.sel;
    const kind = key[0];
    const next = sel.filter((k) => k[0] === kind);
    if (e.shiftKey && selAnchor && selAnchor[0] === kind) {
      const keys = [...new Set([...document.querySelectorAll(`[data-sel^="${kind}:"]`)].filter(shown).map((n) => n.dataset.sel))];
      const a = keys.indexOf(selAnchor);
      const b = keys.indexOf(key);
      if (a >= 0 && b >= 0) {
        for (const k of keys.slice(Math.min(a, b), Math.max(a, b) + 1)) {
          if (!next.includes(k)) next.push(k);
        }
        return next;
      }
    }
    selAnchor = key;
    return next.includes(key) ? next.filter((k) => k !== key) : [...next, key];
  },

  // outside reports whether a click landed away from anything that acts
  // on the selection.
  outside(e) {
    return !e.target.closest("[data-sel], .plan-selbar, dialog, #toast, #sheet, #assistant, .nav [href='/assistant']");
  },

  // prune drops keys whose items are no longer on the page.
  prune(sel) {
    if (sel.length === 0) return sel;
    const present = new Set([...document.querySelectorAll("[data-sel]")].map((n) => n.dataset.sel));
    const next = sel.filter((k) => present.has(k));
    return next.length === sel.length ? sel : next;
  },

  // meals returns the IDs of the selected meals.
  meals(sel) {
    return sel.filter((k) => k.startsWith("m:")).map((k) => k.slice(2));
  },

  // ids returns the IDs a drag carries.
  ids(drag) {
    return drag ? drag.slice(2).split(",") : [];
  },

  dragging(drag, key) {
    return drag !== "" && drag[0] === key[0] && drag.slice(2).split(",").includes(key.slice(2));
  },

  // dragStart returns what a drag from el carries: the selection of its
  // kind when el is in it, else el alone.
  dragStart(e, el, sel) {
    const key = el.dataset.sel;
    const kind = key[0];
    const group = sel.includes(key) ? sel.filter((k) => k[0] === kind) : [key];
    const drag = `${kind}:${group.map((k) => k.slice(2)).join(",")}`;
    e.dataTransfer.effectAllowed = "move";
    e.dataTransfer.setData("text/plain", drag);
    if (group.length > 1) dragImage(e, el, group.length);
    return drag;
  },

  // isDelete is Delete or Backspace (Mac keyboards label it delete) outside
  // fields and dialogs.
  isDelete(e) {
    return (e.key === "Delete" || e.key === "Backspace") && !e.altKey && !e.ctrlKey && !editing(e);
  },

  // deleteIDs are the meals the Delete key removes: the selected ones, or
  // the focused meal when none is selected.
  deleteIDs(e, sel) {
    const ids = plan.meals(plan.prune(sel));
    if (ids.length > 0) return ids;
    const card = e.target.closest?.('[data-sel^="m:"]');
    return card ? [card.dataset.sel.slice(2)] : [];
  },

  isEscape(e) {
    return e.key === "Escape" && !editing(e);
  },
};

// ---- Meal plan: recipe picker ----

// pickNames names the picked recipes for the picker's bar. Names are kept
// once seen, so recipes a search hides still have theirs.
const pickedNames = new Map();

function pickNames(ids) {
  for (const box of document.querySelectorAll("[data-pick-name]")) pickedNames.set(box.value, box.dataset.pickName);
  const names = ids.map((id) => pickedNames.get(id)).filter(Boolean);
  try {
    return new Intl.ListFormat(document.documentElement.lang || undefined, { type: "conjunction" }).format(names);
  } catch {
    return names.join(", ");
  }
}

window.mise = { ...window.mise, installHint, plan, pickNames };

// ---- Delegated handlers ----

// Modal dialogs close on a click outside them. A click on the backdrop targets
// the <dialog> itself, so compare the point with its box; padding clicks land
// inside the box and stay open. The press must start on the backdrop too, so
// dragging a text selection out of a field does not dismiss the dialog.
let backdropPress = null;

function onBackdrop(e) {
  const d = e.target;
  if (!(d instanceof HTMLDialogElement) || !d.open) return null;
  const r = d.getBoundingClientRect();
  const inside = e.clientX >= r.left && e.clientX <= r.right && e.clientY >= r.top && e.clientY <= r.bottom;
  return inside ? null : d;
}

document.addEventListener("pointerdown", (e) => {
  backdropPress = onBackdrop(e);
});

document.addEventListener("click", (e) => {
  const d = onBackdrop(e);
  const pressed = backdropPress;
  backdropPress = null;
  // Keyboard-activated clicks have no coordinates (0, 0); ignore those.
  if (d && d === pressed && (e.clientX || e.clientY)) d.close();
});

document.addEventListener("click", async (e) => {
  const recent = e.target.closest("[data-recent-term]");
  if (recent) {
    const input = document.getElementById("search-input");
    input.value = recent.dataset.recentTerm;
    input.dispatchEvent(new Event("input", { bubbles: true }));
    input.focus();
    return;
  }
  const hit = e.target.closest("#search-results a");
  if (hit) {
    const input = document.getElementById("search-input");
    if (input) saveRecent(input.value);
    return;
  }
  const copy = e.target.closest("[data-copy]");
  if (copy) {
    const field = document.getElementById(copy.dataset.copy);
    const label = copy.querySelector("[aria-live]") || copy;
    try {
      await navigator.clipboard.writeText(field.value);
      label.textContent = copy.dataset.copied;
    } catch {
      // No clipboard access: select the link so it can be copied by hand.
      field.focus();
      field.select();
    }
  }
});

document.addEventListener("submit", (e) => {
  if (e.target.id === "search-form") saveRecent(e.target.elements.q.value);
});

document.addEventListener("input", (e) => {
  if (e.target.id === "search-input") renderRecent();
});

// Ctrl+Z or Cmd+Z presses the Undo of the toast on screen, outside fields.
document.addEventListener("keydown", (e) => {
  if (e.key.toLowerCase() !== "z" || !(e.metaKey || e.ctrlKey) || e.shiftKey || e.altKey) return;
  if (e.target.closest?.("input, textarea, select, [contenteditable]")) return;
  const undo = document.querySelector("#toast .toast__undo");
  if (!undo || getComputedStyle(undo.closest(".toast")).visibility === "hidden") return;
  e.preventDefault();
  undo.click();
});

// Panels marked data-open-wide (the import's activity) start collapsed
// on phones and open on wider screens.
function openWide() {
  if (!window.matchMedia("(min-width: 900px)").matches) return;
  for (const d of document.querySelectorAll("details[data-open-wide]")) d.open = true;
}

function init() {
  registerServiceWorker();
  openWide();
  renderRecent();
  setupRows();
  setupSteps();
  setupPhoto();
  setupCook();
  setupCookBack();
}

if (document.readyState === "loading") {
  document.addEventListener("DOMContentLoaded", init);
} else {
  init();
}
