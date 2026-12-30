import test from "node:test";
import assert from "node:assert/strict";
import { KEYS, lastPlace, lastUsed } from "../static/lastused.js";

// store is a Storage-like object over a Map.
const store = (entries = {}) => {
  const m = new Map(Object.entries(entries));
  return { m, getItem: (k) => (m.has(k) ? m.get(k) : null), setItem: (k, v) => void m.set(k, String(v)) };
};
const broken = {
  getItem() { throw new Error("blocked"); },
  setItem() { throw new Error("full"); },
};

test("get: the tab's value wins, the browser's fills in, else null", () => {
  const last = lastUsed(store({ a: "tab" }), store({ a: "browser", b: "browser" }));
  assert.equal(last.get("a"), "tab");
  assert.equal(last.get("b"), "browser");
  assert.equal(last.get("c"), null);
});

test("an empty value of the tab's is a value", () => {
  assert.equal(lastUsed(store({ a: "" }), store({ a: "browser" })).get("a"), "");
});

test("set writes both; another tab's write doesn't reach this one", () => {
  const browser = store();
  const one = store();
  lastUsed(one, browser).set("a", "1");
  assert.deepEqual([one.m.get("a"), browser.m.get("a")], ["1", "1"]);
  lastUsed(store(), browser).set("a", "2");
  assert.equal(lastUsed(one, browser).get("a"), "1");
  assert.equal(lastUsed(store(), browser).get("a"), "2");
});

test("a store that throws or is null is skipped", () => {
  for (const bad of [broken, null]) {
    const good = store({ a: "1" });
    for (const last of [lastUsed(bad, good), lastUsed(good, bad)]) {
      assert.equal(last.get("a"), "1");
      last.set("b", "2");
      assert.equal(good.m.get("b"), "2");
    }
    const none = lastUsed(bad, bad);
    none.set("a", "1");
    assert.equal(none.get("a"), null);
  }
});

test("KEYS name the app, the mode and the source", () => {
  assert.equal(KEYS.place, "loghorn.last");
  assert.equal(KEYS.env("shop", false), "loghorn.env.shop.app");
  assert.equal(KEYS.env("shop", true), "loghorn.env.shop.test");
  assert.equal(KEYS.state("shop", "otel", true), "loghorn.state.shop.test.otel");
  assert.equal(KEYS.state("shop", "otel", false), "loghorn.state.shop.app.otel");
  assert.equal(KEYS.state("*", "otel", false), "loghorn.state.*.app.otel");
  assert.equal(KEYS.state("", "log", true), "loghorn.state.default.test.log");
});

test("no two apps, modes or sources share a key", () => {
  const keys = [KEYS.place];
  for (const app of ["a", "a.app", "a.test", "a.app.otel", "a.test.log"]) {
    for (const tests of [false, true]) {
      keys.push(KEYS.env(app, tests));
      for (const source of ["otel", "log"]) keys.push(KEYS.state(app, source, tests));
    }
  }
  assert.equal(new Set(keys).size, keys.length);
});

test("lastPlace reads the place, with defaults for what is missing or unreadable", () => {
  const read = (text) => lastPlace(lastUsed(store(text === undefined ? {} : { [KEYS.place]: text }), null));
  const none = { app: "", tests: false, source: "otel" };
  assert.deepEqual(read(JSON.stringify({ app: "shop", tests: true, source: "log" })), { app: "shop", tests: true, source: "log" });
  assert.deepEqual(read(JSON.stringify({ app: "shop", tests: "x", source: "x" })), { app: "shop", tests: false, source: "otel" });
  for (const text of [undefined, "", "{", "null", "[]", "3", '{"app":3}']) assert.deepEqual(read(text), none, String(text));
});
