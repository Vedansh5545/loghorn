// livebench.mjs measures the Live view in the installed Chrome, over the demo:
//
//	go build -o /tmp/lhdemo ./internal/web/demo
//	PLAYWRIGHT=<folder of the npm package playwright> \
//	  node internal/web/demo/livebench.mjs /tmp/lhdemo [OUTDIR] [SCENARIO...]
//
// It starts a demo of its own for each part, with a temporary HOME, on port
// 18791, and prints one JSON line per scenario: enter, backfill, follow,
// scroll, filter, find, addcolumn, heap, wide (all by default). OUTDIR gets the
// raw traces, which DevTools' Performance panel opens. Chrome runs
// headless; --visible, anywhere, opens its window, where a click would open a
// line and pause. SLOWER=4 slows the page's CPU down fourfold.
// docs/reviews/2026-12-27-live-view-performance.md says what the numbers mean.

import { spawn } from "node:child_process";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { createRequire } from "node:module";
import { tmpdir } from "node:os";
import path from "node:path";

const args = process.argv.slice(2);
const visible = args.includes("--visible");
const [demo, outDir, ...only] = args.filter((a) => a !== "--visible");
if (!demo || !process.env.PLAYWRIGHT) {
  console.error("usage: PLAYWRIGHT=DIR node livebench.mjs DEMO [OUTDIR] [SCENARIO...] [--visible]");
  process.exit(2);
}
const { chromium } = createRequire(import.meta.url)(process.env.PLAYWRIGHT);
const PORT = 18791, BASE = `http://127.0.0.1:${PORT}`;
const LOGS = BASE + "/app/synthetic/logs";
const COLUMNS = ["timestamp", "severity_text", "module", "message"];
const wants = (s) => !only.length || only.includes(s);
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const round = (n, d = 1) => Math.round(n * 10 ** d) / 10 ** d;
const report = (scenario, o) => console.log(JSON.stringify({ scenario, ...o }));
if (outDir) mkdirSync(outDir, { recursive: true });
const home = mkdtempSync(path.join(tmpdir(), "livebench-"));

async function until(f, what, ms = 60000) {
  for (const end = Date.now() + ms; Date.now() < end; await sleep(50)) {
    const v = await f().catch(() => null);
    if (v) return v;
  }
  throw new Error("timed out: " + what);
}

async function startDemo(...args) {
  if (await fetch(BASE).then(() => true, () => false)) throw new Error("port " + PORT + " is taken");
  // XDG_CONFIG_HOME would win over HOME, and lead to the user's own config.
  const { XDG_CONFIG_HOME: _, ...env } = process.env;
  const p = spawn(demo, ["-port", String(PORT), ...args], { cwd: home, env: { ...env, HOME: home }, stdio: ["ignore", "ignore", "inherit"] });
  const exited = new Promise((r) => { p.on("exit", r); });
  await until(async () => (await fetch(BASE + "/api/session")).ok, "demo");
  return () => {
    p.kill("SIGINT");
    return exited;
  };
}

// ---- traces ----

const CATEGORIES = ["devtools.timeline", "disabled-by-default-devtools.timeline", "disabled-by-default-devtools.timeline.stack", "devtools.timeline.frame", "disabled-by-default-devtools.timeline.frame", "v8", "blink.user_timing", "toplevel"];
const SCRIPT = new Set(["FunctionCall", "EvaluateScript", "FireAnimationFrame", "TimerFire", "EventDispatch", "BlinkScheduler_PerformMicrotaskCheckpoint", "v8.evaluateModule", "MinorGC", "MajorGC"]);
const STYLE = new Set(["UpdateLayoutTree"]), LAYOUT = new Set(["Layout"]);

async function traced(cdp, name, act) {
  const events = [];
  const take = (e) => events.push(...e.value);
  cdp.on("Tracing.dataCollected", take);
  await cdp.send("Tracing.start", { traceConfig: { includedCategories: CATEGORIES, excludedCategories: ["*"] }, transferMode: "ReportEvents" });
  const result = await act();
  const done = new Promise((r) => cdp.once("Tracing.tracingComplete", r));
  await cdp.send("Tracing.end");
  await done;
  cdp.off("Tracing.dataCollected", take);
  if (outDir) writeFileSync(path.join(outDir, name + ".json"), JSON.stringify({ traceEvents: events }));
  return { result, ...digest(events) };
}

// union is the time covered by events, which may nest.
function union(events) {
  let sum = 0, end = -Infinity;
  for (const e of [...events].sort((a, b) => a.ts - b.ts)) {
    const to = e.ts + e.dur;
    if (to <= end) continue;
    sum += to - Math.max(e.ts, end);
    end = to;
  }
  return sum / 1000;
}

function percentile(a, p) {
  const s = [...a].sort((x, y) => x - y);
  return s.length ? round(s[Math.min(s.length - 1, Math.floor(s.length * p))]) : 0;
}

// digest is a trace in numbers, for the main thread of the page.
function digest(events) {
  const work = events.filter((e) => e.ph === "X" && (SCRIPT.has(e.name) || STYLE.has(e.name) || LAYOUT.has(e.name)));
  const per = new Map();
  for (const e of work) per.set(e.pid + ":" + e.tid, (per.get(e.pid + ":" + e.tid) ?? 0) + 1);
  const main = [...per].sort((a, b) => b[1] - a[1])[0]?.[0];
  const mine = (e) => e.pid + ":" + e.tid === main;
  const own = work.filter(mine).sort((a, b) => a.ts - b.ts);
  const tasks = events.filter((e) => mine(e) && e.ph === "X" && e.name === "RunTask");
  const starts = events.filter((e) => mine(e) && e.name === "BeginMainThreadFrame").map((e) => e.ts).sort((a, b) => a - b);
  // A frame's work is what ran from its start to the next frame's: the tasks
  // between two frames hold the next one up as much as its own do.
  const perFrame = (list) => {
    list = [...list].sort((a, b) => a.ts - b.ts);
    let k = 0;
    while (k < list.length && list[k].ts < starts[0]) k++;
    return starts.map((_, i) => {
      const inside = [];
      for (; k < list.length && list[k].ts < (starts[i + 1] ?? Infinity); k++) inside.push(list[k]);
      return union(inside);
    });
  };
  // busy counts all main-thread tasks, painting and JSON parsing among them.
  const frames = perFrame(own), busy = perFrame(tasks);
  const layouts = own.filter((e) => LAYOUT.has(e.name)), styles = own.filter((e) => STYLE.has(e.name));
  const script = own.filter((e) => SCRIPT.has(e.name));
  const nested = (e) => script.some((s) => s.ts <= e.ts && s.ts + s.dur >= e.ts + e.dur);
  const forced = [...layouts, ...styles].filter(nested);
  const where = {};
  for (const e of forced) {
    const f = (e.args.beginData?.stackTrace ?? e.args.data?.stackTrace)?.[0];
    const at = e.name + " " + (f ? `${f.functionName}@${f.url.split("/").pop()}:${f.lineNumber}` : "?");
    where[at] = (where[at] ?? 0) + 1;
  }
  // How long each request of the feed took, from sending to the last byte.
  const sent = new Map(), requests = [];
  for (const e of [...events].sort((a, b) => a.ts - b.ts)) {
    const id = e.args?.data?.requestId;
    if (e.name === "ResourceSendRequest" && e.args.data.url.endsWith("/api/live")) sent.set(id, e.ts);
    if (e.name === "ResourceFinish" && sent.has(id)) requests.push((e.ts - sent.get(id)) / 1000);
  }
  return {
    requests: requests.length, requestP50: percentile(requests, 0.5), requestMax: round(Math.max(0, ...requests)),
    frames: frames.length, frameP50: percentile(frames, 0.5), frameP99: percentile(frames, 0.99), frameMax: round(Math.max(0, ...frames)),
    framesOver16: frames.filter((f) => f > 16).length, busyP99: percentile(busy, 0.99), busyMax: round(Math.max(0, ...busy)),
    taskMax: round(Math.max(0, ...tasks.map((t) => t.dur / 1000))), tasksOver50: tasks.filter((t) => t.dur > 50000).length,
    scriptMs: round(union(script)), styleMs: round(union(styles)), layoutMs: round(union(layouts)), layouts: layouts.length,
    layoutDirtyMax: Math.max(0, ...layouts.map((e) => e.args.beginData?.dirtyObjects ?? 0)),
    layoutTotalMax: Math.max(0, ...layouts.map((e) => e.args.beginData?.totalObjects ?? 0)),
    styleElementsMax: Math.max(0, ...styles.map((e) => e.args.elementCount ?? 0)),
    forced: forced.length, forcedMs: round(forced.reduce((s, e) => s + e.dur / 1000, 0)), ...(forced.length && { forcedAt: where }),
  };
}

// ---- the page ----

const status = (p) => p.evaluate(() => ({
  state: document.getElementById("live").dataset.state,
  held: Number(/([\d,.]+) lines? held/.exec(document.getElementById("live-info").textContent)?.[1].replace(/\D/g, "") ?? 0),
  info: document.getElementById("live-info").textContent, count: document.getElementById("live-count").textContent,
}));
const full = (p, held = 50000) => until(async () => {
  const s = await status(p);
  return s.held >= held && !/loading/.test(s.info) && s;
}, "backfill");

const liveURL = (columns) => LOGS + "?view=live&q=" + encodeURIComponent(JSON.stringify({ columns }));

async function openLive(p, columns = COLUMNS) {
  await p.goto(liveURL(columns));
  await p.waitForSelector(".ll-row");
}

async function heap(cdp) {
  await cdp.send("HeapProfiler.enable");
  for (let i = 0; i < 3; i++) await cdp.send("HeapProfiler.collectGarbage");
  await cdp.send("HeapProfiler.disable");
  return (await cdp.send("Runtime.getHeapUsage")).usedSize / 1048576;
}

// text is the lines' cells as the buffer counts them, in MB.
const text = (p) => p.evaluate(async () => {
  const { liveBuffer } = await import("/static/live.js");
  return liveBuffer().bytes / 1048576;
});

// typed types "timeout" and returns how long after each key the result for that
// text was on screen: the match count redrawn, and the frame after it over.
async function typed(p) {
  await p.fill("#search", "");
  await sleep(500);
  await p.evaluate(() => {
    const box = document.getElementById("search"), out = document.getElementById("live-count");
    window.took = [];
    box.addEventListener("input", (window.onKey = (e) => {
      const at = e.timeStamp, want = box.value;
      const look = () => {
        if (box.value !== want) return void window.took.push(null); // the next key came first
        if (/searching/.test(out.textContent) || !out.textContent) return void requestAnimationFrame(look);
        const { port1, port2 } = new MessageChannel();
        port1.onmessage = () => window.took.push(performance.now() - at);
        requestAnimationFrame(() => port2.postMessage(0));
      };
      look();
    }));
  });
  await p.focus("#search");
  for (const c of "timeout") {
    await p.keyboard.type(c);
    await sleep(300);
  }
  await sleep(500);
  const count = (await status(p)).count;
  const took = await p.evaluate(() => {
    document.getElementById("search").removeEventListener("input", window.onKey);
    return window.took;
  });
  return { resultMs: took.map((t) => t === null ? null : round(t)), count };
}

// drawnShare says how many of the pictures lack rows: a row's text leaves
// pixels unlike the background in each stretch of 3 rows.
async function drawnShare(p, shots, box) {
  const look = await p.context().newPage();
  let blank = 0, worst = 0;
  for (const data of shots) {
    const share = await look.evaluate(async ({ data, box }) => {
      const img = await createImageBitmap(await (await fetch("data:image/png;base64," + data)).blob());
      const scale = img.width / 1440, c = new OffscreenCanvas(img.width, img.height).getContext("2d");
      c.drawImage(img, 0, 0);
      const h = Math.floor(66 * scale), top = Math.ceil((box.y + 24) * scale);
      let n = 0, empty = 0;
      for (let y = top; y + h < Math.min(img.height, (box.y + box.height) * scale); y += h, n++) {
        const px = new Uint32Array(c.getImageData(box.x * scale + 4, y, 400 * scale, h).data.buffer);
        const first = px[0];
        if (px.every((v) => v === first)) empty++;
      }
      return empty / n;
    }, { data, box });
    if (share) blank++;
    if (share > worst && outDir) writeFileSync(path.join(outDir, "blank.png"), Buffer.from(data, "base64"));
    worst = Math.max(worst, share);
  }
  await look.close();
  return { pictures: shots.length, withBlankPart: blank, worstBlankShare: round(worst, 2) };
}

// ---- scenarios ----

const browser = await chromium.launch({ channel: "chrome", headless: !visible });
let stop = async () => {};
const newPage = async () => {
  const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 } });
  const p = await ctx.newPage();
  p.on("pageerror", (e) => console.error("page error:", e));
  const cdp = await ctx.newCDPSession(p);
  // SLOWER=4 is a machine four times slower, about a cheap laptop.
  if (process.env.SLOWER) await cdp.send("Emulation.setCPUThrottlingRate", { rate: Number(process.env.SLOWER) });
  return { p, cdp };
};
report("setup", { chrome: browser.version(), headless: !visible, slower: Number(process.env.SLOWER ?? 1) });
try {
  stop = await startDemo("-seed", "50000", "-rate", "1000");
  let { p, cdp } = await newPage();
  if (wants("enter")) {
    const ms = [];
    for (let i = 0; i < 5; i++) {
      await p.goto(LOGS);
      await p.waitForSelector("#live-open:visible");
      await sleep(1500);
      ms.push(round(await p.evaluate(() => new Promise((done) => {
        const from = performance.now();
        document.getElementById("live-open").click();
        const look = () => {
          if (!document.querySelector(".ll-row .ll-cell")?.textContent) return void requestAnimationFrame(look);
          const { port1, port2 } = new MessageChannel();
          port1.onmessage = () => done(performance.now() - from);
          requestAnimationFrame(() => port2.postMessage(0));
        };
        look();
      }))));
    }
    report("enter", { firstRowsMs: ms });
  }
  await p.goto(LOGS);
  await p.waitForSelector("#live-open:visible");
  await sleep(1000);
  const empty = await heap(cdp);
  if (wants("backfill")) {
    const { result, ...t } = await traced(cdp, "backfill", async () => {
      const from = Date.now();
      await openLive(p);
      await full(p);
      return { untilFullMs: Date.now() - from };
    });
    report("backfill", { ...result, ...t });
  } else {
    await openLive(p);
    await full(p);
  }
  await sleep(2000);
  if (wants("follow")) {
    const { result, ...t } = await traced(cdp, "follow", async () => {
      await sleep(30000);
      return status(p);
    });
    report("follow", { ...result, ...t });
  }
  if (wants("heap")) {
    const used = await heap(cdp);
    report("heap", { samplesMB: round(empty), liveMB: round(used), addedMB: round(used - empty), textMB: round(await text(p)) });
  }
  for (const mode of ["filter", "find"]) {
    if (!wants(mode)) continue;
    await p.click(`#live-mode [data-find="${mode === "find" ? 1 : 0}"]`);
    const { result, ...t } = await traced(cdp, mode, () => typed(p));
    report(mode, { ...result, ...t });
    await p.fill("#search", "");
  }
  if (wants("addcolumn")) {
    const { result, ...t } = await traced(cdp, "addcolumn", async () => {
      await p.click("[data-rail=cols]");
      const from = Date.now();
      await p.click('#colnames [data-path="request_id"]');
      const filled = () => p.evaluate(() => !/loading/.test(document.getElementById("live-info").textContent) &&
        !!document.querySelector(".ll-th[data-path=request_id]"));
      await until(filled, "column fill");
      const ms = Date.now() - from;
      await sleep(1000);
      return { filledMs: ms };
    });
    report("addcolumn", { ...result, ...t });
    await openLive(p);
    await full(p);
  }
  if (wants("scroll")) {
    await p.click("#live-pause");
    await sleep(1000);
    const box = await p.locator(".ll").boundingBox();
    const far = 50000 * 22, x = box.x + box.width / 2, y = box.y + box.height / 2;
    await sleep(500);
    const gesture = (yDistance, speed = far / 2.5) => cdp.send("Input.synthesizeScrollGesture", { x, y, yDistance, speed, gestureSourceType: "mouse" });
    // Paused at the end: up to the start and down again, as a wheel does it.
    const run = async () => {
      const from = Date.now(), top = () => p.evaluate(() => Math.round(document.querySelector(".ll").scrollTop));
      const a = await top();
      await gesture(far);
      const b = await top();
      await gesture(-far);
      return { tops: [a, b, await top()], ms: Date.now() - from };
    };
    const { result, ...t } = await traced(cdp, "scroll", run);
    report("scroll", { ...result, ...t });
    // Again, with pictures: what a reader saw of the rows, at that speed and at
    // those of a hard flick and less (5,000 px/s is about 4 screens a second).
    for (const speed of [far / 2.5, 40000, 20000, 10000, 5000]) {
      const shots = [];
      const shot = (f) => {
        shots.push(f.data);
        cdp.send("Page.screencastFrameAck", { sessionId: f.sessionId }).catch(() => {});
      };
      cdp.on("Page.screencastFrame", shot);
      await cdp.send("Page.startScreencast", { format: "png", maxWidth: 1440, maxHeight: 900 });
      await gesture(Math.min(far, speed * 2), speed);
      await gesture(-Math.min(far, speed * 2), speed);
      await cdp.send("Page.stopScreencast");
      cdp.off("Page.screencastFrame", shot);
      report("scrollseen", { pxPerSecond: Math.round(speed), ...(await drawnShare(p, shots, box)) });
    }
  }
  await p.context().close();

  if (wants("wide")) {
    await stop();
    const file = path.join(home, "wide.jsonl");
    const line = (n) => {
      const o = { time: new Date(Date.now() - 1e7 + n).toISOString(), severity: "INFO", module: "wide", message: "wide " + n, "service.name": "synthetic" };
      for (const k of ["a", "b", "c"]) o["wide_" + k] = (k + n + " lorem ipsum ").repeat(100);
      return JSON.stringify(o);
    };
    writeFileSync(file, Array.from({ length: 50000 }, (_, n) => line(n)).join("\n") + "\n");
    stop = await startDemo("-rate", "1000", file);
    ({ p, cdp } = await newPage());
    const { result, ...t } = await traced(cdp, "wide", async () => {
      await openLive(p, [...COLUMNS, "wide_a", "wide_b", "wide_c"]);
      let most = 0, s;
      await until(async () => {
        most = Math.max(most, await text(p));
        s = await status(p);
        return s.held > 1000 && !/loading/.test(s.info);
      }, "wide backfill");
      await sleep(5000);
      return { held: s.held, mostTextMB: round(Math.max(most, await text(p))) };
    });
    const used = await heap(cdp);
    report("wide", { ...result, heapAddedMB: round(used - empty), textMB: round(await text(p)), ...t });
  }
} finally {
  await browser.close();
  await stop();
  rmSync(home, { recursive: true, force: true });
}
