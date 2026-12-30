import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { defaultQuery, formatPageURL, parsePageURL, withRange } from "../static/pageurl.js";

// The cases Go's internal/pageurl tests run too.
const { defaults, cases, writes } = JSON.parse(readFileSync(new URL("../../pageurl/testdata/cases.json", import.meta.url), "utf8"));

// split is a URL's pathname and search, as location has them.
function split(url) {
  const i = url.indexOf("?");
  return i < 0 ? [url, ""] : [url.slice(0, i), url.slice(i)];
}

// wantPage is a case's page with its defaults filled in.
function wantPage(page) {
  if (page.last) return page;
  const diff = page.query || {};
  return { last: false, tests: false, app: "", env: undefined, branch: undefined, fav: undefined, span: "", focus: "", bare: false, ...page,
    query: { ...defaults[diff.source || "otel"], ...diff } };
}

// nameFirst puts the one row the path takes first, where reading it puts it.
function nameFirst(page) {
  if (page.query.source !== "otel" || !page.app) return page;
  const rows = page.query.filters;
  const own = rows.filter((f) => f.field === "name" && f.op === "=" && f.values.length === 1 && !f.or);
  if (own.length !== 1) return page;
  return { ...page, query: { ...page.query, filters: own.concat(rows.filter((f) => f !== own[0])) } };
}

test("defaultQuery is the shared defaults, a fresh copy each time", () => {
  for (const source of ["otel", "log"]) {
    assert.deepEqual(defaultQuery(source), defaults[source]);
    defaultQuery(source).columns.push("x");
    defaultQuery(source).plot.op = "sum";
    assert.deepEqual(defaultQuery(source), defaults[source]);
  }
});

for (const c of cases) {
  test("page URL: " + c.name, () => {
    const got = parsePageURL(...split(c.url));
    if (c.page === null) {
      assert.equal(got, null);
      return;
    }
    const want = wantPage(c.page);
    assert.deepEqual(got.page, want);
    if (c.error) {
      assert.equal(got.errors.length, 1);
      assert.match(got.errors[0], new RegExp("\\b" + c.error + "\\b"));
    } else {
      assert.deepEqual(got.errors, []);
    }
    const canonical = c.canonical ?? c.url;
    assert.equal(formatPageURL(got.page), canonical);
    const again = parsePageURL(...split(canonical));
    assert.deepEqual(again.errors, []);
    assert.deepEqual(again.page, want.last ? want : { ...nameFirst(want), bare: !canonical.includes("?") });
    assert.equal(formatPageURL(again.page), canonical);
  });
}

for (const c of writes) {
  test("page URL written: " + c.name, () => {
    const before = JSON.stringify(c.page);
    assert.equal(formatPageURL(c.page), c.url);
    assert.equal(JSON.stringify(c.page), before);
  });
}

test("formatPageURL writes a lone surrogate as U+FFFD", () => {
  const query = { ...defaultQuery("otel"), search: "a\ud800", filters: [{ field: "name", op: "=", values: ["\udc00🚀"] }] };
  assert.equal(formatPageURL({ app: "x\ud83d", query, env: "\ud800" }), "/app/x%EF%BF%BD/%EF%BF%BD%F0%9F%9A%80?env=%EF%BF%BD&q=%7B%22search%22:%22a%EF%BF%BD%22%7D");
});

test("withRange replaces the range and nothing else", () => {
  const href = "http://127.0.0.1:4380/app/shop/pay?env=ci&branch=&from=1h&view=table&fav=&q=%7B%22top%22:20%7D";
  const times = { from: "2026-12-26T10:00:00Z", to: "2026-12-26T11:00:00Z" };
  assert.equal(withRange(href, times), "http://127.0.0.1:4380/app/shop/pay?env=ci&branch=&from=2026-12-26T10:00:00Z&to=2026-12-26T11:00:00Z&view=table&fav=&q=%7B%22top%22:20%7D");
  // exactRange's From for all time is empty: no from.
  assert.equal(withRange(href, { from: "", to: times.to }), "http://127.0.0.1:4380/app/shop/pay?env=ci&branch=&to=2026-12-26T11:00:00Z&view=table&fav=&q=%7B%22top%22:20%7D");
  assert.equal(withRange("http://127.0.0.1:4380/app/shop", times), "http://127.0.0.1:4380/app/shop?from=2026-12-26T10:00:00Z&to=2026-12-26T11:00:00Z");
  assert.equal(withRange("http://127.0.0.1:4380/other?x=1", times), "http://127.0.0.1:4380/other?x=1");
});
