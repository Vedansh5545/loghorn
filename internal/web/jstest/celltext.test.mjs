import test from "node:test";
import assert from "node:assert/strict";
import { cellString, formatDuration, liveCell, localTime, rowSeverity, severityClass, severityName } from "../static/celltext.js";

const col = (visualizer, more) => ({ path: "x", type: "string", visualizer, ...more });
const long = "line one\nline two " + "x".repeat(5000);

test("cellString is a cell's whole text, uncut, for each visualizer", () => {
  const today = new Date();
  const cases = [
    ["raw", long, long],
    ["raw", { a: 1 }, '{"a":1}'],
    ["plain", 200, "200"],
    ["link", "https://example.com/" + "p".repeat(500), "https://example.com/" + "p".repeat(500)],
    ["number", 1234567, (1234567).toLocaleString()],
    ["number", "-12345678901234567890", "-12,345,678,901,234,567,890"],
    ["severity", "WARN", "WARN"],
    ["severity", 40, "40"],
    ["json", '{"big":9007199254740993}', '{"big":9007199254740993}'],
    ["sql", "SELECT 1\nFROM " + "t".repeat(500), "SELECT 1\nFROM " + "t".repeat(500)],
    ["multiline", long, long],
    ["local-time", today.toISOString(), localTime(today)],
    ["local-time", "not a time", "not a time"],
    ["duration", 0.0123, "12.3 ms"],
    ["duration", "soon", "soon"],
    ["no such visualizer", "text", "text"],
  ];
  for (const [vis, v, want] of cases) assert.equal(cellString(v, col(vis)), want, vis);
});

test("cellString of no value is empty, and a bad value is shown as it came", () => {
  for (const vis of ["raw", "plain", "local-time", "number", "severity"]) {
    assert.equal(cellString(null, col(vis)), "");
    assert.equal(cellString(undefined, col(vis)), "");
  }
  assert.equal(cellString("12 apples", col("number"), true), "12 apples");
});

test("a duration takes its column's unit", () => {
  assert.equal(cellString(1.5, col("duration", { unit: "ms" })), formatDuration(1.5, "ms"));
});

test("localTime names the day unless it is today", () => {
  assert.equal(localTime(new Date(2020, 0, 2, 3, 4, 5, 6)), "2020-01-02 03:04:05.006");
});

test("liveCell: a timestamp falls back to the row's time", () => {
  const ts = { path: "timestamp", type: "timestamp", visualizer: "local-time" };
  const t = new Date(2020, 0, 2, 3, 4, 5, 6).getTime();
  assert.equal(liveCell(ts, null, { t }), "2020-01-02 03:04:05.006");
  assert.equal(liveCell(ts, null, { t: 0 }), "");
  assert.equal(liveCell({ ...ts, path: "other" }, null, { t }), "");
  assert.equal(liveCell(ts, new Date(t + 1000).toISOString(), { t }), "2020-01-02 03:04:06.006");
});

test("liveCell: a level that is only a number shows the number's name", () => {
  const sev = { path: "severity_text", type: "string", visualizer: "severity" };
  assert.equal(liveCell(sev, null, { t: 0, sev: 18 }), "ERROR2");
  assert.equal(liveCell(sev, "crit", { t: 0, sev: 18 }), "crit");
  assert.equal(liveCell(sev, null, { t: 0 }), "");
  assert.equal(liveCell({ ...sev, path: "level" }, null, { t: 0, sev: 18 }), "");
});

test("severityName is OpenTelemetry's short name", () => {
  const names = Array.from({ length: 24 }, (_, i) => severityName(i + 1));
  assert.deepEqual(names, ["TRACE", "DEBUG", "INFO", "WARN", "ERROR", "FATAL"].flatMap((n) => [n, n + "2", n + "3", n + "4"]));
  for (const n of [0, 25, -1, 1.5, "9", null, undefined]) assert.equal(severityName(n), "", String(n));
});

test("severityClass goes by the number, and by the name without one", () => {
  const classes = Array.from({ length: 24 }, (_, i) => severityClass("INFO", i + 1));
  assert.deepEqual(classes, [...Array(8).fill("debug"), "info", ...Array(3).fill("notice"), ...Array(4).fill("warning"), ...Array(8).fill("error")]);
  assert.equal(severityClass(undefined, 17), "error");
  for (const n of [undefined, null, 0]) {
    assert.deepEqual(["info", "WARNING", "Notice", "fatal", "err", "panic", "?", "50", 500, null].map((t) => severityClass(t, n)),
      ["info", "warning", "notice", "error", "error", "error", "debug", "debug", "debug", "debug"]);
  }
});

test("rowSeverity is of the severity_text column alone", () => {
  assert.equal(rowSeverity({ path: "severity_text" }, { sev: 9 }), 9);
  assert.equal(rowSeverity({ path: "severity_text" }, {}), 0);
  assert.equal(rowSeverity({ path: "level" }, { sev: 9 }), 0);
});
