import test from "node:test";
import assert from "node:assert/strict";
import { LineBuffer } from "../static/livebuf.js";
import { LineSearch } from "../static/livesearch.js";

const line = (id, ...cells) => ({ id, cells, bad: null });
const drain = (s, opts) => { for (const _ of s.run(opts)); };
const found = (s) => Array.from({ length: s.count }, (_, k) => s.nth(k));

function searched(cells, text) {
  const b = new LineBuffer(["a", "b"]);
  b.append(cells.map((c, i) => line(i + 1, ...c)));
  const s = new LineSearch(b);
  s.set(text);
  drain(s);
  return found(s);
}

test("text is matched literally, ignoring case", () => {
  assert.deepEqual(searched([["x [a](y)", ""], ["a", ""]], "[a]("), [0]);
  assert.deepEqual(searched([["c:\\tmp", ""], ["c:/tmp", ""]], "\\"), [0]);
  assert.deepEqual(searched([["a.b", ""], ["axb", ""]], "a.b"), [0]);
  assert.deepEqual(searched([["^$*+?{}|-/", ""]], "^$*+?{}|-/"), [0]);
  assert.deepEqual(searched([["café", ""], ["CAFÉ", ""], ["cafe", ""]], "É"), [0, 1]);
  assert.deepEqual(searched([["café", ""], ["CAFÉ", ""]], "é"), [0, 1]);
});

test("a match in any column, none across two joined", () => {
  assert.deepEqual(searched([["time", "out"], ["", "timeout"], ["TimeOut", ""]], "timeout"), [1, 2]);
});

test("empty text matches nothing", () => {
  assert.deepEqual(searched([["a", ""]], ""), []);
});

test("notices never match", () => {
  const b = new LineBuffer(["a"]);
  b.append([line(1, "serve")]);
  b.notice("serve restarted");
  const s = new LineSearch(b);
  s.set("serve");
  drain(s);
  assert.deepEqual(found(s), [0]);
  assert.equal(s.matches(0), true);
  assert.equal(s.matches(1), false);
});

test("nth and next", () => {
  const b = new LineBuffer(["a"]);
  b.append(["x", "-", "x", "-", "x"].map((c, i) => line(i + 1, c)));
  const s = new LineSearch(b);
  assert.equal(s.next(0, 1), -1);
  s.set("x");
  drain(s);
  assert.equal(s.count, 3);
  assert.equal(s.nth(1), 2);
  assert.equal(s.nth(3), -1);
  assert.equal(s.nth(-1), -1);
  assert.equal(s.next(0, 1), 2);
  assert.equal(s.next(1, 1), 2);
  assert.equal(s.next(4, 1), 0);
  assert.equal(s.next(-1, 1), 0);
  assert.equal(s.next(4, -1), 2);
  assert.equal(s.next(3, -1), 2);
  assert.equal(s.next(0, -1), 4);
});

test("run yields after each slice", () => {
  const b = new LineBuffer(["a"]);
  b.append(Array.from({ length: 25 }, (_, i) => line(i + 1, "x")));
  const s = new LineSearch(b);
  s.set("x");
  const counts = [];
  for (const _ of s.run({ slice: 10 })) counts.push(s.count);
  assert.deepEqual(counts, [10, 20, 25]);
});

test("a newer set or run ends the older pass", () => {
  const b = new LineBuffer(["a"]);
  b.append(Array.from({ length: 25 }, (_, i) => line(i + 1, i < 5 ? "y" : "x")));
  const s = new LineSearch(b);
  s.set("x");
  const old = s.run({ slice: 10 });
  old.next();
  s.set("y");
  assert.equal(s.count, 0);
  assert.equal(old.next().done, true);
  assert.equal(s.count, 0);
  drain(s);
  assert.equal(s.count, 5);
});

test("removing a column removes its matches after run", () => {
  const b = new LineBuffer(["a", "b"]);
  b.append([line(1, "x", ""), line(2, "", "x")]);
  const s = new LineSearch(b);
  s.set("x");
  drain(s);
  assert.equal(s.count, 2);
  b.removeColumn("b");
  drain(s);
  assert.deepEqual(found(s), [0]);
});

test("added, dropped and prepended agree with a fresh pass", () => {
  for (let seed = 1; seed <= 20; seed++) {
    let state = seed;
    const rand = (n) => {
      state = (state * 48271) % 2147483647;
      return state % n;
    };
    const word = () => (rand(3) === 0 ? "Hit" : "miss");
    let hi = 100000, lo = 100000;
    const batch = (from, n) => Array.from({ length: n }, (_, i) => line(from + i, ...b.columns.map(word)));
    const newer = (n) => { const l = batch(hi + 1, n); hi += n; return l; };
    const older = (n) => { lo -= n; return batch(lo + 1, n); };

    const b = new LineBuffer(["a", "b"], { maxLines: 60, maxBytes: 60 * 40 });
    const s = new LineSearch(b);
    s.set("hit");
    let pass = null;
    for (let step = 0; step < 200; step++) {
      switch (rand(8)) {
        case 0:
        case 1: {
          const r = b.append(newer(rand(15)), { hold: rand(8) === 0 });
          s.dropped(r.dropped);
          s.added(r.added);
          break;
        }
        case 2:
          s.prepended(b.prepend(older(rand(15))).added);
          break;
        case 3:
          b.notice("Hit");
          s.added(1);
          break;
        case 4: {
          if (!b.length) break;
          const at = rand(b.length);
          s.dropped(b.trim(at, { first: at, last: Math.min(at + 3, b.length - 1) }).front);
          break;
        }
        case 5:
          pass = s.run({ slice: 1 + rand(7) });
          pass.next();
          break;
        case 6:
          if (pass && pass.next().done) pass = null;
          break;
        case 7:
          if (b.columns.length === 2) b.removeColumn("b");
          else b.addColumn("b");
          pass = s.run({ slice: 1 + rand(7) });
          break;
      }
      // Finish the pass now and then, and compare whenever none is out.
      if (pass && rand(3) === 0) {
        while (!pass.next().done);
        pass = null;
      }
      if (!pass) {
        const fresh = new LineSearch(b);
        fresh.set("hit");
        drain(fresh);
        assert.deepEqual(found(s), found(fresh), `seed ${seed} step ${step}`);
        for (let i = 0; i < b.length; i++) assert.equal(s.matches(i), fresh.matches(i));
      }
    }
  }
});

test("before counts the matches above a line", () => {
  const b = new LineBuffer(["a"]);
  b.append([line(1, "x"), line(2, "hit"), line(3, "x"), line(4, "hit")]);
  const s = new LineSearch(b);
  s.set("hit");
  drain(s);
  assert.deepEqual([0, 1, 2, 3, 4].map((i) => s.before(i)), [0, 0, 1, 1, 2]);
});
