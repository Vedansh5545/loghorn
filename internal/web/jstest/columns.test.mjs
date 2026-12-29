import test from "node:test";
import assert from "node:assert/strict";
import { fillOn, headings, stableAdaptive, pinAt, removeColumn, unhide, normalizeFav, isModified, appLabel, askedApp, firstChoice, storeEmpty, DEFAULT_FAV, exactRange, nameRow, shareText, canonOp, normFilters, ORIGINAL, isOriginal, pickedPath, fieldBox, listMove, withToggles, canHide, noFormatWhy } from "../static/columns.js";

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

test("appLabel names the selected app", () => {
  assert.equal(appLabel("loghorn"), "loghorn");
  assert.equal(appLabel("*"), "All services");
  assert.equal(appLabel(""), "All services");
});

test("askedApp never sends an unchosen app, which the server reads as default", () => {
  assert.equal(askedApp(""), "*");
  assert.equal(askedApp("*"), "*");
  assert.equal(askedApp("shop"), "shop");
});

test("firstChoice opens the busiest app, else every app of a store with records", () => {
  assert.equal(firstChoice([{ key: "a", count: 1 }, { key: "b", count: 3 }], false), "b");
  assert.equal(firstChoice([], false), "*"); // logs only, opened in Spans
  assert.equal(firstChoice([], true), "");
});

test("storeEmpty takes a count of 0 only from a session without an error", () => {
  assert.equal(storeEmpty({ count: 0 }), true);
  assert.equal(storeEmpty({ count: 0, error: "busy" }), false);
  assert.equal(storeEmpty({ count: 2 }), false);
  assert.equal(storeEmpty(null), false);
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

test("nameRow is the one row the path can hold", () => {
  const name = (values, more) => ({ field: "name", op: "=", values, ...more });
  const other = { field: "a", op: "=", values: ["1"] };
  const row = name(["x"]);
  assert.equal(nameRow([other, row]), row);
  assert.equal(nameRow([row, name(["y"])]), null);
  assert.equal(nameRow([name(["x", "y"])]), null);
  assert.equal(nameRow([name(["x"], { or: [other] })]), null);
  assert.equal(nameRow([name(["x"], { op: "contains" })]), null);
  for (const reserved of ["", "logs", ".", ".."]) assert.equal(nameRow([name([reserved])]), null);
  assert.equal(nameRow([{ field: "name", op: "=" }]), null);
});
test("isModified: reading a URL doesn't modify a favorite", () => {
  // The name row in second place, and what Go leaves out or writes as null.
  const fav = Object.assign(builtin(), {
    filters: [{ field: "a", op: "exists", values: null }, { field: "name", op: "=", values: ["x"], or: null }],
    aggregates: [{ op: "count" }], order: { op: "count" },
  });
  const st = Object.assign(opened(), {
    filters: [{ field: "name", op: "=", values: ["x"] }, { field: "a", op: "exists", values: [] }],
    aggregates: [{ op: "count", field: "" }], order: { op: "count", asc: false },
  });
  assert.equal(isModified(st, fav, defaults), false);
  // Other rows keep their order.
  const two = (a, b) => [a, b].map((v) => ({ field: "a", op: "=", values: [v] }));
  assert.equal(isModified(Object.assign(opened(), { filters: two("1", "2") }), Object.assign(builtin(), { filters: two("2", "1") }), defaults), true);
});

test("DEFAULT_FAV", () => assert.deepEqual(DEFAULT_FAV, { otel: "all_spans", log: "all_logs" }));

test("exactRange takes the result's resolved times", () => {
  const res = { from: "2026-12-08T14:02:00Z", to: "2026-12-08T15:02:00Z" };
  assert.deepEqual(exactRange({ from: "1h", to: "now" }, res, "X"), { from: res.from, to: res.to });
  assert.equal(exactRange({ from: "all" }, res, "X").from, "");
  assert.equal(exactRange({ from: "1h" }, { from: "0001-01-01T00:00:00Z", to: "0001-01-01T00:00:00Z" }, "X").to, "X");
  assert.deepEqual(exactRange({ from: "1h" }, null, "X"), { from: "", to: "X" });
});

test("headings: short and two-part paths show whole", () => {
  assert.deepEqual(headings(["run.id", "a.b.c", "duration_ms", "service.name", "httpRequest.latency"]), {
    "run.id": "run.id", "a.b.c": "a.b.c", duration_ms: "duration_ms", "service.name": "service.name", "httpRequest.latency": "httpRequest.latency",
  });
});
test("headings: a long path keeps its first part and an unambiguous end", () => {
  const h = headings(["cicd.pipeline.run.id", "loghorn.run.id", "http.response.status_code", "db.query.text", "otel.resource.host.name"]);
  assert.deepEqual(Object.values(h), ["cicd…run.id", "loghorn.run.id", "http…status_code", "db.query.text", "host.name"]);
});
test("headings: a heading doesn't depend on unrelated columns", () => {
  assert.equal(headings(["cicd.pipeline.run.id"])["cicd.pipeline.run.id"], "cicd…run.id");
});
test("headings: equal headings show more", () => {
  assert.deepEqual(Object.values(headings(["cicd.pipeline.run.id", "cicd.pipeline.task.run.id"])), ["cicd.pipeline.run.id", "cicd…task.run.id"]);
  assert.deepEqual(Object.values(headings(["loghorn.run.id", "otel.resource.loghorn.run.id"])), ["loghorn.run.id", "otel.resource.loghorn.run.id"]);
});
test("shareText: a group's value as a percentage of the column's total", () => {
  assert.equal(shareText(1, 8), "12.5%");
  assert.equal(shareText(8, 8), "100.0%");
  assert.equal(shareText(0, 8), "0.0%");
  assert.equal(shareText("9007199254740993", 18014398509481986), "50.0%"); // a sum past what JSON holds comes as text
});
test("shareText: a small share isn't shown as none, nor a large one as all", () => {
  assert.equal(shareText(1, 1e6), "<0.1%");
  assert.equal(shareText(999999, 1e6), ">99.9%");
});
test("shareText: nothing without a total or a value", () => {
  for (const [v, total] of [[1, undefined], [1, null], [1, 0], [null, 8], [undefined, 8]]) assert.equal(shareText(v, total), "");
});

test("canonOp reads in and not-in as = and !=", () => {
  assert.equal(canonOp("in"), "=");
  assert.equal(canonOp("not-in"), "!=");
  assert.equal(canonOp("like"), "like");
  assert.equal(canonOp(undefined), undefined);
});

test("normFilters rewrites each filter and alternative in a new array", () => {
  const filters = [
    { field: "a", op: "in", values: ["x", "y"] },
    { field: "b", op: "=", values: ["1"], or: [{ field: "c", op: "not-in", values: ["2"] }] },
    { field: "d", op: "odd" },
  ];
  const before = JSON.stringify(filters);
  const out = normFilters(filters);
  assert.deepEqual(out, [
    { field: "a", op: "=", values: ["x", "y"] },
    { field: "b", op: "=", values: ["1"], or: [{ field: "c", op: "!=", values: ["2"] }] },
    { field: "d", op: "odd" },
  ]);
  assert.equal(JSON.stringify(filters), before);
});

test("normFilters leaves what it can't read, and gives [] for no array", () => {
  for (const v of [undefined, null, "in", { op: "in" }]) assert.deepEqual(normFilters(v), []);
  assert.deepEqual(normFilters([null, 1, { op: "in", or: "x" }]), [null, 1, { op: "=", or: "x" }]);
});

test("isModified: a favorite saved with in is not modified against =", () => {
  const fav = { ...builtin(), filters: [{ field: "name", op: "in", values: ["a"] }, { field: "s", op: "=", values: ["1"], or: [{ field: "t", op: "not-in", values: ["2"] }] }] };
  const st = { ...opened(), filters: [{ field: "name", op: "=", values: ["a"] }, { field: "s", op: "=", values: ["1"], or: [{ field: "t", op: "!=", values: ["2"] }] }] };
  assert.equal(isModified(st, fav, defaults), false);
});

test("pickedPath: raw typed means a log's original line", () => {
  const logs = [{ path: ORIGINAL }, { path: "message" }];
  assert.equal(pickedPath("raw", logs), ORIGINAL);
  assert.equal(pickedPath("message", logs), "message");
  assert.equal(pickedPath("", logs), "");
  assert.equal(pickedPath("raw", [...logs, { path: "raw" }]), "raw");
  assert.equal(pickedPath("raw", [{ path: "name" }]), "raw"); // spans
});

test("isOriginal: a log's field only", () => {
  assert.equal(isOriginal("log", ORIGINAL), true);
  assert.equal(isOriginal("", ORIGINAL), true);
  assert.equal(isOriginal("otel", ORIGINAL), false);
  assert.equal(isOriginal("log", "raw"), false);
});

test("fieldBox: what the Columns tab's checkbox shows", () => {
  const cols = [{ path: "message" }, { path: "module", adaptive: true }];
  const box = (path, over) => fieldBox({ path, cols, pins: ["message", "gone"], hide: ["old"], live: false, ...over });
  assert.deepEqual(box("message"), { checked: true, mark: "pin", tip: "pinned" });
  assert.deepEqual(box("module"), { checked: true, mark: "auto", tip: "adaptive: added automatically" });
  assert.deepEqual(box("gone"), { checked: true, mark: "pin", tip: "pinned, but in none of these results" });
  assert.deepEqual(box("old"), { checked: false, mark: "", tip: "hidden" });
  assert.deepEqual(box("other"), { checked: false, mark: "", tip: "" });
});

test("fieldBox: in Live only its own columns count", () => {
  const box = (path) => fieldBox({ path, cols: [{ path: "a" }], pins: ["b"], hide: ["a", "c"], live: true });
  assert.deepEqual(box("a"), { checked: true, mark: "pin", tip: "a column of the Live view" });
  for (const p of ["b", "c", "d"]) assert.deepEqual(box(p), { checked: false, mark: "", tip: "" });
});

test("listMove: arrows, Home and End, without wrapping", () => {
  assert.equal(listMove("ArrowDown", 0, 3), 1);
  assert.equal(listMove("ArrowDown", 2, 3), 2);
  assert.equal(listMove("ArrowUp", 2, 3), 1);
  assert.equal(listMove("ArrowUp", 0, 3), 0);
  assert.equal(listMove("Home", 2, 3), 0);
  assert.equal(listMove("End", 0, 3), 2);
  assert.equal(listMove("a", 1, 3), -1);
  assert.equal(listMove("ArrowDown", 0, 0), -1);
});

const paths = (cols) => cols.map((c) => c.path);

test("withToggles: a hide and a show count before their answer", () => {
  const cols = [{ path: "a" }, { path: "b" }, { path: "x", adaptive: true }];
  // b and x unchecked, then c and d checked.
  const got = withToggles(cols, new Set(["b", "x", "c", "d"]), ["a", "c", "d"], ["x", "b"]);
  assert.deepEqual(got, [{ path: "a" }, { path: "c" }, { path: "d" }]);
  assert.deepEqual(paths(withToggles(cols, new Set(["c"]), ["a", "b", "c"], [])), ["a", "b", "c", "x"]); // before the adaptive ones
});

test("withToggles: a toggle taken back counts no more", () => {
  const cols = [{ path: "a" }, { path: "x", adaptive: true }];
  assert.deepEqual(withToggles(cols, new Set(["a", "c"]), ["a"], ["c"]), cols);
  assert.deepEqual(withToggles(cols, new Set(["x"]), ["a", "x"], []), [{ path: "a" }, { path: "x" }]); // now a pin
  assert.deepEqual(withToggles(cols, new Set(["a"]), [], []), cols); // Restore defaults
});

test("withToggles: without toggles, absent pins and hidden columns stay as the result has them", () => {
  const cols = [{ path: "a" }];
  assert.deepEqual(withToggles(cols, new Set(), ["a", "gone"], ["a"]), cols);
});

test("noFormatWhy: only a field of the schema can be formatted", () => {
  assert.equal(noFormatWhy({ path: "a" }, true, "shop"), "");
  assert.match(noFormatWhy(undefined, true, "shop"), /^no record of this service holds/);
  assert.match(noFormatWhy(undefined, true, "*"), /^no record holds/);
  assert.match(noFormatWhy(undefined, true, ""), /^no record holds/); // no app chosen yet is All
  assert.match(noFormatWhy(undefined, false, "shop"), /not loaded/);
});

test("canHide: some other column must stay", () => {
  assert.equal(canHide("a", ["a", "b"], ["a", "b"], []), true);
  assert.equal(canHide("a", ["a"], ["a", "gone"], []), false);
  assert.equal(canHide("gone", ["a"], ["a", "gone"], []), true);
  assert.equal(canHide("a", ["a", "b"], ["a"], ["b"]), false); // b's hide failed: still on show, but the next answer drops it
  assert.equal(canHide("a", ["a", "b"], ["b"], ["b"]), true); // a pin wins over hide
});
