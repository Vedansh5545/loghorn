import test from "node:test";
import assert from "node:assert/strict";
import { carryValues, filterWords, opLabel, takesMany, withPending } from "../static/filterrow.js";

const TYPES = ["string", "int", "float", "duration", "bool", "timestamp", "json"];

// Go's query.MultiValue has the same table (TestMultiValue).
test("takesMany is query.MultiValue", () => {
  for (const type of TYPES) {
    const one = type === "bool" || type === "timestamp";
    for (const op of ["=", "!="]) assert.equal(takesMany(type, op), !one, type + " " + op);
    for (const op of ["contains", "not-contains", "starts-with", "like", "not-like"]) assert.equal(takesMany(type, op), true, type + " " + op);
    for (const op of ["<", "<=", ">", ">=", "regex", "empty", "not-empty", ""]) assert.equal(takesMany(type, op), false, type + " " + op);
  }
});

test("opLabel reads with spaces", () => {
  assert.equal(opLabel("starts-with"), "starts with");
  assert.equal(opLabel("not-like"), "not like");
  assert.equal(opLabel("!="), "!=");
});

test("withPending adds the text exactly as typed", () => {
  const tags = ["a"];
  assert.deepEqual(withPending(tags, " b, c "), ["a", " b, c "]);
  assert.deepEqual(withPending(tags, " "), ["a", " "]);
  assert.deepEqual(withPending(tags, "a"), ["a"]);
  assert.deepEqual(withPending(tags, ""), ["a"]);
  assert.deepEqual(tags, ["a"]);
});

test("carryValues keeps the value when the operator changes", () => {
  assert.deepEqual(carryValues([], "x", true), { tags: ["x"], value: "" });
  assert.deepEqual(carryValues([], "", true), { tags: [], value: "" });
  assert.deepEqual(carryValues(["x", "y"], "", false), { tags: [], value: "x" });
  assert.deepEqual(carryValues([], "", false), { tags: [], value: "" });
});

test("filterWords is one filter as text, without its alternatives", () => {
  assert.equal(filterWords({ field: "a", op: "not-contains", values: ["x", "y"], or: [{ field: "b", op: "=", values: ["1"] }] }), "a not contains x, y");
  assert.equal(filterWords({ field: "a", op: "not-empty", values: [] }), "a not empty");
  assert.equal(filterWords({ field: "a", op: "not-empty" }), "a not empty");
});
