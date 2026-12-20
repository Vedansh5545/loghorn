import test from "node:test";
import assert from "node:assert/strict";
import { MAX_IDS, parseIds, normTrace, normAgg, legacyView, seedTrace, splitSections, sectionScales } from "../static/viewstate.js";

test("MAX_IDS", () => assert.equal(MAX_IDS, 20));

test("parseIds", () => {
  assert.deepEqual(parseIds(" 4BF9, 4bf9 \n81c2,,"), ["4BF9", "81c2"]);
  assert.deepEqual(parseIds(["a b", "c"]), ["a", "b", "c"]);
  assert.deepEqual(parseIds(""), []);
  assert.deepEqual(parseIds("projects/x/traces/AB,ab"), ["projects/x/traces/AB", "ab"]);
});

test("normTrace and normAgg", () => {
  assert.deepEqual(normTrace({ ids: ["a", "b"], op: "=" }), { ids: ["a", "b"], op: "in" });
  assert.deepEqual(normTrace({ ids: ["a"], op: "in" }), { ids: ["a"], op: "in" });
  assert.deepEqual(normTrace(null), { ids: [], op: "=" });
  assert.deepEqual(normTrace("x"), { ids: [], op: "=" });
  assert.deepEqual(normAgg({ name: "GET /x", app: "" }), { name: "GET /x", app: "*", ids: [], op: "=" });
  assert.deepEqual(normAgg(undefined), { name: "", app: "*", ids: [], op: "=" });
});

test("legacyView", () => {
  assert.deepEqual(legacyView(new URLSearchParams("trace=abc&span=s1&focus=f")),
    { view: "trace", trace: { ids: ["abc"], op: "=" }, span: "s1", focus: "f" });
  assert.deepEqual(legacyView(new URLSearchParams("agg=GET%20%2Fx&aggsvc=api")),
    { view: "aggregate", agg: { name: "GET /x", app: "api", ids: [], op: "=" } });
  assert.equal(legacyView(new URLSearchParams("agg=x&aggapp=a&aggsvc=b")).agg.app, "a");
  assert.equal(legacyView(new URLSearchParams("agg=x")).agg.app, "*");
  assert.equal(legacyView(new URLSearchParams("")), null);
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
