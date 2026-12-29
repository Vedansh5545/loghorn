import test from "node:test";
import assert from "node:assert/strict";
import { liveStart, pageQuery, pinEdit, splitColumns } from "../static/columns.js";
import { columnChars } from "../static/livelayout.js";
import { formatPageURL, parsePageURL } from "../static/pageurl.js";

const samples = { columns: ["a", "b"], hide: ["c"], fill: true };

test("a column edit in Live changes Live's list alone", () => {
  const state = { ...samples, view: "live", liveColumns: ["a"] };
  Object.assign(state, pinEdit(state, ["x", "a"], ["b"]));
  assert.deepEqual(state, { ...samples, view: "live", liveColumns: ["x", "a"] });
});

test("a column edit elsewhere pins, writes fill, and leaves Live's list", () => {
  const state = { columns: [], hide: ["c"], view: "samples", liveColumns: ["a"] };
  Object.assign(state, pinEdit(state, ["x"], []));
  assert.deepEqual(state, { columns: ["x"], hide: [], fill: true, view: "samples", liveColumns: ["a"] });
  Object.assign(state, pinEdit(state, ["y"]));
  assert.deepEqual(state.hide, []);
});

test("pageQuery holds the columns of the view on show", () => {
  const state = { ...samples, liveColumns: ["x"], search: "s" };
  assert.deepEqual(pageQuery({ ...state, view: "live" }), { view: "live", search: "s", columns: ["x"], hide: [], fill: false });
  assert.deepEqual(pageQuery({ ...state, view: "table" }), { view: "table", search: "s", ...samples });
});

test("a Live page URL round-trips liveColumns and leaves Samples' columns", () => {
  for (const source of ["otel", "log"]) {
    for (const liveColumns of [["timestamp", "module"], ["timestamp", "severity_text", "message"], ["timestamp", "name", "duration_ms", "service.name"]]) {
      const state = { source, app: "web", range: { from: "1h", to: "now" }, view: "live", filters: [], limit: 7, ...samples, liveColumns };
      const url = formatPageURL({ app: "web", query: pageQuery(state) });
      const { page, errors } = parsePageURL(...url.split(/(?=\?)/));
      assert.deepEqual(errors, []);
      assert.equal(page.query.view, "live");
      assert.equal(page.query.limit, 7);
      assert.deepEqual(page.query.range, state.range);
      assert.deepEqual(splitColumns(page.query, "live", state), { ...samples, liveColumns });
      // With nothing kept (another browser), Samples is at its default.
      assert.deepEqual(splitColumns(page.query, "live", null), { columns: [], hide: [], fill: undefined, liveColumns });
    }
  }
});

test("splitColumns: another view's query keeps Live's list", () => {
  const q = { columns: ["n"], hide: [], fill: false };
  assert.deepEqual(splitColumns(q, "samples", { ...samples, liveColumns: ["x"] }), { ...q, liveColumns: ["x"] });
  assert.deepEqual(splitColumns(q, "samples", null), { ...q, liveColumns: null });
});

test("splitColumns: a remembered query holds both lists", () => {
  const q = { ...samples, view: "live", liveColumns: ["x"] };
  assert.deepEqual(splitColumns(q, "live", { columns: ["z"], hide: [], liveColumns: ["z"] }), { ...samples, liveColumns: ["x"] });
  assert.deepEqual(splitColumns({ ...q, liveColumns: null }, "live", null), { ...samples, liveColumns: null });
});

test("splitColumns: what isn't a list of columns is none", () => {
  assert.deepEqual(splitColumns({ columns: 3, hide: "x", liveColumns: "y" }, "live", null),
    { columns: [], hide: [], fill: undefined, liveColumns: null });
  assert.deepEqual(splitColumns({ columns: [] }, "live", { ...samples, liveColumns: ["x"] }), { ...samples, liveColumns: null });
});

test("Live starts with the columns on show, else the pins, else the default", () => {
  assert.deepEqual(liveStart(["s"], ["p"], ["d"]), ["s"]);
  assert.deepEqual(liveStart([], ["p"], ["d"]), ["p"]);
  assert.deepEqual(liveStart([], [], ["d"]), ["d"]);
});

test("columnChars depends on the column alone and holds its heading", () => {
  assert.ok(columnChars({ path: "timestamp", visualizer: "local-time" }, "timestamp") >= "2026-01-02 03:04:05.678".length);
  assert.ok(columnChars({ path: "message", type: "string" }, "message") > columnChars({ path: "module", type: "string" }, "module"));
  assert.ok(columnChars({ path: "n", type: "int", visualizer: "number" }, "a.rather.long.heading") >= "a.rather.long.heading".length);
});
