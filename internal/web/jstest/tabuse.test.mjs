import test from "node:test";
import assert from "node:assert/strict";
import { makeTabUse } from "../static/tabuse.js";

let clock = 0;

// tabs makes n tabs sharing a channel, each with a count of onLost calls.
function tabs(n) {
  const chans = Array.from({ length: n }, () => ({ onmessage: null }));
  return chans.map((c) => {
    c.postMessage = (data) => chans.forEach((o) => o !== c && o.onmessage && o.onmessage({ data }));
    const t = { lost: 0 };
    return Object.assign(t, makeTabUse(c, () => t.lost++, null, () => ++clock));
  });
}

test("a visible tab holds the stream, used or not", () => {
  const [a] = tabs(1);
  assert.equal(a.holds(false), true);
  assert.equal(a.holds(true), false);
});
test("only the last used tab holds it while hidden", () => {
  const [a, b] = tabs(2);
  a.use();
  assert.equal(a.holds(true), true);
  b.use();
  assert.equal(a.lost, 1);
  assert.equal(a.holds(true), false);
  assert.equal(b.holds(true), true);
});
test("a reload keeps the tab's use, and another tab's use ends it", () => {
  const kept = new Map();
  const store = { getItem: (k) => kept.get(k) ?? null, setItem: (k, v) => kept.set(k, v) };
  const chan = { postMessage() {} };
  const before = makeTabUse(chan, () => {}, store, () => 7);
  assert.equal(before.holds(true), false);
  before.use();
  const after = makeTabUse(chan, () => {}, store);
  assert.equal(after.holds(true), true);
  assert.equal(after.at(), 7);
  chan.onmessage();
  assert.equal(makeTabUse(chan, () => {}, store).holds(true), false);
});
test("a store that is refused or unreadable is no use", () => {
  const refuse = () => {
    throw new Error("denied");
  };
  for (const store of [{ getItem: refuse, setItem: refuse }, { getItem: () => "{", setItem: refuse }]) {
    const a = makeTabUse({ postMessage() {} }, () => {}, store);
    assert.equal(a.at(), 0);
    a.use();
    assert.equal(a.holds(true), true);
  }
});
test("the last used tab has the latest at, and a tab never used has 0", () => {
  const [a, b, c] = tabs(3);
  a.use();
  b.use();
  assert.ok(b.at() > a.at());
  a.use();
  assert.ok(a.at() > b.at());
  const at = a.at();
  a.use(); // a tab of another browser may have been used since
  assert.ok(a.at() > at);
  assert.equal(c.at(), 0);
});
test("without a channel a hidden tab never holds it", () => {
  const a = makeTabUse(null, () => {});
  a.use();
  assert.equal(a.holds(true), false);
  assert.equal(a.holds(false), true);
});
