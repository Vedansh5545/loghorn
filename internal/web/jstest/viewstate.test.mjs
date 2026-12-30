import test from "node:test";
import assert from "node:assert/strict";
import { MAX_IDS, badPrefix, parseIds, normTrace, seedTrace, splitSections, sectionScales, sqlFromQ, mayRunSQL, ranSQLState } from "../static/viewstate.js";

test("MAX_IDS", () => assert.equal(MAX_IDS, 20));

test("parseIds", () => {
  assert.deepEqual(parseIds(" 4BF9, 4bf9 \n81c2,,"), ["4BF9", "81c2"]);
  assert.deepEqual(parseIds(["a b", "c"]), ["a", "b", "c"]);
  assert.deepEqual(parseIds(""), []);
  assert.deepEqual(parseIds("projects/x/traces/AB,ab"), ["projects/x/traces/AB", "ab"]);
});

test("starts with keeps its op and badPrefix checks the digits", () => {
  assert.deepEqual(normTrace({ ids: ["4bf9a1"], op: "starts" }), { ids: ["4bf9a1"], op: "starts" });
  assert.deepEqual(normTrace({ ids: ["4bf9a1", "aabbcc"], op: "starts" }), { ids: ["4bf9a1", "aabbcc"], op: "starts" });
  assert.equal(badPrefix("4BF9A1"), "");
  assert.equal(badPrefix("4bf9a1c2d3e4f5a6b7c8d9e0f1a2b3c4"), "");
  assert.equal(badPrefix("projects/x/traces/4BF9A1"), "");
  assert.notEqual(badPrefix("projects/x/traces/4bf9"), "");
  assert.notEqual(badPrefix("4bf9"), "");
  assert.notEqual(badPrefix("zzzzzz"), "");
  assert.notEqual(badPrefix(""), "");
});

test("normTrace", () => {
  assert.deepEqual(normTrace({ ids: ["a", "b"], op: "=" }), { ids: ["a", "b"], op: "in" });
  assert.deepEqual(normTrace({ ids: ["a"], op: "in" }), { ids: ["a"], op: "in" });
  assert.deepEqual(normTrace(null), { ids: [], op: "=" });
  assert.deepEqual(normTrace("x"), { ids: [], op: "=" });
});

test("seedTrace", () => {
  assert.deepEqual(seedTrace([{ field: "app", op: "=", values: ["x"] }, { field: "trace_id", op: "in", values: ["a", "b"] }]), { ids: ["a", "b"], op: "in" });
  assert.deepEqual(seedTrace([{ field: "trace_id", op: "!=", values: ["a"] }]), { ids: [], op: "=" });
  assert.deepEqual(seedTrace([]), { ids: [], op: "=" });
});

const n = (id, depth, kind, startMs, durationMs) => ({ id, depth, kind, startMs, durationMs });

test("splitSections", () => {
  const data = { traceId: "t", nodes: [n("a", 0, "span", 0, 100), n("a1", 1, "span", 10, 20), n("b", 0, "span", 340, 60), n("b1", 1, "span", 350, 10)] };
  const s = splitSections(data);
  assert.equal(s.length, 2);
  assert.deepEqual(s[0].nodeIds, ["a", "a1"]);
  assert.equal(s[1].offsetMs, 340);
  assert.equal(s[1].t0, 340);
  assert.equal(s[1].t1, 400);
  assert.equal(s[1].index, 1);
  assert.equal(s[0].traceId, "t");
  assert.equal(s[1].rootId, "b");

  const withLog = splitSections({ traceId: "t", nodes: [n("a", 0, "span", 0, 100), n("l", 0, "log", 50, 0), n("b", 0, "span", 340, 60)] });
  assert.deepEqual(withLog[0].nodeIds, ["a", "l"]);
  assert.equal(withLog.length, 2);

  const miss = splitSections({ traceId: "t", nodes: [n("m", 0, "missing", 0, 0), n("c1", 1, "span", 5, 5), n("c2", 1, "span", 20, 5)] });
  assert.equal(miss.length, 1);
  assert.equal(miss[0].t1, 25);

  const logs = splitSections({ traceId: "t", nodes: [n("l1", 0, "log", 1, 0), n("l2", 0, "log", 9, 0)] });
  assert.equal(logs.length, 1);
  assert.deepEqual(logs[0].nodeIds, ["l1", "l2"]);

  assert.deepEqual(splitSections({ traceId: "t", nodes: [] }), []);
});

test("splitSections places top-level leaves by time", () => {
  // A late log joins the second root's section; the first keeps its length.
  const late = splitSections({ traceId: "t", nodes: [n("a", 0, "span", 0, 100), n("b", 0, "span", 340, 60), n("l", 0, "log", 390, 0)] });
  assert.deepEqual(late.map((s) => s.nodeIds), [["a"], ["b", "l"]]);
  assert.equal(late[0].t1, 100);
  assert.equal(late[1].t1, 400);
  assert.deepEqual(sectionScales(late, "same"), [100, 100]);

  // A log before every root, and one with no time, join the first section;
  // offsets still count from the first root's start.
  const early = splitSections({ traceId: "t", nodes: [n("l0", 0, "log", 2, 0), n("a", 0, "span", 10, 90), n("b", 0, "span", 340, 60), { id: "u", depth: 0, kind: "log" }] });
  assert.deepEqual(early.map((s) => s.nodeIds), [["a", "l0", "u"], ["b"]]);
  assert.equal(early[0].offsetMs, 0);
  assert.equal(early[1].offsetMs, 330);
  assert.equal(early[0].t0, 0); // the untimed log reads as 0, as drawn

  // A leaf exactly at a root's start joins that root; roots out of order
  // still pick the latest one at or before the leaf.
  const tie = splitSections({ traceId: "t", nodes: [n("b", 0, "span", 340, 60), n("a", 0, "span", 0, 100), n("l", 0, "log", 340, 0), n("m", 0, "log", 50, 0)] });
  assert.deepEqual(tie.map((s) => s.nodeIds), [["b", "l"], ["a", "m"]]);
  assert.equal(tie[0].offsetMs, 340);
  assert.equal(tie[1].offsetMs, 0);
});

test("sectionScales", () => {
  const secs = [{ t0: 0, t1: 100 }, { t0: 340, t1: 400 }];
  assert.deepEqual(sectionScales(secs, "same"), [100, 100]);
  assert.deepEqual(sectionScales(secs, "fill"), [100, 60]);
  const zero = [{ t0: 5, t1: 5 }, { t0: 9, t1: 9 }];
  assert.deepEqual(sectionScales(zero, "same"), [0.001, 0.001]);
  assert.deepEqual(sectionScales(zero, "fill"), [0.001, 0.001]);
  const mix = [{ t0: 0, t1: 0 }, { t0: 0, t1: 50 }];
  assert.deepEqual(sectionScales(mix, "fill"), [0.001, 50]);
  assert.deepEqual(sectionScales(mix, "same"), [50, 50]);
});

test("sqlFromQ", () => {
  assert.deepEqual(sqlFromQ({ text: "SELECT 1", title: "one", base: "dev", chart: {} }), { text: "SELECT 1", title: "one", base: "dev" });
  assert.deepEqual(sqlFromQ({ text: "SELECT 1", title: 3, base: null }), { text: "SELECT 1" });
  for (const bad of [undefined, null, "SELECT 1", [], {}, { text: 1 }, { text: "" }, { text: " \n" }]) {
    assert.equal(sqlFromQ(bad), null, JSON.stringify(bad));
  }
});

// A link never runs SQL by itself: only the exact text that this history entry ran.
test("mayRunSQL", () => {
  const sql = { text: "SELECT 1", title: "", base: "" };
  assert.equal(mayRunSQL({ ranSQL: "SELECT 1" }, sql), true);
  assert.equal(mayRunSQL({ ranSQL: "SELECT 1" }, { ...sql, title: "renamed" }), true);
  assert.equal(mayRunSQL({ ranSQL: "SELECT 1 " }, sql), false);
  for (const other of [null, undefined, "SELECT 1", {}, { ranSQL: true }, { traceFocus: true }]) {
    assert.equal(mayRunSQL(other, sql), false, JSON.stringify(other));
  }
  assert.equal(mayRunSQL({ ranSQL: "" }, { text: "" }), false);
  assert.equal(mayRunSQL({}, null), false);
});

test("ranSQLState", () => {
  const was = { traceFocus: true, ranSQL: "old" };
  assert.deepEqual(ranSQLState(was, { text: "SELECT 1" }), { traceFocus: true, ranSQL: "SELECT 1" });
  assert.equal(was.ranSQL, "old");
  assert.deepEqual(ranSQLState(null, { text: "SELECT 1" }), { ranSQL: "SELECT 1" });
  assert.deepEqual(ranSQLState("x", { text: "SELECT 1" }), { ranSQL: "SELECT 1" });
});
