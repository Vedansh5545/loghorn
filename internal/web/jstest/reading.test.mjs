import test from "node:test";
import assert from "node:assert/strict";
import { defaultLimit, isReading, olderRequest, orderChoices, shownRequest } from "../static/reading.js";

test("the default limit is 2500 for logs in Samples only", () => {
  assert.equal(defaultLimit("samples", "log"), 2500);
  assert.equal(defaultLimit("samples", "otel"), 100);
  for (const v of ["table", "graph", "heatmap", "live"]) assert.equal(defaultLimit(v, "log"), 100);
});

test("only Samples of logs with no sort chosen is in reading order", () => {
  const unset = { field: "", desc: true };
  assert.equal(isReading("samples", "log", unset), true);
  assert.equal(isReading("samples", "otel", unset), false);
  for (const v of ["table", "graph", "heatmap", "live", "trace", "aggregate"]) assert.equal(isReading(v, "log", unset), false);
  assert.equal(isReading("samples", "log", { field: "timestamp", desc: true }), false);
  assert.equal(isReading("samples", "log", { field: "timestamp", desc: false }), false);
});

test("ORDER offers three time orders for logs in Samples only", () => {
  assert.deepEqual(orderChoices("samples", "log"), [
    { value: "latest", label: "latest, reading down", sort: { field: "", desc: true } },
    { value: "newest", label: "newest first", sort: { field: "timestamp", desc: true } },
    { value: "oldest", label: "oldest first", sort: { field: "timestamp", desc: false } },
  ]);
  assert.deepEqual(orderChoices("samples", "otel"), []);
  assert.deepEqual(orderChoices("heatmap", "log"), []);
});

test("older rows are asked for from the oldest one, up to 10,000 in all", () => {
  const rows = [{ seq: 3 }, { seq: 4 }, { seq: 9 }]; // oldest first
  assert.deepEqual(olderRequest({ remaining: 50 }, rows, 2500), { cursor: { seq: 3 }, limit: 2500 });
  assert.equal(olderRequest({ remaining: 0 }, rows, 2500), null);
  const many = Array.from({ length: 9000 }, (_, i) => ({ seq: i + 1 }));
  assert.deepEqual(olderRequest({ remaining: 50 }, many, 2500), { cursor: { seq: 1 }, limit: 1000 });
  assert.equal(olderRequest({ remaining: 50 }, many.concat(many).slice(0, 10000), 2500), null);
});

test("the rows on show are asked for from the newest one, itself included", () => {
  const rows = [{ seq: 3 }, { seq: 4 }, { seq: 9 }];
  assert.deepEqual(shownRequest(rows), { cursor: { seq: 9, include: true }, limit: 3 });
});
