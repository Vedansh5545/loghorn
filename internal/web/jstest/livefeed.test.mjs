import test from "node:test";
import assert from "node:assert/strict";
import { liveCell } from "../static/celltext.js";
import { createFeed, GAP, RESTARTED } from "../static/livefeed.js";
import { LineSearch } from "../static/livesearch.js";

const flush = () => new Promise((resolve) => setImmediate(resolve));

// setup is a feed over a fake clock and a fake serve that answers as
// /api/live does. Records are { id, a, b, … }; hold keeps answers back until
// release(); a function chooses the requests it holds.
function setup({ records = [], place, limits } = {}) {
  let time = 0, timers = [], held = [];
  const serve = {
    records, instance: "A", base: 0, skipped: 0, count: null, fail: null, hold: false,
    get written() { return this.records.at(-1)?.id ?? 0; },
  };
  function answer(b) {
    const res = { columns: [], rows: [], cursor: 0, more: false, written: serve.written, skipped: serve.skipped, instance: serve.instance };
    const after = b.after || 0;
    const other = b.instance !== "" && b.instance !== serve.instance;
    if ((other && (after > serve.base || (b.upto || 0) > serve.base)) || after > serve.written) return { ...res, reset: true };
    if (b.count) {
      const n = serve.count ?? serve.records.filter((r) => r.id > after).length;
      return { ...res, cursor: after, count: Math.min(n, 50001) };
    }
    const limit = b.limit || 1000;
    const cols = b.query.columns;
    let rows;
    if (after) {
      const hi = Math.min(b.upto || Infinity, serve.written);
      const all = serve.records.filter((r) => r.id > after && r.id <= hi);
      rows = all.slice(0, limit);
      res.more = all.length > limit;
      res.cursor = res.more ? rows.at(-1).id : Math.max(after, hi);
    } else {
      const all = b.before ? serve.records.filter((r) => r.id < b.before) : serve.records;
      rows = all.slice(-limit);
      res.more = all.length > limit;
      res.cursor = res.more ? rows[0].id : 0;
    }
    res.columns = cols.map((path) => ({ path }));
    res.rows = rows.map((r) => ({ id: r.id, t: 0, c: cols.map((p) => r[p] ?? null), ...(r.bad ? { bad: r.bad } : {}),
      ...(r.sev && cols.includes("severity_text") ? { sev: r.sev } : {}) }));
    return res;
  }
  const requests = [], signals = [], changes = [];
  const feed = createFeed({
    post(body, signal) {
      requests.push(body);
      signals.push(signal);
      if (serve.fail) return Promise.reject(serve.fail);
      const res = answer(structuredClone(body));
      // The signal is ignored on purpose: a late answer still comes.
      const hold = typeof serve.hold === "function" ? serve.hold(body) : serve.hold;
      return hold ? new Promise((resolve) => held.push(() => resolve(res))) : Promise.resolve(res);
    },
    format: liveCell,
    changed: (what) => changes.push({ ...what, at: time }),
    now: () => time,
    later(fn, ms) {
      const t = { fn, at: time + ms };
      timers.push(t);
      return () => { timers = timers.filter((x) => x !== t); };
    },
    place, limits,
  });
  return {
    feed, serve, requests, signals, changes, flush,
    async tick(ms) {
      const end = time + ms;
      await flush();
      for (;;) {
        const t = timers.filter((x) => x.at <= end).sort((x, y) => x.at - y.at)[0];
        if (!t) break;
        timers = timers.filter((x) => x !== t);
        time = Math.max(time, t.at);
        t.fn();
        await flush();
      }
      time = end;
    },
    async release() {
      const was = held;
      held = [];
      was.forEach((f) => f());
      await flush();
    },
    push(n, make = (id) => ({ id, a: "a" + id })) {
      const from = serve.written || 100;
      for (let i = 1; i <= n; i++) serve.records.push(make(from + i));
      feed.onData({ written: serve.written, skipped: serve.skipped });
    },
    data() { feed.onData({ written: serve.written, skipped: serve.skipped }); },
  };
}

const recs = (from, to, make = (id) => ({ id, a: "a" + id, b: "b" + id })) =>
  Array.from({ length: to - from + 1 }, (_, i) => make(from + i));
const lines = (feed) => Array.from({ length: feed.buffer.length }, (_, i) => feed.buffer.at(i));
const ids = (feed) => lines(feed).filter((l) => l.notice === undefined).map((l) => l.id);
const notices = (feed) => lines(feed).filter((l) => l.notice !== undefined).map((l) => l.notice);
const contiguous = (list) => list.every((id, i) => !i || id === list[i - 1] + 1);
const shownRows = (feed) => Array.from({ length: feed.count }, (_, k) => feed.index(k));

async function opened(opts) {
  const s = setup(opts);
  s.feed.open({ source: "log" }, ["a"]);
  await s.tick(5000);
  s.requests.length = s.changes.length = s.signals.length = 0;
  return s;
}

test("open loads the newest lines, then older ones up to the limit", async () => {
  const s = setup({ records: recs(1001, 61000) });
  s.feed.open({ source: "log", filters: [] }, ["a"]);
  assert.equal(s.feed.status().state, "loading");
  await s.flush();
  assert.equal(s.feed.buffer.length, 1000);
  assert.equal(s.feed.status().state, "live");
  assert.equal(s.feed.status().backfilling, true);
  assert.deepEqual(s.requests[0].query, { source: "log", filters: [], columns: ["a"] });
  await s.tick(5000);
  assert.equal(s.feed.buffer.length, 50000);
  assert.equal(s.feed.buffer.firstId, 11001);
  assert.ok(contiguous(ids(s.feed)));
  assert.equal(s.feed.status().backfilling, false);
  assert.deepEqual(notices(s.feed), []);
});

test("following drains more before it waits for the next data event", async () => {
  const s = await opened({ records: recs(1001, 1010) });
  s.push(25000);
  await s.tick(5000);
  const asked = s.requests.map((r) => r.after);
  assert.deepEqual(asked, [1010, 11010, 21010]);
  assert.equal(s.feed.buffer.length, 25010);
  assert.ok(contiguous(ids(s.feed)));
  await s.tick(5000);
  assert.equal(s.requests.length, 3);
});

test("two data events during a request cause one more request", async () => {
  const s = await opened({ records: recs(1001, 1010) });
  s.serve.hold = true;
  s.push(1);
  s.push(1);
  s.push(1);
  assert.equal(s.requests.length, 1);
  s.serve.hold = false;
  await s.release();
  await s.tick(3000);
  assert.equal(s.requests.length, 2);
  assert.deepEqual(ids(s.feed), recs(1001, 1013).map((r) => r.id));
});

test("lines are drawn at most every 250 ms, backfill and following together", async () => {
  const s = setup({ records: recs(1001, 41000) });
  s.feed.open({}, ["a"]);
  for (let i = 0; i < 100; i++) {
    s.push(3);
    await s.tick(20);
  }
  const at = [...new Set(s.changes.filter((c) => c.rows && !c.replaced).map((c) => c.at))];
  assert.ok(at.length > 4, String(at.length));
  // The first is open's own.
  for (let i = 2; i < at.length; i++) assert.ok(at[i] - at[i - 1] >= 250, at.join());
  await s.tick(1000);
  assert.ok(contiguous(ids(s.feed)));
  assert.equal(s.feed.buffer.lastId, s.serve.written);
});

test("paused, only the count is asked, once a second at most", async () => {
  const s = await opened({ records: recs(1001, 1010) });
  s.feed.pause("button");
  for (let i = 0; i < 40; i++) {
    s.push(2);
    await s.tick(100);
  }
  assert.ok(s.requests.length >= 4 && s.requests.length <= 5, String(s.requests.length));
  assert.ok(s.requests.every((r) => r.count));
  assert.equal(s.feed.buffer.length, 10);
  await s.tick(1000);
  const st = s.feed.status();
  assert.deepEqual([st.state, st.reason, st.waiting, st.waitingCapped], ["paused", "button", 80, false]);
  s.serve.count = 60000;
  s.data();
  await s.tick(1000);
  assert.deepEqual([s.feed.status().waiting, s.feed.status().waitingCapped], [50000, true]);
});

test("a pause drops the answer on its way and counts it", async () => {
  const s = await opened({ records: recs(1001, 1010) });
  s.serve.hold = true;
  s.push(5);
  s.feed.pause("scroll");
  s.serve.hold = false;
  await s.release();
  await s.tick(1000);
  assert.equal(s.feed.buffer.length, 10);
  assert.equal(s.feed.status().waiting, 5);
  s.feed.resume();
  await s.tick(1000);
  assert.deepEqual(ids(s.feed), recs(1001, 1015).map((r) => r.id));
});

test("backfill goes on while paused and says how far rows shifted", async () => {
  const s = setup({ records: recs(1001, 21000) });
  s.feed.open({}, ["a"]);
  await s.flush();
  s.feed.pause("button");
  s.changes.length = 0;
  await s.tick(3000);
  assert.equal(s.feed.buffer.length, 20000);
  assert.equal(s.changes.reduce((n, c) => n + c.shifted, 0), 19000);
  assert.equal(s.feed.paused, true);
});

test("lines dropped while older ones are on their way end the backfill", async () => {
  const s = setup({ records: recs(1001, 5000), limits: { maxLines: 1200 } });
  s.serve.hold = (b) => b.before > 0;
  s.feed.open({}, ["a"]);
  await s.flush();
  s.push(300);
  await s.tick(300);
  assert.equal(s.feed.status().backfilling, false);
  await s.release();
  await s.tick(1000);
  assert.equal(s.feed.buffer.length, 1200);
  assert.equal(s.feed.buffer.lastId, 5300);
  assert.ok(contiguous(ids(s.feed)));
  assert.equal(s.feed.status().state, "live");
});

test("resume with some waiting appends them", async () => {
  const s = await opened({ records: recs(1001, 1010) });
  s.feed.pause("button");
  s.push(200);
  await s.tick(1000);
  assert.equal(s.feed.status().waiting, 200);
  s.changes.length = 0;
  s.feed.resume();
  await s.tick(1000);
  assert.deepEqual(ids(s.feed), recs(1001, 1210).map((r) => r.id));
  assert.deepEqual(notices(s.feed), []);
  assert.ok(s.changes.every((c) => !c.replaced));
  assert.equal(s.feed.status().waiting, 0);
});

for (const [name, wait] of [["known", 1000], ["not counted yet", 0]]) {
  test("resume with over 50,000 waiting starts again, with a notice: " + name, async () => {
    const s = await opened({ records: recs(1001, 1010) });
    s.feed.pause("button");
    s.push(50001 + 9);
    await s.tick(wait);
    s.feed.resume();
    await s.tick(5000);
    assert.equal(s.feed.buffer.length, 50000);
    assert.equal(s.feed.buffer.at(0).notice, GAP);
    assert.equal(s.feed.buffer.at(0).id, s.feed.buffer.at(1).id);
    assert.equal(s.feed.buffer.lastId, s.serve.written);
    assert.ok(contiguous(ids(s.feed)));
    assert.equal(notices(s.feed).length, 1);
    assert.equal(s.feed.paused, false);
  });
}

test("a page on show again after a long time starts again too", async () => {
  const s = await opened({ records: recs(1001, 1010) });
  s.feed.onOffline();
  s.push(60000);
  s.feed.onVisible();
  await s.tick(5000);
  assert.equal(s.feed.buffer.at(0).notice, GAP);
  assert.equal(s.feed.buffer.lastId, s.serve.written);
});

test("no gap notice when every line fits after all", async () => {
  const s = await opened({ records: recs(1001, 1010) });
  s.feed.pause("button");
  s.push(100);
  s.serve.count = 50001;
  await s.tick(1000);
  s.feed.resume();
  await s.tick(3000);
  assert.deepEqual(notices(s.feed), []);
  assert.equal(s.feed.buffer.length, 110);
});

test("a reset reloads the lines, says so and goes on following", async () => {
  const s = await opened({ records: recs(1001, 1010) });
  // The new serve lost ids over 1005 and used some of them again.
  s.serve.instance = "B";
  s.serve.base = 1005;
  s.serve.records = [...recs(1001, 1005), ...recs(1006, 1012, (id) => ({ id, a: "new" + id }))];
  s.feed.onOffline();
  assert.equal(s.feed.status().state, "reconnecting");
  s.feed.onInstance("B");
  s.data();
  await s.tick(2000);
  assert.deepEqual(notices(s.feed), [RESTARTED]);
  assert.equal(s.feed.buffer.at(s.feed.buffer.length - 1).notice, RESTARTED);
  assert.equal(s.feed.buffer.at(5).cells[0], "new1006");
  assert.equal(s.feed.paused, false);
  s.push(2, (id) => ({ id, a: "x" }));
  await s.tick(1000);
  assert.equal(s.feed.buffer.at(s.feed.buffer.length - 1).id, 1014);
  assert.equal(s.feed.status().state, "live");
});

test("a restart that kept every id goes on without a reload", async () => {
  const s = await opened({ records: recs(1001, 1010) });
  s.serve.instance = "B";
  s.serve.base = 1010;
  s.feed.onInstance("B");
  s.push(3);
  await s.tick(1000);
  s.push(3); // now past B's base: B's own cursor must be sent as B's
  await s.tick(1000);
  assert.deepEqual(ids(s.feed), recs(1001, 1016).map((r) => r.id));
  assert.deepEqual(notices(s.feed), []);
});

test("a backfill answer of a new serve does not hide the restart", async () => {
  const s = setup({ records: recs(1001, 25000) });
  s.feed.open({}, ["a"]);
  await s.flush(); // A has answered the first backfill request, B the second
  s.serve.instance = "B";
  s.serve.base = 24500;
  s.serve.records = [...recs(1001, 24500), ...recs(24501, 25100, (id) => ({ id, a: "new" }))];
  await s.tick(600);
  assert.ok(s.feed.buffer.length > 11000);
  s.data();
  await s.tick(3000);
  assert.deepEqual(notices(s.feed), [RESTARTED]);
  assert.equal(s.feed.buffer.at(s.feed.buffer.indexOf(24600)).cells[0], "new");
});

test("a reset while paused changes no line until resume", async () => {
  const s = await opened({ records: recs(1001, 1010) });
  s.feed.pause("button");
  s.serve.instance = "B";
  s.serve.base = 1002;
  s.serve.records = recs(1001, 1020, (id) => ({ id, a: "new" }));
  s.changes.length = 0;
  s.data();
  await s.tick(3000);
  assert.equal(s.feed.buffer.at(9).cells[0], "a1010");
  assert.equal(s.feed.buffer.length, 10);
  assert.ok(s.changes.every((c) => !c.rows));
  s.feed.resume();
  await s.tick(2000);
  assert.equal(s.feed.buffer.at(9).cells[0], "new");
  assert.deepEqual(notices(s.feed), [RESTARTED]);
});

test("a pause while a restart's lines are loading keeps the old ones until resume", async () => {
  const s = await opened({ records: recs(1001, 1010) });
  s.serve.instance = "B";
  s.serve.base = 1002;
  s.serve.records = recs(1001, 1020, (id) => ({ id, a: "new" }));
  s.serve.hold = (b) => !b.after;
  s.data();
  await s.tick(500);
  assert.equal(s.feed.status().state, "loading");
  s.feed.pause("scroll");
  s.serve.hold = false;
  await s.release();
  s.data();
  await s.tick(3000);
  assert.deepEqual(lines(s.feed).map((l) => l.cells[0]), recs(1001, 1010).map((r) => r.a));
  s.feed.resume();
  await s.tick(2000);
  assert.equal(s.feed.buffer.at(0).cells[0], "new");
  assert.deepEqual(notices(s.feed), [RESTARTED]);
});

test("a pause while a gap's lines are loading keeps the old ones until resume", async () => {
  const s = await opened({ records: recs(1001, 1010) });
  s.feed.pause("button");
  s.push(60000);
  await s.tick(1000);
  s.serve.hold = (b) => !b.after;
  s.feed.resume();
  await s.tick(100);
  s.feed.pause("scroll");
  s.serve.hold = false;
  await s.release();
  await s.tick(3000);
  assert.deepEqual(ids(s.feed), recs(1001, 1010).map((r) => r.id));
  assert.equal(s.feed.status().waitingCapped, true);
  s.feed.resume();
  await s.tick(5000);
  assert.deepEqual(notices(s.feed), [GAP]);
  assert.equal(s.feed.buffer.lastId, s.serve.written);
});

test("backfill takes no line whose id was used again", async () => {
  const s = setup({ records: recs(1001, 25000) });
  s.feed.open({}, ["a"]);
  await s.flush();
  s.feed.pause("button");
  s.serve.instance = "B";
  s.serve.base = 1500;
  s.serve.records = recs(1001, 25000, (id) => ({ id, a: id > 1500 ? "new" : "a" + id }));
  await s.tick(3000);
  assert.equal(s.feed.status().backfilling, true); // it waits for resume
  assert.ok(lines(s.feed).every((l) => l.cells[0] === "a" + l.id));
  s.feed.resume();
  await s.tick(3000);
  assert.deepEqual(notices(s.feed), [RESTARTED]);
  assert.equal(s.feed.buffer.length, 24001);
});

test("an answer from before open is dropped, and the old lines stay until the new", async () => {
  const s = await opened({ records: recs(1001, 1010) });
  s.serve.hold = true;
  s.push(3);
  s.serve.records = [{ id: 2000, a: "other" }];
  s.feed.open({ app: "other" }, ["a"]);
  assert.ok(s.signals[0].aborted);
  assert.equal(s.feed.buffer.length, 10);
  await s.release();
  await s.tick(1000);
  assert.deepEqual(ids(s.feed), [2000]);
});

test("close aborts the requests and keeps the lines; onVisible goes on", async () => {
  const s = setup({ records: recs(1001, 30000) });
  s.feed.open({}, ["a"]);
  await s.flush();
  s.serve.hold = true;
  s.push(1);
  s.feed.close();
  assert.ok(s.signals.slice(1).every((x) => x.aborted));
  const n = s.requests.length;
  s.serve.hold = false;
  await s.release();
  s.push(5);
  await s.tick(5000);
  assert.equal(s.requests.length, n);
  assert.equal(s.feed.buffer.length, 1000);
  s.feed.onVisible();
  await s.tick(5000);
  assert.equal(s.feed.buffer.length, 29006);
  assert.ok(contiguous(ids(s.feed)));
});

test("a column added while paused is filled through after and upto", async () => {
  const s = await opened({ records: recs(1001, 13000) });
  s.feed.pause("button");
  s.serve.hold = true;
  s.feed.setColumns(["a", "b"]);
  assert.equal(s.feed.status().filling, "b");
  assert.deepEqual(s.feed.buffer.at(5).cells, ["a1006", ""]);
  const [first] = s.requests.filter((r) => !r.count);
  assert.deepEqual(first.query.columns, ["b"]);
  assert.deepEqual([first.after, first.upto, first.limit], [12000, 13000, 1000]);
  s.serve.hold = false;
  await s.release();
  await s.tick(3000);
  assert.equal(s.feed.status().filling, "");
  assert.ok(lines(s.feed).every((l) => l.cells[1] === "b" + l.id));
  assert.equal(s.feed.paused, true);
  assert.deepEqual(s.requests.filter((r) => !r.count).map((r) => r.limit), [1000, 10000, 10000]);
});

test("wide lines are asked for in smaller answers", async () => {
  const wide = (id) => ({ id, a: "a".repeat(2000), b: "b".repeat(1000) });
  const s = setup({ records: recs(1001, 21000, wide) });
  s.feed.open({ source: "log" }, ["a"]);
  await s.tick(5000);
  const older = s.requests.filter((r) => r.before);
  assert.ok(older.length > 3);
  assert.ok(older.every((r) => r.limit > 3000 && r.limit < 5000), older.map((r) => r.limit).join());
  assert.equal(s.feed.buffer.length, 20000);
  assert.ok(contiguous(ids(s.feed)));
  s.requests.length = 0;
  s.feed.setColumns(["a", "b"]);
  await s.tick(5000);
  assert.deepEqual(s.requests.filter((r) => r.after && r.upto).slice(0, 2).map((r) => r.limit), [1000, 8388]);
  assert.ok(lines(s.feed).every((l) => l.cells[1].length === 1000));
});

test("removing a column while it fills stops the fill", async () => {
  const s = await opened({ records: recs(1001, 13000) });
  s.feed.pause("button");
  s.serve.hold = true;
  s.feed.setColumns(["a", "b"]);
  s.requests.forEach((r, i) => { if (!r.count) assert.ok(!s.signals[i].aborted); });
  s.feed.setColumns(["a"]);
  s.requests.forEach((r, i) => { if (!r.count) assert.ok(s.signals[i].aborted); });
  assert.equal(s.feed.status().filling, "");
  s.serve.hold = false;
  await s.release();
  await s.tick(3000);
  assert.deepEqual(s.feed.buffer.at(0).cells, ["a1001"]);
  assert.equal(s.requests.filter((r) => !r.count).length, 1);
});

test("columns changed while requests are out: every line gets every column", async () => {
  const s = setup({ records: recs(1001, 25000) });
  s.feed.open({}, ["a"]);
  s.serve.hold = true;
  await s.flush(); // the backfill is out
  s.push(3, (id) => ({ id, a: "a" + id, b: "b" + id }));
  s.feed.setColumns(["b", "a"]);
  s.serve.hold = false;
  await s.release();
  await s.tick(5000);
  assert.equal(s.feed.buffer.length, 24003);
  assert.ok(contiguous(ids(s.feed)));
  assert.ok(lines(s.feed).every((l) => l.cells[0] === "b" + l.id && l.cells[1] === "a" + l.id));
});

test("records serve skipped show as a notice, counted per serve", async () => {
  const s = await opened({ records: recs(1001, 1010) });
  s.serve.skipped = 3;
  s.feed.onInstance("A");
  s.data();
  await s.tick(1000);
  assert.deepEqual(notices(s.feed), ["serve skipped 3 records"]);
  s.serve.skipped = 10;
  s.data();
  await s.tick(1000);
  assert.deepEqual(notices(s.feed).slice(1), ["serve skipped 7 records"]);
  s.serve.instance = "B";
  s.serve.base = 1010;
  s.serve.skipped = 1200;
  s.feed.onInstance("B");
  s.data();
  await s.tick(1000);
  assert.deepEqual(notices(s.feed).slice(2), ["serve skipped 1,200 records"]);
});

test("what serve skipped before open is no news, and paused it waits", async () => {
  const s = setup({ records: recs(1001, 1010) });
  s.serve.skipped = 3;
  s.feed.onInstance("A");
  s.data();
  s.feed.open({}, ["a"]);
  await s.tick(1000);
  s.data();
  await s.tick(1000);
  assert.deepEqual(notices(s.feed), []);
  s.feed.pause("button");
  s.serve.skipped = 10;
  s.data();
  await s.tick(1000);
  assert.deepEqual(notices(s.feed), []);
  s.feed.resume();
  await s.tick(1000);
  assert.deepEqual(notices(s.feed), ["serve skipped 7 records"]);
});

test("what serve skipped between two visits is no news either", async () => {
  const s = await opened({ records: recs(1001, 1010) });
  s.serve.skipped = 3;
  s.data();
  s.feed.close();
  s.serve.skipped = 10;
  s.serve.hold = true;
  s.feed.open({}, ["a"]);
  s.data(); // before open's answer
  s.serve.hold = false;
  await s.release();
  await s.tick(1000);
  assert.deepEqual(notices(s.feed), []);
});

test("a failed request is tried again after a delay", async () => {
  const s = await opened({ records: recs(1001, 1010) });
  s.serve.fail = new TypeError("Failed to fetch");
  s.push(2);
  await s.tick(500);
  assert.equal(s.requests.length, 1);
  assert.equal(s.feed.status().state, "reconnecting");
  await s.tick(1000); // 1.5 s: the second try
  assert.equal(s.requests.length, 2);
  s.serve.fail = null;
  await s.tick(3000);
  assert.equal(s.feed.status().state, "live");
  assert.equal(s.feed.buffer.length, 12);
});

test("a new stream ends the wait after a failure", async () => {
  const s = await opened({ records: recs(1001, 1010) });
  s.serve.fail = new TypeError("Failed to fetch");
  s.push(2);
  await s.tick(20000);
  s.serve.fail = null;
  s.feed.onInstance("A");
  await s.flush();
  assert.equal(s.feed.buffer.length, 12);
});

test("a refused query stops the feed, says so and keeps the lines", async () => {
  const s = await opened({ records: recs(1001, 1010) });
  const err = Object.assign(new Error("bad filter"), { status: 400, data: { filter: 0 } });
  s.serve.fail = err;
  s.feed.open({ filters: ["x"] }, ["a"]);
  await s.tick(20000);
  s.push(1);
  await s.tick(20000);
  assert.equal(s.requests.length, 1);
  assert.deepEqual(s.changes.filter((c) => c.error).map((c) => c.error), [err]);
  assert.equal(s.feed.status().state, "stopped");
  assert.equal(s.feed.buffer.length, 10);
  s.serve.fail = null;
  s.feed.resume();
  await s.tick(1000);
  assert.equal(s.feed.buffer.length, 11);
});

test("after a refused query goBack goes on with the one before it", async () => {
  const s = setup({ records: recs(1001, 31000) });
  s.feed.open({ filters: ["old"] }, ["a"]);
  await s.flush(); // the first answer; the older lines are still to come
  const n = s.feed.buffer.length;
  s.changes.length = 0;
  s.serve.fail = Object.assign(new Error("bad filter"), { status: 400, data: { filter: 0 } });
  s.feed.open({ filters: ["bad"] }, ["a"]);
  s.feed.open({ filters: ["worse"] }, ["a"]); // before the first is answered
  await s.tick(1000);
  assert.equal(s.feed.status().state, "stopped");
  s.serve.fail = null;
  s.requests.length = 0;
  assert.equal(s.feed.goBack(), true);
  s.push(2);
  await s.tick(5000);
  assert.ok(s.requests.every((r) => r.query.filters[0] === "old"));
  assert.ok(s.changes.every((c) => !c.replaced), "the lines were not loaded again");
  assert.equal(n, 1000);
  assert.equal(s.feed.buffer.length, 30002);
  assert.ok(contiguous(ids(s.feed)));
  assert.equal(s.feed.status().state, "live");
  assert.equal(s.feed.goBack(), false);
});

test("goBack has nothing to go back to when the first query is refused", async () => {
  const s = setup({ records: recs(1001, 1010) });
  s.serve.fail = Object.assign(new Error("bad filter"), { status: 400, data: { filter: 0 } });
  s.feed.open({}, ["a"]);
  await s.tick(1000);
  assert.equal(s.feed.goBack(), false);
});

// A field's type is inferred anew as records arrive, so serve may refuse a
// query it has answered before.
const lateRefusal = () => Object.assign(new Error("bad filter"), { status: 400, data: { filter: 0 } });

test("a query refused while paused keeps its lines, the pause and the place", async () => {
  const s = await opened({ records: recs(1001, 1010) });
  s.feed.pause("scroll");
  await s.tick(2000);
  s.requests.length = s.changes.length = 0;
  s.serve.fail = lateRefusal();
  s.push(3);
  await s.tick(5000);
  assert.deepEqual(s.requests.map((r) => !!r.count), [true]);
  assert.equal(s.changes.filter((c) => c.error).length, 1);
  s.serve.fail = null;
  assert.equal(s.feed.goBack(), true, "the lines are this query's");
  s.push(1);
  await s.tick(5000);
  assert.equal(s.requests.length, 1, "nothing is asked until resume");
  assert.ok(s.changes.every((c) => !c.rows && !c.shifted && !c.replaced));
  assert.equal(s.feed.paused, true);
  assert.equal(s.feed.status().state, "stopped");
  assert.equal(s.feed.buffer.length, 10);
  s.feed.resume();
  await s.tick(1000);
  assert.deepEqual(ids(s.feed), recs(1001, 1014).map((r) => r.id));
});

test("a query refused while following keeps its lines until resume", async () => {
  const s = await opened({ records: recs(1001, 1010) });
  s.serve.fail = lateRefusal();
  s.push(3);
  await s.tick(5000);
  s.serve.fail = null;
  assert.equal(s.feed.goBack(), true);
  s.push(1);
  await s.tick(5000);
  assert.equal(s.requests.length, 1);
  assert.equal(s.feed.status().state, "stopped");
  assert.equal(s.feed.buffer.length, 10);
  assert.ok(s.changes.every((c) => !c.replaced));
  s.feed.resume();
  await s.tick(1000);
  assert.equal(s.feed.buffer.length, 14);
  assert.equal(s.feed.status().state, "live");
});

test("after goBack, the query gone back to may be refused too", async () => {
  const s = await opened({ records: recs(1001, 1010) });
  s.serve.fail = lateRefusal();
  s.feed.open({ filters: ["bad"] }, ["a"]);
  await s.tick(1000);
  assert.equal(s.feed.goBack(), true);
  await s.tick(1000);
  assert.equal(s.feed.status().state, "stopped");
  const n = s.requests.length;
  assert.equal(s.feed.goBack(), true);
  await s.tick(20000);
  assert.equal(s.requests.length, n, "it is not asked again and again");
  assert.equal(s.feed.buffer.length, 10);
});

test("an empty store shows its first lines, and keeps its notices", async () => {
  const s = await opened({ records: [] });
  s.serve.skipped = 2;
  s.data();
  await s.tick(1000);
  assert.equal(s.feed.status().state, "live");
  s.push(3);
  await s.tick(1000);
  assert.deepEqual(ids(s.feed), [101, 102, 103]);
  assert.deepEqual(notices(s.feed), ["serve skipped 2 records"]);
});

test("the search goes along with new, older and dropped lines", async () => {
  const s = setup({ records: recs(1001, 60000, (id) => ({ id, a: id % 100 ? "x" : "hit" })) });
  s.feed.open({}, ["a"]);
  await s.flush();
  s.feed.setSearch("HIT");
  assert.equal(s.feed.status().matches, 10);
  assert.equal(s.feed.count, 10);
  s.push(500, (id) => ({ id, a: id % 100 ? "x" : "hit" }));
  await s.tick(5000);
  assert.equal(s.feed.buffer.length, 50000);
  const fresh = new LineSearch(s.feed.buffer);
  fresh.set("hit");
  for (const _ of fresh.run());
  assert.equal(s.feed.search.count, fresh.count);
  assert.deepEqual(shownRows(s.feed), Array.from({ length: fresh.count }, (_, k) => fresh.nth(k)));
});

test("Filter shows the matches and the notices, Find every line", async () => {
  let first = 0;
  const s = await opened({ records: recs(1001, 1010), place: () => ({ first, last: first }) });
  s.serve.skipped = 1;
  s.data();
  await s.tick(500);
  s.push(10);
  await s.tick(500);
  s.feed.pause("button");
  s.changes.length = 0;
  first = 12; // line 1012, after the notice
  s.feed.setSearch("a1012");
  const rows = shownRows(s.feed).map((i) => s.feed.buffer.at(i));
  assert.deepEqual(rows.map((l) => l.notice ?? l.id), ["serve skipped 1 records", 1012]);
  assert.equal(s.feed.status().matches, 1);
  assert.equal(s.changes.at(-1).shifted, 1 - 12);
  assert.equal(s.feed.rowOf(12), 1);
  assert.equal(s.feed.index(2), -1);
  first = 1;
  s.feed.setFind(true);
  assert.equal(s.feed.count, 21);
  assert.equal(s.changes.at(-1).shifted, 12 - 1);
});

test("in Filter, shifted counts rows, not lines", async () => {
  const s = setup({ records: recs(1001, 11000, (id) => ({ id, a: id % 100 ? "x" : "hit" })) });
  s.feed.open({}, ["a"]);
  await s.flush();
  s.feed.setSearch("hit");
  s.feed.pause("button");
  s.changes.length = 0;
  await s.tick(1000);
  assert.equal(s.changes.reduce((n, c) => n + c.shifted, 0), 90);
  assert.equal(s.feed.count, 100);
});

test("a filled column is searched once it is all there", async () => {
  const s = await opened({ records: recs(1001, 13000) });
  s.feed.setSearch("b12");
  assert.equal(s.feed.status().matches, 0);
  s.feed.setColumns(["a", "b"]);
  await s.tick(3000);
  assert.equal(s.feed.status().matches, 1100); // 1200 to 1299, 12000 to 12999
});

test("paused, a column over the byte limit drops the lines far from the reader, and resume gets them back", async () => {
  const wide = "w".repeat(1000);
  let first = 0;
  const s = await opened({
    records: recs(1001, 1100, (id) => ({ id, a: "a", b: wide })),
    limits: { maxBytes: 60000 },
    place: () => ({ first, last: first + 5 }),
  });
  first = 10;
  s.feed.pause("scroll");
  s.feed.setColumns(["a", "b"]);
  await s.tick(2000);
  const kept = ids(s.feed);
  assert.ok(kept.length < 100 && s.feed.buffer.bytes <= 60000);
  assert.ok(kept.includes(1011) && kept.includes(1016) && !kept.includes(1100));
  assert.equal(s.feed.status().waiting, 1100 - kept.at(-1));
  s.feed.resume();
  await s.tick(2000);
  assert.equal(s.feed.buffer.lastId, 1100);
  assert.ok(contiguous(ids(s.feed)));
});

test("the rate rises with new lines and sinks when they stop", async () => {
  const s = await opened({ records: recs(1001, 1010) });
  for (let i = 0; i < 20; i++) {
    s.push(10);
    await s.tick(250);
  }
  const rate = s.feed.status().perSecond;
  assert.ok(rate >= 38 && rate <= 46, String(rate));
  s.changes.length = 0;
  await s.tick(7000);
  assert.equal(s.feed.status().perSecond, 0);
  assert.ok(s.changes.length >= 4);
});

test("bad cells keep their raw text", async () => {
  const s = await opened({ records: [{ id: 1001, a: "4x\n", bad: [0] }] });
  assert.deepEqual(s.feed.buffer.at(0).cells, ["4x⏎"]);
  assert.deepEqual(s.feed.buffer.at(0).bad, [0]);
});

test("a line whose level is only a number holds and finds the number's name", async () => {
  const s = await opened({ records: [{ id: 1001, a: "one", severity_text: null, sev: 13 }, { id: 1002, a: "two", severity_text: "info", sev: 9 }, { id: 1003, a: "three" }] });
  const levels = () => [0, 1, 2].map((i) => [s.feed.buffer.at(i).cells.at(-1), s.feed.buffer.at(i).sev]);
  assert.deepEqual(levels(), [["one", 0], ["two", 0], ["three", 0]]);
  s.feed.setColumns(["a", "severity_text"]);
  await s.tick(1000);
  assert.deepEqual(levels(), [["WARN", 13], ["info", 9], ["", 0]]);
  s.feed.setSearch("warn");
  await s.tick(1000);
  assert.deepEqual([s.feed.search.count, s.feed.search.matches(0)], [1, true]);
  s.push(1, (id) => ({ id, a: "four", severity_text: null, sev: 14 }));
  await s.tick(1000);
  assert.deepEqual([s.feed.buffer.at(3).cells[1], s.feed.buffer.at(3).sev, s.feed.search.count], ["WARN2", 14, 2]);
});

test("any order of events leaves no hole, no blank cell and no wrong match", async () => {
  let seed = 7;
  const rnd = (n) => (seed = (seed * 48271) % 2147483647) % n;
  const make = (id) => ({ id, a: "a" + id, b: "b" + id, c: "c" + id });
  for (let round = 0; round < 40; round++) {
    let feed = null;
    const s = setup({
      records: recs(1001, 1001 + rnd(6000), make),
      limits: round % 2 ? { maxLines: 1500 } : { maxLines: 4000, maxBytes: 60000 },
      place: () => {
        const first = Math.min(5, Math.max(0, feed.count - 1));
        return { first, last: Math.min(first + 9, feed.count - 1) };
      },
    });
    feed = s.feed;
    feed.open({}, ["a"]);
    const sets = [["a"], ["a", "b"], ["c", "a"], ["b"], ["c", "b", "a"]];
    let columns = sets[0];
    for (let i = 0; i < 40; i++) {
      [
        () => s.push(1 + rnd(400), make),
        () => s.push(1 + rnd(400), make),
        () => feed.pause("test"),
        () => feed.resume(),
        () => feed.setColumns((columns = sets[rnd(sets.length)])),
        () => feed.setSearch(["", "7", "99", "zz"][rnd(4)]),
        () => feed.setFind(!!rnd(2)),
        () => { s.serve.skipped++; s.data(); },
        () => { feed.close(); feed.onVisible(); },
      ][rnd(9)]();
      await s.tick(rnd(3) ? rnd(400) : 0);
      assert.ok(contiguous(ids(feed)), `round ${round}, step ${i}`);
      const rows = shownRows(feed);
      assert.ok(rows.every((at, k) => at >= 0 && (!k || at > rows[k - 1])));
    }
    feed.resume();
    await s.tick(10000);
    const why = `round ${round}`;
    assert.equal(feed.buffer.lastId, s.serve.written, why);
    assert.deepEqual(feed.buffer.columns, columns, why);
    const all = lines(feed);
    assert.ok(all.every((l) => l.notice !== undefined || l.cells.every((c, i) => c === columns[i] + l.id)), why);
    const st = feed.status();
    assert.deepEqual([st.state, st.filling, st.backfilling, st.searching], ["live", "", false, false], why);
    assert.ok(feed.buffer.length <= feed.buffer.maxLines && feed.buffer.bytes <= feed.buffer.maxBytes, why);
    for (const text of ["", "7"]) {
      feed.setFind(false);
      feed.setSearch(text);
      const want = all.flatMap((l, i) => (!text || l.notice !== undefined || l.cells.some((c) => c.includes(text)) ? [i] : []));
      assert.deepEqual(shownRows(feed), want, why);
      assert.deepEqual(want.map((i) => feed.rowOf(i)), want.map((_, k) => k), why);
    }
  }
});
