import test from "node:test";
import assert from "node:assert/strict";
import { ROW_H, OVERSCAN, maxTop, visibleOf, windowOf, atBottom, scrollFor } from "../static/livelayout.js";

const VIEW = ROW_H * 20; // 20 rows fit
const N = 50000;
const END = N * ROW_H - VIEW;

test("constants", () => {
  assert.equal(ROW_H, 22);
  assert.equal(OVERSCAN, 10);
});

test("maxTop", () => {
  assert.equal(maxTop(VIEW, N), END);
  assert.equal(maxTop(VIEW, 20), 0);
  assert.equal(maxTop(VIEW, 3), 0);
  assert.equal(maxTop(VIEW, 0), 0);
});

test("visibleOf counts a row that shows in part, last included", () => {
  assert.deepEqual(visibleOf(0, VIEW, N), { first: 0, last: 19 });
  assert.deepEqual(visibleOf(1, VIEW, N), { first: 0, last: 20 });
  assert.deepEqual(visibleOf(ROW_H * 100, VIEW, N), { first: 100, last: 119 });
  assert.deepEqual(visibleOf(END, VIEW, N), { first: N - 20, last: N - 1 });
  assert.deepEqual(visibleOf(0, VIEW, 5), { first: 0, last: 4 });
  assert.deepEqual(visibleOf(0, VIEW, 0), { first: 0, last: -1 });
});

test("windowOf at the top, middle and end", () => {
  assert.deepEqual(windowOf(0, VIEW, N), { first: 0, last: 29 });
  assert.deepEqual(windowOf(ROW_H * 1000, VIEW, N), { first: 990, last: 1029 });
  assert.deepEqual(windowOf(ROW_H * 1000 + 5.5, VIEW, N), { first: 990, last: 1030 });
  assert.deepEqual(windowOf(END, VIEW, N), { first: N - 30, last: N - 1 });
});

test("windowOf with fewer rows than fit, and with none", () => {
  assert.deepEqual(windowOf(0, VIEW, 5), { first: 0, last: 4 });
  assert.deepEqual(windowOf(0, VIEW, 0), { first: 0, last: -1 });
});

test("windowOf with a scrollTop outside the list stays inside it", () => {
  assert.deepEqual(windowOf(-300, VIEW, N), { first: 0, last: 29 });
  assert.deepEqual(windowOf(END + 5000, VIEW, N), { first: N - 30, last: N - 1 });
  assert.deepEqual(windowOf(9999, VIEW, 5), { first: 0, last: 4 });
});

test("atBottom within half a row, at a fractional scrollTop", () => {
  assert.equal(atBottom(END, VIEW, N), true);
  assert.equal(atBottom(END - 0.4, VIEW, N), true);
  assert.equal(atBottom(END - ROW_H / 2, VIEW, N), true);
  assert.equal(atBottom(END - ROW_H / 2 - 0.1, VIEW, N), false);
  assert.equal(atBottom(0, VIEW, N), false);
  assert.equal(atBottom(0, VIEW, 5), true);
  assert.equal(atBottom(0, VIEW, 0), true);
});

test("scrollFor above, below and inside", () => {
  const top = ROW_H * 100;
  assert.equal(scrollFor(50, top, VIEW, N), ROW_H * 50);
  assert.equal(scrollFor(150, top, VIEW, N), ROW_H * 151 - VIEW);
  for (const i of [100, 110, 119]) assert.equal(scrollFor(i, top, VIEW, N), top);
  // A row that shows in part is brought in whole.
  assert.equal(scrollFor(100, top + 5, VIEW, N), top);
  assert.equal(scrollFor(120, top + 5, VIEW, N), ROW_H * 121 - VIEW);
});

test("scrollFor at the ends, out of range, and in a view shorter than a row", () => {
  assert.equal(scrollFor(0, END, VIEW, N), 0);
  assert.equal(scrollFor(N - 1, 0, VIEW, N), END);
  assert.equal(scrollFor(N + 7, 0, VIEW, N), END);
  assert.equal(scrollFor(-3, 500, VIEW, N), 0);
  assert.equal(scrollFor(2, 0, VIEW, 5), 0);
  assert.equal(scrollFor(0, 0, VIEW, 0), 0);
  assert.equal(scrollFor(9, 0, 10, N), ROW_H * 9);
});
