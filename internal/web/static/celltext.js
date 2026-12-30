// celltext.js is how the page writes a cell's value as text: the Samples cells
// (visualize in app.js, which adds links, colours and a cut) and the Live
// view's, which are text alone. No DOM, so node can test it.

export const pad = (n, w = 2) => String(n).padStart(w, "0");

function sameLocalDate(a, b) {
  return a.getFullYear() === b.getFullYear() && a.getMonth() === b.getMonth() && a.getDate() === b.getDate();
}

export function localTime(d) {
  const t = pad(d.getHours()) + ":" + pad(d.getMinutes()) + ":" + pad(d.getSeconds()) + "." + pad(d.getMilliseconds(), 3);
  if (sameLocalDate(d, new Date())) return t;
  return d.getFullYear() + "-" + pad(d.getMonth() + 1) + "-" + pad(d.getDate()) + " " + t;
}

export function toDate(v) {
  if (v instanceof Date) return v;
  if (typeof v === "number") return new Date(v);
  if (typeof v === "string") return new Date(v);
  return null;
}

const DURATION_SCALE = { s: 1, ms: 1e3, us: 1e6, ns: 1e9 };

// formatDuration takes seconds. With a display unit (s|ms|us|ns) it prints in
// that unit; otherwise it picks ms below one second and s above.
export function formatDuration(sec, unit) {
  const scale = DURATION_SCALE[unit];
  if (scale) {
    const n = Math.round(sec * scale * 100) / 100; // at most two decimals
    return n.toLocaleString() + " " + unit;
  }
  const ms = Math.round(sec * 10000) / 10; // ms, at most one decimal
  if (Math.abs(ms) < 1000) return ms + " ms";
  return sec.toFixed(2) + " s";
}

// groupDigits groups an integer string exactly, without going through Number.
function groupDigits(s) {
  const m = /^(-?)(\d+)$/.exec(s);
  if (!m) return s;
  return m[1] + m[2].replace(/\B(?=(\d{3})+(?!\d))/g, ",");
}

const SEV_NAMES = {
  DEFAULT: "debug", DEBUG: "debug", TRACE: "debug",
  INFO: "info",
  NOTICE: "notice",
  WARN: "warning", WARNING: "warning",
  ERROR: "error", CRITICAL: "error", ALERT: "error", EMERGENCY: "error", FATAL: "error",
};

export function severityClass(v) {
  if (typeof v === "number") {
    if (v <= 60) return v >= 50 ? "error" : v >= 40 ? "warning" : v >= 30 ? "info" : "debug"; // pino levels
    return v >= 500 ? "error" : v >= 400 ? "warning" : v >= 300 ? "notice" : v >= 200 ? "info" : "debug"; // LogEntry
  }
  return SEV_NAMES[String(v).toUpperCase()] || "debug";
}

export function asText(v) {
  if (v === null || v === undefined) return "";
  if (typeof v === "string") return v;
  return JSON.stringify(v);
}

// cellString is the whole text of value v in column ({ visualizer, unit }),
// "" for none. A bad value (it doesn't fit the column's type) is shown as it
// came.
export function cellString(v, column, bad = false) {
  if (v === null || v === undefined) return "";
  if (bad) return asText(v);
  switch (column.visualizer) {
    case "local-time": {
      const d = toDate(v);
      return d && !isNaN(d.getTime()) ? localTime(d) : asText(v);
    }
    case "duration":
      return typeof v === "number" ? formatDuration(v, column.unit) : asText(v);
    case "plain":
      return String(v);
    case "number":
      return typeof v === "number" ? v.toLocaleString() : groupDigits(String(v));
    default:
      return asText(v);
  }
}

// liveCell is the text of a Live row's cell ({ t }: the row's time in ms, 0
// for none): a record without a timestamp of its own shows the time it
// inherited, as Samples does.
export function liveCell(column, v, row) {
  if (column.path === "timestamp" && (v === null || v === undefined) && row.t) return localTime(new Date(row.t));
  return cellString(v, column);
}
