// The SQL view's charts: a line (graph.js draws it), bars and a timeline. serve
// works the chart out of the rows (internal/web/sqlchart.go) and says when it
// doesn't fit; this module only draws it, and suggests columns for the
// controls. Every text reaches the DOM through textContent or attributes.

import { div, dateTime, drawGraph, dropGraph, onWidth, seriesColor, xTicks } from "./graph.js";

// A line of at most so many points marks each, so that few and far ones show
// where the data is.
const MAX_DOTS = 60;

const TIME = /^(TIMESTAMP(TZ|_S|_MS|_NS)?|DATE)$/;
const WHOLE = /^U?(TINY|SMALL|BIG|HUGE)INT$|^U?INTEGER$/;
const FRACTION = /^(DOUBLE|FLOAT|DECIMAL(\(.*\))?)$/;
const TEXT = /^(VARCHAR|BOOLEAN|UUID|ENUM(\(.*\))?)$/;

export const isTime = (c) => TIME.test(c.type);
const isNumber = (c) => WHOLE.test(c.type) || FRACTION.test(c.type);
const isText = (c) => TEXT.test(c.type);

// fits reports whether column c can take role (x, y, series, label, start or
// end) in a chart of type.
function fits(role, type, c) {
  switch (role) {
    case "x": return type === "bar" ? isText(c) || WHOLE.test(c.type) : isTime(c) || isNumber(c);
    case "y": return isNumber(c);
    case "start": case "end": return isTime(c);
  }
  return true; // a series and a label are shown as text
}

// columnChoices is what a control offers for role: the columns that fit, then
// each chosen one that isn't among them, marked gone if the result lacks it.
export function columnChoices(role, type, columns, chosen) {
  const out = columns.filter((c) => fits(role, type, c)).map((c) => ({ name: c.name, gone: false }));
  for (const name of chosen) {
    if (name && !out.some((c) => c.name === name)) out.push({ name, gone: !columns.some((c) => c.name === name) });
  }
  return out;
}

// defaultChart is the chart that picking type starts with; null for the table.
export function defaultChart(type, columns) {
  const first = (test, not = []) => (columns.find((c) => test(c) && !not.includes(c.name)) || { name: "" }).name;
  if (type === "timeline") {
    const start = first(isTime);
    const end = first(isTime, [start]);
    return { type, label: first(isText) || first(() => true, [start, end]), start, ...(end ? { end } : {}) };
  }
  if (type !== "line" && type !== "bar") return null;
  const x = type === "line" ? first(isTime) || first(isNumber) : first(isText) || first((c) => WHOLE.test(c.type));
  const y = first(isNumber, [x]);
  const series = type === "line" ? first(isText) : "";
  return { type, x, y: y ? [y] : [], ...(series ? { series } : {}) };
}

// chartOfType is the chart that picking type starts with after old, whose
// range it keeps if it has a time axis.
export function chartOfType(type, columns, old) {
  const c = defaultChart(type, columns);
  if (!c || type === "bar" || !old) return c;
  return { ...c, ...(old.from ? { from: old.from } : {}), ...(old.to ? { to: old.to } : {}) };
}

// chartIsBlank: chart names no column at all, as one picked before the query
// ever ran.
export function chartIsBlank(chart) {
  return !!chart && !chart.x && !(chart.y && chart.y.length) && !chart.series && !chart.label && !chart.start && !chart.end;
}

// formatNumber writes a chart's number: whole ones in full, others short.
export function formatNumber(v, locale) {
  const a = Math.abs(v);
  if (a >= 1e15) return String(v);
  return v.toLocaleString(locale, a >= 1000 ? { maximumFractionDigits: 1 } : { maximumSignificantDigits: 4 });
}

// formatLength writes how long a timeline's row took; formatDuration(sec) does
// for less than a minute.
export function formatLength(ms, formatDuration) {
  if (ms < 60000) return formatDuration(ms / 1000);
  const s = Math.round(ms / 1000), m = Math.floor(s / 60), h = Math.floor(m / 60);
  if (m < 60) return m + "m " + (s % 60) + "s";
  if (h < 24) return h + "h " + (m % 60) + "m";
  return Math.floor(h / 24) + "d " + (h % 24) + "h";
}

// zoneNote tells the chart's local times from the table's, which are UTC;
// offset is Date's getTimezoneOffset. "" where they are the same.
export function zoneNote(offset) {
  if (!offset) return "";
  const m = Math.abs(offset);
  const zone = (offset > 0 ? "\u2212" : "+") + Math.floor(m / 60) + (m % 60 ? ":" + String(m % 60).padStart(2, "0") : "");
  return "The chart's times are local (UTC" + zone + "); the table's are UTC.";
}

// barSpan is where a bar of value v lies on an axis from lo to hi, which
// holds 0, in percent.
export function barSpan(v, lo, hi) {
  const at = (n) => (hi === lo ? 0 : ((n - lo) / (hi - lo)) * 100);
  const a = at(Math.min(v, 0)), b = at(Math.max(v, 0));
  return { left: a, width: b - a };
}

// drawSQLChart draws chart, serve's, into container. formatDuration(sec)
// writes the length of a timeline's row.
export function drawSQLChart(container, chart, formatDuration) {
  dropChart(container);
  if (chart.type === "timeline") drawTimeline(container, chart, formatDuration);
  else if (chart.type === "bar") drawBars(container, chart);
  else {
    drawGraph(container, {
      starts: chart.x, series: chart.series, joined: chart.joined, zoneless: chart.zoneless, numeric: chart.x_kind === "number",
      dots: chart.x.length <= MAX_DOTS,
    }, formatNumber);
  }
  if ((chart.type === "timeline" || chart.x_kind === "time") && !chart.zoneless) {
    const note = zoneNote(new Date(chart.type === "timeline" ? chart.from : chart.x[0]).getTimezoneOffset());
    if (note) container.append(div("sql-zone", note));
  }
}

// dropChart empties container and stops following its width.
export function dropChart(container) {
  dropGraph(container);
}

function swatch(s, i) {
  const sw = div("graph-swatch");
  sw.style.background = seriesColor(s, i);
  return sw;
}

function drawBars(container, chart) {
  let lo = 0, hi = 0;
  for (const s of chart.series) {
    for (const v of s.values) {
      if (v === null) continue;
      lo = Math.min(lo, v);
      hi = Math.max(hi, v);
    }
  }
  const box = div("bars");
  chart.x.forEach((x, j) => {
    const name = x; // a text, also of a number
    const label = div("bars-label", name);
    label.title = name;
    const group = div("bars-group");
    chart.series.forEach((s, i) => {
      const v = s.values[j];
      const track = div("bars-track");
      const text = v === null ? "—" : formatNumber(v);
      track.title = name + "\n" + s.label + ": " + text;
      const span = barSpan(v === null ? 0 : v, lo, hi);
      const bar = div("bars-bar" + (v < 0 ? " bars-neg" : ""));
      bar.style.left = span.left + "%";
      bar.style.width = span.width + "%";
      bar.style.background = seriesColor(s, i);
      const value = div("bars-value", text);
      value.style.left = span.left + span.width + "%"; // right of zero for a negative bar
      track.append(bar, value);
      group.append(track);
    });
    box.append(label, group);
  });
  const legend = div("graph-legend");
  chart.series.forEach((s, i) => {
    const key = div("graph-key");
    key.title = s.label;
    key.append(swatch(s, i), div("graph-key-label", s.label));
    legend.append(key);
  });
  container.append(box, legend);
}

function drawTimeline(container, chart, formatDuration) {
  const { from, to, zoneless } = chart;
  const at = (t) => (to === from ? 0 : ((t - from) / (to - from)) * 100);
  const box = div("tl");
  const axis = div("tl-axis");
  const ticks = div("tl-ticks");
  axis.append(ticks);
  box.append(div(""), axis, div(""));
  for (const r of chart.rows) {
    const label = div("bars-label", r.label);
    const track = div("tl-track");
    const open = r.end === null;
    const end = open ? to : r.end;
    const bar = div("tl-bar" + (open ? " tl-open" : ""));
    bar.style.left = at(r.start) + "%";
    bar.style.width = at(end) - at(r.start) + "%";
    track.append(bar);
    const length = open ? "no end" : r.end === r.start ? "" : formatLength(r.end - r.start, formatDuration);
    label.title = r.label;
    track.title = r.label + "\n" + dateTime(r.start, zoneless) + (open ? " – no end" : r.end === r.start ? "" : " – " + dateTime(r.end, zoneless) + "\n" + length);
    box.append(label, track, div("tl-length", length));
  }
  container.append(box);
  onWidth(container, ticks, (width) => {
    ticks.replaceChildren(...(to === from ? [{ t: from, label: dateTime(from, zoneless) }] : xTicks(from, to, width, zoneless)).map((k) => {
      const tick = div("tl-tick", k.label);
      tick.style.left = at(k.t) + "%";
      return tick;
    }));
  });
}
