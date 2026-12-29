// loghorn views: the pure logic of the Trace and Aggregate views (no DOM, no
// globals). IDs are parsed here and normalized by the server, which stays the
// authority (case, the Cloud Trace "projects/x/traces/<id>" form).

export const MAX_IDS = 20;

// parseIds splits text (or a list of texts) on commas, whitespace and
// newlines, drops empty pieces and dedupes case-insensitively, keeping the
// first spelling and the order.
export function parseIds(text) {
  const parts = Array.isArray(text) ? text : [text];
  const seen = new Set();
  const out = [];
  for (const p of parts) {
    if (typeof p !== "string") continue;
    for (const s of p.split(/[\s,]+/)) {
      if (!s) continue;
      const k = s.toLowerCase();
      if (seen.has(k)) continue;
      seen.add(k);
      out.push(s);
    }
  }
  return out;
}

const opFor = (ids, op) => (ids.length > 1 || op === "in" ? "in" : "=");

// normTrace reads q.trace; bad input is an empty "=" row.
export function normTrace(raw) {
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) return { ids: [], op: "=" };
  const ids = parseIds(Array.isArray(raw.ids) ? raw.ids : []);
  return { ids, op: opFor(ids, raw.op) };
}

// aggToFilters reads an older page's Aggregate rows (q.agg, { name, app,
// ids, op }) as the filter rows that replaced them, in state.filters' shape:
// name = <name> if set, then trace_id = <id> (in for more than one) if set.
// The app is dropped (the header's app scopes the view now); bad input is no
// rows.
export function aggToFilters(agg) {
  if (!agg || typeof agg !== "object" || Array.isArray(agg)) return [];
  const out = [];
  if (typeof agg.name === "string" && agg.name !== "") out.push({ field: "name", op: "=", values: [agg.name] });
  const ids = parseIds(Array.isArray(agg.ids) ? agg.ids : []);
  if (ids.length) out.push({ field: "trace_id", op: ids.length > 1 ? "in" : "=", values: ids });
  return out;
}

// legacyView maps an older page's URL (trace=, span=, focus=; agg=, aggapp=,
// aggsvc=) to the view that replaced it: Trace on its IDs, or Aggregate on
// the filter rows of its name (the app is dropped).
export function legacyView(params) {
  if (params.has("trace") || params.has("span")) {
    return {
      view: "trace",
      trace: normTrace({ ids: parseIds(params.get("trace") || ""), op: "=" }),
      span: params.get("span") || "",
      focus: params.get("focus") || "",
    };
  }
  if (params.has("agg")) return { view: "aggregate", filters: aggToFilters({ name: params.get("agg") || "" }) };
  return null;
}

// seedTrace takes the trace IDs from the first trace_id filter with = or in.
export function seedTrace(filters) {
  for (const f of Array.isArray(filters) ? filters : []) {
    if (f && f.field === "trace_id" && (f.op === "=" || f.op === "in")) {
      const ids = parseIds(Array.isArray(f.values) ? f.values : []);
      return { ids, op: opFor(ids, f.op) };
    }
  }
  return { ids: [], op: "=" };
}

// splitSections cuts one /api/trace answer into the sections that each get
// a timing diagram starting again at zero: every depth-0 span or placeholder
// starts one and holds its subtree. A depth-0 leaf (a log or event with no
// span) joins, at its end, the section of the latest root that starts at or
// before it; a leaf before every root, or one with no time, joins the first
// section. A trace with no depth-0 span or placeholder is one section of
// everything. offsetMs is the section's root start after the first root's.
export function splitSections(data) {
  const nodes = (data && data.nodes) || [];
  const traceId = (data && data.traceId) || "";
  const groups = [];
  const leaves = [];
  for (const n of nodes) {
    if (n.depth === 0 && (n.kind === "span" || n.kind === "missing")) {
      groups.push({ rootId: n.id, list: [n] });
    } else if (n.depth === 0) {
      leaves.push(n);
    } else if (groups.length) {
      groups[groups.length - 1].list.push(n);
    } else {
      leaves.push(n);
    }
  }
  if (!groups.length) {
    if (!nodes.length) return [];
    groups.push({ rootId: nodes[0].id, list: [] });
  }
  const start = (n) => (Number.isFinite(n && n.startMs) ? n.startMs : NaN);
  const roots = groups.map((g) => (g.list.length ? start(g.list[0]) : NaN)); // NaN: no root
  for (const leaf of leaves) {
    const at = start(leaf);
    let best = -1;
    roots.forEach((r, i) => {
      if (r <= at && (best < 0 || r > roots[best])) best = i;
    });
    groups[Math.max(best, 0)].list.push(leaf);
  }
  const sections = groups.map((g, index) => {
    let t0 = Infinity;
    let t1 = -Infinity;
    for (const n of g.list) {
      const s = n.startMs || 0;
      t0 = Math.min(t0, s);
      t1 = Math.max(t1, s + (n.durationMs || 0));
    }
    if (!g.list.length) { t0 = 0; t1 = 0; }
    return { traceId, rootId: g.rootId, nodeIds: g.list.map((n) => n.id), t0, t1, offsetMs: 0, index };
  });
  const first = Math.min(...roots.filter(Number.isFinite));
  sections.forEach((s, i) => {
    s.offsetMs = Number.isFinite(roots[i]) && Number.isFinite(first) ? roots[i] - first : 0;
  });
  return sections;
}

// sectionScales gives each section's axis length: the longest of all in
// "same" mode, its own in "fill". A length of 0 or less becomes 0.001, so
// widths stay finite.
export function sectionScales(sections, mode) {
  const len = sections.map((s) => s.t1 - s.t0);
  const max = Math.max(0, ...len);
  return len.map((l) => {
    const v = mode === "fill" ? l : max;
    return v > 0 ? v : 0.001;
  });
}

// chartFromQ reads q.sql.chart, how a SQL view draws its result; null for the
// table alone. Whether it fits the result is serve's to say.
export function chartFromQ(raw) {
  if (!raw || typeof raw !== "object") return null;
  const names = (keys) => Object.fromEntries(keys.filter((k) => typeof raw[k] === "string" && raw[k]).map((k) => [k, raw[k]]));
  if (raw.type === "timeline") return { type: raw.type, ...names(["label", "start", "end", "from", "to"]) };
  if (raw.type !== "line" && raw.type !== "bar") return null;
  const y = Array.isArray(raw.y) ? raw.y.filter((v, i, all) => typeof v === "string" && v && all.indexOf(v) === i) : [];
  return { type: raw.type, ...names(["x"]), y, ...names(["series", ...(raw.type === "line" ? ["from", "to"] : [])]) };
}

// sqlFromQ reads q.sql, the SQL view's query, { text, title, base } and its
// chart if it has one; null without a text.
export function sqlFromQ(raw) {
  if (!raw || typeof raw !== "object" || typeof raw.text !== "string" || !raw.text.trim()) return null;
  const str = (v) => (typeof v === "string" ? v : "");
  const chart = chartFromQ(raw.chart);
  return { text: raw.text, title: str(raw.title), base: str(raw.base), ...(chart ? { chart } : {}) };
}

// mayRunSQL reports whether the page may run sql without the user's Apply:
// only when this history entry ran exactly that text before (ranSQLState).
// Anyone can write a link, but only this page writes its history's state. So
// Back and a reload run it again, while a link, or a remembered state, waits.
export function mayRunSQL(historyState, sql) {
  return !!(historyState && typeof historyState === "object" && sql && sql.text) && historyState.ranSQL === sql.text;
}

// ranSQLState is historyState marked as having run sql.
export function ranSQLState(historyState, sql) {
  return { ...(historyState && typeof historyState === "object" ? historyState : {}), ranSQL: sql.text };
}
