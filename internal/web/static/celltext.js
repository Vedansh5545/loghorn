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

// The colors of level names without a number: a group's, say.
const SEV_NAMES = {
  DEFAULT: "debug", DEBUG: "debug", TRACE: "debug",
  INFO: "info",
  NOTICE: "notice",
  WARN: "warning", WARNING: "warning",
  ERR: "error", ERROR: "error", CRITICAL: "error", ALERT: "error", EMERGENCY: "error",
  FATAL: "error", PANIC: "error", DPANIC: "error",
};

// severityClass is the color of a level: by its number n (severity_number)
// where it has one, else by its name.
export function severityClass(text, n) {
  if (n >= 1) return n >= 17 ? "error" : n >= 13 ? "warning" : n >= 10 ? "notice" : n === 9 ? "info" : "debug";
  return SEV_NAMES[String(text).toUpperCase()] || "debug";
}

const SHORT_NAMES = ["TRACE", "DEBUG", "INFO", "WARN", "ERROR", "FATAL"];

// severityName mirrors severity.ShortName in Go: OpenTelemetry's short name of
// a severity number, TRACE, TRACE2 … FATAL4, and "" for any other value.
export function severityName(n) {
  if (!Number.isInteger(n) || n < 1 || n > 24) return "";
  const step = (n - 1) % 4;
  return SHORT_NAMES[(n - 1 - step) / 4] + (step ? step + 1 : "");
}

// rowSeverity is the severity number behind row's cell in column: only
// severity_text has one.
export function rowSeverity(column, row) {
  return column.path === "severity_text" ? row.sev || 0 : 0;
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

// liveCell is the text of a Live row's cell ({ t, sev }: the row's time in ms,
// 0 for none, and its severity number). As in Samples, a record without a
// timestamp of its own shows the time it inherited, and one whose level is only
// a number shows that number's name.
export function liveCell(column, v, row) {
  if (v === null || v === undefined) {
    if (column.path === "timestamp" && row.t) return localTime(new Date(row.t));
    return severityName(rowSeverity(column, row));
  }
  return cellString(v, column);
}
