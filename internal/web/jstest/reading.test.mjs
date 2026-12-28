import test from "node:test";
import assert from "node:assert/strict";
import { defaultLimit } from "../static/reading.js";

test("the default limit is 2500 for logs in Samples only", () => {
  assert.equal(defaultLimit("samples", "log"), 2500);
  assert.equal(defaultLimit("samples", "otel"), 100);
  for (const v of ["table", "graph", "heatmap", "live"]) assert.equal(defaultLimit(v, "log"), 100);
});
