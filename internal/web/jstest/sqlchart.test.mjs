import test from "node:test";
import assert from "node:assert/strict";
import { chartFromQ, sqlFromQ } from "../static/viewstate.js";
import { lineRuns, numberTicks, xTicks } from "../static/graph.js";
import { barSpan, chartIsBlank, chartOfType, columnChoices, defaultChart, formatLength, formatNumber, zoneNote } from "../static/sqlchart.js";

const cols = [["minute", "TIMESTAMPTZ"], ["svc", "VARCHAR"], ["n", "BIGINT"], ["p95", "DOUBLE"], ["ended", "TIMESTAMPTZ"], ["tags", "VARCHAR[]"]]
  .map(([name, type]) => ({ name, type }));

test("chartFromQ keeps only what the type takes", () => {
  assert.deepEqual(chartFromQ({ type: "line", x: "t", y: ["n", 3, "n", "k"], series: "", label: "l" }), { type: "line", x: "t", y: ["n", "k"] });
  assert.deepEqual(chartFromQ({ type: "bar", x: "t", y: "n", series: "s" }), { type: "bar", x: "t", y: [], series: "s" });
  assert.deepEqual(chartFromQ({ type: "timeline", label: "l", start: "a", x: "t" }), { type: "timeline", label: "l", start: "a" });
  const range = { from: "2026-01-31T13:30:00Z", to: "2026-01-31T14:30:00Z" };
  assert.deepEqual(chartFromQ({ type: "line", x: "t", y: ["n"], ...range }), { type: "line", x: "t", y: ["n"], ...range });
  assert.deepEqual(chartFromQ({ type: "timeline", label: "l", start: "a", ...range }), { type: "timeline", label: "l", start: "a", ...range });
  assert.deepEqual(chartFromQ({ type: "bar", x: "t", y: ["n"], ...range }), { type: "bar", x: "t", y: ["n"] });
  for (const bad of [null, "line", {}, { type: "table" }, { type: "pie", x: "t" }, []]) assert.equal(chartFromQ(bad), null, JSON.stringify(bad));
});

test("sqlFromQ carries a chart only when there is one", () => {
  assert.deepEqual(sqlFromQ({ text: "SELECT 1", chart: { type: "bar", x: "a", y: ["n"] } }), { text: "SELECT 1", title: "", base: "", chart: { type: "bar", x: "a", y: ["n"] } });
  assert.equal("chart" in sqlFromQ({ text: "SELECT 1", chart: { type: "table" } }), false);
});

test("defaultChart picks columns that fit", () => {
  assert.deepEqual(defaultChart("line", cols), { type: "line", x: "minute", y: ["n"], series: "svc" });
  assert.deepEqual(defaultChart("bar", cols), { type: "bar", x: "svc", y: ["n"] });
  assert.deepEqual(defaultChart("timeline", cols), { type: "timeline", label: "svc", start: "minute", end: "ended" });
  assert.deepEqual(defaultChart("line", cols.slice(2, 4)), { type: "line", x: "n", y: ["p95"] });
  assert.deepEqual(defaultChart("bar", cols.slice(2, 4)), { type: "bar", x: "n", y: ["p95"] });
  assert.deepEqual(defaultChart("line", []), { type: "line", x: "", y: [] });
  assert.equal(defaultChart("table", cols), null);
});

test("chartOfType keeps the range between the charts that take one", () => {
  const range = { from: "2026-01-31T13:30:00Z", to: "2026-01-31T14:30:00Z" };
  assert.deepEqual(chartOfType("timeline", cols, { type: "line", x: "minute", y: ["n"], ...range }), { type: "timeline", label: "svc", start: "minute", end: "ended", ...range });
  assert.deepEqual(chartOfType("bar", cols, { type: "line", x: "minute", y: ["n"], ...range }), { type: "bar", x: "svc", y: ["n"] });
  assert.deepEqual(chartOfType("line", cols, null), defaultChart("line", cols));
  assert.equal(chartOfType("table", cols, { type: "line", ...range }), null);
});

test("columnChoices: what fits, and a chosen column that doesn't", () => {
  const names = (role, type, chosen) => columnChoices(role, type, cols, chosen).map((c) => c.name + (c.gone ? "!" : ""));
  assert.deepEqual(names("x", "line", ["minute"]), ["minute", "n", "p95", "ended"]);
  assert.deepEqual(names("x", "bar", [""]), ["svc", "n"]);
  assert.deepEqual(names("y", "line", ["old", "n"]), ["n", "p95", "old!"]);
  assert.deepEqual(names("start", "timeline", []), ["minute", "ended"]);
  assert.equal(names("series", "line", []).length, cols.length);
});

test("a zoneless time is labelled as written, wherever the page is", () => {
  const t0 = Date.UTC(2020, 0, 1), day = 86400000;
  assert.deepEqual(xTicks(t0, t0 + 2 * day, 270, true), [
    { t: t0, label: "01-01" }, { t: t0 + day, label: "01-02" }, { t: t0 + 2 * day, label: "01-03" }]);
});

const labels = (ticks) => ticks.map((k) => k.label);

test("xTicks below a second", () => {
  const t0 = Date.UTC(2020, 0, 1, 10);
  assert.deepEqual(labels(xTicks(t0 + 100, t0 + 900, 450, true)), ["01-01 10:00:00.200", "10:00:00.400", "10:00:00.600", "10:00:00.800"]);
  assert.equal(xTicks(t0 + 0.1, t0 + 0.4, 800, true).length, 1); // the start, when nothing round lies between
  assert.equal(xTicks(t0 + 500, t0 + 500, 800, true).length, 1);
});

test("xTicks over months and years, with the year and never too many", () => {
  const year = (y) => Date.UTC(y, 0, 1);
  assert.deepEqual(labels(xTicks(Date.UTC(2023, 0, 9), year(2026), 720, true)), ["2023-07", "2024-01", "2024-07", "2025-01", "2025-07", "2026-01"]);
  assert.deepEqual(labels(xTicks(year(1970), year(2026), 720, true)), ["1970", "1980", "1990", "2000", "2010", "2020"]);
  for (const zoneless of [true, false]) assert.ok(xTicks(year(2026), Date.UTC(9999, 11, 31), 720, zoneless).length <= 9);
});

test("numberTicks", () => {
  assert.deepEqual(labels(numberTicks(1, 3, 720, true)), ["1", "2", "3"]);
  assert.deepEqual(labels(numberTicks(100.01, 100.05, 360, false)), ["100.01", "100.02", "100.03", "100.04", "100.05"]);
  const big = numberTicks(88000000000000000, 88000000000000064, 360, true);
  assert.ok(big.length >= 2 && big.length <= 5, String(big.length));
  assert.equal(numberTicks(7, 7, 360, true)[0].label, "7");
});

test("lineRuns joins neighbours, never across a null", () => {
  assert.deepEqual(lineRuns([1, 2, null, 3, undefined, 0, 5], true), [[0, 1], [3], [5, 6]]);
  assert.deepEqual(lineRuns([1, 2, null, 3], false), [[0], [1], [3]]);
  assert.deepEqual(lineRuns([null], true), []);
});

test("chartIsBlank: picked before the columns were known", () => {
  assert.equal(chartIsBlank(chartFromQ({ type: "line" })), true);
  assert.equal(chartIsBlank({ type: "timeline" }), true);
  assert.equal(chartIsBlank(defaultChart("bar", [])), true);
  assert.equal(chartIsBlank({ type: "line", x: "t", y: [] }), false);
  assert.equal(chartIsBlank(null), false);
});

test("formatNumber", () => {
  for (const [v, want] of [[0, "0"], [1234567, "1,234,567"], [1234.56, "1,234.6"], [0.123456, "0.1235"], [-2.5, "-2.5"], [99.999, "100"], [1e21, "1e+21"]]) {
    assert.equal(formatNumber(v, "en-US"), want, String(v));
  }
});

test("formatLength", () => {
  const short = (sec) => "short " + sec;
  for (const [ms, want] of [[50, "short 0.05"], [59900, "short 59.9"], [60000, "1m 0s"], [408000, "6m 48s"], [3599600, "1h 0m"], [7500000, "2h 5m"], [273600000, "3d 4h"]]) {
    assert.equal(formatLength(ms, short), want, String(ms));
  }
});

// The table beside the chart writes its times in UTC.
test("zoneNote", () => {
  assert.equal(zoneNote(360), "The chart's times are local (UTC\u22126); the table's are UTC.");
  assert.equal(zoneNote(-330), "The chart's times are local (UTC+5:30); the table's are UTC.");
  assert.equal(zoneNote(0), "");
});

// A bar grows from zero, which stands where the values put it.
test("barSpan", () => {
  assert.deepEqual(barSpan(5, 0, 10), { left: 0, width: 50 });
  assert.deepEqual(barSpan(-5, -5, 5), { left: 0, width: 50 });
  assert.deepEqual(barSpan(5, -5, 5), { left: 50, width: 50 });
  assert.deepEqual(barSpan(0, 0, 0), { left: 0, width: 0 });
  assert.deepEqual(barSpan(-4, -4, 0), { left: 0, width: 100 });
});
