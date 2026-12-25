// The web console. It polls /api/state and redraws only the regions whose data changed, so typing, focus and scroll
// position survive. Everything that comes from Slack or the agent is set as text, never as HTML.
const POLL_MS = 1500;
// A draft whose text or destination just changed on screen cannot be sent for this long, so a click or key press meant
// for what was there before never sends it.
const SETTLE_MS = 700;
const TOKEN_KEY = "autopilot-token";
const app = document.getElementById("app");

let token = localStorage.getItem(TOKEN_KEY) || "";
let words = {};
let choices = { languages: [], themes: [], groups: [], appearances: [], accents: [], designs: [] };
let state = null;
let offline = ""; // why the state could not be read
let localRules = null;
let permission = null;
const ui = { view: "drafts", box: "pending", query: "", draft: "", at: 0, messages: "unread", section: "alerts" };
// The reply being edited: the text it started from (base), the current text, and where it goes (to). Kept across polls.
const NO_EDIT = { id: "", base: "", text: "", to: "" };
let edit = NO_EDIT;
let shown = null; // the draft on screen
let settledAt = 0; // see SETTLE_MS
let busy = false;

const t = (key, ...args) => {
  let s = words[key] ?? key;
  for (const a of args) s = s.replace(/%[sd]/, () => String(a));
  return s;
};

// h builds an element: props starting with "on" are listeners, the rest are properties or attributes.
function h(tag, props = {}, ...children) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(props)) {
    if (v === undefined || v === null || v === false) continue;
    if (k.startsWith("on")) el.addEventListener(k.slice(2), v);
    else if (k === "class") el.className = v;
    else if (k in el && k !== "list") el[k] = v;
    else el.setAttribute(k, v === true ? "" : v);
  }
  el.append(...children.flat().filter((c) => c !== null && c !== undefined && c !== false));
  return el;
}

// linked turns the http(s) addresses in a plain text into links.
function linked(text) {
  return text.split(/(https?:\/\/[^\s<>"'）)]+)/).map((part, i) =>
    i % 2 ? h("a", { href: part, target: "_blank", rel: "noreferrer noopener" }, part) : part);
}

// Icons, 24-unit grid, drawn with the text colour.
const ICONS = {
  drafts: "M4 5h16v11H9l-5 4zM8 9h8M8 12.5h5",
  messages: "M4 13l2.5-8h11L20 13v6H4zM4 13h4.5l1.5 2.5h4l1.5-2.5H20",
  settings: "M4 7h9M17 7h3M4 17h3M11 17h9M15 4.5v5M9 14.5v5",
  search: "M10.5 4a6.5 6.5 0 1 0 0 13 6.5 6.5 0 0 0 0-13M15.5 15.5L20 20",
  out: "M9 5H5v14h14v-4M13 5h6v6M19 5l-8 8",
  check: "M5 12.5l4.5 4.5L19 7.5",
  trash: "M5 7h14M10 7V4.500h4V7M7 7l.8 12h8.400L17 7M10.500 10.500v5M13.500 10.500v5",
  close: "M6 6l12 12M18 6L6 18",
  send: "M5 18c0-6 3.500-9 9-9M11 4.500L15.500 9 11 13.500",
  agent: "M5 7l4 5-4 5M12 17h7",
  alerts: "M6 16V11a6 6 0 0 1 12 0v5l1.500 2h-15zM10 21h4",
  reminders: "M12 4a8 8 0 1 0 0 16 8 8 0 0 0 0-16M12 8v4.500l3 2",
  auto: "M13 3L5 13.500h6L10 21l8-10.500h-6z",
  wake: "M12 8.500a3.500 3.500 0 1 0 0 7 3.500 3.500 0 0 0 0-7M15.500 8.500v5a2.200 2.200 0 0 0 4.500 0V12a8 8 0 1 0-3.500 6.600",
  local: "M6 4h12v16H6zM9.500 8.500h5M9.500 12h5M9.500 15.500h3",
  general: "M12 4a8 8 0 1 0 0 16 8 8 0 0 0 0-16M4 12h16M12 4c-5 5-5 11 0 16 5-5 5-11 0-16",
};
const SVG = "http://www.w3.org/2000/svg";
function svg(attrs, ...paths) {
  const el = document.createElementNS(SVG, "svg");
  for (const [k, v] of Object.entries({ "aria-hidden": "true", ...attrs })) el.setAttribute(k, v);
  for (const p of paths) {
    const node = document.createElementNS(SVG, p.tag || "path");
    for (const [k, v] of Object.entries(p)) if (k !== "tag") node.setAttribute(k, v);
    el.append(node);
  }
  return el;
}
const icon = (name) => svg({ viewBox: "0 0 24 24", class: "i" }, { d: ICONS[name] });
// The app's icon, as scripts/notifier/icon.swift draws it.
const logo = () => svg({ viewBox: "0 0 32 32" },
  { tag: "rect", width: 32, height: 32, rx: 7.5, fill: "#0b7a57" },
  { d: "M8 23.500c0-7 3-10.500 9.500-10.500", fill: "none", stroke: "#fff", "stroke-width": 4, "stroke-linecap": "round" },
  { d: "M17 7l8 6-8 6z", fill: "#fff", stroke: "#fff", "stroke-width": 1.5, "stroke-linejoin": "round" },
  { tag: "circle", cx: 23, cy: 23.5, r: 5, fill: "#fbbf24" },
  { d: "M20.800 23.600l1.600 1.600 2.900-3.200", fill: "none", stroke: "#fff", "stroke-width": 1.5, "stroke-linecap": "round", "stroke-linejoin": "round" });

// avatar is a person's initial on a colour that stays theirs.
function avatar(name, size = "") {
  const label = (name || "?").replace(/^[#@]/, "");
  // FNV-1a, as in scripts/notifier/window.swift, so a person has the same colour in the alert window.
  let hash = 2166136261;
  for (const c of label) hash = Math.imul(hash ^ c.codePointAt(0), 16777619) >>> 0;
  const el = h("span", { class: "av " + size, "aria-hidden": "true" }, ([...label][0] ?? "?").toUpperCase());
  el.style.setProperty("--h", (hash >>> 8) % 360);
  return el;
}

// rich shows Slack's own marks in a message: *bold*, _italic_, ~strike~ and `code`, only around whole words, so
// snake_case and paths stay as they are.
const MARKS = /(`[^`\n]+`|(?<![\p{L}\p{N}*_~])([*_~])(?=\S)[^\n]*?\S\2(?![\p{L}\p{N}*_~]))/u;
function rich(text, depth = 0) {
  const out = [];
  // Three kinds of mark can nest; anything deeper is noise.
  for (let m; depth < 3 && (m = MARKS.exec(text)); text = text.slice(m.index + m[0].length)) {
    const inner = m[0].slice(1, -1);
    out.push(...linked(text.slice(0, m.index)), m[2] ? h({ "*": "strong", _: "em", "~": "s" }[m[2]], {}, rich(inner, depth + 1)) : h("code", {}, inner));
  }
  return [...out, ...linked(text)];
}

let toastTimer;
function toast(text) {
  const box = document.getElementById("toast");
  box.replaceChildren(h("p", {}, text));
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => box.replaceChildren(), 5000);
}

class SignedOut extends Error {}
class Changed extends Error {}
class NoAnswer extends Error {}
let signInCommand = "";
let leaving = false; // a change that takes an unsaved edit away is under way

async function api(method, path, body) {
  const res = await fetch("/api/" + path, {
    method,
    headers: { "X-Autopilot-Token": token, ...(body === undefined ? {} : { "Content-Type": "application/json" }) },
    body: body === undefined ? undefined : JSON.stringify(body),
  }).catch(() => { throw new NoAnswer(t("web.err.noAnswer")); });
  // The console no longer has this address: its name was changed in another tab.
  // Text being typed stays on screen.
  const typing = dirty() || rulesText !== null || leaving;
  if (res.status === 403 && !typing) throw new SignedOut();
  const data = await res.json().catch(() => ({}));
  if (res.status === 401) {
    signInCommand = data.command;
    if (typing) throw new Error(t("web.err.signedOut", signInCommand));
    throw new SignedOut();
  }
  if (data.error === "changed meanwhile") throw new Changed(t("web.err.changed"));
  if (!res.ok) throw new Error(data.error || res.statusText);
  return data;
}

// act runs a change, shows its error, and refreshes; it resolves to the answer, or null when it failed.
async function act(method, path, body) {
  try {
    const out = await api(method, path, body);
    await refresh();
    return out ?? {};
  } catch (err) {
    if (err instanceof SignedOut) return gate(), null;
    toast(err.message);
    // Redraw everything, so a refused control goes back to its saved value.
    drawn.clear();
    await refresh();
    return null;
  }
}

const saveSettings = async (patch) => {
  const out = await act("PUT", "settings", patch);
  if (out?.note) toast(out.note);
  return out;
};
let saving = Promise.resolve();
// saveAlerts sends the changed fields, one save after another; patch gets the settings the save before it left.
const saveAlerts = (patch) => {
  const save = () => state && saveSettings({ alerts: patch(state.settings.alerts) });
  return (saving = saving.then(save, save));
};

// actLeavingEdit is act for a change that takes the draft being edited away; the edit comes back when it fails.
async function actLeavingEdit(method, path) {
  const before = { edit, shown };
  leaving = dirty();
  edit = NO_EDIT;
  const out = await act(method, path);
  leaving = false;
  if (!out && !dirty()) {
    ({ edit, shown } = before);
    drawn.delete(parts?.detail);
    render();
  }
  return out;
}

// ---- Regions ----

const drawn = new Map();
// region redraws el with build() when key (any JSON value) differs from the last time.
function region(el, key, build) {
  const k = JSON.stringify(key);
  if (drawn.get(el) === k) return;
  const was = el.contains(document.activeElement) ? document.activeElement : null;
  const { selectionStart: from, selectionEnd: to, scrollTop } = was ?? {};
  el.replaceChildren(...[build()].flat().filter(Boolean));
  drawn.set(el, k);
  const now = was?.dataset.focus && el.querySelector(`[data-focus="${CSS.escape(was.dataset.focus)}"]`);
  if (!now) {
    // What had the focus is gone: Tab goes on from here instead of from the top of the page.
    if (was) { el.tabIndex = -1; el.focus({ preventScroll: true }); }
    return;
  }
  now.focus({ preventScroll: true });
  if (now.matches("textarea, input[type=text]")) { now.setSelectionRange(from, to); now.scrollTop = scrollTop; }
}

let parts = null;
function shell() {
  if (parts) return;
  drawn.clear();
  parts = { side: h("nav", { class: "side", "aria-label": "Slack Autopilot" }), notice: h("div", {}), body: h("div", { class: "split" }) };
  app.replaceChildren(h("div", { class: "shell" }, parts.side, h("main", {}, parts.notice, parts.body)));
}

function gate() {
  parts = null;
  state = null;
  app.replaceChildren(h("div", { class: "gate" },
    logo(), h("h1", {}, t("web.signedOut")), h("p", { class: "muted" }, t("web.signedOutHelp")),
    h("code", {}, signInCommand)));
}

function go(view) {
  if (ui.view === view) return;
  ui.view = view;
  if (view === "settings") loadSettingsExtras();
  render();
}

const LOOK_KEY = "autopilot-look";
// applyLook colours the page. The last look is kept in the browser, so the next load starts with it.
function applyLook(look) {
  const { style } = document.documentElement;
  style.colorScheme = look.appearance === "auto" ? "" : look.appearance;
  style.setProperty("--accent-l", look.accent.light);
  style.setProperty("--accent-d", look.accent.dark);
  style.setProperty("--hue", look.accent.hue);
  localStorage.setItem(LOOK_KEY, JSON.stringify(look));
}

// Redrawing replaces elements, which would break off text an input method is composing and swallow a click whose
// button is still down, so it waits. A press counts only briefly: a menu or a drag may never report its end.
const PRESS_MS = 600;
let composing = null, pressedUntil = 0;
// A held Enter acts once: what it opened or moved the focus to must not get it too. Only text it began in goes on.
let enterFrom = null;
addEventListener("keydown", (e) => {
  if (e.key !== "Enter") return;
  const on = e.target.dataset?.focus || e.target; // a redraw may have replaced the element
  if (!e.repeat) enterFrom = on;
  else if (on !== enterFrom || !e.target.matches("textarea")) e.preventDefault();
}, true);
addEventListener("compositionstart", (e) => { composing = e.target; });
// Later, because some browsers report the composed text only after this event.
addEventListener("compositionend", () => { composing = null; setTimeout(render); });
addEventListener("pointerdown", () => { pressedUntil = Date.now() + PRESS_MS; setTimeout(render, PRESS_MS); }, true);
for (const end of ["pointerup", "pointercancel"]) addEventListener(end, () => { pressedUntil = 0; setTimeout(render); }, true);

function render() {
  if (!state || composing?.isConnected || Date.now() < pressedUntil) return;
  shell();
  applyLook(state.settings.look);
  document.documentElement.lang = state.settings.language;
  document.title = (state.unread + state.counts.pending ? `(${state.unread + state.counts.pending}) ` : "") + "Slack Autopilot";
  region(parts.side, [ui.view, state.counts.pending, state.unread, state.listener, state.nag_running, words["web.nav.drafts"]], drawSide);
  region(parts.notice, [offline, state.alert_error, ui.view, state.settings.alerts.enabled, state.listener, state.nag_running, state.settings.language], drawNotice);
  const layout = { drafts: "split", messages: "page", settings: "prefs" }[ui.view];
  if (parts.view !== ui.view) {
    parts.view = ui.view;
    parts.body.className = layout;
    drawn.delete(parts.body);
    if (ui.view === "drafts") {
      parts.list = h("section", { class: "list", "aria-label": t("web.nav.drafts") });
      parts.detail = h("section", { class: "detail" });
      if (!shown) ui.draft = "";
      parts.body.replaceChildren(parts.list, parts.detail);
    } else if (ui.view === "messages") {
      parts.page = h("div", { class: "page-in" });
      parts.body.replaceChildren(parts.page);
    } else {
      parts.prefsNav = h("nav", { class: "prefs-nav", "aria-label": t("web.nav.settings") });
      parts.prefs = h("div", { class: "prefs-in" });
      parts.section = "";
      parts.body.replaceChildren(parts.prefsNav, h("div", { class: "prefs-body" }, parts.prefs));
    }
  }
  ({ drafts: renderDrafts, messages: renderMessages, settings: renderSettings })[ui.view]();
}

function drawSide() {
  const item = (view, label, n) => h("button", { type: "button", "data-focus": "nav-" + view, title: label, "aria-current": ui.view === view ? "page" : null, onclick: () => go(view) },
    icon(view), h("span", {}, label), n ? h("span", { class: "pill" }, n) : null);
  const l = state.listener;
  const ok = l.state === "connected" && state.nag_running;
  return [
    h("div", { class: "brand" }, logo(), h("span", {}, "Slack Autopilot")),
    h("div", { class: "nav" }, item("drafts", t("web.nav.drafts"), state.counts.pending), item("messages", t("web.nav.messages"), state.unread), item("settings", t("web.nav.settings"))),
    h("div", { class: "health" + (ok ? "" : " bad"), title: l.label },
      h("b", {}, t("settings.listener")),
      h("p", {}, l.label),
      l.detail && h("p", { class: "muted pre" }, l.detail),
      l.state !== "connected" ? h("p", { class: "muted" }, t("web.startHint")) : !state.nag_running && h("p", {}, t("web.nagStopped"))),
  ];
}

function drawNotice() {
  if (offline) return h("div", { class: "notice", role: "alert" }, h("p", {}, offline));
  if (state.alert_error) return h("div", { class: "notice", role: "alert" }, h("p", {}, t("web.alertFailed") + ": " + state.alert_error));
  const l = state.listener;
  // Where the side bar has no room for these words (app.css).
  const stopped = l.grace ? null : l.state !== "connected" ? [t("settings.listener"), l.label, t("web.startHint")] : state.nag_running ? null : [t("web.nagStopped")];
  return [
    stopped && h("div", { class: "notice narrow" }, h("p", {}, stopped.join(" · "))),
    ui.view === "messages" && !state.settings.alerts.enabled && h("div", { class: "notice" }, h("p", {}, t("web.alertsOff")), h("button", { class: "btn push", type: "button", "data-focus": "alerts-setup", onclick: () => { ui.section = "alerts"; go("settings"); } }, t("web.alertsSetUp"))),
  ];
}

// ---- Drafts ----

const inBox = (d, box) => (box === "pending" ? d.status === "pending" || d.status === "sending" : d.status === box);

function visibleDrafts() {
  const q = ui.query.trim().toLowerCase();
  return state.drafts.filter((d) => inBox(d, ui.box) &&
    (!q || [d.meta.to, d.topic, d.body, d.question, d.context, d.evidence, d.place].some((v) => (v || "").toLowerCase().includes(q))));
}

const dirty = () => edit.id !== "" && edit.text !== edit.base;

function selectDraft(id) {
  // An unsaved edit stays with its draft: leaving it needs saving or discarding first.
  if (dirty() && id !== edit.id) return toast(t("web.unsaved"));
  ui.draft = id;
  render();
}

function selectBox(box) {
  if (dirty()) return toast(t("web.unsaved"));
  ui.box = box;
  ui.draft = "";
  render();
  parts.rows.parentElement.scrollTop = 0;
}

// duration reads as the current language writes it: "4 min 53 sec", "4分钟53秒".
function duration(sec) {
  const lang = state.settings.language;
  const unit = (n, name) => new Intl.NumberFormat(lang, { style: "unit", unit: name, unitDisplay: "short" }).format(n);
  const both = [sec >= 60 && unit(Math.floor(sec / 60), "minute"), (sec % 60 > 0 || sec === 0) && unit(sec % 60, "second")].filter(Boolean);
  return both.join(/^(zh|ja)/.test(lang) ? "" : " ");
}

// shortTime is only the clock for today, with the date before it otherwise.
function shortTime(at) {
  if (Number.isNaN(at.getTime())) return "";
  const day = at.toDateString() === new Date().toDateString() ? {} : { month: "numeric", day: "numeric" };
  return at.toLocaleString(state.settings.language, { ...day, hour: "2-digit", minute: "2-digit", hourCycle: "h23" });
}
// shortDate reads "2006-01-02 15:04", local time.
const shortDate = (s) => shortTime(new Date((s || "").replace(" ", "T")));

// countdown says when the draft goes out, or that nothing is running that would send it.
const countdown = (d) => (state.nag_running ? t("web.autoIn", duration(d.seconds_left)) : t("web.autoStopped"));

function draftBadge(d) {
  if (d.status === "sending") return h("span", { class: "tag" + (d.sending_stuck ? "" : " calm") }, t(d.sending_stuck ? "web.stuck" : "web.sending"));
  if (d.task_active) return h("span", { class: "tag calm" }, t("web.taskActive"));
  if (d.seconds_left !== null) return h("span", { class: "tag num", "data-left": d.id }, countdown(d));
  if (d.superseded_by) return h("span", { class: "tag calm" }, t("web.superseded"));
  return null;
}

function renderDrafts() {
  const drafts = visibleDrafts();
  if (dirty()) ui.draft = edit.id;
  else if (!ui.draft) ui.draft = drafts[0]?.id ?? "";

  if (!parts.rows?.isConnected) {
    parts.tabs = h("div", { class: "seg", role: "group" });
    parts.rows = h("div", { class: "rows", onkeydown: (e) => {
      const { nextElementSibling: ArrowDown, previousElementSibling: ArrowUp } = e.target;
      const { firstElementChild: Home, lastElementChild: End } = parts.rows;
      const keys = { ArrowDown, ArrowUp, Home, End };
      if (e.key in keys) { e.preventDefault(); keys[e.key]?.focus(); }
    } });
    parts.search = h("input", { type: "search", value: ui.query, oninput: (e) => { ui.query = e.target.value; render(); } });
    parts.list.replaceChildren(h("div", { class: "list-head" }, parts.tabs, h("div", { class: "find" }, icon("search"), parts.search)), h("div", { class: "scroll" }, parts.rows));
  }
  parts.search.placeholder = t("web.search");
  parts.search.setAttribute("aria-label", t("web.search"));
  region(parts.tabs, [ui.box, state.counts, state.settings.language], () => ["pending", "sent", "skipped"].map((box) =>
    h("button", { type: "button", "data-focus": "box-" + box, "aria-pressed": String(ui.box === box), onclick: () => selectBox(box) },
      t("box." + box), state.counts[box] > 0 && h("span", { class: "pill" + (box === "pending" ? "" : " dim") }, state.counts[box]))));
  // Tab stops once in the list, at the draft on screen; the arrow keys move inside it.
  const current = drafts.some((d) => d.id === ui.draft) ? ui.draft : drafts[0]?.id;
  region(parts.rows, [ui.draft, ui.box, ui.query, drafts.map((d) => [d.id, d.meta.to, d.place, d.status, d.seconds_left !== null, d.superseded_by, d.task_active, d.sending_stuck, d.question, d.body]), new Date().toDateString(), state.settings.language], () =>
    drafts.length === 0 ? ui.query && h("p", { class: "none" }, t("web.noMatch")) : drafts.map((d) =>
      h("button", { type: "button", class: "row", tabIndex: d.id === current ? 0 : -1, "data-focus": "draft-" + d.id, "aria-current": String(d.id === ui.draft), onclick: () => selectDraft(d.id) },
        avatar(d.meta.to || d.topic),
        h("span", { class: "row-in" },
          h("span", { class: "row-top" }, h("b", { class: "clip", title: d.meta.to || d.topic }, d.meta.to || d.topic), h("span", { class: "muted small clip", title: d.place }, d.place), h("span", { class: "muted small num push" }, shortDate(d.sent_at || d.meta.created))),
          h("span", { class: "row-text" }, d.question_plain || d.body_plain), draftBadge(d)))));

  for (const el of parts.rows.querySelectorAll("[data-left]")) el.textContent = countdown(drafts.find((d) => d.id === el.dataset.left));

  const listed = state.drafts.find((x) => x.id === ui.draft);
  // An unsaved edit stays on screen even when its draft is gone.
  const d = dirty() ? listed ?? { ...shown, id: edit.id, status: "gone", seconds_left: null, task_active: false }
    : listed && inBox(listed, ui.box) ? listed : null;
  if (!d && ui.draft) return drawLeft(listed, drafts);
  if (!d) {
    edit = NO_EDIT;
    shown = null;
    const first = ui.box === "pending" && !ui.query && state.counts.pending === 0;
    return region(parts.detail, ["empty", first, ui.box, state.settings.language], () => h("div", { class: "empty" },
      first ? [h("span", { class: "seal" }, icon("check")), h("h2", {}, t("web.noDrafts")), h("p", {}, t("web.noDraftsHelp"))] : h("p", {}, t("web.noneHere"))));
  }
  if (shown?.id !== d.id) parts.detail.scrollTop = 0;
  shown = d;
  ui.at = Math.max(0, drafts.findIndex((x) => x.id === d.id));
  const before = edit, to = d.meta.channel + " " + (d.meta.thread_ts ?? "");
  edit = dirty() ? { ...edit, to } : { id: d.id, base: d.body, text: d.body, to };
  if (["id", "text", "to"].some((k) => edit[k] !== before[k])) settledAt = Date.now() + SETTLE_MS;
  const moved = edit.base !== d.body;
  region(parts.detail, [d.id, d.status, d.body, d.question, d.context, d.evidence, d.meta, d.task, d.sending_stuck, d.superseded_by, d.seconds_left !== null, moved, state.settings.language], () => drawDraft(d, moved));
  const left = parts.detail.querySelector(".countdown");
  if (left && d.seconds_left !== null) {
    left.textContent = countdown(d);
    parts.detail.querySelector(".fuse").style.transform = `scaleX(${Math.min(1, d.seconds_left / state.settings.autosend_delay)})`;
  }
}

// drawLeft says where the draft that was on screen went. The next one waits for the user to ask for it, so a key press
// meant for the first can never send another.
function drawLeft(listed, drafts) {
  const newer = listed?.status === "skipped" && drafts.find((x) => x.id === listed.superseded_by);
  const next = newer || drafts[Math.min(ui.at, drafts.length - 1)];
  const what = !listed ? t("web.gone") : listed.status === "sent" ? t("web.sentToast", listed.meta.to || listed.place)
    : listed.superseded_by ? t("web.superseded") : t("box." + listed.status);
  edit = NO_EDIT;
  region(parts.detail, ["left", ui.draft, what, next?.id, state.settings.language], () => h("div", { class: "empty" },
    h("h2", {}, what),
    next ? h("button", { type: "button", class: "btn", "data-focus": "next",
      onkeydown: (e) => { if (e.repeat || e.metaKey || e.ctrlKey) e.preventDefault(); },
      onclick: () => { selectDraft(next.id); parts.detail.querySelector("textarea")?.focus({ preventScroll: true }); } }, t(newer ? "web.showNewer" : "web.next"))
      : h("p", {}, t(ui.box === "pending" ? "web.noDrafts" : "web.noneHere"))));
  if (shown && [document.body, parts.detail, parts.rows].includes(document.activeElement)) parts.detail.querySelector("button")?.focus({ preventScroll: true });
  shown = null;
}

function drawDraft(d, moved) {
  const pending = d.status === "pending";
  // An edit under way stays editable when its draft leaves Pending: it can still be saved (next to the newer draft
  // that replaced it) or discarded.
  const editable = (pending && !d.task_active) || dirty();
  const over = d.status === "gone" || d.status === "sent" || (d.status === "skipped" && !d.superseded_by);
  const path = "drafts/" + encodeURIComponent(d.id);
  const sendLabel = h("span", {});
  const send = h("button", { type: "button", class: "btn go", title: "⌘↵" }, icon("send"), sendLabel);
  const save = h("button", { type: "button", class: "btn" }, t("web.save"));
  const discard = h("button", { type: "button", class: "btn quiet" }, t("web.discard"));
  const skip = h("button", { type: "button", class: "btn quiet", onclick: () => run(async () => act("POST", path + "/skip", {})) }, t("web.skip"));
  const task = h("button", { type: "button", class: "btn quiet", onclick: () => askTask(d) }, icon("agent"), t("web.task"));
  const all = [send, save, discard, skip, task];

  const text = h("textarea", { value: edit.text, readOnly: !editable, "aria-label": t("web.reply"), "data-focus": "reply-" + d.id, rows: 3 });
  const fit = () => { text.style.height = "auto"; text.style.height = Math.min(text.scrollHeight + 2, 560) + "px"; };
  const sync = () => {
    sendLabel.textContent = t(busy ? "web.sending" : dirty() ? "web.saveSend" : "web.send");
    discard.hidden = !dirty();
    save.hidden = !dirty() || over;
    send.hidden = !pending && !d.superseded_by;
    skip.hidden = dirty();
    task.hidden = dirty() || d.task_active;
    for (const b of all) b.disabled = busy;
    send.disabled = busy || !edit.text.trim() || Date.now() < settledAt;
  };
  setTimeout(sync, settledAt - Date.now() + 20);
  // run keeps the buttons off while a request is under way, so nothing is sent twice.
  async function run(work) {
    if (busy) return null;
    const detail = parts.detail, inside = detail.contains(document.activeElement);
    busy = true;
    sync();
    try { return await work(); } finally {
      // The work may have redrawn the detail with its buttons off; draw it again.
      busy = false;
      drawn.delete(parts?.detail);
      render();
      // The button that was pressed lost the focus while it was off. It goes to nothing a second Enter could press.
      if (inside && document.activeElement === document.body) { detail.tabIndex = -1; detail.focus({ preventScroll: true }); }
    }
  }
  // store saves the edit and returns the saved text and the draft's id (a new one when a newer draft replaced this one
  // meanwhile), or null. What is typed during the save stays an unsaved edit.
  async function store() {
    if (!dirty()) return { id: d.id, body: edit.text };
    const { base, text: body } = edit;
    const out = await act("PUT", path, { base, body });
    if (!out) return null;
    edit = { ...edit, id: out.id, base: body };
    ui.draft = out.id;
    ui.box = "pending";
    return { id: out.id, body };
  }
  send.addEventListener("click", () => run(async () => {
    const saved = await store();
    if (!saved) return;
    const { channel, thread_ts } = d.meta;
    if (await act("POST", `drafts/${encodeURIComponent(saved.id)}/send`, { base: saved.body, channel, thread_ts })) toast(t("web.sentToast", d.meta.to || d.place));
  }));
  save.addEventListener("click", () => run(async () => { if (await store()) { toast(t("web.saved")); render(); } }));
  discard.addEventListener("click", () => { edit = NO_EDIT; drawn.delete(parts.detail); render(); });
  let held = false;
  text.addEventListener("input", () => {
    edit.text = text.value;
    fit();
    sync();
    // As in the terminal console, starting to edit stops the countdown, so the old text cannot go out meanwhile.
    if (!held && d.seconds_left !== null) { held = true; act("POST", path + "/hold", {}); }
  });
  text.addEventListener("keydown", (e) => { if (e.key === "Enter" && (e.metaKey || e.ctrlKey) && !e.repeat && !e.isComposing && !send.hidden && !send.disabled && editable) send.click(); });
  requestAnimationFrame(fit);
  sync();

  const name = d.meta.to || d.topic;
  const when = shortDate(d.sent_at || d.meta.created);
  const why = (label, body) => body && h("div", {}, h("h3", {}, label), h("div", { class: "pre" }, linked(body)));
  const link = /^https:\/\//.test(d.meta.source || "") && h("a", { class: "btn push", title: t("web.openSlack"), "aria-label": t("web.openSlack"), href: d.meta.source, target: "_blank", rel: "noreferrer noopener" }, icon("out"), h("span", {}, t("web.openSlack")));
  const remove = () => actLeavingEdit("DELETE", path);
  const bin = !(over && dirty()) && d.status !== "sending" && !d.task_active && h("button", { type: "button", class: "btn quiet icon" + (link ? "" : " push"), "aria-label": t("web.delete"), title: t("web.delete"),
    onclick: () => (pending ? dialog(t("web.deleteDraftTitle"), t("web.deleteDraftHelp"), "", t("web.delete"), remove, true) : remove()) }, icon("trash"));
  const compose = (editable || pending) && h("div", { class: "compose" },
    pending && d.seconds_left !== null && [h("div", { class: "clock" }, h("span", { class: "countdown num" }), h("button", { type: "button", class: "btn push", onclick: () => act("POST", path + "/hold", {}) }, t("web.autoHold"))), h("div", { class: "fuse" })],
    h("div", { class: "compose-top" }, h("h3", { class: "clip", title: name }, t("web.replyTo", name))),
    text,
    h("div", { class: "compose-foot" }, skip, task, discard, h("div", { class: "inline push" }, save, send)));
  return h("div", { class: "talk" },
    h("div", { class: "who" }, avatar(name, "big"), h("div", {}, h("h1", { class: "clip", title: name }, name), h("p", { class: "muted num clip", title: d.place }, [d.place, when].filter(Boolean).join(" · "))), link, bin),
    over && dirty() && h("div", { class: "banner", role: "alert" }, t(d.status === "sent" ? "web.sentEdit" : "web.goneEdit")),
    d.superseded_by && h("div", { class: "banner calm" }, t("web.superseded")),
    d.status === "sending" && d.sending_stuck && h("div", { class: "banner" },
      h("div", {}, h("b", {}, t("web.stuck")), h("p", { class: "small" }, t("web.stuckHelp"))),
      h("div", { class: "inline push" },
        h("button", { type: "button", class: "btn", onclick: () => act("POST", path + "/skip", {}) }, t("web.stuckPosted")),
        h("button", { type: "button", class: "btn", onclick: () => act("POST", path + "/release", {}) }, t("web.stuckNotPosted")))),
    taskStrip(d, path),
    h("div", { class: "cols" },
      h("div", { class: "flow" },
        d.question_plain && h("div", { class: "said" }, h("div", { class: "bubble pre" }, rich(d.question_plain))),
        compose || h("div", { class: "said mine" }, h("div", { class: "bubble pre" }, rich(d.body_plain))),
        moved && h("div", { class: "banner" }, t("web.rewritten"))),
      (d.evidence || d.context) && h("div", { class: "why" }, why(t("web.evidence"), d.evidence), why(t("web.context"), d.context))));
}

function taskStrip(d, path) {
  if (!d.task) return null;
  const title = d.task_active ? "web.taskActive" : d.task_cancelled ? "web.taskCancelled" : d.task.status === "done" ? "web.taskDone" : "web.taskFailed";
  const detail = d.task_active ? d.task.note : d.task_cancelled ? "" : d.task.summary;
  return h("div", { class: "banner" + (title === "web.taskFailed" ? "" : " calm") }, icon("agent"), h("div", {}, h("b", {}, t(title)), detail && h("p", { class: "small pre" }, detail)),
    d.task_active && h("button", { type: "button", class: "btn push", onclick: () => act("POST", path + "/cancel-task", {}) }, t("web.taskCancel")));
}

// dialog shows a modal form and calls submit() when the user commits; focus returns to the trigger on close.
function dialog(title, help, body, commit, submit, danger) {
  const trigger = document.activeElement;
  const box = h("dialog", { "aria-label": title });
  box.append(h("form", { method: "dialog", onsubmit: () => submit() },
    h("h2", {}, title), h("p", { class: "muted" }, help), body,
    h("div", { class: "actions" }, h("button", { type: "button", class: "btn", onclick: () => box.close() }, t("web.cancel")),
      h("button", { type: "submit", class: "btn " + (danger ? "danger" : "go") }, commit))));
  box.addEventListener("close", () => { box.remove(); trigger?.focus?.(); });
  document.body.append(box);
  box.showModal();
}

function askTask(d) {
  const note = h("input", { type: "text", id: "task-note" });
  dialog(t("web.taskTitle"), t("web.taskHelp"), h("div", { class: "group" }, h("label", { htmlFor: "task-note" }, t("web.taskNote")), note), t("web.taskStart"),
    () => act("POST", `drafts/${encodeURIComponent(d.id)}/task`, { note: note.value }));
}

// ---- Messages ----

const slackTime = (ts) => shortTime(new Date(Number(ts) * 1000));

// conversations groups messages by where they were written, the newest conversation first, its lines in order.
function conversations(list) {
  const groups = new Map();
  for (const m of list) {
    const key = m.channel + " " + (m.kind === "dm" ? "" : m.thread_ts || m.ts) + " " + m.user;
    if (!groups.has(key)) groups.set(key, []);
    groups.get(key).unshift(m);
  }
  return [...groups];
}

function renderMessages() {
  const list = state.messages.filter((m) => ui.messages === "all" || !m.read);
  region(parts.page, [ui.messages, list, state.unread, state.settings.language], () => {
    const tab = (id, label, n) => h("button", { type: "button", "data-focus": "msg-" + id, "aria-pressed": String(ui.messages === id), onclick: () => { ui.messages = id; render(); } }, label, n > 0 && h("span", { class: "pill" }, n));
    // change goes on at the conversation that takes the place of one it took away: at the row itself, so a second Enter
    // presses nothing.
    const change = async (...request) => {
      const rows = [...parts.page.querySelectorAll(".thread")], at = rows.findIndex((el) => el.contains(document.activeElement));
      const near = at < 0 ? [] : [...rows.slice(at), ...rows.slice(0, at).reverse()].map((el) => el.dataset.key);
      await act(...request);
      if (![document.body, parts?.page].includes(document.activeElement)) return;
      const left = new Map([...(parts?.page?.querySelectorAll(".thread") ?? [])].map((el) => [el.dataset.key, el]));
      left.get(near.find((key) => left.has(key)))?.focus({ preventScroll: true });
    };
    const mark = (ids, read) => change("POST", "messages/read", { ids, read });
    const remove = (ids) => change("DELETE", "messages", { ids });
    const bin = (ids, label) => h("button", { type: "button", class: "btn quiet icon", "aria-label": label, title: label, onclick: () => remove(ids) }, icon("trash"));
    const thread = ([key, msgs]) => {
      const last = msgs.at(-1), unread = msgs.filter((m) => !m.read), name = last.user_name || last.user;
      return h("li", { class: "thread", tabIndex: -1, "data-key": key, "data-focus": "thread-" + key }, avatar(name), h("div", {},
        h("div", { class: "thread-top" }, h("b", { class: "clip", title: name }, name), h("span", { class: "muted small clip", title: last.place }, last.place),
          h("div", { class: "inline push" }, last.link && h("a", { class: "btn quiet", href: last.link, target: "_blank", rel: "noreferrer noopener", title: t("web.openSlack"), "aria-label": t("web.openSlack") }, icon("out"), h("span", {}, t("web.openSlack"))),
          h("button", { type: "button", class: "btn quiet", "data-focus": "mark-" + msgs[0].id, onclick: () => mark((unread.length ? unread : [last]).map((m) => m.id), unread.length > 0) }, unread.length > 0 && icon("check"), t(unread.length ? "web.markRead" : "web.markUnread")),
          msgs.length > 1 && bin(msgs.map((m) => m.id), t("web.deleteThread")))),
        h("div", { class: "lines" }, msgs.map((m) => h("div", { class: "line" + (m.read || ui.messages === "unread" ? "" : " new") }, h("div", { class: "pre" }, rich(m.plain)), h("time", { class: "num" }, slackTime(m.ts)), bin([m.id], t("web.delete")))))));
    };
    return [
      h("div", { class: "page-head" }, h("h1", {}, t("web.nav.messages")),
        h("div", { class: "seg push", role: "group" }, tab("unread", t("web.filterUnread"), state.unread), tab("all", t("web.filterAll"), 0)),
        state.unread > 0 && h("button", { type: "button", class: "btn", onclick: () => mark(state.messages.filter((m) => !m.read).map((m) => m.id), true) }, t("web.markAll"))),
      list.length === 0
        ? h("div", { class: "empty" }, h("span", { class: "seal" }, icon("check")), h("h2", {}, t(ui.messages === "unread" ? "web.noUnread" : "web.noneHere")), h("p", {}, t("web.noMessagesHelp")))
        : h("ul", {}, conversations(list).map(thread)),
    ];
  });
}

// ---- Settings ----

async function loadSettingsExtras() {
  try {
    const rules = await api("GET", "local-rules");
    // Text typed meanwhile started from the file as it was.
    if (rulesText === null) localRules = rules;
    render();
    permission = await api("GET", "notifier");
    render();
  } catch (err) {
    if (err instanceof SignedOut) gate();
    else toast(err.message);
  }
}

let rulesText = null; // unsaved text of local.md
let newerRules = null; // local.md as someone else changed it during the edit

const field = (label, help, control) => {
  const id = "f-" + Math.random().toString(36).slice(2);
  const input = control.matches("input, select") ? control : null;
  if (input) input.id = id;
  return h("div", { class: "field" }, h("div", {}, input ? h("label", { htmlFor: id }, label) : h("span", {}, label), help && h("span", { class: "muted small" }, help)), control);
};
const toggle = (name, checked, onchange) => h("input", { type: "checkbox", role: "switch", class: "switch", "data-focus": name, checked, onchange: (e) => onchange(e.target.checked) });
const select = (name, value, options, onchange) => h("select", { "data-focus": name, onchange: (e) => onchange(e.target.value) },
  options.map(([v, label]) => h("option", { value: v, selected: String(v) === String(value) }, label)));
const chip = (label, remove, person) => h("li", { class: "chip" }, person && avatar(label, "tiny"), h("span", { class: "clip", title: label }, label),
  h("button", { type: "button", "aria-label": `${t("web.set.remove")} ${label}`, title: t("web.set.remove"), onclick: remove }, icon("close")));

// withCurrent keeps a value set elsewhere (the CLI takes any) selectable next to the presets.
const withCurrent = (presets, value) => [...new Set([...presets, value])].sort((a, b) => a - b).map((n) => [n, duration(n)]);

let pickerCount = 0;
// picker is a combobox over the workspace's people or channels.
function picker(name, kind, placeholder, pick) {
  const listId = "menu-" + ++pickerCount;
  const menu = h("ul", { class: "menu", role: "listbox", id: listId, hidden: true });
  let found = [], at = 0, asked = 0, timer;
  const show = () => {
    menu.replaceChildren(...found.map((e, i) => h("li", { role: "option", id: `${listId}-${i}`, "aria-selected": String(i === at), onpointerdown: (ev) => { ev.preventDefault(); choose(e); } }, kind === "user" && avatar(e.name, "tiny"), h("span", { class: "clip" }, e.name))));
    menu.children[at]?.scrollIntoView({ block: "nearest" });
    if (found.length) input.setAttribute("aria-activedescendant", `${listId}-${at}`);
    else input.removeAttribute("aria-activedescendant");
  };
  const status = (text) => { found = []; show(); menu.replaceChildren(h("li", { class: "muted" }, text)); };
  const open = (on) => { menu.hidden = !on; input.setAttribute("aria-expanded", String(on)); };
  const choose = (e) => { clearTimeout(timer); asked++; input.value = ""; open(false); pick(e); };
  const lookup = async () => {
    const mine = ++asked;
    if (!input.value.trim()) return open(false);
    open(true);
    if (!found.length) status(t("web.loading"));
    try {
      const out = await api("GET", `directory?kind=${kind}&q=${encodeURIComponent(input.value)}`);
      if (mine !== asked) return;
      found = out; at = 0;
      if (found.length) show(); else status(t("web.noMatch"));
    } catch (err) {
      if (mine === asked) status(err.message);
    }
  };
  const input = h("input", {
    type: "text", role: "combobox", autocomplete: "off", "data-focus": name, "aria-label": placeholder, "aria-expanded": "false", "aria-controls": listId, "aria-autocomplete": "list", placeholder,
    oninput: () => { clearTimeout(timer); timer = setTimeout(lookup, 180); },
    onblur: () => open(false),
    onkeydown: (e) => {
      if (e.isComposing || menu.hidden) return;
      if (e.key === "Escape") open(false);
      if (!found.length) return;
      if (e.key === "ArrowDown" || e.key === "ArrowUp") { e.preventDefault(); at = (at + (e.key === "ArrowDown" ? 1 : -1) + found.length) % found.length; show(); }
      if (e.key === "Enter") { e.preventDefault(); choose(found[at]); }
    },
  });
  return h("div", { class: "picker" }, input, menu);
}

// lead is a section's title, what it does, and its main switch.
const lead = (title, help, control) => {
  control?.setAttribute("aria-label", title);
  return h("div", { class: "lead" }, h("div", {}, h("h1", {}, title), h("p", {}, help)), control);
};
const card = (...rows) => h("div", { class: "card" }, rows.flat().filter(Boolean));
const group = (label, ...body) => h("div", { class: "group", role: "group", "aria-label": label }, h("h3", {}, label), ...body);

// Each settings section: what it shows depends on, and its content. The permission row is a region of its own, since
// it arrives late and redrawing the alerts would clear a name being typed there.
const SECTIONS = {
  alerts: { title: "web.set.alerts", key: (s) => s.alerts, draw: (s) => drawAlerts(s.alerts) },
  reminders: { title: "web.set.reminders", key: (s) => [s.notify_enabled, s.notify_interval], draw: (s) => [
    lead(t("web.set.reminders"), t("web.set.remindersHelp"), toggle("reminders", s.notify_enabled, (on) => saveSettings({ notify_enabled: on }))),
    s.notify_enabled && card(field(t("web.set.interval"), "", select("interval", s.notify_interval, withCurrent([60, 180, 300, 600, 900, 1800], s.notify_interval), (v) => saveSettings({ notify_interval: Number(v) })))),
  ] },
  auto: { title: "web.set.auto", key: (s) => [s.autosend_enabled, s.autosend_delay, s.rules], draw: drawAutosend },
  wake: { title: "web.set.wake", key: (s) => s.wake_words, draw: drawWake },
  local: { title: "web.set.local", key: () => [localRules, newerRules], draw: drawLocalRules },
  general: { title: "web.set.general", key: (s) => [s.auto_open, s.theme, s.group_mode, s.look, s.domain], draw: drawGeneral },
};

function renderSettings() {
  const s = state.settings, lang = s.language;
  region(parts.prefsNav, [ui.section, lang], () => h("div", { class: "nav" }, Object.entries(SECTIONS).map(([id, sec]) =>
    h("button", { type: "button", "data-focus": "section-" + id, "aria-current": ui.section === id ? "page" : null, onclick: () => { ui.section = id; render(); } }, icon(id), h("span", {}, t(sec.title))))));
  if (parts.section !== ui.section) {
    parts.prefsNav.querySelector("[aria-current]").scrollIntoView({ block: "nearest", inline: "center" });
    parts.section = ui.section;
    parts.main = h("div", { class: "prefs-in-main" });
    parts.permission = h("div", {});
    parts.prefs.replaceChildren(parts.main, parts.permission);
    parts.prefs.parentElement.scrollTop = 0;
  }
  const sec = SECTIONS[ui.section];
  // Half a time cannot be read from its field, so the field is left alone while the user is in it.
  if (!parts.main.querySelector("[type=time]:focus")) region(parts.main, [sec.key(s), lang], () => sec.draw(s));
  region(parts.permission, [ui.section, permission, lang], () => (ui.section === "alerts" || ui.section === "reminders") && card(drawPermission()));
}

function clearData() {
  const waiting = state.counts.pending;
  dialog(t("web.set.dataTitle"), waiting ? t("web.set.dataPending", waiting) : t("web.set.dataFinal"), "", t("web.delete"), async () => {
    const out = await actLeavingEdit("DELETE", "data");
    if (out) toast(out.kept ? t("web.set.dataKept", out.kept) : t("web.set.dataDone"));
  }, true);
}

const swatch = (s) => (a) => {
  const dot = h("span", {}, icon("check"));
  dot.style.setProperty("--l", a.light);
  dot.style.setProperty("--d", a.dark);
  const name = t("web.accent." + a.name);
  return h("label", { title: name }, h("input", { type: "radio", name: "accent", "data-focus": "accent-" + a.name, "aria-label": name, checked: s.look.accent.name === a.name, onchange: () => saveSettings({ accent: a.name }) }), dot);
};

let domainText = null; // the name being typed; null: as saved
// saveDomain sends the changed fields, one save after another.
const saveDomain = (patch) => {
  const save = () => state && putDomain({ ...state.settings.domain, ...patch });
  return (saving = saving.then(save, save));
};

async function putDomain({ name, use_port80 }) {
  const { focus } = document.activeElement.dataset;
  try {
    // The page may have to move to another address, where what is being typed is lost.
    if (location.hostname === state.settings.domain.name && (dirty() || rulesText !== null)) throw new Error(t("web.unsaved"));
    app.inert = location.hostname === state.settings.domain.name; // the page may leave: nothing typed now could be kept
    const out = await api("PUT", "domain", { name, use_port80 });
    if (domainText === name) domainText = null;
    // This page is no longer served where it is: go on at the new address.
    if (out.open) {
      location.assign(out.open);
      if (out.open.startsWith(location.origin + "/")) location.reload(); // only the part after # changed
      return;
    }
  } catch (err) {
    if (err instanceof SignedOut) return gate();
    toast(err.message);
  } finally {
    app.inert = false;
  }
  drawn.delete(parts?.main);
  await refresh();
  // An inert page loses its focus.
  if (!focus || document.activeElement !== document.body) return;
  const el = app.querySelector(`[data-focus="${CSS.escape(focus)}"]`);
  (el?.disabled ? app.querySelector("[data-focus=domain]") : el)?.focus();
}

async function openDomain(url) {
  try {
    const { code } = await api("POST", "code");
    location.assign(`${url}#code=${code}&view=settings&section=general`);
  } catch (err) { toast(err.message); }
}

function drawDomain(d) {
  const input = h("input", { type: "text", "data-focus": "domain", value: domainText ?? d.name, placeholder: "slack.localhost", "aria-label": t("web.set.domain"), autocomplete: "off", autocapitalize: "off", spellcheck: false, maxLength: 253,
    oninput: () => { domainText = input.value; sync(); } });
  const save = h("button", { type: "submit", class: "btn", "data-focus": "domain-save" }, t("web.save"));
  const sync = () => { save.disabled = input.value.trim() === d.name; };
  sync();
  const again = h("button", { type: "button", class: "btn", "data-focus": "domain-check", onclick: () => saveDomain({}) }, t("web.set.domainCheck"));
  // A proxy on port 80 can make the bare name work without this server holding the port.
  const blocked = d.url !== `http://${d.name}/` && (d.port80 === "busy" || d.port80 === "denied") ? d.port80 : "";
  const elsewhere = d.url && d.url !== location.origin + "/";
  return card(
    field(t("web.set.domain"), t("web.set.domainHelp"), h("form", { class: "inline", onsubmit: (e) => { e.preventDefault(); saveDomain({ name: input.value }); } }, input, save)),
    d.url && field(t("web.set.domainWorks", d.url), "", elsewhere ? h("button", { type: "button", class: "btn", "data-focus": "domain-open", onclick: () => openDomain(d.url) }, icon("out"), t("web.set.domainOpen")) : h("span")),
    d.name && !d.url && h("div", { class: "group" }, h("p", {}, t(d.fix ? "web.set.domainFix" : "web.set.domainTaken", d.name)), d.fix && h("code", { class: "command" }, d.fix), h("div", {}, again)),
    d.name && field(t("web.set.port80"), blocked === "busy" ? t("web.set.port80Busy") : blocked ? t("web.set.port80Denied") : t("web.set.port80Help"),
      h("div", { class: "inline" }, blocked === "busy" && d.url && again, toggle("port80", d.use_port80, (on) => saveDomain({ use_port80: on })))));
}

function drawGeneral(s) {
  return [
    lead(t("web.set.general"), ""),
    card(
      field(t("web.set.appearance"), t("web.set.lookHelp"), h("div", { class: "seg", role: "group", "aria-label": t("web.set.appearance") }, choices.appearances.map((v) =>
        h("button", { type: "button", "data-focus": "look-" + v, "aria-pressed": String(s.look.appearance === v), onclick: () => saveSettings({ appearance: v }) }, t("web.appearance." + v))))),
      field(t("web.set.accent"), t("web.accent." + s.look.accent.name), h("div", { class: "swatches", role: "radiogroup", "aria-label": t("web.set.accent") }, choices.accents.map(swatch(s))))),
    card(
      field(t("web.set.language"), t("web.set.languageHelp"), select("language", s.language, choices.languages, async (v) => { await api("PUT", "settings", { language: v }).catch((e) => toast(e.message)); await loadText(); await refresh(); })),
      field(t("web.set.autoOpen"), t("web.set.autoOpenHelp"), toggle("auto-open", s.auto_open, (on) => saveSettings({ auto_open: on })))),
    drawDomain(s.domain),
    card(
      field(t("web.set.termTheme"), "", select("theme", s.theme, [["", t("web.set.themeAuto")], ...choices.themes.map((n) => [n, t("theme." + n)])], (v) => saveSettings({ theme: v }))),
      field(t("web.set.termGroup"), "", select("group", s.group_mode, choices.groups.map((n) => [n, t("group." + n)]), (v) => saveSettings({ group_mode: v })))),
    card(field(t("web.set.data"), t("web.set.dataHelp"), h("button", { type: "button", class: "btn", "data-focus": "clear", onclick: clearData }, icon("trash"), t("web.set.dataButton")))),
  ];
}

// designTile is a small drawing of an alert window layout; choosing one also shows the real window.
const designTile = (a) => (name) => h("label", { class: "style design" },
  h("input", { type: "radio", name: "alert-design", "data-focus": "design-" + name, checked: a.design === name, onchange: async () => { if (await saveAlerts(() => ({ design: name }))) testAlert(1); } }),
  h("span", { class: "screen", "aria-hidden": "true" }, h("i", { class: "d-" + name }, h("u"), h("s"), h("s"), h("em"), h("em"))),
  h("b", {}, t("web.design." + name)));
const testAlert = (count) => act("POST", "alerts/test", { count });

function drawAlerts(a) {
  const style = (value, label, help, shape) => h("label", { class: "style" },
    h("input", { type: "radio", name: "alert-style", "data-focus": "style-" + value, checked: a.style === value, onchange: () => saveAlerts(() => ({ style: value })) }),
    h("span", { class: "screen", "aria-hidden": "true" }, h("i", { class: shape })), h("span", {}, h("b", {}, label), h("p", { class: "muted small" }, help)));
  const kind = (key, label) => h("label", { class: "check" }, h("input", { type: "checkbox", "data-focus": "kind-" + key, checked: a[key], onchange: ({ target: { checked } }) => saveAlerts(() => ({ [key]: checked })) }), h("span", {}, label));
  const dayName = (n) => new Date(2024, 0, n).toLocaleDateString(state.settings.language, { weekday: "short" }); // 1 January 2024 was a Monday
  const times = { from: a.from, to: a.to }; // as last saved: the fields can outlive a
  const time = (key) => h("input", { type: "time", "data-focus": key, "aria-label": t("web.set.hours." + key), value: a[key], required: true,
    // Saved when the field is left: a time input reports a change after every digit.
    onblur: ({ target: { value } }) => {
      if (!value || value === times[key]) return;
      times[key] = value;
      saveAlerts(() => ({ [key]: value }));
    } });
  return [
    lead(t("web.set.alerts"), t("web.set.alertsHelp"), toggle("alerts", a.enabled, (enabled) => saveAlerts(() => ({ enabled })))),
    a.enabled && h("div", { class: "styles", role: "radiogroup", "aria-label": t("web.set.style") },
      style("window", t("web.set.styleWindow"), t("web.set.styleWindowHelp"), "pop"), style("banner", t("web.set.styleBanner"), t("web.set.styleBannerHelp"), "ban")),
    a.enabled && a.style === "window" && h("div", { class: "group" }, h("div", {}, h("h3", {}, t("web.set.design")), h("p", { class: "muted small" }, t("web.set.designHelp"))),
      h("div", { class: "styles three", role: "radiogroup", "aria-label": t("web.set.design") }, choices.designs.map(designTile(a)))),
    a.enabled && card(
      group(t("web.set.kinds"), kind("dm", t("web.set.kindDM")), kind("mention", t("web.set.kindMention")), kind("broadcast", t("web.set.kindBroadcast"))),
      group(t("web.set.people"),
        a.people.length ? h("ul", { class: "chips" }, a.people.map((x) => chip(x.name || x.id, () => saveAlerts(({ people }) => ({ people: people.filter((y) => y.id !== x.id) })), true))) : h("p", {}, t("web.set.everyone")),
        picker("people", "user", t("web.set.addPerson"), (e) => saveAlerts(({ people }) => ({ people: [...people.filter((x) => x.id !== e.id), e] }))))),
    a.enabled && card(
      field(t("web.set.schedule"), t("web.set.scheduleHelp"), toggle("scheduled", a.scheduled, (scheduled) => saveAlerts(() => ({ scheduled })))),
      a.scheduled && h("div", { class: "group" }, h("div", { class: "days", role: "group", "aria-label": t("web.set.days") }, [1, 2, 3, 4, 5, 6, 7].map((n) => h("label", {},
        h("input", { type: "checkbox", "data-focus": "day-" + n, checked: a.days.includes(n), onchange: ({ target: { checked } }) => saveAlerts(({ days }) => ({ days: [...days.filter((x) => x !== n), ...(checked ? [n] : [])].sort() })) }), h("span", {}, dayName(n))))),
        h("div", { class: "inline" }, time("from"), t("web.set.to"), time("to")))),
    a.enabled && card(field(t("web.set.down"), t("web.set.downHelp"), toggle("listener-down", a.listener_down, (on) => saveAlerts(() => ({ listener_down: on }))))),
    h("div", { class: "inline" }, h("button", { type: "button", class: "btn", "data-focus": "test", onclick: () => testAlert(1) }, icon("alerts"), t("web.set.test")),
      h("button", { type: "button", class: "btn", "data-focus": "test-many", onclick: () => testAlert(3) }, t("web.set.testMany"))),
  ];
}

function drawPermission() {
  const p = permission;
  const level = !p ? "checking" : !p.supported ? "none" : p.authorization === "provisional" ? "authorized" : p.authorization;
  const text = level === "authorized" && p.style !== "alert" ? "web.perm.authorizedTemp" : "web.perm." + level;
  const call = async (path, keep) => {
    try {
      const out = await api("POST", path);
      if (!keep) permission = out;
    } catch (err) { toast(err.message); }
    render();
  };
  return field(t("web.set.permission"), t(text),
    level === "notDetermined" ? h("button", { type: "button", class: "btn", onclick: () => call("notifier/request") }, t("web.perm.request"))
      : level === "authorized" || level === "denied" ? h("button", { type: "button", class: "btn", onclick: () => call("notifier/settings", true) }, t("web.perm.open")) : h("span"));
}

function drawAutosend(s) {
  const add = async (rule) => { const out = await act("POST", "rules", rule); if (out?.note) toast(out.note); };
  const name = (r) => (r.kind === "all" ? t("web.set.everyone") : r.kind === "channel" ? (r.channel_name ? "#" + r.channel_name : r.label || r.target) : r.label || r.target);
  const on = s.autosend_enabled;
  return [
    lead(t("web.set.auto"), t("web.set.autoHelp"), toggle("autosend", on, (v) => saveSettings({ autosend_enabled: v }))),
    on && card(field(t("web.set.delay"), "", select("delay", s.autosend_delay, withCurrent([30, 60, 120, 300, 600], s.autosend_delay), (v) => saveSettings({ autosend_delay: Number(v) })))),
    on && card(group(t("web.set.rules"),
      s.rules.length ? h("ul", { class: "chips" }, s.rules.map((r) => chip(name(r), () => act("DELETE", "rules", { kind: r.kind, target: r.target }), r.kind === "user"))) : h("p", {}, t("web.set.noRules")),
      picker("rule-user", "user", t("web.set.rulePerson"), (e) => add({ kind: "user", target: e.id, label: e.name })),
      picker("rule-channel", "channel", t("web.set.ruleChannel"), (e) => add({ kind: "channel", target: e.id, label: e.name })),
      !s.rules.some((r) => r.kind === "all") && h("div", {}, h("button", { type: "button", class: "btn", onclick: () =>
        dialog(t("web.set.ruleAllTitle"), t("web.set.ruleAllHelp"), "", t("web.set.ruleAllDo"), () => add({ kind: "all" }), true) }, t("web.set.ruleAll"))))),
  ];
}

let wakeText = ""; // the word being added

function drawWake(s) {
  const input = h("input", { type: "text", "data-focus": "wake", value: wakeText, oninput: (e) => { wakeText = e.target.value; }, "aria-label": t("web.set.wakeAdd"), placeholder: t("web.set.wakeAdd"), maxLength: 32 });
  const submit = async (e) => {
    e.preventDefault();
    const word = wakeText;
    if (!word.trim() || !await act("POST", "wake", { word }) || wakeText !== word) return;
    wakeText = "";
    drawn.delete(parts?.main);
    render();
  };
  return [
    lead(t("web.set.wake"), t("web.set.wakeHelp")),
    card(h("div", { class: "group" },
      s.wake_words.length ? h("ul", { class: "chips" }, s.wake_words.map((w) => chip(w, () => act("DELETE", "wake", { word: w })))) : h("p", {}, t("web.set.noWake")),
      h("form", { class: "inline", onsubmit: submit }, input, h("button", { type: "submit", class: "btn" }, t("web.set.add"))))),
  ];
}

function drawLocalRules() {
  const head = lead(t("web.set.local"), t("web.set.localHelp"));
  if (!localRules) return [head, h("p", { class: "muted" }, t("web.loading"))];
  const text = h("textarea", { class: "rules", spellcheck: false, value: rulesText ?? localRules.text, "aria-label": t("web.set.local"), "data-focus": "local" });
  const save = h("button", { type: "button", class: "btn go" }, t("web.save"));
  let storing = false;
  const sync = () => { save.disabled = storing || Boolean(newerRules) || (localRules.exists && text.value === localRules.text); };
  text.addEventListener("input", () => { rulesText = text.value; sync(); });
  const store = async (base) => {
    if (storing) return;
    storing = true;
    sync();
    const sent = text.value;
    try {
      await api("PUT", "local-rules", { text: sent, base });
      localRules = { ...localRules, exists: true, text: sent };
      newerRules = null;
      if (rulesText === sent) rulesText = null;
      toast(t("web.saved"));
    } catch (err) {
      if (err instanceof SignedOut) return gate();
      if (err instanceof Changed) {
        rulesText ??= sent;
        newerRules = await api("GET", "local-rules").catch((e) => { err = e; return null; });
      }
      if (!newerRules) toast(err.message);
    }
    storing = false;
    sync();
    render();
  };
  save.addEventListener("click", () => store(localRules.text));
  sync();
  const conflict = newerRules && h("div", { class: "banner", role: "alert" }, h("p", {}, t("web.set.localChanged")),
    h("button", { type: "button", class: "btn push", onclick: () => { localRules = newerRules; newerRules = rulesText = null; render(); } }, t("web.set.localReload")),
    h("button", { type: "button", class: "btn", onclick: () => store(newerRules.text) }, t("web.set.localReplace")));
  return [head, !localRules.exists && h("div", { class: "banner" }, t("web.set.localNew")), conflict, text, h("div", { class: "inline" }, h("code", { class: "muted" }, localRules.path), h("span", { class: "push" }), save)];
}

// ---- Start ----

async function loadText() {
  const out = await api("GET", "text");
  words = out.text;
  choices = out;
  signInCommand = out.command;
}

let refreshing = null;
async function refresh() {
  // A change and the poll timer may ask at once; the later one waits for a fresh answer.
  while (refreshing) await refreshing;
  refreshing = (async () => {
    try {
      const next = await api("GET", "state");
      const lang = state?.settings.language;
      state = next;
      offline = "";
      if (lang && lang !== next.settings.language) await loadText();
    } catch (err) {
      if (err instanceof SignedOut) return gate();
      if (!state) throw err;
      offline = err instanceof NoAnswer ? t("web.offline") : err.message;
    }
    render();
  })().finally(() => { refreshing = null; });
  return refreshing;
}

async function start() {
  try { applyLook(JSON.parse(localStorage.getItem(LOOK_KEY))); } catch { /* no look saved yet: the defaults in app.css */ }
  const link = new URLSearchParams(location.hash.slice(1));
  if (location.hash) history.replaceState(null, "", location.pathname);
  if (["drafts", "messages", "settings"].includes(link.get("view"))) ui.view = link.get("view");
  if (Object.hasOwn(SECTIONS, link.get("section"))) ui.section = link.get("section");
  if (link.get("code")) {
    const res = await fetch("/api/session", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ code: link.get("code") }) });
    if (res.ok) {
      token = (await res.json()).token;
      localStorage.setItem(TOKEN_KEY, token);
    }
  }
  try {
    await loadText();
    await refresh();
  } catch (err) {
    words = { "web.signedOut": "Open this page from the autopilot", "web.signedOutHelp": "Run this in a terminal to get a fresh sign-in link:" };
    return gate();
  }
  if (ui.view === "settings") loadSettingsExtras();
  setInterval(() => { if (state && !document.querySelector("dialog[open]")) poll(); }, POLL_MS);
}

const poll = () => refresh().catch((err) => { console.error(err); toast(err.message); });

// Another tab signed in: this page can use its token.
addEventListener("storage", (e) => {
  if (e.key !== TOKEN_KEY || !e.newValue) return;
  if (state) token = e.newValue;
  else location.reload();
});
// A tab that comes back to the front catches up at once; the browser slows its timer while it is hidden.
document.addEventListener("visibilitychange", () => { if (!document.hidden && state) poll(); });
addEventListener("beforeunload", (e) => { if (dirty() || rulesText !== null) e.preventDefault(); });
start();
