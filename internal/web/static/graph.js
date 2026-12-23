// Graph view: an SVG line or stacked-area chart of a query's time series. Every label reaches
// the DOM through textContent or attributes, never innerHTML.

const SVG = "http://www.w3.org/2000/svg";
const HEIGHT = 300;
const PAD = { top: 12, right: 16, bottom: 26 };
const SERIES_COLORS = 10;

// observers holds each container's ResizeObserver, so a redraw replaces it.
const observers = new WeakMap();

function svgEl(tag, attrs) {
  const e = document.createElementNS(SVG, tag);
  for (const k in attrs) e.setAttribute(k, attrs[k]);
  return e;
}

export function div(cls, text) {
  const e = document.createElement("div");
  if (cls) e.className = cls;
  if (text !== undefined) e.textContent = text;
  return e;
}

// seriesColor is the CSS colour of the i-th series; "other" is grey.
export function seriesColor(s, i) {
  if (s.other) return "var(--series-other)";
  return "var(--series-" + ((i % SERIES_COLORS) + 1) + ")";
}

// niceStep rounds a raw step up to 1, 2, 2.5 or 5 times a power of ten.
function niceStep(raw) {
  if (!(raw > 0)) return 1;
  const p = Math.pow(10, Math.floor(Math.log10(raw)));
  for (const m of [1, 2, 2.5, 5, 10]) if (m * p >= raw) return m * p;
  return 10 * p;
}

// yTicks returns ascending tick values covering [lo, hi].
function yTicks(lo, hi, count, integer) {
  let step = niceStep((hi - lo) / count);
  if (integer) step = Math.max(1, Math.ceil(step));
  const start = Math.floor(lo / step) * step;
  const ticks = [];
  for (let i = 0; ; i++) {
    const v = Number(((Math.round(start / step) + i) * step).toPrecision(12));
    ticks.push(v);
    if (i >= 1 && v >= hi) break;
  }
  return ticks;
}

const pad2 = (n) => String(n).padStart(2, "0");
const SEC = 1000, MIN = 60 * SEC, HOUR = 60 * MIN, DAY = 24 * HOUR;
const TIME_STEPS = [SEC, 2 * SEC, 5 * SEC, 10 * SEC, 15 * SEC, 30 * SEC, MIN, 2 * MIN, 5 * MIN, 10 * MIN,
  15 * MIN, 30 * MIN, HOUR, 2 * HOUR, 3 * HOUR, 6 * HOUR, 12 * HOUR, DAY, 2 * DAY, 7 * DAY, 14 * DAY, 30 * DAY];

// clockOf reads the moment ms as a local clock shows it. A zoneless time (a
// SQL DATE or TIMESTAMP) is written as if in UTC, and is read back so.
function clockOf(ms, zoneless) {
  const d = new Date(ms);
  return zoneless
    ? { y: d.getUTCFullYear(), mo: d.getUTCMonth(), d: d.getUTCDate(), h: d.getUTCHours(), mi: d.getUTCMinutes(), s: d.getUTCSeconds(), ms: d.getUTCMilliseconds() }
    : { y: d.getFullYear(), mo: d.getMonth(), d: d.getDate(), h: d.getHours(), mi: d.getMinutes(), s: d.getSeconds(), ms: d.getMilliseconds() };
}

function dateLabel(c) {
  return pad2(c.mo + 1) + "-" + pad2(c.d);
}

function clockLabel(c, seconds) {
  const t = pad2(c.h) + ":" + pad2(c.mi);
  return seconds ? t + ":" + pad2(c.s) : t;
}

function sameDay(a, b) {
  return a.y === b.y && a.mo === b.mo && a.d === b.d;
}

const today = () => clockOf(Date.now(), false);

// xTicks picks ticks between t0 and t1 (ms) in local time, or as written when
// they are zoneless, about one per `pixels / 90` and labelled at the precision
// the step needs.
export function xTicks(t0, t1, pixels, zoneless = false) {
  const want = Math.max(2, Math.floor(pixels / 90));
  const span = Math.max(t1 - t0, SEC);
  const step = TIME_STEPS.find((s) => span / s <= want) || TIME_STEPS[TIME_STEPS.length - 1];
  // Align ticks to local time, so hour and day ticks land on the hour and midnight.
  const off = zoneless ? 0 : -new Date(t0).getTimezoneOffset() * MIN;
  let t = Math.ceil((t0 + off) / step) * step - off;
  const ticks = [];
  let prev = null;
  for (; t <= t1; t += step) {
    const d = clockOf(t, zoneless);
    let label;
    if (step >= DAY) label = dateLabel(d);
    else {
      label = clockLabel(d, step < MIN);
      // Date-prefix the first tick when it is not today, and each day change.
      if (prev ? !sameDay(d, prev) : !sameDay(d, today())) {
        label = dateLabel(d) + " " + label;
      }
    }
    ticks.push({ t, label });
    prev = d;
  }
  return ticks;
}

// dateTime labels the moment ms in a readout, without the date if it is today.
export function dateTime(ms, zoneless = false) {
  const c = clockOf(ms, zoneless);
  let s = clockLabel(c, true);
  if (c.ms) s += "." + String(c.ms).padStart(3, "0");
  if (!sameDay(c, today())) s = c.y + "-" + dateLabel(c) + " " + s;
  return s;
}

// stackSeries returns each series' lower and upper edges when stacked in
// order, the first at the bottom. A gap (null) adds nothing.
export function stackSeries(series, n) {
  const base = new Array(n).fill(0);
  return series.map((s) => {
    const lower = base.slice();
    for (let j = 0; j < n; j++) {
      const v = s.values[j];
      if (v !== null && v !== undefined) base[j] += v;
    }
    return { lower, upper: base.slice() };
  });
}

// drawGraph renders graph (the server's Graph JSON) into container. format(v)
// labels a metric value; stacked draws stacked areas instead of lines. It
// redraws itself when the container is resized.
//
// A SQL view's line (sqlchart.js) is a graph too, whose starts are numbers:
// milliseconds, or any number when graph.numeric. graph.joined false draws the
// points alone, graph.dots marks them on the line too, and graph.zoneless labels
// the times as written.
export function drawGraph(container, graph, format, stacked) {
  dropGraph(container);
  const starts = ((graph && graph.starts) || []).map((s) => (typeof s === "number" ? s : new Date(s).getTime()));
  const series = (graph && graph.series) || [];
  if (!series.length || !starts.length) {
    container.append(div("empty", "Nothing to plot in this range."));
    return;
  }

  const chart = div("graph-chart");
  const legend = div("graph-legend");
  container.append(chart, legend);
  for (const [i, s] of series.entries()) {
    const item = div("graph-key");
    const sw = div("graph-swatch");
    sw.style.background = seriesColor(s, i);
    item.append(sw, div("graph-key-label", s.label));
    item.title = s.label;
    if (s.count !== undefined) {
      item.append(div("graph-key-count", s.count.toLocaleString()));
      item.title += " · " + s.count.toLocaleString() + " records";
    }
    legend.append(item);
  }

  const opts = {
    integer: graph.metric && graph.metric.type === "int", stacked: !!stacked,
    numeric: !!graph.numeric, zoneless: !!graph.zoneless, joined: graph.joined !== false, dots: !!graph.dots,
  };
  onWidth(container, chart, (width) => plot(chart, width, starts, series, format, opts));
}

// dropGraph empties container and stops following its width.
export function dropGraph(container) {
  const old = observers.get(container);
  if (old) old.disconnect();
  observers.delete(container);
  container.replaceChildren();
}

// onWidth calls draw(width) now and whenever box, in container, gets another
// width, until dropGraph(container).
export function onWidth(container, box, draw) {
  let last = -1;
  const check = () => {
    const width = Math.floor(box.clientWidth);
    if (width <= 0 || width === last) return;
    last = width;
    draw(width);
  };
  const ro = new ResizeObserver(check);
  ro.observe(box);
  observers.set(container, ro);
  check();
}

// numberTicks are the round numbers between lo and hi, about one per
// `pixels / 90`.
function numberTicks(lo, hi, pixels, format) {
  if (lo === hi) return [{ t: lo, label: format(lo) }];
  return yTicks(lo, hi, Math.max(2, Math.floor(pixels / 90)), false)
    .filter((t) => t >= lo && t <= hi).map((t) => ({ t, label: format(t) }));
}

function plot(chart, width, starts, series, format, { integer, stacked, numeric, zoneless, joined, dots }) {
  chart.replaceChildren();
  const stack = stacked ? stackSeries(series, starts.length) : null;
  let lo = 0, hi = -Infinity;
  if (stack) {
    for (const v of stack[stack.length - 1].upper) if (v > hi) hi = v;
  } else {
    for (const s of series) {
      for (const v of s.values) {
        if (v === null || v === undefined) continue;
        if (v > hi) hi = v;
        if (v < lo) lo = v;
      }
    }
  }
  if (!isFinite(hi)) hi = 1;
  if (hi === lo) hi = lo + 1;
  const ticks = yTicks(lo, hi, 5, integer);
  const yMin = ticks[0], yMax = ticks[ticks.length - 1];
  const labels = ticks.map(format);
  const left = Math.min(120, 10 + 7 * Math.max(...labels.map((l) => l.length)));
  const plotW = Math.max(10, width - left - PAD.right);
  const plotH = HEIGHT - PAD.top - PAD.bottom;
  const t0 = starts[0], t1 = starts[starts.length - 1];
  const x = (t) => left + (t1 === t0 ? plotW / 2 : ((t - t0) / (t1 - t0)) * plotW);
  const y = (v) => PAD.top + plotH - ((v - yMin) / (yMax - yMin)) * plotH;

  const svg = svgEl("svg", { width, height: HEIGHT, viewBox: "0 0 " + width + " " + HEIGHT, role: "img" });
  svg.setAttribute("aria-label", (stack ? "stacked area graph of " : "graph of ") + series.length + " series over " + starts.length + (numeric || !joined ? " points" : " time buckets"));

  const grid = svgEl("g", { class: "graph-grid" });
  ticks.forEach((v, i) => {
    const yy = Math.round(y(v)) + 0.5;
    grid.append(svgEl("line", { x1: left, x2: left + plotW, y1: yy, y2: yy, class: v === 0 ? "graph-base" : "" }));
    const t = svgEl("text", { x: left - 6, y: yy, "text-anchor": "end", "dominant-baseline": "middle" });
    t.textContent = labels[i];
    grid.append(t);
  });
  for (const tk of numeric ? numberTicks(t0, t1, plotW, format) : xTicks(t0, t1, plotW, zoneless)) {
    const xx = Math.round(x(tk.t)) + 0.5;
    grid.append(svgEl("line", { x1: xx, x2: xx, y1: PAD.top + plotH, y2: PAD.top + plotH + 4 }));
    const t = svgEl("text", { x: xx, y: HEIGHT - 6, "text-anchor": "middle" });
    t.textContent = tk.label;
    grid.append(t);
  }
  svg.append(grid);

  if (stack) drawStack(svg, starts, series, stack, x, y);
  // Draw "other" first and the largest series last, so the top series is on top.
  const order = stack ? [] : series.map((s, i) => i).reverse();
  for (const i of order) {
    const s = series[i];
    const g = svgEl("g", { class: "graph-series" });
    g.style.stroke = seriesColor(s, i);
    g.style.fill = seriesColor(s, i);
    let d = "";
    let run = 0;
    s.values.forEach((v, j) => {
      const isNull = v === null || v === undefined;
      const lonely = !isNull && (!joined || (run === 0 && (j + 1 >= s.values.length || s.values[j + 1] === null || s.values[j + 1] === undefined)));
      if (isNull) {
        run = 0;
        return;
      }
      const px = x(starts[j]).toFixed(1), py = y(v).toFixed(1);
      if (lonely || dots) g.append(svgEl("circle", { cx: px, cy: py, r: 2.5, class: "graph-dot" }));
      if (!lonely) d += (run === 0 ? "M" : "L") + px + " " + py;
      run++;
    });
    if (d) g.append(svgEl("path", { d, class: "graph-line" }));
    svg.append(g);
  }

  // Hover: a rule at the nearest bucket and a readout of every series.
  const rule = svgEl("line", { y1: PAD.top, y2: PAD.top + plotH, class: "graph-rule", visibility: "hidden" });
  const hit = svgEl("rect", { x: left, y: PAD.top, width: plotW, height: plotH, class: "graph-hit" });
  svg.append(rule, hit);
  chart.append(svg);
  const box = div("graph-tip");
  box.hidden = true;
  chart.append(box);

  const nearest = (px) => {
    let best = 0, bd = Infinity;
    starts.forEach((t, j) => {
      const dd = Math.abs(x(t) - px);
      if (dd < bd) { bd = dd; best = j; }
    });
    return best;
  };
  hit.addEventListener("pointermove", (e) => {
    const r = svg.getBoundingClientRect();
    const j = nearest(e.clientX - r.left);
    const xx = Math.round(x(starts[j])) + 0.5;
    rule.setAttribute("x1", xx);
    rule.setAttribute("x2", xx);
    rule.setAttribute("visibility", "visible");
    box.replaceChildren(div("graph-tip-time", numeric ? format(starts[j]) : dateTime(starts[j], zoneless)));
    series.forEach((s, i) => {
      const v = s.values[j];
      const line = div("graph-tip-row");
      const sw = div("graph-swatch");
      sw.style.background = seriesColor(s, i);
      line.append(sw, div("graph-tip-label", s.label),
        div("graph-tip-value", v === null || v === undefined ? "—" : format(v)));
      box.append(line);
    });
    if (stack) {
      const line = div("graph-tip-row graph-tip-total");
      line.append(div(""), div("graph-tip-label", "total"), div("graph-tip-value", format(stack[stack.length - 1].upper[j])));
      box.append(line);
    }
    box.hidden = false;
    // Keep the box inside the chart: right of the rule, or left when near the edge.
    const bw = box.offsetWidth;
    box.style.left = (xx + 12 + bw > width ? Math.max(0, xx - 12 - bw) : xx + 12) + "px";
    box.style.top = PAD.top + "px";
  });
  hit.addEventListener("pointerleave", () => {
    rule.setAttribute("visibility", "hidden");
    box.hidden = true;
  });
}

// drawStack draws each series as the band between its lower and upper edges,
// with a line along its top. One bucket has no width, so it gets dots.
function drawStack(svg, starts, series, stack, x, y) {
  const n = starts.length;
  series.forEach((s, i) => {
    const g = svgEl("g", { class: "graph-series" });
    g.style.stroke = seriesColor(s, i);
    g.style.fill = seriesColor(s, i);
    const { lower, upper } = stack[i];
    if (n === 1) {
      g.append(svgEl("circle", { cx: x(starts[0]).toFixed(1), cy: y(upper[0]).toFixed(1), r: 2.5, class: "graph-dot" }));
      svg.append(g);
      return;
    }
    let top = "";
    for (let j = 0; j < n; j++) top += (j ? "L" : "M") + x(starts[j]).toFixed(1) + " " + y(upper[j]).toFixed(1);
    let area = top;
    for (let j = n - 1; j >= 0; j--) area += "L" + x(starts[j]).toFixed(1) + " " + y(lower[j]).toFixed(1);
    g.append(svgEl("path", { d: area + "Z", class: "graph-area" }), svgEl("path", { d: top, class: "graph-line graph-edge" }));
    svg.append(g);
  });
}
