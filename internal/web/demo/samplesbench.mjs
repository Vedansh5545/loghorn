// samplesbench.mjs measures how long Samples takes to show many log rows, in
// the installed Chrome, over the demo:
//
//	go build -o /tmp/lhdemo ./internal/web/demo
//	PLAYWRIGHT=<folder of the npm package playwright> \
//	  node internal/web/demo/samplesbench.mjs /tmp/lhdemo [N...]
//
// It starts a demo of its own, with a temporary HOME, on port 18792, asks for N
// rows (1500, 2500 and 10000 by default) and prints one JSON line per N: the
// rows, the time from Apply to the frame after they were drawn, and the style
// and layout time Chrome spent in it. Chrome runs headless. The records have
// a column over 40 characters wide, so the table takes its fixed layout.

import { spawn } from "node:child_process";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { createRequire } from "node:module";
import { tmpdir } from "node:os";
import path from "node:path";

const [demo, ...args] = process.argv.slice(2);
if (!demo || !process.env.PLAYWRIGHT) {
  console.error("usage: PLAYWRIGHT=DIR node samplesbench.mjs DEMO [N...]");
  process.exit(2);
}
const sizes = args.length ? args.map(Number) : [1500, 2500, 10000];
const { chromium } = createRequire(import.meta.url)(process.env.PLAYWRIGHT);
const PORT = 18792, BASE = `http://127.0.0.1:${PORT}`;
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const home = mkdtempSync(path.join(tmpdir(), "samplesbench-"));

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
  const p = spawn(path.resolve(demo), ["-port", String(PORT), ...args], { cwd: home, env: { ...env, HOME: home }, stdio: ["ignore", "ignore", "inherit"] });
  const exited = new Promise((r) => { p.on("exit", r); });
  const stop = () => {
    p.kill("SIGINT");
    return exited;
  };
  try {
    await until(async () => (await fetch(BASE + "/api/session")).ok, "demo");
  } catch (err) {
    await stop();
    throw err;
  }
  return stop;
}

// line is log line n: eight columns, the url over 40 characters.
function line(n) {
  return JSON.stringify({
    time: new Date(Date.now() - 1e6 + n).toISOString(),
    severity_text: ["INFO", "DEBUG", "WARNING", "ERROR"][n % 4],
    message: `GET /items/${n} finished in ${n % 480} ms`,
    "service.name": "synthetic",
    module: ["api", "auth", "billing"][n % 3],
    request_id: `req-${n.toString(16).padStart(8, "0")}`,
    url: `https://example.com/catalog/items/${n}?page=${n % 9}&sort=name&lang=en`,
    status: n % 7 ? 200 : 500,
    duration_ms: n % 480,
  });
}

let stop = async () => {};
let browser;
try {
  const file = path.join(home, "rows.jsonl");
  writeFileSync(file, Array.from({ length: Math.max(...sizes) }, (_, n) => line(n)).join("\n") + "\n");
  stop = await startDemo(file);
  browser = await chromium.launch({ channel: "chrome", headless: true });
  for (const n of sizes) {
    const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 } });
    const p = await ctx.newPage();
    p.on("pageerror", (e) => console.error("page error:", e));
    await p.goto(BASE + "/app/*/logs");
    await p.waitForSelector("#body tr.row", { timeout: 60000 });
    await sleep(500);
    const cdp = await ctx.newCDPSession(p);
    await cdp.send("Performance.enable");
    const metrics = async () => Object.fromEntries((await cdp.send("Performance.getMetrics")).metrics.map((m) => [m.name, m.value]));
    const before = await metrics();
    const got = await p.evaluate(async (n) => {
      const input = document.getElementById("limit");
      input.value = String(n);
      input.dispatchEvent(new Event("change", { bubbles: true }));
      // The page may already show n rows: wait for new ones.
      const first = document.querySelector("#body tr.row");
      const rows = () => document.querySelectorAll("#body tr.row").length;
      const from = performance.now();
      document.getElementById("run-query").click();
      while (first.isConnected || rows() !== n) {
        if (performance.now() - from > 50000) throw new Error("timed out at " + rows() + " rows");
        await new Promise((r) => setTimeout(r, 4));
      }
      await new Promise((r) => requestAnimationFrame(() => setTimeout(r, 0)));
      return { rows: rows(), totalMs: Math.round(performance.now() - from), fixed: document.getElementById("table").classList.contains("fixed") };
    }, n);
    const after = await metrics();
    const ms = (name) => Math.round((after[name] - before[name]) * 1000);
    if (!got.fixed) throw new Error("no column was cut: the table is not fixed");
    console.log(JSON.stringify({ rows: got.rows, totalMs: got.totalMs, styleMs: ms("RecalcStyleDuration"), layoutMs: ms("LayoutDuration") }));
    await ctx.close();
  }
} finally {
  await browser?.close();
  await stop();
  rmSync(home, { recursive: true, force: true });
}
