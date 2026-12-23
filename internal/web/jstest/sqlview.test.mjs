// Tests of the SQL view's page wiring over a stand-in for the DOM. Run by
// TestColumnsJS (go test ./internal/web/), or: node --test internal/web/jstest/
import test from "node:test";
import assert from "node:assert/strict";

const nodes = new Map();
const node = () => ({
  value: "", textContent: "", hidden: true, id: "", children: [],
  addEventListener() {}, append() {}, contains: () => false, replaceChildren() {}, replaceWith() {},
  setAttribute() {}, dataset: {}, style: {}, classList: { add() {}, remove() {}, toggle() {} },
});
globalThis.document = {
  activeElement: null,
  createElement: node,
  getElementById: (id) => nodes.get(id) || nodes.set(id, node()).get(id),
};

const { initSQLView, showSQL } = await import("../static/sqlview.js");

test("a failed query takes away an older banner, and shows its own error", async () => {
  let banner = "an older error";
  initSQLView({
    api: async () => { throw new Error("no such column"); },
    el: node, clearError: () => { banner = ""; },
    onEdit() {}, onChart() {}, onFilled() {}, apply() {}, openView() {}, formatDuration: String,
  });
  await showSQL({ text: "SELECT x" }, { tests: false, run: true });
  assert.equal(banner, "");
  assert.equal(nodes.get("sql-error").textContent, "no such column");
  assert.equal(nodes.get("sql-error").hidden, false);
});
