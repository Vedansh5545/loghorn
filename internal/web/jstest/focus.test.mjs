import test from "node:test";
import assert from "node:assert/strict";
import { focus, focusFromPage, focusKey, focusParts } from "../static/focus.js";
import { formatPageURL, parsePageURL } from "../static/pageurl.js";

const read = (path, search = "") => focusFromPage(parsePageURL(path, search).page);

test("focusFromPage takes the mode from the path, and only what the URL gives", () => {
  assert.deepEqual(read("/app/shop"), { tests: false, constraints: {} });
  assert.deepEqual(read("/tests/shop"), { tests: true, constraints: {} });
  assert.deepEqual(read("/app/shop", "?env=local/dev&branch=a%2Fb%23c"), { tests: false, constraints: { env: "local/dev", branch: "a/b#c" } });
  assert.deepEqual(read("/tests/shop", "?env=*"), { tests: true, constraints: { env: "*" } });
});
test("no branch= is not the null branch", () => {
  assert.equal("branch" in read("/app/shop").constraints, false);
  assert.equal(read("/app/shop", "?branch=").constraints.branch, null);
  for (const branch of [undefined, null, "all", "a/b#c&d=e", '<b>"x"</b>', "a+b c", "(no branch)"]) {
    const [path, search = ""] = formatPageURL({ app: "shop", branch }).split("?");
    assert.equal(read(path, search).constraints.branch, branch);
  }
});
test("with no focus yet there is only the mode", () => {
  assert.deepEqual(focusParts(), { tests: false, env: undefined, branch: undefined });
  const app = focusKey();
  focus.tests = true;
  assert.notEqual(focusKey(), app);
  focus.tests = false;
});
