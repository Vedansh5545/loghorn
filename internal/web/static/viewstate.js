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

// normAgg reads q.agg; an empty app reads as All ("*").
export function normAgg(raw) {
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) return { name: "", app: "*", ids: [], op: "=" };
  const ids = parseIds(Array.isArray(raw.ids) ? raw.ids : []);
  return {
    name: typeof raw.name === "string" ? raw.name : "",
    app: typeof raw.app === "string" && raw.app !== "" ? raw.app : "*",
    ids,
    op: opFor(ids, raw.op),
  };
}

// legacyView maps an older page's URL (trace=, span=, focus=; agg=, aggapp=,
// aggsvc=) to the view that replaced it, for one release.
export function legacyView(params) {
  if (params.has("trace") || params.has("span")) {
    return {
      view: "trace",
      trace: normTrace({ ids: parseIds(params.get("trace") || ""), op: "=" }),
      span: params.get("span") || "",
      focus: params.get("focus") || "",
    };
  }
  if (params.has("agg")) {
    const app = params.get("aggapp") || params.get("aggsvc") || "*";
    return { view: "aggregate", agg: normAgg({ name: params.get("agg") || "", app, ids: [], op: "=" }) };
  }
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
// starts one and holds its subtree. Depth-0 leaves (logs, events) join the
// first section, at its end. A trace with no depth-0 span or placeholder is
// one section of everything.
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
  groups[0].list.push(...leaves);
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
  for (const s of sections) s.offsetMs = s.t0 - sections[0].t0;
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
