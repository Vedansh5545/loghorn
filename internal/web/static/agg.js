// loghorn Aggregate view (state.view "aggregate"): the traces of one
// operation in the page's range, or the hand-picked traces of its trace_id
// row, merged into one tree of per-span statistics. Every name reaches the
// DOM through textContent or attributes, never innerHTML. app.js passes its
// helpers to initAggregate, so this module does not import app.js.

import { GROUPS, leafSteps, plural, treeGuides, typeGroup } from "./trace.js";
import { copyTableBar } from "./copy.js";

const $ = (id) => document.getElementById(id);

let d = null; // deps from initAggregate

// av is the view's state. data is the last /api/aggregate answer, kept while
// another view shows so Back from a trace shows it again without a fetch;
// key is the request it answers. values and range are the last
// showAggregate's, for Reload.
const av = {
  data: null,
  key: "",
  values: null, // { name, app, ids, op } as normAgg gives them
  range: { from: "", to: "" },
  collapsed: new Set(), // node ids
  seq: 0, // the newest showAggregate; older answers are dropped
};

let kidsOf = new Map(); // node id -> child nodes, in order

const enc = encodeURIComponent;
const fmtMs = (ms) => d.formatDuration(ms / 1000, "ms");
const pct = (x) => (Number(x) || 0).toFixed(1) + "%";

const EMPTY_TEXT = "Enter a root span name or trace_id in Filters, or use ∑ on a root span in Samples.";

export function initAggregate(deps) {
  d = deps;
  $("agg-reload").addEventListener("click", () => {
    if (av.values) showAggregate(av.values, av.range, { reload: true });
  });
  $("agg-hide-leaves").addEventListener("click", () => {
    if (!av.data) return;
    for (const id of leafSteps(visibleNodes(), kids, av.collapsed).hide) av.collapsed.add(id);
    renderAgg();
  });
  $("agg-expand-leaves").addEventListener("click", () => {
    if (!av.data) return;
    for (const id of leafSteps(visibleNodes(), kids, av.collapsed).expand) av.collapsed.delete(id);
    renderAgg();
  });
  $("agg-copy").replaceWith(copyTableBar(aggTable, "agg-copy"));
  $("agg-expand").addEventListener("click", () => {
    av.collapsed = new Set();
    renderAgg();
  });
}

// aggPath is the /api/aggregate request of values over range: with trace
// IDs, those traces (and the name, if any) whatever the range, app, mode and
// focus; else the operation name in the app over range, under focus.
function aggPath(values, range, focus) {
  if (values.ids.length) {
    let path = "/api/aggregate?" + values.ids.map((id) => "trace=" + enc(id)).join("&");
    if (values.name) path += "&name=" + enc(values.name);
    return path;
  }
  let path = "/api/aggregate?name=" + enc(values.name) + "&app=" + enc(values.app || "*") +
    "&from=" + enc(range.from) + "&to=" + enc(range.to);
  if (focus) path += "&focus=" + enc(JSON.stringify(focus));
  return path;
}

// showAggregate shows the aggregate of values ({ name, app, ids, op }, as
// normAgg gives them) over range ({ from, to }; unused with trace IDs). With
// neither a name nor an ID it shows the empty state. The last answer is
// reused when its request matches, unless reload. A newer call, or
// hideAggregate, supersedes this one.
export async function showAggregate(values, range, { reload = false } = {}) {
  const mine = ++av.seq;
  const v = { name: values.name || "", app: values.app || "*", ids: (values.ids || []).slice(), op: values.op || "=" };
  const r = { from: String((range && range.from) || ""), to: String((range && range.to) || "") };
  av.values = v;
  av.range = r;
  if (!v.name && !v.ids.length) {
    showEmpty(EMPTY_TEXT);
    return;
  }
  const focus = v.ids.length ? null : d.getFocus ? d.getFocus() : null;
  const path = aggPath(v, r, focus);
  let data = !reload && av.data && av.key === path ? av.data : null;
  if (!data) {
    setTools(false);
    try {
      data = await d.api("GET", path);
    } catch (err) {
      if (mine !== av.seq) return;
      d.showError(err.detail || err.message);
      showEmpty("");
      return;
    }
    if (mine !== av.seq) return;
  }
  d.clearError();
  if (path !== av.key) av.collapsed = new Set();
  av.data = data;
  av.key = path;
  kidsOf = new Map();
  for (const n of data.nodes || []) {
    if (!n.parent) continue;
    if (!kidsOf.has(n.parent)) kidsOf.set(n.parent, []);
    kidsOf.get(n.parent).push(n);
  }
  setTools(true);
  renderAgg();
}

// hideAggregate drops a pending answer and empties the rows (the page left
// the Aggregate view); the last answer is kept for a later Back.
export function hideAggregate() {
  ++av.seq;
  $("agg-rows").replaceChildren();
}

// showEmpty clears the view to text alone (none: blank), its tools off. The
// last answer stays cached.
function showEmpty(text) {
  for (const id of ["agg-head", "agg-legend", "agg-rows"]) $(id).replaceChildren();
  setTools(false);
  if (text) $("agg-rows").append(d.el("p", "trace-empty", text));
}

// setTools turns the toolbar's buttons on or off; renderAgg then sets the
// ones that depend on the tree.
function setTools(on) {
  for (const c of $("agg-tools").querySelectorAll("button")) c.disabled = !on;
}

const kids = (n) => kidsOf.get(n.id) || [];

// AGG_HEADERS are the columns aggTable copies.
const AGG_HEADERS = ["Name", "traces", "calls/trace", "p50", "p95", "total %", "self %", "errors"];

// aggCells are the copied cells of node n, of N traces, without its name.
function aggCells(n, N) {
  const tracePct = N > 0 ? Math.round(((n.traces || 0) / N) * 100) : 0;
  return [
    (n.traces || 0).toLocaleString() + " (" + tracePct + "%)",
    (Number(n.callsPerTrace) || 0).toFixed(1),
    fmtMs(n.p50Ms || 0),
    fmtMs(n.p95Ms || 0),
    pct(n.totalPct),
    pct(n.selfPct),
  ];
}

// aggTable is the metrics tree for copying: every node, expanded or not, its
// name indented two spaces per depth.
function aggTable() {
  const data = av.data;
  if (!data) return { headers: AGG_HEADERS, rows: [] };
  const N = data.traces || 0;
  const rows = (data.nodes || []).map((n) => ["  ".repeat(n.depth || 0) + (n.name || ""), ...aggCells(n, N), String(n.errors || 0)]);
  return { headers: AGG_HEADERS, rows };
}

// visibleNodes are the nodes, in tree order, whose ancestors are all
// expanded.
function visibleNodes() {
  const out = [];
  let skipBelow = Infinity; // depth of a collapsed node whose subtree is skipped
  for (const n of av.data.nodes || []) {
    if (n.depth > skipBelow) continue;
    skipBelow = Infinity;
    out.push(n);
    if (av.collapsed.has(n.id)) skipBelow = n.depth;
  }
  return out;
}

// renderAgg redraws the header, legend and rows.
function renderAgg() {
  const data = av.data;
  if (!data) return;
  const nodes = data.nodes || [];
  const N = data.traces || 0;

  // header
  const head = $("agg-head");
  head.replaceChildren();
  const v = av.values;
  const name = d.el("span", "trace-id", data.name || v.name);
  name.title = "operation (root span name)";
  head.append(name);
  // The scope: what the numbers are over, so they are not read as the
  // results' app or a range the sidebar no longer shows.
  const scope = (label, value, title) => {
    const s = d.el("span", "agg-scope");
    s.append(d.el("span", "muted", label + " "), d.el("span", "", value));
    s.title = title;
    return s;
  };
  if (v.ids.length) {
    head.append(scope("picked", plural(v.ids.length, "trace"), (data.traceIds || v.ids).join("\n") + "\nthe trace_id row's traces, whatever the range, app and mode"));
  } else {
    head.append(scope("app", v.app === "*" ? "all" : v.app, "the app whose root spans are merged"));
    head.append(scope("range", (av.range.from || "…") + " → " + (av.range.to || "…"),
      (data.from || "start") + " → " + (data.to || "end") + "\nfollows the sidebar's From and To"));
  }
  const count = data.capped
    ? N.toLocaleString() + " of " + plural(data.matched || 0, "trace") + " (capped, most recent)"
    : plural(N, "trace");
  head.append(d.el("span", "", count));
  if (nodes.length) head.append(d.el("span", "muted", "p50 " + fmtMs(nodes[0].p50Ms || 0) + " · p95 " + fmtMs(nodes[0].p95Ms || 0)));
  if (data.outsideSpans > 0) {
    head.append(d.el("span", "trace-note",
      plural(data.incompleteTraces || 0, "trace") + " with " + plural(data.outsideSpans, "span") + " outside the root (missing parents)"));
  }
  if (data.truncatedTraces > 0) {
    head.append(d.el("span", "trace-note", plural(data.truncatedTraces, "trace") + " cut at 10000 spans, logs and events"));
  }
  if (data.nodesTruncated) head.append(d.el("span", "trace-note", "showing the first 10000 merged spans"));
  const missing = Array.isArray(data.missing) ? data.missing : [];
  if (missing.length) {
    const note = d.el("span", "trace-note", plural(missing.length, "trace") + " had no root" + (v.name ? " named " + v.name : ""));
    note.title = missing.join("\n");
    head.append(note);
  }

  // legend: only the groups present
  const present = new Set(nodes.map((n) => typeGroup(n.type)));
  const legend = $("agg-legend");
  legend.replaceChildren();
  for (const g of GROUPS) {
    if (!present.has(g)) continue;
    const item = d.el("span", "legend-item");
    item.append(d.el("span", "legend-swatch bar-" + g), d.el("span", "", g));
    legend.append(item);
  }

  // rows
  const vis = visibleNodes();
  const guides = treeGuides(vis);
  $("agg-rows").replaceChildren(...vis.map((n, i) => aggRow(n, guides[i], N)));
  const steps = leafSteps(vis, kids, av.collapsed);
  $("agg-hide-leaves").disabled = !steps.hide.length;
  $("agg-expand-leaves").disabled = !steps.expand.length;
  $("agg-expand").disabled = ![...av.collapsed].some((id) => kidsOf.has(id));
}

// aggRow is one grid row of merged node n; guides are its connector cells
// (see treeGuides) and N the number of traces aggregated.
function aggRow(n, guides, N) {
  const row = d.el("div", "trace-row");
  row.dataset.id = n.id;

  const name = d.el("div", "tr-name");
  for (const g of guides) name.append(d.el("span", g ? "tg " + g : "tg"));
  if (kidsOf.has(n.id)) {
    const open = !av.collapsed.has(n.id);
    const tw = d.el("button", "twisty", open ? "▾" : "▸");
    tw.type = "button";
    tw.title = open ? "collapse" : "expand";
    tw.setAttribute("aria-expanded", open ? "true" : "false");
    tw.addEventListener("click", (e) => {
      e.stopPropagation();
      if (av.collapsed.has(n.id)) av.collapsed.delete(n.id);
      else av.collapsed.add(n.id);
      renderAgg();
    });
    name.append(tw);
    row.addEventListener("dblclick", (e) => {
      e.preventDefault();
      tw.click();
    });
  } else {
    name.append(d.el("span", "tw-pad"));
  }
  const label = d.el("span", "tr-label", n.name || "");
  const apps = n.apps || [];
  label.title = (n.name || "") + (apps.length ? "\n" + apps.join(", ") : "") + (n.type ? "\n" + n.type : "");
  name.append(label);
  if (n.slowest && n.slowest.traceId) {
    const a = d.el("a", "agg-slowest", "slowest " + fmtMs(n.slowest.durationMs || 0));
    a.href = "#";
    a.title = "open the slowest trace containing this span";
    a.addEventListener("click", (e) => {
      e.preventDefault();
      e.stopPropagation();
      d.openView("trace", { ids: [n.slowest.traceId], op: "=" }, { span: n.slowest.spanId || "" });
    });
    name.append(a);
  }
  if ((n.serialCalls || 0) > 0) {
    const chip = d.el("span", "serial-chip",
      (Number(n.serialPerTrace) || 0).toFixed(1) + " serial queries/trace, " + (Number(n.serialPct) || 0).toFixed(1) + "%");
    chip.title = "average queries per trace that ran one after another inside a serial run, and their share of the operation's time";
    name.append(chip);
  }
  row.append(name);

  row.append(...aggCells(n, N).map((t) => d.el("div", "agg-num", t)));

  // share bar: total % in the type colour, self % darker inside it; capped at
  // 100 % (parallel children can sum past their parent), the cells show the
  // real numbers.
  const share = d.el("div", "agg-share");
  const track = d.el("span", "agg-track");
  const bar = d.el("span", "abar bar-" + typeGroup(n.type));
  bar.style.width = Math.min(Math.max(Number(n.totalPct) || 0, 0), 100) + "%";
  const self = d.el("span", "abar-self");
  self.style.width = Math.min(Math.max(Number(n.selfPct) || 0, 0), 100) + "%";
  bar.append(self);
  track.append(bar);
  track.title = "total " + pct(n.totalPct) + " · self " + pct(n.selfPct) + " of the operation's time";
  share.append(track);
  if (n.errors > 0) {
    const badge = d.el("span", "agg-err", n.errors.toLocaleString());
    badge.title = plural(n.errors, "call") + " with status error";
    share.append(badge);
  }
  row.append(share);
  return row;
}
