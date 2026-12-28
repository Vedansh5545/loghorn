// live.js is the Live view on the page: it joins the feed (livefeed.js, what is
// held) to the list (livelist.js, what is drawn) and adds the search tools, the
// status line, the pane of an opened line and the keys. Log text reaches the
// DOM as textContent only.

import { createFeed } from "./livefeed.js";
import { createList } from "./livelist.js";
import { columnChars } from "./livelayout.js";
import { liveCell, severityClass } from "./celltext.js";
import { headings } from "./columns.js";
import { makeSplit } from "./split.js";

const $ = (id) => document.getElementById(id);
const MIN_COL = 40; // px, the narrowest a drag makes a column

let d = null; // deps from initLive
let feed = null;
let list = null;
let split = null;

let shown = false; // the view is on show
let shownKey = ""; // the query the lines belong to, or are to belong to
let asked = null; // the last query opened: { query, key, onRefused }
let followed = null; // the one the lines held are of
let find = false; // Find: every line shows; else Filter: the matches alone
let current = 0; // the id of the match stepped to, 0 for none
let wantStep = 0; // a step asked for while the search still ran
let opened = null; // the opened line: { id, rec }, rec once it is in
let away = false; // paused, and the end went out of view

// initLive wires the view. deps:
//   el(tag, cls, text), showError(msg), clearError()
//   post(body, signal): the answer of /api/live
//   fillRecordDetail(container, id): the record's detail; resolves to its answer
//   openView(view, values, opts)
//   column(path): { path, type, visualizer, label }; heading(column, names)
//   widths(): the saved widths by path; saveWidth(path, px): 0 for none
//   openMenu(path, anchor), menuOpen(): the column menu
//   addColumn(path)
//   noun(): what the lines are ("spans")
export function initLive(deps) {
  d = deps;
  feed = createFeed({
    post: d.post,
    format: liveCell,
    changed,
    now: () => performance.now(),
    later: (fn, ms) => {
      const t = setTimeout(fn, ms);
      return () => clearTimeout(t);
    },
    place: () => list.place(),
  });
  list = createList({
    root: $("live-list"),
    line,
    count: () => feed.count,
    stick: () => !feed.paused,
    onScroll,
    onOpen: (row) => {
      const l = feed.buffer.at(feed.index(row));
      if (opened && opened.id === l.id) closeLine();
      else openLine(l.id);
    },
    onSelect: () => pause("selection"),
  });
  split = makeSplit({
    bar: $("live-split"), pane: $("live-main"), container: $("live"),
    storageKey: "loghorn.liveSplit", initial: 0.6, min: 110,
  });
  new ResizeObserver(() => {
    if (opened) split.layout();
  }).observe($("live"));

  for (const b of $("live-mode").children) {
    b.addEventListener("click", () => {
      find = b.dataset.find === "1";
      feed.setFind(find);
      drawStatus();
    });
  }
  $("live-prev").addEventListener("click", () => stepLive(-1));
  $("live-next").addEventListener("click", () => stepLive(1));
  $("live-pause").addEventListener("click", toggle);
  $("live-resume").addEventListener("click", resume);
  $("live-new").addEventListener("click", resume);
  $("live-pane-close").addEventListener("click", closeLine);
  $("live-pane-trace").addEventListener("click", () => {
    const { traceId, spanId } = opened.rec;
    d.openView("trace", { ids: [traceId], op: "=" }, { span: spanId });
  });
  document.addEventListener("keydown", keyed);
  document.addEventListener("copy", copied);
}

// showLive shows the lines of query (without its columns), following. key names
// the query. With back, a return through the history, the same query's lines
// come back as they were left. onRefused(err) takes a query serve refuses and
// reports whether it dealt with it.
export function showLive(query, paths, { key, search, back, onRefused }) {
  const same = back && key === shownKey && feed.status().state !== "stopped";
  shown = true;
  if (same) {
    asked.onRefused = onRefused;
    feed.setColumns(paths);
    searchLive(search);
    feed.onVisible();
  } else {
    shownKey = key;
    asked = { query, key, onRefused };
    closeLine();
    searchLive(search);
    away = false;
    feed.open(query, paths);
  }
  layoutLive();
  drawStatus();
}

// keepLive keeps the lines held, after serve refused query for a filter, and
// returns the filters they were selected by. Lines of another query go on; the
// refused query's own stay stopped as they are. It returns null when query was
// for another place (app, mode, focus), whose lines these are not.
export function keepLive(query) {
  const place = (q) => JSON.stringify({ ...q, filters: null });
  if (!followed || place(followed.query) !== place(query) || !feed.goBack()) return null;
  asked = followed;
  shownKey = followed.key;
  return followed.query.filters;
}

// hideLive stops the requests; the lines and the place stay, paused, for a
// return.
export function hideLive() {
  if (!shown) return;
  shown = false;
  wantStep = 0;
  feed.pause("away");
  feed.close();
}

// liveEvents takes what the page's event stream says, and the tab coming back.
export const liveEvents = {
  data: (v) => feed.onData(v),
  instance: (id) => feed.onInstance(id),
  offline: () => feed.onOffline(),
  visible: () => {
    if (shown) feed.onVisible();
  },
};

// liveBuffer is the lines held, for the benchmark (demo/livebench.mjs).
export const liveBuffer = () => feed.buffer;

// ---- lines ----

function line(row) {
  const i = feed.index(row);
  const l = feed.buffer.at(i);
  if (l.notice !== undefined) return l;
  return {
    cells: l.cells, bad: l.bad,
    hit: find && feed.search.matches(i),
    current: l.id === current || (opened !== null && l.id === opened.id),
  };
}

// changed draws what the feed changed, in the task that changed it: the list
// must hear of rows gone or come above before its next frame.
function changed(what) {
  if (what.shifted) list.shift(what.shifted);
  if (what.replaced) {
    followed = asked;
    current = 0;
    d.clearError();
  }
  if (what.replaced || ((what.rows || what.search) && !feed.paused)) list.toBottom();
  else if (what.rows || what.search) list.refresh();
  if (wantStep && !feed.status().searching) {
    const dir = wantStep;
    wantStep = 0;
    stepLive(dir);
  }
  drawStatus();
  if (what.error && !asked.onRefused(what.error)) d.showError(what.error.message);
}

function pause(why) {
  if (feed.paused) return;
  away = !list.place().atBottom;
  feed.pause(why);
}

function resume() {
  away = false;
  feed.resume();
  list.toBottom();
  drawStatus();
}

const stopped = () => feed.paused || feed.status().state === "stopped";

function toggle() {
  if (stopped()) resume();
  else pause("button");
}

function onScroll({ byUser, atBottom }) {
  if (!shown) return;
  if (!atBottom) away = true;
  if (!byUser) return;
  if (!atBottom) pause("scroll");
  // A drag that selects down to the end scrolls too: its lines must stay.
  else if (feed.paused && away && !list.selected()) resume();
}

// ---- columns ----

let chPx = 0;

// charPx is a character's width in the list's font.
function charPx() {
  if (!chPx) {
    const probe = d.el("span", "", "0".repeat(100));
    probe.style.cssText = "position:absolute;visibility:hidden;white-space:pre;font:12px var(--mono)";
    document.body.append(probe);
    chPx = probe.getBoundingClientRect().width / 100;
    probe.remove();
  }
  return chPx;
}

// setLiveColumns shows other columns, without moving the place.
export function setLiveColumns(paths) {
  feed.setColumns(paths);
  layoutLive();
  drawFields();
}

// layoutLive gives the columns their widths, headings and classes.
export function layoutLive() {
  const paths = feed.buffer.columns;
  const names = headings(paths);
  const saved = d.widths();
  const cols = paths.map((path) => {
    const c = d.column(path);
    const label = d.heading(c, names);
    return {
      path, label,
      title: path + " : " + c.type,
      width: saved[path] || Math.ceil(columnChars(c, label) * charPx()) + 17, // 16px of padding
      cls: c.visualizer === "severity" ? sevClass : null,
    };
  });
  list.setColumns(cols);
  for (const [i, th] of Array.from($("live-list").querySelectorAll(".ll-th")).entries()) {
    const { path, title } = cols[i];
    th.title = title;
    th.tabIndex = 0;
    th.setAttribute("role", "button");
    th.setAttribute("aria-haspopup", "true");
    const menu = () => d.openMenu(path, th);
    th.addEventListener("click", menu);
    th.addEventListener("keydown", (e) => {
      if (e.key !== "Enter" && e.key !== " ") return;
      e.preventDefault();
      menu();
    });
    th.append(grip(th, path, i));
  }
}

// sevClass is the colour of a severity's text; a number came as one.
const sevClass = (text) => "sev-" + severityClass(/^\d+$/.test(text) ? Number(text) : text);

function grip(th, path, i) {
  const g = d.el("span", "col-resize");
  g.title = "drag to resize · double-click for the default width";
  g.addEventListener("click", (e) => e.stopPropagation()); // not the heading's menu
  g.addEventListener("dblclick", () => d.saveWidth(path, 0));
  g.addEventListener("pointerdown", (e) => {
    if (e.button !== 0) return;
    e.preventDefault();
    const from = th.offsetWidth;
    let width = from;
    g.setPointerCapture(e.pointerId);
    document.body.classList.add("resizing");
    const move = (ev) => {
      width = Math.max(MIN_COL, Math.round(from + ev.clientX - e.clientX));
      th.style.width = width + "px";
      // The rows drawn follow the drag; its end lays out all of them.
      for (const c of $("live-list").querySelectorAll(".ll-cell:nth-child(" + (i + 1) + ")")) c.style.width = width + "px";
    };
    g.addEventListener("pointermove", move);
    // Also after a cancelled drag.
    g.addEventListener("lostpointercapture", () => {
      g.removeEventListener("pointermove", move);
      document.body.classList.remove("resizing");
      if (width === from) return;
      d.saveWidth(path, width);
      layoutLive();
    }, { once: true });
  });
  return g;
}

// reformatLive writes path's cells again, after its format changed: the page
// holds only text, so they come from serve once more. The place stays.
export function reformatLive(path) {
  const paths = feed.buffer.columns;
  if (paths.includes(path)) {
    feed.setColumns(paths.filter((p) => p !== path));
    feed.setColumns(paths);
  }
  layoutLive();
}

// liveValues is path's text in each line on show.
export function liveValues(path) {
  const c = feed.buffer.columns.indexOf(path);
  const out = [];
  for (let row = 0; c >= 0 && row < feed.count; row++) {
    const l = feed.buffer.at(feed.index(row));
    if (l.notice === undefined) out.push(l.cells[c]);
  }
  return out;
}

// ---- search ----

export function searchLive(text) {
  current = wantStep = 0;
  feed.setSearch(text);
  list.refresh();
  drawStatus();
}

// stepLive goes to the match after (1) or before (-1) the one on show, else
// after or before the lines on show.
export function stepLive(dir) {
  if (feed.status().searching) {
    wantStep = dir;
    return;
  }
  const { search, buffer } = feed;
  if (!search.count) return;
  pause("match");
  let from = current ? buffer.indexOf(current) : -1;
  if (from < 0) {
    const { first, last } = list.place();
    from = dir > 0 ? feed.index(first) - 1 : feed.index(last) + 1;
  }
  const i = search.next(from, dir);
  current = buffer.at(i).id;
  list.reveal(feed.rowOf(i));
  list.refresh();
  drawStatus();
}

// ---- status ----

const num = (n) => n.toLocaleString();
const many = (n, one, more) => num(n) + " " + (n === 1 ? one : more);

const STATES = {
  live: "● LIVE", loading: "● LIVE", paused: "❚❚ PAUSED", reconnecting: "○ RECONNECTING", stopped: "■ STOPPED",
};

function set(id, text) {
  const e = $(id);
  if (e.textContent !== text) e.textContent = text;
}

function drawStatus() {
  const s = feed.status();
  const still = stopped();
  $("live").dataset.state = s.state;
  set("live-state", STATES[s.state]);
  const info = [];
  if (s.state === "loading") info.push("loading…");
  if (s.state === "live") info.push(num(s.perSecond) + (s.perSecond === 1 ? " line/s" : " lines/s"));
  if (s.state === "reconnecting" && s.error) info.push(s.error);
  if (s.stale) info.push("serve restarted; resume to load the lines again");
  info.push(many(s.held, "line", "lines") + " held");
  if (s.backfilling && s.state !== "loading") info.push("loading older lines…");
  if (s.filling) info.push("loading " + s.filling + "…");
  set("live-info", info.join("   "));
  $("live-new").hidden = !s.waiting;
  set("live-new", "▼ " + num(s.waiting) + (s.waitingCapped ? "+" : "") + (s.waiting === 1 ? " new line" : " new lines"));
  $("live-resume").hidden = !still;
  set("live-pause", still ? "▶ Resume" : "❚❚ Pause");

  const text = feed.text;
  for (const b of $("live-mode").children) {
    const on = (b.dataset.find === "1") === find;
    b.classList.toggle("active", on);
    b.setAttribute("aria-pressed", String(on));
  }
  $("live-prev").disabled = $("live-next").disabled = !s.matches && !s.searching;
  set("live-count", !text ? "" : s.filling ? "searching, loading " + s.filling + "…" : s.searching ? "searching…" : matchText(s));

  const empty = feed.count > 0 || s.state === "loading" ? "" : text && s.held && !s.searching ? "No line matches."
    : !s.held && (s.state === "live" || s.state === "paused") && !s.backfilling ? "No " + d.noun() + " yet; new ones show here as they arrive." : "";
  $("live-empty").hidden = !empty;
  set("live-empty", empty);
}

function matchText(s) {
  const i = current ? feed.buffer.indexOf(current) : -1;
  const at = i >= 0 ? num(feed.search.before(i) + 1) + " of " : "";
  return at + many(s.matches, "match", "matches") + " in " + many(s.held, "line", "lines");
}

// ---- the opened line ----

// openLine shows record id in the pane below the list. The pane never changes a
// row's height, and the list keeps its top.
async function openLine(id) {
  pause("line");
  const line = (opened = { id, rec: null });
  const was = $("live-pane").hidden;
  $("live-pane").hidden = $("live-split").hidden = false;
  $("live").classList.add("open");
  $("live-pane-trace").hidden = true;
  if (was) split.layout();
  const box = d.el("div", "detail", "loading…");
  $("live-pane-body").replaceChildren(box);
  $("live-pane-body").scrollTop = 0;
  list.refresh();
  // The list learns its new height in the next frame.
  requestAnimationFrame(() => requestAnimationFrame(() => {
    if (opened !== line) return;
    const i = feed.buffer.indexOf(id);
    if (i >= 0) list.reveal(feed.rowOf(i));
    if (!list.place().atBottom) away = true;
  }));
  if (feed.status().stale) {
    box.textContent = "serve restarted, and may have given this line's number to another record. Resume to load the lines again.";
    return;
  }
  const rec = await d.fillRecordDetail(box, id);
  if (opened !== line || !rec) return;
  line.rec = rec;
  $("live-pane-trace").hidden = !rec.traceId;
  box.prepend(d.el("div", "live-fields"));
  drawFields();
}

function closeLine() {
  if (!opened) return;
  opened = null;
  $("live-pane").hidden = $("live-split").hidden = true;
  $("live").classList.remove("open");
  $("live-pane-body").replaceChildren();
  list.refresh();
}

// drawFields lists the opened record's fields, each a button that adds it as a
// column; the resource's, which are many and the same on every line, come last.
function drawFields() {
  const box = $("live-pane-body").querySelector(".live-fields");
  if (!box || !opened || !opened.rec) return;
  const held = feed.buffer.columns;
  const late = (p) => p.startsWith("otel.resource.");
  const fields = opened.rec.fields || [];
  box.replaceChildren(d.el("span", "muted", "add as column"),
    ...fields.filter((p) => !late(p)).concat(fields.filter(late)).map((path) => {
      const has = held.includes(path);
      const b = d.el("button", "live-field", (has ? "✓ " : "+ ") + path);
      b.type = "button";
      b.disabled = has;
      b.title = has ? path + " is a column" : "add " + path + " as a column";
      b.addEventListener("click", () => d.addColumn(path));
      return b;
    }));
}

// ---- keys and copying ----

const CONTROL = "input, textarea, select, button, summary, a, [role=button], [contenteditable]";
const TEXT_BOX = "input, textarea, select, [contenteditable]";

function keyed(e) {
  if (!shown || e.defaultPrevented || e.isComposing || e.metaKey || e.ctrlKey || e.altKey || e.shiftKey) return;
  if (document.querySelector("dialog[open]")) return;
  const t = e.target instanceof Element ? e.target : document.body;
  if (e.key === " " && !t.closest(CONTROL)) {
    e.preventDefault(); // it would scroll
    if (!e.repeat) toggle();
  } else if (e.key === "End" && !t.closest(TEXT_BOX) && !t.closest("#live-pane, #sidebar")) {
    e.preventDefault();
    resume();
  } else if (e.key === "Escape" && opened && !t.closest(TEXT_BOX) && !d.menuOpen()) closeLine();
}

// copied puts the selected lines on the clipboard, one line per record with
// tabs between the cells. The DOM holds only some of them.
function copied(e) {
  if (!shown) return;
  const s = list.selected();
  if (!s) return;
  let text;
  if (s.first === s.last) {
    // Part of one line: as selected.
    text = document.getSelection().toString().replace(/\n+$/, "").replace(/\n+/g, "\t");
  } else {
    const lines = [];
    for (let row = s.first; row <= s.last; row++) {
      const l = feed.buffer.at(feed.index(row));
      if (l && l.notice === undefined) lines.push(l.cells.join("\t"));
    }
    text = lines.join("\n");
  }
  e.clipboardData.setData("text/plain", text);
  e.preventDefault();
}
