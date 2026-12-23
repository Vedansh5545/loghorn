// loghorn SQL view (state.view "sql"): the result of any read-only query as a
// table, whatever its columns. Every value reaches the DOM through
// textContent, never innerHTML. app.js passes its helpers to initSQLView, so
// this module does not import app.js; it also decides whether a query may
// run (mayRunSQL).

import { copyTableBar } from "./copy.js";

const $ = (id) => document.getElementById(id);

let d = null; // deps from initSQLView
let seq = 0; // the newest showSQL; older answers are dropped
let abort = null; // the AbortController of the request that is out
let shown = null; // the answer on screen: { columns, rows, truncated, notes }

const NUMERIC = /^(U?(TINY|SMALL|BIG|HUGE)INT|U?INTEGER|DOUBLE|FLOAT|DECIMAL)(\(.*\))?$/;

// initSQLView wires the SQL box: onEdit(text) as the user types, apply() on
// Ctrl+Enter (Enter is a new line).
export function initSQLView(deps) {
  d = deps;
  const box = $("sql-text");
  box.addEventListener("input", () => d.onEdit(box.value));
  box.addEventListener("keydown", (e) => {
    if (e.key !== "Enter" || e.isComposing || !(e.ctrlKey || e.metaKey)) return;
    e.preventDefault();
    d.apply();
  });
  $("sql-copy").replaceWith(copyTableBar(() => ({
    headers: shown ? shown.columns.map((c) => c.name) : [],
    rows: shown ? shown.rows : [],
  }), "sql-copy"));
}

// showSQL shows sql, { text, title, base } or null, over the records of the
// mode tests. It runs the query only when run says so; else the box holds it
// and waits for Apply. A newer call, or hideSQL, supersedes this one and
// cancels its query.
export async function showSQL(sql, { tests, run }) {
  const mine = stop();
  const text = sql ? sql.text : "";
  if ($("sql-text").value !== text) $("sql-text").value = text;
  $("sql-title").textContent = (sql && sql.title) || "SQL";
  clear();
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
    const data = await d.api("POST", "/api/sql/view", { sql, tests }, { signal: abort.signal });
    if (mine !== seq) return;
    d.clearError();
    draw(data, tests);
  } catch (err) {
    if (mine !== seq) return; // aborted, or a newer query's turn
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
  $("sql-table").replaceChildren();
  $("sql-tools").hidden = true;
}

function draw(data, tests) {
  shown = data;
  const n = data.rows.length;
  $("sql-status").textContent = (data.truncated ? "first " : "") + n.toLocaleString() + (n === 1 ? " row" : " rows")
    + " · every app and environment, " + (tests ? "test" : "app") + " records";
  $("sql-notes").replaceChildren(...data.notes.map((t) => d.el("p", "sql-note", t)));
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
