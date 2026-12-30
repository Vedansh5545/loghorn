// livefeed.js decides what the Live view holds: it asks serve for new lines,
// older ones and the cells of an added column, and keeps LineBuffer and
// LineSearch in step. No DOM and no globals but AbortController, so node can
// test it: the request, the clock and the timers are handed in.

import { LineBuffer, MAX_LINES, cellText } from "./livebuf.js";
import { LineSearch, lowerBound } from "./livesearch.js";

const FIRST = 1000; // lines of the first answer, to show something soon
const PAGE = 10000; // of every other one, at most; also serve's most
const ANSWER = 8 * 1024 * 1024; // bytes of cell text an answer may come to, about
const REDRAW = 250; // ms between two redraws for arriving lines
const COUNT_EVERY = 1000; // ms between two counts while paused
const RETRY = 1000, RETRY_MAX = 10000; // ms after a failed request, doubling
const RATE_OVER = 5000; // ms the lines per second are averaged over
const SEARCH_FOR = 8; // ms of searching before the frame is given back

export const GAP = "… lines skipped; open them in Samples";
export const RESTARTED = "serve restarted; some earlier lines were not kept";
const skippedText = (n) => `serve skipped ${n.toLocaleString("en-US")} records`;

// createFeed returns the feed of one Live view.
//   post(body, signal): the answer of /api/live; rejects with .status set when
//     serve refused.
//   format(column, value, row): a cell's displayed text.
//   changed(what): what to redraw. rows: the lines or their matches; shifted:
//     how many rows came in above the reader's (+) or went (-); replaced: the
//     lines are other ones; status; search: the matches; error: serve refused
//     the query, and the feed stopped. The buffer has changed just before, in
//     the same task.
//   now() in ms; later(fn, ms) returns its cancel.
//   place(): the rows on show, { first, last }, as the list's place().
//   limits: LineBuffer's.
// A "row" is one of the lines on show: every line, or with a search in Filter
// mode the matches and the notices. count, index and rowOf translate.
export function createFeed({ post, format, changed, now, later, place, limits }) {
  const buffer = new LineBuffer([], limits);
  let query = null;
  let kept = null; // what open left, until its first answer: see goBack
  let paused = false, reason = "";
  let closed = false; // out of view: no requests
  let stopped = false; // serve refused the query
  let offline = false; // the event stream is down
  const failing = new Map(); // the lanes whose last request failed, and its error

  // Everything up to id after is held or was passed over, and holds under serve
  // instance. The two change together, and only by an answer that follows
  // after: an instance taken from another answer would hide a restart from the
  // next request (serve asks for a reset when the instance is another one and
  // after is past what it had stored at its start).
  let after = 0, instance = "";
  let load = null; // the newest lines are to be loaded: { fresh | restart | gap | start }
  let stale = false; // paused, and serve asked for a reset
  let behind = false; // maybe far behind: count before following
  let catching = false; // following, not yet up to date
  let older = null; // where backfill goes on: { before, gap }
  let jobs = []; // columns to fill: { path, first, upto, after, floor, page }
  let waiting = 0, counted = -Infinity;

  let find = false, text = "";
  let search = new LineSearch(buffer), active = ""; // on show, and its text
  let coming = null, cancelPass = null; // the one being run to replace it
  let notes = [], base = 0; // the notices, as index + base, like LineSearch's

  let skips = 0; // records to report as skipped
  let seen = null, seenBy = null; // serve's count of them, and which serve's
  let arrivals = []; // [time, lines]
  let rateTimer = null;

  const tell = (what) => changed({ rows: false, shifted: 0, status: true, search: false, ...what });

  // ---- time ----

  const sleep = (ms, signal) => new Promise((resolve) => {
    const done = () => {
      cancel();
      signal.removeEventListener("abort", done);
      resolve();
    };
    const cancel = later(done, ms);
    signal.addEventListener("abort", done);
  });

  // turn resolves when arriving lines may be drawn again. Everyone who waits
  // gets the same turn, so their changes land in one frame.
  let drawn = -Infinity, nextTurn = null;
  function turn() {
    if (nextTurn) return nextTurn;
    const wait = drawn + REDRAW - now();
    if (wait <= 0) {
      drawn = now();
      return Promise.resolve();
    }
    nextTurn = new Promise((resolve) => {
      later(() => {
        nextTurn = null;
        drawn = now();
        resolve();
      }, wait);
    });
    return nextTurn;
  }

  // ---- requests ----

  // lane runs step again and again, one at a time, while it returns true or
  // start was called meanwhile. A step looks at its signal after every await:
  // stop aborts it, and what it was waiting for no longer counts. That is this
  // loader's sequence number.
  function lane(name, step) {
    let ctl = null, again = false, asleep = false;
    async function run() {
      const { signal } = (ctl = new AbortController());
      let delay = RETRY;
      do {
        again = false;
        try {
          const more = await step(signal);
          if (signal.aborted) return;
          if (more) again = true;
          delay = RETRY;
          if (failing.delete(name)) tell();
        } catch (err) {
          if (signal.aborted) return;
          if (!err.request || err.request.status === 400) {
            refused(err.request ?? err);
            return;
          }
          failing.set(name, err.request);
          tell();
          asleep = true;
          await sleep(delay, signal);
          if (signal.aborted) return;
          asleep = false;
          delay = Math.min(delay * 2, RETRY_MAX);
          again = true;
        }
      } while (again);
      ctl = null;
    }
    const self = {
      get busy() { return ctl !== null; },
      start() {
        if (ctl) again = true;
        else run();
      },
      stop() {
        ctl?.abort();
        ctl = null;
        again = asleep = false;
        failing.delete(name);
      },
      // wake ends the wait after a failure.
      wake() {
        if (!asleep) return;
        self.stop();
        self.start();
      },
    };
    return self;
  }
  const tail = lane("tail", tailStep);
  const back = lane("back", backStep);
  const fill = lane("fill", fillStep);
  const lanes = [tail, back, fill];

  async function ask(body, signal, columns = buffer.columns) {
    try {
      return await post({ query: { ...query, columns }, instance, ...body }, signal);
    } catch (request) {
      throw { request };
    }
  }

  // poke looks for new lines (paused: counts them).
  function poke() {
    if (query && !closed && !stopped && !stale) tail.start();
  }

  // go starts whatever there is to do.
  function go() {
    poke();
    if (!query || closed || stopped || stale || load) return;
    if (older) back.start();
    if (jobs.length) fill.start();
  }

  function halt() {
    for (const l of lanes) l.stop();
  }

  function reload(how) {
    halt();
    load = how;
    older = null;
    stale = behind = false;
    go();
    tell();
  }

  function refused(error) {
    halt();
    stopped = true;
    tell({ error });
  }

  // reset answers serve's reset: its ids may name other records than the ones
  // held. Paused, no line may change, so the reload waits for resume.
  function reset() {
    if (paused) {
      halt();
      stale = true;
      tell();
    } else reload({ restart: true });
  }

  // pageOf is how many lines of size bytes to ask for at once: an answer is
  // read and added in one task, and 10,000 wide lines took 70 ms.
  const pageOf = (size) => Math.max(100, Math.min(PAGE, Math.floor(ANSWER / Math.max(1, size))));
  const page = () => pageOf(buffer.length ? buffer.bytes / buffer.length : 1);

  // tailStep follows: the pending load, else the count while paused, else the
  // lines after the cursor.
  async function tailStep(signal) {
    if (load) return loadStep(signal);
    if (paused) {
      const wait = counted + COUNT_EVERY - now();
      if (wait > 0) await sleep(wait, signal);
      if (signal.aborted) return false;
      counted = now();
    }
    if (paused || behind) {
      const res = await ask({ after, count: true }, signal);
      if (signal.aborted) return false;
      if (res.reset) return reset();
      if (paused) {
        waiting = res.count || 0;
        tell();
        return false;
      }
      behind = false;
      if ((res.count || 0) > MAX_LINES) return reload({ gap: true });
    }
    if (!after) {
      // The store was empty, and after 0 would ask for the newest lines.
      load = { start: true };
      return true;
    }
    const res = await ask({ after, limit: page() }, signal);
    if (signal.aborted) return false;
    if (res.reset) return reset();
    const lines = linesOf(res);
    if (lines.length || skips) {
      await turn();
      if (signal.aborted) return false;
    }
    after = res.cursor;
    instance = res.instance;
    if (lines.length || skips) {
      if (!catching) arrived(lines.length);
      const shifted = add(lines) + reportSkips();
      tell({ rows: true, shifted, search: true });
    }
    if (!res.more) catching = false;
    return res.more;
  }

  // loadStep loads the newest lines, which take the place of those held.
  async function loadStep(signal) {
    const how = load;
    const res = await ask({ limit: FIRST }, signal);
    if (signal.aborted) return false;
    const lines = linesOf(res);
    load = kept = null;
    after = res.written;
    instance = res.instance;
    catching = false;
    waiting = 0;
    jobs = [];
    if (how.fresh) {
      // What serve skipped before now is no news.
      if (seen === null || seenBy !== res.instance) seen = res.skipped;
      else seen = Math.max(seen, res.skipped);
      seenBy = res.instance;
    }
    if (!how.start) {
      buffer.clear();
      notes = [];
      base = 0;
      cancelPass?.();
      coming = cancelPass = null;
      search = new LineSearch(buffer);
      search.set(text);
      active = text;
    }
    const before = buffer.length;
    if (res.more) older = { before: res.cursor, gap: !!how.gap };
    add(lines);
    if (buffer.length - before < lines.length) endBackfill(true); // over the limits already
    if (how.restart) addNotice(RESTARTED);
    if (!paused) reportSkips();
    drawn = now();
    tell({ rows: true, replaced: true, search: true });
    if (older) back.start();
    return false;
  }

  // backStep loads the lines before the oldest held one, paused or not, until
  // the limits or the store's start.
  async function backStep(signal) {
    if (!older) return false;
    const room = () => Math.max(0, buffer.maxLines - buffer.length - (older.gap ? 1 : 0));
    const full = () => room() === 0 || buffer.bytes >= buffer.maxBytes;
    if (full()) {
      tell({ rows: true, shifted: endBackfill(true) });
      return false;
    }
    // before alone never makes serve ask for a reset; upto does, when the ids
    // asked for may have been used again.
    const { before } = older;
    const res = await ask({ before, upto: before - 1, limit: Math.min(page(), room()) }, signal);
    if (signal.aborted) return false;
    if (res.reset) return reset();
    const lines = linesOf(res);
    await turn();
    if (signal.aborted) return false;
    const fit = lines.slice(Math.max(0, lines.length - room()));
    const { added } = buffer.prepend(fit);
    let shifted = came(added);
    older.before = res.cursor;
    const left = res.more || added < lines.length;
    const more = left && added === lines.length && !full();
    if (!more) shifted += endBackfill(left);
    tell({ rows: true, shifted, search: true });
    return more;
  }

  // endBackfill returns how many rows it added: after a gap, with lines left
  // out, the row that says so.
  function endBackfill(left) {
    const gap = older?.gap && left;
    older = null;
    if (!gap || !buffer.length) return 0;
    const { added } = buffer.prepend([{ id: buffer.at(0).id, notice: GAP }]);
    if (added) notes.unshift(base - 1);
    return came(added);
  }

  // fillStep fetches one stretch of the first job's column, the newest first:
  // that is where the reader usually is. A record's id holds its day, so an id
  // less one is never 0, which would mean "no cursor".
  async function fillStep(signal) {
    const job = jobs[0];
    if (!job) return false;
    if (!job.after) {
      const low = above(job.first - 1);
      const end = above(job.upto) - 1;
      if (end < low) {
        jobs.shift();
        research();
        tell();
        return jobs.length > 0;
      }
      job.floor = job.after = buffer.at(Math.max(low, end - job.page + 1)).id - 1;
    }
    const res = await ask({ after: job.after, upto: job.upto, limit: job.page }, signal, [job.path]);
    if (signal.aborted) return false;
    if (res.reset) return reset();
    await turn();
    if (signal.aborted) return false;
    const rows = linesOf(res).map(({ id, cells, bad, sev }) => [id, cells[0], !!bad, sev]);
    buffer.fillColumn(job.path, rows);
    // The first answer is small, for it alone tells how wide the column is.
    if (rows.length) job.page = pageOf(rows.reduce((sum, r) => sum + r[1].length, 0) / rows.length);
    if (res.more) job.after = res.cursor;
    else {
      job.upto = job.floor;
      job.after = 0;
    }
    tell({ rows: true, shifted: fit() });
    return true;
  }

  // ---- lines ----

  function linesOf({ columns, rows }) {
    return rows.map((row) => ({
      id: row.id,
      cells: row.c.map((v, i) => cellText(String((row.bad?.includes(i) ? v : format(columns[i], v, row)) ?? ""))),
      bad: row.bad?.length ? row.bad : null,
      sev: row.sev || 0,
    }));
  }

  // above is the index of the first line with an id over id.
  function above(id) {
    let lo = 0, hi = buffer.length;
    while (lo < hi) {
      const mid = (lo + hi) >> 1;
      if (buffer.at(mid).id > id) hi = mid;
      else lo = mid + 1;
    }
    return lo;
  }

  const searches = () => (coming ? [search, coming] : [search]);

  // add appends lines and returns how the rows above shifted.
  function add(lines) {
    const { added, dropped } = buffer.append(lines);
    let shifted = 0;
    if (dropped) {
      shifted = -went(dropped);
      // The rest of an older answer would no longer join the oldest line.
      back.stop();
    }
    for (const s of searches()) s.added(added);
    if (dropped) shifted += endBackfill(true);
    return shifted;
  }

  function addNotice(notice) {
    buffer.notice(notice);
    notes.push(base + buffer.length - 1);
    for (const s of searches()) s.added(1);
    return add([]);
  }

  function reportSkips() {
    if (!skips) return 0;
    const n = skips;
    skips = 0;
    return addNotice(skippedText(n));
  }

  // went accounts for n lines gone from the front, and came for n lines added
  // there; each returns how many of them were rows on show.
  function went(n) {
    const rows = rowOf(n);
    base += n;
    const end = base + buffer.length;
    notes = notes.filter((at) => at >= base && at < end);
    for (const s of searches()) s.dropped(n);
    return rows;
  }

  function came(n) {
    base -= n;
    for (const s of searches()) s.prepended(n);
    return rowOf(n);
  }

  // fit brings the buffer back within its bytes after a column grew. Paused,
  // the lines farthest from the reader go, whichever end they are at.
  function fit() {
    if (buffer.bytes <= buffer.maxBytes) return 0;
    if (!paused) return add([]);
    const p = shown();
    const end = buffer.length - 1; // for a search without matches
    const first = count() ? index(p.first) : end, last = count() ? index(p.last) : end;
    const { front, back: cut } = buffer.trim(first, { first, last });
    if (!front && !cut) return 0;
    const shifted = -went(front);
    back.stop();
    if (cut) {
      // The lines gone from the end are new again.
      after = Math.min(after, buffer.lastId);
      poke();
    }
    return shifted + endBackfill(true);
  }

  // ---- rows and search ----

  const filtering = () => active !== "" && !find;

  function count() {
    return filtering() ? search.count + notes.length : buffer.length;
  }

  // rowOf is the row of line i, or of the first line on show after it.
  function rowOf(i) {
    return filtering() ? search.before(i) + lowerBound(notes, i + base) : i;
  }

  // index is the buffer index of row k, or -1.
  function index(k) {
    if (k < 0 || k >= count()) return -1;
    if (!filtering()) return k;
    // The first notice at row k or below it.
    let lo = 0, hi = notes.length;
    while (lo < hi) {
      const mid = (lo + hi) >> 1;
      if (rowOf(notes[mid] - base) < k) lo = mid + 1;
      else hi = mid;
    }
    if (lo < notes.length && rowOf(notes[lo] - base) === k) return notes[lo] - base;
    return search.nth(k - lo);
  }

  // shown is the rows on show, or the last one when the list has none yet.
  function shown() {
    const end = Math.max(0, count() - 1);
    const p = place?.();
    if (!p || p.last < p.first) return { first: end, last: end };
    return { first: Math.min(p.first, end), last: Math.min(p.last, end) };
  }

  // keeping makes a change to which lines are rows, and returns how the
  // reader's place shifted.
  function keeping(change) {
    const { first } = shown();
    const i = index(first);
    change();
    return i < 0 ? 0 : rowOf(i) - first;
  }

  // research searches the lines anew, a few ms at a time. The matches on show
  // stay until all lines are searched, so rows never come and go meanwhile.
  function research() {
    cancelPass?.();
    cancelPass = null;
    const s = (coming = new LineSearch(buffer));
    s.set(text);
    const pass = s.run({ slice: 1000 });
    const step = () => {
      cancelPass = null;
      const until = now() + SEARCH_FOR;
      while (text && !pass.next().done) {
        if (now() < until) continue;
        cancelPass = later(step, 0);
        return;
      }
      const was = filtering();
      const shifted = keeping(() => {
        search = s;
        active = text;
        coming = null;
      });
      tell({ rows: was || filtering(), shifted, search: true });
    };
    step();
  }

  // useColumns gives the lines the cells of paths; new ones wait to be filled.
  function useColumns(paths) {
    const had = buffer.columns;
    if (had.length === paths.length && had.every((p, i) => p === paths[i])) return false;
    const filling = jobs[0]?.path;
    const added = buffer.setColumns(paths);
    jobs = jobs.filter((j) => paths.includes(j.path));
    if (jobs[0]?.path !== filling) fill.stop();
    if (buffer.lastId) {
      for (const path of added) jobs.push({ path, first: buffer.firstId, upto: buffer.lastId, after: 0, floor: 0, page: FIRST });
    }
    return true;
  }

  // ---- status ----

  function arrived(n) {
    if (!n) return;
    arrivals.push([now(), n]);
    rateTimer ??= later(rateTick, 1000);
  }

  // rateTick lets the rate sink when nothing more arrives.
  function rateTick() {
    rateTimer = null;
    if (!arrivals.length) return;
    tell();
    if (arrivals.length) rateTimer = later(rateTick, 1000);
  }

  function perSecond() {
    const from = now() - RATE_OVER;
    arrivals = arrivals.filter(([t]) => t > from);
    if (!arrivals.length) return 0;
    const n = arrivals.reduce((sum, [, k]) => sum + k, 0);
    return Math.max(1, Math.round((n * 1000) / Math.max(1000, now() - arrivals[0][0])));
  }

  function state() {
    if (stopped) return "stopped";
    if (paused) return "paused";
    if (offline || failing.size) return "reconnecting";
    return load ? "loading" : "live";
  }

  return {
    // open shows another query, following: q without its columns. The old lines
    // stay until the first answer, and for good when serve refuses q.
    open(q, columns) {
      halt();
      // Until an open is answered, the lines are still the query's before it.
      if (query && !load?.fresh) kept = { query, load, older, stale };
      query = q;
      closed = stopped = paused = false;
      waiting = skips = 0;
      arrivals = [];
      if (useColumns(columns)) research();
      reload({ fresh: true });
      tell({ rows: true });
    },
    // goBack returns, after a refusal, to the query that the lines held belong
    // to, and reports whether there is one. When serve refused open's, it goes
    // on with the one before: nothing of it has changed since. When serve
    // refused the lines' own query, which it had answered before (a field's
    // type changed), the feed stays stopped, and paused as it was, until resume.
    goBack() {
      if (!stopped) return false;
      if (!kept) return !load?.fresh;
      const was = kept;
      kept = null;
      ({ query, load, older } = was);
      stopped = false;
      behind = catching = true;
      if (was.stale) reload({ restart: true });
      else go();
      tell();
      return true;
    },
    // close stops every request and keeps the lines; onVisible or resume goes on.
    close() {
      closed = true;
      halt();
    },
    // onData is the event stream's data event, onInstance its instance event,
    // onOffline its loss.
    onData({ skipped }) {
      // Before open's lines are there, none of it is news.
      if (seen !== null && skipped > seen && !load?.fresh) skips += skipped - seen;
      seen = skipped;
      if (offline) {
        offline = false;
        tell();
      }
      poke();
    },
    onInstance(id) {
      if (seenBy !== null && id !== seenBy) seen = 0;
      seenBy = id;
      behind = true;
      if (offline) {
        offline = false;
        tell();
      }
      for (const l of lanes) l.wake();
    },
    onOffline() {
      if (offline) return;
      offline = behind = true;
      tell();
    },
    // onVisible is for a page or view on show again.
    onVisible() {
      closed = false;
      behind = catching = true;
      go();
    },
    pause(why = "") {
      if (paused || !query) return;
      paused = true;
      reason = why;
      waiting = 0;
      arrivals = [];
      // open's load goes on: it was asked for. Any other would change the lines
      // on show, so it waits for resume, which finds the reason for it again.
      // Lines on their way are counted instead.
      if (load && !load.fresh) {
        halt();
        stale = !!load.restart;
        load = null;
        go();
      } else if (!load && tail.busy) {
        tail.stop();
        poke();
      }
      tell();
    },
    // resume follows again. After a refusal it asks once more.
    resume() {
      if (!query || !(paused || stopped)) return;
      const far = waiting > MAX_LINES;
      paused = stopped = closed = false;
      waiting = 0;
      if (load) go();
      else if (stale) reload({ restart: true });
      else if (far) reload({ gap: true });
      else {
        behind = catching = true;
        tail.stop();
        go();
      }
      tell();
    },
    get paused() { return paused; },
    // setColumns keeps the place. Requests on their way have the old columns,
    // so they are asked again.
    setColumns(paths) {
      if (!useColumns(paths)) return;
      for (const l of [tail, back]) {
        if (l.busy) l.stop();
      }
      const shifted = fit();
      go();
      tell({ rows: true, shifted });
      research();
    },
    setSearch(s) {
      if (s === text) return;
      text = s;
      research();
      if (coming) tell();
    },
    // setFind chooses Find (every line is a row) or Filter.
    setFind(on) {
      if (on === find) return;
      const shifted = keeping(() => { find = on; });
      tell({ rows: true, shifted, search: true });
    },
    buffer,
    get search() { return search; },
    get text() { return text; },
    get count() { return count(); },
    index,
    rowOf,
    status() {
      return {
        state: state(),
        reason: paused ? reason : "",
        // What serve answered instead of lines; "" when it can't be reached.
        error: [...failing.values()].map((e) => e.detail).find(Boolean) ?? "",
        stale, // paused, and the ids held may name other records now
        held: buffer.length,
        waiting: Math.min(waiting, MAX_LINES),
        waitingCapped: waiting > MAX_LINES,
        perSecond: perSecond(),
        backfilling: older !== null,
        filling: jobs[0]?.path ?? "",
        searching: coming !== null,
        matches: search.count,
      };
    },
  };
}
