// loghorn web query view. Every piece of log data reaches the DOM through
// textContent or attributes, never innerHTML.

import { drawGraph } from "./graph.js";
import { renderHeatmap, cellTime, bandLabel } from "./heatmap.js";
import { makeSplit } from "./split.js";
import { carryValues, filterWords, opLabel, takesMany, withPending } from "./filterrow.js";
import { followTraceURL, hideTraces, initTrace, showTraces, traceParts, urlSpanFocus } from "./trace.js";
import { MAX_IDS, badPrefix, mayRunSQL, normTrace, parseIds, ranSQLState, seedTrace, sqlFromQ } from "./viewstate.js";
import { copyButton, copyTableBar, copyText } from "./copy.js";
import { makeTabUse } from "./tabuse.js";
import { ALL_APPS, ALL_APPS_LABEL, DEFAULT_FAV, appLabel, askedApp, canHide, exactRange, fieldBox, fillOn, firstChoice, headings, isModified, isOriginal, ORIGINAL, pickedPath, listMove, liveFrom, liveStart, noFormatWhy, normalizeFav, normFilters, pageQuery, pinAt, pinEdit, removeColumn, shareText, splitColumns, stable, stableAdaptive, storeEmpty, timeSet, unhide, withToggles } from "./columns.js";
import { asText, cellString, formatDuration, localTime, pad, rowSeverity, severityClass, severityName, toDate } from "./celltext.js";
import { DEFAULT_LIMIT, MAX_ROWS, defaultLimit, isReading, olderRequest, orderChoices, shownRequest as shownRowsRequest } from "./reading.js";
import { BUCKETS, CHARTS, defaultQuery, formatPageURL, isAgo, parsePageURL, withRange } from "./pageurl.js";
import { hideAggregate, initAggregate, showAggregate } from "./agg.js";
import { hideSQL, initSQLView, showSQL } from "./sqlview.js";
import { hideLive, initLive, keepLive, layoutLive, liveEvents, liveValues, reformatLive, searchLive, setLiveColumns, showLive, stepLive } from "./live.js";
import { KEYS, lastPlace, memory, opened } from "./lastused.js";
import { tabWidths } from "./widths.js";
import { isBranchPath } from "./branches.js";
import { placeUnder } from "./branchrow.js";
import { adoptDefault, adoptEnv, applyBranchPick, appliedBranch, branchCarried, branchSettled, clearBranch, currentBranch, emptyText, focus, focusFromPage, focusJSON, focusKey, focusParts, fullTitle, hasFocus, initFocus, loadBranches, loadEnvs, pickBranch, rememberEnv, renderBranches, renderEnvs, setFocusFromURL, shortLocal, shownBranch, syncBranchRow, useFocusFor } from "./focus.js";

const $ = (id) => document.getElementById(id);

const DEFAULT_FROM = "all";

// state is the query, in the server's Query JSON shape.
export const state = {
  source: "otel", // the mode: "otel" (Spans, the default) or "log" (Logs)
  app: "", // the app key, "*" for all; "" until loadSession chooses one
  range: { from: DEFAULT_FROM, to: "now" },
  filters: [],
  search: "",
  columns: [],
  hide: [], // paths the interval never adds (a removed column)
  liveColumns: null, // the Live view's columns, its own list; null until it is first entered
  sort: { field: "", desc: true },
  limit: 0,
  view: "samples",
  groupBy: [],
  aggregates: [],
  plot: { op: "count" },
  order: { op: "count" },
  chart: "line",
  top: 10,
  bucket: "auto",
  // trace is the Trace view's fixed row, { ids, op }: in the URL only while
  // the view is trace, kept in memory across other views.
  trace: { ids: [], op: "=" },
  // sql is the SQL view's query, { text, title, base, chart }, or null: like
  // trace, in the URL only while its view is on show.
  sql: null,
};

const VIEWS = ["live", "samples", "table", "graph", "heatmap", "trace", "aggregate", "sql"];
// ownView: a view in place of the results (no search bar, no favorite).
const ownView = (v) => v === "trace" || v === "aggregate" || v === "sql";
const inLive = () => state.view === "live";
// fixedFilters: a view of its own values, whose fixed rows (viewRows) stand
// in Filters for the query's filter rows. Aggregate reads the query's rows.
const fixedFilters = (v) => v === "trace";
const SOURCES = ["otel", "log"];
const DEFAULT_TOP = 10;
const TOPS = [5, 10, 20, 50, 100, 500, 1000];
const MAX_GRAPH_TOP = 50; // the server draws at most this many series

// stackable: only metrics that add up across groups can be stacked; a stack
// of averages or percentiles has a meaningless total.
const stackable = (plot) => !plot || plot.op === "count" || plot.op === "sum";

let session = null;
let favs = []; // last /api/favorites answer: the favorites of the mode and app, counted, in server order
let apps = []; // [{key, count}] of every app in the interval
// openFav is the favorite the state was opened from: {scope, app, id, view};
// app is "" for a global one, and view is the view on show when it opened
// (a favorite naming no view keeps it, so "modified" compares against it).
let openFav = null;
let hiddenOpen = false; // the favorites list's Hidden is expanded

const SIDEBAR_KEY = "loghorn.sidebar"; // localStorage: "closed" when the controls are hidden
// lastResult is the last Samples result. It stays set while Table or Graph is
// on show: check shownView before taking it for what is on screen.
let lastResult = null;
let lastResultKey = ""; // the resultKey() lastResult belongs to
let urlFocus = null; // the page URL's focus, until the app takes it (see syncFocusApp)
let urlApp = ""; // the app of the last place, when the URL asks for it, until chooseApp takes it
let urlFav = null; // the page URL's favorite, until the app is known (see syncFocusApp)
let schemaData = null; // {schema, ops} of the mode and app

// el builds an element; text, when given, is set with textContent.
function el(tag, cls, text) {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text !== undefined) e.textContent = text;
  return e;
}

function showError(msg) {
  const b = $("error");
  b.textContent = msg;
  b.hidden = false;
}

// urlNotice is the message on the parts of the page URL that couldn't be read,
// or on a view that is no longer on offer,
// {text, ran}: it stays up through its first run (ran), whose queries clear
// the banner as they succeed. The next run drops it (runQuery).
let urlNotice = null;

function clearError() {
  if (urlNotice) {
    showError(urlNotice.text);
    return;
  }
  $("error").hidden = true;
  $("error").textContent = "";
}

// The page shows a wait cursor while a server call is out (favorite, app
// and view changes, queries, traces). It appears after BUSY_DELAY_MS so a
// quick call doesn't flicker, and clears only after the caller has drawn the
// answer: the count drops in a later task, behind the caller's continuation.
const BUSY_DELAY_MS = 150;
let busyCount = 0;
let busyTimer = 0;

function busyStart() {
  if (busyCount++ === 0) busyTimer = setTimeout(() => document.documentElement.classList.add("busy"), BUSY_DELAY_MS);
}

function busyEnd() {
  setTimeout(() => {
    if (--busyCount > 0) return;
    clearTimeout(busyTimer);
    document.documentElement.classList.remove("busy");
  }, 0);
}

async function api(method, path, body, { signal } = {}) {
  busyStart();
  try {
    return await apiCall(method, path, body, signal);
  } finally {
    busyEnd();
  }
}

async function apiCall(method, path, body, signal) {
  const opts = { method, headers: {}, signal };
  if (body !== undefined) {
    opts.headers["Content-Type"] = "application/json";
    opts.body = JSON.stringify(body);
  }
  const resp = await fetch(path, opts);
  noteInstance(resp.headers.get("X-Loghorn-Instance"));
  let data = null;
  try {
    data = await resp.json();
  } catch {
    // fall through with null
  }
  if (!resp.ok) {
    const msg = data && data.error ? data.error : resp.status + " " + resp.statusText;
    // /api/query echoes the request on any error: the banner shows it, so a
    // failure (an engine 500 above all) can be reported and replayed.
    let echo = "";
    if (data && data.query !== undefined) {
      echo = "\n\nquery: " + (typeof data.query === "string" ? data.query : JSON.stringify(data.query));
    }
    const err = new Error(method + " " + path + ": " + msg + echo);
    err.status = resp.status;
    err.detail = msg;
    err.data = data; // a refused filter's place (/api/query): filter, alt
    throw err;
  }
  return data;
}

// ---- visualizers ----

// URL_RE finds http(s) URLs; it stops at whitespace and at characters that
// cannot belong to a URL in prose or markup.
const URL_RE = /https?:\/\/[^\s<>"'`]+/g;
const URL_TRAIL = /[).,\]\u201d;:!?]+$/;

// safeURL returns href when it parses as an http(s) URL, else "".
function safeURL(href) {
  try {
    const u = new URL(href);
    return u.protocol === "http:" || u.protocol === "https:" ? u.href : "";
  } catch {
    return "";
  }
}

function linkNode(href, shown) {
  const a = el("a", "", shown);
  a.href = href;
  a.target = "_blank";
  a.rel = "noopener noreferrer";
  a.addEventListener("click", (e) => e.stopPropagation());
  return a;
}

// linkify returns a <span> of text nodes and <a>s for the http(s) URLs in
// text. With max, only the first max characters are shown (ending in an
// ellipsis, full text in the title); a clipped URL still links to its full
// address. Log data only ever reaches the DOM as text or as an href that
// safeURL accepted.
export function linkify(text, max) {
  const out = el("span");
  let budget = max === undefined ? Infinity : max;
  const clip = max !== undefined && text.length > max;
  if (clip) budget = max - 1;
  const add = (node, len) => {
    if (budget <= 0) return;
    out.append(node);
    budget -= len;
  };
  const piece = (str, href) => {
    if (budget <= 0) return;
    const shown = str.length > budget ? str.slice(0, budget) : str;
    add(href ? linkNode(href, shown) : document.createTextNode(shown), shown.length);
  };
  let pos = 0;
  for (const m of text.matchAll(URL_RE)) {
    const url = m[0].replace(URL_TRAIL, "");
    const href = url ? safeURL(url) : "";
    if (!href) continue;
    piece(text.slice(pos, m.index));
    piece(url, href);
    pos = m.index + url.length;
  }
  piece(text.slice(pos));
  if (clip) {
    out.append(document.createTextNode("…"));
    out.title = text;
    out.dataset.full = text;
  }
  return out;
}

// sqlSpan renders SQL colour tokens ({c: class, t: text}) as a <span>, each
// classed token in a span of class sql-<c>. With max, it clips like linkify:
// the first max characters, an ellipsis, and the full text as the title.
export function sqlSpan(tokens, text, max) {
  const out = el("span", "sql");
  const clip = max !== undefined && text.length > max;
  let budget = clip ? max - 1 : Infinity;
  for (const tk of tokens) {
    if (budget <= 0) break;
    const t = tk.t.length > budget ? tk.t.slice(0, budget) : tk.t;
    budget -= t.length;
    out.append(tk.c ? el("span", "sql-" + tk.c, t) : document.createTextNode(t));
  }
  if (clip) {
    out.append(document.createTextNode("…"));
    out.title = text;
    out.dataset.full = text;
  }
  return out;
}

// WRAP_MAX is the cell clip for a column set to wrap: wrapping is for
// reading long values, but one huge value should not fill the page.
const WRAP_MAX = 2000;

function truncated(s, n) {
  return linkify(s, n);
}

// visualize renders one result cell ({v, bad}) of a column ({path, type,
// visualizer, ...}) as a DOM node. sev is the severity number that colors a
// level, 0 for none.
export function visualize(cell, column, sev = 0) {
  const v = cell ? cell.v : undefined;
  if (cell && cell.bad) {
    const e = el("span", "bad", cellString(v, column, true));
    e.title = "doesn't match type " + column.type;
    return e;
  }
  if (v === null || v === undefined) return el("span");
  const wrap = !!(fieldByPath(column.path) || {}).wrap;
  const clip = (n) => (wrap ? WRAP_MAX : n);
  const text = cellString(v, column);
  switch (column.visualizer) {
    case "local-time": {
      const d = toDate(v);
      const e = el("span", "", text);
      if (d && !isNaN(d.getTime())) e.title = d.toISOString();
      return e;
    }
    case "duration":
    case "plain":
    case "number":
      return el("span", "", text);
    case "link": {
      const href = /^https?:\/\//.test(text) ? safeURL(text) : "";
      if (!href) return truncated(text, clip(120));
      const n = clip(120);
      const a = linkNode(href, text.length > n ? text.slice(0, n - 1) + "…" : text);
      if (text.length > n) {
        a.title = text;
        a.dataset.full = text;
      }
      return a;
    }
    case "severity":
      return el("span", "sev sev-" + severityClass(v, sev), text);
    case "json":
      // The server sends JSON cells as text; never re-parse it, because
      // JSON.parse rounds integers above 2^53.
      return truncated(text, clip(80));
    case "multiline":
      if (!wrap) return firstLine(text);
      return truncated(text, WRAP_MAX);
    case "sql":
      if (cell && Array.isArray(cell.sql)) return sqlSpan(cell.sql, text, clip(120));
    // falls through: a value the server did not colour shows as raw
    case "raw":
    default:
      return truncated(text, clip(120));
  }
}

// firstLine shows the first non-blank line of multi-line text, clipped, and a
// badge with the number of lines after it; the row's detail holds the whole
// text.
function firstLine(text) {
  const lines = text.replace(/\s+$/, "").split(/\r?\n/);
  let i = lines.findIndex((l) => l.trim() !== "");
  if (i < 0) i = 0;
  const out = el("span");
  out.append(truncated(lines[i], 120));
  const more = lines.length - 1 - i;
  if (more > 0) {
    const b = el("span", "ml-more", "+" + more + (more === 1 ? " line" : " lines"));
    b.title = "open the row to see all " + lines.length + " lines";
    out.append(b);
  }
  return out;
}

// ---- URL state ----

// resultKey identifies what a result and a schema belong to: the app, the
// mode and the focus.
function resultKey() {
  return state.app + "|" + state.source + "|" + focusKey();
}

// appParam is the &app= query parameter of the selected app.
function appParam() {
  return "&app=" + encodeURIComponent(askedApp(state.app));
}

// withApp appends the selected app to an endpoint path.
function withApp(path) {
  return path.includes("?") ? path + appParam() : path + "?" + appParam().slice(1);
}

// schemaURL is the schema endpoint for one source of the selected app.
function schemaURL(source) {
  return "/api/schema?source=" + encodeURIComponent(source) + appParam();
}

// favValue is the URL's fav of the open favorite: global:<id>, app:<id> for
// the selected app, or under All app:<app>:<id>; "" when none is open.
function favValue() {
  if (!openFav) return "";
  if (openFav.scope === "app" && askedApp(state.app) === ALL_APPS) return "app:" + openFav.app + ":" + openFav.id;
  return openFav.scope + ":" + openFav.id;
}

// withView stamps ref (parseFav's) with the view on show, the view a
// favorite naming none opened in (see openFav; Trace, Aggregate and SQL,
// views of their own values, read as Samples); null stays null.
function withView(ref) {
  return ref ? Object.assign(ref, { view: ownView(state.view) ? "samples" : state.view }) : null;
}

// parseFav reads a fav= URL value. An app's key may contain ":", an id
// never does: the id follows the last ":", the app sits between the first
// and the last.
function parseFav(v) {
  if (typeof v !== "string") return null;
  const i = v.indexOf(":");
  const j = v.lastIndexOf(":");
  if (i < 0) return null;
  const scope = v.slice(0, i);
  const id = v.slice(j + 1);
  if (!id || (scope !== "app" && scope !== "global")) return null;
  if (scope === "global") return i === j ? { scope, app: "", id } : null;
  if (i === j && askedApp(state.app) === ALL_APPS) return null; // under All an app ref names its app
  return { scope, app: i === j ? state.app : v.slice(i + 1, j), id };
}

// stateQ is the state as rememberState keeps it, for applyQuery to read back;
// it is never part of a URL.
function stateQ() {
  // Columns are written as they are: empty means "inferred over the
  // interval".
  const full = Object.assign({}, state);
  // A missing source means otel (Spans), so only log is written.
  if (full.source === "otel") delete full.source;
  if (!full.app) delete full.app;
  // A view's own values go only with that view; in memory they stay.
  if (full.view !== "trace") delete full.trace;
  if (full.view !== "sql" || !full.sql) delete full.sql;
  return JSON.stringify(full);
}

// currentPage is the page the state shows, for formatPageURL.
function currentPage() {
  return { app: state.app, query: pageQuery(state), fav: favValue(), ...focusParts(), ...traceParts() };
}

// pageURL is the page URL of the state.
function pageURL() {
  return formatPageURL(currentPage());
}

// saveURL writes the state into the URL and remembers it. The URL waits while
// no app is chosen, while openDefault is replacing the state, and while a
// branch carried to another place isn't known to exist there: the run that
// waits for that (runResultsIn) writes it then. Any new reason to skip the
// write needs a write where that reason ends without its effect too
// (superseded, failed), or the URL stays on the page left.
function saveURL() {
  dropSaveSoon();
  if (state.app && !replacing() && !branchCarried()) {
    const url = pageURL();
    // history.state marks an entry the Trace view pushed (a focus); keep it.
    if (location.pathname + location.search !== url) history.replaceState(history.state, "", url);
  }
  rememberState();
}

// saveSoon is saveURL for typing in Live's search, which runs at every key: a
// browser refuses a page that changes its URL too often. Whatever moves to
// another entry must save first (pushEntry) or drop it (dropRuns).
let saveTimer = 0;

function saveSoon() {
  dropSaveSoon();
  saveTimer = setTimeout(() => {
    saveURL();
    syncFavHead();
  }, 400);
}

function dropSaveSoon() {
  clearTimeout(saveTimer);
  saveTimer = 0;
}

// savePending makes a save still waiting now, for the entry about to be left.
function savePending() {
  if (saveTimer) saveURL();
}

// pushEntry adds a history entry; the next saveURL writes the new URL into it.
function pushEntry() {
  savePending();
  history.pushState(null, "", location.href);
}

// ---- remembered state ----

// restoredFav is the favorite a restoreState named, until the next list
// load checks that it is still listed (a deleted one closes; the query
// stays).
let restoredFav = null;

// rememberState keeps, for this tab and this browser (lastused.js), the place
// (app, mode, source), its environment and its query, so that the next load,
// or a switch of app, source or mode (App / Tests), can return to them.
// Nothing is written before the app is chosen and has taken the URL's focus
// (its mode), or while openDefault is replacing the state.
function rememberState() {
  if (!state.app || urlFocus || replacing()) return;
  const { app, source } = state;
  memory.set(KEYS.place, JSON.stringify({ app, tests: focus.tests, source }));
  rememberEnv(app);
  memory.set(KEYS.state(app, source, focus.tests), JSON.stringify({ q: stateQ(), fav: favValue() }));
}

// readState reads the remembered state of app and source in the page's mode:
// {q, fav}, or null when there is none or it is unreadable (no banner: the default
// opens instead).
function readState(app, source, tests = focus.tests) {
  try {
    const e = JSON.parse(memory.get(KEYS.state(app, source, tests)) || "null");
    const q = e && (typeof e.q === "string" ? JSON.parse(e.q) : e.q);
    if (!q || typeof q !== "object" || Array.isArray(q)) return null;
    return { q, fav: typeof e.fav === "string" ? e.fav : "" };
  } catch {
    return null;
  }
}

// restoring counts the restoreState calls whose query has yet to run.
let restoring = 0;

// restoreState applies the state remembered for app (the selected one) and
// source through switchMode, so a newer selection drops its loads. It
// resolves false when nothing readable is remembered (nothing changed), else
// true once the query ran or a newer selection took over.
async function restoreState(app, source) {
  if (!app) return false;
  const e = readState(app, source);
  if (!e) return false;
  restoring++;
  const loaded = switchMode(source, Object.assign({}, e.q, { source })).finally(() => restoring--);
  openFav = withView(parseFav(e.fav));
  restoredFav = openFav;
  renderFavList();
  if (!(await loaded)) return true; // a newer selection took over
  rebuildExplore();
  await runQuery();
  return true;
}

// columnsOf is the place (placeKey) state's lists of columns belong to.
let columnsOf = "";

const placeKey = (app, source) => [app, source, urlFocus ? urlFocus.tests : focus.tests].join("|");

// keptColumns is what app and source have for the list a query leaves out
// (splitColumns): the state's when it is of that place, else the remembered
// one, so that opening a Live URL doesn't clear the other views' columns.
function keptColumns(app, source) {
  if (columnsOf === placeKey(app, source)) return state;
  const e = app ? readState(app, source, urlFocus ? urlFocus.tests : focus.tests) : null;
  return e && e.q;
}

// applyQuery replaces state with q (from the URL, a favorite or stateQ),
// filling in defaults for anything missing. app is the one q is for when q
// doesn't name it.
function applyQuery(q, app = "") {
  if (!q || typeof q !== "object") return;
  onShow = null;
  // A q without trace (any other view's) keeps the Trace view's row in
  // memory.
  if (q.trace !== undefined) state.trace = normTrace(q.trace);
  // Nor does another view's q hold SQL; the SQL view's own may hold none.
  if (q.view === "sql" || q.sql !== undefined) state.sql = sqlFromQ(q.sql);
  state.source = SOURCES.includes(q.source) ? q.source : "otel";
  state.app = typeof q.app === "string" ? q.app : "";
  state.search = typeof q.search === "string" ? q.search : "";
  state.range = Object.assign({ from: DEFAULT_FROM, to: "now" }, q.range || {});
  state.range.from = liveFrom(state.range.from);
  state.sort = Object.assign({ field: "", desc: true }, q.sort || {});
  state.filters = normFilters(q.filters);
  state.view = VIEWS.includes(q.view) && !(q.view === "live" && noLive()) ? q.view : "samples";
  if ((state.view === "heatmap" || state.view === "aggregate") && state.source !== "otel") state.view = "samples"; // logs have no durations or root spans
  const place = placeKey(state.app || app, state.source);
  Object.assign(state, splitColumns(q, state.view, keptColumns(state.app || app, state.source)));
  if (state.fill === undefined) delete state.fill; // on exactly when nothing is pinned
  columnsOf = place;
  state.groupBy = Array.isArray(q.groupBy) ? q.groupBy : [];
  state.aggregates = Array.isArray(q.aggregates) ? q.aggregates : [];
  state.plot = q.plot && typeof q.plot === "object" && q.plot.op ? q.plot : { op: "count" };
  state.order = q.order && typeof q.order === "object" && q.order.op ? q.order : { op: "count" };
  state.bucket = typeof q.bucket === "string" && q.bucket ? q.bucket : "auto";
  state.chart = CHARTS.includes(q.chart) ? q.chart : "line";
  state.top = Number.isInteger(q.top) && q.top > 0 ? q.top : DEFAULT_TOP;
  state.limit = validLimit(q.limit) ? q.limit : 0;
  applyCarry();
}

// carry is the view kept while the state is replaced by a switch of app or mode
// (App / Tests), { view, trace }: Trace with its row, since a trace shows both
// modes and every app, or Live, which goes on with the new place's records
// (applyCarry); null when nothing is carried.
let carry = null;

function applyCarry() {
  if (!carry) return;
  state.view = carry.view;
  if (carry.trace) state.trace = carry.trace;
}

// keepingView runs fn, a switch of app or mode, keeping the Trace view and its
// IDs, or the Live view, through it when it is on show.
async function keepingView(fn) {
  const { view, trace } = state;
  if (view !== "trace" && view !== "live") return fn();
  const mine = view === "trace" ? { view, trace: { ...trace, ids: trace.ids.slice() } } : { view };
  carry = mine;
  try {
    return await fn();
  } finally {
    if (carry === mine) carry = null;
  }
}

// readLocation is the page the address bar names. The parts of it that can't
// be read are at their defaults, and the error banner names them (urlNotice).
function readLocation() {
  const { page, errors } = parsePageURL(location.pathname, location.search) ||
    { page: { last: true }, errors: ["can't read the path of the URL"] };
  urlNotice = errors.length ? { text: errors.join("; "), ran: false } : null;
  if (urlNotice) showError(urlNotice.text);
  return page;
}

// opensLast: a page that asks for the last query (/, or /app or /tests with
// nothing else). Any other is complete: what it leaves out is at its default.
const opensLast = (page) => page.last || (!page.app && page.bare);

// pageFav is the favorite a complete page names, the default built-in when it
// names none; null for none open. The page's app and view must be in the
// state already.
function pageFav(page) {
  return withView(parseFav(page.fav ?? "global:" + DEFAULT_FAV[page.query.source]));
}

// enterLast puts the page at the last place, for a page that opensLast: its
// source, its mode unless the URL gives one, and its app, which chooseApp
// takes. The query is a placeholder until start restores the remembered one.
function enterLast(page) {
  const place = lastPlace(memory);
  urlApp = place.app;
  urlFocus = { tests: page.last ? place.tests : page.tests, constraints: {} };
  applyQuery(defaultQuery(place.source));
}

// loadURL reads the page URL into the state, as far as it goes: the focus and
// the favorite wait for the app (syncFocusApp). It returns the page, for start.
function loadURL() {
  const page = readLocation();
  if (opensLast(page)) {
    enterLast(page);
  } else {
    urlFocus = focusFromPage(page);
    applyQuery({ ...page.query, app: page.app });
    urlFav = page;
  }
  return page;
}

// ---- query bar ----

// localInputValue formats a time for a datetime-local input.
function localInputValue(iso) {
  const d = new Date(iso);
  if (isNaN(d.getTime())) return "";
  return d.getFullYear() + "-" + pad(d.getMonth() + 1) + "-" + pad(d.getDate()) + "T" +
    pad(d.getHours()) + ":" + pad(d.getMinutes()) + ":" + pad(d.getSeconds()) + "." + pad(d.getMilliseconds(), 3);
}

function syncRangeControl(which, value, presets) {
  const sel = $(which);
  const custom = $(which + "-custom");
  const ago = $(which + "-ago");
  if (ago) ago.hidden = true;
  if (presets.includes(value)) {
    sel.value = value;
    custom.hidden = true;
  } else if (ago && isAgo(value)) {
    sel.value = "ago";
    custom.hidden = true;
    ago.hidden = false;
    ago.value = value;
    ago.classList.remove("bad-input");
  } else {
    sel.value = "custom";
    custom.hidden = false;
    custom.value = localInputValue(value);
  }
}

const FROM_PRESETS = ["15m", "1h", "24h", "all"];
const TO_PRESETS = ["now"];

// syncBranchStart enables From's "since this branch began" when the applied
// branch has a first record, and names the branch and time in its title.
function syncBranchStart() {
  const opt = document.querySelector('#from option[value="branch"]');
  const b = currentBranch();
  const first = b ? timeSet(b.first) : "";
  opt.disabled = !first;
  opt.title = first ? b.value + ", first record " + first : "choose a branch first";
}

function syncBar() {
  syncBranchStart();
  syncMode();
  renderApps();
  renderFavList();
  syncRangeControl("from", state.range.from || DEFAULT_FROM, FROM_PRESETS);
  syncRangeControl("to", state.range.to || "now", TO_PRESETS);
  $("search").value = state.search;
}

function rangeChanged(which) {
  const sel = $(which);
  const custom = $(which + "-custom");
  const ago = $(which + "-ago");
  if (ago) ago.hidden = sel.value !== "ago";
  if (sel.value === "ago") {
    custom.hidden = true;
    if (!ago.value) ago.value = "1d";
    ago.focus();
    ago.select();
    agoChanged(which);
    return;
  }
  if (which === "from" && sel.value === "branch") {
    const b = currentBranch();
    const first = b ? timeSet(b.first) : "";
    if (first) {
      state.range.from = first;
      syncRangeControl("from", first, FROM_PRESETS);
      markPending(true);
    } else {
      syncRangeControl("from", state.range.from || DEFAULT_FROM, FROM_PRESETS);
    }
    return;
  }
  if (sel.value !== "custom") {
    custom.hidden = true;
    state.range[which] = sel.value;
    markPending(true);
    return;
  }
  custom.hidden = false;
  if (!custom.value) {
    const seed = which === "from" && lastResult && lastResult.from && !lastResult.from.startsWith("0001-")
      ? lastResult.from : new Date().toISOString();
    custom.value = localInputValue(seed);
  }
  customChanged(which);
}

// agoChanged applies a relative From typed in its box; a value the server
// would refuse is marked and not run.
function agoChanged(which) {
  const box = $(which + "-ago");
  const v = box.value.trim().toLowerCase();
  const ok = isAgo(v);
  box.classList.toggle("bad-input", !ok);
  if (!ok || state.range[which] === v) return;
  box.value = v;
  state.range[which] = v;
  markPending(true);
}

function customChanged(which) {
  const v = $(which + "-custom").value;
  if (!v) return;
  const d = new Date(v); // datetime-local is local time
  if (isNaN(d.getTime())) return;
  state.range[which] = d.toISOString();
  markPending(true);
}

// rangeApplied runs a new range at once; runQuery reloads what follows it.
function rangeApplied() {
  pendingRange = true;
  return runQuery();
}

function wireBar() {
  $("bar").addEventListener("submit", (e) => e.preventDefault());
  for (const b of document.querySelectorAll("#sb-mode [data-source]")) {
    b.addEventListener("click", () => setMode(b.dataset.source));
  }
  $("app").addEventListener("change", () => {
    fullTitle($("app"));
    setApp($("app").value);
  });
  $("fav-filter").addEventListener("input", () => renderFavList());
  $("fav-filter").addEventListener("keydown", (e) => {
    if (e.key !== "Escape") return;
    e.preventDefault();
    $("fav-filter").value = "";
    renderFavList();
  });
  $("fav-hidden").addEventListener("click", () => {
    hiddenOpen = !hiddenOpen;
    renderFavList();
  });
  $("from").addEventListener("change", () => rangeChanged("from"));
  wireCopyLink();
  $("to").addEventListener("change", () => rangeChanged("to"));
  $("from-custom").addEventListener("change", () => customChanged("from"));
  $("from-ago").addEventListener("change", () => agoChanged("from"));
  $("from-ago").addEventListener("input", () => {
    $("from-ago").classList.toggle("bad-input", !!$("from-ago").value.trim() && !isAgo($("from-ago").value));
    markPending();
  });
  $("to-custom").addEventListener("change", () => customChanged("to"));
  for (const id of ["from-custom", "to-custom"]) $(id).addEventListener("input", () => markPending());
  $("search").addEventListener("keydown", (e) => {
    if (e.key === "Escape") {
      // Esc clears the box and the search at once; only Chrome and Safari
      // clear a search input on Esc themselves.
      e.preventDefault();
      clearSearch();
      return;
    }
    if (e.key !== "Enter") return;
    e.preventDefault();
    if (inLive()) {
      stepLive(e.shiftKey ? -1 : 1);
      return;
    }
    flashSubmit();
    submitQuery();
  });
  // Typing (or the box's own clear button) waits for Apply, but in Live, whose
  // search is the page's own, it searches at once.
  $("search").addEventListener("input", () => {
    if (inLive()) liveSearched();
    else markPending();
  });
  $("refresh").addEventListener("click", () => refresh());
  $("live-open").addEventListener("click", () => openView("live"));
  $("end-refresh").addEventListener("click", () => refresh());
  $("end-live").addEventListener("click", () => openView("live"));
  $("sb-view").addEventListener("change", () => {
    setView($("sb-view").value);
    $("sb-view").value = state.view; // a refused view (Heatmap outside Spans) leaves it as it was
  });
}

// ---- view ----

// noLive: serve shows a finished import, where nothing can arrive.
const noLive = () => !!session && !!session.temp;

// syncShown shows the part of the page the view on show fills.
//
// The Trace, Aggregate and SQL views take the place of the search bar, the
// results and their header; Live that of the results alone.
function syncShown() {
  const own = ownView(state.view);
  const live = inLive();
  const none = storeEmpty(session); // the empty note shows instead; Live waits for records
  const opt = $("sb-view").querySelector('option[value="live"]');
  opt.hidden = opt.disabled = noLive();
  $("live-open").hidden = live || noLive();
  $("empty").hidden = !none || live;
  $("bar").hidden = own;
  $("live").hidden = !live;
  $("results").hidden = own || live || none;
  $("results-head").hidden = own || (none && !live);
  $("search").placeholder = live ? "search visible columns" : "search the full text of every " + (state.source === "otel" ? "span" : "log") + " in range; Enter to run";
}

// syncView shows the current view in the View select and only the sidebar
// sections whose data-views list the current view.
function syncView() {
  const place = placeOnShow();
  const spansOnly = state.source !== "otel"; // only spans have durations and root spans
  for (const v of ["heatmap", "aggregate"]) {
    const o = $("sb-view").querySelector('option[value="' + v + '"]');
    o.hidden = o.disabled = spansOnly;
  }
  $("sb-view").value = state.view;
  for (const s of document.querySelectorAll("[data-views]")) {
    s.hidden = !s.dataset.views.split(" ").includes(state.view);
  }
  syncBranchRow(state.view);
  syncSortRow();
  drawLimit();
  $("table").hidden = state.view === "graph";
  $("graph").hidden = state.view !== "graph";
  $("heatmap").hidden = state.view !== "heatmap";
  const tr = state.view === "trace";
  const ag = state.view === "aggregate";
  const sq = state.view === "sql";
  $("trace").hidden = !tr;
  $("agg").hidden = !ag;
  $("sqlv").hidden = !sq;
  syncShown();
  $("fav-save").disabled = tr || ag || sq; // a view of its own values: no favorite (first version)
  if (!tr) hideTraces();
  if (!ag) hideAggregate();
  if (!sq) hideSQL();
  if (!inLive()) hideLive();
  syncEvents();
  drawViewFilters();
  // A narrow window's scroll is the page's, which another view moves.
  if (place) leftPlace = place;
  else if (leftPlace && placeOnShow()) {
    toPlace(leftPlace);
    leftPlace = null;
  }
}

function setView(v) {
  if (!VIEWS.includes(v) || v === state.view) return;
  if (v === "live") {
    openView(v);
    return;
  }
  if ((v === "heatmap" || v === "aggregate") && state.source !== "otel") return;
  if (state.view === "heatmap") forgetHeatSelection(); // coming back starts afresh
  // The picker opens Trace on the query's trace_id filter when the row is
  // empty.
  if (v === "trace" && !state.trace.ids.length) state.trace = seedTrace(state.filters);
  state.view = v;
  syncView();
  runQuery();
}

// traceOpts is the {span, focus} openView or followURL asks the next Trace load for;
// null: the page URL's (urlSpanFocus).
let traceOpts = null;

// openView switches to view ("trace", "aggregate" or "live") with its values (a
// trace ID link, a span ID link with span; a ∑ link's { name }, which
// replaces the filters with name = <name>): a history step when push (Back
// returns to the view and query before, filters too), else in place.
function openView(view, values, { push = true, span = "", focus = "" } = {}) {
  if (view !== "trace" && view !== "aggregate" && view !== "live") return;
  if (view === "live" && (inLive() || noLive())) return;
  if (view === "aggregate" && state.source !== "otel") return;
  if (state.view === "heatmap") forgetHeatSelection();
  if (push) pushEntry(); // before the state changes: it may save the page left
  state.view = view;
  if (view === "trace") {
    state.trace = normTrace(values);
    traceOpts = { span, focus };
  } else if (view === "aggregate") {
    const name = values && typeof values.name === "string" ? values.name : "";
    state.filters = name ? [{ field: "name", op: "=", values: [name] }] : [];
    rebuildTriples();
  }
  syncView();
  runQuery();
}

// setTraceIds names the trace a span ID link opened in the Trace view's row.
function setTraceIds(ids) {
  state.trace = normTrace({ ids, op: "=" });
  drawViewFilters();
}

// ---- view filters ----
// The Trace view shows a fixed row in Filters in place of the query's filter
// rows, which stay as they are for the other views (Aggregate uses them). A
// fixed row is shaped like a filter row, its field a label: edits stay in
// the row (viewRows) and turn Apply green; Apply (submitQuery) commits it.

const TRACE_IDS_ERROR = "at most " + MAX_IDS + " trace IDs";

// The trace_id row's operators: "=" (one ID), "in" (a list) and "starts"
// (a list of prefixes, resolved to IDs before the view loads). A list takes
// the tag input.
const ID_OPS = [["=", "="], ["in", "in"], ["starts", "starts with"]];
const isIdList = (op) => op === "in" || op === "starts";
const ID_OP_WIDTH = "calc(11ch + 28px)"; // "starts with", the longest label

// viewRows are the fixed rows on show, else null: ids, the trace_id row
// ({ op, tags, value, row }).
let viewRows = null;

function drawViewFilters() {
  const box = $("view-filters");
  const fixed = fixedFilters(state.view);
  $("triples").hidden = fixed;
  box.hidden = !fixed;
  if (!fixed) {
    box.replaceChildren();
    viewRows = null;
    syncAggDraft();
    return;
  }
  const t = state.trace;
  const r = { op: isIdList(t.op) ? t.op : "=", tags: t.ids.slice(), value: isIdList(t.op) ? "" : t.ids[0] || "", row: null };
  viewRows = { ids: r };
  const rows = [];
  const op = el("select", "t-op");
  op.setAttribute("aria-label", "operator");
  for (const [o, label] of ID_OPS) {
    const opt = el("option", "", label);
    opt.value = o;
    op.append(opt);
  }
  op.value = r.op;
  op.style.width = ID_OP_WIDTH; // see drawTripleControls
  op.addEventListener("change", () => {
    const was = r.op;
    r.op = op.value;
    if (isIdList(r.op) && !isIdList(was)) r.tags = parseIds(fixedText(r));
    else if (!isIdList(r.op) && isIdList(was)) r.value = r.tags[0] || "";
    setFixedError(r, "");
    drawFixedValue(r);
    markPending(); // Apply commits the row
  });
  r.row = fixedRow("trace_id", "the Trace view shows the traces of these IDs", op, el("span"));
  const err = el("span", "inline-error t-error");
  err.setAttribute("role", "alert");
  err.hidden = true;
  r.row.append(err);
  rows.push(r.row);
  box.replaceChildren(...rows);
  drawFixedValue(r);
}

// fixedRow is a fixed row: the field's label, then op (a control or a
// fixed "="), then control, the value. An edit turns Apply green.
function fixedRow(field, title, op, control) {
  const row = el("div", "triple t-fixed");
  row.addEventListener("input", () => markPending());
  row.addEventListener("change", () => markPending());
  const name = el("span", "t-field-fixed", field);
  name.title = title;
  const value = el("span", "t-value");
  value.append(control);
  row.append(name, op, value);
  return row;
}

// fixedIds are the trace IDs of the trace_id row r as typed.
function fixedIds(r) {
  const text = fixedText(r);
  return isIdList(r.op) ? parseIds([...r.tags, text]) : parseIds(text);
}

// fixedText is the text of r's value box as typed.
function fixedText(r) {
  const input = r.row.querySelector(".t-value input");
  return input ? input.value : "";
}

function drawFixedValue(r) {
  const box = r.row.querySelector(".t-value");
  box.replaceChildren();
  if (isIdList(r.op)) {
    tagInput(box, r.tags, "trace_id", () => markPending());
    box.querySelector("input").placeholder = r.op === "starts" ? "trace ID prefix, Enter to add" : "trace ID, Enter to add";
    return;
  }
  const input = el("input");
  input.type = "text";
  input.placeholder = "trace ID";
  input.setAttribute("aria-label", "trace ID");
  input.spellcheck = false;
  input.value = r.value;
  input.addEventListener("input", () => {
    r.value = input.value;
  });
  // Enter runs Apply (wireSubmit), which commits the row.
  input.addEventListener("keydown", (e) => {
    if (e.key === "Enter") e.preventDefault();
  });
  box.append(input);
}

function setFixedError(r, msg) {
  const e = r.row.querySelector(".t-error");
  e.textContent = msg;
  e.hidden = !msg;
  r.row.classList.toggle("rejected", !!msg);
}

// commitViewRow takes the fixed row as typed into state.trace; false (the
// trace_id row shows why) when it names too many traces or a prefix is too
// short.
function commitViewRow() {
  if (!viewRows) return true;
  const r = viewRows.ids;
  const ids = fixedIds(r);
  if (ids.length > MAX_IDS) {
    setFixedError(r, TRACE_IDS_ERROR);
    return false;
  }
  if (r.op === "starts") {
    const bad = ids.find((id) => badPrefix(id));
    if (bad !== undefined) {
      setFixedError(r, '"' + bad + '": ' + badPrefix(bad));
      return false;
    }
  }
  state.trace = normTrace({ ids, op: r.op });
  drawViewFilters();
  return true;
}

// ---- heatmap view ----

let heatSplit = null;

// initHeatSplit wires the bar between the chart and the span list below it.
function initHeatSplit() {
  heatSplit = makeSplit({
    bar: $("heat-split"),
    pane: $("heat-chart"),
    container: document.querySelector(".content"),
    storageKey: "loghorn.heatSplit",
    initial: 0.55,
    min: 80,
  });
  // Showing the view, the window, the sidebar toggle or the error banner can
  // move the pane.
  const layout = () => {
    if (state.view === "heatmap") heatSplit.layout();
  };
  new ResizeObserver(layout).observe($("heatmap"));
  new ResizeObserver(layout).observe(document.querySelector(".content"));
}

// ---- heatmap cell selection and the list below the chart ----
// None of this is saved in the URL or a favorite.

let heatData = null; // the heatmap drawn, or null
let heatFrom = ""; // the drawn result's resolved range start (RFC 3339)
let heatKeyDrawn = ""; // heatKey() of the drawn heatmap
let heatSel = null; // the selected cell {ti, bi} of heatData, or null
let heatSelCell = null; // heatSel's {start (ms), lo, hi}, to find it in a new result
let heatKeep = false; // the next heatmap query keeps the selection (a Grouped name click)
let heatTab = "spans"; // the list under the chart: "spans" or "grouped"
let listSeq = 0; // the list load in progress; an older answer is dropped

const heatCount = (h, ti, bi) => ((h.counts && h.counts[ti]) || [])[bi] || 0;

// heatKey is what decides the heatmap's cells: a query that changes any of
// it (range, filters, search, bucket, app, focus) clears the selection.
function heatKey() {
  const { source, app, range, filters, search, bucket } = state;
  return JSON.stringify({ source, app, range, filters, search, bucket, focus: focusKey() });
}

// findHeatCell is the {ti, bi} of h with bucket start and band edges c, or
// null when h has no such cell or it is empty.
function findHeatCell(h, c) {
  const ti = (h.starts || []).findIndex((s) => new Date(s).getTime() === c.start);
  const bi = (h.bands || []).findIndex((b) => b.lo === c.lo && b.hi === c.hi);
  if (ti < 0 || bi < 0 || !heatCount(h, ti, bi)) return null;
  return { ti, bi };
}

// heatCell is the query's `cell` for the selected cell, or undefined: the
// bucket [start, next start) with its start clipped to the range's (the first
// bucket can begin before it), and the band [lo, hi), with no lo for the
// lowest band, which also holds zero and negative durations.
function heatCell() {
  if (!heatSel || !heatData) return undefined;
  const h = heatData;
  const { ti, bi } = heatSel;
  const start = new Date(h.starts[ti]).getTime();
  const end = ti + 1 < h.starts.length ? new Date(h.starts[ti + 1]).getTime() : start + h.bucketSeconds * 1000;
  // The range start is sent as the server wrote it: a Date keeps only ms.
  const from = Date.parse(heatFrom) > start ? heatFrom : new Date(start).toISOString();
  const cell = { from, to: new Date(end).toISOString(), hi: h.bands[bi].hi };
  if (bi > 0) cell.lo = h.bands[bi].lo;
  return cell;
}

// drawHeat draws the heatmap with the selection, and the banner.
function drawHeat() {
  renderHeatmap($("heat-chart"), heatData, { onSelect: selectHeatCell, selected: heatSel });
  const sel = heatSel && heatData;
  $("heat-banner").hidden = !sel;
  $("heat-hint").hidden = !!sel || !heatData || !heatData.total;
  if (!sel) return;
  const { ti, bi } = heatSel;
  $("heat-banner-text").textContent = "Cell selected: " + cellTime(heatData, ti) + ", Spans: " +
    heatCount(heatData, ti, bi).toLocaleString() + ", Duration: " + bandLabel(heatData.bands, bi);
}

// selectHeatCell selects cell sel ({ti, bi}, or null for none) and lists it.
function selectHeatCell(sel) {
  heatSel = sel;
  heatSelCell = null;
  if (sel) {
    const b = heatData.bands[sel.bi];
    heatSelCell = { start: new Date(heatData.starts[sel.ti]).getTime(), lo: b.lo, hi: b.hi };
  }
  drawHeat();
  loadHeatList();
}

function clearHeatSelection() {
  if (heatSel) selectHeatCell(null);
}

// forgetHeatSelection drops the selection without drawing or querying.
function forgetHeatSelection() {
  heatSel = null;
  heatSelCell = null;
  heatKeep = false;
}

function syncHeatTabs() {
  for (const b of document.querySelectorAll("#heat-tabs [data-tab]")) {
    const on = b.dataset.tab === heatTab;
    b.classList.toggle("active", on);
    b.setAttribute("aria-selected", String(on));
  }
  syncSortRow();
}

// syncSortRow hides the Order control on the Heatmap's Grouped tab, whose
// list has a fixed order (slowest p90 first) and ignores state.sort.
function syncSortRow() {
  $("sb-sort").hidden = !$("sb-sort").dataset.views.split(" ").includes(state.view) || groupedList();
}

function setHeatTab(t) {
  if (t === heatTab) return;
  heatTab = t;
  closeColumnMenu();
  syncHeatTabs();
  loadHeatList();
}

// groupedList reports whether the list shows the Grouped tab's table.
const groupedList = () => state.view === "heatmap" && heatTab === "grouped";

// GROUPED_BY is the Grouped tab's fixed grouping.
const GROUPED_BY = ["name", "service.name"];

// request is the body sent for q. Samples and Heatmap use none of the Table
// and Graph settings, so they are left out: the server still checks each
// metric's field, and over every record a field numeric in some but text in
// others is text, so a leftover metric would fail the query.
function request(q) {
  const { trace, sql, liveColumns, ...query } = q; // Trace's, SQL's and Live's own values: never a record query's
  // serve's own default is DEFAULT_LIMIT: a longer one is sent.
  const n = defaultLimit(query.view, query.source);
  if (!query.limit && n !== DEFAULT_LIMIT) query.limit = n;
  if (isReading(query.view, query.source, query.sort)) query.reading = true;
  if (query.view !== "samples" && query.view !== "heatmap") return withFocus(query);
  const { groupBy, aggregates, plot, order, top, ...rest } = query;
  return withFocus(rest);
}

// withFocus is the request body q with the page's focus (none: the
// server's default), and every app while none is chosen (askedApp).
function withFocus(q) {
  const f = focusJSON();
  return Object.assign({}, q, { app: askedApp(q.app) }, f ? { focus: f } : null);
}

// focusQuery is the &focus= parameter of a GET that selects records; "" with
// no focus.
function focusQuery() {
  const f = focusJSON();
  return f ? "&focus=" + encodeURIComponent(JSON.stringify(f)) : "";
}

// listQuery is the request of the rows below: in the Heatmap view, the
// active tab's list of the selected cell (or the whole heatmap); the Spans
// tab longest first unless the user sorted. The Grouped tab's grouping and
// metrics are its own and never enter state.
function listQuery() {
  if (state.view !== "heatmap") return withKeep(request(Object.assign({}, state)));
  const cell = heatCell();
  if (heatTab === "grouped") {
    return withFocus(Object.assign({}, state, {
      sql: undefined,
      view: "table",
      groupBy: GROUPED_BY.slice(),
      aggregates: ["p50", "p90", "p95"].map((op) => ({ op, field: "duration_ms" })).concat([{ op: "error_rate" }]),
      order: { op: "p90", field: "duration_ms" },
      plot: { op: "count" },
      top: state.limit || DEFAULT_LIMIT,
      cell,
    }));
  }
  return withKeep(request(Object.assign({}, state, { view: "samples", sort: listSort(), cell })));
}

// loadHeatList runs the active tab's list query. A newer list load (another
// cell, tab or heatmap) or a newer query drops its answer.
async function loadHeatList() {
  if (branchCarried()) return; // the run that waits for the branch lists again
  const mine = ++listSeq;
  moreSeq++; // a Load next on its way belongs to the old list
  const q0 = querySeq;
  const live = () => mine === listSeq && q0 === querySeq;
  const grouped = heatTab === "grouped";
  try {
    const r = await api("POST", "/api/query", listQuery());
    if (!live()) return;
    clearError();
    renderResult(r);
    if (grouped) linkGroupedNames(r);
  } catch (err) {
    if (!live()) return;
    dropToggles();
    showError(err.message);
  }
}

// linkGroupedNames makes each Grouped row's name a button that lists the
// row's spans in the Spans tab.
function linkGroupedNames(result) {
  const ni = result.columns.findIndex((c) => c.group && c.path === "name");
  const si = result.columns.findIndex((c) => c.group && c.path === "service.name");
  if (ni < 0) return;
  const trs = $("body").children;
  result.rows.forEach((row, i) => {
    const name = row.cells[ni] && row.cells[ni].v;
    const svc = si >= 0 && row.cells[si] ? row.cells[si].v : null;
    const td = trs[i] && trs[i].children[ni];
    if (typeof name !== "string" || !name || !td) return;
    const b = el("button", "heat-name", name);
    b.type = "button";
    b.title = "list the " + name + " spans" + (heatSel ? " of this cell" : "");
    b.addEventListener("click", () => narrowToGroup(name, typeof svc === "string" ? svc : ""));
    if (td.firstChild) td.firstChild.replaceWith(b); // keep the cell's copy button
    else td.append(b);
  });
}

// narrowToGroup adds the filter name = <name> (and service.name = <svc>
// when neither the app nor service.name is already narrowed) and lists
// the spans, keeping the cell selection.
function narrowToGroup(name, svc) {
  const has = (field, value) => state.filters.some((f) => f.field === field && f.op === "=" &&
    Array.isArray(f.values) && f.values.length === 1 && String(f.values[0]) === value);
  const add = [];
  if (!has("name", name)) add.push({ field: "name", op: "=", values: [name] });
  const narrowed = state.app !== ALL_APPS || state.filters.some((f) => f.field === "service.name");
  if (svc && !narrowed) add.push({ field: "service.name", op: "=", values: [svc] });
  state.filters = state.filters.concat(add);
  rebuildTriples();
  heatTab = "spans";
  syncHeatTabs();
  heatKeep = !!heatSel;
  runQuery();
}

// wireHeatList wires the tabs, Clear selection and Esc.
function wireHeatList() {
  for (const b of document.querySelectorAll("#heat-tabs [data-tab]")) {
    b.addEventListener("mousedown", (e) => e.preventDefault()); // keep a filter box's blur from redrawing first
    b.addEventListener("click", () => setHeatTab(b.dataset.tab));
  }
  $("heat-clear").addEventListener("mousedown", (e) => e.preventDefault());
  $("heat-clear").addEventListener("click", clearHeatSelection);
  syncHeatTabs();
  // Capture, so this sees a menu still open before its own Esc closes it.
  document.addEventListener("keydown", (e) => {
    if (e.key !== "Escape" || !heatSel || state.view !== "heatmap") return;
    // An open menu, pane or dialog takes the Esc for itself. Capture runs
    // first, so a new menu or pane must be added to this check.
    if (e.defaultPrevented || menuPath || !$("copy-link-menu").hidden || document.querySelector("dialog[open]")) return;
    if (e.target instanceof Element && e.target.closest("input, textarea, select, [contenteditable]")) return;
    clearHeatSelection();
  }, true);
}

// HEAT_SORT is the Heatmap list's order when the user chose none.
const HEAT_SORT = { field: "duration_ms", desc: true };

// listSort is the order the samples rows are in: the user's, else the
// view's default (the server's timestamp order, or longest first under
// the heatmap).
function listSort() {
  if (state.sort.field) return state.sort;
  return state.view === "heatmap" ? HEAT_SORT : { field: "timestamp", desc: true };
}

// renderHeatmapResult draws a heatmap result (of the query with heatKey key)
// in the chart pane. The selection carries over, found again by its bucket
// start and band, when keep is set or the cells' query is unchanged (a
// refresh, a sort or column change); otherwise the new result clears it.
function renderHeatmapResult(result, key, keep) {
  const h = result.heatmap || {};
  syncNoRecords(!h.total && !h.skipped, result);
  autoBucket = state.bucket === "auto" ? h.bucket || "" : "";
  drawBucket();
  const carry = (keep || key === heatKeyDrawn) && heatSelCell;
  heatData = h;
  heatFrom = result.from || "";
  heatKeyDrawn = key;
  heatSel = carry ? findHeatCell(h, heatSelCell) : null;
  if (!heatSel) heatSelCell = null;
  drawHeat();
}

// runHeatmapQuery runs the heatmap, then the list of its selected cell (the
// selection depends on the new heatmap), as query mine; a newer query drops
// both answers.
async function runHeatmapQuery(mine, owners) {
  const live = () => mine === querySeq;
  const keep = heatKeep;
  heatKeep = false;
  const key = heatKey();
  listSeq++; // a list answer on its way belongs to the old heatmap
  moreSeq++;
  try {
    const sent = JSON.stringify(request(state));
    const focusSent = resultKey();
    const r = await api("POST", "/api/query", request(state));
    if (!live()) return;
    if (focusSent !== resultKey()) return runResults(); // the focus changed meanwhile
    renderHeatmapResult(r, key, keep);
    shownRequest = sent;
  } catch (err) {
    if (!live()) return;
    const taken = filterRefused(err, owners);
    if (live()) dropToggles(); // as in runResultsIn
    if (!taken) showError(err.message);
    return;
  }
  await loadHeatList();
}

// ---- header ----

// renderHeader titles the page "loghorn · <name>" when the session opened a
// log (session.source: a file's name, stdin, a GitHub job); serve and run
// show "loghorn" alone. The session's mode is never shown.
function renderHeader() {
  if (!session) return;
  const title = session.source ? "loghorn · " + session.source : "loghorn";
  $("title-source").textContent = session.source ? " · " + session.source : "";
  document.title = title;
}

async function loadSession() {
  session = await api("GET", "/api/session");
  renderHeader();
  if (inLive() && noLive()) {
    // A Live URL opened here: its columns, in Samples.
    Object.assign(state, { view: "samples", columns: state.liveColumns || [], hide: [], fill: !state.liveColumns });
    syncView();
  } else syncShown();
  await chooseApp();
}

// ---- mode, app and favorites list ----

// rangeQuery is the &source=&from=&to= of the mode and range.
function rangeQuery(source = state.source) {
  return "source=" + encodeURIComponent(source) +
    "&from=" + encodeURIComponent(state.range.from || DEFAULT_FROM) + "&to=" + encodeURIComponent(state.range.to || "now");
}

// testsParam is "&tests=1" in test mode: the URL's mode until the app
// takes the URL's focus (syncFocusApp), then the focus's.
function testsParam() {
  return (urlFocus ? urlFocus.tests : focus.tests) ? "&tests=1" : "";
}

// chooseApp picks the app when the URL named none: the last one used, in this
// tab or else in this browser; else, of the mode's apps in the interval
// (testsParam), the one with the most records. When only the other source,
// mode or range has records it is every app; with an empty store the choice
// waits for the next refresh (firstChoice).
async function chooseApp() {
  if (state.app) return;
  const last = urlApp || lastPlace(memory).app;
  urlApp = "";
  if (last) {
    state.app = last;
    return;
  }
  const data = await api("GET", "/api/apps?" + rangeQuery() + testsParam());
  if (state.app) return; // Back or Forward to an entry naming one, meanwhile
  const appList = Array.isArray(data.apps) ? data.apps : [];
  state.app = firstChoice(appList, storeEmpty(session));
}

let listsSeq = 0;

// loadLists fetches the app's environments first and adopts one (so the
// rest load in it), then the apps of the mode and range, the favorites of
// the mode, app and range (uncounted) and the branches, and redraws the
// header, the Branch row and the favorites list; the favorites' counts follow once no
// query is in flight (maybeFavCounts), so a query never waits for them nor
// shares DuckDB with them. It returns false when
// a newer call superseded this one (its answer is dropped).
async function loadLists() {
  const mine = ++listsSeq;
  syncFocusApp();
  const app = state.app;
  const e = await loadEnvs(app, mine);
  if (mine !== listsSeq || e === null) return false;
  // The key a result drawn so far belongs to; with no focus yet, the
  // server's default (its default env) in app mode, the mode alone in test
  // mode.
  const before = resultKey();
  const envChanged = adoptEnv(app, e);
  adoptDefault(app); // before the favorites load, so they count the focus the page shows
  const adopted = resultKey(); // a carried branch may still go, once the branches are in
  const [a, f, b] = await Promise.all([
    api("GET", "/api/apps?" + rangeQuery() + testsParam()),
    api("GET", "/api/favorites?" + favQuery() + "&counts=0"),
    loadBranches(app, mine),
  ]);
  if (mine !== listsSeq || b === null) return false;
  apps = a && Array.isArray(a.apps) ? a.apps : [];
  favs = f && Array.isArray(f.favorites) ? f.favorites : [];
  // A remembered favorite since deleted closes; its query stays.
  if (restoredFav) {
    if (restoredFav === openFav && !curFav()) {
      openFav = null;
      saveURL();
    }
    restoredFav = null;
  }
  // With no focus in app mode the server applied its default env; the page
  // now names it, and a result already drawn for the default belongs to the
  // adopted focus too.
  // An env the requests did not carry (an old or retired one, or test
  // mode's default, which requests carry only once adopted) means a result
  // drawn so far is of another focus: run again.
  if (before !== adopted) {
    if (!envChanged && lastResultKey === before) {
      lastResultKey = adopted;
      if (onShow && onShow.key === before) onShow.key = adopted;
    }
    saveURL();
  }
  // A query still on its way reruns itself (runResults); an openDefault or a
  // restoreState in progress runs its own; and a run that waited for the
  // branch, or already asks for this focus, is the rerun.
  const runs = restoring > 0 || replacing() ||
    (liveRun !== null && (liveRun.key === "" || liveRun.key === resultKey()));
  const rerun = envChanged && lastResultKey !== "" && lastResultKey !== resultKey() && !runs;
  renderApps();
  renderEnvs(app, e);
  renderBranches(app, b);
  renderFavList();
  if (rerun) runQuery();
  favCountsFor = mine;
  // The query a load leads to starts within this delay (refresh loads the
  // schema first); with none in flight then, the counts start.
  setTimeout(maybeFavCounts, FAV_COUNTS_DELAY);
  return true;
}

// favCountsFor is the loadLists call whose favorites still want counts
// (0: none); FAV_COUNTS_DELAY (ms) is how long they wait for a query to
// start before they run anyway.
let favCountsFor = 0;
const FAV_COUNTS_DELAY = 300;
// holdFavCounts counts the refresh calls whose query has not run yet: they
// hold the counts however long the schema takes to load.
let holdFavCounts = 0;

// maybeFavCounts starts the pending favorites' counts once no query is in
// flight; a newer loadLists call drops them (it has its own).
function maybeFavCounts() {
  const mine = favCountsFor;
  if (mine === 0 || resultsInFlight > 0 || holdFavCounts > 0) return;
  favCountsFor = 0;
  if (mine === listsSeq) loadFavCounts(mine);
}

// favQuery is /api/favorites' parameters: the range, app, focus and mode.
function favQuery() {
  return rangeQuery() + appParam() + focusQuery() + testsParam();
}

// favRowKey is a favorite row's data-fav: scope, the app of an app
// favorite, and id.
const favRowKey = (f) => f.scope + ":" + (f.scope === "app" ? (f.app || state.app) + ":" : "") + f.id;

// favKey names a listed favorite: its scope, app and id.
const favKey = (f) => f.scope + ":" + (f.app || "") + ":" + f.id;

// loadFavCounts fetches the favorites' counts and redraws the list with
// them. mine is its loadLists call: a newer one (another app, mode, range
// or focus) drops the answer. A failed fetch leaves the list uncounted.
async function loadFavCounts(mine) {
  let f;
  try {
    f = await api("GET", "/api/favorites?" + favQuery());
  } catch {
    return;
  }
  if (mine !== listsSeq || !f || !Array.isArray(f.favorites)) return;
  const byKey = new Map(f.favorites.map((x) => [favKey(x), x]));
  for (const x of favs) {
    const c = byKey.get(favKey(x));
    if (c) {
      x.count = c.count;
      x.countError = c.countError;
    }
  }
  // An open ⋯ menu or focus in the list stays: the counts go into the rows
  // as they are, and the list is redrawn (hiding empty built-ins) on the
  // next load.
  const list = $("fav-list");
  if (favMenu || list.contains(document.activeElement)) {
    for (const x of favs) {
      const row = list.querySelector('[data-fav="' + CSS.escape(favRowKey(x)) + '"]');
      const span = row && row.querySelector(".fav-count");
      if (!span) continue;
      span.textContent = x.count == null ? "—" : x.count.toLocaleString();
      span.title = x.count == null ? x.countError || (x.hidden ? "hidden" : "not counted") : "";
    }
    return;
  }
  renderFavList();
}

// syncFocusApp gives the focus to the selected app: the URL's focus when one
// waits for the app, else, when the focus belongs to another app, the app's
// remembered one, else none (the server's default, adopted when the
// environments load). The URL's favorite, which may name the app, opens too.
function syncFocusApp() {
  if (!state.app) return;
  const f = urlFocus;
  urlFocus = null;
  if (!useFocusFor(state.app, f) && f) setFocusFromURL(state.app, f);
  if (urlFav && !openFav) openFav = pageFav(urlFav);
  urlFav = null;
}

// focusChanged follows a focus the user picked: the URL, the counts and
// the results.
function focusChanged() {
  saveURL();
  reloadLists();
  runQuery();
}

// modeChanged follows a switch between App and Tests (the query of the mode
// left was remembered first): the new mode's remembered state returns, or
// the source's default built-in opens.
async function modeChanged() {
  await keepingView(async () => {
    if (await restoreState(state.app, state.source)) return;
    enterMode(state.source);
    await openDefault(state.source);
  });
}

// syncNoRecords shows, when a result is empty, a note: with a branch applied,
// what it looks at (emptyText) and the ways out, all branches and, when there
// is a search, clearing it; when the focus has no records at all
// (result.streamTotal 0), what it looks at and the switch to the other mode;
// else the selected app, in bold,
// and one way out: clear the search when there is one, else switch to the
// other mode.
function syncNoRecords(empty, result) {
  const note = $("no-records");
  note.hidden = !empty;
  if (!empty) return;
  const way = (text, go) => {
    const b = el("button", "link inline-link", text);
    b.type = "button";
    b.addEventListener("click", go);
    return b;
  };
  const switchSource = () => {
    const other = state.source === "otel" ? "log" : "otel";
    return ["Switch to ", way(other === "log" ? "Logs" : "Spans", () => setMode(other)), "?"];
  };
  const clear = () => {
    const b = way("Clear the search", clearSearch);
    b.title = "search: " + state.search;
    return b;
  };
  if (appliedBranch() !== undefined) {
    const all = way("Show all branches", () => {
      clearBranch();
      runQuery();
    });
    note.replaceChildren(emptyText(), " · ", all, ...(state.search ? [" · ", clear()] : []));
    return;
  }
  if (hasFocus() && result && result.streamTotal === 0) {
    note.replaceChildren(emptyText(), ". ", ...switchSource());
    return;
  }
  const found = ["No records found in ", el("strong", "", appLabel(state.app)), "."];
  if (state.search) {
    note.replaceChildren(...found, " ", clear(), "?");
    return;
  }
  note.replaceChildren(...found, " ", ...switchSource());
}

// clearSearch empties the search box and runs the query without it.
function clearSearch() {
  $("search").value = "";
  if (inLive()) {
    liveSearched();
    return;
  }
  if (!state.search) return;
  state.search = "";
  runQuery();
}

// reloadLists is loadLists for callers that don't wait for it.
function reloadLists() {
  loadLists().catch((err) => showError(err.message));
}

function syncMode() {
  for (const b of document.querySelectorAll("#sb-mode [data-source]")) {
    const on = b.dataset.source === state.source;
    b.classList.toggle("active", on);
    b.setAttribute("aria-pressed", String(on));
  }
}

// renderApps lists All services, then the apps in the interval by count. A
// selected app with no records in the interval stays listed.
function renderApps() {
  const sel = $("app");
  sel.replaceChildren();
  const all = el("option", "", ALL_APPS_LABEL);
  all.value = ALL_APPS;
  sel.append(all);
  const byCount = apps.slice().sort((a, b) => b.count - a.count || (a.key < b.key ? -1 : a.key > b.key ? 1 : 0));
  for (const s of byCount) {
    const o = el("option", "", s.key + " (" + s.count.toLocaleString() + ")");
    o.value = s.key;
    sel.append(o);
  }
  const cur = askedApp(state.app);
  if (cur !== ALL_APPS && !apps.some((s) => s.key === cur)) {
    const o = el("option", "", cur + " (none in range)");
    o.value = cur;
    sel.append(o);
  }
  sel.value = cur;
  fullTitle(sel);
}

const NEED_APP = "Choose an app to save";

// readOnly is true under All: the union of apps is shown, and no app's
// favorite is saved, because favorites are per app.
const readOnly = () => askedApp(state.app) === ALL_APPS;

// favWritable reports whether f's menu may write: an app favorite needs its
// app selected (not All).
const favWritable = (f) => f.scope !== "app" || !readOnly();

// sameFav reports whether listed favorite f is the one ref ({scope, app, id})
// names.
function sameFav(f, ref) {
  if (!f || !ref || f.scope !== ref.scope || f.id !== ref.id) return false;
  return f.scope !== "app" || (f.app || state.app) === ref.app;
}

// favLabel is a row's name: an app favorite under All carries its app.
const favLabel = (f) => (readOnly() && f.scope === "app" && f.app ? f.name + " · " + f.app : f.name);

// favRow draws one favorite: the name, the count (— with the reason when it
// could not be counted) and the ⋯ menu button.
function favRow(f, sep) {
  const on = sameFav(f, openFav);
  const zero = f.count === 0;
  const row = el("div", "fav-row" + (zero ? " fav-zero" : "") + (on ? " selected" : "") + (sep ? " fav-sep" : "") +
    (f.pin ? " fav-pinned" : "") + (f.hidden ? " fav-hidden" : ""));
  row.dataset.fav = favRowKey(f);
  row.setAttribute("role", "option");
  row.setAttribute("aria-selected", String(on));
  row.tabIndex = 0;
  const label = favLabel(f);
  row.title = f.description ? label + " — " + f.description : label;
  const count = el("span", "fav-count", f.count == null ? "—" : f.count.toLocaleString());
  if (f.count == null) count.title = f.countError || (f.hidden ? "hidden" : "not counted");
  const text = el("span", "fav-text");
  text.append(el("span", "fav-name", label));
  if (f.description) text.append(el("span", "fav-desc", f.description));
  if (!f.hidden) row.append(pinButton(f, label));
  row.append(text, count);
  const open = () => {
    if (!on) openFavorite(f);
  };
  row.addEventListener("click", open);
  row.addEventListener("keydown", (e) => {
    if (e.key !== "Enter" && e.key !== " ") return;
    e.preventDefault();
    open();
  });
  const b = el("button", "fav-menu-btn", "⋯");
  b.type = "button";
  b.title = "actions";
  b.setAttribute("aria-label", "actions for " + label);
  b.setAttribute("aria-haspopup", "menu");
  // Keep focus where it is (the filter box), so the press doesn't blur it.
  b.addEventListener("mousedown", (e) => e.preventDefault());
  b.addEventListener("click", (e) => {
    e.stopPropagation();
    toggleFavMenu(f, b);
  });
  b.addEventListener("keydown", (e) => e.stopPropagation());
  row.append(b);
  return row;
}

// pinButton is a favorite row's pin toggle: lit on a pinned favorite, and
// shown faintly on hover on the others. A click pins or unpins (the ⋯ menu's
// Pin/Unpin does the same). Under All an app favorite's pin is disabled.
function pinButton(f, label) {
  const b = el("button", "fav-pin", "\u{1F4CC}");
  b.type = "button";
  const ro = !favWritable(f);
  b.disabled = ro;
  b.title = ro ? NEED_APP : f.pin ? "unpin" : "pin to the top";
  b.setAttribute("aria-label", (f.pin ? "unpin " : "pin ") + label);
  b.setAttribute("aria-pressed", String(!!f.pin));
  b.addEventListener("mousedown", (e) => e.preventDefault()); // keep focus in the filter box
  b.addEventListener("click", (e) => {
    e.stopPropagation(); // not the row's open
    markFav(f, { pinned: !f.pin });
  });
  b.addEventListener("keydown", (e) => e.stopPropagation());
  return b;
}

// renderFavList draws every favorite in the server's order (the pinned
// ones first), narrowed by the filter box (name or description). A built-in
// that is listed only with records is left out at 0. Hidden ones sit behind
// the Hidden toggle. The open favorite is always shown.
function renderFavList() {
  closeFavMenu();
  const shown = favs.filter((f) => !f.hidden && !(f.builtin && !f.showEmpty && f.count === 0));
  const hidden = favs.filter((f) => f.hidden);
  const needle = $("fav-filter").value.trim().toLowerCase();
  const fits = (f) => !needle || favLabel(f).toLowerCase().includes(needle) || (f.description || "").toLowerCase().includes(needle);
  const list = shown.filter(fits);
  const npin = list.filter((f) => f.pin).length;
  const out = list.map((f, i) => favRow(f, npin > 0 && i === npin));
  const sel = curFav();
  if (sel && !sel.hidden && !list.includes(sel)) out.unshift(favRow(sel, false));
  syncFavHead();
  $("fav-list").replaceChildren(...out);
  $("fav-none").hidden = out.length > 0 || !needle;
  const hb = $("fav-hidden");
  const hopen = hiddenOpen && hidden.length > 0;
  hb.hidden = hidden.length === 0;
  hb.textContent = "Hidden (" + hidden.length.toLocaleString() + ") " + (hopen ? "▴" : "▸");
  hb.setAttribute("aria-expanded", String(hopen));
  $("fav-hidden-list").hidden = !hopen;
  $("fav-hidden-list").replaceChildren(...(hopen ? hidden.map((f) => favRow(f, false)) : []));
}

// ---- the favorite menu ----

let favMenu = null; // {el, f, button} of the open ⋯ menu

function closeFavMenu() {
  if (!favMenu) return;
  favMenu.button.setAttribute("aria-expanded", "false");
  favMenu.el.remove();
  favMenu = null;
}

// toggleFavMenu opens the ⋯ menu of f under button: Pin/Unpin, Rename…, and
// Hide (built-in) or Unhide (hidden), Reset (override) or Delete (user
// favorite). Under All an app favorite's items are disabled.
function toggleFavMenu(f, button) {
  const again = favMenu && favMenu.button === button;
  closeFavMenu();
  if (again) return;
  const menu = el("div", "menu fav-menu");
  menu.setAttribute("role", "menu");
  const ro = !favWritable(f);
  const item = (label, act) => {
    const b = el("button", "", label);
    b.type = "button";
    b.setAttribute("role", "menuitem");
    if (ro) {
      b.disabled = true;
      b.title = NEED_APP;
    }
    b.addEventListener("mousedown", (e) => e.preventDefault());
    b.addEventListener("click", (e) => {
      e.stopPropagation();
      closeFavMenu();
      act();
    });
    menu.append(b);
  };
  if (f.hidden) {
    item("Unhide", () => markFav(f, { hidden: false }));
  } else {
    item(f.pin ? "Unpin" : "Pin", () => markFav(f, { pinned: !f.pin }));
    item("Rename…", () => renameFav(f));
    if (f.builtin) item("Hide", () => markFav(f, { hidden: true }));
  }
  if (f.builtin && f.overridden) item("Reset", () => deleteFav(f, false));
  if (!f.builtin) item("Delete", () => deleteFav(f, true));
  document.body.append(menu);
  const r = button.getBoundingClientRect();
  menu.style.left = Math.max(4, Math.min(r.left, window.innerWidth - menu.offsetWidth - 4)) + "px";
  menu.style.top = r.bottom + 2 + "px";
  button.setAttribute("aria-expanded", "true");
  favMenu = { el: menu, f, button };
}

// favPath is the endpoint of one favorite, with the app it belongs to (the
// selected app for a global one).
function favPath(f) {
  const app = f.scope === "app" ? f.app || state.app : state.app;
  return "/api/favorites/" + encodeURIComponent(f.scope) + "/" + encodeURIComponent(f.id) + "?app=" + encodeURIComponent(app);
}

// favWrite runs one favorite request and reloads the list after it.
async function favWrite(what, method, f, body) {
  try {
    await api(method, favPath(f), body);
  } catch (err) {
    showError(what + ": " + (err.detail || err.message));
  }
  reloadLists();
}

// markFav pins, unpins, hides or unhides f: one request per click, applied
// by the server to that favorite alone, so quick clicks all land.
function markFav(f, marks) {
  return favWrite("saving the favorite", "PATCH", f, marks);
}

function renameFav(f) {
  const name = prompt("New name for this favorite:", f.name);
  if (name === null || !name.trim() || name.trim() === f.name) return;
  return favWrite("renaming the favorite", "PUT", f, { name: name.trim(), description: f.description || "", scope: f.scope, query: f.query });
}

// deleteFav deletes a user favorite (after a confirm) or resets a built-in's
// override.
async function deleteFav(f, confirmIt) {
  if (confirmIt && !confirm("Delete favorite \"" + f.name + "\"?")) return;
  if (!f.builtin && sameFav(f, openFav)) {
    openFav = null;
    saveURL();
  }
  await favWrite(f.builtin ? "resetting the favorite" : "deleting the favorite", "DELETE", f);
}

// openFavorite applies f's query: its mode, range, filters, columns, hide
// and fill. The view stays unless f names one. Under All an app favorite
// switches to its app. Opening is a history step (push), so Back returns
// to the state before; Revert and the default on load open in place.
//
// normalizeFav (columns.js) treats Go's zero values (an empty sort field,
// the default range) as unset; isModified compares through the same
// normalization, so a favorite just opened never reads as modified.
async function openFavorite(f, { push = true } = {}) {
  defaultSeq++; // a Reset still waiting for its list must not replace this favorite
  savePending();
  dropRuns(); // before the push: a run still waiting would write into the entry left
  if (push) pushEntry();
  // A favorite opened in Trace or Aggregate opens in its own view, else
  // Samples.
  const prev = { app: state.app, source: state.source, range: JSON.stringify(state.range), view: ownView(state.view) ? "samples" : state.view };
  // An app favorite under All switches to its app: All's state is kept
  // under All's key first, the favorite then becomes the app's.
  if (f.scope === "app" && f.app && askedApp(prev.app) === ALL_APPS) rememberState();
  const q = normalizeFav(f.query, { view: prev.view, range: state.range });
  const app = f.scope === "app" && f.app && askedApp(prev.app) === ALL_APPS ? f.app : prev.app;
  // One that names no view stays in Live, but its columns are not Live's.
  if (prev.view === "live" && !(f.query && f.query.view)) q.liveColumns = app === prev.app ? state.liveColumns : null;
  applyQuery(q, app);
  state.app = prev.app;
  if (f.scope === "app" && f.app && askedApp(prev.app) === ALL_APPS) {
    state.app = f.app;
  }
  openFav = { scope: f.scope, app: f.scope === "app" ? f.app || state.app : "", id: f.id, view: prev.view };
  closeColumnMenu();
  tempWidths = {};
  clearExplore();
  syncBar();
  syncView();
  if (state.app !== prev.app || state.source !== prev.source || JSON.stringify(state.range) !== prev.range) reloadLists();
  if (!(await loadSchema())) return; // a newer selection took over
  rebuildExplore();
  runQuery();
}

let defaultSeq = 0;
// pendingDefault is the defaultSeq of an openDefault still waiting for its
// list: until its favorite applies, the state is a placeholder, and
// saveURL and rememberState write nothing. Both start at 0, so the test must also
// check pendingDefault !== 0 (else it holds before any openDefault), and
// openDefault clears it in a finally, so a superseded or failed load can't
// leave it set.
let pendingDefault = 0;
// replacing: an openDefault is still to replace the state.
const replacing = () => pendingDefault !== 0 && pendingDefault === defaultSeq;

// openDefault opens the default built-in of source (All spans, All logs)
// once the favorites list is in, in place unless push. With no such
// built-in listed it falls back to an empty query with fill on. It returns
// false when a newer load or open superseded it.
async function openDefault(source, { push = false } = {}) {
  const mine = ++defaultSeq;
  pendingDefault = mine;
  try {
    return await openDefaultIn(source, push, mine);
  } finally {
    // However this call ends (superseded, failed, done), the state is no
    // longer its placeholder. When nothing replaced the state (a newer list
    // load took over, or the load failed), the page shows it as it is: write
    // what saveURL skipped.
    if (pendingDefault === mine) {
      pendingDefault = 0;
      if (mine === defaultSeq) saveURL();
    }
  }
}

// openDefaultIn is openDefault's body; mine is its defaultSeq.
async function openDefaultIn(source, push, mine) {
  if (source !== state.source) enterMode(source); // the list is per mode
  if (!(await loadLists()) || mine !== defaultSeq) return false;
  const f = favs.find((x) => x.builtin && x.id === DEFAULT_FAV[source]);
  if (f) {
    await openFavorite(f, { push });
    return true;
  }
  if (push) pushEntry();
  pendingDefault = 0;
  state.source = source;
  resetQueryParts(); // no columns and fill unset: fill on
  openFav = null;
  closeColumnMenu();
  tempWidths = {};
  clearExplore();
  syncBar();
  syncView();
  renderFavList();
  if (!(await loadSchema())) return false;
  rebuildExplore();
  runQuery();
  return true;
}

// setMode switches between Spans and Logs. Each keeps its state per app
// (rememberState): the new mode's remembered state returns, or its default
// built-in opens.
async function setMode(src) {
  if (src === state.source || !SOURCES.includes(src)) return;
  rememberState();
  dropRuns();
  const enter = async () => {
    if (await restoreState(state.app, src)) return;
    enterMode(src);
    await openDefault(src);
  };
  await (inLive() ? keepingView(enter) : enter());
}

// enterMode is the page's change of mode before any load: src with q (a
// query to apply) or else an empty query, and no favorite open.
function enterMode(src, q) {
  const app = state.app;
  if (q) {
    applyQuery(q, app);
    state.app = app; // the app is the page's, not the query's
  } else {
    state.source = src;
    resetQueryParts();
    applyCarry();
  }
  openFav = null;
  $("fav-filter").value = "";
  $("no-records").hidden = true;
  if ((state.view === "heatmap" || state.view === "aggregate") && state.source !== "otel") state.view = "samples"; // only spans have durations and root spans
  closeColumnMenu();
  tempWidths = {};
  clearExplore();
  syncBar();
  syncView();
  // The SQL of the state left must neither land later nor stay in the box.
  if (state.view === "sql") showSQL(state.sql, { tests: focus.tests, run: false });
}

// switchMode is enterMode plus the list and schema loads. It returns false
// when a newer selection superseded the schema load; a default still
// waiting for its list (openDefault) is superseded too.
// A caller sets openFav in the same tick, with no await between: the list
// load's saveURL may write the new state with the old favorite otherwise.
function switchMode(src, q) {
  defaultSeq++;
  enterMode(src, q);
  reloadLists();
  return loadSchema();
}

let followSeq = 0; // the newest followURL; an older one still choosing an app is dropped

// followURL follows Back or Forward to an entry of another page: its app,
// mode, environment, branch, query and favorite replace the page's, and an
// environment it leaves out is filled in as on a load. Between entries of one
// trace (a focus on one of its spans) only the span and focus follow. An entry
// that names no app is followed as a load is.
async function followURL({ again = false } = {}) {
  const page = readLocation();
  const mine = ++followSeq;
  const whole = (p) => formatPageURL({ ...p, span: "", focus: "" });
  const picked = shownBranch() !== appliedBranch(); // a pick still waiting goes with the entry left
  if (!again && !page.last && !picked && whole(page) === whole(currentPage())) {
    if (state.view === "trace") followTraceURL();
    return;
  }
  dropRuns(); // before the focus changes: a run waiting for a carried branch would write this entry's URL
  urlFav = null;
  urlApp = "";
  if (opensLast(page)) {
    enterLast(page);
    return start(page);
  }
  urlFocus = focusFromPage(page);
  if (!page.app) {
    state.app = "";
    await chooseApp();
    if (mine !== followSeq) return;
  } else if (page.app !== state.app) {
    // Set first, so the entry's query is not remembered under the app left.
    state.app = page.app;
  }
  syncFocusApp();
  const { query } = page;
  traceOpts = query.view === "trace" ? { span: page.span, focus: page.focus } : null;
  const loaded = switchMode(query.source, query);
  openFav = pageFav(page);
  renderFavList();
  if (!(await loaded)) return;
  rebuildExplore();
  liveBack = inLive();
  runQuery();
}

// setApp switches the app. In Spans and Logs the state is kept per app
// (rememberState): the old app's is kept, the new app's returns, or the
// mode's default built-in opens.
async function setApp(app) {
  if (app === state.app) return;
  rememberState();
  dropRuns();
  state.app = app;
  await keepingView(async () => {
    if (await restoreState(app, state.source)) return;
    enterMode(state.source);
    await openDefault(state.source);
  });
}

// resetQueryParts clears the parts of the query that belong to one kind.
function resetQueryParts() {
  onShow = null;
  state.columns = [];
  state.liveColumns = null;
  columnsOf = placeKey(state.app, state.source);
  state.hide = [];
  delete state.fill;
  state.filters = [];
  state.sort = { field: "", desc: true };
  state.groupBy = [];
  state.aggregates = [];
  state.plot = { op: "count" };
  state.order = { op: "count" };
}

// ---- results ----

const NUMERIC = new Set(["int", "float", "duration"]);

// Cells of these columns link to the trace waterfall.
const TRACE_PATHS = new Set(["trace_id", "trace"]);
const SPAN_PATHS = new Set(["span_id", "spanId", "parent_span_id"]);

// aggLinked follows node, the name cell of a root span, with a link to the
// Aggregate view of that operation in the page's app: the filters become
// name = <the name>, as data.
function aggLinked(node, cell) {
  const v = cell && !cell.bad ? cell.v : undefined;
  if (typeof v !== "string" || !v.trim()) return node;
  const wrap = el("span", "agg-cell");
  const a = el("a", "agg-link", "∑");
  a.href = "#";
  a.title = "aggregate this operation";
  a.addEventListener("click", (e) => {
    e.preventDefault();
    e.stopPropagation(); // not the row's detail toggle
    openView("aggregate", { name: v });
  });
  wrap.append(node, a);
  return wrap;
}

// traceLinked wraps node, the rendered cell of column path, in a link that
// opens the Trace view when the cell holds a non-empty string ID (a span ID
// selects its span there); else it returns node as it is.
function traceLinked(node, cell, path, row) {
  if (path === "name" && state.source === "otel" && row && row.spanRoot) return aggLinked(node, cell);
  if (isBranchPath(path)) return branchLinked(node, cell);
  const isTrace = TRACE_PATHS.has(path);
  if (!isTrace && !SPAN_PATHS.has(path)) return node;
  const v = cell && !cell.bad ? cell.v : undefined;
  if (typeof v !== "string" || !v.trim()) return node;
  return cellLink(node, isTrace ? "open this trace" : "open this span in its trace", () => {
    if (isTrace) openView("trace", { ids: [v], op: "=" });
    else openView("trace", { ids: [], op: "=" }, { span: v });
  });
}

// cellLink wraps node, a rendered cell, in a link that does go.
function cellLink(node, title, go) {
  const a = el("a", "trace-link");
  a.href = "#";
  a.title = title;
  a.append(node);
  a.addEventListener("click", (e) => {
    e.preventDefault();
    e.stopPropagation(); // not the row's detail toggle
    go();
  });
  return a;
}

// branchLinked wraps node, the rendered branch cell, in a link that picks its
// branch in the Branch row (none: the records without one), as a pick there:
// it waits for Apply, so the row is brought into view. An unset cell of a
// record (not a group) and any cell under All apps, which has no Branch row,
// stay as they are.
function branchLinked(node, cell, none = false) {
  const v = cell && !cell.bad ? cell.v : undefined;
  if (state.app === ALL_APPS || !(none || (typeof v === "string" && v))) return node;
  return cellLink(node, none ? "show only records without a branch" : "show only this branch", () => {
    pickBranch(none ? null : v);
    setSidebar(true);
    setRail("query");
  });
}

function cellNode(row, cell, col) {
  if (col.path === "timestamp" && row.timeInherited && (!cell || cell.v === null || cell.v === undefined)) {
    const d = new Date(row.time);
    const e = el("span", "inherited", localTime(d));
    e.title = "no timestamp on this record; time inherited (" + d.toISOString() + ")";
    return e;
  }
  const sev = rowSeverity(col, row);
  if (sev && (!cell || cell.v === null || cell.v === undefined)) cell = { v: severityName(sev) };
  return visualize(cell, col, sev);
}

// addSQLCopy gives td, a cell of a column shown as SQL, a copy button that
// shows on hover and copies the full value, not the cropped one.
function addSQLCopy(td, cell, col) {
  if (col.visualizer !== "sql" || !cell || cell.bad || cell.v === null || cell.v === undefined) return;
  const text = asText(cell.v);
  if (!text) return;
  td.classList.add("has-copy");
  td.append(copyButton(() => text, { cls: "cell-copy" }));
}

// addStackTitle makes the tooltip of td, a message's cell, the whole message
// and then the record's stack trace. A title inside the cell would hide it.
function addStackTitle(td, cell, col) {
  if (!cell || !cell.stack) return;
  for (const x of td.querySelectorAll("[title]")) x.removeAttribute("title");
  td.title = cellString(cell.v, col, cell.bad) + "\n\n" + cell.stack;
}

// cellCopyText is the text of a results cell as the user sees it, but whole
// where the page cropped it (an element marked with data-full).
function cellCopyText(td) {
  const full = td.querySelector("[data-full]");
  if (full) return full.dataset.full;
  const c = td.cloneNode(true);
  for (const x of c.querySelectorAll(".agg-link, .copy-btn, .share")) x.remove(); // controls and a percentage, not the value
  return c.textContent;
}

// fetchExport asks the server for the shown query in an export format and
// returns the text. It sends what runQuery sends (limit included) and, for a
// Samples batch past the first, that batch's offset and columns as loadBatch
// does, so the copy is the table on screen, not the first page of it.
// In the Heatmap view that table is the span list (listQuery), not the
// heatmap the CLI exports for the same URL: a deliberate exception (spec,
// "Copy buttons in the page"). Logs that read downward are asked for as
// sent, not as the state is now: every loaded row, in the order shown.
function shownQuery() {
  // lastResult is the last Samples result, also while a table shows groups.
  const base = shownView === "samples" ? lastResult : null;
  if (base && readsDown() && base.rows.length) return Object.assign(downQuery(base), shownRowsRequest(base.rows));
  const q = listQuery();
  if (!base || q.view !== "samples") return q;
  delete q.reading; // an order picked but not applied
  if (base.offset) Object.assign(q, { columns: base.columns.map((c) => c.path), offset: base.offset });
  return q;
}

async function fetchExport(format) {
  const resp = await fetch("/api/query", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(Object.assign(shownQuery(), { format })),
  });
  noteInstance(resp.headers.get("X-Loghorn-Instance"));
  if (!resp.ok) {
    let msg = resp.status + " " + resp.statusText;
    try {
      const d = await resp.json();
      if (d && d.error) msg = d.error;
    } catch {
      // keep the status line
    }
    throw new Error(msg);
  }
  return resp.text();
}

// shownTable is the results table as shown, for copying: the header labels
// and each row's cells; opened record details are skipped.
function shownTable() {
  const headers = Array.from($("head").children).map((th) => {
    const label = th.querySelector(".th-label");
    return label ? label.textContent : th.textContent;
  });
  const rows = [];
  for (const tr of $("body").children) {
    if (tr.classList.contains("detail")) continue;
    rows.push(Array.from(tr.children).map(cellCopyText));
  }
  return { headers, rows };
}

// recheckStore asks again whether the store is empty, so that #empty doesn't
// outlive the first records: a query doesn't refresh the session. A newer
// session drops the answer; a failed request leaves the page as it is.
async function recheckStore() {
  const held = session;
  try {
    const fresh = await apiCall("GET", "/api/session");
    if (session !== held) return;
    session = fresh;
    syncShown();
  } catch {
    // the next query asks again
  }
}

// shownView is the view of the result that renderResult showed last.
let shownView = "";

// downShown: the last result shown read downward (readsDown).
let downShown = false;

// renderResult shows a query result in the view it was run for.
function renderResult(result, place) {
  if (storeEmpty(session)) recheckStore();
  const view = result.view || "samples";
  shownView = view;
  $("more").hidden = true; // render shows it for a samples batch that has more
  $("cut-note").hidden = true; // shown when Top or Rows left rows out
  $("start-line").hidden = $("end-line").hidden = true; // render shows them for logs that read downward
  $("table").hidden = view === "graph";
  $("graph").hidden = view !== "graph";
  // A graph's answer is its series: it has no rows, even when records match.
  const shown = view === "graph" ? result.graph && result.graph.series : result.rows;
  syncNoRecords(!shown || shown.length === 0, result);
  if (view !== "samples") closeColumnMenu(); // the menu is of a samples column
  if (view === "table") renderTable(result);
  else if (view === "graph") renderGraph(result);
  else render(result, place);
  // Rows that read downward leave the scroll at their end; any others open at
  // the top.
  const down = view === "samples" && readsDown();
  if (downShown && !down) $("results").scrollTop = document.scrollingElement.scrollTop = 0;
  downShown = down;
}

// metricLabel names an aggregate: "count", or its operator and field.
export function metricLabel(a) {
  if (!a || a.op === "count") return "count";
  if (fieldless(a.op)) return METRIC_LABELS[a.op] || a.op;
  const f = fieldByPath(a.field);
  return a.op + " " + ((f && f.label) || a.field);
}

// tableHeaderCell is a column header with a resize grip but no remove button.
function tableHeaderCell(c, names) {
  const th = el("th");
  th.dataset.path = c.path;
  th.title = c.path + " : " + c.type + (c.total ? "\n% is the share of the total over all groups, those not shown included" : "");
  const inner = el("div", "th-inner");
  inner.append(breakable(colName(c, names)));
  const grip = el("span", "col-resize");
  grip.title = "drag to resize · double-click to fit";
  if (!c.group) th.dataset.temp = "1"; // a metric: not a schema field
  th.append(inner, resizeGrip(th));
  return th;
}

// renderTable shows grouped results: one row per group, no expansion.
function renderTable(result) {
  const head = $("head");
  const names = headings(result.columns.map((c) => c.path));
  head.replaceChildren(...result.columns.map((c) => tableHeaderCell(c, names)));
  const body = $("body");
  body.replaceChildren();
  for (const row of result.rows) {
    const tr = el("tr");
    result.columns.forEach((c, i) => {
      const td = el("td", NUMERIC.has(c.type) ? "num" : "");
      const cell = row.cells[i];
      if (c.group && (!cell || cell.v === null || cell.v === undefined) && !(cell && cell.bad)) {
        const none = el("span", "muted", "(empty)");
        td.append(isBranchPath(c.path) ? branchLinked(none, cell, true) : none);
      } else {
        // The error-rate metric is a fraction shown as a percentage; a group-by
        // column that happens to be named error_rate is the user's data.
        const rate = !c.group && c.path === "error_rate" && cell && typeof cell.v === "number";
        td.append(traceLinked(rate ? el("span", "", percent(cell.v)) : visualize(cell, c), cell, c.path, row));
        addSQLCopy(td, cell, c);
        const share = shareText(cell && cell.v, c.total);
        if (share) {
          // The space is outside the box, so selected text reads "600 60.0%".
          const s = el("span", "share muted", " ");
          s.append(el("span", "", share));
          td.append(s);
        }
      }
      tr.append(td);
    });
    body.append(tr);
  }
  const n = result.groups || 0;
  let foot = n.toLocaleString() + " " + (n === 1 ? "group" : "groups") + " · " + result.matched.toLocaleString() + " records match";
  if (result.truncated) foot += " · showing the top " + result.rows.length.toLocaleString();
  $("summary").textContent = result.streamTotal ? foot : noneStored();
  // Under the last row too: the summary is easy to miss, and a group that
  // ranks below Top looks absent rather than cut.
  const note = $("cut-note");
  note.hidden = !result.truncated;
  if (result.truncated) {
    note.textContent = "Showing the top " + result.rows.length.toLocaleString() + " of " + n.toLocaleString() +
      " groups, by " + metricLabel(state.order) + (state.order && state.order.asc ? " ascending" : "") +
      ". Raise Top to see more.";
  }
  applyWidths();
}

// percent shows a fraction as a percentage with one decimal: 0.125 -> 12.5%.
const percent = (v) => (v * 100).toLocaleString(undefined, { minimumFractionDigits: 1, maximumFractionDigits: 1 }) + "%";

// metricFormat returns a labeller for values of a metric column: durations in
// the column's unit, other numbers grouped with at most three decimals.
function metricFormat(col) {
  if (col && col.type === "duration") return (v) => formatDuration(v, col.unit);
  if (col && col.path === "error_rate") return percent;
  return (v) => v.toLocaleString(undefined, { maximumFractionDigits: 3 });
}

// renderGraph draws the time series of a graph result.
function renderGraph(result) {
  const g = result.graph || { series: [], starts: [] };
  autoBucket = state.bucket === "auto" ? g.bucket || "" : "";
  drawBucket();
  drawGraph($("graph"), g, metricFormat(g.metric), state.chart === "stacked" && stackable(state.plot));
  const n = (g.series || []).length;
  let foot = result.matched.toLocaleString() + " records match";
  if (g.bucket && (g.starts || []).length) foot += " · " + g.starts.length.toLocaleString() + " buckets of " + g.bucket;
  if (n) foot += " · " + n + " series";
  if (g.groups > g.top) {
    foot += " · top " + g.top + " of " + g.groups.toLocaleString() + " groups, the rest in other";
    if (state.top > g.top) foot += " (the graph draws at most " + g.top + ")";
  }
  $("summary").textContent = result.streamTotal ? foot : noneStored();
}

// lastAdaptive is the adaptive column paths of the previous Samples result,
// in the order shown: a new result keeps them in that order and adds new
// ones last, so columns do not jump when the range changes.
let lastAdaptive = [];

// onShow is what the last Samples result with records showed: { key, paths },
// key its resultKey. Each query sends the paths as keep, so an edited filter,
// search or range doesn't swap the columns. applyQuery and resetQueryParts
// (another favorite, app, mode or history entry) clear it, which lets the
// server choose the columns anew.
let onShow = null;

// withKeep adds the columns on show to the samples request q.
function withKeep(q) {
  if (q.view !== "samples" || !onShow || onShow.key !== resultKey()) return q;
  return Object.assign({}, q, { keep: onShow.paths });
}

// orderAdaptive reorders result's adaptive columns (and their cells) in the
// slots they already occupy; the pinned columns stay where they are.
function orderAdaptive(result) {
  if (!Array.isArray(result.columns)) return;
  const slots = [];
  result.columns.forEach((c, i) => {
    if (c.adaptive) slots.push(i);
  });
  if (!slots.length) return;
  const order = stableAdaptive(lastAdaptive, slots.map((i) => result.columns[i].path));
  lastAdaptive = order;
  const at = new Map(slots.map((i) => [result.columns[i].path, i]));
  const from = order.map((p) => at.get(p));
  const cols = result.columns.slice();
  slots.forEach((slot, k) => {
    cols[slot] = result.columns[from[k]];
  });
  const move = (arr) => {
    const out = arr.slice();
    slots.forEach((slot, k) => {
      out[slot] = arr[from[k]];
    });
    return out;
  };
  result.columns = cols;
  for (const row of result.rows || []) if (Array.isArray(row.cells)) row.cells = move(row.cells);
}

// asked is what the state asks for besides its columns. Two results whose key
// is equal hold the same rows but for what arrived in between. query is the
// request itself, a copy: the state's parts are edited in place.
function asked() {
  const { view, source, sort, filters, search, range } = state;
  return {
    reading: isReading(view, source, sort),
    toNow: !range.to || range.to === "now",
    key: JSON.stringify([resultKey(), view, sort, filters, search, range, rowLimit()]),
    query: structuredClone(withKeep(request(state))),
  };
}

// readsDown reports whether the rows on show are in the reading order. It goes
// by their own query: ORDER may hold a choice not applied yet.
const readsDown = () => !!(lastResult && lastResult.asked && lastResult.asked.reading);

// ---- the reader's place ----

// scrollBox is what scrolls the rows: #results in a wide window, the page in a
// narrow one.
function scrollBox() {
  const r = $("results");
  return r.scrollHeight > r.clientHeight + 1 ? r : document.scrollingElement;
}

// anchoringOff stops the browser's own scroll anchoring for the frame of a
// change that sets the scroll itself, or the move could be corrected twice.
function anchoringOff() {
  $("results").style.overflowAnchor = "none";
  requestAnimationFrame(() => requestAnimationFrame(() => {
    $("results").style.overflowAnchor = "";
  }));
}

// keepPlace runs change and scrolls so that anchor, an element of the table,
// stays at the same height on screen.
function keepPlace(anchor, change) {
  anchoringOff();
  const top = anchor.getBoundingClientRect().top;
  change();
  if (anchor.isConnected) scrollBox().scrollTop += anchor.getBoundingClientRect().top - top;
}

// placeOnShow is where the reader is in rows that read downward: { end: true }
// with the last one in view, else the first visible row and its height on
// screen, { seq, top }. null in another order, or with no row on show.
function placeOnShow() {
  const body = $("body");
  if (!readsDown() || !body.querySelector("tr.row") || !body.getClientRects().length) return null;
  const page = scrollBox() !== $("results");
  const view = $("results").getBoundingClientRect();
  if (body.lastElementChild.getBoundingClientRect().bottom <= (page ? innerHeight : view.bottom) + 1) return { end: true };
  const tr = firstVisibleRow();
  return tr && { seq: tr.dataset.seq, top: tr.getBoundingClientRect().top };
}

// firstVisibleRow is the first record's row in view, or partly in view; null
// with none.
function firstVisibleRow() {
  // In a wide window the headings stay over the rows.
  const from = scrollBox() !== $("results") ? 0 : $("head").firstElementChild.getBoundingClientRect().bottom;
  for (const tr of $("body").querySelectorAll("tr.row")) if (tr.getBoundingClientRect().bottom > from + 1) return tr;
  return null;
}

// toPlace scrolls back to place, which placeOnShow returned; to the end when
// its row is gone.
function toPlace(place) {
  anchoringOff();
  const tr = place.seq && $("body").querySelector('tr.row[data-seq="' + CSS.escape(place.seq) + '"]');
  const box = scrollBox();
  if (tr) box.scrollTop += tr.getBoundingClientRect().top - place.top;
  else box.scrollTop = box.scrollHeight;
}

// holdPlace runs change, which may change the rows' heights, and keeps the
// place of logs that read downward.
function holdPlace(change) {
  const place = placeOnShow();
  change();
  if (place) toPlace(place);
}

// leftPlace is the place in rows that another view hides, until they show again
// (syncView).
let leftPlace = null;

// endWaits: rows that open at their end were drawn while the table wasn't
// displayed; watchTableShown scrolls to it when the table shows.
let endWaits = false;

// render shows a samples result. Logs that read downward go to place (none: to
// their end); any other order leaves the scroll as it is.
export function render(result, place = null) {
  orderAdaptive(result);
  lastResult = result;
  lastResultKey = resultKey();
  toggled.clear();
  // A result with no records may show every pin, absent ones too: keep the
  // columns of the one before.
  // Past the tally the server shows a built-in's absent pins too: those count
  // as on show only once some record held them or the user added them.
  if (result.matched > 0) {
    const was = onShow && onShow.key === lastResultKey ? onShow.paths : [];
    const counts = result.fieldCounts || {};
    const partial = result.fieldCountsOf < result.matched;
    onShow = { key: lastResultKey, paths: result.columns.map((c) => c.path).filter((p, i) =>
      !partial || result.columns[i].adaptive || counts[p] > 0 || was.includes(p)) };
  }
  const head = $("head");
  head.replaceChildren();
  const names = headings(result.columns.map((c) => c.path));
  for (const c of result.columns) head.append(headerCell(c, names));
  drawSort(); // the headers' arrows and the Order control show one order
  $("body").replaceChildren();
  appendRows(result.rows, result.columns);
  renderSamplesFooter(result);
  renderColumnNames();
  renderRestore();
  applyWidths();
  refreshColumnMenu();
  // After applyWidths, which changes the rows' heights.
  leftPlace = null;
  endWaits = readsDown() && widthsStale;
  if (readsDown() && !endWaits) toPlace(place || { end: true });
}

// sourceNoun names the mode's records: spans or log records.
const sourceNoun = () => (state.source === "otel" ? "spans" : "log records");

// noneStored is the summary when the app and focus on show hold no record of
// the mode, whatever the filters. The database isn't empty then: #empty shows
// in place of the results when it is (syncShown).
const noneStored = () => "No " + sourceNoun() + " stored for this selection";

// isSpanKind reports whether column path holds a span's kind, stored lower
// case and shown upper case: "span.kind", or "kind" in Spans mode (the
// inferred field the span records carry).
const isSpanKind = (path) => path === "span.kind" || (path === "kind" && state.source === "otel");

// appendRows adds the rows of records before the row before, or at the end.
function appendRows(rows, columns, before = null) {
  const body = $("body");
  for (const row of rows) {
    const tr = el("tr", "row");
    tr.dataset.seq = String(row.seq);
    columns.forEach((c, i) => {
      const td = el("td", NUMERIC.has(c.type) ? "num" : isSpanKind(c.path) ? "upper" : "");
      td.append(traceLinked(cellNode(row, row.cells[i], c), row.cells[i], c.path, row));
      addSQLCopy(td, row.cells[i], c);
      addStackTitle(td, row.cells[i], c);
      tr.append(td);
    });
    tr.addEventListener("click", () => toggleDetail(tr, columns.length));
    body.insertBefore(tr, before);
  }
}

// renderSamplesFooter shows the counts, the note under the last row, and the
// batch buttons: Load next while the sorted matches go on past this batch,
// First after the first. Logs that read downward have a line of their own
// above and below instead.
function renderSamplesFooter(result) {
  const off = result.offset || 0;
  const shown = result.rows.length;
  const span = shown ? (off + 1).toLocaleString() + "–" + (off + shown).toLocaleString() : "none";
  $("summary").textContent = !result.streamTotal ? noneStored() : result.matched.toLocaleString() + " of " + result.streamTotal.toLocaleString() + " " +
    sourceNoun() + " match · showing " + (off ? span : shown.toLocaleString());
  drawLimit();
  if (readsDown()) {
    $("more").hidden = $("cut-note").hidden = true;
    drawStartLine(result);
    drawEndLine(shown > 0);
    return;
  }
  $("more").hidden = !result.truncated && !off;
  $("more-first").hidden = !off;
  $("more-btn").hidden = !result.truncated;
  if (result.truncated) {
    const next = Math.min(rowLimit(), result.matched - off - shown);
    $("more-btn").textContent = "Load next " + next.toLocaleString() + " ▶";
  }
  // Under the last row: rows past this batch are easy to miss in the summary.
  const note = $("cut-note");
  note.hidden = !result.truncated && !off;
  note.textContent = "Showing records " + span + " of " + result.matched.toLocaleString() + "." +
    (result.truncated ? " Raise Rows or load the next batch to see more." : "");
}

// drawStartLine shows the line above logs that read downward while earlier
// matches are left out: without it the text looks as if it began there.
function drawStartLine(result) {
  const n = result.remaining || 0;
  $("start-line").hidden = !n;
  if (!n) return;
  const more = olderRequest(result, result.rows, result.asked.query.limit);
  $("start-text").textContent = "▲ " + n.toLocaleString() + " earlier " + (n === 1 ? "line" : "lines") + " not shown" +
    (more ? "" : ". " + MAX_ROWS.toLocaleString() + " rows shown; narrow the time range to see older ones");
  $("start-older").hidden = !more;
  if (more) $("start-older").textContent = "Load " + Math.min(more.limit, n).toLocaleString() + " older";
  $("start-older").disabled = olderFor === result;
  $("start-first").textContent = allTime(result.asked.query.range) ? "Go to the oldest line" : "Go to the start of the range";
}

// allTime reports whether range has no start.
const allTime = (range) => !range.from || range.from === "all";

// downQuery is the request of base, logs that read downward, for more of the
// same: its columns, and its From as the time it resolved to, so that a
// relative range moving on leaves out no row on show. To stays as asked: a row
// whose clock runs ahead is past serve's now.
function downQuery(base) {
  const q = structuredClone(base.asked.query);
  if (!allTime(q.range)) q.range.from = exactRange(q.range, base, "").from || q.range.from;
  return Object.assign(q, { columns: base.columns.map((c) => c.path), fill: false });
}

// olderFor is the result that a Load older on its way is for.
let olderFor = null;

// loadOlder adds the matches before the oldest line above it, without moving
// the text on show. A new query drops its answer.
async function loadOlder() {
  const base = lastResult;
  if (!readsDown() || olderFor === base || branchCarried()) return;
  const more = olderRequest(base, base.rows, base.asked.query.limit);
  if (!more) return;
  const q0 = querySeq;
  const l0 = listSeq;
  const mine = ++moreSeq;
  const live = () => q0 === querySeq && l0 === listSeq && mine === moreSeq && lastResult === base;
  olderFor = base;
  $("start-older").disabled = true;
  try {
    const res = await api("POST", "/api/query", Object.assign(downQuery(base), more));
    if (!live()) return;
    clearError();
    const at = base.columns.map((c) => res.columns.findIndex((x) => x.path === c.path));
    for (const row of res.rows) row.cells = at.map((i) => row.cells[i] || { v: null });
    keepPlace(firstVisibleRow() || $("body").firstElementChild, () => {
      appendRows(res.rows, base.columns, $("body").firstElementChild);
      base.rows = res.rows.concat(base.rows);
      base.remaining = res.remaining || 0;
      renderSamplesFooter(base);
      applyWidths();
    });
  } catch (err) {
    if (live()) showError(err.message);
  } finally {
    if (olderFor === base) {
      olderFor = null;
      if (lastResult === base) $("start-older").disabled = false;
    }
  }
}

// goToStart shows the range from its oldest match on, as a history entry of
// its own.
function goToStart() {
  pushEntry();
  state.sort = orderChoices("samples", "log").find((c) => c.value === "oldest").sort;
  runQuery();
}

// drawEndLine shows the line under logs that read downward, so that a still
// list isn't taken for a quiet app.
function drawEndLine(shown) {
  $("end-line").hidden = !shown;
  const { toNow } = lastResult.asked;
  const t = lastResult.asked.at = lastResult.asked.at || new Date(); // Load older brings nothing newer
  $("end-text").textContent = toNow
    ? "newest as of " + pad(t.getHours()) + ":" + pad(t.getMinutes()) + ":" + pad(t.getSeconds())
    : "end of the range";
  $("end-live").hidden = !toNow || noLive();
}

// loadBatch replaces the rows with the batch at offset (the next one, or
// the first again), keeping the shown columns. A new query, or a newer
// batch, drops its answer.
let moreSeq = 0;

async function loadBatch(next) {
  const base = lastResult;
  if (!base || (base.view && base.view !== "samples") || groupedList() || branchCarried()) return;
  const offset = next ? (base.offset || 0) + base.rows.length : 0;
  const q0 = querySeq;
  const l0 = listSeq;
  const mine = ++moreSeq;
  const buttons = [$("more-btn"), $("more-first")];
  for (const b of buttons) b.disabled = true;
  try {
    const columns = base.columns.map((c) => c.path);
    const q = listQuery();
    delete q.reading; // an order picked but not applied: the batches on show go newest first
    const res = await api("POST", "/api/query", Object.assign(q, { columns, offset, fill: false }));
    if (q0 !== querySeq || l0 !== listSeq || mine !== moreSeq || lastResult !== base) return;
    res.offset = offset;
    const adaptive = new Set(base.columns.filter((c) => c.adaptive).map((c) => c.path));
    for (const c of res.columns) if (adaptive.has(c.path)) c.adaptive = true;
    render(res);
    $("results").scrollTop = 0;
  } catch (err) {
    if (q0 === querySeq && mine === moreSeq) showError(err.message);
  } finally {
    for (const b of buttons) b.disabled = false;
  }
}

function validLimit(n) {
  return Number.isInteger(n) && n >= 1 && n <= MAX_ROWS;
}

// rowLimit is the rows asked for: LIMIT, or the view's and source's default.
const rowLimit = () => state.limit || defaultLimit(state.view, state.source);

function drawLimit() {
  $("limit").value = String(rowLimit());
}

function wireLimit() {
  const input = $("limit");
  drawLimit();
  input.addEventListener("change", () => {
    const n = Number(input.value);
    if (!validLimit(n)) {
      drawLimit();
      return;
    }
    state.limit = n === defaultLimit(state.view, state.source) ? 0 : n;
    markPending();
  });
  input.addEventListener("input", () => markPending());
  $("more-btn").addEventListener("click", () => loadBatch(true));
  $("more-first").addEventListener("click", () => loadBatch(false));
  $("start-older").addEventListener("click", loadOlder);
  $("start-first").addEventListener("click", goToStart);
}

// colName is a column's shown name: its label, else its heading (headings). The
// server sends the path as the label when none is set.
function colName(c, names) {
  if (c.label && c.label !== c.path) return c.label;
  return names[c.path] || c.path;
}

// breakable renders text with a line-break opportunity after each period or
// "…", so
// a long dotted path wraps instead of setting the column's minimum width.
function breakable(text) {
  const s = el("span", "th-label");
  text.split(/(?<=[.…])/).forEach((part, i, all) => {
    s.append(document.createTextNode(part));
    if (i < all.length - 1) s.append(document.createElement("wbr"));
  });
  return s;
}

const SVG = "http://www.w3.org/2000/svg";

// ICONS are 16×16 stroke paths for the column menu's icon row.
const ICONS = {
  show: ["M2 8s2.2-4 6-4 6 4 6 4-2.2 4-6 4-6-4-6-4z", "M8 6.3a1.7 1.7 0 1 0 0 3.4 1.7 1.7 0 1 0 0-3.4"],
  hide: ["M2 8s2.2-4 6-4 6 4 6 4-2.2 4-6 4-6-4-6-4z", "M8 6.3a1.7 1.7 0 1 0 0 3.4 1.7 1.7 0 1 0 0-3.4", "M2.5 13.5l11-11"],
  fit: ["M2.5 3v10", "M13.5 3v10", "M5 8h6", "M6.8 6.2L5 8l1.8 1.8", "M9.2 6.2L11 8l-1.8 1.8"],
  wrap: ["M2 4h12", "M2 8h9.5a2 2 0 0 1 0 4H8", "M9.5 10.5L8 12l1.5 1.5", "M2 12h3.5"],
  crop: ["M2 4h12", "M2 8h12", "M2 12h8", "M12 12h.5", "M13.8 12h.2"],
};

// VCR are the move buttons' glyphs; U+FE0E asks for the text form, not emoji.
const VCR = { first: "\u23EE\uFE0E", left: "\u25C0\uFE0E", right: "\u25B6\uFE0E", last: "\u23ED\uFE0E" };

function icon(name) {
  const svg = document.createElementNS(SVG, "svg");
  svg.setAttribute("viewBox", "0 0 16 16");
  svg.setAttribute("width", "15");
  svg.setAttribute("height", "15");
  svg.setAttribute("aria-hidden", "true");
  for (const d of ICONS[name]) {
    const p = document.createElementNS(SVG, "path");
    p.setAttribute("d", d);
    p.setAttribute("fill", "none");
    p.setAttribute("stroke", "currentColor");
    p.setAttribute("stroke-width", "1.3");
    p.setAttribute("stroke-linecap", "round");
    p.setAttribute("stroke-linejoin", "round");
    svg.append(p);
  }
  return svg;
}

function headerCell(c, names) {
  const th = el("th");
  th.dataset.path = c.path;
  th.title = c.path + " : " + c.type + (c.adaptive ? " (adaptive: added automatically)" : "");
  if (c.adaptive) th.classList.add("adaptive");
  const inner = el("div", "th-inner");
  const label = breakable(colName(c, names));
  label.classList.add("th-menu");
  label.tabIndex = 0;
  label.setAttribute("role", "button");
  label.setAttribute("aria-haspopup", "true");
  label.addEventListener("click", () => openColumnMenu(c.path, label));
  label.addEventListener("keydown", (e) => {
    if (e.key !== "Enter" && e.key !== " ") return;
    e.preventDefault();
    openColumnMenu(c.path, label);
  });
  inner.append(label, sortArrows(c.path));
  th.append(inner, resizeGrip(th));
  return th;
}

// ---- column widths ----
// A dragged width lasts as long as the browser tab, by source and path
// (widths.js). Table-view metric columns are not fields: their widths last
// until another favorite, mode or app.

const widths = tabWidths(opened("sessionStorage"));
let tempWidths = {};

function resizeGrip(th) {
  const grip = el("span", "col-resize");
  grip.title = "drag to resize · double-click to fit";
  grip.addEventListener("pointerdown", (e) => startResize(e, th));
  grip.addEventListener("dblclick", () => {
    const path = th.dataset.path;
    if (th.dataset.temp) {
      delete tempWidths[path];
      applyWidths();
    } else {
      saveWidth(path, 0);
    }
  });
  return grip;
}

function savedWidths() {
  return Object.assign(widths.all(state.source), tempWidths);
}

// saveWidth keeps path's width (0 = natural) for this tab and lays the rows
// out again.
function saveWidth(path, px) {
  widths.set(state.source, path, px);
  holdPlace(applyWidths);
}

// applyWraps marks the cells of columns set to wrap; the others crop. It
// returns, per column, whether it wraps.
function applyWraps(ths) {
  const wrap = ths.map((th) => !th.dataset.temp && !!(fieldByPath(th.dataset.path) || {}).wrap);
  for (const tr of $("body").children) {
    if (tr.classList.contains("detail")) continue;
    Array.from(tr.children).forEach((td, i) => td.classList.toggle("wrap", !!wrap[i]));
  }
  return wrap;
}

// AUTO_MAX_CH caps a column sized from its content, in characters of the
// table font, so one long value doesn't make the column as wide as itself.
// message and columns set to wrap are not capped.
const AUTO_MAX_CH = 40;

let chPx = 0;

// autoMaxPx is AUTO_MAX_CH in pixels of the table's monospace font.
function autoMaxPx() {
  if (!chPx) {
    const probe = el("span", "", "0".repeat(100));
    probe.style.cssText = "position:absolute;visibility:hidden;white-space:pre;font-family:var(--mono);font-size:12.5px";
    document.body.append(probe);
    chPx = probe.getBoundingClientRect().width / 100;
    probe.remove();
  }
  return Math.round(AUTO_MAX_CH * chPx);
}

// capped reports whether a column without a dragged width is held to
// autoMaxPx.
function capped(th, i, wrap) {
  return th.dataset.path !== "message" && !wrap[i];
}

// applyWidths lays the table out from its content, then, if any column has a
// dragged width or a content width over autoMaxPx, freezes every column at
// its width (dragged, capped or natural) with a fixed table layout so a
// column can be narrower than its content; a value cut short by the cap gets
// its full text as a tooltip. It sets each column's crop or wrap first, since
// that changes the natural widths.
// widthsStale marks a layout skipped while the table was not displayed (a
// live run re-renders behind the trace or aggregate view, where every column
// measures 0 px); watchTableShown redoes it when the table shows again.
let widthsStale = false;

function applyWidths(extra) {
  if (inLive()) {
    layoutLive();
    return;
  }
  const table = $("table");
  if (!table.getClientRects().length) {
    widthsStale = true;
    return;
  }
  widthsStale = false;
  const ths = Array.from($("head").children);
  const wrap = applyWraps(ths);
  const w = Object.assign(savedWidths(), extra || {});
  table.classList.remove("fixed");
  table.style.width = "";
  for (const th of ths) th.style.width = "";
  renderRestore();
  const natural = ths.map((th) => th.getBoundingClientRect().width);
  const max = autoMaxPx();
  const cut = ths.map((th, i) => !(th.dataset.path in w) && capped(th, i, wrap) && natural[i] > max);
  if (!ths.some((th) => th.dataset.path in w) && !cut.some(Boolean)) return;
  let total = 0;
  ths.forEach((th, i) => {
    const px = th.dataset.path in w ? w[th.dataset.path] : cut[i] ? max : natural[i];
    th.style.width = px + "px";
    total += px;
  });
  table.style.width = total + "px";
  table.classList.add("fixed");
  if (!cut.some(Boolean)) return;
  // Every cell is measured before any title is set, so reads and writes of
  // the layout don't alternate.
  const cropped = [];
  for (const tr of $("body").children) {
    if (tr.classList.contains("detail")) continue;
    Array.from(tr.children).forEach((td, i) => {
      if (cut[i] && !td.title && td.scrollWidth > td.clientWidth) cropped.push(td);
    });
  }
  for (const td of cropped) td.title = td.textContent;
}

function watchTableShown() {
  new ResizeObserver(() => {
    if (!widthsStale || !$("table").getClientRects().length) return;
    applyWidths();
    if (endWaits && readsDown() && !widthsStale) toPlace({ end: true });
    endWaits = false;
  }).observe($("results"));
}

const MIN_COL = 40;

function startResize(e, th) {
  if (e.button !== 0) return;
  if (lastResultKey !== resultKey()) return;
  e.preventDefault();
  const path = th.dataset.path;
  const startX = e.clientX;
  const startW = th.getBoundingClientRect().width;
  const place = placeOnShow();
  applyWidths({ [path]: startW });
  const table = $("table");
  const tableW = parseFloat(table.style.width);
  const grip = e.currentTarget;
  grip.setPointerCapture(e.pointerId);
  document.body.classList.add("resizing");
  let width = startW;
  const move = (ev) => {
    width = Math.max(MIN_COL, Math.round(startW + ev.clientX - startX));
    th.style.width = width + "px";
    table.style.width = tableW - startW + width + "px";
    if (place) toPlace(place);
  };
  const up = () => {
    grip.removeEventListener("pointermove", move);
    grip.removeEventListener("pointerup", up);
    grip.removeEventListener("pointercancel", up);
    document.body.classList.remove("resizing");
    if (width === startW) {
      // A press and release with no movement is a click (a double-click on
      // the grip delivers two): never save a width for it.
      applyWidths();
      if (place) toPlace(place);
    } else if (th.dataset.temp) {
      tempWidths[path] = width;
    } else {
      saveWidth(path, width);
    }
  };
  grip.addEventListener("pointermove", move);
  grip.addEventListener("pointerup", up);
  grip.addEventListener("pointercancel", up);
}

// renderRestore shows the restore button while anything is pinned or hidden
// or Adaptive is off, and keeps the Adaptive checkbox in step with state.
function renderRestore() {
  $("col-restore").hidden = inLive() ? stable(state.liveColumns) === stable(defaultQuery(state.source).columns)
    : !state.columns.length && !state.hide.length && fillOn(state);
  $("col-all").hidden = !unshownFields().length;
  $("col-adaptive").checked = fillOn(state);
}

// toggleAdaptive turns the interval's added columns on or off. Off pins the
// adaptive columns on show after the pins, so the table stays as it is.
function toggleAdaptive() {
  closeColumnMenu();
  if ($("col-adaptive").checked) {
    state.fill = true;
  } else {
    const adaptive = shownColumns().filter((c) => c.adaptive).map((c) => c.path);
    state.columns = state.columns.concat(adaptive.filter((p) => !state.columns.includes(p)));
    state.fill = false;
  }
  runQuery();
}

// unshownFields are the schema's fields, not hidden, that are not shown as
// columns, by path.
function unshownFields() {
  const shown = new Set(currentColumns());
  return schemaFields()
    .filter((f) => !f.hidden && !shown.has(f.path) && !isOriginal(state.source, f.path))
    .map((f) => f.path)
    .sort();
}

// showAllColumns keeps the shown columns in order and adds every other field.
function showAllColumns() {
  setPins([...currentColumns(), ...unshownFields()], []);
}

// preOf is a <pre> whose http(s) URLs are links.
function preOf(text) {
  const p = el("pre");
  p.append(linkify(String(text)));
  return p;
}

async function toggleDetail(tr, span) {
  const next = tr.nextElementSibling;
  if (next && next.classList.contains("detail")) {
    next.remove();
    tr.classList.remove("open");
    return;
  }
  const d = el("tr", "detail");
  const td = el("td");
  td.colSpan = span;
  td.append(el("span", "", "loading…"));
  d.append(td);
  // The detail can change the columns' widths, and so where the lines above
  // the row wrap.
  keepPlace(tr, () => {
    tr.classList.add("open");
    tr.after(d);
  });
  const box = el("div");
  await fillRecordDetail(box, tr.dataset.seq);
  keepPlace(tr, () => td.replaceChildren(box));
}

// detailSection is a collapsible titled block of a record's detail.
function detailSection(title, body, open) {
  const box = el("details", "detail-sec");
  box.open = open;
  box.append(el("summary", "", title), body);
  return box;
}

// fillRecordDetail replaces container's children with record seq: its SQL
// fields formatted and coloured, its multiline fields as they are, then the
// raw record, each in a section that
// opens and closes; recordOpen sets whether the raw record starts open. An
// error shows in place. It resolves to the answer, null on an error.
export async function fillRecordDetail(container, seq, { recordOpen = true, context = true } = {}) {
  try {
    const rec = await api("GET", "/api/record?seq=" + encodeURIComponent(seq));
    container.replaceChildren();
    for (const path of Object.keys(rec.sql || {}).sort()) {
      const toks = rec.sqlTokens && rec.sqlTokens[path];
      let pre = preOf(rec.sql[path]);
      if (Array.isArray(toks)) {
        pre = el("pre");
        pre.append(sqlSpan(toks, rec.sql[path]));
      }
      const sec = detailSection(path + " (SQL)", pre, true);
      const sql = String(rec.sql[path]);
      sec.querySelector("summary").append(copyButton(() => sql, { cls: "sum-copy" }));
      container.append(sec);
    }
    for (const path of Object.keys(rec.text || {}).sort()) {
      const text = String(rec.text[path]);
      const sec = detailSection(path, preOf(text), true);
      sec.querySelector("summary").append(copyButton(() => text, { title: "copy text", cls: "sum-copy" }));
      container.append(sec);
    }
    if (context) container.append(contextSection(container, seq));
    let raw = preOf(rec.raw);
    if (Array.isArray(rec.rawTokens)) {
      raw = el("pre");
      raw.append(sqlSpan(rec.rawTokens, rec.raw));
    }
    container.append(detailSection("record", raw, recordOpen));
    return rec;
  } catch (err) {
    container.replaceChildren(el("span", "bad", err.message));
    return null;
  }
}

let contextSeq = 0;

// contextSection is the "context" block of a record's detail: the log records
// around it, 3 each way to start. It starts loading at once and fills in when
// the answer comes.
function contextSection(container, seq) {
  const body = el("div", "ctx");
  body.append(el("span", "", "loading…"));
  const sec = detailSection("context", body, true);
  fillContext(container, sec, body, seq, 3, 3);
  return sec;
}

function contextRow(it, anchor) {
  const row = el("div", "ctx-row" + (anchor ? " anchor" : ""));
  const t = it.time ? toDate(it.time) : null;
  row.append(el("span", "ctx-time", t && !isNaN(t) ? localTime(t) : ""));
  row.append(el("span", "sev sev-" + severityClass(it.severity_text, it.severity_number), it.severity_text || severityName(it.severity_number) || "-"));
  const msg = el("span", "ctx-msg");
  msg.append(firstLine(it.message || ""));
  row.append(msg);
  return row;
}

function moreButton(label, onClick) {
  const b = el("button", "ctx-more", label);
  b.type = "button";
  b.addEventListener("mousedown", (e) => e.preventDefault());
  b.addEventListener("click", onClick);
  return b;
}

// fillContext fetches /api/context for seq with the given counts and draws it
// into body. Each call takes the next number and stores it on container; an
// answer is dropped when a newer call for that container started. Errors show
// in the section; the page's error banner is never touched.
async function fillContext(container, sec, body, seq, before, after) {
  const mine = ++contextSeq;
  container._contextSeq = mine;
  let c;
  try {
    c = await api("GET", "/api/context?seq=" + encodeURIComponent(seq) + "&before=" + before + "&after=" + after);
  } catch (err) {
    if (container._contextSeq !== mine) return;
    if (err.status === 400) {
      sec.remove(); // a span record has no context
      return;
    }
    body.replaceChildren(el("span", "bad", err.message));
    return;
  }
  if (container._contextSeq !== mine) return;
  sec.querySelector("summary").textContent = c.scope === "run" ? "context (same run)" : "context (same service)";
  const redraw = (b, a) => fillContext(container, sec, body, seq, b, a);
  const rows = [];
  if (c.moreBefore && before < 200) rows.push(moreButton("▲ 10 more", () => redraw(Math.min(before + 10, 200), after)));
  const add = (it, isAnchor) => {
    const row = contextRow(it, isAnchor);
    const item = el("div", "ctx-item");
    item.append(row);
    if (!isAnchor) {
      row.classList.add("clickable");
      const sub = el("div", "ctx-detail");
      sub.hidden = true;
      row.addEventListener("click", async () => {
        if (!sub.hidden) {
          sub.hidden = true;
          row.classList.remove("open");
          return;
        }
        sub.hidden = false;
        row.classList.add("open");
        if (!sub.hasChildNodes()) {
          sub.append(el("span", "", "loading…"));
          await fillRecordDetail(sub, it.seq, { recordOpen: false, context: false });
        }
      });
      item.append(sub);
    }
    rows.push(item);
  };
  for (const it of c.before) add(it, false);
  add(c.anchor, true);
  for (const it of c.after) add(it, false);
  if (c.moreAfter && after < 200) rows.push(moreButton("▼ 10 more", () => redraw(before, Math.min(after + 10, 200))));
  body.replaceChildren(...rows);
}

let querySeq = 0;
let shownRequest = ""; // the request (JSON) of the results on screen

// A change in the Query pane's controls (all but Mode and View) or the
// search box doesn't run the query: it goes into state (a filter row, when
// Apply commits it) and turns Apply green (markPending). Apply, Enter in a
// text box, or any other run of the query takes every pending change.
// pendingRange: From or To changed, so the lists and an open aggregate
// must follow too. A branch picked in the Branch row waits in focus.js
// (applyBranchPick).
let pendingRange = false;

// sqlWaits: Apply is green only because SQL from a link or a remembered state
// waits for it. The URL holds that query, so leaving it loses nothing.
let sqlWaits = false;

function markPending(ranged = false) {
  if (ranged) pendingRange = true;
  sqlWaits = false;
  $("run-query").classList.add("pending");
}

// runQuery runs the query (or the Trace or Aggregate view) with the state
// as it is, which takes any pending change. After a new range or branch
// the lists follow it.
export async function runQuery() {
  const ranged = applyBranchPick() || pendingRange;
  pendingRange = false;
  sqlWaits = false;
  if (urlNotice && urlNotice.ran) urlNotice = null;
  else if (urlNotice) urlNotice.ran = true;
  $("run-query").classList.remove("pending");
  if (ranged) reloadLists();
  return runResults();
}

// resultsInFlight counts the runResults calls not yet settled: the
// favorites' counts wait for none (maybeFavCounts), so their scans never
// slow the rows the user is waiting for.
let resultsInFlight = 0;
// liveRun is the newest runResults call not yet settled, null for none: key
// is the focus (resultKey) it asks for, "" until a carried branch is settled.
let liveRun = null;

async function runResults() {
  resultsInFlight++;
  const run = { key: "" };
  liveRun = run;
  try {
    return await runResultsIn(run);
  } finally {
    resultsInFlight--;
    if (liveRun === run) liveRun = null;
    maybeFavCounts();
  }
}

let resolveSeq = 0; // the newest runResultsIn; an older one still waiting (a carried branch, prefixes) is dropped

// dropRuns drops the runs still out before the app, the mode or the history
// entry changes: the change runs its own query, and an older run would run
// the old query for the new focus.
function dropRuns() {
  dropSaveSoon();
  resolveSeq++;
  querySeq++;
  liveRun = null;
}

// resolvedTrace is the Trace row v ({ ids, op }) ready to load: with op
// "starts" its prefixes resolved to trace IDs, through /api/traces/resolve.
// null when a newer run superseded this one; a refused prefix marks the
// trace_id row with the answer's error and returns no IDs (the view's empty
// state: no stale view, no banner).
async function resolvedTrace(v, mine) {
  if (v.op !== "starts") return v;
  const none = { ids: [], op: "=" };
  if (!v.ids.length) return none;
  let ids;
  try {
    const got = await api("GET", "/api/traces/resolve?" + v.ids.map((id) => "id=" + encodeURIComponent(id)).join("&"));
    ids = got.ids || [];
  } catch (err) {
    if (mine !== resolveSeq) return null;
    if (viewRows) setFixedError(viewRows.ids, err.detail || err.message);
    return none;
  }
  if (mine !== resolveSeq) return null;
  if (viewRows) setFixedError(viewRows.ids, "");
  return { ids, op: ids.length > 1 ? "in" : "=" };
}

// liveBack: the next run follows Back or Forward to Live, which returns to the
// lines as they were left.
let liveBack = false;

// runLive opens the Live view's lines (live.js) for the state.
function runLive(key, back) {
  lastResult = null; // the columns and counts of a result aren't Live's
  lastResultKey = key;
  state.search = $("search").value; // it may hold text not applied before Live
  if (!state.liveColumns) {
    state.liveColumns = liveStart(onShow && onShow.key === key ? onShow.paths : [], state.columns, defaultQuery(state.source).columns);
  }
  saveURL();
  syncFavHead();
  $("summary").textContent = "";
  const owners = filterOwners();
  const { source, app, filters } = state;
  const query = withFocus({ source, app, filters });
  showLive(query, state.liveColumns, {
    // The one form a URL has, so an entry come back to compares equal.
    key: formatPageURL({ ...currentPage(), fav: undefined, query: { source, filters, view: "live" } }),
    search: state.search,
    back,
    // A refusal may come long after this run, with the rows redrawn since (a
    // field's format saved): then the rows of the same filters are the owners.
    onRefused: (err) => filterRefused(err,
      !rowsWait && key === resultKey() && sameFilter(state.filters, filters) ? filterOwners() : owners,
      () => keepLive(query)),
  });
  drawLiveColumns();
}

// liveSearched takes what is typed in the search box in Live.
function liveSearched() {
  state.search = $("search").value;
  searchLive(state.search);
  saveSoon();
}

// drawLiveColumns redraws what shows Live's columns outside the list.
function drawLiveColumns() {
  renderColumnNames();
  renderRestore();
  refreshColumnMenu();
}

async function runResultsIn(run) {
  const back = liveBack;
  liveBack = false;
  if (rowsWait) syncFilters();
  dropClearedFav();
  holdPlace(syncFavHead); // its line can come or go above the rows
  const mineResolve = ++resolveSeq;
  if (branchCarried()) {
    ++querySeq; // a query still out belongs to the place left
    await branchSettled();
    if (mineResolve !== resolveSeq) return; // a newer run superseded this one
  }
  run.key = resultKey();
  if (inLive()) {
    ++querySeq; // a record query still out must not land
    return runLive(run.key, back);
  }
  if (state.view === "trace") {
    ++querySeq; // a record query still out must not land
    const opts = traceOpts || urlSpanFocus();
    traceOpts = null;
    let v = state.trace;
    if (v.op === "starts") {
      saveURL(); // the prefixes stay in the URL while they resolve
      v = await resolvedTrace(v, mineResolve);
      if (!v) return;
    }
    const done = showTraces(v, v.ids.length || state.trace.op !== "starts" ? opts : {}); // sets the span and focus saveURL keeps
    saveURL();
    return done;
  }
  if (state.view === "sql") {
    ++querySeq; // a record query still out must not land
    saveURL();
    // The one place that decides whether SQL runs: Apply, or a view taken from
    // an AI client, marked this history entry with its text. A link didn't.
    const go = mayRunSQL(history.state, state.sql);
    if (state.sql && !go) {
      markPending();
      sqlWaits = true;
    }
    if (!go) setRail("query"); // the box and Apply, which the user needs now
    return showSQL(state.sql, { tests: focus.tests, run: go });
  }
  if (state.view === "aggregate") {
    ++querySeq; // a record query still out must not land
    saveURL();
    const owners = filterOwners();
    return showAggregate(aggRequest(), { refused: (err) => filterRefused(err, owners) });
  }
  saveURL();
  const mine = ++querySeq;
  const owners = filterOwners();
  if (state.view === "heatmap") return runHeatmapQuery(mine, owners);
  try {
    const sent = JSON.stringify(request(state));
    const key = resultKey();
    const now = asked();
    const result = await api("POST", "/api/query", now.query);
    if (mine !== querySeq) return; // a newer query superseded this one
    if (key !== resultKey()) return runResults(); // the focus changed meanwhile (loadLists adopted one)
    clearError();
    result.asked = now;
    // The same query again (Refresh, a column change) keeps the place.
    const again = lastResult && lastResult.asked && lastResult.asked.key === now.key;
    renderResult(result, again ? placeOnShow() : null);
    shownRequest = sent;
  } catch (err) {
    if (mine !== querySeq) return;
    const taken = filterRefused(err, owners);
    if (mine === querySeq) dropToggles(); // else the refused filter's run answers them
    if (!taken) showError(err.message);
  }
}

// aggRequest is the Aggregate view's POST /api/aggregate body: the query's
// request without what only shapes the records views (the view, columns,
// sort, LIMIT, grouping and metrics, the graph's settings) and without the
// search, whose box the view hides.
function aggRequest() {
  const {
    view, columns, hide, fill, sort, limit, offset, groupBy, aggregates, plot, order, top, chart, bucket, search, ...rest
  } = request(Object.assign({}, state));
  return rest;
}

// filterOwners lists, in state.filters' order (syncFilters), the row behind
// each filter and each of its alternatives, with the filter it sent.
function filterOwners() {
  return triples.filter((t) => t.filter).map((t) => ({
    t,
    f: t.filter,
    alts: t.alts.filter((a) => a.filter).map((a) => ({ t: a, f: a.filter })),
  }));
}

// rowsWait: state.filters is what Live's lines were selected by, not what the
// rows say; the next run takes the rows.
let rowsWait = false;

// filterRefused takes a query the server refused for one of its filters
// (the error names its place): the row shows the message and its filter is
// dropped, then the query runs again without it unless the results on
// screen are already that query's (a new filter refused). A filter is validated only
// this way, inside the query itself, so an edit costs one query. Live instead
// keeps the lines it had: keep holds on to them and returns their filters,
// which stay the state's; rows that differ from them wait for Apply. It reports
// whether err was such a refusal of a row still as it was sent.
function filterRefused(err, owners, keep) {
  const d = err && err.data;
  if (!d || !Number.isInteger(d.filter)) return false;
  const o = owners[d.filter];
  const who = o && (Number.isInteger(d.alt) && d.alt >= 0 ? o.alts[d.alt] : o);
  if (!who || !liveTriple(who.t) || who.t.filter !== who.f) return false;
  who.t.filter = null;
  syncFilters();
  setTripleError(who.t, d.error || err.detail);
  const held = keep && keep();
  if (held) {
    rowsWait = JSON.stringify(state.filters) !== JSON.stringify(held);
    state.filters = held;
    if (rowsWait) markPending();
    saveURL();
    syncFavHead();
  } else if (!inLive() && JSON.stringify(request(state)) === shownRequest) saveURL();
  else runQuery();
  return true;
}

async function refresh() {
  holdFavCounts++;
  try {
    try {
      await loadSession();
      if (!(await loadLists())) return; // a newer load took over
      syncBar();
      if (!(await loadSchema())) return; // a newer selection took over
      rebuildExplore();
    } catch (err) {
      showError(err.message);
      return;
    }
    // Awaited so init opens a deep-linked trace after the query's answer,
    // which would otherwise clear the trace's error banner.
    await runQuery();
  } finally {
    holdFavCounts--;
    maybeFavCounts();
  }
}

// ---- schema of the mode and app ----

let schemaSeq = 0;
let fieldSaves = 0; // saves of field settings the server has taken

// loadSchema loads the schema of the mode and app. It returns false,
// dropping the answer, when a newer call (another favorite, mode or app)
// superseded it.
async function loadSchema() {
  const mine = ++schemaSeq;
  schemaData = null;
  let data = null;
  try {
    // A save that lands while this is out may not be in the answer: ask again.
    let saves;
    do {
      saves = fieldSaves;
      data = await api("GET", schemaURL(state.source));
    } while (saves !== fieldSaves && mine === schemaSeq);
  } catch (err) {
    if (mine === schemaSeq) showError(err.message);
  }
  if (mine !== schemaSeq) return false;
  schemaData = data;
  return true;
}

function schemaFields() {
  return schemaData && schemaData.schema && Array.isArray(schemaData.schema.fields) ? schemaData.schema.fields : [];
}

function fieldByPath(path) {
  return schemaFields().find((f) => f.path === path);
}

function badge(text, cls) {
  return el("span", "badge" + (cls ? " badge-" + cls : ""), text);
}

// toggled is the columns shown or hidden since the last Samples result, whose
// answer is still to come (withToggles).
const toggled = new Set();

// dropToggles redraws the Columns tab after a failed query: its boxes show the
// columns that are on show again, not the clicks.
function dropToggles() {
  if (!toggled.size) return;
  toggled.clear();
  renderColumnNames();
  refreshColumnMenu();
}

// shownColumns is the columns on show, as a result names them, with the
// toggles not answered yet; Live's have their paths alone.
function shownColumns() {
  if (inLive()) return (state.liveColumns || []).map((path) => ({ path }));
  if (!lastResult || lastResultKey !== resultKey() || !Array.isArray(lastResult.columns)) return [];
  return withToggles(lastResult.columns, toggled, state.columns, state.hide);
}

// currentColumns is the column paths the table shows now, or will once the
// toggles are answered.
function currentColumns() {
  if (inLive()) return (state.liveColumns || []).slice();
  if (lastResult && lastResultKey === resultKey() && Array.isArray(lastResult.columns)) return shownColumns().map((c) => c.path);
  if (state.columns.length) return state.columns.slice();
  return schemaData && schemaData.schema && Array.isArray(schemaData.schema.columns) ? schemaData.schema.columns.slice() : [];
}

// hideable reports whether path can be hidden: the last column on show can't.
function hideable(path) {
  return inLive() ? canHide(path, currentColumns(), [], []) : canHide(path, currentColumns(), state.columns, state.hide);
}

// sharePercent is how many of the tallied records (the newest
// fieldCountsOf matched ones) hold path, as a whole percent ("<1%" for a share under 1%); "" when the result has no counts.
function sharePercent(path, shown) {
  if (isOriginal(state.source, path)) return ""; // computed: a tally counts only logs that carry the field
  const r = lastResult && lastResultKey === resultKey() ? lastResult : null;
  const of = r && (r.fieldCountsOf || r.matched);
  if (!r || !r.fieldCounts || !of) return "";
  const n = r.fieldCounts[path];
  if (n === undefined) return shown && hasValues(r, path) ? "" : "0%"; // a value with no count is no attribute
  if (n <= 0) return "0%";
  const pct = (n / of) * 100;
  if (pct < 1) return "<1%";
  return Math.min(n < of ? 99 : 100, Math.round(pct)) + "%";
}

// hasValues reports whether a loaded row of result r has a value in column path.
function hasValues(r, path) {
  const i = r.columns.findIndex((c) => c.path === path);
  return i >= 0 && r.rows.some(({ cells: { [i]: cell } }) => cell && (cell.bad || (cell.v !== null && cell.v !== undefined)));
}

// colStop is the field whose box is the list's one tab stop: the last one
// focused, else the first.
let colStop = "";

// renderColumnNames draws the Columns tab's field list: every field by path,
// A to Z, checked while it is a column, with its share of the matches; the
// fields no match holds (0%) come last, below a divider. The filter box narrows
// it to the paths or labels holding its text. A redraw keeps the scroll, and
// the focus when it is in the list.
function renderColumnNames() {
  const box = $("colnames");
  const at = box.contains(document.activeElement) ? document.activeElement : null;
  const scroll = box.scrollTop;
  const cols = shownColumns();
  const paths = new Set(cols.map((c) => c.path));
  for (const f of schemaFields()) paths.add(f.path);
  if (!inLive()) for (const p of state.columns.concat(state.hide)) paths.add(p);
  const want = $("col-filter").value.trim().toLowerCase();
  const label = (p) => ((fieldByPath(p) || {}).label || "").toLowerCase();
  const sorted = Array.from(paths).filter((p) => !want || p.toLowerCase().includes(want) || label(p).includes(want)).sort();
  const absent = (p) => sharePercent(p, cols.some((c) => c.path === p)) === "0%";
  const held = sorted.filter((p) => !absent(p));
  const none = sorted.filter(absent);
  const row = (path) => columnName(path, cols);
  box.replaceChildren(...held.map(row), ...(held.length && none.length ? [el("hr")] : []), ...none.map(row));
  if (!sorted.length) box.append(el("p", "muted col-none", "No field matches."));
  else {
    if (!sorted.includes(colStop)) colStop = held.concat(none)[0];
    const stop = columnRow(colStop);
    const check = stop.querySelector("input");
    check.tabIndex = 0;
    if (at) ((at.matches(".col-more") && stop.querySelector(".col-more")) || check).focus({ preventScroll: true });
  }
  box.scrollTop = scroll;
  syncMenuAnchor();
}

// columnRow is path's row in the Columns tab's list, null when it has none.
function columnRow(path) {
  return $("colnames").querySelector('.colname[data-path="' + CSS.escape(path) + '"]');
}

// columnName is one entry of the Columns tab's field list: the checkbox that
// shows or hides the column and, for one on show, the button of its options.
function columnName(path, cols) {
  const on = cols.some((c) => c.path === path);
  const { checked, mark, tip } = fieldBox({ path, cols, pins: state.columns, hide: state.hide, live: inLive() });
  const pct = sharePercent(path, on);
  const fixed = on && !hideable(path);
  const last = "the last column cannot be hidden";
  const row = el("div", "colname" + (checked ? " col-on" : "") + (mark ? " col-" + mark : ""));
  row.dataset.path = path;
  const label = el("label");
  label.title = path + (tip ? " (" + tip + ")" : "") + (checked ? "" : "; click to show it as a column") + (fixed ? "; " + last : "");
  const check = el("input");
  check.type = "checkbox";
  check.checked = checked;
  check.tabIndex = -1;
  check.setAttribute("aria-label", path + (tip ? ", " + tip : "") + (pct ? ", " + pct + " of records" : ""));
  if (fixed) {
    // Not the disabled property: a disabled box takes no focus, so the arrow
    // keys would stop at it.
    check.setAttribute("aria-disabled", "true");
    check.title = last;
    check.addEventListener("click", (e) => e.preventDefault());
  }
  check.addEventListener("change", () => (check.checked ? addColumn : hideColumn)(path));
  const name = el("span", "col-path", path);
  const f = fieldByPath(path);
  if (f && f.label) name.append(el("span", "flabel", " " + f.label));
  label.append(check, name, el("span", "col-pct", pct));
  row.append(label);
  if (on) {
    const more = el("button", "col-more", "⋯");
    more.type = "button";
    more.tabIndex = -1;
    more.title = "options";
    more.setAttribute("aria-label", "options for " + path);
    more.setAttribute("aria-haspopup", "true");
    more.addEventListener("click", (e) => {
      openColumnMenu(path, more);
      // From the keyboard (no click count) the focus goes along: the panel is
      // the last thing in the document.
      if (e.detail === 0 && menuPath) $("col-menu").querySelector(MENU_CONTROL).focus();
    });
    row.append(more);
  }
  return row;
}

// wireColumnNames gives the list its keys: ↑ ↓ Home End go from field to
// field, → to the field's options button and ← back. Space is the checkbox's
// own.
function wireColumnNames() {
  const box = $("colnames");
  box.addEventListener("focusin", (e) => {
    const row = e.target.closest(".colname");
    if (!row) return;
    const old = box.querySelector('input[tabindex="0"]');
    if (old) old.tabIndex = -1;
    row.querySelector("input").tabIndex = 0;
    colStop = row.dataset.path;
  });
  box.addEventListener("keydown", (e) => {
    const row = e.target.closest(".colname");
    if (!row || e.altKey || e.ctrlKey || e.metaKey || e.shiftKey) return;
    const rows = Array.from(box.querySelectorAll(".colname"));
    const i = listMove(e.key, rows.indexOf(row), rows.length);
    let to = null;
    if (i >= 0) to = rows[i].querySelector("input");
    else if (e.key === "ArrowRight") to = row.querySelector(".col-more");
    else if (e.key === "ArrowLeft") to = row.querySelector("input");
    if (!to) return;
    e.preventDefault();
    to.focus();
  });
}

// ---- field picker ----

// ---- field menu ----
// One popup, under whichever field picker has focus, lists the schema's
// fields one per line: the path, then its label and type at the right. (A
// <datalist> can't be styled, and Chrome puts the type on a second line.)

let fieldMenu = null; // {input, commit, items, active} while open

function fieldMenuEl() {
  let m = $("field-menu");
  if (!m) {
    m = el("div", "field-menu");
    m.id = "field-menu";
    m.setAttribute("role", "listbox");
    m.hidden = true;
    document.body.append(m);
  }
  return m;
}

// The menu is placed once, so a scroll anywhere but in the menu closes it.
document.addEventListener("scroll", (e) => {
  if (fieldMenu && e.target !== fieldMenuEl()) closeFieldMenu();
}, true);

function closeFieldMenu() {
  fieldMenu = null;
  fieldMenuEl().hidden = true;
}

// drawFieldMenu lists the fields the picker offers whose path or label holds
// the typed text, placed under the picker.
function drawFieldMenu() {
  const m = fieldMenuEl();
  if (!fieldMenu) return;
  const { input } = fieldMenu;
  const q = input.value.trim().toLowerCase();
  const items = schemaFields().filter(fieldMenu.offer).filter((f) => !q || f.path.toLowerCase().includes(q) || (f.label || "").toLowerCase().includes(q));
  fieldMenu.items = items;
  fieldMenu.active = Math.min(fieldMenu.active, items.length - 1);
  if (!items.length) {
    m.hidden = true;
    return;
  }
  m.replaceChildren(...items.map((f, i) => {
    const row = el("div", "field-opt" + (i === fieldMenu.active ? " active" : ""));
    row.setAttribute("role", "option");
    row.setAttribute("aria-selected", String(i === fieldMenu.active));
    row.append(el("span", "fo-path", f.path), el("span", "fo-type", (f.label ? f.label + " · " : "") + f.type));
    // Keep focus in the input, so its blur doesn't close the menu first.
    row.addEventListener("mousedown", (e) => e.preventDefault());
    row.addEventListener("click", () => pickFromFieldMenu(f.path));
    return row;
  }));
  placeUnder(m, input);
  const on = m.children[fieldMenu.active];
  if (on) on.scrollIntoView({ block: "nearest" });
}

function pickFromFieldMenu(path) {
  const { input, commit } = fieldMenu;
  input.value = path;
  closeFieldMenu();
  commit();
}

// fieldPicker returns a text input offering the schema's field paths. onPick
// gets the path when the user commits one (change, or choosing from the
// menu), and "" when the input is cleared. A typed name resolves as
// pickedPath says. offer narrows the fields the menu lists.
function fieldPicker(path, onPick, offer = () => true) {
  const input = el("input", "field-pick");
  input.type = "text";
  input.placeholder = "field";
  input.spellcheck = false;
  input.autocomplete = "off";
  input.value = path;
  let last = path;
  const fire = () => {
    const v = pickedPath(input.value.trim(), schemaFields());
    input.value = v;
    if (v === last) return;
    last = v;
    onPick(v);
  };
  const open = () => {
    fieldMenu = { input, commit: fire, offer, items: [], active: -1 };
    drawFieldMenu();
  };
  const mine = () => fieldMenu && fieldMenu.input === input;
  input.addEventListener("change", fire);
  input.addEventListener("focus", open);
  input.addEventListener("click", () => {
    if (!mine()) open();
  });
  input.addEventListener("input", () => {
    if (!mine()) open();
    else {
      fieldMenu.active = -1;
      drawFieldMenu();
    }
  });
  input.addEventListener("blur", () => {
    if (mine()) closeFieldMenu();
  });
  input.addEventListener("keydown", (e) => {
    if (!mine()) {
      if (e.key === "ArrowDown") open();
      return;
    }
    const n = fieldMenu.items.length;
    if (e.key === "ArrowDown" || e.key === "ArrowUp") {
      e.preventDefault();
      if (!n) return;
      const step = e.key === "ArrowDown" ? 1 : -1;
      fieldMenu.active = fieldMenu.active < 0 ? (step > 0 ? 0 : n - 1) : (fieldMenu.active + step + n) % n;
      drawFieldMenu();
    } else if (e.key === "Enter" && fieldMenu.active >= 0) {
      // Choosing from the menu picks the field only; it doesn't run Apply.
      e.preventDefault();
      e.stopPropagation();
      pickFromFieldMenu(fieldMenu.items[fieldMenu.active].path);
    } else if (e.key === "Escape") {
      e.preventDefault();
      closeFieldMenu();
    } else if (e.key === "Enter" || e.key === "Tab") {
      closeFieldMenu();
    }
  });
  return input;
}

// distinctValues lists up to 50 distinct values of path in the current result.
function distinctValues(path) {
  const out = [];
  if (!lastResult) return out;
  const idx = lastResult.columns.findIndex((c) => c.path === path);
  if (idx < 0) return out;
  const seen = new Set();
  for (const row of lastResult.rows) {
    const cell = row.cells[idx];
    if (!cell || cell.bad || cell.v === null || cell.v === undefined) continue;
    const s = asText(cell.v);
    if (s === "" || seen.has(s)) continue;
    seen.add(s);
    out.push(s);
    if (out.length >= 50) break;
  }
  return out.sort();
}

// whenReleased runs fn once no pointer is pressed: now, or after the click the
// press ends in. Leaving a box by a press changes the sidebar's height, which
// would move the pressed button away before its click.
let pointerDown = false;
let released = [];

function whenReleased(fn) {
  if (pointerDown) released.push(fn);
  else fn();
}

function wirePointer() {
  const up = () => {
    pointerDown = false;
    const run = released;
    released = [];
    if (run.length) setTimeout(() => run.forEach((fn) => fn()), 0); // after the click
  };
  document.addEventListener("pointerdown", () => { pointerDown = true; }, true);
  document.addEventListener("pointerup", up, true);
  document.addEventListener("pointercancel", up, true);
}

// tagInput fills box with an editable list of values (tags, changed in
// place) plus suggestions from the current result's values of path, and
// calls onChange after each add or remove. opts.exact keeps the text as typed
// (a comma and spaces are part of the value; else a comma adds the value) and
// shows the suggestions only while the box has the focus; opts.suggest false
// leaves them out.
function tagInput(box, tags, path, onChange, { exact = false, suggest = true } = {}) {
  const list = el("span", "tags");
  const input = el("input");
  input.type = "text";
  input.placeholder = "value, Enter to add";
  const sugg = el("div", "suggestions");
  const all = suggest ? distinctValues(path) : [];
  const typed = () => (exact ? input.value : input.value.trim());

  const addTag = (v) => {
    const next = withPending(tags, v);
    input.value = "";
    if (next.length > tags.length) {
      tags.push(v);
      list.append(tagChip(v)); // the others stay: one may be about to take the focus
      onChange();
    }
    drawSuggestions();
  };
  const tagChip = (t) => {
    const tag = el("span", "tag", t);
    const x = el("button", "chip-x", "×");
    x.type = "button";
    x.setAttribute("aria-label", "remove " + t);
    // Keep focus in the input, so text typed there stays as it is.
    x.addEventListener("mousedown", (e) => e.preventDefault());
    x.addEventListener("click", () => {
      tags.splice(tags.indexOf(t), 1);
      draw();
      onChange();
    });
    tag.append(x);
    return tag;
  };
  const draw = () => {
    list.replaceChildren(...tags.map(tagChip));
    drawSuggestions();
  };
  const drawSuggestions = () => {
    sugg.replaceChildren();
    if (exact && document.activeElement !== input) return;
    const q = input.value.trim().toLowerCase();
    for (const v of all) {
      if (tags.includes(v) || (q && !v.toLowerCase().includes(q))) continue;
      const b = el("button", "suggestion", v);
      b.type = "button";
      // Keep focus in the input, so its blur doesn't add the typed text as a
      // tag and redraw this button away before the click lands.
      b.addEventListener("mousedown", (e) => e.preventDefault());
      b.addEventListener("click", () => {
        addTag(v);
        input.focus();
      });
      sugg.append(b);
    }
  };
  input.addEventListener("input", drawSuggestions);
  input.addEventListener("focus", drawSuggestions);
  input.addEventListener("keydown", (e) => {
    if (e.isComposing) return;
    if ((e.key === "Enter" || (e.key === "," && !exact)) && typed()) {
      e.preventDefault();
      addTag(typed());
    } else if (e.key === "Backspace" && !input.value && tags.length) {
      tags.pop();
      draw();
      onChange();
    }
  });
  // Leaving the box adds its text, without taking the focus back. Apply or
  // another operator may have taken the text first and redrawn the box.
  input.addEventListener("blur", () => whenReleased(() => {
    if (!input.isConnected || document.activeElement === input) return;
    if (typed()) addTag(typed());
    else drawSuggestions();
  }));
  box.append(list, input, sugg);
  draw();
}

// ---- filter triples ----
// Each sidebar row is a triple {path, op, tags, value}. Its filter is set
// once the server has accepted it, and state.filters is exactly those
// filters, in row order. A triple the server rejects shows the message on
// its row and stays out of the query. The last row is always empty.
//
// t.many: the row was drawn with tags (takesMany), so its values are t.tags and
// not t.value. It is kept because the schema can change under a drawn row.
//
// A row may have alternatives ("or" rows under it, in t.alts; each has
// t.parent): the row's filter carries the accepted ones in its or list. They
// come from a favorite or a link and show as text, which can be removed but not
// edited: t.kept is the filter as it came. triples holds only the main rows.

let triples = [];

// allTriples is every row, each main row followed by its alternatives.
const allTriples = () => triples.flatMap((t) => [t, ...t.alts]);

// liveTriple reports whether t is still shown (not removed meanwhile).
const liveTriple = (t) => (t.parent ? triples.includes(t.parent) && t.parent.alts.includes(t) : triples.includes(t));

// fieldType is the type of the field at path; one the schema doesn't know
// counts as a string.
const fieldType = (path) => (fieldByPath(path) || { type: "string" }).type;
const noValue = (op) => op === "empty" || op === "not-empty";

function newTriple(f) {
  const t = { path: "", op: "", many: false, tags: [], value: "", filter: null, kept: null, error: "", row: null, alts: [], parent: null };
  if (!f) return t;
  t.path = f.field;
  t.op = f.op;
  t.filter = { field: f.field, op: f.op, values: f.values }; // its alternatives live in t.alts
  const vals = Array.isArray(f.values) ? f.values.map(String) : [];
  t.many = takesMany(fieldType(f.field), f.op);
  if (t.many) t.tags = vals;
  else {
    t.value = vals[0] ?? "";
    if (fieldType(f.field) === "timestamp") t.value = localInputValue(t.value) || t.value;
  }
  return t;
}

// clearTriples drops every row at once, so no in-flight commit can write an
// old query's filter back while the new schema loads. A run meanwhile must
// not take the missing rows for state.filters.
function clearTriples() {
  rowsWait = false;
  triples = [];
  $("triples").replaceChildren();
}

// syncFilters sets state.filters from the accepted rows: a main row's
// filter, with its accepted alternatives as its or list. A group whose main
// row isn't accepted stays out.
function syncFilters() {
  rowsWait = false;
  state.filters = triples.filter((t) => t.filter).map((t) => {
    const or = t.alts.filter((a) => a.filter).map((a) => a.filter);
    return or.length ? { ...t.filter, or } : t.filter;
  });
}

// rebuildTriples redraws the rows from state.filters; call it once the
// schema is loaded.
function rebuildTriples() {
  rowsWait = false;
  triples = state.filters.map((f) => {
    const t = newTriple(f);
    t.alts = (Array.isArray(f.or) ? f.or : []).map((a) => {
      const alt = newTriple(a);
      return Object.assign(alt, { parent: t, kept: alt.filter });
    });
    return t;
  });
  $("triples").replaceChildren(...allTriples().map(tripleRow));
  ensureEmptyTriple();
  syncAggDraft();
}

function ensureEmptyTriple() {
  const last = triples[triples.length - 1];
  if (last && !last.path) return;
  const t = newTriple();
  triples.push(t);
  $("triples").append(tripleRow(t));
}

// candidate is the filter t describes, or null while it is incomplete.
function candidate(t) {
  if (!t.path || !t.op) return null;
  if (noValue(t.op)) return { field: t.path, op: t.op, values: [] };
  if (t.many) return t.tags.length ? { field: t.path, op: t.op, values: t.tags.slice() } : null;
  let v = t.value;
  if (v === "") return null;
  const field = fieldByPath(t.path);
  if (field && field.type === "timestamp") {
    const d = new Date(v); // datetime-local is local time
    if (!isNaN(d.getTime())) v = d.toISOString();
  }
  return { field: t.path, op: t.op, values: [v] };
}

function sameFilter(a, b) {
  return !!a && !!b && JSON.stringify(a) === JSON.stringify(b);
}

function setTripleError(t, msg) {
  t.error = msg;
  const e = t.row.querySelector(".t-error");
  e.textContent = msg;
  e.hidden = !msg;
  t.row.classList.toggle("rejected", !!msg);
}

// commitTriple brings t's filter in line with its inputs, for Apply
// (submitQuery), which then runs the query: a complete triple takes its
// place, an incomplete one is dropped. The query validates it
// (filterRefused puts a refusal on the row). An alternative offers the filter it
// came with.
function commitTriple(t) {
  const f = t.parent ? t.kept : candidate(t);
  if (!f) {
    setTripleError(t, "");
    if (t.filter) {
      t.filter = null;
      syncFilters();
    }
    return;
  }
  if (sameFilter(t.filter, f)) return;
  t.filter = f;
  setTripleError(t, "");
  syncFilters();
}

// typedText is the text in t's value box.
function typedText(t) {
  const box = t.row && t.row.querySelector(".t-value > input, .t-value > select");
  return box ? box.value : "";
}

// takeTyped brings t's values up to what its box shows, so text not entered
// yet counts. The caller redraws the box (drawValue) if it reports new tags.
function takeTyped(t) {
  if (!t.row || !t.row.querySelector(".t-value > input, .t-value > select")) return false; // no value, or an "or" row
  const text = typedText(t);
  if (!t.many) {
    t.value = text;
    return false;
  }
  if (text === "") return false;
  t.tags = withPending(t.tags, text);
  return true;
}

// submitQuery is the sidebar's default button (Apply): it takes every filter
// row and the search box as typed, then runs the query once.
async function submitQuery(e) {
  if (e) flashSubmit(); // a click; an Enter flashed already
  if (state.view === "sql") {
    if (state.sql) history.replaceState(ranSQLState(history.state, state.sql), "");
    runQuery();
    return;
  }
  if (fixedFilters(state.view)) {
    if (commitViewRow()) runQuery(); // the query's own rows wait for their views
    return;
  }
  const rows = allTriples();
  for (const t of rows) {
    if (takeTyped(t)) drawValue(t);
  }
  state.search = $("search").value;
  for (const t of rows) commitTriple(t);
  runQuery();
}

// resetQuery is the Query pane's Reset: no filters, search or branch, From and
// To, LIMIT and ORDER back to their defaults, the newest records in Samples.
// Spans and Logs open the mode's default built-in (All spans, All logs),
// which takes the range and view set here when it names none.
async function resetQuery() {
  savePending();
  dropRuns(); // see openFavorite
  state.range = { from: DEFAULT_FROM, to: "now" };
  state.search = "";
  state.view = "samples";
  clearBranch();
  await openDefault(state.source, { push: true });
}

// flashSubmit presses the Apply button for a moment, so an Enter that ran
// the query shows where it went.
function flashSubmit() {
  const b = $("run-query");
  b.classList.remove("flash");
  void b.offsetWidth; // restart the animation
  b.classList.add("flash");
}

const RAIL_KEY = "loghorn.rail"; // localStorage: the sidebar tab, "query", "cols" or "favs"
const RAILS = ["query", "cols", "favs"];

// setRail shows the sidebar's Query controls, its Columns or its Favorites.
function setRail(tab) {
  const rail = RAILS.includes(tab) ? tab : "query";
  for (const b of document.querySelectorAll("#rail-tabs [data-rail]")) {
    const on = b.dataset.rail === rail;
    b.classList.toggle("active", on);
    b.setAttribute("aria-selected", String(on));
  }
  $("sb-query").hidden = rail !== "query";
  $("sb-cols").hidden = rail !== "cols";
  $("sb-favs").hidden = rail !== "favs";
  closeColumnMenu();
}

function wireRail() {
  for (const b of document.querySelectorAll("#rail-tabs [data-rail]")) {
    b.addEventListener("click", () => {
      setRail(b.dataset.rail);
      try {
        localStorage.setItem(RAIL_KEY, b.dataset.rail);
      } catch {
        // remembering the tab is a per-browser convenience only
      }
    });
  }
  let tab = "query";
  try {
    tab = localStorage.getItem(RAIL_KEY) || "query";
  } catch {
    // as above
  }
  setRail(tab);
}

// wireSubmit makes Apply the sidebar's default button: Enter in any of its
// text fields runs it. It runs after the field's own Enter handling and the
// change event Enter fires (Rows, a relative From, a field name), so it must
// not cancel the key. The favorites and fields filters only narrow their
// lists, so their Enter is their own.
function wireSubmit() {
  $("sb-reset").addEventListener("click", () => resetQuery().catch((err) => showError(err.message)));
  $("run-query").addEventListener("click", submitQuery);
  $("run-query").addEventListener("animationend", () => $("run-query").classList.remove("flash"));
  $("sidebar").addEventListener("keydown", (e) => {
    if (e.key !== "Enter" || e.isComposing || e.shiftKey || e.altKey || e.ctrlKey || e.metaKey) return;
    const t = e.target;
    if (!(t instanceof HTMLInputElement) || t.id === "fav-filter" || t.id === "col-filter") return;
    if (["button", "checkbox", "radio", "submit", "reset", "file", "range", "color"].includes(t.type)) return;
    flashSubmit();
    setTimeout(submitQuery, 0);
  });
}

// syncAggDraft offers, in Aggregate, a starter "trace_id =" row while no
// row names a field: a draft, out of the query until a value is given (no
// filter still merges every trace in range). Outside Aggregate, a draft
// still "trace_id =" with no value goes; one the user changed stays.
function syncAggDraft() {
  const draft = triples.find((t) => t.draft);
  if (state.view === "aggregate") {
    if (draft || triples.some((t) => t.path)) return;
    const t = Object.assign(newTriple(), { path: "trace_id", op: "=", draft: true });
    triples.unshift(t);
    $("triples").prepend(tripleRow(t));
    return;
  }
  if (draft && untouchedDraft(draft)) removeTriple(draft);
}

// untouchedDraft reports whether t is syncAggDraft's starter row as it was.
function untouchedDraft(t) {
  return !!t.draft && t.path === "trace_id" && t.op === "=" && !t.filter && !t.value &&
    !t.tags.length && !typedText(t) && !t.alts.length;
}

// removeTriple drops row t. An alternative leaves its group; a main row
// with alternatives hands its place to the first of them, which can then be
// edited as any row.
function removeTriple(t) {
  if (t.parent) {
    const alts = t.parent.alts;
    const j = alts.indexOf(t);
    if (j < 0) return;
    alts.splice(j, 1);
    t.row.remove();
    if (t.filter && t.parent.filter) {
      syncFilters();
      markPending();
    }
    return;
  }
  const i = triples.indexOf(t);
  if (i < 0) return;
  triples.splice(i, 1);
  t.row.remove();
  const changed = !!t.filter || t.alts.some((a) => a.filter);
  if (t.alts.length) {
    const [p, ...rest] = t.alts;
    p.parent = p.kept = null;
    p.alts = rest;
    for (const a of rest) a.parent = p;
    triples.splice(i, 0, p);
    p.row.replaceWith(tripleRow(p)); // now a main row, no longer text
  }
  ensureEmptyTriple();
  if (changed) {
    syncFilters();
    markPending();
  }
}

function pickTripleField(t, path) {
  if (!path && t !== triples[triples.length - 1]) {
    removeTriple(t); // keep exactly one empty triple, at the end
    return;
  }
  const had = !!t.filter;
  t.path = path;
  t.tags = [];
  t.value = "";
  t.filter = null;
  const field = fieldByPath(path);
  const ops = field && schemaData && schemaData.ops ? schemaData.ops[field.type] || [] : [];
  t.op = ops[0] || "";
  drawTripleControls(t);
  setTripleError(t, path && !field ? "no field " + path + " in these " + (state.source === "otel" ? "spans" : "logs") : "");
  if (path) ensureEmptyTriple();
  if (had) {
    syncFilters();
    markPending();
  }
  if (field) t.row.querySelector(".t-op").focus();
}

function tripleRow(t) {
  const row = el("div", "triple" + (t.parent ? " t-alt" : ""));
  t.row = row;
  // Any keystroke or choice in the row (field, operator, value, tags)
  // turns Apply green at once.
  row.addEventListener("input", () => markPending());
  const x = el("button", "chip-x t-x", "×");
  x.type = "button";
  x.title = "remove this filter";
  x.setAttribute("aria-label", "remove filter");
  x.addEventListener("click", () => removeTriple(t));
  const err = el("span", "inline-error t-error");
  err.setAttribute("role", "alert");
  err.hidden = true;
  if (t.parent) {
    row.append(el("span", "t-or-label", "or"), el("span", "t-alt-text", filterWords(t.kept)), x, err);
  } else {
    const op = el("select", "t-op");
    op.setAttribute("aria-label", "operator");
    op.addEventListener("change", () => {
      takeTyped(t);
      t.op = op.value;
      drawValue(t);
      markPending(); // Apply commits the row
    });
    row.append(fieldPicker(t.path, (p) => pickTripleField(t, p)), x, op, el("span", "t-value"), err);
    drawTripleControls(t);
  }
  if (t.error) setTripleError(t, t.error);
  return row;
}

// drawTripleControls fills the operator select and value input for t's field.
function drawTripleControls(t) {
  const row = t.row;
  row.querySelector(".t-x").hidden = !t.path;
  const op = row.querySelector(".t-op");
  op.replaceChildren();
  const field = fieldByPath(t.path);
  const ops = field && schemaData && schemaData.ops ? (schemaData.ops[field.type] || []).slice() : [];
  if (t.op && !ops.includes(t.op)) ops.push(t.op);
  for (const o of ops) {
    const opt = el("option", "", opLabel(o));
    opt.value = o;
    op.append(opt);
  }
  op.value = t.op;
  op.hidden = !ops.length;
  // As wide as its longest operator: a customizable select's own width
  // leaves out its label, so it would shrink to the arrow.
  op.style.width = "calc(" + Math.max(1, ...ops.map((o) => opLabel(o).length)) + "ch + 28px)";
  drawValue(t);
}

// drawValue draws the value box t's operator takes, moving its values between
// tags and a single value when that changed. An operator without a value leaves
// them as they are, for the next one.
function drawValue(t) {
  const box = t.row.querySelector(".t-value");
  const focused = box.contains(document.activeElement);
  box.replaceChildren();
  if (!t.op || noValue(t.op)) return;
  const type = fieldType(t.path);
  const many = takesMany(type, t.op);
  if (many !== t.many) Object.assign(t, carryValues(t.tags, t.value, many), { many });
  if (many) {
    tagInput(box, t.tags, t.path, () => markPending(), { exact: true, suggest: t.op === "=" || t.op === "!=" });
    const text = box.querySelector("input");
    if (t.op === "like" || t.op === "not-like") text.placeholder = text.title = "pattern: % any text, _ one character";
    else if (type === "duration") text.placeholder = "e.g. 50ms, Enter to add";
    text.setAttribute("aria-label", "value");
    if (focused) text.focus();
    return;
  }
  let input;
  if (type === "bool") {
    input = el("select");
    for (const v of ["", "true", "false"]) {
      const o = el("option", "", v || "value");
      o.value = v;
      input.append(o);
    }
  } else {
    input = el("input");
    if (type === "timestamp") {
      input.type = "datetime-local";
      input.step = "0.001";
    } else {
      input.type = "text";
      input.placeholder = type === "duration" ? "e.g. 50ms" : t.op === "regex" ? "RE2 regex" : "value";
    }
  }
  input.value = t.value;
  input.setAttribute("aria-label", "value");
  input.addEventListener("change", () => {
    t.value = input.value; // Apply commits the row
  });
  // Enter runs the Apply button (wireSubmit), which commits this row; no
  // change event besides, which would validate the row a second time.
  input.addEventListener("keydown", (e) => {
    if (e.key === "Enter") e.preventDefault();
  });
  box.append(input);
}

// ---- group by and metrics ----

const METRIC_OPS = ["sum", "avg", "min", "max", "p50", "p90", "p95", "p99", "error_rate"];

// The error rate reads no field: its aggregate is just {op}.
const METRIC_LABELS = { error_rate: "error rate" };
const fieldless = (op) => op === "error_rate";
// ready: the metric row has what its operator needs.
const metricReady = (r) => fieldless(r.op) || !!r.field;
const aggOf = (r) => (fieldless(r.op) ? { op: r.op } : { op: r.op, field: r.field });
const sameAgg = (a, b) => a.op === b.op && (a.field || "") === (b.field || "");

// metricRows are the rows of the Metrics section; state.aggregates holds only
// those with a field chosen.
let metricRows = [];

function clearExplore() {
  clearTriples();
  metricRows = [];
  $("sb-group-body").replaceChildren();
  $("sb-metrics-body").replaceChildren();
  $("sb-plot-body").replaceChildren();
  $("sb-order-body").replaceChildren();
  $("sb-sort-body").replaceChildren();
}

function rebuildExplore() {
  rebuildTriples();
  metricRows = state.aggregates.map((a) => ({ op: a.op, field: a.field || "" }));
  drawGroupBy();
  drawMetrics();
  drawPlot();
  drawOrder();
  drawSort();
  drawTop();
  drawBucket();
}

function drawGroupBy() {
  const box = $("sb-group-body");
  box.replaceChildren();
  const tags = el("span", "tags");
  state.groupBy.forEach((path, i) => {
    const f = fieldByPath(path);
    const tag = el("span", "tag", (f && f.label) || path);
    tag.title = path;
    const x = el("button", "chip-x", "×");
    x.type = "button";
    x.setAttribute("aria-label", "remove group by " + path);
    x.addEventListener("mousedown", (e) => e.preventDefault());
    x.addEventListener("click", () => {
      state.groupBy.splice(i, 1);
      drawGroupBy();
      markPending();
    });
    tag.append(x);
    tags.append(tag);
  });
  const pick = fieldPicker("", (p) => {
    if (p && fieldByPath(p) && !state.groupBy.includes(p) && !isOriginal(state.source, p)) {
      state.groupBy.push(p);
      drawGroupBy();
      markPending();
      return;
    }
    drawGroupBy();
  }, (f) => !isOriginal(state.source, f.path));
  pick.placeholder = "add a field";
  pick.setAttribute("aria-label", "group by field");
  box.append(tags, pick);
}

function syncAggregates() {
  state.aggregates = metricRows.filter(metricReady).map(aggOf);
  // The plotted metric must stay one of the aggregates, or every query fails.
  const p = state.plot;
  if (p && p.op !== "count" && !state.aggregates.some((a) => sameAgg(a, p))) {
    state.plot = { op: "count" };
  }
  // Likewise the order metric; its direction survives the fallback.
  const o = state.order;
  if (o && o.op !== "count" && !state.aggregates.some((a) => sameAgg(a, o))) {
    state.order = o.asc ? { op: "count", asc: true } : { op: "count" };
  }
  drawPlot();
  drawOrder();
}


// autoBucket is the size the server chose for "auto" in the last graph.
let autoBucket = "";

const plotKey = (a) => (a && a.op !== "count" ? a.op + "\u0000" + (a.field || "") : "count");

// drawPlot fills the Plot select: count and each aggregate.
function drawPlot() {
  const box = $("sb-plot-body");
  const sel = el("select");
  sel.setAttribute("aria-label", "plotted metric");
  for (const a of [{ op: "count" }, ...state.aggregates]) {
    const o = el("option", "", metricLabel(a));
    o.value = plotKey(a);
    if (a.field) o.title = a.op + " " + a.field;
    sel.append(o);
  }
  sel.value = plotKey(state.plot);
  sel.addEventListener("change", () => {
    const a = state.aggregates.find((x) => plotKey(x) === sel.value);
    state.plot = a ? { ...a } : { op: "count" };
    drawChart();
    markPending();
  });
  box.replaceChildren(sel);
  drawChart();
}

// drawChart fills the Chart select: lines, or stacked areas when the plotted
// metric can be added up. Otherwise stacked is disabled and lines are drawn,
// but the choice is kept for when a stackable metric is plotted again.
function drawChart() {
  const box = $("sb-chart-body");
  const sel = el("select");
  sel.id = "chart";
  const ok = stackable(state.plot);
  for (const [v, text] of [["line", "line"], ["stacked", "stacked area"]]) {
    const o = el("option", "", text);
    o.value = v;
    if (v === "stacked" && !ok) {
      o.disabled = true;
      o.textContent = "stacked area (count or sum only)";
    }
    sel.append(o);
  }
  sel.value = ok ? state.chart : "line";
  sel.addEventListener("change", () => {
    state.chart = sel.value;
    markPending();
  });
  box.replaceChildren(sel);
}

// drawTop fills the Top select: how many groups the table shows and the graph
// draws before the rest fold into "other".
function drawTop() {
  const box = $("sb-top-body");
  const sel = el("select");
  sel.id = "top";
  sel.title = "groups shown, ranked by ORDER BY; the graph draws at most " + MAX_GRAPH_TOP;
  const list = TOPS.includes(state.top) ? TOPS : [...TOPS, state.top].sort((a, b) => a - b);
  for (const n of list) {
    const o = el("option", "", String(n));
    o.value = String(n);
    sel.append(o);
  }
  sel.value = String(state.top);
  sel.addEventListener("change", () => {
    state.top = Number(sel.value);
    markPending();
  });
  box.replaceChildren(sel);
}

// drawOrder fills the Order by control: a metric (count or an aggregate) that
// ranks the groups, and a direction toggle. Groups with no value sort last.
function drawOrder() {
  const box = $("sb-order-body");
  const row = el("div", "metric");
  const sel = el("select", "m-field");
  sel.setAttribute("aria-label", "order groups by");
  for (const a of [{ op: "count" }, ...state.aggregates]) {
    const o = el("option", "", metricLabel(a));
    o.value = plotKey(a);
    if (a.field) o.title = a.op + " " + a.field;
    sel.append(o);
  }
  sel.value = plotKey(state.order);
  const asc = !!(state.order && state.order.asc);
  sel.addEventListener("change", () => {
    const a = state.aggregates.find((x) => plotKey(x) === sel.value);
    const o = a ? { ...a } : { op: "count" };
    if (asc) o.asc = true;
    state.order = o;
    markPending();
  });
  const dir = el("button", "order-dir", asc ? "↑ asc" : "↓ desc");
  dir.type = "button";
  dir.title = asc ? "smallest first; click for largest first" : "largest first; click for smallest first";
  dir.setAttribute("aria-label", asc ? "ascending; switch to descending" : "descending; switch to ascending");
  dir.addEventListener("click", () => {
    const o = Object.assign({}, state.order);
    if (o.asc) delete o.asc;
    else o.asc = true;
    state.order = o;
    drawOrder();
    markPending();
  });
  row.append(sel, dir);
  box.replaceChildren(row);
}

// drawSort fills the Order control of Samples (and the Heatmap list): the
// field the rows are sorted by and a direction toggle. It shows listSort, so
// with no sort chosen it reads as the default (timestamp, newest first; the
// Heatmap list by duration, longest first). The column headers' arrows set
// the same state.sort, and render redraws this control, so the two agree.
// Where timestamp has choices of its own (orderChoices), a select of them
// stands in the toggle's place.
// The shown columns come first, then the schema's other fields.
function drawSort() {
  const box = $("sb-sort-body");
  const s = listSort();
  const sel = el("select", "m-field");
  sel.setAttribute("aria-label", "order rows by");
  const shown = currentColumns();
  const add = (parent, path) => {
    const f = fieldByPath(path);
    const o = el("option", "", f && f.label ? f.label : path);
    o.value = path;
    o.title = path;
    parent.append(o);
  };
  // No order by raw; it is listed only when a URL already sorts by it.
  const offered = (p) => p === s.field || !isOriginal(state.source, p);
  const first = (shown.includes(s.field) ? shown : [s.field, ...shown]).filter(offered);
  for (const p of first) add(sel, p);
  const rest = schemaFields().map((f) => f.path).filter((p) => !first.includes(p) && offered(p)).sort();
  if (rest.length) {
    const g = el("optgroup");
    g.label = "other fields";
    for (const p of rest) add(g, p);
    sel.append(g);
  }
  sel.value = s.field;
  // Both handlers read the order when they fire: a click while a query is
  // in flight must not put back the field this control was drawn with.
  sel.addEventListener("change", () => {
    const picks = orderChoices(state.view, state.source);
    state.sort = picks.length && sel.value === "timestamp" ? { ...picks[0].sort } : { field: sel.value, desc: listSort().desc };
    if (picks.length) { // timestamp's choices come or go
      drawSort();
      box.querySelector("select").focus();
    }
    markPending();
  });
  const row = el("div", "metric");
  const choices = s.field === "timestamp" ? orderChoices(state.view, state.source) : [];
  if (choices.length) {
    const pick = el("select");
    pick.setAttribute("aria-label", "which end of the time range, and which way it reads");
    for (const c of choices) {
      const o = el("option", "", c.label);
      o.value = c.value;
      pick.append(o);
    }
    pick.value = choices.find((c) => c.sort.field === state.sort.field && (!c.sort.field || c.sort.desc === state.sort.desc)).value;
    pick.addEventListener("change", () => {
      state.sort = { ...choices.find((c) => c.value === pick.value).sort };
      markPending();
    });
    row.append(sel);
    box.replaceChildren(row, pick); // a line of its own: both don't fit in one
    return;
  }
  const dir = el("button", "order-dir", s.desc ? "↓ desc" : "↑ asc");
  dir.type = "button";
  dir.title = s.desc ? "descending; click for ascending" : "ascending; click for descending";
  dir.setAttribute("aria-label", s.desc ? "descending; switch to ascending" : "ascending; switch to descending");
  dir.addEventListener("click", () => {
    const now = listSort();
    state.sort = { field: now.field, desc: !now.desc };
    drawSort();
    markPending();
  });
  row.append(sel, dir);
  box.replaceChildren(row);
}

// drawBucket fills the Granularity select; "auto" shows the size it chose.
function drawBucket() {
  const box = $("sb-bucket-body");
  const sel = el("select");
  sel.setAttribute("aria-label", "time bucket size");
  const list = BUCKETS.includes(state.bucket) ? BUCKETS : [...BUCKETS, state.bucket];
  for (const b of list) {
    const o = el("option", "", b === "auto" && autoBucket ? "auto (" + autoBucket + ")" : b);
    o.value = b;
    sel.append(o);
  }
  sel.value = state.bucket;
  sel.addEventListener("change", () => {
    state.bucket = sel.value;
    autoBucket = "";
    drawBucket();
    markPending();
  });
  box.replaceChildren(sel);
}

function numericFields() {
  return schemaFields().filter((f) => NUMERIC.has(f.type));
}

function drawMetrics() {
  const box = $("sb-metrics-body");
  box.replaceChildren();
  const fixed = el("div", "metric");
  fixed.append(el("span", "metric-fixed", "count"));
  box.append(fixed);
  for (const r of metricRows) {
    const row = el("div", "metric");
    const op = el("select", "m-op");
    op.setAttribute("aria-label", "operator");
    for (const o of METRIC_OPS) {
      const opt = el("option", "", METRIC_LABELS[o] || o);
      opt.value = o;
      op.append(opt);
    }
    op.value = r.op;
    op.addEventListener("change", () => {
      const had = metricReady(r);
      r.op = op.value;
      syncAggregates();
      drawMetrics();
      if (had || metricReady(r)) markPending();
    });
    const fsel = el("select", "m-field");
    fsel.setAttribute("aria-label", "number field");
    const none = el("option", "", "field");
    none.value = "";
    fsel.append(none);
    const fields = numericFields();
    if (r.field && !fields.some((f) => f.path === r.field)) fields.push({ path: r.field, label: "" });
    for (const f of fields) {
      const opt = el("option", "", f.label || f.path);
      opt.value = f.path;
      opt.title = f.path;
      fsel.append(opt);
    }
    fsel.value = r.field;
    fsel.hidden = fieldless(r.op);
    fsel.addEventListener("change", () => {
      r.field = fsel.value;
      syncAggregates();
      markPending();
    });
    const x = el("button", "chip-x", "×");
    x.type = "button";
    x.setAttribute("aria-label", "remove metric");
    x.addEventListener("click", () => {
      metricRows.splice(metricRows.indexOf(r), 1);
      const had = metricReady(r);
      syncAggregates();
      drawMetrics();
      if (had) markPending();
    });
    row.append(op, fsel, x);
    box.append(row);
  }
  const add = el("button", "", "+ metric");
  add.type = "button";
  add.addEventListener("click", () => {
    metricRows.push({ op: "avg", field: "" });
    drawMetrics();
  });
  box.append(add);
}

// ---- column menu ----
// A click on a Samples header label or on ⋯ in the Columns tab opens a menu with
// the column's formatting (saved to the schema), hide, sort and placement.

let menuPath = "";
let menuAnchor = null;
const MENU_CONTROL = "button:enabled, select:enabled, input:enabled";
let labelCommit = null; // saves the menu's label input if it changed
let labelDraft = null; // the label input's text while it is unsaved, else null

// colInfo is what the page knows of a column: its schema field, else its
// result column, else a bare string field.
function colInfo(path) {
  const f = fieldByPath(path);
  if (f) return f;
  const c = lastResult && lastResultKey === resultKey() && Array.isArray(lastResult.columns)
    ? lastResult.columns.find((x) => x.path === path) : null;
  return { path, type: (c && c.type) || "string", label: (c && c.label) || "" };
}

// setPins sets the pinned columns (and optionally the hidden ones) and runs
// the query. fill is written explicitly: pinning would otherwise turn the
// unset fill off and drop the adaptive columns the user is looking at. In Live
// it sets Live's own columns (pinEdit), and the lines and the place stay.
function setPins(columns, hide) {
  Object.assign(state, pinEdit(state, columns, hide));
  if (!inLive()) return runQuery();
  setLiveColumns(columns);
  saveURL();
  syncFavHead();
  drawLiveColumns();
}

// pinList is the list pinAt edits: the pins, or Live's columns.
function pinList() {
  return inLive() ? state.liveColumns || [] : state.columns;
}

// shownPinned is the pinned paths the result shows, in the pins' order: a
// move not yet drawn counts, so quick clicks on an arrow add up.
function shownPinned() {
  const shown = new Set(shownColumns().map((c) => c.path));
  return pinList().filter((p) => shown.has(p));
}

// hideColumn unpins path and hides it, so the interval does not bring it
// back; the last shown column stays.
function hideColumn(path) {
  if (!hideable(path)) {
    renderColumnNames(); // its box is still checked
    return;
  }
  const r = removeColumn({ columns: pinList(), hide: state.hide }, path);
  toggleColumn(path, r.columns, r.hide);
}

// toggleColumn sets the columns after path was shown or hidden, and draws the
// Columns tab's list before the answer.
function toggleColumn(path, columns, hide) {
  if (!inLive()) toggled.add(path);
  setPins(columns, hide);
  if (!inLive()) renderColumnNames(); // in Live setPins did
}

// addColumn pins path at the end of the pinned columns and unhides it. It
// counts as on show, so it appears even when no matched record holds it.
function addColumn(path) {
  if (onShow && !inLive()) onShow.paths = onShow.paths.filter((p) => p !== path).concat(path);
  toggleColumn(path, pinAt(pinList(), shownPinned(), path, Infinity), unhide(state.hide, path));
}

// columnIcons is the column menu's icon row: hide (or show again); move to the start, left,
// right and to the end; then fit width and crop/wrap.
function columnIcons(path, shown) {
  const row = el("div", "menu-icons");
  const i = shown.indexOf(path);
  // A pinned column moves only within the pins: they always come first.
  const sp = shownPinned();
  const last = sp.includes(path) ? sp.length - 1 : shown.length - 1;
  const f = fieldByPath(path); // null for a Table-view metric column
  const add = (content, tip, disabled, onClick) => {
    const b = el("button", "menu-icon");
    b.type = "button";
    b.dataset.tip = tip; // shown under the row at once (app.css), unlike a title
    b.setAttribute("aria-label", tip + " (" + path + ")");
    b.disabled = disabled;
    if (typeof content === "string") {
      b.classList.add("glyph");
      b.textContent = content;
    } else b.append(content);
    b.addEventListener("click", onClick);
    row.append(b);
  };
  const gap = () => row.append(el("span", "menu-icons-gap"));
  if (i < 0) add(icon("show"), "show column", false, () => addColumn(path));
  else add(icon("hide"), hideable(path) ? "hide column" : "the last column cannot be hidden", !hideable(path), () => hideColumn(path));
  gap();
  add(VCR.first, "move to start", i <= 0, () => moveColumnTo(path, 0));
  add(VCR.left, "move left", i <= 0, () => stepColumn(path, -1));
  add(VCR.right, "move right", i < 0 || i === last, () => stepColumn(path, 1));
  add(VCR.last, "move to end", i < 0 || i === last, () => moveColumnTo(path, last));
  gap();
  const th = $("head").querySelector('th[data-path="' + CSS.escape(path) + '"]');
  const temp = !inLive() && !!(th && th.dataset.temp);
  const sized = Object.hasOwn(temp ? tempWidths : widths.all(state.source), path);
  const fit = inLive() ? ["default width", "the width is the default"] : ["fit width to content", "width already fits its content"];
  add(icon("fit"), fit[sized ? 0 : 1], !sized, () => {
    fitColumn(path, temp);
    refreshColumnMenu();
  });
  if (f && !inLive()) { // a line of Live never wraps
    const tip = f.wrap ? "crop long text" : "wrap long text";
    add(icon(f.wrap ? "crop" : "wrap"), tip, false, () => saveFieldFormat(path, { wrap: !f.wrap }));
  }
  return row;
}

// fitColumn drops a column's dragged width so it sizes to its content again.
function fitColumn(path, temp) {
  if (temp) {
    delete tempWidths[path];
    applyWidths();
  } else {
    saveWidth(path, 0);
  }
}

// copyColumnValues copies the column's shown values, one per line.
async function copyColumnValues(path, button) {
  const vals = inLive() ? liveValues(path) : [];
  if (!inLive()) {
    const ths = Array.from($("head").children);
    const i = ths.findIndex((th) => th.dataset.path === path);
    if (i < 0) return;
    for (const tr of $("body").children) {
      if (tr.classList.contains("detail")) continue; // an opened record, not a value
      const td = tr.children[i];
      if (td) vals.push(td.textContent);
    }
  }
  try {
    await navigator.clipboard.writeText(vals.join("\n"));
    button.textContent = "✓ Copied " + vals.length.toLocaleString() + (vals.length === 1 ? " value" : " values");
    setTimeout(() => {
      button.textContent = "Copy values";
    }, 1200);
  } catch (err) {
    button.textContent = "Copy failed: " + err.message;
  }
}

// moveColumnTo puts shown column path at index to.
function moveColumnTo(path, to) {
  setPins(pinAt(pinList(), shownPinned(), path, to), unhide(state.hide, path));
}

// stepColumn moves shown column path by one place, from where it is now.
function stepColumn(path, by) {
  const pins = shownPinned();
  const at = pins.includes(path) ? pins.indexOf(path) : currentColumns().indexOf(path);
  if (at + by >= 0) moveColumnTo(path, at + by);
}

// alphabetizeColumns orders the shown columns by the name on show, ignoring
// case, then by full path. A shown timestamp column stays first.
function alphabetizeColumns() {
  const shown = currentColumns();
  const names = headings(shown);
  const key = (p) => colName(colInfo(p), names).toLowerCase();
  const cols = shown.sort((a, b) => {
    if (a === "timestamp" || b === "timestamp") return a === "timestamp" ? -1 : b === "timestamp" ? 1 : 0;
    const ka = key(a);
    const kb = key(b);
    if (ka !== kb) return ka < kb ? -1 : 1;
    return a < b ? -1 : a > b ? 1 : 0;
  });
  setPins(cols);
}

function closeColumnMenu() {
  if (labelCommit) labelCommit();
  labelCommit = null;
  labelDraft = null;
  $("col-menu").hidden = true;
  $("col-menu").replaceChildren();
  menuPath = "";
  menuAnchor = null;
}

// placeMenu puts a menu below anchor, kept inside the viewport.
function placeMenu(menu, anchor) {
  menu.hidden = false;
  const r = anchor.getBoundingClientRect();
  const m = menu.getBoundingClientRect();
  let left = r.left;
  let top = r.bottom + 4;
  if (left + m.width > window.innerWidth - 8) left = window.innerWidth - 8 - m.width;
  if (top + m.height > window.innerHeight - 8) top = Math.max(8, window.innerHeight - 8 - m.height);
  menu.style.left = Math.max(8, left) + window.scrollX + "px";
  menu.style.top = top + window.scrollY + "px";
}

function menuButton(text, onClick, disabled) {
  const b = el("button", "menu-item", text);
  b.type = "button";
  b.disabled = !!disabled;
  b.addEventListener("click", onClick);
  return b;
}

function menuRow(label, control) {
  const l = el("label", "menu-row");
  l.append(el("span", "", label), control);
  return l;
}

function openColumnMenu(path, anchorEl) {
  if (lastResultKey !== resultKey()) return;
  if (menuPath === path && menuAnchor === anchorEl) {
    closeColumnMenu();
    return;
  }
  closeColumnMenu();
  menuPath = path;
  menuAnchor = anchorEl;
  drawColumnMenu();
  placeMenu($("col-menu"), anchorEl);
  if (schemaData && !fieldByPath(path)) lookForField(path);
}

// lookForField asks for the schema again when the open menu's column isn't in
// it: records that came since it was loaded (in Live, say) may hold the field,
// and then it can be formatted. An answer overtaken by a schema load, a save
// or another menu is dropped.
async function lookForField(path) {
  const app = state.app, source = state.source, seq = schemaSeq, saves = fieldSaves;
  let fresh;
  try {
    fresh = await api("GET", schemaURL(source));
  } catch {
    return; // the menu keeps its reason
  }
  if (seq !== schemaSeq || saves !== fieldSaves || state.app !== app || state.source !== source) return;
  if (menuPath !== path || fieldByPath(path)) return;
  schemaData = fresh;
  if (fieldByPath(path)) refreshColumnMenu();
}

// syncMenuAnchor finds the open menu's anchor again after a redraw of the
// headings or the Columns tab's list. A field no longer on show has no ⋯: its
// box stands in.
function syncMenuAnchor() {
  if (!menuPath || menuAnchor.isConnected) return;
  const path = '[data-path="' + CSS.escape(menuPath) + '"]';
  const row = columnRow(menuPath);
  menuAnchor = (menuAnchor.classList.contains("ll-th") ? $("live-list").querySelector(".ll-th" + path)
    : menuAnchor.classList.contains("th-menu") ? $("head").querySelector("th" + path + " .th-menu")
    : row && (row.querySelector(".col-more") || row.querySelector("input"))) || menuAnchor;
}

// refreshColumnMenu redraws the open column menu where it is, after a change
// made in it (or a new result): only a click outside it or Esc closes it. The
// focused control and a label being typed are kept.
function refreshColumnMenu() {
  if (!menuPath) return;
  const menu = $("col-menu");
  // A redraw would close a drop-down that is open: redraw once it is done.
  const open = CSS.supports("selector(:open)") ? menu.querySelector("select:open") : null;
  if (open) {
    open.addEventListener("blur", refreshColumnMenu, { once: true });
    return;
  }
  const controls = () => Array.from(menu.querySelectorAll("button, select, input"));
  const at = document.activeElement;
  const i = controls().indexOf(at);
  const caret = i >= 0 && at.type === "text" ? [at.selectionStart, at.selectionEnd] : null;
  const draft = labelDraft ? labelDraft() : null;
  labelCommit = null; // removing a focused input blurs it, which must not save
  syncMenuAnchor();
  drawColumnMenu(draft);
  // A control the change disabled (a move that reached the end) takes no focus.
  const again = i < 0 ? null : controls()[i] && !controls()[i].disabled ? controls()[i] : menu.querySelector(MENU_CONTROL);
  if (!again) return;
  again.focus({ preventScroll: true });
  if (caret && again.type === "text") again.setSelectionRange(caret[0], caret[1]);
}

// drawColumnMenu fills the menu for menuPath; draft is the label's unsaved
// text, if any.
function drawColumnMenu(draft) {
  const path = menuPath;
  const menu = $("col-menu");
  menu.replaceChildren();
  const f = colInfo(path);
  const why = noFormatWhy(fieldByPath(path), !!(schemaData && schemaData.schema), state.app);
  const row = (name, control) => {
    control.disabled = !!why;
    if (why) control.setAttribute("aria-describedby", "col-menu-why");
    menu.append(menuRow(name, control));
  };
  const shown = currentColumns();
  const title = el("div", "menu-title fpath");
  title.append(breakable(path));
  menu.append(title, columnIcons(path, shown));
  const vis = selectOf(VISUALIZERS, f.visualizer || defaultVisualizer(path, f.type), (v) => saveFieldFormat(path, { visualizer: v }));
  row("visualizer", vis);
  if (UNIT_TYPES.has(f.type)) {
    row("unit", selectOf(UNITS, f.unit || "", (v) => saveFieldFormat(path, { unit: v })));
  }
  const label = el("input");
  label.type = "text";
  label.placeholder = path;
  label.value = f.label || "";
  let saved = label.value;
  if (typeof draft === "string") label.value = draft;
  labelDraft = () => (label.value === saved ? null : label.value);
  labelCommit = () => {
    if (label.value === saved) return;
    saved = label.value;
    saveFieldFormat(path, { label: label.value });
  };
  label.addEventListener("keydown", (e) => {
    if (e.key === "Enter") {
      e.preventDefault();
      labelCommit();
    }
  });
  label.addEventListener("blur", () => labelCommit && labelCommit());
  row("label", label);
  if (why) {
    const note = el("div", "menu-why", why);
    note.id = "col-menu-why";
    menu.append(note);
  }
  menu.append(el("hr"));
  // Live's order is the lines' arrival.
  for (const [text, d] of inLive() || isOriginal(state.source, path) ? [] : [["Sort ascending", false], ["Sort descending", true]]) {
    const on = sortedBy(path, d);
    const b = menuButton((on ? "✓ " : "") + text, () => sortBy(path, d));
    b.setAttribute("role", "menuitemcheckbox");
    b.setAttribute("aria-checked", on ? "true" : "false");
    b.classList.toggle("checked", on);
    menu.append(b);
  }
  menu.append(menuButton("Copy values", (e) => copyColumnValues(path, e.currentTarget), !shown.includes(path)));
}

// sortedBy reports whether the rows are in path's order, descending or not.
// With no sort chosen the server orders by timestamp, newest first (the
// Heatmap list by duration, longest first); logs in Samples then read
// downward, so they are in ascending order.
function sortedBy(path, desc) {
  if (isReading(state.view, state.source, state.sort)) return path === "timestamp" && !desc;
  const s = listSort();
  return s.field === path && s.desc === desc;
}

// sortArrows are a column's ascending and descending buttons. The one matching
// the current order is lit (with no sort chosen, the server orders by
// timestamp, newest first); clicking a lit arrow returns to that default. For
// logs that read downward ▲ is lit and names that order; a click on it goes
// to the oldest ones.
function sortArrows(path) {
  const box = el("span", "col-sort");
  if (isOriginal(state.source, path)) return box; // no order by raw
  const reading = isReading(state.view, state.source, state.sort);
  for (const d of [false, true]) {
    const b = el("button", "sort-btn", d ? "▼" : "▲");
    b.type = "button";
    const on = sortedBy(path, d);
    b.classList.toggle("on", on);
    b.setAttribute("aria-pressed", on ? "true" : "false");
    b.title = on && reading ? orderChoices(state.view, state.source)[0].label : on ? "sorted " + (d ? "descending" : "ascending") + "; click for the default order" : "sort " + (d ? "descending" : "ascending");
    b.setAttribute("aria-label", "sort " + path + (d ? " descending" : " ascending"));
    b.addEventListener("click", () => {
      state.sort = on && !reading ? { field: "", desc: true } : { field: path, desc: d };
      runQuery();
    });
    box.append(b);
  }
  return box;
}

function sortBy(path, desc) {
  state.sort = { field: path, desc };
  runQuery();
}

function wireColumns() {
  const menu = $("col-menu");
  // Keep focus (and the label input) from being lost to a button press
  // before its click lands; the label still saves when the menu closes.
  menu.addEventListener("mousedown", (e) => {
    if (e.target.closest("button")) e.preventDefault();
  });
  document.addEventListener("click", (e) => {
    if (!menuPath) return;
    // The path, not the target: a redraw may have taken the target out.
    if (e.composedPath().includes(menu)) return;
    if (menuAnchor && menuAnchor.contains(e.target)) return;
    closeColumnMenu();
  });
  document.addEventListener("keydown", (e) => {
    if (e.key !== "Escape" || !menuPath) return;
    const back = menu.contains(document.activeElement) ? menuAnchor : null;
    closeColumnMenu();
    if (back) back.focus();
  });
  wireColumnNames();
  $("col-restore").addEventListener("click", () => {
    closeColumnMenu();
    if (inLive()) {
      setPins(defaultQuery(state.source).columns);
      return;
    }
    onShow = null;
    state.columns = [];
    state.hide = [];
    state.fill = true;
    runQuery();
  });
  $("col-adaptive").addEventListener("change", toggleAdaptive);
  $("col-filter").addEventListener("input", renderColumnNames);
  $("col-filter").addEventListener("keydown", (e) => {
    if (e.key !== "Escape") return;
    e.preventDefault();
    $("col-filter").value = "";
    renderColumnNames();
  });
  $("col-az").addEventListener("click", alphabetizeColumns);
  $("col-all").addEventListener("click", showAllColumns);
}

// ---- saving a column's formatting ----

let formatSaves = Promise.resolve();

// saveFieldFormat merges patch (visualizer, unit, label, wrap, type) into
// path's field of the mode's effective schema and saves that field, for every
// app. Saves run one after another, each from the schema the previous one
// reloaded, so none loses another's edit.
async function saveFieldFormat(path, patch) {
  const source = state.source;
  const loaded = () => schemaData && schemaData.schema && (schemaData.schema.source || "log") === source;
  // A field the schema lacks would be sent blank, over what is saved for its
  // name (noFormatWhy).
  if (!loaded() || !fieldByPath(path)) return;
  // Apply locally first so the page shows the change before the reload, and
  // again when the save runs: an earlier save's reload replaces schemaData.
  const apply = () => {
    const f = Object.assign(fieldByPath(path), patch);
    if (!UNIT_TYPES.has(f.type)) f.unit = "";
    return f;
  };
  // Only the edited field is sent; the server merges it by path. Field
  // settings are source-wide, so the kind's inferred type and visualizer go
  // along only when this edit set them (a unit edit needs its type).
  const bodyOf = () => {
    const fb = schemaFieldBody(apply());
    if (!("type" in patch) && !("unit" in patch)) fb.type = "";
    if (!("visualizer" in patch)) fb.visualizer = "";
    return { fields: [fb] };
  };
  const made = bodyOf();
  // Headers and cells are formatted by the server, so a change shows once the
  // save lands.
  const app = state.app;
  const current = () => state.app === app && state.source === source;
  const run = async () => {
    // The edit is saved even when the user has left its app or source: the
    // schema is then another's, and the body made at the edit is sent. So it
    // is when a reload no longer has the field.
    const body = current() && loaded() && fieldByPath(path) ? bodyOf() : made;
    try {
      await api("PUT", schemaURL(source), body);
      fieldSaves++;
      // The app shown now may be another than the edit's: the setting is its
      // too, and an edit made from its stale schema would erase it. A load
      // still out (not loaded) asks again itself.
      if (state.source !== source || !loaded()) return;
      const shown = state.app, seq = schemaSeq;
      const fresh = await api("GET", schemaURL(source));
      if (seq !== schemaSeq || state.app !== shown || state.source !== source) return;
      schemaData = fresh;
      if (inLive()) {
        rebuildExplore();
        // A label is only in the headings.
        if (Object.keys(patch).every((k) => k === "label")) layoutLive();
        else reformatLive(path);
        drawLiveColumns();
      } else {
        rebuildExplore();
        runQuery();
      }
    } catch (err) {
      showError("saving the schema: " + (err.detail || err.message));
    }
  };
  formatSaves = formatSaves.then(run);
  return formatSaves;
}

// schemaFieldBody is the saved form of a field: the PUT /api/schema body.
function schemaFieldBody(f) {
  return {
    path: f.path, type: f.type, unit: UNIT_TYPES.has(f.type) ? f.unit || "" : "",
    visualizer: f.visualizer, label: f.label || "", hidden: !!f.hidden, wrap: !!f.wrap,
  };
}

// ---- schema panel ----

const TYPES = ["int", "float", "bool", "string", "duration", "timestamp", "json"];
const VISUALIZERS = ["raw", "number", "plain", "link", "local-time", "duration", "severity", "sql", "json", "multiline"];
const UNITS = ["", "s", "ms", "us", "ns"];
const UNIT_TYPES = new Set(["timestamp", "duration"]);

// isStackPath mirrors schema.isStackPath in Go.
function isStackPath(path) {
  const last = path.slice(path.lastIndexOf(".") + 1).toLowerCase();
  return last === "stack" || last === "stacktrace" || last === "stack_trace";
}

// defaultVisualizer mirrors schema.DefaultVisualizer in Go.
function defaultVisualizer(path, type) {
  if (path === "pid" || path === "httpRequest.status") return "plain";
  if (["insertId", "trace", "spanId", "hostname"].includes(path) || path.startsWith("labels.")) return "raw";
  if (path === "timestamp" || path === "receiveTimestamp") return "local-time";
  if (path === "severity_text") return "severity";
  if (path === "httpRequest.latency") return "duration";
  if (path === "httpRequest.requestUrl") return "link";
  if (path === "db.query.text" || path === "db.statement") return "sql";
  if (type === "string" && isStackPath(path)) return "multiline";
  switch (type) {
    case "int":
    case "float":
      return "number";
    case "duration":
      return "duration";
    case "timestamp":
      return "local-time";
    case "json":
      return "json";
  }
  return "raw";
}

let schemaDraft = [];

function selectOf(values, current, onChange) {
  const s = el("select");
  for (const v of values) {
    const o = el("option", "", v === "" ? "—" : v);
    o.value = v;
    s.append(o);
  }
  if (!values.includes(current)) {
    const o = el("option", "", current);
    o.value = current;
    s.append(o);
  }
  s.value = current;
  s.addEventListener("change", () => onChange(s.value));
  return s;
}

function renderSchemaTable() {
  const body = $("schema-body");
  body.replaceChildren();
  for (const f of schemaDraft) {
    const tr = el("tr");
    tr.dataset.path = f.path;
    const unitTd = el("td");
    const drawUnit = () => {
      unitTd.replaceChildren();
      if (UNIT_TYPES.has(f.type)) unitTd.append(selectOf(UNITS, f.unit || "", (v) => (f.unit = v)));
    };
    const visSel = selectOf(VISUALIZERS, f.visualizer, (v) => (f.visualizer = v));
    visSel.className = "vis";
    const typeSel = selectOf(TYPES, f.type, (v) => {
      if (f.visualizer === defaultVisualizer(f.path, f.type)) {
        f.visualizer = defaultVisualizer(f.path, v);
        visSel.value = f.visualizer;
      }
      f.type = v;
      if (!UNIT_TYPES.has(v)) f.unit = "";
      drawUnit();
    });
    typeSel.className = "type";
    drawUnit();
    const label = el("input");
    label.type = "text";
    label.value = f.label || "";
    label.addEventListener("input", () => (f.label = label.value));
    const hidden = el("input");
    hidden.type = "checkbox";
    hidden.checked = !!f.hidden;
    hidden.addEventListener("change", () => (f.hidden = hidden.checked));
    const badges = el("td");
    if (f.saved) badges.append(badge("saved", "saved"));
    const td = (node) => {
      const c = el("td");
      c.append(node);
      return c;
    };
    tr.append(el("td", "fpath", f.path), el("td", "muted", f.inferred || ""), td(typeSel), unitTd, td(visSel),
      td(label), td(hidden), el("td", "num", (f.count || 0).toLocaleString()), badges);
    body.append(tr);
  }
}

function fillSchemaDialog() {
  schemaDraft = schemaFields().map((f) => Object.assign({}, f));
  const mode = state.source === "otel" ? "Spans" : "Logs";
  $("schema-title").textContent = "Schema · " + mode;
  renderSchemaTable();
}

async function openSchema() {
  $("schema-status").textContent = "";
  await loadSchema();
  fillSchemaDialog();
  const d = $("schema-dialog");
  if (!d.open) d.showModal();
}

async function saveSchema() {
  const status = $("schema-status");
  status.className = "status";
  status.textContent = "saving…";
  // Only fields that differ from the loaded schema are sent. Field settings
  // are source-wide, so the kind's inferred type and visualizer go along only
  // when this edit changed them (a unit edit needs its type).
  const loadedFields = new Map(schemaFields().map((f) => [f.path, f]));
  const changed = [];
  for (const d of schemaDraft) {
    const l = loadedFields.get(d.path);
    const b = schemaFieldBody(d);
    const lb = l && schemaFieldBody(l);
    if (lb && JSON.stringify(lb) === JSON.stringify(b)) continue;
    if (lb && lb.type === b.type && lb.unit === b.unit) b.type = "";
    if (lb && lb.visualizer === b.visualizer) b.visualizer = "";
    changed.push(b);
  }
  if (!changed.length) {
    status.textContent = "no changes";
    return;
  }
  const body = { fields: changed };
  try {
    const res = await api("PUT", schemaURL(state.source), body);
    await loadSchema();
    rebuildExplore();
    fillSchemaDialog();
    status.textContent = "saved to " + res.path;
    runQuery();
  } catch (err) {
    status.className = "status inline-error";
    status.textContent = err.detail || err.message;
  }
}

function wireSchema() {
  $("schema-open").addEventListener("click", () => openSchema().catch((err) => showError(err.message)));
  $("schema-save").addEventListener("click", saveSchema);
  $("schema-close").addEventListener("click", () => $("schema-dialog").close());
}

// ---- saving a favorite ----

const FAV_SAVE_TITLE = "save this query as a favorite";

// favSaved fills the heart for a moment, so a save shows.
let favSavedTimer = 0;
function favSaved(name) {
  const b = $("fav-save");
  b.classList.add("saved");
  b.title = "saved \"" + name + "\"";
  clearTimeout(favSavedTimer);
  favSavedTimer = setTimeout(() => {
    b.classList.remove("saved");
    b.title = FAV_SAVE_TITLE;
  }, 1600);
}

// savedQuery is the query a favorite keeps: state without the app (the
// scope says where it belongs), the batch offset, a heatmap cell or format.
function savedQuery() {
  const { app, offset, cell, format, sql, ...q } = JSON.parse(JSON.stringify(pageQuery(state)));
  return q;
}

// pinsOf sets q's columns, hide and fill to the state's pins (not the
// columns on show), with fill written as a boolean so a saved favorite
// never reads as an override saved before favorites carried columns.
function pinsOf(q) {
  const { columns, hide, fill } = pageQuery(state);
  q.columns = Array.isArray(columns) ? columns.slice() : [];
  q.hide = Array.isArray(hide) ? hide.slice() : [];
  q.fill = fillOn({ columns, fill });
  return q;
}

// ---- the open favorite: modified, Save, Revert, Reset ----

// curFav is the listed favorite openFav names, or null.
function curFav() {
  return (openFav && favs.find((f) => sameFav(f, openFav))) || null;
}

// favModified reports whether the state differs from f's query (range,
// focus and app don't count; see columns.js isModified).
function favModified(f) {
  // A favorite naming no view has the other views' columns, also in Live.
  const q = f.query && f.query.view ? pageQuery(state) : state;
  return isModified(q, f.query, { DEFAULT_FROM, DEFAULT_TOP, view: (openFav && openFav.view) || state.view, range: state.range });
}

// dropClearedFav closes the open favorite's label when the filters and the
// search were all removed from a favorite that has some: the state no
// longer is that favorite. The columns stay.
function dropClearedFav() {
  if (!openFav || state.filters.length || state.search) return;
  const f = curFav();
  const q = (f && f.query) || {};
  if (!((Array.isArray(q.filters) && q.filters.length) || (typeof q.search === "string" && q.search))) return;
  openFav = null;
  renderFavList();
}

// syncFavHead shows the open favorite in the results header, with Save and
// Revert while the state differs from it, and Reset whenever the state
// isn't the mode's default built-in as saved.
function syncFavHead() {
  const f = curFav();
  const modified = !!f && favModified(f);
  $("fav-head").hidden = !f;
  if (f) $("fav-name").textContent = rootLabel();
  const save = $("fav-head-save");
  save.hidden = !modified;
  save.disabled = !!f && !favWritable(f);
  save.title = !f ? "" : favWritable(f) ? "save this query over \"" + f.name + "\"" : NEED_APP;
  $("fav-revert").hidden = !modified;
  if (f) $("fav-revert").title = "back to \"" + f.name + "\" as saved";
  const isDefault = !!f && f.builtin && f.id === DEFAULT_FAV[state.source] && !modified;
  $("fav-reset").hidden = isDefault;
}

// saveOverFav is the header's Save: the state into the open favorite (a
// built-in's global override), keeping the favorite's own saved range so a
// favorite on the default range still opens in the range on show.
async function saveOverFav() {
  const f = curFav();
  if (!f || !favWritable(f)) return;
  const q = pinsOf(savedQuery());
  q.range = f.query && f.query.range ? JSON.parse(JSON.stringify(f.query.range)) : { from: DEFAULT_FROM, to: "now" };
  try {
    await api("PUT", favPath(f), { name: f.name, description: f.description || "", scope: f.scope, query: q });
  } catch (err) {
    showError("saving the favorite: " + (err.detail || err.message));
    return;
  }
  favSaved(f.name);
  reloadLists();
}

function wireFavHead() {
  // The header redraws on every query; keep a press from losing its click.
  for (const id of ["fav-head-save", "fav-revert", "fav-reset"]) $(id).addEventListener("mousedown", (e) => e.preventDefault());
  $("fav-head-save").addEventListener("click", () => saveOverFav());
  $("fav-revert").addEventListener("click", () => {
    const f = curFav();
    if (f) openFavorite(f, { push: false }).catch((err) => showError(err.message));
  });
  $("fav-reset").addEventListener("click", () => {
    savePending();
    dropRuns(); // see openFavorite
    clearBranch();
    openDefault(state.source, { push: true }).catch((err) => showError(err.message));
  });
}

// ---- the Save dialog ----

let favDlg = null; // {cur: the open favorite (listed) or null, orig and range: {from, to}, busy}

// relativeRange reports whether r moves with the clock: From all or a time
// ago, To now.
function relativeRange(r) {
  const from = r.from || DEFAULT_FROM;
  return (from === "all" || isAgo(from)) && (r.to || "now") === "now";
}

let copyTimer = 0;

// copyLink copies href and shows "Copied" on the button for a moment.
async function copyLink(href) {
  closeCopyMenu();
  const b = $("copy-link");
  try {
    await copyText(href);
    b.textContent = "Copied";
  } catch (e) {
    b.textContent = "Copy failed";
  }
  clearTimeout(copyTimer);
  copyTimer = setTimeout(() => (b.textContent = "Copy link"), 1500);
}

function closeCopyMenu() {
  $("copy-link-menu").hidden = true;
  $("copy-link").setAttribute("aria-expanded", "false");
}

// openCopyMenu offers the page URL as it is, and with a relative range also
// the same page with the range as the result resolved it.
function openCopyMenu() {
  const menu = $("copy-link-menu");
  menu.replaceChildren();
  const add = (label, href, enabled = true, title = "") => {
    const b = document.createElement("button");
    b.type = "button";
    b.className = "link";
    b.setAttribute("role", "menuitem");
    b.textContent = label;
    b.disabled = !enabled;
    b.title = title;
    b.addEventListener("click", () => copyLink(href));
    menu.append(b);
  };
  if (relativeRange(state.range)) {
    const from = state.range.from || DEFAULT_FROM;
    add("Copy link (" + (from === "all" ? "all time" : "last " + from) + ")", location.href);
    const ready = !!lastResult && lastResultKey === resultKey() &&
      JSON.stringify(request(state)) === shownRequest && !$("run-query").classList.contains("pending");
    const ex = exactRange(state.range, lastResult, new Date().toISOString());
    const span = ex.from ? shortLocal(ex.from) + "–" + shortLocal(ex.to) : "all → " + shortLocal(ex.to);
    add("Copy link (exact times " + span + ")", ready ? withRange(location.href, ex) : "", ready, ready ? "" : "waiting for a result of the applied query");
  } else {
    add("Copy link", location.href);
  }
  menu.hidden = false;
  $("copy-link").setAttribute("aria-expanded", "true");
}

function wireCopyLink() {
  const btn = $("copy-link");
  btn.addEventListener("click", (e) => {
    e.stopPropagation();
    if ($("copy-link-menu").hidden) openCopyMenu();
    else closeCopyMenu();
  });
  document.addEventListener("click", (e) => {
    if (!$("copy-link-menu").contains(e.target)) closeCopyMenu();
  });
  document.addEventListener("keydown", (e) => {
    if (e.key !== "Escape" || $("copy-link-menu").hidden) return;
    e.preventDefault(); // the menu takes this Esc: the open trace or aggregate view stays
    closeCopyMenu();
  }, true);
}

// openSaveDialog opens the Save dialog for the query on show, filled from
// the open favorite when there is one.
function openSaveDialog() {
  const cur = curFav();
  const fixed = readOnly() || !!(cur && cur.builtin); // a built-in (or its override) is global
  // An empty From stays empty: the server reads it as no start (an
  // absolute range saved from all, or a run with no start).
  const range = { from: state.range.from ?? DEFAULT_FROM, to: state.range.to || "now" };
  favDlg = { cur, orig: range, range: { ...range }, busy: false };
  $("fd-name").value = cur ? cur.name : "";
  $("fd-desc").value = cur ? cur.description || "" : "";
  const scope = fixed ? "global" : cur ? cur.scope : "app";
  $("fd-scope-app").checked = scope === "app";
  $("fd-scope-global").checked = scope === "global";
  $("fd-scope-app").disabled = fixed;
  $("fd-scope-global").disabled = fixed;
  $("fd-scope").title = fixed ? (readOnly() ? "under All a favorite is saved for all apps" : "a built-in belongs to all apps") : "";
  const rel = relativeRange(range);
  $("fd-rel").checked = rel;
  $("fd-abs").checked = !rel;
  drawDialogRange();
  $("fd-save").hidden = !(cur && favWritable(cur));
  $("fd-save").title = cur ? "replace \"" + cur.name + "\" with this query" : "";
  setDialogError("");
  $("fav-dialog").showModal();
  $("fd-name").select();
}

function setDialogError(msg) {
  $("fd-error").textContent = msg;
  $("fd-error").hidden = !msg;
}

// setDialogRange switches the range between Relative and Absolute. Back to
// the mode the dialog opened in, the range on show returns; otherwise a
// relative range becomes the last result's resolved times, and an absolute
// one the whole minutes back from now to its From.
function setDialogRange(relative) {
  const orig = favDlg.orig;
  if (relativeRange(orig) === relative) {
    favDlg.range = { ...orig };
  } else if (!relative) {
    favDlg.range = exactRange(orig, lastResult, new Date().toISOString());
  } else {
    const t = Date.parse(orig.from);
    favDlg.range = isNaN(t)
      ? { from: "all", to: "now" }
      : { from: Math.max(1, Math.round((Date.now() - t) / 60000)) + "m", to: "now" };
  }
  drawDialogRange();
}

// drawDialogRange shows the range as it will be saved.
function drawDialogRange() {
  const r = favDlg.range;
  let text = (r.from || "(no start)") + " → " + r.to;
  const m = /^(\d+)m$/.exec(r.from);
  if (m && r.to === "now") text += " (the last " + m[1] + " minute" + (m[1] === "1" ? "" : "s") + " whenever it opens)";
  $("fd-range").textContent = text;
}

// saveFromDialog saves the query: as a new favorite (POST), or over the
// open one (PUT). A name clash keeps the dialog open with the message.
async function saveFromDialog(asNew) {
  if (!favDlg || favDlg.busy) return;
  const cur = favDlg.cur;
  if (!asNew && !(cur && favWritable(cur))) return;
  const name = $("fd-name").value.trim();
  if (!name) {
    setDialogError("Name is required");
    $("fd-name").focus();
    return;
  }
  const q = savedQuery();
  q.range = { ...favDlg.range };
  pinsOf(q);
  const body = { name, description: $("fd-desc").value.trim(), scope: $("fd-scope-global").checked ? "global" : "app", query: q };
  // A new favorite belongs to the page's mode; a save over one keeps its modes.
  if (asNew) body.modes = [focus.tests ? "test" : "app"];
  favDlg.busy = true;
  let l;
  try {
    l = asNew ? await api("POST", withApp("/api/favorites"), body) : await api("PUT", favPath(cur), body);
  } catch (err) {
    setDialogError(err.status === 409 ? "A favorite with that name exists" : err.detail || err.message);
    $("fd-name").focus();
    return;
  } finally {
    favDlg.busy = false;
  }
  $("fav-dialog").close();
  openFav = { scope: l.scope, app: l.scope === "app" ? l.app || state.app : "", id: l.id, view: state.view };
  // The page now shows the favorite as saved.
  const ranged = JSON.stringify(q.range) !== JSON.stringify(state.range);
  state.range = q.range;
  syncBar();
  saveURL();
  favSaved(l.name);
  if (ranged) rangeApplied();
  else reloadLists();
}

function wireFavorites() {
  $("fav-save").title = FAV_SAVE_TITLE;
  $("fav-save").addEventListener("click", openSaveDialog);
  $("fd-save").addEventListener("click", () => saveFromDialog(false));
  $("fd-save-new").addEventListener("click", () => saveFromDialog(true));
  $("fd-cancel").addEventListener("click", () => $("fav-dialog").close());
  $("fd-rel").addEventListener("change", () => setDialogRange(true));
  $("fd-abs").addEventListener("change", () => setDialogRange(false));
  // Enter in a text box saves: over the open favorite when it can, else new.
  $("fav-dialog").addEventListener("keydown", (e) => {
    if (e.key !== "Enter" || e.isComposing || !(e.target instanceof HTMLInputElement) || e.target.type !== "text") return;
    e.preventDefault();
    saveFromDialog($("fd-save").hidden);
  });
  // The ⋯ menu closes on a press outside it or on Escape.
  document.addEventListener("mousedown", (e) => {
    if (favMenu && !favMenu.el.contains(e.target) && e.target !== favMenu.button) closeFavMenu();
  });
  document.addEventListener("keydown", (e) => {
    if (e.key === "Escape" && favMenu) closeFavMenu();
  });
  // The menu is placed once; a scroll of the list or the page would leave
  // it away from its row.
  document.addEventListener("scroll", (e) => {
    if (favMenu && !favMenu.el.contains(e.target)) closeFavMenu();
  }, true);
  $("table-copy").append(copyTableBar(shownTable, "", { formats: ["md", "csv", "tsv", "json", "jsonl", "yaml", "toon"], fetchText: fetchExport }));
}

// setSidebar slides the controls panel open or closed. The panel stays in
// the DOM, inert while closed so its controls leave the tab order.
function setSidebar(open) {
  document.body.classList.toggle("sidebar-closed", !open);
  $("sidebar").inert = !open;
  const b = $("sb-toggle");
  b.textContent = open ? "◀" : "▶";
  b.title = open ? "hide the controls" : "show the controls";
  b.setAttribute("aria-expanded", open ? "true" : "false");
}

function wireSidebarToggle() {
  let open = true;
  try {
    open = localStorage.getItem(SIDEBAR_KEY) !== "closed";
  } catch {
    // remembering the panel is a per-browser convenience only
  }
  setSidebar(open);
  $("sb-toggle").addEventListener("click", () => {
    const next = document.body.classList.contains("sidebar-closed");
    setSidebar(next);
    try {
      localStorage.setItem(SIDEBAR_KEY, next ? "open" : "closed");
    } catch {
      // as above
    }
  });
}

// rootLabel names the results in the favorite's header: the view tab and
// the open favorite.
function rootLabel() {
  const view = state.view.charAt(0).toUpperCase() + state.view.slice(1);
  const f = curFav();
  return f ? view + " · " + f.name + (favModified(f) ? " · modified" : "") : view;
}

// ---- the event stream: serve restarts, views to show ----
// serve has an instance id, new at each start: every response carries it
// (X-Loghorn-Instance) and /api/events streams it. When it changes (air
// rebuilt and restarted serve) this page is stale, and the header's red
// RELOAD link shows. The stream also offers the views an AI client asks for
// (loghorn mcp): serve offers each to the last used page. A tab holds the
// stream while visible, and the last used one while hidden too (tabuse.js).
// A tab that shows again reconnects and learns of a restart it missed.

let instance = "";
let events = null; // the EventSource while the tab holds the stream
let eventsURL = ""; // its URL: Live's also says when new records are in

const tabUse = makeTabUse(typeof BroadcastChannel === "undefined" ? null : new BroadcastChannel("loghorn.used"), () => syncEvents(), tabStore());

// tabStore is the tab's sessionStorage, or null where the browser refuses it.
function tabStore() {
  try {
    return window.sessionStorage;
  } catch {
    return null;
  }
}

function noteInstance(id) {
  if (!id) return;
  if (!instance) instance = id;
  else if (id !== instance) $("reload").hidden = false;
}

function closeEvents() {
  if (events) events.close();
  events = null;
}

// syncEvents opens the stream when the tab should hold it, and closes it
// otherwise. A stale page keeps it: a view to show reloads it. Live, while
// visible, needs a stream that also tells of new records. There is one stream
// at a time.
function syncEvents() {
  const live = inLive() && !document.hidden;
  const url = "/api/events?" + (live ? "live=1&" : "") + "used=" + tabUse.at();
  const want = tabUse.holds(document.hidden);
  if (!want || eventsURL !== url) closeEvents();
  if (!want || events) return;
  const es = new EventSource(url);
  events = es;
  eventsURL = url;
  es.addEventListener("instance", (e) => {
    if (events !== es) return;
    noteInstance(e.data);
    if (live) liveEvents.instance(e.data);
  });
  es.addEventListener("show", (e) => takeView(e.data));
  if (live) {
    es.addEventListener("data", (e) => {
      if (events !== es) return;
      liveEvents.data(JSON.parse(e.data));
      if (!state.app) firstApp();
    });
    es.addEventListener("error", () => {
      if (events === es) liveEvents.offline();
    });
  }
  // EventSource retries a dropped stream itself (serve down: connection
  // refused); it gives up only on a bad answer. Start over a little later.
  es.addEventListener("error", () => {
    if (es.readyState !== EventSource.CLOSED || events !== es) return;
    events = null;
    setTimeout(syncEvents, 2000);
  });
}

// firstApp takes the app of the first records to arrive when Live was opened on
// an empty store, which had none to choose.
let findingApp = false, findAgain = false;

async function firstApp() {
  if (!session) return;
  // Data that comes while it looks, or soon after, may be the first there is.
  if (findingApp) {
    findAgain = true;
    return;
  }
  findingApp = true;
  findAgain = false;
  try {
    await loadSession(); // the store was empty when last asked; it chooses the app
    if (state.app) await refresh();
  } catch {
    // the next records try again
  } finally {
    setTimeout(() => {
      findingApp = false;
      if (findAgain && !state.app) firstApp();
    }, 1000);
  }
}

// tabUsed marks this tab as the last used one.
function tabUsed() {
  tabUse.use();
  closeEvents(); // opened anew, it tells the server so
  syncEvents();
}

function watchEvents() {
  $("reload").addEventListener("click", () => location.reload());
  document.addEventListener("visibilitychange", () => {
    syncEvents();
    if (!document.hidden) liveEvents.visible();
  });
  window.addEventListener("focus", tabUsed);
  if (document.hidden) syncEvents();
  else tabUsed();
}

// typedTag: text in the value box of a row with several values, not entered yet.
const typedTag = (t) => !!t.many && typedText(t) !== "";

// unsavedEdits reports whether showing another view would lose what the user
// is doing: a change Apply hasn't taken, a filter row outside the query (it
// was refused, or has no value yet), a metric with no field yet, or an open
// dialog or column menu.
function unsavedEdits() {
  return ($("run-query").classList.contains("pending") && !sqlWaits)
    || allTriples().some((t) => (typedTag(t) || (t.path && !t.filter)) && !untouchedDraft(t))
    || metricRows.some((r) => !metricReady(r))
    || !$("col-menu").hidden
    || !!document.querySelector("dialog[open]");
}

// started resolves once the first load is over. shownViews takes the views
// offered one after another, none before that.
let markStarted;
const started = new Promise((resolve) => (markStarted = resolve));
let shownViews = started;

function takeView(id) {
  shownViews = shownViews.then(() => takeNow(id)).catch((err) => showError(err.message));
}

// takeNow takes the view serve offers under id, or refuses it to keep the
// user's edits; the client then opens a new tab. It answers only when the
// page can show the view: an answer given earlier would tell the client that
// it is shown while the user goes on typing in the old one. Serve withdraws an
// offer that waits too long.
async function takeNow(id) {
  const busy = unsavedEdits();
  const stale = !$("reload").hidden;
  let url = "";
  try {
    ({ url } = await api("POST", "/api/show/" + encodeURIComponent(id), { busy, hidden: document.hidden, stale }));
  } catch {
    return; // no longer on offer: the client opened a new tab for it
  }
  if (url) await showView(url, stale);
}

// showView goes to url, the page URL of a view taken from serve, as a history
// step: Back returns to the view before. A stale page loads it, which also
// takes serve's new page; serve then holds the view for it (takeHeld).
async function showView(url, stale) {
  if (stale) {
    location.assign(url);
    return;
  }
  savePending(); // the entry about to be left
  dropRuns(); // before the push: a run still out would write its URL into the new entry
  history.pushState(takenState(url), "", url);
  if (!session || session.count === 0) await loadSession(); // records may have arrived since
  await followURL({ again: true }); // the client's count is new, so the rows must be
}

// takenState is the history state of url, a view taken from serve: its SQL,
// if any, runs without Apply.
function takenState(url) {
  const u = new URL(url, location.origin);
  const read = parsePageURL(u.pathname, u.search);
  const sql = read && read.page.query && read.page.query.sql;
  return sql ? ranSQLState(null, sql) : null;
}

// takeHeld takes the view that serve holds for this page, opened as
// /?show=<id>, and puts the view's own URL in its place. It is given once and
// for a minute; later the page opens its last query, and the message returned
// says why.
async function takeHeld(id) {
  try {
    const { url } = await api("POST", "/api/show/" + encodeURIComponent(id), { hidden: document.hidden });
    history.replaceState(takenState(url), "", url);
    return "";
  } catch (err) {
    history.replaceState(null, "", location.pathname);
    return (err.detail || err.message) + ": ask for it again";
  }
}

// start is the first load of page (loadURL's): a complete one opens as it
// says; else the query remembered for the last place (enterLast) returns, or
// its source's default built-in opens.
async function start(page) {
  if (!opensLast(page)) return refresh();
  const mine = followSeq;
  try {
    await loadSession();
    if (mine !== followSeq) return; // Back or Forward took over
    syncFocusApp(); // the mode says which remembered state returns
    if (!(await restoreState(state.app, state.source))) await openDefault(state.source);
  } catch (err) {
    showError(err.message);
  }
}

async function init() {
  wireSidebarToggle();
  watchEvents();
  const held = new URLSearchParams(location.search).get("show");
  const gone = held === null ? "" : await takeHeld(held);
  const page = loadURL();
  if (gone) {
    urlNotice = { text: gone, ran: false };
    showError(gone);
  }
  // Before anything shows a view (syncView).
  initLive({
    el, showError, clearError, fillRecordDetail, openView, openMenu: openColumnMenu, addColumn, noun: sourceNoun,
    post: (body, signal) => apiCall("POST", "/api/live", body, signal), // no wait cursor: Live asks all the time
    column: (path) => {
      const c = colInfo(path);
      return { ...c, visualizer: c.visualizer || defaultVisualizer(path, c.type) };
    },
    heading: colName,
    widths: savedWidths,
    saveWidth,
    menuOpen: () => menuPath !== "",
  });
  initFocus({
    api,
    onChange: focusChanged,
    beforeMode: () => {
      rememberState();
      dropRuns();
    },
    onMode: () => modeChanged().catch((err) => showError(err.message)),
    onPick: () => markPending(),
    onRow: syncBranchStart,
  });
  wireBar();
  syncView();
  initHeatSplit();
  wireHeatList();
  wireColumns();
  wireLimit();
  wireSchema();
  wireFavorites();
  wireFavHead();
  wirePointer();
  wireSubmit();
  wireRail();
  watchTableShown();
  window.addEventListener("popstate", () => {
    followURL().catch((err) => showError(err.message));
  });
  initTrace({ api, el, showError, clearError, fillRecordDetail, localTime, formatDuration, severityClass, severityName, openView, setTraceIds, pageURL, saveURL, inTests: () => focus.tests, getSource: () => state.source });
  if (state.view !== "trace") hideTraces(); // a stale span= or focus= goes with the next saveURL
  initAggregate({ api, el, showError, clearError, formatDuration, openView });
  initSQLView({
    api, el, clearError, openView, formatDuration, apply: () => submitQuery(true),
    // An edited query no longer is what its title says.
    onEdit: (text, chart) => {
      state.sql = sqlFromQ({ text, base: state.sql && state.sql.base, chart });
      markPending();
    },
    onFilled: (text, chart) => {
      if (!state.sql) return;
      state.sql = sqlFromQ({ ...state.sql, chart });
      if (state.sql.text === text) saveURL(); // else an edit waits for Apply
    },
    onChart: (chart) => {
      if (!state.sql) return; // no query yet: onEdit brings the chart along
      state.sql = sqlFromQ({ ...state.sql, chart });
      markPending();
    },
  });
  try {
    await start(page);
  } finally {
    markStarted();
  }
  rebuildExplore();
}

init();
