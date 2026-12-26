// The chat assistant: the panel and the Chat page, references with @, and
// sending. Without this script the buttons are links to that page, where the
// same form posts the plain way.
//
// The conversation itself comes from the server, over a live stream that is
// open while the panel is (or while an answer comes in). What this script
// keeps for the next page (open or not, which chat, and each chat's draft
// with its references) stays in this tab's sessionStorage, for this viewer
// only.

const root = document.documentElement;
const viewer = root.dataset.viewer ?? "";
const KEY = "mise.assistant";

function load() {
  try {
    const v = JSON.parse(sessionStorage.getItem(KEY) || "null");
    if (v && v.viewer === viewer) {
      if (v.chats) return v;
      // From before there were several chats.
      const { draft = "", refs = [], removed = [], dropped = [], pending = null, open = false } = v;
      return { open, chats: { "": { draft, refs, removed, dropped, pending } } };
    }
    sessionStorage.removeItem(KEY); // someone else's
  } catch {
    // No storage: the panel starts closed and empty on every page.
  }
  return {};
}

// chat is the id of the panel's chat, empty for the member's latest, which
// the server knows. next is the id of the chat that is not started yet: it
// becomes one with its first message. chats holds what belongs to each chat.
const defaults = () => ({ viewer, open: false, busy: false, news: false, chat: "", next: "", chats: {} });
const state = { ...defaults(), ...load() };

// Of one chat, refs are the picked @names in the draft, as {value, at}: at
// is where the name's @ is. removed are the keys of what pages are about
// that the member took off, for as long as the conversation lasts, dropped
// those of other references taken off this message. pending is the last
// message sent without an answer yet, as {id, text, refs}.
// photos are the ids of the photos uploaded for the draft.
const blank = () => ({ draft: "", refs: [], removed: [], dropped: [], photos: [], pending: null });
const isBlank = (c) => !c.draft && !c.pending && c.removed.length === 0 && c.photos.length === 0;
for (const c of Object.values(state.chats)) c.photos ??= []; // from before there were any

function save() {
  try {
    const chats = Object.fromEntries(Object.entries(state.chats).filter(([, c]) => !isBlank(c)));
    sessionStorage.setItem(KEY, JSON.stringify({ ...state, chats }));
  } catch {
    // Not kept.
  }
}

// As in internal/assistant/attachments.go.
const maxPhotos = 4;
const photoEdge = 1568;

const chatHref = (id) => `/assistant/chats/${id}`;

// A deleted chat takes its draft along.
document.addEventListener("submit", (e) => {
  const id = e.target.dataset?.chatDelete;
  if (!id) return;
  delete state.chats[id];
  if (state.chat === id) state.chat = "";
  save();
});

// newID is a random UUID. crypto.randomUUID needs HTTPS.
function newID() {
  const b = crypto.getRandomValues(new Uint8Array(16));
  b[6] = (b[6] & 0x0f) | 0x40;
  b[8] = (b[8] & 0x3f) | 0x80;
  const hex = [...b].map((x) => x.toString(16).padStart(2, "0")).join("");
  return hex.replace(/^(.{8})(.{4})(.{4})(.{4})(.{12})$/, "$1-$2-$3-$4-$5");
}

// A reference is {value, kind, label}; value is what the form sends:
// "kind:id:label".
function parseRef(value) {
  const [kind, id, ...label] = value.split(":");
  return { value, key: `${kind}:${id}`, kind, label: label.join(":") };
}

// stands reports whether a picked name is still where it was put.
function stands(m, text) {
  const { label } = parseRef(m.value);
  return text.startsWith(`@${label}`, m.at) && !/^[\p{L}\p{N}]/u.test(text.slice(m.at + 1 + label.length));
}

// carried moves the picked names along with a change of the text that ended
// at caret, and leaves out those it broke.
function carried(marks, old, text, caret) {
  const rest = text.slice(caret);
  const tail = old.endsWith(rest) ? rest.length : 0;
  const max = Math.min(old.length, text.length) - tail;
  let head = 0;
  while (head < max && old[head] === text[head]) head++;
  return marks
    .filter((m) => m.at < head || m.at >= old.length - tail)
    .map((m) => (m.at < head ? m : { ...m, at: m.at + text.length - old.length }))
    .filter((m) => stands(m, text));
}

// freshChat is the id for a new chat: that of one begun but not sent in this
// tab, else a new one. A copied tab has this tab's state, so an unused id
// may already be a chat over there.
function freshChat() {
  const begun = state.chats[state.next];
  if (!state.next || !begun || isBlank(begun)) state.next = newID();
  return state.next;
}

function setup(box) {
  const $ = (sel) => box.querySelector(sel);
  const dock = box.dataset.assistant === "dock";
  // The page's button, and Chat in the bottom bar on phones.
  const openers = dock ? [...document.querySelectorAll("[data-assistant-state]")].map((s) => s.closest("a")) : [];
  const panel = $("#assistant-panel");
  const scroller = $("[data-assistant-scroll]") ?? document.scrollingElement;
  const form = $("#assistant-form");
  const field = $("#assistant-text");
  const id = form.elements.id;
  const chips = $("[data-assistant-refs]");
  const list = $("#assistant-options");
  const listBox = $("#assistant-suggest");
  const status = $("[data-assistant-status]");
  const send = $("[data-assistant-send]");
  const log = () => $("#assistant-log");
  const word = (key, vars = {}) => Object.entries(vars).reduce((s, [k, v]) => s.replace(`{${k}}`, () => v), box.dataset[`${key}Text`]);
  const touch = matchMedia("(pointer: coarse)");
  const phone = matchMedia("(max-width: 767px)");

  // On phones the list's page keeps the new chat beside it hidden.
  const isOpen = () => (dock ? shown : box.offsetParent !== null);
  // shown is whether the panel shows here; state.open is what the member
  // last chose, for the next page.
  let shown = false;
  const say = (text) => (status.textContent = text);

  // ---- The chat ----

  let chat = dock ? state.chat : box.dataset.chat;
  if (!dock && "new" in box.dataset) chat = freshChat();
  // mine is what this tab keeps of it.
  let mine = (state.chats[chat] ??= blank());
  let titled = !dock && chat === state.next; // its title is still to come
  let over = false; // deleted, on its own page
  let uploads = []; // photos on their way, see Photos

  const isNew = () => chat !== "" && chat === state.next;

  // named puts the chat's id where the forms and links need it.
  function named() {
    form.elements.chat.value = chat;
    form.elements.new.value = isNew() ? "1" : "";
    $("#assistant-stop").elements.chat.value = chat;
    const full = $("[data-assistant-full]");
    if (!full) return;
    const about = current && !mine.removed.includes(current.key) ? `?ref=${encodeURIComponent(current.key)}` : "";
    full.href = (chat === "" ? "/assistant/current" : isNew() ? "/assistant/new" : chatHref(chat)) + about;
  }

  // use makes id the chat shown here. What was typed before the server said
  // which chat it is goes along.
  function use(id) {
    const typed = chat === "" && id !== "" && !isBlank(mine) ? mine : null;
    if (typed) delete state.chats[""];
    chat = id;
    mine = typed ?? state.chats[id] ?? blank();
    state.chats[id] = mine;
    if (dock) state.chat = id;
    save();
    if (field.value !== mine.draft && !typed) field.value = mine.draft;
    named();
    size();
    drawChips();
    drawPhotos();
  }

  // turnTo shows another chat in the panel.
  function turnTo(id) {
    closeList();
    unlock();
    running = null;
    state.busy = false;
    badge();
    for (const part of ["#assistant-more", "#assistant-older", "#assistant-elsewhere", "#assistant-note"]) $(part).replaceChildren();
    const el = log();
    el.replaceChildren();
    el.removeAttribute("data-running");
    el.removeAttribute("data-gone");
    // A new chat is known to be empty.
    el.toggleAttribute("data-loading", id === "" || id !== state.next);
    stick = true;
    use(id);
    restart();
  }

  // started runs once the server has the first message of a new chat.
  function started() {
    if (isNew()) state.next = "";
    state.chat = chat;
    save();
    named();
    if (dock || location.pathname === chatHref(chat)) return;
    history.replaceState(history.state, "", chatHref(chat));
    delete box.dataset.home;
    document.querySelector(".chats--home")?.classList.remove("chats--home");
  }

  // gone runs when the chat was deleted, in another tab maybe. The panel
  // goes on with a new one, says so and takes along what was typed: in an
  // older chat it would be sent to the wrong place.
  function gone() {
    const left = mine;
    delete state.chats[chat];
    if (state.chat === chat) state.chat = "";
    if (dock) {
      const next = freshChat();
      if (left.draft || left.photos.length > 0) {
        const other = state.chats[next] ?? blank();
        const gap = left.draft && other.draft ? "\n\n" : "";
        const moved = (m) => ({ ...m, at: m.at + left.draft.length + gap.length });
        state.chats[next] = { ...left, pending: null, draft: left.draft + gap + other.draft, refs: [...left.refs, ...other.refs.map(moved)],
          photos: [...left.photos, ...other.photos].slice(0, maxPhotos) };
      }
      turnTo(next);
      note().textContent = word("gone");
      return;
    }
    over = true;
    save();
    follow();
  }

  // ---- The stream ----

  let stream = null;
  let retries = 0;
  let retryTimer = 0;
  let signedOut = false;

  // follow keeps the stream open while there is something to follow.
  function follow() {
    const want = (!dock || isOpen() || state.busy) && !signedOut && !over;
    if (want && !stream) {
      stream = $("[data-assistant-stream]").content.firstElementChild.cloneNode(true);
      const q = new URLSearchParams();
      if (chat) q.set("chat", chat);
      if (isNew()) q.set("new", "1");
      const first = log().querySelector("[data-turn]");
      if (first) q.set("from", first.id.slice("turn-".length));
      if (!dock) {
        q.set("view", "page");
        q.set("chats", box.dataset.chats);
      }
      stream.dataset.url += `&${q}`;
      box.append(stream);
    } else if (!want && stream) {
      stream.remove();
      stream = null;
    }
  }

  function restart() {
    stream?.remove();
    stream = null;
    clearTimeout(retryTimer);
    retries = 0;
    follow();
  }

  // The server ends streams when it restarts and when a session has too
  // many. Datastar only opens those that broke again.
  function ended() {
    stream?.remove();
    stream = null;
    clearTimeout(retryTimer);
    if (document.hidden || retries >= 6) return;
    retryTimer = setTimeout(follow, 1000 * 2 ** retries++);
  }

  document.addEventListener("visibilitychange", () => {
    if (!document.hidden && !stream) {
      retries = 0;
      signedOut = false; // signed in elsewhere, perhaps
      follow();
    }
  });

  // ---- The log ----

  let stick = true; // at the end, so new text scrolls into view
  let running = null;

  const atEnd = () => scroller.scrollHeight - scroller.scrollTop - scroller.clientHeight < 60;
  const toEnd = () => (scroller.scrollTop = scroller.scrollHeight);
  (dock ? scroller : window).addEventListener("scroll", () => (stick = atEnd()), { passive: true });

  // changed runs after every patch of the log.
  function changed() {
    if (log().hasAttribute("data-loading")) return;
    const theirs = log().dataset.chat ?? "";
    if (chat === "") {
      // The server picked the latest, or there is none yet. A message on
      // its way starts one.
      if (theirs) {
        use(theirs);
      } else if (!sending) {
        use(freshChat());
        restart();
      }
    } else if (theirs !== chat) {
      return; // sent before this chat was shown
    }
    if (log().hasAttribute("data-gone")) {
      gone();
      return;
    }
    if (theirs && isNew() && log().querySelector("[data-turn]")) started();
    if (titled && !isNew() && log().querySelector("[data-turn]")) {
      titled = false;
      document.title = `${document.getElementById("page-title").textContent} · mise`;
    }
    arrived();
    settle();
    const now = log().dataset.running ?? null;
    if (now !== running) {
      const before = running;
      running = now;
      if (now) {
        say(word("working"));
      } else if (before) {
        // The answer is read out once, when it is complete.
        const turn = document.getElementById(`turn-${before}`);
        const parts = [...(turn?.querySelectorAll("[data-turn-reply], .turn__stopped, [data-turn-failure] p, .turn-actions__title") ?? [])];
        say(parts.map((p) => p.textContent.trim()).join(" "));
        if (!isOpen() && turn) news();
      }
    } else if (state.busy && !now && !isOpen()) {
      news(); // it finished between two pages
    }
    // The page may show another chat than the panel does.
    if (state.chat === chat && state.busy !== Boolean(now)) {
      state.busy = Boolean(now);
      save();
    }
    badge();
    if (stick && isOpen()) toEnd();
    follow();
  }

  // settle keeps what is on screen in place when older messages come in
  // above it.
  let kept = null;
  box.addEventListener(
    "click",
    (e) => {
      if (!e.target.closest("[data-assistant-older]")) return;
      const turn = box.querySelector("[data-turn]");
      if (turn) kept = { turn, top: turn.getBoundingClientRect().top };
    },
    true,
  );

  function settle() {
    if (!kept || box.querySelector("[data-turn]") === kept.turn) return;
    stick = false;
    scroller.scrollTop += kept.turn.getBoundingClientRect().top - kept.top;
    if (document.activeElement === document.body) {
      kept.turn.tabIndex = -1;
      kept.turn.focus({ preventScroll: true });
    }
    kept = null;
  }

  // news marks the buttons when an answer came in while the panel is closed.
  function news() {
    state.news = true;
    save();
    badge();
  }

  // badge shows on the buttons what goes on behind the closed panel.
  function badge() {
    const now = state.busy ? "busy" : state.news ? "news" : "";
    for (const el of openers) {
      const mark = el.querySelector("[data-assistant-state]");
      mark.dataset.assistantState = now;
      mark.firstElementChild.textContent = now && word(now === "busy" ? "working" : "new");
    }
  }

  new MutationObserver(changed).observe(dock ? scroller : box, {
    childList: true,
    subtree: true,
    characterData: true,
    attributes: true,
    attributeFilter: ["data-running", "data-loading"],
  });

  // ---- References ----

  const current = box.dataset.current ? parseRef(box.dataset.current) : null;

  // refs are the message's references: what the page is about, unless it
  // was removed here, and those picked with @.
  const refs = () => {
    const all = mine.refs.map((m) => parseRef(m.value));
    if (current && !mine.removed.includes(current.key)) all.unshift(current);
    return all.filter((r, i) => all.findIndex((o) => o.key === r.key) === i);
  };

  const icon = (kind) => ($(`[data-ref-icon="${kind}"]`) ?? $('[data-ref-icon="recipe"]')).content.cloneNode(true);

  function drawChips() {
    chips.replaceChildren(
      ...refs().map((ref) => {
        const li = $("[data-assistant-chip]").content.firstElementChild.cloneNode(true);
        li.querySelector("input").value = ref.value;
        li.querySelector(".ref-chip__icon").append(icon(ref.kind));
        li.querySelector(".ref-chip__name").textContent = `@${ref.label}`;
        const remove = li.querySelector("button");
        remove.setAttribute("aria-label", word("remove", { name: ref.label }));
        remove.addEventListener("click", () => {
          drop(ref);
          field.focus();
        });
        return li;
      }),
      // The server leaves these out even where the text still names them.
      ...[...mine.removed, ...mine.dropped].map((key) => {
        const li = document.createElement("li");
        li.hidden = true;
        const input = document.createElement("input");
        Object.assign(input, { type: "hidden", name: "removed", value: `${key}:` });
        li.append(input);
        return li;
      }),
    );
  }

  // edit replaces part of the text, and moves the picked names along. mark
  // is a name picked with it.
  function edit(from, to, text, how, mark) {
    const by = text.length - (to - from);
    const marks = mine.refs.filter((m) => m.at < from || m.at >= to).map((m) => (m.at < from ? m : { ...m, at: m.at + by }));
    if (mark) marks.push(mark);
    field.setRangeText(text, from, to, how);
    mine.refs = marks.filter((m) => stands(m, field.value)).sort((a, b) => a.at - b.at);
    mine.draft = field.value;
    save();
    size();
    drawChips();
  }

  // drop removes a reference. Its name stays in the text as a plain word.
  function drop(ref) {
    if (ref.key === current?.key) mine.removed.push(ref.key);
    else mine.dropped.push(ref.key);
    const named = mine.refs.filter((m) => parseRef(m.value).key === ref.key);
    for (const m of named.reverse()) edit(m.at, m.at + 1, "", "preserve");
    save();
    drawChips();
  }

  function pick(ref) {
    mine.removed = mine.removed.filter((k) => k !== ref.key);
    mine.dropped = mine.dropped.filter((k) => k !== ref.key);
    const from = token.start;
    const to = field.selectionStart;
    const space = /^\s/.test(field.value.slice(to));
    closeList();
    edit(from, to, `@${ref.label}${space ? "" : " "}`, "end", { value: ref.value, at: from });
    field.focus();
    // Past the space, where the next word goes.
    if (space) field.setSelectionRange(field.selectionEnd + 1, field.selectionEnd + 1);
  }

  // ---- Suggestions ----

  let token = null; // the @ being typed: {start, query}
  let options = [];
  let active = -1;
  let asked = 0;
  let askTimer = 0;
  // fresh is set when options are the answer to what is typed now. Until
  // then the old ones that still fit show, and Enter waits in entered.
  let fresh = false;
  let entered = "";
  let moved = false; // the member chose with the arrows

  // tokenAt finds the @ before the caret. Names have spaces, so a search
  // goes on past them; it ends when nothing matches.
  function tokenAt() {
    if (field.selectionStart !== field.selectionEnd) return null;
    const text = field.value.slice(0, field.selectionStart);
    const m = /(^|[\s([{"'„“])@([^\n@]{0,60})$/.exec(text);
    if (!m || /^\s/.test(m[2])) return null;
    const start = text.length - m[2].length - 1;
    if (mine.refs.some((r) => r.at === start)) return null; // picked already
    return { start, query: m[2] };
  }

  function suggest() {
    const next = tokenAt();
    if (!next || (dead && dead.start === next.start && next.query.startsWith(dead.query))) {
      closeList();
      if (!next) dead = null;
      return;
    }
    dead = null;
    if (token && next.start === token.start && next.query === token.query) return;
    token = next;
    fresh = false;
    entered = "";
    const query = next.query.toLowerCase();
    const at = options[active]?.key;
    options = options.filter((o) => o.label.toLowerCase().includes(query));
    if (options.length > 0) {
      active = Math.max(0, options.findIndex((o) => o.key === at));
      drawList();
    } else {
      hideList();
    }
    clearTimeout(askTimer);
    askTimer = setTimeout(ask, next.query === "" ? 0 : 120);
  }

  // dead is a search without results, or one closed with Escape: typing on
  // is just text.
  let dead = null;

  async function ask() {
    const turn = ++asked;
    const t = token;
    if (!t) return;
    let found = [];
    let failed = true;
    try {
      const res = await fetch(`/assistant/refs?q=${encodeURIComponent(t.query)}`, {
        headers: { Accept: "application/json", "Datastar-Request": "true" }, // so signed out is a status, not a page
        signal: AbortSignal.timeout?.(5000),
      });
      if (res.status === 401) signIn();
      if (res.ok) {
        found = await res.json();
        failed = false;
      }
    } catch {
      // No connection: no suggestions.
    }
    if (turn !== asked || token !== t) return;
    const key = entered;
    found = found.map((f) => ({ ...parseRef(f.value), detail: f.detail }));
    // What the page is about can be put back after it was removed.
    if (current && t.query === "" && !refs().some((r) => r.key === current.key)) {
      found = [found.find((f) => f.key === current.key) ?? current, ...found.filter((f) => f.key !== current.key)];
    }
    if (found.length === 0) {
      dead = t;
      closeList();
      say(word("none"));
      // Enter was not for a suggestion then.
      if (key === "Enter" && !failed) enter();
      return;
    }
    const at = options[active]?.key;
    options = found;
    fresh = true;
    active = moved ? Math.max(0, options.findIndex((o) => o.key === at)) : 0;
    if (key) {
      pick(options[active]);
      return;
    }
    drawList();
    say(word("found", { n: String(found.length) }));
  }

  function drawList() {
    list.replaceChildren(
      ...options.map((ref, i) => {
        const li = $("[data-assistant-option]").content.firstElementChild.cloneNode(true);
        li.id = `assistant-option-${i}`;
        li.querySelector(".assistant__option-icon").append(icon(ref.kind));
        li.querySelector(".suggest__name").textContent = ref.label;
        li.querySelector(".suggest__detail").textContent = ref.detail ?? "";
        return li;
      }),
    );
    listBox.hidden = false;
    highlight();
  }

  function highlight() {
    [...list.children].forEach((li, i) => {
      li.setAttribute("aria-selected", String(i === active));
      if (i === active) li.scrollIntoView({ block: "nearest" });
    });
    field.setAttribute("aria-activedescendant", `assistant-option-${active}`);
  }

  function closeList() {
    clearTimeout(askTimer);
    asked++;
    token = null;
    options = [];
    entered = "";
    moved = false;
    hideList();
  }

  function hideList() {
    listBox.hidden = true;
    list.replaceChildren();
    field.removeAttribute("aria-activedescendant");
  }

  // The field keeps the focus, and with it the caret.
  listBox.addEventListener("pointerdown", (e) => {
    if (e.pointerType === "mouse") e.preventDefault();
  });
  listBox.addEventListener("mousedown", (e) => e.preventDefault());
  listBox.addEventListener("click", (e) => {
    const i = [...list.children].indexOf(e.target.closest("[role=option]"));
    if (i >= 0) pick(options[i]);
  });

  // ---- The field ----

  function size() {
    field.style.height = "auto";
    if (field.value) field.style.height = `${field.scrollHeight}px`;
    send.disabled = uploads.some((u) => u.to === mine) || (field.value.trim() === "" && mine.photos.length === 0);
  }

  // typed runs after every change of the text by the member.
  function typed() {
    size();
    if (mine.draft === field.value) return;
    const before = mine.refs.length;
    mine.refs = carried(mine.refs, mine.draft, field.value, field.selectionEnd);
    mine.draft = field.value;
    save();
    if (mine.refs.length !== before) drawChips();
  }

  field.addEventListener("input", (e) => {
    typed();
    // The space added after a picked name gives way to punctuation.
    const at = field.selectionStart;
    const ends = (m) => m.at + 1 + parseRef(m.value).label.length;
    if (e.inputType === "insertText" && /^[.,;:!?)]$/.test(e.data ?? "") && field.value[at - 2] === " " && mine.refs.some((m) => ends(m) === at - 2)) {
      edit(at - 2, at, e.data, "end");
    }
    suggest();
  });
  field.addEventListener("click", suggest);
  field.addEventListener("keyup", (e) => {
    if (["ArrowLeft", "ArrowRight", "Home", "End"].includes(e.key)) suggest();
  });
  field.addEventListener("blur", closeList);

  field.addEventListener("keydown", (e) => {
    if (e.isComposing || e.keyCode === 229) return;
    if (options.length > 0) {
      const step = { ArrowDown: 1, ArrowUp: -1 }[e.key];
      if (step) {
        e.preventDefault();
        moved = true;
        active = (active + step + options.length) % options.length;
        highlight();
        return;
      }
      if ((e.key === "Enter" || e.key === "Tab") && !e.shiftKey) {
        e.preventDefault();
        if (fresh) pick(options[active]);
        else entered = e.key;
        return;
      }
      if (e.key === "Escape") {
        e.preventDefault();
        e.stopPropagation();
        dead = token;
        closeList();
        return;
      }
    }
    if (e.key !== "Enter" || e.shiftKey) return;
    if (token && !fresh) {
      // Suggestions are on their way: what they are decides.
      e.preventDefault();
      entered = e.key;
      return;
    }
    if (touch.matches) return; // a new line
    e.preventDefault();
    form.requestSubmit();
  });

  // enter is what Enter does in plain text. On a phone's keyboard it is the
  // only way to a new line.
  function enter() {
    if (touch.matches) edit(field.selectionStart, field.selectionEnd, "\n", "end");
    else form.requestSubmit();
  }

  $("[data-assistant-at]").addEventListener("click", () => {
    const at = field.selectionStart;
    const before = field.value.slice(0, at);
    field.focus();
    if (!before.endsWith("@")) edit(at, field.selectionEnd, before === "" || /\s$/.test(before) ? "@" : " @", "end");
    dead = null;
    suggest();
  });

  $("[data-assistant-ideas]").addEventListener("click", (e) => {
    const idea = e.target.closest("[data-assistant-idea]");
    if (!idea) return;
    // After what is typed already, never over it.
    const end = field.value.length;
    edit(end, end, (field.value.trim() === "" || /\s$/.test(field.value) ? "" : " ") + idea.textContent, "end");
    field.focus();
    field.setSelectionRange(field.value.length, field.value.length);
  });

  // ---- Photos ----

  // Each is uploaded as it is picked, and the message names it by its id.
  // uploads are those on their way, as {to, stop}: to is what is kept of the
  // chat it was picked for.
  const thumbs = $("[data-assistant-photos]");
  const files = $("#assistant-files");
  form.removeAttribute("enctype");
  files.removeAttribute("name");
  $("[data-assistant-files]").hidden = true;

  function drawPhotos() {
    const chip = () => $("[data-assistant-photo]").content.firstElementChild.cloneNode(true);
    const here = uploads.filter((u) => u.to === mine);
    thumbs.replaceChildren(
      ...mine.photos.map((photo, i) => {
        const li = chip();
        const input = li.querySelector("input");
        input.disabled = false;
        input.value = photo;
        const img = li.querySelector("img");
        img.hidden = false;
        img.src = `/assistant/photos/${photo}/thumb`;
        dressRemove(li, i, () => {
          mine.photos = mine.photos.filter((p) => p !== photo);
          save();
          // Left there it would go within a day.
          fetch(`/assistant/photos/${photo}/delete`, { method: "POST", headers: { "Datastar-Request": "true" } }).catch(() => {});
        });
        return li;
      }),
      ...here.map((u, i) => {
        const li = chip();
        li.classList.add("photo-chip--busy");
        dressRemove(li, mine.photos.length + i, () => {
          uploads = uploads.filter((o) => o !== u);
          u.stop.abort();
        });
        return li;
      }),
    );
    size();
  }

  function dressRemove(li, i, remove) {
    const button = li.querySelector("button");
    button.setAttribute("aria-label", word("removePhoto", { n: String(i + 1) }));
    button.addEventListener("click", () => {
      if (sending) return;
      remove();
      drawPhotos();
      field.focus();
    });
  }

  // smaller scales a photo down before it is sent: less to upload, without
  // its metadata, and as JPEG where the browser can read what mise can't.
  // The server does all of that again, so what fails here goes as it is.
  async function smaller(file) {
    try {
      const img = await createImageBitmap(file, { imageOrientation: "from-image" });
      const scale = Math.min(1, photoEdge / Math.max(img.width, img.height));
      const canvas = document.createElement("canvas");
      canvas.width = Math.max(1, Math.round(img.width * scale));
      canvas.height = Math.max(1, Math.round(img.height * scale));
      const g = canvas.getContext("2d");
      g.fillStyle = "#fff"; // JPEG has no transparency
      g.fillRect(0, 0, canvas.width, canvas.height);
      g.drawImage(img, 0, 0, canvas.width, canvas.height);
      img.close();
      return (await new Promise((done) => canvas.toBlob(done, "image/jpeg", 0.9))) ?? file;
    } catch {
      return file;
    }
  }

  async function upload(file) {
    const to = mine;
    const u = { to, stop: new AbortController() };
    uploads.push(u);
    drawPhotos();
    const timer = setTimeout(() => u.stop.abort(), 60000);
    let problem = word("lost");
    let photo = "";
    try {
      const body = await smaller(file);
      const res = await fetch("/assistant/photos", {
        method: "POST",
        body,
        headers: { Accept: "application/json", "Content-Type": body.type || "application/octet-stream", "Datastar-Request": "true" },
        signal: u.stop.signal,
      });
      if (res.status === 401) {
        problem = "";
        signIn();
      } else {
        const answer = await res.json();
        photo = answer.id ?? "";
        problem = photo ? "" : (answer.error ?? problem);
      }
    } catch {
      // No connection, or taken off meanwhile.
    }
    clearTimeout(timer);
    if (!uploads.includes(u)) return; // taken off
    uploads = uploads.filter((o) => o !== u);
    if (photo) {
      to.photos.push(photo);
      save();
    }
    size();
    if (to !== mine) return;
    drawPhotos();
    if (problem) note().textContent = problem;
    else if (photo) say(word("uploaded"));
  }

  function attach(picked) {
    if (picked.length === 0 || sending) return;
    note().textContent = "";
    const room = maxPhotos - mine.photos.length - uploads.filter((u) => u.to === mine).length;
    if (picked.length > room) note().textContent = word("many");
    const taken = picked.slice(0, Math.max(0, room));
    if (taken.length > 0) say(word("upload"));
    taken.forEach(upload);
  }

  $("[data-assistant-attach]").addEventListener("click", () => files.click());
  files.addEventListener("change", () => {
    attach([...files.files]);
    files.value = ""; // so the same photo can be picked again
    field.focus();
  });
  field.addEventListener("paste", (e) => {
    // Copied text often comes with a picture of itself.
    if (e.clipboardData.getData("text/plain") !== "") return;
    const pasted = [...e.clipboardData.files].filter((f) => f.type.startsWith("image/"));
    if (pasted.length === 0) return;
    e.preventDefault();
    attach(pasted);
  });

  // ---- Sending ----

  const note = () => $("#assistant-note");
  let sending = false;
  let sendTimer = 0;

  // signIn says that the session is over. The draft waits in this tab.
  function signIn() {
    if (signedOut) return;
    signedOut = true;
    const text = $("[data-assistant-signin]").content.firstElementChild.cloneNode(true);
    text.querySelector("a").href = `/signin?next=${encodeURIComponent(location.pathname + location.search)}`;
    note().replaceChildren(text);
    follow();
  }

  // Runs before Datastar's handler on the form, which sends its fields.
  form.addEventListener(
    "submit",
    (e) => {
      if (sending || log().dataset.running || send.disabled) {
        e.preventDefault();
        e.stopImmediatePropagation();
        return;
      }
      closeList();
      // The same message keeps its id, so that one whose answer got lost is
      // not answered twice. A changed one is another message.
      const text = field.value;
      const about = [...form.querySelectorAll('[name="ref"], [name="removed"], [name="attached"]:enabled')].map((i) => `${i.name}=${i.value}`).join("\n");
      if (mine.pending?.text !== text || mine.pending.refs !== about) mine.pending = { id: newID(), text, refs: about, photos: [...mine.photos] };
      save();
      named();
      id.value = mine.pending.id;
      form.sending = new AbortController();
      clearTimeout(sendTimer);
      sendTimer = setTimeout(() => {
        lost = true;
        form.sending.abort();
      }, 30000);
      sending = true;
      signedOut = false;
      stick = true;
      field.readOnly = true;
      note().textContent = "";
      retries = 0;
      follow();
    },
    true,
  );

  function unlock() {
    clearTimeout(sendTimer);
    sending = false;
    field.readOnly = false;
    id.value = "";
  }

  // taken empties the form once the server has the message.
  function taken() {
    unlock();
    // Which chat, when this side did not know yet.
    const { chat: where } = note().dataset;
    if (where && chat === "") {
      delete state.chats[""];
      mine = blank();
      use(where);
    }
    if (chat) started();
    mine.pending = null;
    mine.refs = [];
    mine.dropped = [];
    mine.photos = [];
    mine.draft = field.value = "";
    note().textContent = "";
    save();
    size();
    drawChips();
    drawPhotos();
  }

  // arrived looks for the message in the conversation, which tells as well
  // as the answer that the server has it, and often sooner.
  function arrived() {
    const p = mine.pending;
    if (!p || !document.getElementById(`turn-${p.id}`)) return;
    const sent = p.photos ?? []; // none in what an older version kept
    const same = field.value === p.text && String(mine.photos) === String(sent);
    if (sending || same) {
      taken();
      form.sending?.abort();
    } else {
      // Changed since: what is in the form is another message. The photos
      // that arrived can't be sent again.
      mine.pending = null;
      mine.photos = mine.photos.filter((photo) => !sent.includes(photo));
      save();
      drawPhotos();
    }
  }

  // sent runs when the request is over: the message was taken (the note
  // carries its id), refused with a reason, or is lost.
  function sent() {
    if (!sending) return;
    if (note().dataset.sent === mine.pending?.id) {
      taken();
      return;
    }
    unlock();
    if (signedOut) return;
    if (lost) {
      note().textContent = word("failed");
    } else {
      mine.pending = null;
      save();
      if (!note().textContent.trim()) note().textContent = word("failed");
    }
  }

  let lost = false;
  document.addEventListener("datastar-fetch", (e) => {
    const { el, type, argsRaw } = e.detail;
    if (type === "error" && argsRaw?.status === "401" && box.contains(el)) signIn();
    if (el === stream) {
      if (type === "datastar-patch-elements") retries = 0;
      if (type === "finished" || type === "retries-failed") ended();
      return;
    }
    if (el === form) {
      if (type === "started") lost = false;
      if (type === "error") lost = true;
      if (type === "retrying" && sending) {
        lost = true;
        note().textContent = word("retry");
      }
      if (type === "datastar-patch-elements") lost = false;
      // The patch is applied by a listener of the same event.
      if (type === "finished") setTimeout(sent);
      return;
    }
    if (el instanceof HTMLFormElement && el.dataset.assistantDecide) {
      if (type === "started") el.setAttribute("aria-busy", "true");
      if (type === "finished") el.removeAttribute("aria-busy");
    }
    // The buttons of a decided card are gone; the outcome is what matters.
    if (type === "finished" && el instanceof HTMLFormElement && el.dataset.assistantDecide) {
      const card = document.getElementById(`actions-${el.dataset.assistantDecide}`);
      if (document.activeElement === document.body) card?.focus({ preventScroll: true });
    }
  });

  // ---- The panel ----

  // Cook mode starts without the panel, which would cover its buttons.
  const cooking = document.querySelector("[data-cook]") !== null;

  // On phones the panel covers the page and follows the visible part of
  // the window, so the keyboard doesn't cover the field.
  function fit() {
    const v = window.visualViewport;
    const cover = dock && shown && phone.matches;
    root.classList.toggle("assistant-covers", cover);
    // Cook mode still announces its timers.
    for (const el of document.querySelectorAll(".shell, .cook > :not([role=alert])")) el.inert = cover;
    if (cover) panel.setAttribute("aria-modal", "true");
    else panel.removeAttribute("aria-modal");
    if (cover && v) {
      panel.style.setProperty("--panel-top", `${v.offsetTop}px`);
      panel.style.setProperty("--panel-height", `${v.height}px`);
    }
    if (stick) toEnd();
  }

  // On wide screens Chat in the navigation is a plain link: the page has its
  // own button there.
  const opens = (el) => phone.matches || !el.closest(".nav");

  function dress() {
    for (const el of openers) {
      const attrs = { role: "button", "aria-haspopup": "dialog", "aria-controls": panel.id, "aria-expanded": String(shown) };
      for (const [k, v] of Object.entries(attrs)) {
        if (opens(el)) el.setAttribute(k, v);
        else el.removeAttribute(k);
      }
    }
  }

  // On phones the panel is a step in the history, so Back closes it and
  // stays on the page. It shows there exactly while that step is the current
  // one: also after a reload, since a phone may drop the page while its
  // camera is open, but on no other page.
  const inStep = () => Boolean(history.state?.assistantPanel);
  let step = inStep();

  function takeStep() {
    if (!phone.matches || step) return;
    history.pushState({ ...history.state, assistantPanel: true }, "");
    step = true;
  }

  function open() {
    show(true, "click");
    takeStep();
  }

  let leaving = false; // a second tap must not go back twice
  function close() {
    if (!step) {
      show(false, "click");
    } else if (!leaving) {
      leaving = true;
      history.back(); // and popstate closes it
    }
  }

  // begin is whether the panel shows as the page does.
  const begin = () => (phone.matches ? step : state.open && !cooking);

  // show opens or closes the panel. Only what the member does, a click, is
  // kept for the next page.
  function show(open, how = "") {
    shown = open;
    if (how === "click") state.open = open;
    if (open) state.news = false;
    save();
    panel.hidden = !open;
    panel.classList.toggle("assistant__panel--enter", how === "click");
    box.classList.toggle("assistant--open", open);
    dress();
    badge();
    follow();
    fit();
    typed();
    if (how !== "click") return;
    if (open) {
      stick = true;
      toEnd();
      field.focus();
    } else {
      openers.find((el) => opens(el) && el.getClientRects().length > 0)?.focus({ preventScroll: true });
    }
  }

  if (dock) {
    for (const el of openers) {
      // A new tab still gets the assistant's page.
      el.addEventListener("click", (e) => {
        if (!opens(el) || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
        e.preventDefault();
        open();
      });
      el.addEventListener("keydown", (e) => {
        if (!opens(el) || e.key !== " ") return;
        e.preventDefault();
        open();
      });
    }
    $("[data-assistant-new]").addEventListener("click", () => {
      if (sending) return;
      const next = freshChat();
      if (chat !== next) turnTo(next);
      field.focus();
    });
    $("[data-assistant-close]").addEventListener("click", close);
    panel.addEventListener("keydown", (e) => {
      if (e.key !== "Escape" || e.isComposing) return;
      e.preventDefault();
      close();
    });
    // On a phone the panel would cover the page a link leads to.
    panel.addEventListener("click", (e) => {
      const a = e.target.closest("a[href]");
      if (!a || !phone.matches || a.target || e.defaultPrevented || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
      state.open = false;
      save();
      if (!step) return;
      // The page takes the panel's place in the history.
      e.preventDefault();
      location.replace(a.href);
    });
    window.addEventListener("popstate", () => {
      leaving = false;
      if (inStep() === step) return;
      step = inStep();
      show(step, "click");
    });
    phone.addEventListener("change", () => {
      if (shown) takeStep();
      fit();
      dress();
    });
    window.visualViewport?.addEventListener("resize", fit);
    window.visualViewport?.addEventListener("scroll", fit);
    // Back from a link: the page as it was left, but the state moved on.
    window.addEventListener("pageshow", (e) => {
      if (!e.persisted) return;
      // Written on another page since, or sent there.
      Object.assign(state, defaults(), load());
      turnTo(state.chat);
      step = inStep();
      leaving = false;
      show(begin());
    });
  } else {
    window.addEventListener("pageshow", (e) => {
      if (e.persisted) location.reload();
    });
  }

  // ---- Start ----

  $("[data-assistant-at]").hidden = false;
  $("[data-assistant-attach]").hidden = false;
  $("[data-assistant-ideas]").hidden = false;
  id.value = "";
  field.disabled = false;
  if (dock || !field.value) field.value = mine.draft;
  // From here on the panel goes on with the chat opened here.
  if (!dock && !isNew()) state.chat = chat;
  named();
  running = log().dataset.running ?? null;
  // Picked with JavaScript off, or on another page.
  drawChips();
  drawPhotos();
  if (dock) {
    show(begin());
    if (state.news) news();
  } else {
    state.busy = running !== null && state.chat === chat;
    state.news = false;
    typed();
    save();
    arrived();
    follow();
    if (isOpen() && !location.hash) toEnd();
    if (isNew() && !("home" in box.dataset) && !touch.matches) field.focus();
  }
}

const box = document.querySelector("[data-assistant]");
if (box) setup(box);
