import test from "node:test";
import assert from "node:assert/strict";
import { MAX_LINES, MAX_BYTES, MAX_CELL, cellText, LineBuffer } from "../static/livebuf.js";

const line = (id, ...cells) => ({ id, cells: cells.length ? cells : [`m${id}`], bad: null });
const range = (from, to) => Array.from({ length: to - from + 1 }, (_, i) => line(from + i));
const ids = (b) => Array.from({ length: b.length }, (_, i) => b.at(i).id);
const texts = (b) => Array.from({ length: b.length }, (_, i) => b.at(i).notice ?? b.at(i).cells.join("|"));

test("limits", () => {
  assert.equal(MAX_LINES, 50000);
  assert.equal(MAX_BYTES, 100 * 1024 * 1024);
  assert.equal(MAX_CELL, 2048);
});

test("append past 50,000 drops the oldest", () => {
  const b = new LineBuffer(["message"]);
  for (let i = 0; i < 60; i++) b.append(range(i * 1000 + 1, i * 1000 + 1000));
  assert.equal(b.length, 50000);
  assert.equal(b.firstId, 10001);
  assert.equal(b.lastId, 60000);
  assert.equal(b.at(0).id, 10001);
  assert.equal(b.at(49999).id, 60000);
  assert.equal(b.at(50000), undefined);
  assert.equal(b.at(-1), undefined);
  assert.equal(b.indexOf(10000), -1);
  assert.equal(b.indexOf(10001), 0);
  assert.equal(b.indexOf(60000), 49999);
});

test("append reports what it added and dropped", () => {
  const b = new LineBuffer(["message"], { maxLines: 5 });
  assert.deepEqual(b.append(range(1, 3)), { added: 3, dropped: 0 });
  assert.deepEqual(b.append(range(4, 7)), { added: 4, dropped: 2 });
  assert.deepEqual(ids(b), [3, 4, 5, 6, 7]);
  // A batch larger than the buffer: added counts the new lines still held.
  assert.deepEqual(b.append(range(8, 19)), { added: 5, dropped: 5 });
  assert.deepEqual(ids(b), [15, 16, 17, 18, 19]);
});

test("hold drops nothing", () => {
  const b = new LineBuffer(["message"], { maxLines: 3 });
  b.append(range(1, 3));
  assert.deepEqual(b.append(range(4, 6), { hold: true }), { added: 3, dropped: 0 });
  assert.equal(b.length, 6);
});

test("the byte limit drops the oldest", () => {
  const b = new LineBuffer(["message"], { maxBytes: 3 * (16 + 10) });
  for (let i = 1; i <= 5; i++) b.append([line(i, "x".repeat(10))]);
  assert.deepEqual(ids(b), [3, 4, 5]);
  assert.equal(b.bytes, 78);
});

test("bytes: 1 per Latin-1 character, else 2, plus 16 a cell", () => {
  const b = new LineBuffer(["a", "b"]);
  b.append([line(1, "abé", "a⏎")]);
  assert.equal(b.bytes, 16 + 3 + 16 + 4);
  b.clear();
  assert.equal(b.bytes, 0);
  assert.equal(b.length, 0);
  assert.equal(b.firstId, 0);
  assert.equal(b.lastId, 0);
  assert.deepEqual(b.columns, ["a", "b"]);
});

test("prepend fills only the free space, with the newest of what it got", () => {
  const b = new LineBuffer(["message"], { maxLines: 5 });
  b.append(range(10, 12));
  assert.deepEqual(b.prepend(range(1, 9)), { added: 2, full: true });
  assert.deepEqual(ids(b), [8, 9, 10, 11, 12]);
  assert.deepEqual(b.prepend(range(1, 3)), { added: 0, full: true });

  const c = new LineBuffer(["message"], { maxLines: 5 });
  assert.deepEqual(c.prepend(range(4, 5)), { added: 2, full: false });
  assert.deepEqual(c.prepend(range(1, 3)), { added: 3, full: true });
  assert.deepEqual(ids(c), [1, 2, 3, 4, 5]);
});

test("prepend stops at the byte limit", () => {
  const b = new LineBuffer(["message"], { maxBytes: 2 * (16 + 2) });
  b.append([line(9, "m9")]);
  assert.deepEqual(b.prepend(range(7, 8)), { added: 1, full: true });
  assert.deepEqual(ids(b), [8, 9]);
  // The notice of a gap goes in even when the bytes are used up.
  assert.equal(b.prepend([{ id: 8, notice: "lines skipped" }]).added, 1);
  assert.deepEqual(texts(b), ["lines skipped", "m8", "m9"]);
});

test("many drops from the front keep indexes right", () => {
  const b = new LineBuffer(["message"], { maxLines: 100 });
  for (let i = 0; i < 1000; i++) b.append(range(i * 7 + 1, i * 7 + 7));
  assert.deepEqual(ids(b), ids({ length: 100, at: (i) => line(6901 + i) }));
  for (let i = 0; i < 100; i++) assert.equal(b.indexOf(6901 + i), i);
  assert.equal(b.indexOf(6900), -1);
  // And lines go back in above them.
  const c = new LineBuffer(["message"], { maxLines: 3000 });
  for (let i = 0; i < 6; i++) c.append(range(i * 1000 + 5001, i * 1000 + 6000));
  assert.equal(c.prepend(range(1, 10)).added, 0);
  const d = new LineBuffer(["message"]);
  d.append(range(11, 20));
  d.prepend(range(6, 10));
  d.prepend(range(1, 5));
  assert.deepEqual(ids(d), ids({ length: 20, at: (i) => line(i + 1) }));
});

test("indexOf finds records past notices, which share their ids", () => {
  const b = new LineBuffer(["message"]);
  b.append([line(5), line(7)]);
  b.notice("serve skipped 7 records");
  b.notice("serve restarted");
  b.append([line(9), line(12)]);
  b.prepend([{ id: 5, notice: "gap" }]);
  assert.deepEqual(texts(b), ["gap", "m5", "m7", "serve skipped 7 records", "serve restarted", "m9", "m12"]);
  assert.equal(b.indexOf(5), 1);
  assert.equal(b.indexOf(7), 2);
  assert.equal(b.indexOf(9), 5);
  assert.equal(b.indexOf(12), 6);
  for (const absent of [1, 6, 8, 13]) assert.equal(b.indexOf(absent), -1);
  assert.equal(b.firstId, 5);
  assert.equal(b.lastId, 12);
});

test("firstId and lastId are of records, not notices", () => {
  const b = new LineBuffer(["message"]);
  b.notice("serve restarted");
  assert.equal(b.firstId, 0);
  assert.equal(b.lastId, 0);
  assert.equal(b.indexOf(0), -1);
  b.append([line(3)]);
  b.notice("later");
  assert.equal(b.firstId, 3);
  assert.equal(b.lastId, 3);
});

test("columns: add, fill, remove, reorder", () => {
  const b = new LineBuffer(["a", "b"], { maxLines: 3 });
  b.append([{ id: 1, cells: ["a1", "b1"], bad: [1] }, line(2, "a2", "b2"), line(3, "a3", "b3")]);
  b.append([line(4, "a4", "b4")]); // drops 1
  b.notice("note");
  b.addColumn("c");
  assert.deepEqual(b.columns, ["a", "b", "c"]);
  const before = b.bytes;
  b.fillColumn("c", [[1, "gone"], [3, "c3"], [4, "cc4", true], [99, "none"]]);
  assert.equal(b.bytes, before + 2 + 3);
  assert.deepEqual(texts(b), ["a2|b2|", "a3|b3|c3", "a4|b4|cc4", "note"]);
  assert.equal(b.at(0).bad, null);
  assert.deepEqual(b.at(2).bad, [2]);
  b.fillColumn("nope", [[3, "x"]]);
  assert.deepEqual(texts(b), ["a2|b2|", "a3|b3|c3", "a4|b4|cc4", "note"]);

  assert.deepEqual(b.setColumns(["c", "a", "d"]), ["d"]);
  assert.deepEqual(b.columns, ["c", "a", "d"]);
  assert.deepEqual(texts(b), ["|a2|", "c3|a3|", "cc4|a4|", "note"]);
  assert.deepEqual(b.at(2).bad, [0]);

  b.removeColumn("c");
  assert.deepEqual(texts(b), ["a2|", "a3|", "a4|", "note"]);
  assert.equal(b.at(2).bad, null);
  b.removeColumn("nope");
  assert.deepEqual(b.columns, ["a", "d"]);
  const fresh = new LineBuffer(["a", "d"]);
  fresh.append([line(2, "a2", ""), line(3, "a3", ""), line(4, "a4", "")]);
  fresh.notice("note");
  assert.equal(b.bytes, fresh.bytes);
});

test("trim drops from the end farther from the anchor", () => {
  const size = 16 + 3;
  const fill = () => {
    const b = new LineBuffer(["message"], { maxBytes: 10 * size });
    b.append(range(10, 19));
    b.addColumn("c"); // 16 more a line: over the limit
    return b;
  };
  let b = fill();
  assert.deepEqual(b.trim(8, { first: 7, last: 9 }), { front: 5, back: 0 });
  assert.deepEqual(ids(b), [15, 16, 17, 18, 19]);
  assert.ok(b.bytes <= 10 * size);

  b = fill();
  assert.deepEqual(b.trim(1, { first: 0, last: 2 }), { front: 0, back: 5 });
  assert.deepEqual(ids(b), [10, 11, 12, 13, 14]);

  b = fill();
  const cut = b.trim(5, { first: 4, last: 6 });
  assert.deepEqual(cut, { front: 3, back: 2 });
  assert.deepEqual(ids(b), [13, 14, 15, 16, 17]);
});

test("trim never drops the visible rows", () => {
  const b = new LineBuffer(["message"], { maxBytes: 1 });
  b.append(range(10, 19), { hold: true });
  assert.deepEqual(b.trim(4, { first: 3, last: 6 }), { front: 3, back: 3 });
  assert.deepEqual(ids(b), [13, 14, 15, 16]);
  assert.deepEqual(b.trim(1, { first: 0, last: 3 }), { front: 0, back: 0 });
});

test("trim does nothing within the limit", () => {
  const b = new LineBuffer(["message"]);
  b.append(range(1, 3));
  assert.deepEqual(b.trim(0, { first: 0, last: 0 }), { front: 0, back: 0 });
  assert.equal(b.length, 3);
});

test("cellText shows line breaks as a mark", () => {
  assert.equal(cellText("a\r\nb"), "a⏎b");
  assert.equal(cellText("a\nb\rc\n\nd"), "a⏎b⏎c⏎⏎d");
  assert.equal(cellText("a\u2028b\u2029c"), "a⏎b⏎c");
});

test("cellText shows a tab as one space, as in a stack trace", () => {
  assert.equal(cellText("a\n\tat b"), "a⏎ at b");
  assert.equal(cellText("\t".repeat(2049)), " ".repeat(2048) + "…");
});

test("cellText makes control characters and bidi marks inert", () => {
  assert.equal(cellText("\u001b[31m"), "\ufffd[31m");
  assert.equal(cellText("a\tb\u0000c\u007f\u0085"), "a b\ufffdc\ufffd\ufffd");
  for (const mark of ["\u061c", "\u200e", "\u200f", "\u202a", "\u202e", "\u2066", "\u2069"]) {
    assert.equal(cellText(mark), "\ufffd");
  }
  assert.equal(cellText("a\ud800b\udc00"), "a\ufffdb\ufffd");
  assert.equal(cellText("\udc00\ud800"), "\ufffd\ufffd");
  assert.equal(cellText("ok 🙂 é <img onerror=x>"), "ok 🙂 é <img onerror=x>");
});

test("cellText cuts long text", () => {
  assert.equal(cellText("x".repeat(5000)), "x".repeat(2048) + "…");
  assert.equal(cellText("x".repeat(2049)), "x".repeat(2048) + "…");
  assert.equal(cellText("x".repeat(2048)), "x".repeat(2048));
  // Characters, as serve counts them: never half a surrogate pair.
  assert.equal(cellText("🙂".repeat(2048)), "🙂".repeat(2048));
  assert.equal(cellText("x" + "🙂".repeat(2048)), "x" + "🙂".repeat(2047) + "…");
  // The cut is decided before line breaks collapse, or the mark is lost.
  assert.equal(cellText("\r\n".repeat(1025)), "⏎".repeat(1024) + "…");
});

test("a notice added before any line takes the id of the lines that come", () => {
  const b = new LineBuffer(["message"]);
  b.notice("serve skipped 7 records");
  b.notice("serve restarted");
  b.append([line(10), line(11)]);
  b.prepend(range(5, 9));
  for (let id = 5; id <= 11; id++) assert.equal(b.at(b.indexOf(id))?.id, id);
  assert.equal(b.at(5).id, 10);
  assert.equal(b.at(6).id, 10);

  const c = new LineBuffer(["message"]);
  c.notice("serve restarted");
  c.prepend(range(5, 9));
  c.append(range(10, 11));
  for (let id = 5; id <= 11; id++) assert.equal(c.at(c.indexOf(id))?.id, id);
  assert.equal(c.at(5).id, 9);
});
