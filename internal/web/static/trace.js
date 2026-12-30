// loghorn trace waterfall: the Trace view (state.view "trace"), one trace's
// spans as a tree of timed bars. Every
// piece of log data reaches the DOM through textContent or attributes, never
// innerHTML. app.js passes its helpers to initTrace, so this module does not
// import app.js.

import { copyButton, copyTableBar } from "./copy.js";
import { defaultQuery, formatPageURL, parsePageURL } from "./pageurl.js";
import { makeSplit } from "./split.js";
import { sectionScales, splitSections } from "./viewstate.js";

const $ = (id) => document.getElementById(id);

let d = null; // deps from initTrace

// tv is the view's state. traces are the shown IDs in ID order, each with its
// /api/trace answer (data) or, when that failed, null and the error text.
const tv = {
  traces: [], // Array<{ traceId, data, error }>
  scale: "same", // "same": every section on the longest one's axis; "fill": each on its own
  collapsedSections: new Set(), // secKey of each collapsed section
  selected: null, // node id
  collapsed: new Set(), // node ids
  focus: "", // the node id whose subtree alone is shown, else ""
  logs: "tree",
  critical: false,
  sort: { col: -1, key: "", dir: 1 }, // self-time table; key "" is the order served
  find: { q: "", matches: [], i: -1, cur: null }, // cur: the matched node id last gone to
};

let traceSeq = 0; // the newest showTraces; older answers are dropped
// byId spans every loaded trace. On a node ID collision across traces (span
// IDs are meant to be unique, but a placeholder for one missing parent may
// repeat) the first trace's node wins; the later trace's children of it then
// get no twisty.
let byId = new Map(); // node id -> node
let traceOf = new Map(); // node id -> its tv.traces entry
// sections are drawn in this order: splitSections' sections of each loaded
// trace, with entry and nodes added, and { entry, error } for a failed one.
let sections = [];
let secOf = new Map(); // node id -> its section
let shownKey = null; // the ID list tv.collapsed and tv.collapsedSections belong to
let selfOf = null; // the entry the self-time table shows
let appColor = new Map(); // app -> colour index, set by renderTrace
let kidsOf = new Map(); // node id -> child nodes, in order
// want is the {span, focus} a load still waiting for its answer will apply,
// else null; until then the URL keeps them (traceParts).
let want = null;
let lastValues = { ids: [], op: "=" }; // the values of the newest showTraces, for Reload

export const GROUPS = ["db", "http", "rpc", "messaging", "gen_ai", "span"];

// typeGroup maps a node's type (trace.spanGroup on the server) to its colour group.
export function typeGroup(type) {
  const t = String(type || "");
  if (t === "db" || t.startsWith("db.")) return "db";
  if (t === "http" || t.startsWith("http.")) return "http";
  if (t === "rpc" || t.startsWith("rpc.")) return "rpc";
  if (t === "messaging" || t.startsWith("messaging.")) return "messaging";
  if (t === "gen_ai" || t.startsWith("gen_ai.")) return "gen_ai";
  return "span";
}

const isOpen = () => !$("trace").hidden && tv.traces.length > 0;

const LOGS_KEY = "loghorn.traceLogs";
const SCALE_KEY = "loghorn.traceScale";

// secKey names a section in tv.collapsedSections.
const secKey = (s) => s.entry.traceId + ":" + s.rootId;

// loadedTraces are the entries of tv.traces that have an answer.
const loadedTraces = () => tv.traces.filter((t) => t.data);

// currentTrace is the entry the detail pane, the self-time table and
// Aggregate this operation follow: the selected node's trace, else the first
// loaded one; null with none.
function currentTrace() {
  const t = tv.selected ? traceOf.get(tv.selected) : null;
  return t || loadedTraces()[0] || null;
}

const errText = (err) => (err && (err.detail || err.message)) || "failed";

// isLeaf reports whether a node is a log line or a span event: a point in
// time that the Logs & events toggle shows or hides.
const isLeaf = (n) => n.kind === "log" || n.kind === "event";

// shown reports whether a node gets a row: logs and events only when they are
// in the tree.
const shown = (n) => !isLeaf(n) || tv.logs === "tree";

function selectedNode() {
  return tv.selected ? byId.get(tv.selected) || null : null;
}

// traceParts is the view's part of a page (formatPageURL's): span, the
// selected span's ID, and focus, the ID of the one the view is focused on; ""
// for none, and with no trace shown. While a load is pending it is what that
// load applies.
export function traceParts() {
  if (want) return { span: want.span || "", focus: want.focus || "" };
  if (!isOpen()) return { span: "", focus: "" };
  const n = selectedNode();
  return { span: n && n.kind === "span" ? n.id : "", focus: tv.focus };
}

// writeURL pushes (push) or replaces the history entry with the page's URL
// (app.js pageURL, which takes traceParts; saveURL). A pushed entry is a focus
// on a span: unfocus goes Back over it.
function writeURL(push) {
  if (push) history.pushState({ traceFocus: true }, "", d.pageURL());
  else d.saveURL();
}

// urlSpanFocus is the page URL's span and focus, for a Trace load.
export function urlSpanFocus() {
  const read = parsePageURL(location.pathname, location.search);
  const { span = "", focus = "" } = read ? read.page : {};
  return { span, focus };
}

export function initTrace(deps) {
  d = deps;
  const p = urlSpanFocus();
  if (p.span || p.focus) want = p; // the page URL's, until its load applies them
  $("trace-reload").addEventListener("click", reloadTrace);
  $("trace-focus").addEventListener("click", () => {
    if (tv.focus) unfocus();
    else focusOn(tv.selected);
  });
  $("trace-agg").addEventListener("click", () => {
    const cur = currentTrace();
    const root = operationRoot(cur && cur.data);
    if (root && root.name) d.openView("aggregate", { name: root.name });
  });
  try {
    if (localStorage.getItem(LOGS_KEY) === "hidden") tv.logs = "hidden";
    if (localStorage.getItem(SCALE_KEY) === "fill") tv.scale = "fill";
  } catch {}
  $("trace-scale").addEventListener("click", () => {
    tv.scale = tv.scale === "same" ? "fill" : "same";
    try {
      localStorage.setItem(SCALE_KEY, tv.scale);
    } catch {}
    renderTrace();
  });
  $("trace-logs").addEventListener("click", () => {
    tv.logs = tv.logs === "tree" ? "hidden" : "tree";
    try {
      localStorage.setItem(LOGS_KEY, tv.logs);
    } catch {}
    const sel = selectedNode();
    if (tv.logs === "hidden" && sel && isLeaf(sel)) {
      tv.selected = null;
      $("trace-detail").replaceChildren();
      writeURL(false);
    }
    renderTrace();
  });
  const find = $("trace-find");
  find.addEventListener("input", () => {
    tv.find.q = find.value;
    tv.find.cur = null;
    refreshFind();
    if (tv.find.matches.length) goToMatch(0);
    else renderTrace();
  });
  find.addEventListener("keydown", (e) => {
    if (e.key === "Enter") {
      e.preventDefault();
      stepMatch(e.shiftKey ? -1 : 1);
    } else if (e.key === "Escape" && find.value) {
      e.preventDefault();
      find.value = "";
      tv.find.q = "";
      tv.find.cur = null;
      renderTrace();
    }
  });
  for (const [id, dir] of [["trace-prev", -1], ["trace-next", 1]]) {
    const b = $(id);
    b.addEventListener("mousedown", (e) => e.preventDefault());
    b.addEventListener("click", () => stepMatch(dir));
  }
  $("trace-critical").addEventListener("click", () => {
    tv.critical = !tv.critical;
    renderTrace();
  });
  $("trace-hide-leaves").addEventListener("click", () => {
    if (!tv.traces.length) return;
    for (const id of leafSteps(allVisible(), shownKids, tv.collapsed).hide) tv.collapsed.add(id);
    renderTrace();
  });
  $("trace-expand-leaves").addEventListener("click", () => {
    if (!tv.traces.length) return;
    for (const id of leafSteps(allVisible(), shownKids, tv.collapsed).expand) tv.collapsed.delete(id);
    renderTrace();
  });
  $("trace-expand").addEventListener("click", () => {
    tv.collapsed = new Set();
    tv.collapsedSections = new Set();
    renderTrace();
  });
  initSplit();
}

const EMPTY_TEXT = "Enter a trace_id in Filters, or click a trace ID in Samples.";

// showTraces shows the Trace view's traces: by trace ID (values.ids, one
// /api/trace request each, in parallel), or with no ID by span (which also
// selects that span; the row then takes its trace ID through
// d.setTraceIds). span and focus select and focus the loaded traces. A trace
// already loaded under the same ID is reused unless force (Reload). A failed
// ID shows as an error section in its place; only when every one fails does
// the page's error banner show. A newer call, or hideTraces, supersedes this
// one. With neither an ID nor a span the view shows its empty state.
export async function showTraces(values, { span = "", focus = "", force = false } = {}) {
  const mine = ++traceSeq;
  lastValues = { ids: ((values && values.ids) || []).slice(), op: (values && values.op) || "=" };
  const ids = lastValues.ids;
  if (!ids.length && !span) {
    want = null;
    showEmpty(EMPTY_TEXT);
    return;
  }
  want = { span, focus };
  let entries;
  if (ids.length) {
    const cached = new Map(force ? [] : loadedTraces().map((t) => [t.traceId, t.data]));
    const got = await Promise.allSettled(ids.map((id) =>
      cached.has(id) ? Promise.resolve(cached.get(id)) : d.api("GET", "/api/trace?trace=" + encodeURIComponent(id))));
    if (mine !== traceSeq) return;
    entries = got.map((r, i) => r.status === "fulfilled"
      ? { traceId: ids[i], data: r.value, error: "" }
      : { traceId: ids[i], data: null, error: errText(r.reason) });
  } else {
    let data;
    try {
      data = await d.api("GET", "/api/trace?span=" + encodeURIComponent(span));
    } catch (err) {
      if (mine !== traceSeq) return;
      want = null;
      d.showError(errText(err));
      showEmpty("");
      return;
    }
    if (mine !== traceSeq) return;
    entries = [{ traceId: data.traceId || "", data, error: "" }];
    if (data.traceId) {
      lastValues = { ids: [data.traceId], op: "=" };
      d.setTraceIds([data.traceId]);
    }
  }
  want = null;
  if (!entries.some((t) => t.data)) {
    d.showError(entries.length === 1 ? entries[0].error : entries.map((t) => t.traceId + ": " + t.error).join("; "));
    showEmpty("");
    return;
  }
  d.clearError();
  const key = entries.map((t) => t.traceId).join(",");
  const same = key === shownKey;
  const prev = same ? tv.selected : null;
  setData(entries);
  if (!same) {
    shownKey = key;
    tv.collapsed = new Set();
    tv.collapsedSections = new Set();
  }
  let sel = null;
  if (span) {
    const norm = String(span).trim().toLowerCase();
    sel = byId.get(norm) || byId.get(span) || byId.get("missing:" + norm) || null;
  }
  else if (same && prev && byId.has(prev)) sel = byId.get(prev);
  tv.focus = focusable(focus) ? focus : "";
  if (tv.focus) tv.collapsed.delete(tv.focus);
  if (sel && !inFocus(sel)) sel = null;
  tv.selected = sel ? sel.id : null;
  if (sel) expandAncestors(sel);
  renderTrace();
  writeURL(false);
  if (sel) selectNode(sel.id, { scroll: true });
  else $("trace-detail").replaceChildren();
}

// hideTraces forgets the shown trace and supersedes a pending load (the page
// left the Trace view).
export function hideTraces() {
  ++traceSeq;
  want = null;
  shownKey = null; // reopening the same IDs starts with nothing collapsed
  clearView();
}

// followTraceURL applies the page URL's span and focus to the loaded trace
// without a fetch (Back and Forward between the whole trace and a focus on
// one of its spans). A load still pending takes them instead.
export function followTraceURL() {
  const p = urlSpanFocus();
  if (want) {
    want = p;
    return;
  }
  if (tv.traces.length) showEntry(p);
}

// clearView empties the view and forgets its trace.
function clearView() {
  tv.traces = [];
  sections = [];
  secOf = new Map();
  traceOf = new Map();
  tv.selected = null;
  tv.focus = "";
  byId = new Map();
  kidsOf = new Map();
  for (const id of ["trace-head", "trace-legend", "trace-rows", "trace-detail", "trace-self"]) $(id).replaceChildren();
}

// showEmpty clears the view to text alone (none: blank), its tools off.
function showEmpty(text) {
  clearView();
  setTools(false);
  if (text) $("trace-rows").append(d.el("p", "trace-empty", text));
}

// setTools turns the toolbar's controls on or off; renderTrace then sets
// the ones that depend on the trace.
function setTools(on) {
  for (const c of $("trace-tools").querySelectorAll("button, input")) c.disabled = !on;
}

function reloadTrace() {
  if (!tv.traces.length) return;
  const n = selectedNode();
  showTraces(lastValues, { span: n && n.kind === "span" ? n.id : "", focus: tv.focus, force: true });
}

// focusable reports whether id names a node the view can focus on: a span,
// or a placeholder for one, that has children.
function focusable(id) {
  const n = id ? byId.get(id) : null;
  return !!n && (n.kind === "span" || n.kind === "missing") && (n.children || 0) > 0;
}

// inFocus reports whether n is the focused node or under it (always true
// with no focus).
function inFocus(n) {
  if (!tv.focus) return true;
  for (let p = n; p; p = byId.get(p.parent)) if (p.id === tv.focus) return true;
  return false;
}

// focusOn shows only the subtree of node id, its time axis spanning that
// node, as a new history entry (Back returns to the whole trace).
function focusOn(id) {
  if (!focusable(id) || tv.focus === id) return;
  tv.focus = id;
  tv.selected = id;
  tv.collapsed.delete(id);
  renderTrace();
  selectNode(id, { push: true });
  $("trace-pane").scrollTop = 0;
}

// unfocus shows the whole trace: Back over the entry focusOn pushed, else
// (a deep link or reload of a focused view, which has nothing below it) the
// current entry is rewritten without the focus.
function unfocus() {
  if (history.state && history.state.traceFocus) {
    history.back(); // followURL calls followTraceURL
    return;
  }
  tv.focus = "";
  renderTrace();
  writeURL(false);
}

// showEntry shows the loaded trace as history entry q names it (Back and
// Forward between the whole trace and a focus on one of its spans).
function showEntry(q) {
  tv.focus = focusable(q.focus) ? q.focus : "";
  if (tv.focus) tv.collapsed.delete(tv.focus);
  const norm = String(q.span || "").trim().toLowerCase();
  let sel = norm ? byId.get(norm) || byId.get("missing:" + norm) || null : null;
  if (sel && !inFocus(sel)) sel = null;
  if (!sel && tv.selected && byId.has(tv.selected) && inFocus(byId.get(tv.selected))) sel = byId.get(tv.selected);
  tv.selected = sel ? sel.id : null;
  if (sel) expandAncestors(sel);
  renderTrace();
  if (sel) selectNode(sel.id, { scroll: true });
  else $("trace-detail").replaceChildren();
}

// setData takes entries (tv.traces' new value) and indexes their nodes and
// sections.
function setData(entries) {
  tv.traces = entries;
  tv.sort = { col: -1, key: "", dir: 1 };
  byId = new Map();
  kidsOf = new Map();
  traceOf = new Map();
  secOf = new Map();
  sections = [];
  for (const t of entries) {
    if (!t.data) {
      sections.push({ entry: t, error: t.error || "failed" });
      continue;
    }
    const nodes = t.data.nodes || [];
    const own = new Map();
    for (const n of nodes) {
      own.set(n.id, n);
      if (byId.has(n.id)) continue; // a collision: the first trace's node wins
      byId.set(n.id, n);
      traceOf.set(n.id, t);
    }
    for (const n of nodes) {
      if (!n.parent || traceOf.get(n.id) !== t || traceOf.get(n.parent) !== t) continue;
      if (!kidsOf.has(n.parent)) kidsOf.set(n.parent, []);
      kidsOf.get(n.parent).push(n);
    }
    for (const s of splitSections(t.data)) {
      const sec = { ...s, entry: t, nodes: s.nodeIds.map((id) => own.get(id)) };
      for (const n of sec.nodes) if (traceOf.get(n.id) === t) secOf.set(n.id, sec);
      sections.push(sec);
    }
  }
}

// shownKids are a node's children that get rows.
function shownKids(n) {
  return (kidsOf.get(n.id) || []).filter(shown);
}

// leafSteps gives, for vis (the rows shown, in tree order), the ids Hide
// leaves collapses and the ids Expand leaves expands, one level each: hide
// are the open nodes with children whose children are all leaves or
// collapsed; expand are the collapsed nodes with children. kids(n) are n's
// children that get rows.
export function leafSteps(vis, kids, collapsed) {
  const hide = [];
  const expand = [];
  for (const n of vis) {
    const ks = kids(n);
    if (!ks.length) continue;
    if (collapsed.has(n.id)) expand.push(n.id);
    else if (ks.every((k) => collapsed.has(k.id) || !kids(k).length)) hide.push(n.id);
  }
  return { hide, expand };
}

function expandAncestors(n) {
  for (let p = byId.get(n.parent); p; p = byId.get(p.parent)) tv.collapsed.delete(p.id);
}

// visibleNodes are the nodes of list (a section's, in tree order) that get a
// row: shown kinds whose ancestors are all expanded.
// With a focus, only the focused node and its subtree, as copies whose depth
// counts from the focused node.
function visibleNodes(list) {
  const out = [];
  let skipBelow = Infinity; // depth of a collapsed node whose subtree is skipped
  let nodes = list;
  let base = 0;
  if (tv.focus) {
    const i = nodes.findIndex((n) => n.id === tv.focus);
    if (i >= 0) {
      base = nodes[i].depth;
      let j = i + 1;
      while (j < nodes.length && nodes[j].depth > base) j++;
      nodes = nodes.slice(i, j);
    }
  }
  for (const n of nodes) {
    if (n.depth > skipBelow) continue;
    skipBelow = Infinity;
    if (!shown(n)) continue;
    out.push(base ? { ...n, depth: n.depth - base } : n);
    if (tv.collapsed.has(n.id)) skipBelow = n.depth;
  }
  return out;
}

// drawnSections are the sections the waterfall draws, in order, each with
// vis (its rows; none when collapsed or failed), t0 (the ms its axis starts
// at), len (its own extent) and D (its axis length). With a focus, only the
// focused node's section, its axis spanning the node's subtree (fill).
function drawnSections() {
  const fnode = tv.focus ? byId.get(tv.focus) : null;
  const fsec = fnode ? secOf.get(fnode.id) : null;
  if (fsec) {
    // The subtree's extent: a child may start before or end after the span.
    let t0 = fnode.startMs || 0;
    let t1 = t0 + (fnode.durationMs || 0);
    for (const n of fsec.nodes) {
      if (!inFocus(n)) continue;
      t0 = Math.min(t0, n.startMs || 0);
      t1 = Math.max(t1, (n.startMs || 0) + (n.durationMs || 0));
    }
    return [{ sec: fsec, vis: visibleNodes(fsec.nodes), t0, len: t1 - t0, D: Math.max(t1 - t0, 0.001), collapsed: false }];
  }
  const timed = sections.filter((s) => !s.error);
  const scales = sectionScales(timed, tv.scale);
  const D = new Map(timed.map((s, i) => [s, scales[i]]));
  return sections.map((s) => {
    if (s.error) return { sec: s, vis: [] };
    const collapsed = tv.collapsedSections.has(secKey(s));
    return { sec: s, vis: collapsed ? [] : visibleNodes(s.nodes), t0: s.t0, len: s.t1 - s.t0, D: D.get(s), collapsed };
  });
}

// allVisible are the rows of every drawn section, in order.
const allVisible = () => drawnSections().flatMap((x) => x.vis);

const fmtMs = (ms) => d.formatDuration(ms / 1000, "ms");
// levelName is a log node's level as it shows, "" for none.
const levelName = (n) => n.severity_text || d.severityName(n.severity_number);

// axisStep is the smallest 1/2/5 × 10ⁿ ms step giving at most 10 intervals.
function axisStep(D) {
  let p = Math.pow(10, Math.floor(Math.log10(D / 10)));
  for (;;) {
    for (const m of [1, 2, 5]) if (D / (m * p) <= 10) return m * p;
    p *= 10;
  }
}

export function plural(n, word) {
  return n.toLocaleString() + " " + word + (n === 1 ? "" : "s");
}

// findMatches are the ids, in section order and pre-order within one, of
// the spans whose name contains the find text (case-insensitive) and, with
// logs and events in the tree, the logs whose message does and the events
// whose name or exception message does. Collapsed sections count too: going
// to a match there opens it.
function findMatches() {
  const q = tv.find.q.trim().toLowerCase();
  if (!q || !tv.traces.length) return [];
  const out = [];
  for (const n of sections.flatMap((s) => s.nodes || [])) {
    if (byId.get(n.id) !== n) continue; // the losing node of an ID collision
    if (tv.focus && !inFocus(n)) continue;
    let text = "";
    if (n.kind === "span") text = n.name;
    else if (n.kind === "log" && tv.logs === "tree") text = n.message;
    else if (n.kind === "event" && tv.logs === "tree") text = (n.name || "") + "\n" + (n.message || "");
    if (text && text.toLowerCase().includes(q)) out.push(n.id);
  }
  return out;
}

// refreshFind recomputes the matches and the count label.
function refreshFind() {
  const f = tv.find;
  f.matches = findMatches();
  f.i = f.cur ? f.matches.indexOf(f.cur) : -1;
  const count = $("trace-count");
  if (!f.q.trim()) count.textContent = "";
  else if (!f.matches.length) count.textContent = "no matches";
  else count.textContent = (f.i < 0 ? "–" : f.i + 1) + " of " + f.matches.length;
  $("trace-find").placeholder = tv.logs === "tree" ? "find spans, logs and events" : "find spans";
}

function goToMatch(i) {
  const f = tv.find;
  if (!f.matches.length) return;
  f.i = i;
  f.cur = f.matches[i];
  selectNode(f.cur, { scroll: true });
  renderTrace(); // marks the matches and the count
  const row = [...$("trace-rows").children].find((r) => r.dataset.id === f.cur);
  if (row) row.scrollIntoView({ block: "center" });
}

// stepMatch goes to the next (dir 1) or previous (-1) match, wrapping.
function stepMatch(dir) {
  const f = tv.find;
  if (!f.matches.length) return;
  const m = f.matches.length;
  goToMatch(f.i < 0 ? (dir > 0 ? 0 : m - 1) : (f.i + dir + m) % m);
}

// operationRoot is the span the aggregate view merges from: the first
// depth-0 span, else the first span whose parent is a depth-0 placeholder (a
// remote parent). null when there is none.
function operationRoot(data) {
  const nodes = (data && data.nodes) || [];
  const top = nodes.find((n) => n.kind === "span" && n.depth === 0);
  if (top) return top;
  const holders = new Set(nodes.filter((n) => n.kind === "missing" && n.depth === 0).map((n) => n.id));
  return nodes.find((n) => n.kind === "span" && holders.has(n.parent)) || null;
}

// renderTrace redraws the header, legend and, per section, its head, axis
// and rows.
// aggOffered is whether Aggregate this operation shows for trace entry cur:
// it has an operation root, and the page is in Spans (Aggregate is Spans
// only).
function aggOffered(cur) {
  return !!operationRoot(cur && cur.data) && d.getSource() === "otel";
}

function renderTrace() {
  const live = loadedTraces();
  if (!live.length) return;
  setTools(true);
  const cur = currentTrace();
  $("trace-agg").hidden = !aggOffered(cur);
  refreshFind();
  $("trace").classList.toggle("critical-on", tv.critical);
  $("trace-critical").setAttribute("aria-pressed", tv.critical ? "true" : "false");
  $("trace-logs").textContent = tv.logs === "tree" ? "Logs & events: in tree" : "Logs & events: hidden";
  const sb = $("trace-scale");
  sb.textContent = tv.scale === "same" ? "Same scale" : "Fill width";
  sb.setAttribute("aria-pressed", tv.scale === "same" ? "true" : "false");
  sb.title = tv.scale === "same"
    ? "every section's axis is as long as the longest section's; click to give each section the full width"
    : "each section's axis spans that section alone; click to put every section on the same scale";
  const matched = new Set(tv.find.matches);
  const runOf = new Map(); // span id -> its run; first span id -> its run
  const runFirst = new Map();
  for (const t of live) {
    for (const r of t.data.serialRuns || []) {
      runFirst.set(r.first, r);
      for (const id of r.spans || []) runOf.set(id, r);
    }
  }
  const fnode = tv.focus ? byId.get(tv.focus) : null;
  const apps = [...new Set(live.flatMap((t) => t.data.apps || []))];
  const multi = apps.length > 1;
  // appColor gives each app of a multi-app view a colour index.
  appColor = new Map(apps.map((s, i) => [s, i]));

  renderHead(live, apps, fnode);
  const sel = selectedNode();
  const fb = $("trace-focus");
  fb.textContent = tv.focus ? "Whole trace" : "Focus on span";
  fb.disabled = !tv.focus && !(sel && focusable(sel.id));
  fb.title = tv.focus ? "show every span of the trace again" : "show only the selected span and its subtree, the axis spanning it";

  // legend: only the groups present
  const present = new Set();
  for (const n of byId.values()) if (n.kind === "span") present.add(typeGroup(n.type));
  const legend = $("trace-legend");
  legend.replaceChildren();
  for (const g of GROUPS) {
    if (!present.has(g)) continue;
    const item = d.el("span", "legend-item");
    item.append(d.el("span", "legend-swatch bar-" + g), d.el("span", "", g));
    legend.append(item);
  }
  if (multi) {
    legend.append(d.el("span", "legend-sep"));
    for (const s of apps) {
      const item = d.el("span", "legend-item");
      const sw = d.el("span", "legend-swatch svc-swatch");
      paintApp(sw, s);
      item.append(sw, d.el("span", "", s));
      legend.append(item);
    }
  }

  $("trace-grid").style.gridTemplateColumns = multi ? "minmax(240px, 35%) max-content 1fr" : "minmax(240px, 35%) 1fr";

  // sections: a lone one needs no head row (the header says it all)
  const drawn = drawnSections();
  const heads = sections.length > 1;
  const rows = [];
  const allVis = [];
  for (const x of drawn) {
    if (x.sec.error) {
      rows.push(errorRow(x.sec));
      continue;
    }
    if (heads) rows.push(sectionHead(x.sec, { collapsed: x.collapsed, twisty: !fnode }));
    if (x.collapsed) continue;
    const { D, t0 } = x;
    const step = axisStep(D);
    const gridStep = (step / D) * 100 + "%";
    rows.push(axisRow(D, x.len, step, multi));
    const guides = treeGuides(x.vis);
    x.vis.forEach((n, i) => {
      const row = traceRow(n, guides[i], { D, t0, multi, run: runFirst.get(n.id), inRun: runOf.has(n.id) });
      row.style.setProperty("--grid-step", gridStep);
      if (matched.has(n.id)) row.classList.add("match");
      rows.push(row);
    });
    allVis.push(...x.vis);
  }
  $("trace-rows").replaceChildren(...rows);
  const steps = leafSteps(allVis, shownKids, tv.collapsed);
  $("trace-hide-leaves").disabled = !steps.hide.length;
  $("trace-expand-leaves").disabled = !steps.expand.length;
  $("trace-expand").disabled = !tv.collapsedSections.size &&
    ![...tv.collapsed].some((id) => byId.has(id) && shownKids(byId.get(id)).length);
  renderSelfTable();
  layoutSplit();
}

// counts is the "n spans · n logs · n events" text of answers.
function counts(list) {
  const sum = (k) => list.reduce((a, x) => a + (x[k] || 0), 0);
  const events = sum("eventCount");
  return plural(sum("spanCount"), "span") + " · " + plural(sum("logCount"), "log") + (events ? " · " + plural(events, "event") : "");
}

// startText is a span of time t, local, its ISO form as the title; null
// when t is not a valid time.
function startText(t) {
  if (isNaN(t.getTime())) return null;
  const s = d.el("span", "", d.localTime(t));
  s.title = t.toISOString();
  return s;
}

// renderHead draws the header above the toolbar: one trace as its ID, start,
// duration and counts; several as their count, the failed ones and the
// counts of the loaded ones. apps are the loaded traces' apps; fnode the
// focused node, else null.
function renderHead(live, apps, fnode) {
  const head = $("trace-head");
  head.replaceChildren();
  if (tv.traces.length === 1) {
    const data = live[0].data;
    const id = d.el("span", "trace-id", data.traceId);
    id.title = "trace ID";
    head.append(id);
    const start = startText(new Date(data.start));
    if (start) head.append(start);
    head.append(d.el("span", "", fmtMs(data.durationMs || 0)));
  } else {
    head.append(d.el("span", "trace-id", plural(tv.traces.length, "trace")));
    const failed = tv.traces.length - live.length;
    if (failed) head.append(d.el("span", "trace-note", failed.toLocaleString() + " failed"));
    const cut = live.filter((t) => t.data.truncated).length;
    if (cut) head.append(d.el("span", "trace-note", plural(cut, "trace") + " cut at the first 10000 spans, logs and events"));
  }
  head.append(d.el("span", "muted", counts(live.map((t) => t.data)) + " · " + plural(apps.length, "app")));
  if (tv.traces.length === 1 && live[0].data.truncated) head.append(d.el("span", "trace-note", "showing the first 10000 spans, logs and events"));
  if (fnode) {
    const f = d.el("span", "trace-focus-note", "focused on " + (fnode.name || fnode.id) + " · " +
      fmtMs(fnode.durationMs || 0) + " from +" + fmtMs(fnode.startMs || 0));
    f.title = "only this span's subtree; the axis spans it. Whole trace (or Back) shows every span.";
    head.append(f);
  }
}

// sectionHead is the row above section s: a twisty that collapses it (when
// twisty), on a trace's first section its trace ID and counts, the root's
// name, the local start time, the duration and, for a later root of the same
// trace, its offset from the first.
function sectionHead(s, { collapsed, twisty }) {
  const row = d.el("div", "trace-section-head" + (collapsed ? " collapsed" : ""));
  const data = s.entry.data;
  if (twisty) {
    const tw = d.el("button", "twisty", collapsed ? "▸" : "▾");
    tw.type = "button";
    tw.title = collapsed ? "expand this section" : "collapse this section";
    tw.setAttribute("aria-expanded", collapsed ? "false" : "true");
    tw.addEventListener("click", () => {
      const k = secKey(s);
      if (!tv.collapsedSections.delete(k)) tv.collapsedSections.add(k);
      renderTrace();
    });
    row.append(tw);
  }
  if (s.index === 0) {
    const id = d.el("span", "trace-id", data.traceId || s.entry.traceId);
    id.title = "trace ID";
    row.append(id);
  }
  const root = s.nodes.find((n) => n.id === s.rootId) || null;
  let name = "logs and events";
  if (root && root.kind === "span") name = root.name || root.id;
  else if (root && root.kind === "missing") name = "(Missing span " + root.name + ")";
  const label = d.el("span", "sec-root", name);
  label.title = "the section's root";
  row.append(label);
  const start = startText(new Date(Date.parse(data.start) + s.t0));
  if (start) row.append(start);
  row.append(d.el("span", "", fmtMs(s.t1 - s.t0)));
  if (s.index === 0) row.append(d.el("span", "muted", counts([data])));
  else row.append(d.el("span", "sec-offset", "+" + fmtMs(s.offsetMs) + " after the first"));
  return row;
}

// errorRow is the row in place of a trace that failed to load: its ID and
// the error text.
function errorRow(s) {
  const row = d.el("div", "trace-section-error");
  const id = d.el("span", "trace-id", s.entry.traceId);
  id.title = "trace ID";
  row.append(id, d.el("span", "", s.error));
  return row;
}

// axisRow is a section's time axis: D ms long, labelled every step ms. A
// zero-length section (len 0, one log line) gets only the 0 label.
function axisRow(D, len, step, multi) {
  const axis = d.el("div", "trace-axis");
  axis.append(d.el("div"));
  if (multi) axis.append(d.el("div"));
  const track = d.el("div", "ax-track");
  const end = len > 0 ? D * (1 + 1e-9) : 0;
  for (let i = 0; i * step <= end; i++) {
    const pct = ((i * step) / D) * 100;
    const lab = d.el("span", "ax-label", fmtMs(i * step));
    if (i === 0) lab.classList.add("first");
    else if (pct > 94) lab.classList.add("last");
    lab.style.left = pct + "%";
    track.append(lab);
  }
  axis.append(track);
  return axis;
}

// ---- splitter between the waterfall and the detail below it ----

let split = null;

function initSplit() {
  split = makeSplit({
    bar: $("trace-split"),
    pane: $("trace-pane"),
    container: $("trace"),
    storageKey: "loghorn.traceSplit",
    initial: 0.75,
    min: 80,
  });
  // The window, the sidebar toggle or the error banner can move the pane.
  new ResizeObserver(() => {
    if (isOpen()) split.layout();
  }).observe($("trace"));
}

const layoutSplit = () => split && split.layout();

// treeGuides gives, for each node of vis (the rows in tree order, each with
// id, parent and depth), its connector cells: "v" (a line) or "" (blank) per
// ancestor level below the root, then "tee" or "end" for its own elbow.
export function treeGuides(vis) {
  const last = new Set(); // ids with no later visible sibling
  const seen = new Set();
  for (let i = vis.length - 1; i >= 0; i--) {
    if (!seen.has(vis[i].parent)) last.add(vis[i].id);
    seen.add(vis[i].parent);
  }
  const lineAt = []; // lineAt[k]: the ancestor at depth k has a later visible sibling
  return vis.map((n) => {
    const guides = [];
    for (let k = 1; k < n.depth; k++) guides.push(lineAt[k] ? "v" : "");
    if (n.depth > 0) guides.push(last.has(n.id) ? "end" : "tee");
    lineAt[n.depth] = !last.has(n.id);
    return guides;
  });
}

// renderSelfTable draws the per-name self-time table below the detail box,
// of the current trace (currentTrace).
function renderSelfTable() {
  const box = $("trace-self");
  const cur = currentTrace();
  const data = cur && cur.data;
  selfOf = cur;
  box.replaceChildren();
  const rows = (data && data.selfTime) || [];
  if (!rows.length) return;
  const D = Math.max(data.durationMs || 0, 0.001);
  const cols = [
    ["name", "name", false],
    ["count", "count", true],
    ["totalMs", "total", true],
    ["selfMs", "self", true],
    ["selfMs", "self %", true],
  ];
  const sorted = rows.slice();
  const { key, dir } = tv.sort;
  if (key) {
    sorted.sort((a, b) => {
      const x = a[key], y = b[key];
      return (typeof x === "string" ? x.localeCompare(y) : x - y) * dir;
    });
  }
  const table = d.el("table", "self-table");
  const tr = d.el("tr");
  cols.forEach(([k, label, num], i) => {
    const th = d.el("th", num ? "num" : "", label);
    th.tabIndex = 0;
    if (tv.sort.col === i) th.append(d.el("span", "sort-ind", dir > 0 ? " ▲" : " ▼"));
    const go = () => {
      const same = tv.sort.col === i;
      tv.sort = { col: i, key: k, dir: same ? -tv.sort.dir : k === "name" ? 1 : -1 };
      renderSelfTable();
    };
    th.addEventListener("click", go);
    th.addEventListener("keydown", (e) => {
      if (e.key === "Enter") go();
    });
    tr.append(th);
  });
  const head = d.el("thead");
  head.append(tr);
  table.append(head);
  const cells = (r) => [r.name, String(r.count), fmtMs(r.totalMs), fmtMs(r.selfMs), ((r.selfMs / D) * 100).toFixed(1) + "%"];
  const body = d.el("tbody");
  for (const r of sorted) {
    const row = d.el("tr");
    const name = d.el("td", "st-name", r.name);
    name.title = "find " + r.name;
    name.addEventListener("click", () => {
      const f = $("trace-find");
      f.value = r.name;
      tv.find.q = r.name;
      tv.find.cur = null;
      refreshFind();
      if (tv.find.matches.length) goToMatch(0);
      else renderTrace();
    });
    row.append(name, ...cells(r).slice(1).map((t) => d.el("td", "num", t)));
    body.append(row);
  }
  table.append(body);
  const head2 = d.el("div", "self-head");
  head2.append(copyTableBar(() => ({ headers: cols.map((c) => c[1]), rows: sorted.map(cells) })));
  if (tv.traces.length > 1) head2.prepend(d.el("span", "muted self-of", "trace " + data.traceId));
  box.append(head2, table);
}

// SVC_COLORS is how many app colours there are before they repeat: two
// bands of 8 hues, the second band offset half a step and darker (see .svc in
// app.css).
const SVC_COLORS = 16;

// svcHue is the hue of colour index i. Within a band, consecutive indexes are
// 135° apart, so the first apps of a trace never get neighbouring hues.
function svcHue(i) {
  i %= SVC_COLORS;
  return (((i * 3) % 8) * 45 + (i >= 8 ? 22.5 : 0) + 25) % 360;
}

// paintApp sets el's --svc colour (.svc in app.css) to app's colour.
function paintApp(el, app) {
  const i = (appColor.get(app) || 0) % SVC_COLORS;
  el.classList.add("svc");
  if (i >= 8) el.classList.add("svc-b");
  el.style.setProperty("--svc-h", svcHue(i) + "deg");
}

// appOfParent is the app of n's nearest ancestor that has one, else "".
function appOfParent(n) {
  for (let p = byId.get(n.parent); p; p = byId.get(p.parent)) if (p.app) return p.app;
  return "";
}

// appHop reports whether span n is where the trace enters another app: its
// nearest ancestor with an app belongs to a different one (typically a
// client span calling this server span).
function appHop(n) {
  if (n.kind !== "span" || !n.app) return false;
  const p = appOfParent(n);
  return p !== "" && p !== n.app;
}

// traceRow is one grid row of node n. guides are the connector cells, one per
// depth level below the root: "v" (a line), "" (blank), and last "tee" or
// "end" for the node's own elbow.
function traceRow(n, guides, { D, t0, multi, run, inRun }) {
  const row = d.el("div", "trace-row");
  row.dataset.id = n.id;
  if (n.kind === "missing") row.classList.add("missing");
  if (n.id === tv.selected) row.classList.add("selected");
  if (inRun) row.classList.add("serial");
  if (n.critical) row.classList.add("crit");

  const name = d.el("div", "tr-name");
  for (const g of guides) name.append(d.el("span", g ? "tg " + g : "tg"));
  if (shownKids(n).length) {
    const open = !tv.collapsed.has(n.id);
    const tw = d.el("button", "twisty", open ? "▾" : "▸");
    tw.type = "button";
    tw.title = open ? "collapse" : "expand";
    tw.setAttribute("aria-expanded", open ? "true" : "false");
    tw.addEventListener("click", (e) => {
      e.stopPropagation();
      if (tv.collapsed.has(n.id)) tv.collapsed.delete(n.id);
      else tv.collapsed.add(n.id);
      renderTrace();
    });
    name.append(tw);
    row.addEventListener("dblclick", (e) => {
      e.preventDefault();
      tw.click();
    });
  } else {
    name.append(d.el("span", "tw-pad"));
  }
  const isLog = n.kind === "log";
  const isEvent = n.kind === "event";
  const msg = String(n.message || "");
  let text = n.kind === "missing" ? "(Missing span " + n.name + ")" : n.name || n.id;
  if (isLog) text = msg.split("\n")[0];
  // An exception event shows "type: message"; other events their name.
  else if (isEvent) text = (n.error && msg ? msg.split("\n")[0] : n.name) || "(event)";
  if (isLog) {
    row.classList.add("log");
    name.append(d.el("span", "sev sev-" + d.severityClass(n.severity_text, n.severity_number), levelName(n)));
  }
  if (isEvent) {
    row.classList.add("event");
    if (n.error) row.classList.add("event-error");
    name.append(d.el("span", "ev-mark", "◆"));
  }
  const label = d.el("span", "tr-label", text);
  label.title = isLog ? msg : isEvent ? (n.name || "") + (msg ? "\n" + msg : "") : text;
  name.append(label);
  if (n.skewMs) {
    const chip = d.el("span", "skew-chip", "clock " + (n.skewMs > 0 ? "+" : "−") + fmtMs(Math.abs(n.skewMs)));
    chip.title = "this app's clock disagrees with its caller's: this span and everything under it moved " +
      fmtMs(Math.abs(n.skewMs)) + (n.skewMs > 0 ? " later" : " earlier") + " to sit inside the calling span. The detail shows the times as recorded.";
    name.append(chip);
  }
  if (run) {
    const chip = d.el("span", "serial-chip", run.count + " serial queries, " + fmtMs(run.wallMs));
    chip.title = "these " + run.count + " queries ran one after another, not at the same time";
    name.append(chip);
  }
  row.append(name);

  if (multi) {
    const cell = d.el("div", "tr-svc", n.app || "");
    if (n.app) {
      paintApp(row, n.app);
      if (appHop(n)) {
        row.classList.add("svc-hop");
        cell.title = "called from " + appOfParent(n);
      }
    }
    row.append(cell);
  }

  const cell = d.el("div", "tr-bar");
  if (isLog || isEvent) {
    const mark = d.el("span", isEvent ? "tmark emark" + (n.error ? " err" : "") : "tmark");
    mark.style.left = (Math.max((n.startMs || 0) - t0, 0) / D) * 100 + "%";
    mark.title = (isEvent ? n.name || "event" : levelName(n)) + " · " + fmtMs(n.startMs || 0);
    cell.append(mark);
    row.append(cell);
    row.addEventListener("click", () => selectNode(n.id, { scroll: false }));
    return row;
  }
  const ticks = (n.logTicks || []).map((ms) => [ms, "ttick"]);
  for (const t of n.eventTicks || []) ticks.push([t.ms, "ttick etick" + (t.error ? " err" : "")]);
  for (const [ms, cls] of ticks) {
    const tick = d.el("span", cls);
    tick.style.left = (Math.max(ms - t0, 0) / D) * 100 + "%";
    cell.append(tick);
  }
  const start = Math.max((n.startMs || 0) - t0, 0);
  const dur = Math.max(n.durationMs || 0, 0);
  const left = (start / D) * 100;
  const bar = d.el("span", "tbar " + (n.kind === "missing" ? "bar-missing" : "bar-" + typeGroup(n.type)));
  if (n.error) bar.classList.add("bar-error");
  bar.style.left = left + "%";
  bar.style.width = "max(2px, " + (dur / D) * 100 + "%)";
  bar.title = text + " · " + fmtMs(dur);
  const lab = d.el("span", "bar-label", fmtMs(dur));
  // After the bar; before it when the bar ends in the right fifth, or inside
  // its right end when it also starts in the left fifth (no room either side).
  if (start + dur <= 0.8 * D) lab.style.left = "calc(" + ((start + dur) / D) * 100 + "% + 4px)";
  else if (start >= 0.2 * D) lab.style.right = "calc(" + (100 - left) + "% + 4px)";
  else {
    lab.classList.add("inside");
    lab.style.right = "calc(" + (100 - ((start + dur) / D) * 100) + "% + 4px)";
  }
  cell.append(bar, lab);
  row.append(cell);

  row.addEventListener("click", () => selectNode(n.id, { scroll: false }));
  return row;
}

// selectNode highlights node id's row, shows its record below the grid and
// puts it in the URL. scroll expands its ancestors and scrolls it into view.
function selectNode(id, { scroll = false, push = false } = {}) {
  const n = byId.get(id);
  if (!n) return;
  tv.selected = id;
  let redraw = false;
  if (scroll) {
    const hidden = [];
    for (let p = byId.get(n.parent); p; p = byId.get(p.parent)) if (tv.collapsed.has(p.id)) hidden.push(p.id);
    if (hidden.length) expandAncestors(n);
    const sec = secOf.get(id);
    redraw = hidden.length > 0 || (!!sec && tv.collapsedSections.delete(secKey(sec)));
  }
  if (redraw) renderTrace();
  else if (currentTrace() !== selfOf) {
    // A node of another trace: the self-time table and Aggregate follow it.
    const cur = currentTrace();
    $("trace-agg").hidden = !aggOffered(cur);
    renderSelfTable();
  }
  let rowEl = null;
  for (const r of $("trace-rows").children) {
    const on = r.dataset.id === id;
    r.classList.toggle("selected", on);
    if (on) rowEl = r;
  }
  writeURL(push);
  const fb = $("trace-focus");
  if (!tv.focus) fb.disabled = !focusable(id);

  // A fresh box per selection: a slow fill for an earlier row writes into a
  // detached box instead of over this one.
  const detailBox = d.el("div");
  $("trace-detail").replaceChildren(...(n.kind === "span" && n.seq ? [spanLinks(n)] : []), detailBox);
  $("trace-lower").scrollTop = 0; // the new detail, not the self-time table below it
  if (n.kind === "missing") {
    detailBox.append(
      d.el("p", "ph-title", "This span is not in the data"),
      d.el("p", "ph-line", "ID: " + n.name),
      d.el("p", "ph-line", "Children: " + (n.children || 0)),
    );
  } else if (n.kind === "event") {
    eventDetail(detailBox, n);
  } else if (n.seq) {
    detailBox.append(d.el("span", "muted", "loading…"));
    d.fillRecordDetail(detailBox, n.seq, { recordOpen: false });
  }
  if (scroll && rowEl) rowEl.scrollIntoView({ block: "center" });
}

// spanLinks is the line above a span's detail: Focus on it (when it has
// children) and a link to the table listing this trace's spans of its app.
function spanLinks(n) {
  const p = d.el("p", "span-links");
  if (focusable(n.id) && tv.focus !== n.id) {
    const b = d.el("button", "link-btn", "Focus on this span");
    b.type = "button";
    b.title = "show only this span and its subtree, the axis spanning it";
    b.addEventListener("click", () => focusOn(n.id));
    p.append(b);
  }
  const app = n.app || "";
  const query = { ...defaultQuery("otel"), filters: [{ field: "trace_id", op: "=", values: [(traceOf.get(n.id) || currentTrace()).data.traceId] }] };
  const a = d.el("a", "", app ? "This trace's " + app + " spans in the table" : "This trace's spans in the table");
  a.href = formatPageURL({ tests: d.inTests(), app: app || "*", query, fav: "" });
  a.title = "list every span of this trace" + (app ? " that " + app + " recorded" : "") + ", with the sidebar set to " + (app || "all apps");
  p.append(a);
  return p;
}

// eventDetail fills box with a span event: its name, time, parent span (a
// link that selects it) and attributes.
function eventDetail(box, n) {
  box.append(d.el("p", "ph-title", "Event: " + (n.name || "(no name)")));
  const at = new Date(n.time);
  const when = n.time && !isNaN(at.getTime()) ? d.localTime(at) + " · " : "";
  const time = d.el("p", "ph-line", "Time: " + when + "+" + fmtMs(n.startMs || 0));
  if (n.time) time.title = n.time;
  box.append(time);
  const span = byId.get(n.parent);
  const line = d.el("p", "ph-line", "Span: ");
  const link = d.el("button", "ev-span", n.parent + (span && span.name ? " (" + span.name + ")" : ""));
  link.type = "button";
  link.title = "select this span";
  link.addEventListener("click", () => selectNode(n.parent, { scroll: true }));
  line.append(link);
  box.append(line);
  const keys = Object.keys(n.attributes || {}).sort();
  if (!keys.length) return;
  box.append(d.el("p", "ph-line ev-attrs-head", "Attributes:"));
  for (const k of keys) {
    const v = n.attributes[k];
    if (typeof v === "string" && v.includes("\n")) {
      // A stack trace (exception.stacktrace) or other multi-line text: a
      // block of its own that keeps the lines, with a copy button.
      const head = d.el("p", "ph-line ev-attr", k + ":");
      head.append(copyButton(() => v, { title: "copy text", cls: "sum-copy" }));
      const pre = d.el("pre", "ev-pre", v);
      box.append(head, pre);
      continue;
    }
    box.append(d.el("p", "ph-line ev-attr", k + ": " + (typeof v === "string" ? v : JSON.stringify(v))));
  }
}
