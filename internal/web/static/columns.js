// columns.js is the page's column model as pure functions: which columns are
// pinned, which the interval adds, and whether the table still matches the
// favorite it was opened from. No DOM and no globals, so node can test it.

export const DEFAULT_FAV = { otel: "all_spans", log: "all_logs" };

// MODIFIED_KEYS are the query keys whose change marks a favorite modified.
// Range, focus and app are not among them.
export const MODIFIED_KEYS = [
  "filters", "search", "sort", "view", "groupBy", "aggregates", "bucket",
  "plot", "order", "chart", "top", "limit", "columns", "hide", "fill",
];

// fillOn reports whether the interval adds columns: an explicit fill wins,
// else it is on exactly when nothing is pinned. So an edit that pins must
// write fill explicitly (fillOn of the state before the edit): left unset,
// the first pin turns the adaptive columns off.
export function fillOn(q) {
  if (q && typeof q.fill === "boolean") return q.fill;
  return !(q && Array.isArray(q.columns) && q.columns.length);
}

// stableAdaptive orders the adaptive columns so those already shown keep
// their place and new ones come last.
export function stableAdaptive(prevAdaptive, nextAdaptive) {
  const next = new Set(nextAdaptive);
  const kept = prevAdaptive.filter((p) => next.has(p));
  const keptSet = new Set(kept);
  return kept.concat(nextAdaptive.filter((p) => !keptSet.has(p)));
}

// pinAt moves or adds path as a pin at display index toIndex among the
// shown non-path columns. Pins that are absent from the results keep their
// relative place.
export function pinAt(pinned, shownPinned, path, toIndex) {
  const rest = pinned.filter((p) => p !== path);
  const shownRest = shownPinned.filter((p) => p !== path);
  let at;
  if (toIndex < shownRest.length) {
    at = rest.indexOf(shownRest[toIndex]);
  } else if (shownRest.length) {
    at = rest.indexOf(shownRest[shownRest.length - 1]) + 1;
  } else {
    at = rest.length;
  }
  rest.splice(at, 0, path);
  return rest;
}

// removeColumn unpins path and hides it, so the interval does not bring it
// back.
export function removeColumn({ columns, hide }, path) {
  const h = (hide || []).filter((p) => p !== path);
  return { columns: (columns || []).filter((p) => p !== path), hide: [path].concat(h) };
}

// unhide drops path from hide, for pinning a hidden path.
export function unhide(hide, path) {
  return (hide || []).filter((p) => p !== path);
}

// fieldBox is a field's entry in the Columns tab: whether its box is checked,
// its mark ("pin", "auto" for a column the interval added, "" for none) and
// what its tooltip says of it. cols is the columns on show ({path, adaptive});
// in Live they alone count, for pins and hide are the other views'.
export function fieldBox({ path, cols, pins, hide, live }) {
  const c = cols.find((x) => x.path === path);
  if (c && live) return { checked: true, mark: "pin", tip: "a column of the Live view" };
  if (c && c.adaptive) return { checked: true, mark: "auto", tip: "adaptive: added automatically" };
  if (c) return { checked: true, mark: "pin", tip: "pinned" };
  if (!live && pins.includes(path)) return { checked: true, mark: "pin", tip: "pinned, but in none of these results" };
  return { checked: false, mark: "", tip: !live && hide.includes(path) ? "hidden" : "" };
}

// listMove is where key goes from index i in a list of n; -1 when it is no key
// that moves, or the list is empty.
export function listMove(key, i, n) {
  if (!n) return -1;
  switch (key) {
    case "ArrowDown": return Math.min(i + 1, n - 1);
    case "ArrowUp": return Math.max(i - 1, 0);
    case "Home": return 0;
    case "End": return n - 1;
  }
  return -1;
}

// withToggles is a result's columns as they will be once the toggled paths,
// shown or hidden since that result, are answered. pins and hide say which way
// each went, so one taken back by a later edit doesn't count. New pins go after
// the pinned columns, before the adaptive ones.
export function withToggles(cols, toggled, pins, hide) {
  const kept = cols.filter((c) => !toggled.has(c.path) || (pins.includes(c.path) ? !c.adaptive : !hide.includes(c.path)));
  const added = pins.filter((p) => toggled.has(p) && !kept.some((c) => c.path === p)).map((path) => ({ path }));
  const at = kept.findIndex((c) => c.adaptive);
  kept.splice(at < 0 ? kept.length : at, 0, ...added);
  return kept;
}

// canHide reports whether a column stays when path goes. A column on show that
// is hidden in the state (the query of its hide failed) goes with the next
// answer, so it doesn't count.
export function canHide(path, shown, pins, hide) {
  return shown.some((p) => p !== path && (pins.includes(p) || !hide.includes(p)));
}

// noFormatWhy says why a column's visualizer, unit and label can't be set, or is
// "" when they can. field is its schema field, loaded whether the schema is
// there. A save sends the whole field, so one the schema lacks (a default
// column or a pin that no record holds) would be sent blank and erase what is
// saved for that name for every app.
export function noFormatWhy(field, loaded, app) {
  if (field) return "";
  if (!loaded) return "the field settings are not loaded";
  return "no record" + (askedApp(app) === ALL_APPS ? "" : " of this service") + " holds this field, so it has no format to set";
}

// ---- the Live view's own columns ----
// Live has a list of columns apart from the other views' (state.liveColumns),
// in full: no adaptive ones. Page URLs and favorites, whose shape has one list,
// hold it as columns with fill false; the remembered state holds both.

// pinEdit is what a column edit changes in state: Live's own list in Live, else
// the pins, with hide when given, and fill as it was (see fillOn).
export function pinEdit(state, columns, hide) {
  if (state.view === "live") return { liveColumns: columns };
  return { columns, ...(hide ? { hide } : {}), fill: fillOn(state) };
}

// pageQuery is state as a page URL or a favorite holds it.
export function pageQuery(state) {
  const { liveColumns, ...q } = state;
  return q.view === "live" ? { ...q, columns: (liveColumns || []).slice(), hide: [], fill: false } : q;
}

// splitColumns reads both lists from q, to be shown in view. The list q doesn't
// have comes from kept, the state's own before (null: none, as in a new
// browser). A fill of undefined is unset.
export function splitColumns(q, view, kept) {
  const list = (v) => (Array.isArray(v) ? v : []);
  const own = (from) => ({
    columns: list(from.columns), hide: list(from.hide), fill: typeof from.fill === "boolean" ? from.fill : undefined,
  });
  const live = (v) => (list(v).length ? v : null);
  if (q.liveColumns !== undefined) return { ...own(q), liveColumns: live(q.liveColumns) };
  if (view === "live") return { ...own(kept || {}), liveColumns: live(q.columns) };
  return { ...own(q), liveColumns: live(kept && kept.liveColumns) };
}

// liveStart is Live's first list: the columns on show, else the pins, else the
// default ones.
export function liveStart(shown, pins, defaults) {
  return [shown, pins, defaults].find((l) => l.length).slice();
}

// headings maps each path to its column heading. A path is shown whole when it
// has at most AS_IS characters or two parts; a longer one keeps its first part
// and its last, with "…" for what is between, so cicd.pipeline.run.id shows as
// cicd…run.id: the first part says whose field it is. A last part of up to
// VAGUE characters (id, name, text) says too little and keeps the one before.
// The prefixes otel.resource. and otel.attributes. are left out. Paths whose
// headings would be equal each show more, up to the whole path.
const AS_IS = 10;
const VAGUE = 4;

function headingForms(path) {
  const bare = path.replace(/^otel\.(resource|attributes)\.(?=.)/, "");
  const parts = bare.split(".");
  const forms = [];
  if (bare.length > AS_IS) {
    for (let n = parts[parts.length - 1].length <= VAGUE ? 2 : 1; n <= parts.length - 2; n++) {
      forms.push(parts[0] + "…" + parts.slice(-n).join("."));
    }
  }
  forms.push(bare);
  if (bare !== path) forms.push(path);
  return forms;
}

export function headings(paths) {
  const items = Array.from(new Set(paths), (path) => ({ path, forms: headingForms(path) }));
  for (let clash = true; clash;) {
    clash = false;
    const by = new Map();
    for (const it of items) by.set(it.forms[0], (by.get(it.forms[0]) || []).concat(it));
    for (const same of by.values()) {
      if (same.length < 2) continue;
      for (const it of same) {
        if (it.forms.length < 2) continue;
        it.forms.shift();
        clash = true;
      }
    }
  }
  return Object.fromEntries(items.map((it) => [it.path, it.forms[0]]));
}

// ALL_APPS is the app of a query over every app; ALL_APPS_LABEL is its name
// in the header and in a sentence.
export const ALL_APPS = "*";
export const ALL_APPS_LABEL = "All services";

// askedApp is the app a request names: every app while none is chosen, as the
// header then shows. The server reads "" as the app "default", so an unchosen
// app must never be sent as it is.
export const askedApp = (app) => app || ALL_APPS;

// firstChoice is the app a page that names none opens: of apps ({key, count}),
// the one with the most records. With none, every app unless the store is
// empty (the records are in the other source, mode or range), else "": the
// choice waits for the first records.
export function firstChoice(apps, empty) {
  const top = apps.reduce((a, b) => (!a || b.count > a.count ? b : a), null);
  if (top) return top.key;
  return empty ? "" : ALL_APPS;
}

// storeEmpty reports whether session (/api/session's answer) says that the
// store holds no record. One with an error counts 0 without having counted.
export const storeEmpty = (session) => !!session && !session.error && session.count === 0;

// appLabel names the header's selected app in a sentence, so that an empty
// result shows a query in the wrong app.
export function appLabel(app) {
  return askedApp(app) === ALL_APPS ? ALL_APPS_LABEL : app;
}

// liveFrom maps a retired From to what it now reads as: this-run (gone with
// the run macros) is all, so a favorite saved with it still opens.
export function liveFrom(from) {
  return from === "this-run" ? "all" : from;
}

// normalizeFav is what opening a favorite applies to its query: a stored
// favorite comes from Go, whose zero values (an empty sort field, the
// default range) arrive as real values. onShow carries the view and range
// on show.
export function normalizeFav(favQuery, onShow) {
  const q = JSON.parse(JSON.stringify(favQuery || {}));
  if (!q.view) q.view = onShow.view;
  if (!q.sort || !q.sort.field) delete q.sort;
  const r = q.range || {};
  if (liveFrom(r.from || "all") === "all" && (r.to || "now") === "now") {
    q.range = JSON.parse(JSON.stringify(onShow.range));
  }
  q.fill = fillOn(q);
  q.hide = Array.isArray(q.hide) ? q.hide : [];
  return q;
}

// stable stringifies with sorted keys so equal objects compare equal.
export function stable(v) {
  if (Array.isArray(v)) return "[" + v.map(stable).join(",") + "]";
  if (v && typeof v === "object") {
    return "{" + Object.keys(v).sort().map((k) => JSON.stringify(k) + ":" + stable(v[k])).join(",") + "}";
  }
  return JSON.stringify(v);
}

// nameRow is the filter row a page URL's path can hold (pageurl.js): the only
// name = X row with one value and no alternatives, unless a segment X would
// read as something else; null for none.
export function nameRow(filters) {
  const rows = filters.filter((f) => f.field === "name" && f.op === "=" && f.values && f.values.length === 1 && !(f.or && f.or.length));
  if (rows.length !== 1) return null;
  const name = rows[0].values[0];
  return name === "" || name === "logs" || name === "." || name === ".." ? null : rows[0];
}

// canonOp is an operator under its current name (Go's query.CanonOp): "in" is
// "=" and "not-in" is "!=", which take several values.
export function canonOp(op) {
  return op === "in" ? "=" : op === "not-in" ? "!=" : op;
}

// normFilters is a copy of a query's filters with every filter and alternative
// under its operator's current name; [] for anything not an array. Old links,
// saved favorites and remembered queries still hold the old names. What it
// can't read stays as it is.
export function normFilters(filters) {
  if (!Array.isArray(filters)) return [];
  return filters.map((f) => {
    if (!f || typeof f !== "object") return f;
    const out = { ...f, op: canonOp(f.op) };
    if (Array.isArray(f.or)) out.or = normFilters(f.or);
    return out;
  });
}

// canonFilter, canonFilters and canonMetric give one form to what Go leaves
// out or writes as null and a page URL writes out. The row a URL's path takes
// comes first, where reading the URL puts it.
function canonFilter(f) {
  const out = { field: f.field, op: f.op, values: f.values || [] };
  if (f.or && f.or.length) out.or = f.or.map(canonFilter);
  return out;
}

function canonFilters(filters) {
  const row = nameRow(filters);
  return (row ? [row, ...filters.filter((f) => f !== row)] : filters).map(canonFilter);
}

function canonMetric(m) {
  const out = { op: m.op };
  if (m.field) out.field = m.field;
  if (m.asc) out.asc = true;
  return out;
}

// canon reduces a query to the modified keys with applyQuery's defaults.
function canon(q, d) {
  const arr = (v) => (Array.isArray(v) ? v : []);
  const op = (v) => (v && typeof v === "object" && v.op ? canonMetric(v) : { op: "count" });
  const sort = q.sort && typeof q.sort === "object" && q.sort.field ? { field: q.sort.field, desc: !!q.sort.desc } : { field: "" };
  return {
    filters: canonFilters(normFilters(q.filters)),
    search: typeof q.search === "string" ? q.search : "",
    sort,
    view: q.view || d.view,
    groupBy: arr(q.groupBy),
    aggregates: arr(q.aggregates).map(canonMetric),
    bucket: typeof q.bucket === "string" && q.bucket ? q.bucket : "auto",
    plot: op(q.plot),
    order: op(q.order),
    chart: q.chart || "line",
    top: Number.isInteger(q.top) && q.top > 0 ? q.top : d.DEFAULT_TOP,
    limit: Number.isInteger(q.limit) && q.limit > 0 ? q.limit : 0,
    columns: arr(q.columns),
    hide: arr(q.hide),
    fill: fillOn(q),
  };
}

// isModified reports whether state differs from the favorite's query once
// both are normalized the same way. defaults is
// { DEFAULT_FROM, DEFAULT_TOP, view, range }.
export function isModified(state, favQuery, defaults) {
  const fav = normalizeFav(favQuery, { view: defaults.view, range: defaults.range });
  const a = canon(state, defaults);
  const b = canon(fav, defaults);
  return MODIFIED_KEYS.some((k) => stable(a[k]) !== stable(b[k]));
}

// timeSet is a result's resolved bound: "" for none or a 0001- (unresolved)
// time.
export const timeSet = (v) => (typeof v === "string" && v && !v.startsWith("0001-") ? v : "");

// exactRange turns a (relative) range into the times the result resolved:
// From is "" for all, else the result's resolved from; To is the result's
// resolved to, else nowISO.
export function exactRange(range, result, nowISO) {
  const r = result || {};
  return {
    from: range && range.from === "all" ? "" : timeSet(r.from),
    to: timeSet(r.to) || nowISO,
  };
}

// shareText is v as a percentage of total, a grouped table column's sum over
// every group; "" when the column has no total or the group no value.
export function shareText(v, total) {
  if (!total || v === null || v === undefined) return "";
  const share = Number(v) / total;
  const pct = (n) => n.toLocaleString(undefined, { minimumFractionDigits: 1, maximumFractionDigits: 1 }) + "%";
  if (share > 0 && share < 0.0005) return "<" + pct(0.1);
  if (share < 1 && share >= 0.9995) return ">" + pct(99.9);
  return pct(share * 100);
}

// ORIGINAL is a log's line as it was emitted (schema.OriginalPath), which the
// page calls raw. It can be a column or a filter, nothing else.
export const ORIGINAL = "log.record.original";

// isOriginal reports whether path of source ("" is log) is that field. A
// span's attribute of the name is an ordinary field.
export const isOriginal = (source, path) => path === ORIGINAL && source !== "otel";

// pickedPath is the path a typed field name means, among the schema's fields:
// a field of exactly that path, else ORIGINAL for its label raw, else the
// text. Spans' fields don't hold ORIGINAL.
export function pickedPath(text, fields) {
  const has = (p) => fields.some((f) => f.path === p);
  return !has(text) && text === "raw" && has(ORIGINAL) ? ORIGINAL : text;
}
