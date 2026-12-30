import test from "node:test";
import assert from "node:assert/strict";
import { tabWidths } from "../static/widths.js";

// store is a Storage-like object over a Map.
const store = (entries = {}) => {
  const m = new Map(Object.entries(entries));
  return { m, getItem: (k) => (m.has(k) ? m.get(k) : null), setItem: (k, v) => void m.set(k, String(v)) };
};
const broken = {
  getItem() { throw new Error("blocked"); },
  setItem() { throw new Error("full"); },
};

test("a width is kept by source", () => {
  const w = tabWidths(store());
  w.set("log", "message", 300);
  assert.deepEqual(w.all("log"), { message: 300 });
  assert.deepEqual(w.all("otel"), {});
});

test("another reader of the same store reads the same widths", () => {
  const s = store();
  tabWidths(s).set("log", "message", 300);
  assert.deepEqual(tabWidths(s).all("log"), { message: 300 });
  assert.ok(s.m.has("loghorn.widths.log"));
});

test("a width of 0 removes the entry", () => {
  const s = store();
  const w = tabWidths(s);
  w.set("log", "a", 100);
  w.set("log", "b", 200);
  w.set("log", "a", 0);
  assert.deepEqual(w.all("log"), { b: 200 });
  assert.deepEqual(tabWidths(s).all("log"), { b: 200 });
});

test("all answers a copy", () => {
  const w = tabWidths(store());
  w.all("log").a = 1;
  assert.deepEqual(w.all("log"), {});
});

test("without a store, or with one that throws, widths still work", () => {
  for (const s of [null, broken]) {
    const w = tabWidths(s);
    w.set("log", "message", 300);
    assert.deepEqual(w.all("log"), { message: 300 });
  }
});

test("a store that can't be written doesn't undo a width set", () => {
  const s = store({ "loghorn.widths.log": '{"a":100}' });
  s.setItem = broken.setItem;
  const w = tabWidths(s);
  w.set("log", "a", 0);
  w.set("log", "b", 200);
  assert.deepEqual(w.all("log"), { b: 200 });
});

test("stored text that isn't widths is ignored", () => {
  for (const [text, want] of [
    ["nonsense", {}],
    ["[]", {}],
    ["[100]", {}],
    ["null", {}],
    ["7", {}],
    ['{"a":"x","b":-5,"c":null,"d":120}', { d: 120 }],
  ]) {
    assert.deepEqual(tabWidths(store({ "loghorn.widths.log": text })).all("log"), want, text);
  }
});

test("a path named __proto__ changes no other object", () => {
  const s = store();
  const w = tabWidths(s);
  w.set("log", "__proto__", 120);
  const got = tabWidths(s).all("log");
  assert.equal(Object.getPrototypeOf(got), Object.prototype);
  assert.equal(({}).polluted, undefined);
  for (const [path, px] of Object.entries(got)) assert.deepEqual([path, px], ["__proto__", 120]);
});
