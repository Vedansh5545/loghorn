// loghorn SQL view (state.view "sql"): the result of any read-only query as a
// table, whatever its columns, with a chart above it if asked. Every value reaches the DOM through
// textContent, never innerHTML. app.js passes its helpers to initSQLView, so
// this module does not import app.js; it also decides whether a query may
// run (mayRunSQL).

import { copyTableBar } from "./copy.js";
import { chartIsBlank, chartOfType, columnChoices, drawSQLChart, dropChart, isTime } from "./sqlchart.js";

const $ = (id) => document.getElementById(id);

let d = null; // deps from initSQLView
let seq = 0; // the newest showSQL; older answers are dropped
let abort = null; // the AbortController of the request that is out
let shown = null; // the answer on screen: { columns, rows, truncated, notes }
let chart = null; // the chart that the controls ask for (chartFromQ), null for none
let columns = []; // of the last result of the query in the box, for the controls
let columnsOf = ""; // that query

const NUMERIC = /^(U?(TINY|SMALL|BIG|HUGE)INT|U?INTEGER|DOUBLE|FLOAT|DECIMAL)(\(.*\))?$/;

// initSQLView wires the SQL box and the chart's controls: onEdit(text, chart)
// as the user types, onChart(chart) as they pick, onFilled(text, chart) when
// the chart that ran with text, picked without columns, got them, apply() on
// Ctrl+Enter (Enter is a new line).
export function initSQLView(deps) {
  d = deps;
  const box = $("sql-text");
  box.addEventListener("input", () => d.onEdit(box.value, chart));
  box.addEventListener("keydown", (e) => {
    if (e.key !== "Enter" || e.isComposing || !(e.ctrlKey || e.metaKey)) return;
    e.preventDefault();
    d.apply();
  });
  $("sql-chart").addEventListener("change", (e) => {
    // An edited query may have other columns: its run gives the chart them.
    if (columnsOf !== box.value) columns = [];
    setChart(chartOfType(e.target.value, columns, chart));
  });
  $("sql-copy").replaceWith(copyTableBar(() => ({
    headers: shown ? shown.columns.map((c) => c.name) : [],
    rows: shown ? shown.rows : [],
  }), "sql-copy"));
}

// setChart takes the chart picked in the controls; Apply draws it.
function setChart(c) {
  chart = c;
  drawControls();
  d.onChart(chart);
}

// drawControls shows the chart's type and, for each thing it draws, the
// columns of the last result that can be it.
function drawControls() {
  const box = $("sql-chart-columns");
  const had = box.contains(document.activeElement) ? document.activeElement.id : "";
  $("sql-chart").value = chart ? chart.type : "table";
  const rows = [];
  const row = (label, control) => {
    const r = d.el("div", "sb-field");
    const l = d.el(control.id ? "label" : "span", "sb-l", label);
    if (control.id) l.htmlFor = control.id;
    const body = d.el("div", "sb-body");
    body.append(control);
    r.append(l, body);
    rows.push(r);
  };
  const pick = (label, role, none) => {
    const sel = d.el("select");
    sel.id = "sql-chart-" + role;
    const now = chart[role] || "";
    if (none || !now) sel.append(new Option(none || "pick a column", ""));
    for (const c of columnChoices(role, chart.type, columns, [now])) {
      sel.append(new Option(c.gone && columns.length ? c.name + " (not in the result)" : c.name, c.name));
    }
    sel.value = now;
    sel.addEventListener("change", () => {
      const { [role]: _, ...rest } = chart;
      setChart(sel.value ? { ...rest, [role]: sel.value } : rest);
    });
    row(label, sel);
  };
  // The range that the query reads, so that silence at its ends shows.
  const time = (label, role) => {
    const box = d.el("input");
    box.id = "sql-chart-" + role;
    box.type = "text";
    box.value = chart[role] || "";
    box.placeholder = "2026-01-31T14:00:00Z";
    box.title = "the " + (role === "from" ? "start" : "end") + " of the range that the query reads: the chart covers it all, so silence there shows";
    box.addEventListener("change", () => {
      const { [role]: _, ...rest } = chart;
      chart = box.value.trim() ? { ...rest, [role]: box.value.trim() } : rest;
      d.onChart(chart); // not setChart: a redraw would take the focus from the next field
    });
    row(label, box);
  };
  if (chart && chart.type === "timeline") {
    pick("Label", "label");
    pick("Start", "start");
    pick("End", "end", "none");
    time("From", "from");
    time("To", "to");
  } else if (chart) {
    pick("X", "x");
    const ys = d.el("div", "sql-ys");
    ys.setAttribute("role", "group");
    ys.setAttribute("aria-label", "Y");
    const choices = columnChoices("y", chart.type, columns, chart.y);
    choices.forEach((c, i) => {
      const l = d.el("label", "sql-y");
      const b = d.el("input");
      b.type = "checkbox";
      b.id = "sql-chart-y" + i;
      b.checked = chart.y.includes(c.name);
      b.addEventListener("change", () => {
        setChart({ ...chart, y: b.checked ? [...chart.y, c.name] : chart.y.filter((n) => n !== c.name) });
      });
      l.append(b, d.el("span", "", c.gone && columns.length ? c.name + " (not in the result)" : c.name));
      ys.append(l);
    });
    if (!choices.length) ys.append(d.el("span", "muted", columns.length ? "The result has no numbers." : "Apply the query to see its columns."));
    row("Y", ys);
    pick("Series", "series", "none");
    const x = columns.find((c) => c.name === chart.x);
    if (chart.type === "line" && (chart.from || chart.to || (x && isTime(x)))) {
      time("From", "from");
      time("To", "to");
    }
  }
  box.replaceChildren(...rows);
  if (had && $(had)) $(had).focus(); // the control in use was replaced
}

// showSQL shows sql, { text, title, base, chart } or null, over the records of the
// mode tests. It runs the query only when run says so; else the box holds it
// and waits for Apply. A newer call, or hideSQL, supersedes this one and
// cancels its query.
export async function showSQL(sql, { tests, run }) {
  const mine = stop();
  const text = sql ? sql.text : "";
  if ($("sql-text").value !== text) $("sql-text").value = text;
  $("sql-title").textContent = (sql && sql.title) || "SQL";
  clear();
  if (columnsOf !== text) columns = [];
  chart = (sql && sql.chart) || null;
  drawControls();
  if (!text.trim()) {
    d.clearError();
    $("sql-status").textContent = "Write a query over logs and spans, then press Apply.";
    return;
  }
  if (!run) {
    d.clearError();
    $("sql-status").textContent = "Apply runs this query.";
    return;
  }
  $("sql-status").textContent = "Running…";
  abort = new AbortController();
  try {
    const signal = abort.signal;
    let data = await d.api("POST", "/api/sql/view", { sql, tests }, { signal });
    if (mine !== seq) return;
    // A chart picked before the columns were known gets them now.
    const filled = chartIsBlank(sql.chart) ? chartOfType(sql.chart.type, data.columns, sql.chart) : null;
    if (filled && !chartIsBlank(filled) && data.rows.length) {
      data = await d.api("POST", "/api/sql/view", { sql: { ...sql, chart: filled }, tests }, { signal });
      if (mine !== seq) return;
      // An edit made meanwhile keeps its own chart.
      if (chartIsBlank(chart)) {
        chart = filled;
        d.onFilled(text, chart);
      }
    }
    d.clearError();
    columns = data.columns;
    columnsOf = text;
    drawControls();
    draw(data, tests);
  } catch (err) {
    if (mine !== seq) return; // aborted, or a newer query's turn
    d.clearError(); // an older failure's banner would pass for this one's
    $("sql-status").textContent = "The query failed.";
    $("sql-error").textContent = err.detail || err.message;
    $("sql-error").hidden = false;
  }
}

// hideSQL drops the result and cancels a query still running.
export function hideSQL() {
  stop();
  clear();
}

function stop() {
  if (abort) abort.abort();
  abort = null;
  return ++seq;
}

function clear() {
  shown = null;
  $("sql-status").textContent = "";
  $("sql-error").hidden = true;
  $("sql-notes").replaceChildren();
  $("sql-plot").hidden = true;
  dropChart($("sql-plot"));
  $("sql-table").replaceChildren();
  $("sql-tools").hidden = true;
}

function draw(data, tests) {
  shown = data;
  const n = data.rows.length;
  $("sql-status").textContent = (data.truncated ? "first " : "") + n.toLocaleString() + (n === 1 ? " row" : " rows")
    + " · every app and environment, " + (tests ? "test" : "app") + " records";
  $("sql-notes").replaceChildren(...data.notes.map((t) => d.el("p", "sql-note", t)));
  if (data.chart_error) $("sql-notes").prepend(d.el("p", "sql-misfit", "No chart: " + data.chart_error));
  $("sql-plot").hidden = !data.chart; // before drawing, which needs its width
  if (data.chart) drawSQLChart($("sql-plot"), data.chart, d.formatDuration);
  $("sql-tools").hidden = n === 0;
  const head = d.el("tr");
  for (const c of data.columns) {
    const th = d.el("th", NUMERIC.test(c.type) ? "num" : "", c.name);
    th.title = c.type;
    head.append(th);
  }
  const thead = d.el("thead");
  thead.append(head);
  const tbody = d.el("tbody");
  for (const row of data.rows) {
    const tr = d.el("tr");
    row.forEach((v, i) => tr.append(cell(v, data.columns[i])));
    tbody.append(tr);
  }
  $("sql-table").replaceChildren(thead, tbody);
}

function cell(v, col) {
  const td = d.el("td", NUMERIC.test(col.type) ? "num" : "");
  if (v === null) {
    td.append(d.el("span", "muted", "NULL"));
  } else if (col.name === "trace_id" && typeof v === "string" && v) {
    const a = d.el("a", "trace-link", v);
    a.href = "#";
    a.title = "open the trace";
    a.addEventListener("click", (e) => {
      e.preventDefault();
      d.openView("trace", { ids: [v], op: "=" });
    });
    td.append(a);
  } else {
    td.textContent = String(v);
  }
  return td;
}
