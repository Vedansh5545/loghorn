import test from "node:test";
import assert from "node:assert/strict";
import { fillOn, stableAdaptive, pinAt, removeColumn, unhide, normalizeFav, isModified, stateKey, legacyStateKey, storedState, DEFAULT_FAV, exactRange, linkWithRange } from "../static/columns.js";

const defaults = { DEFAULT_FROM: "all", DEFAULT_TOP: 10, view: "samples", range: { from: "all", to: "now" } };
// What Go lists for a built-in: zero values arrive as real values.
const builtin = () => ({
  source: "otel",
  sort: { field: "", desc: true },
  range: { from: "all", to: "now" },
  columns: [],
  filters: [],
});
// What applyQuery produces from the opened built-in.
const opened = () => ({
  source: "otel", app: "", search: "", range: { from: "all", to: "now" },
  sort: { field: "", desc: true }, filters: [], columns: [], view: "samples",
  groupBy: [], aggregates: [], plot: { op: "count" }, order: { op: "count" },
  bucket: "auto", chart: "line", top: 10, limit: 0,
});

test("fillOn: unset with no pins is on", () => assert.equal(fillOn({ columns: [] }), true));
test("fillOn: unset with pins is off", () => assert.equal(fillOn({ columns: ["a"] }), false));
test("fillOn: explicit wins", () => {
  assert.equal(fillOn({ columns: ["a"], fill: true }), true);
  assert.equal(fillOn({ columns: [], fill: false }), false);
});

test("stableAdaptive keeps shown order, appends new", () => {
  assert.deepEqual(stableAdaptive(["a", "b", "c"], ["c", "d", "a"]), ["a", "c", "d"]);
});

test("pinAt moves a pin within the pins", () => {
  assert.deepEqual(pinAt(["a", "b", "c"], ["a", "b", "c"], "c", 0), ["c", "a", "b"]);
  assert.deepEqual(pinAt(["a", "b", "c"], ["a", "b", "c"], "a", 1), ["b", "a", "c"]);
});
test("pinAt dropping an adaptive column among adaptive ones goes to the end of the pins", () => {
  assert.deepEqual(pinAt(["a", "b"], ["a", "b"], "x", 5), ["a", "b", "x"]);
  assert.deepEqual(pinAt(["a", "b"], ["a", "b"], "x", Infinity), ["a", "b", "x"]);
  assert.deepEqual(pinAt([], [], "x", Infinity), ["x"]);
});
test("pinAt an adaptive column to index 0 goes to the front of the pins", () => {
  assert.deepEqual(pinAt(["a", "b"], ["a", "b"], "x", 0), ["x", "a", "b"]);
});
test("pinAt keeps absent pins in their relative place", () => {
  // gone is pinned but not shown
  assert.deepEqual(pinAt(["a", "gone", "b"], ["a", "b"], "x", 1), ["a", "gone", "x", "b"]);
  assert.deepEqual(pinAt(["a", "gone", "b"], ["a", "b"], "b", 0), ["b", "a", "gone"]);
});

test("removeColumn unpins and hides a pinned path", () => {
  assert.deepEqual(removeColumn({ columns: ["a", "b"], hide: [] }, "a"), { columns: ["b"], hide: ["a"] });
});
test("removeColumn hides an adaptive path", () => {
  assert.deepEqual(removeColumn({ columns: ["a"], hide: ["z"] }, "x"), { columns: ["a"], hide: ["x", "z"] });
});
test("removeColumn adds no duplicate to hide", () => {
  assert.deepEqual(removeColumn({ columns: [], hide: ["x", "z"] }, "x").hide, ["x", "z"]);
});
test("unhide drops the path", () => assert.deepEqual(unhide(["a", "b"], "a"), ["b"]));

test("normalizeFav applies today's openFavorite rules", () => {
  const n = normalizeFav({ view: "", sort: { field: "", desc: true }, range: { from: "this-run", to: "now" }, columns: ["a"] },
    { view: "table", range: { from: "1h", to: "now" } });
  assert.equal(n.view, "table");
  assert.equal("sort" in n, false);
  assert.deepEqual(n.range, { from: "1h", to: "now" });
  assert.equal(n.fill, false);
  assert.deepEqual(n.hide, []);
});
test("normalizeFav keeps a range of its own", () => {
  const n = normalizeFav({ range: { from: "24h", to: "now" } }, { view: "samples", range: { from: "all", to: "now" } });
  assert.deepEqual(n.range, { from: "24h", to: "now" });
});

test("isModified: a freshly opened built-in is not modified", () => {
  assert.equal(isModified(opened(), builtin(), defaults), false);
});
test("isModified: an old favorite with pins and no fill is not modified when opened", () => {
  const fav = Object.assign(builtin(), { columns: ["a", "b"] });
  const st = Object.assign(opened(), { columns: ["a", "b"] });
  assert.equal(isModified(st, fav, defaults), false);
});
test("isModified: a range change alone is not modified", () => {
  const st = opened();
  st.range = { from: "1h", to: "now" };
  assert.equal(isModified(st, builtin(), defaults), false);
});
test("isModified: a filter edit is modified", () => {
  const st = opened();
  st.filters = [{ field: "a", op: "=", value: "1" }];
  assert.equal(isModified(st, builtin(), defaults), true);
});
test("isModified: a column move is modified", () => {
  const fav = Object.assign(builtin(), { columns: ["a", "b"] });
  const st = Object.assign(opened(), { columns: ["b", "a"] });
  assert.equal(isModified(st, fav, defaults), true);
});
test("isModified: toggling fill is modified", () => {
  const st = Object.assign(opened(), { fill: false });
  assert.equal(isModified(st, builtin(), defaults), true);
});
test("isModified: explicit fill equal to the derived one is not modified", () => {
  const st = Object.assign(opened(), { fill: true, hide: [] });
  assert.equal(isModified(st, builtin(), defaults), false);
});
test("isModified: hide differs is modified", () => {
  assert.equal(isModified(Object.assign(opened(), { hide: ["x"] }), builtin(), defaults), true);
});

test("stateKey names the app, the mode and the source", () => {
  assert.equal(stateKey("shop", "otel", true), "loghorn.state.shop.test.otel");
  assert.equal(stateKey("shop", "otel", false), "loghorn.state.shop.app.otel");
  assert.equal(stateKey("*", "otel", false), "loghorn.state.*.app.otel");
  assert.equal(stateKey("", "log", true), "loghorn.state.default.test.log");
  assert.equal(legacyStateKey("shop", "otel"), "loghorn.state.shop.otel");
  assert.equal(legacyStateKey("", "log"), "loghorn.state.default.log");
});

test("storedState falls back to the old key in app mode only", () => {
  const store = (o) => (k) => (k in o ? o[k] : null);
  const old = store({ "loghorn.state.shop.otel": "old" });
  assert.equal(storedState(old, "shop", "otel", false), "old");
  assert.equal(storedState(old, "shop", "otel", true), null);
  const both = store({ "loghorn.state.shop.otel": "old", "loghorn.state.shop.app.otel": "new", "loghorn.state.shop.test.otel": "t" });
  assert.equal(storedState(both, "shop", "otel", false), "new");
  assert.equal(storedState(both, "shop", "otel", true), "t");
});
test("DEFAULT_FAV", () => assert.deepEqual(DEFAULT_FAV, { otel: "all_spans", log: "all_logs" }));

test("exactRange takes the result's resolved times", () => {
  const res = { from: "2026-12-08T14:02:00Z", to: "2026-12-08T15:02:00Z" };
  assert.deepEqual(exactRange({ from: "1h", to: "now" }, res, "X"), { from: res.from, to: res.to });
  assert.equal(exactRange({ from: "all" }, res, "X").from, "");
  assert.equal(exactRange({ from: "1h" }, { from: "0001-01-01T00:00:00Z", to: "0001-01-01T00:00:00Z" }, "X").to, "X");
  assert.deepEqual(exactRange({ from: "1h" }, null, "X"), { from: "", to: "X" });
});

test("linkWithRange replaces the range and keeps other parameters", () => {
  const href = "http://h/?app=shop&q=%7B%22range%22%3A%7B%22from%22%3A%221h%22%7D%7D&env=dev%2Fapp";
  const u = new URL(linkWithRange(href, { from: "a", to: "b" }));
  assert.equal(u.searchParams.get("app"), "shop");
  assert.equal(u.searchParams.get("env"), "dev/app");
  assert.deepEqual(JSON.parse(u.searchParams.get("q")).range, { from: "a", to: "b" });
  assert.deepEqual(JSON.parse(new URL(linkWithRange("http://h/?app=x", { from: "a", to: "b" })).searchParams.get("q")), { range: { from: "a", to: "b" } });
});
