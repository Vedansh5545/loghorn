import test from "node:test";
import assert from "node:assert/strict";
import { chartFromQ, sqlFromQ } from "../static/viewstate.js";
import { xTicks } from "../static/graph.js";
import { barSpan, columnChoices, defaultChart, formatLength, formatNumber, zoneNote } from "../static/sqlchart.js";

const cols = [["minute", "TIMESTAMPTZ"], ["svc", "VARCHAR"], ["n", "BIGINT"], ["p95", "DOUBLE"], ["ended", "TIMESTAMPTZ"], ["tags", "VARCHAR[]"]]
  .map(([name, type]) => ({ name, type }));

test("chartFromQ keeps only what the type takes", () => {
  assert.deepEqual(chartFromQ({ type: "line", x: "t", y: ["n", 3, "n", "k"], series: "", label: "l" }), { type: "line", x: "t", y: ["n", "k"] });
  assert.deepEqual(chartFromQ({ type: "bar", x: "t", y: "n", series: "s" }), { type: "bar", x: "t", y: [], series: "s" });
  assert.deepEqual(chartFromQ({ type: "timeline", label: "l", start: "a", x: "t" }), { type: "timeline", label: "l", start: "a" });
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
