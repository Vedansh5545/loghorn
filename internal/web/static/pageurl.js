// pageurl.js reads and writes the page's URLs, as pure functions:
//
//   /<app|tests>/<app>[/logs | /<span name>][?env=&branch=&from=&to=&view=&fav=&span=&focus=&q=]
//
// Its twin for the commands is Go's internal/pageurl; both run
// internal/pageurl/testdata/cases.json, and nothing else builds or takes
// apart a page URL. The span name is a way to write one filter row, name = X.
// q is JSON of the settings that aren't at their default, the default built-in
// favorite's (All spans, All logs).
//
// A page is {last, tests, app, query, env, branch, fav, span, focus, bare}:
// last: "/", the last app, mode and query (nothing else is set then); app: ""
// for none, "*" for All apps; query: app.js's state without its app, trace
// only in the Trace view and sql in the SQL view; env and fav: undefined when left out (the default
// built-in is open; "" is none); branch: undefined, null or a name, as in
// branches.js; span and focus: the Trace view's; bare: no parameters at all.

import { DEFAULT_FAV, canonOp, fillOn, nameRow, stable } from "./columns.js";
import { normTrace, sqlFromQ } from "./viewstate.js";

const COLUMNS = { otel: ["timestamp", "name", "duration_ms", "service.name"], log: ["timestamp", "severity_text", "message"] };
export const BUCKETS = ["auto", "1s", "5s", "10s", "30s", "1m", "5m", "15m", "1h", "6h", "1d"];
export const CHARTS = ["line", "stacked"];
const MAX_COUNT = 10000; // the server's MaxLimit, for limit and top
const DEFAULT_TOP = 10;

// isDots: a path segment browsers collapse.
const isDots = (s) => s === "." || s === "..";
const defaultFav = (source) => "global:" + DEFAULT_FAV[source];
const has = (o, k) => Object.prototype.hasOwnProperty.call(o, k);

// defaultQuery is the default built-in's query of source ("otel" or "log") as
// the page opens it, a fresh copy.
export function defaultQuery(source) {
  return normal({ source, columns: COLUMNS[source === "log" ? "log" : "otel"], fill: true });
}

// ---- reading ----

// parsePageURL reads a page's pathname and search. It returns {page, errors}:
// a parameter that can't be read is at its default, and errors holds a
// message naming each such part. null: the path isn't a page's.
export function parsePageURL(pathname, search) {
  const path = decodePath(pathname);
  if (!path) return null;
  if (!path.length) return { page: { last: true }, errors: [] };
  if ((path[0] !== "app" && path[0] !== "tests") || path.length > 3 || path.slice(1).some((s) => s === "" || isDots(s))) return null;
  const page = { last: false, tests: path[0] === "tests", app: path[1] || "", query: null, env: undefined, branch: undefined, fav: undefined, span: "", focus: "", bare: true };
  let name = path[2] || "";
  let source = "otel";
  if (name === "logs") {
    name = "";
    source = "log";
  }

  const params = splitParams(search);
  const errors = [];
  const bad = (part, detail) => errors.push("can't read " + part + " in the URL: " + detail);
  // param is a parameter's value; undefined when it is absent or unreadable.
  const param = (key) => {
    if (!params.has(key)) return undefined;
    const v = decodeParam(params.get(key));
    if (key === "env" && v === "") return undefined; // as if it weren't there
    page.bare = false;
    if (v === undefined) bad(key, "a bad % escape");
    return v;
  };

  if (!page.app && params.has("app")) {
    const v = decodeParam(params.get("app"));
    if (isDots(v)) {
      page.app = v;
      page.bare = false;
    }
  }
  page.env = param("env");
  const branch = param("branch");
  page.branch = branch === "" ? null : branch;
  const range = { from: "all", to: "now" };
  const from = param("from");
  if (from !== undefined) {
    range.from = readFrom(from) ?? "all";
    if (readFrom(from) === undefined) bad("from", JSON.stringify(from) + " isn't all, a time such as 1h, or RFC 3339");
  }
  const to = param("to");
  if (to !== undefined) {
    range.to = readTo(to) ?? "now";
    if (readTo(to) === undefined) bad("to", JSON.stringify(to) + " isn't now or RFC 3339");
  }
  const view = param("view");
  const fav = param("fav");
  page.span = param("span") ?? "";
  page.focus = param("focus") ?? "";
  let q = {};
  const raw = param("q");
  if (raw !== undefined) {
    const v = readObject(raw);
    if (v) q = v;
    else bad("q", "it isn't a JSON object");
  }

  // With no app in the path, its other parts are in q.
  if (path.length === 1 && has(q, "source") && q.source !== null) {
    if (q.source === "otel" || q.source === "log") source = q.source;
    else bad("q", "source isn't otel or log");
  }
  const query = Object.assign(defaultQuery(source), { range });
  if (view !== undefined) {
    if (viewOf(view, source)) query.view = view;
    else bad("view", JSON.stringify(view) + " isn't a view of " + (source === "log" ? "logs" : "spans"));
  }
  if (fav !== defaultFav(source)) page.fav = fav;
  for (const k of Object.keys(SETTINGS)) {
    if (!has(q, k) || q[k] === null) continue;
    try {
      query[k] = SETTINGS[k](q[k]);
    } catch (e) {
      bad("q", k + " " + e.message);
    }
  }
  page.query = normal(query);
  if (name) page.query.filters.unshift({ field: "name", op: "=", values: [name] });
  return { page, errors };
}

// decodePath is a pathname as decoded segments, none for "/"; null when it
// can't be decoded.
function decodePath(pathname) {
  if (pathname === "" || pathname === "/") return [];
  if (pathname[0] !== "/") return null;
  const segs = pathname.slice(1).split("/").map(decode);
  return segs.includes(undefined) ? null : segs;
}

function decode(s) {
  try {
    return decodeURIComponent(s);
  } catch {
    return undefined;
  }
}

const decodeParam = (raw) => decode(raw.replace(/\+/g, " "));

// splitParams maps each parameter to its value as written; the first of a
// repeated one wins. URLSearchParams would hide a bad escape.
function splitParams(search) {
  const out = new Map();
  for (const pair of search.replace(/^\?/, "").split("&")) {
    const i = pair.indexOf("=");
    const key = decodeParam(i < 0 ? pair : pair.slice(0, i));
    if (key !== undefined && !out.has(key)) out.set(key, i < 0 ? "" : pair.slice(i + 1));
  }
  return out;
}

function readObject(s) {
  try {
    const v = JSON.parse(s);
    return v && typeof v === "object" && !Array.isArray(v) ? v : null;
  } catch {
    return null;
  }
}

// STAMP is an RFC 3339 time; Go's pageurl checks the same expression.
const STAMP = /^(\d{4})-(0[1-9]|1[0-2])-(0[1-9]|[12]\d|3[01])T(?:[01]\d|2[0-3]):[0-5]\d:[0-5]\d(?:\.\d+)?(?:Z|[+-](?:[01]\d|2[0-3]):[0-5]\d)$/;

function isStamp(s) {
  const m = STAMP.exec(s);
  if (!m) return false;
  const [year, month, day] = m.slice(1).map(Number);
  const leap = year % 4 === 0 && (year % 100 !== 0 || year % 400 === 0);
  return day <= [31, leap ? 29 : 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31][month - 1];
}

const AGO_UNITS = { ms: 1e6, s: 1e9, m: 60e9, h: 3600e9, d: 24 * 3600e9, w: 7 * 24 * 3600e9 }; // in ns
const AGO_PART = "(\\d+\\.?\\d*|\\.\\d+)(ms|s|m|h|d|w)";
const AGO = new RegExp("^(?:" + AGO_PART + ")+$", "i");

// isAgo: a relative time such as 24m, 3.7h or 1d12h, as the server's
// query.ParseAgo reads it, its bound (int64 nanoseconds) and the space it
// allows around it included.
export function isAgo(v) {
  const s = trim(v);
  if (!AGO.test(s)) return false;
  let total = 0;
  for (const [, n, unit] of s.matchAll(new RegExp(AGO_PART, "gi"))) total += Number(n) * AGO_UNITS[unit.toLowerCase()];
  return total > 0 && total <= 2 ** 63;
}

const trim = (s) => (typeof s === "string" ? s.replace(/^[ \t\r\n]+|[ \t\r\n]+$/g, "") : "");

// readFrom and readTo are an end of the range, undefined when it is none.
function readFrom(v) {
  const s = trim(v);
  return s === "all" || isAgo(s) || isStamp(s) ? s : undefined;
}

function readTo(v) {
  const s = trim(v);
  return s === "now" || isStamp(s) ? s : undefined;
}

// viewOf reports whether source has view v: logs have no durations or root
// spans.
function viewOf(v, source) {
  if (v === "heatmap" || v === "aggregate") return source !== "log";
  return ["samples", "table", "graph", "trace", "live", "sql"].includes(v);
}

// The readers below give a value in the normal form, and throw what is wrong
// with one of another type. null or undefined is the empty value.

function fail(what) {
  throw new Error(what);
}

// text is v with each lone surrogate, which a URL can't hold, replaced.
const text = (v) => (v == null ? "" : typeof v === "string" ? v.replace(/\p{Surrogate}/gu, "\ufffd") : fail("isn't text"));
const bool = (v) => (v == null ? false : typeof v === "boolean" ? v : fail("isn't true or false"));
const object = (v) => (v == null ? {} : typeof v === "object" && !Array.isArray(v) ? v : fail("isn't an object"));

const listOf = (read) => (v) => {
  if (v == null) return [];
  if (!Array.isArray(v)) fail("isn't a list");
  return v.map((x) => {
    try {
      return read(x);
    } catch (e) {
      return fail("holds a value that " + e.message);
    }
  });
};

const oneOf = (values) => (v) => {
  const s = text(v) || values[0];
  return values.includes(s) ? s : fail("isn't one of " + values.join(", "));
};

// count reads a whole number; empty stands for 0.
const count = (empty) => (v) => {
  if (v == null) return empty;
  if (typeof v !== "number") fail("isn't a number");
  if (!Number.isInteger(v) || v < 0 || v > MAX_COUNT) fail("isn't a whole number from 0 to " + MAX_COUNT);
  return v || empty;
};

function filter(v) {
  const o = object(v);
  const out = { field: text(o.field), op: canonOp(text(o.op)), values: listOf(text)(o.values) };
  const or = listOf(filter)(o.or);
  if (or.length) out.or = or;
  return out;
}

function sort(v) {
  const o = object(v);
  const out = { field: text(o.field), desc: o.desc == null ? true : bool(o.desc) };
  return out.field ? out : { field: "", desc: true };
}

function metric(v) {
  const o = object(v);
  const out = { op: text(o.op) };
  const field = text(o.field);
  if (field) out.field = field;
  return out;
}

function plot(v) {
  const out = metric(v);
  return out.op ? out : { op: "count" };
}

function order(v) {
  const out = metric(v);
  const asc = bool(object(v).asc);
  if (!out.op) return { op: "count" };
  return asc ? { ...out, asc } : out;
}

function trace(v) {
  const o = object(v);
  return normTrace({ ids: listOf(text)(o.ids), op: text(o.op) });
}

function sql(v) {
  const o = object(v);
  return sqlFromQ({ text: text(o.text), title: text(o.title), base: text(o.base), chart: chart(o.chart) });
}

function chart(v) {
  const o = object(v);
  const c = { y: listOf(text)(o.y) };
  for (const k of ["type", "x", "series", "label", "start", "end", "from", "to"]) c[k] = text(o[k]);
  return c;
}

// SETTINGS reads each key of q.
const SETTINGS = {
  filters: listOf(filter),
  search: text,
  columns: listOf(text),
  hide: listOf(text),
  fill: bool,
  sort,
  limit: count(0),
  groupBy: listOf(text),
  aggregates: listOf(metric),
  bucket: oneOf(BUCKETS),
  plot,
  order,
  chart: oneOf(CHARTS),
  top: count(DEFAULT_TOP),
  trace,
  sql,
};

// ---- the normal form ----

// normal is a query in the one form both languages compare and write, a fresh
// copy: every key present, a value the page wouldn't take at its empty value,
// and fill as fillOn has it. trace is there in the Trace view alone, and sql in
// the SQL view, null for none.
function normal(query) {
  const source = query.source === "log" ? "log" : "otel";
  const range = query.range || {};
  const out = {
    source,
    range: { from: readFrom(range.from) ?? "all", to: readTo(range.to) ?? "now" },
    view: viewOf(query.view, source) ? query.view : "samples",
  };
  for (const [k, read] of Object.entries(SETTINGS)) {
    try {
      out[k] = read(query[k]);
    } catch {
      out[k] = read(null);
    }
  }
  out.fill = fillOn(query);
  if (out.view !== "trace") delete out.trace;
  if (out.view !== "sql") delete out.sql;
  return out;
}

// ---- writing ----

// formatPageURL is the page's URL without a host, in the one form the
// commands write too: what is at its default is left out, and q's keys are
// sorted. A key the page leaves out is unset; without a query it is the
// default view. A page with neither an app nor a parameter opens the last
// query, so one that isn't bare names its favorite.
export function formatPageURL(page) {
  if (page.last) return "/";
  const query = page.query ? normal(page.query) : defaultQuery("otel");
  const { source } = query;
  const app = page.app || "";
  const q = {};
  let path = page.tests ? "/tests" : "/app";
  if (app && !isDots(app)) {
    path += "/" + escape(app);
    if (source === "log") {
      path += "/logs";
    } else {
      const row = nameRow(query.filters);
      if (row) {
        path += "/" + escape(row.values[0]);
        query.filters = query.filters.filter((f) => f !== row);
      }
    }
  } else if (source === "log") {
    q.source = source;
  }
  const defaults = defaultQuery(source);
  for (const k of Object.keys(SETTINGS)) {
    if (!has(query, k)) continue;
    if (stable(query[k]) !== stable(k === "trace" ? trace(null) : k === "sql" ? null : defaults[k])) q[k] = query[k];
  }

  const params = [];
  const add = (key, v) => params.push(key + "=" + escapeValue(v));
  if (isDots(app)) add("app", app);
  if (page.env) add("env", page.env);
  if (page.branch !== undefined) add("branch", page.branch || "");
  if (query.range.from !== "all") add("from", query.range.from);
  if (query.range.to !== "now") add("to", query.range.to);
  if (query.view !== "samples") add("view", query.view);
  if (typeof page.fav === "string" && page.fav !== defaultFav(source)) add("fav", page.fav);
  if (page.span) add("span", page.span);
  if (page.focus) add("focus", page.focus);
  if (Object.keys(q).length) add("q", stable(q));
  if (!params.length && !app && !page.bare) add("fav", defaultFav(source));
  return path + (params.length ? "?" + params.join("&") : "");
}

// escape percent-encodes s for a path segment: all but A-Z a-z 0-9 - _ . ~ *.
// A parameter's value (escapeValue) keeps "/", ":" and "," too.
const escape = (s) => encodeURIComponent(text(s)).replace(/[!'()]/g, (c) => "%" + c.charCodeAt(0).toString(16).toUpperCase());
const escapeValue = (s) => escape(s).replace(/%2F/g, "/").replace(/%3A/g, ":").replace(/%2C/g, ",");

// withRange is a page's full URL with its range replaced ({from, to}; an empty
// end is left out) and nothing else changed. Another URL is returned as it is.
export function withRange(url, range) {
  const u = new URL(url);
  const read = parsePageURL(u.pathname, u.search);
  if (!read || read.page.last) return url;
  const query = { ...read.page.query, range: { from: range.from, to: range.to } };
  return u.origin + formatPageURL({ ...read.page, query }) + u.hash;
}
