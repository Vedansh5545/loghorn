import test from "node:test";
import assert from "node:assert/strict";
import { ALL_ENVS, DEV_APP, DEV_TEST, ENV_FILTER_MIN, FOCUS_FACETS, envList, filterEnvs, defaultEnv, pickEnv, envFromParams, testsFromParams, namesMode, firstFocus, onlyAppMode, dropLegacyFocus, isWorktree, nextFocus, worktreeLabels } from "../static/envs.js";

test("constants", () => {
  assert.equal(ALL_ENVS, "*");
  assert.equal(DEV_APP, "dev/app");
  assert.equal(DEV_TEST, "dev/test");
  assert.equal(ENV_FILTER_MIN, 6);
});
test("envList orders latest arrival first", () => {
  assert.deepEqual(envList([{ value: "dev/app", seq: 10 }, { value: "dev/test", seq: 20 }, { value: null, seq: 30 }]), ["dev/test", "dev/app"]);
});
test("envList ranks by arrival, not by a future record time", () => {
  const vs = [{ value: "local/local", last: "2027-01-04T19:39:24Z", seq: 10 }, { value: "local/dev", last: "2026-12-12T00:21:04Z", seq: 20 }];
  assert.deepEqual(envList(vs), ["local/dev", "local/local"]);
  assert.equal(defaultEnv(envList(vs)), "local/dev");
});
test("envList breaks ties by text and survives junk", () => {
  assert.deepEqual(envList([{ value: "b", seq: 5 }, { value: "a", seq: 5 }, null, { value: "" }]), ["a", "b"]);
  assert.deepEqual(envList(null), []);
});
test("defaultEnv prefers the newest local env", () => {
  assert.equal(defaultEnv(["gcp/staging", "local/dev", "local/test"]), "local/dev");
  assert.equal(defaultEnv(["gcp/staging", "aws/prod"]), "gcp/staging");
  assert.equal(defaultEnv([]), "");
});
test("pickEnv keeps a listed env or All, drops an unknown one", () => {
  assert.equal(pickEnv("gcp/staging", ["local/dev", "gcp/staging"]), "gcp/staging");
  assert.equal(pickEnv("*", ["local/dev"]), "*");
  assert.equal(pickEnv("production", ["gcp/staging", "local/dev"]), "local/dev"); // retired deployment value
  assert.equal(pickEnv(null, ["gcp/staging", "local/dev"]), "local/dev"); // not chosen
  assert.equal(pickEnv("", ["gcp/staging"]), "gcp/staging");
});
test("legacy env values become a mode", () => {
  assert.equal(testsFromParams(new URLSearchParams("env=dev/test")), true);
  assert.equal(testsFromParams(new URLSearchParams("tests=only")), true);
  assert.equal(testsFromParams(new URLSearchParams("mode=tests&env=gcp/staging")), true);
  assert.equal(testsFromParams(new URLSearchParams("env=dev/app")), false);
  assert.equal(envFromParams(new URLSearchParams("env=dev/test")), null);
  assert.equal(envFromParams(new URLSearchParams("env=gcp/staging")), "gcp/staging");
  const p = new URLSearchParams("env=dev/app&repo=r"); dropLegacyFocus(p);
  assert.equal(p.has("env"), false);
});
test("envFromParams reads env=, never the old tests=only", () => {
  assert.equal(envFromParams(new URLSearchParams("run=all&tests=only")), null);
  assert.equal(envFromParams(new URLSearchParams("run=all&env=local/dev&tests=only")), "local/dev");
  assert.equal(envFromParams(new URLSearchParams("run=all")), null);
  assert.equal(envFromParams(new URLSearchParams("run=all&env=")), null);
  assert.equal(envFromParams(new URLSearchParams("run=all&env=*")), "*");
});
test("namesMode: mode=, tests= and the old dev/* envs name a mode", () => {
  assert.equal(namesMode(new URLSearchParams("mode=tests")), true);
  assert.equal(namesMode(new URLSearchParams("tests=only")), true);
  assert.equal(namesMode(new URLSearchParams("env=dev/app")), true);
  assert.equal(namesMode(new URLSearchParams("env=dev/test")), true);
  assert.equal(namesMode(new URLSearchParams("env=local/dev&repo=r")), false);
});
test("firstFocus: a link that names only app mode never opens on test data", () => {
  const app = { tests: false, constraints: { env: "gcp/staging" } };
  const tests = { tests: true, constraints: { env: "local/dev" } };
  const only = new URLSearchParams("mode=app");
  assert.equal(onlyAppMode(only), true);
  assert.equal(onlyAppMode(new URLSearchParams("mode=app&env=local/dev")), false);
  assert.equal(onlyAppMode(new URLSearchParams("mode=tests")), false);
  assert.equal(onlyAppMode(new URLSearchParams("")), false);
  const open = { tests: false, constraints: {}, open: true };
  assert.deepEqual(firstFocus(open, tests), { tests: false, constraints: {} });
  assert.deepEqual(firstFocus(open, app), app); // the app's place is kept
  assert.deepEqual(firstFocus(open, null), { tests: false, constraints: {} });
  assert.equal(firstFocus(tests, app), tests); // a link with a place of its own
});
test("filterEnvs matches case-insensitively", () => {
  assert.deepEqual(filterEnvs(["local/dev", "local/test", "gcp/staging"], "TEST"), ["local/test"]);
  assert.deepEqual(filterEnvs(["local/dev", "gcp/staging"], ""), ["local/dev", "gcp/staging"]);
});
test("dropLegacyFocus deletes the legacy keys", () => {
  const p = new URLSearchParams("app=shop&run=this&at=2026-01-01T00:00:00Z&branch=main");
  assert.equal(dropLegacyFocus(p), true);
  assert.equal(p.toString(), "app=shop&branch=main");
  const q = new URLSearchParams("app=shop&branch=main");
  assert.equal(dropLegacyFocus(q), false);
  assert.equal(q.toString(), "app=shop&branch=main");
});
test("dropLegacyFocus drops tests and a dev/* env after testsFromParams read them", () => {
  const p = new URLSearchParams("app=shop&tests=only");
  assert.equal(testsFromParams(p), true);
  assert.equal(dropLegacyFocus(p), true);
  assert.equal(p.toString(), "app=shop");
  const q = new URLSearchParams("app=shop&env=dev/test&branch=main");
  assert.equal(testsFromParams(q), true);
  assert.equal(dropLegacyFocus(q), true);
  assert.equal(q.toString(), "app=shop&branch=main");
  const r = new URLSearchParams("app=shop&env=local/dev");
  assert.equal(dropLegacyFocus(r), false);
  assert.equal(r.get("env"), "local/dev");
});
test("dropLegacyFocus drops host, commit, and service beside app", () => {
  const p = new URLSearchParams("app=shop&host=h&service=s&commit=c&branch=main");
  assert.equal(dropLegacyFocus(p), true);
  assert.equal(p.toString(), "app=shop&branch=main");
  const q = new URLSearchParams("service=shop"); // the app alias
  assert.equal(dropLegacyFocus(q), false);
  assert.equal(q.toString(), "service=shop");
});
test("FOCUS_FACETS are env, repo, branch", () => {
  assert.deepEqual(FOCUS_FACETS, ["env", "repo", "branch"]);
});
const wt = { env: "local/dev", repo: "r", branch: "main" };
const at = (constraints, tests = false) => ({ tests, constraints });
test("picking a mode clears env and worktree, keeps the app", () => {
  const f = nextFocus({ tests: false, constraints: { env: "local/dev", repo: "r", branch: "b" } }, "tests", true, []);
  assert.equal(f.tests, true);
  assert.deepEqual(f.constraints, {});
  assert.deepEqual(nextFocus(at(wt, true), "tests", false, []), at({}));
});
test("nextFocus: All environments clears the worktree", () => {
  assert.deepEqual(nextFocus(at(wt), "env", ALL_ENVS, []), at({ env: "*" }));
});
test("nextFocus: env and worktree picks keep the mode", () => {
  assert.deepEqual(nextFocus(at(wt, true), "env", ALL_ENVS, []), at({ env: "*" }, true));
  assert.deepEqual(nextFocus(at(wt, true), "worktree", null, []), at({ env: "local/dev" }, true));
});
test("nextFocus: a new env keeps a worktree it lists, drops one it lacks", () => {
  assert.deepEqual(nextFocus(at(wt), "env", "gcp/staging", [{ values: { repo: "r", branch: "main" } }]), at({ env: "gcp/staging", repo: "r", branch: "main" }));
  assert.deepEqual(nextFocus(at(wt), "env", "gcp/staging", []), at({ env: "gcp/staging" }));
  assert.deepEqual(nextFocus(at(wt), "env", "gcp/staging", [{ values: { repo: "r2", branch: "main" } }]), at({ env: "gcp/staging" }));
  assert.deepEqual(nextFocus(at({ env: "local/dev", repo: null, branch: "x" }), "env", "gcp/staging", [{ values: { repo: null, branch: "x" } }]), at({ env: "gcp/staging", repo: null, branch: "x" }));
  assert.deepEqual(nextFocus(at({ env: "*" }), "env", "gcp/staging", [{ values: { repo: "r", branch: "main" } }]), at({ env: "gcp/staging" }));
});
test("nextFocus: a worktree sets repo and branch, All worktrees clears them", () => {
  assert.deepEqual(nextFocus(at(wt), "worktree", { repo: null, branch: "x" }, []), at({ env: "local/dev", repo: null, branch: "x" }));
  assert.deepEqual(nextFocus(at(wt), "worktree", { branch: "x" }, []), at({ env: "local/dev", repo: null, branch: "x" }));
  assert.deepEqual(nextFocus(at(wt), "worktree", null, []), at({ env: "local/dev" }));
});
test("worktreeLabels adds the repo where branches repeat", () => {
  const pairs = [{ values: { repo: "https://h/x/r1.git", branch: "main" } }, { values: { repo: "git@h:x/r2", branch: "main" } }, { values: { repo: "r1", branch: null } }];
  assert.deepEqual(worktreeLabels(pairs), ["main · r1", "main · r2", "(no branch)"]);
  assert.deepEqual(worktreeLabels([{ values: { repo: "r1", branch: "main" } }]), ["main"]);
});
test("isWorktree needs a repo or a branch", () => {
  assert.equal(isWorktree({ repo: null, branch: null }), false);
  assert.equal(isWorktree({}), false);
  assert.equal(isWorktree({ repo: "r", branch: null }), true);
  assert.equal(isWorktree({ repo: null, branch: "b" }), true);
  assert.equal(isWorktree(null), false);
});
