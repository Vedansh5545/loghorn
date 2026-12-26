import test from "node:test";
import assert from "node:assert/strict";
import { ALL_ENVS, DEV_APP, DEV_TEST, ENV_FILTER_MIN, FOCUS_FACETS, envList, filterEnvs, defaultEnv, pickEnv, envFromParams, testsFromParams, namesMode, dropLegacyFocus, nextFocus } from "../static/envs.js";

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
test("FOCUS_FACETS are env, branch", () => {
  assert.deepEqual(FOCUS_FACETS, ["env", "branch"]);
});
const at = (constraints, tests = false) => ({ tests, constraints });
test("nextFocus: a mode clears the environment and keeps the branch", () => {
  assert.deepEqual(nextFocus(at({ env: "local/dev", branch: "main" }), "tests", true), at({ branch: "main" }, true));
  assert.deepEqual(nextFocus(at({ env: "local/dev", branch: null }, true), "tests", false), at({ branch: null }));
});
test("nextFocus: an environment keeps the mode and the branch", () => {
  assert.deepEqual(nextFocus(at({ env: "local/dev", branch: "main" }), "env", "gcp/staging"), at({ env: "gcp/staging", branch: "main" }));
  assert.deepEqual(nextFocus(at({ env: "local/dev", branch: null }, true), "env", ALL_ENVS), at({ env: "*", branch: null }, true));
});
test("nextFocus: with no branch there is no branch key", () => {
  assert.deepEqual(nextFocus(at({ env: "local/dev" }), "tests", true), at({}, true));
  assert.deepEqual(nextFocus(at({ env: "local/dev" }), "env", "gcp/staging"), at({ env: "gcp/staging" }));
  assert.deepEqual(nextFocus(null, "env", "local/dev"), at({ env: "local/dev" }));
  assert.deepEqual(nextFocus(null, "tests", true), at({}, true));
});
