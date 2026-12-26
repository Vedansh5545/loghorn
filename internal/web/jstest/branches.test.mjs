import test from "node:test";
import assert from "node:assert/strict";
import { NO_BRANCH, MENU_MAX, branchList, branchFromParams, branchParam, branchText, listed, rowText, branchMenu, rowShown, isBranchPath, ageText } from "../static/branches.js";

const L = branchList([
  { value: "main", seq: 5 }, { value: null, seq: 9 }, { value: "feature-x", seq: 7 }, { value: 3, seq: 1 }, null,
]);
const P = (s) => branchFromParams(new URLSearchParams(s));

test("branchList ranks named branches by arrival, keeps null, drops junk", () => {
  assert.deepEqual(L.filter((b) => b.value !== null).map((b) => b.value), ["feature-x", "main"]);
  assert.equal(L.length, 3);
  assert.equal(L.filter((b) => b.value === null).length, 1);
  assert.deepEqual(branchList([{ value: "b", seq: 1 }, { value: "" }, {}, { value: "a", seq: 1 }]).map((b) => b.value), ["a", "b"]);
  assert.deepEqual(branchList(null), []);
});
test("branchList ranks by arrival, not by a future record time", () => {
  const l = branchList([{ value: "old", last: "2027-01-04T00:00:00Z", seq: 1 }, { value: "new", last: "2026-12-12T00:00:00Z", seq: 2 }]);
  assert.deepEqual(l.map((b) => b.value), ["new", "old"]);
});
test("the three states survive the URL, and no parameter is not the null branch", () => {
  assert.equal(P(""), undefined);
  assert.equal(P("branch="), null);
  assert.equal(P("branch=a%2Fb%23c"), "a/b#c");
  for (const c of [undefined, null, "all", "a/b#c&d=e", '<b>"x"</b>', "a+b c", NO_BRANCH]) {
    assert.equal(P(branchParam(c).slice(1)), c);
  }
});
test("branchText and listed", () => {
  assert.equal(branchText(undefined), "all");
  assert.equal(branchText(null), "(no branch)");
  assert.equal(branchText("<x>"), "<x>");
  assert.equal(listed([], undefined), true);
  assert.equal(listed(L, null), true);
  assert.equal(listed(L, "main"), true);
  assert.equal(listed(L, "gone"), false);
  assert.equal(listed(branchList([{ value: "main", seq: 1 }]), null), false);
});
test("branchMenu lists all, (no branch) and the branches, and searches them", () => {
  assert.deepEqual(branchMenu(L, "").items.map((i) => i.label), ["all", "(no branch)", "feature-x", "main"]);
  assert.deepEqual(branchMenu(L, "MAI").items.map((i) => i.choice), ["main"]);
  assert.deepEqual(branchMenu(L, "no br").items.map((i) => i.choice), [null]);
  assert.deepEqual(branchMenu(branchList([{ value: "main", seq: 1 }]), "").items.map((i) => i.label), ["all", "main"]);
  assert.equal(branchMenu(branchList([{ value: "main", seq: 1, last: "2026-12-26T00:00:00Z" }]), "").items[1].last, "2026-12-26T00:00:00Z");
});
test("a branch named all is distinct from the all choice", () => {
  const items = branchMenu(branchList([{ value: "all", seq: 1 }]), "all").items;
  assert.deepEqual(items.map((i) => i.choice), [undefined, "all"]);
});
test("branchMenu shows the newest MENU_MAX and counts the rest", () => {
  const many = branchList(Array.from({ length: 300 }, (_, i) => ({ value: "b" + i, seq: i })));
  assert.equal(MENU_MAX, 8);
  assert.equal(branchMenu(many, "").items.length, 1 + MENU_MAX);
  assert.equal(branchMenu(many, "").more, 292);
  assert.deepEqual(branchMenu(many, "b17").items.map((i) => i.label).includes("b17"), true);
  assert.equal(branchMenu(many, "b17").more, 0); // a search lists every match
});
test("rowText marks a branch the list lacks", () => {
  assert.equal(rowText(L, "gone"), "gone (nothing yet)");
  assert.equal(rowText(L, "main"), "main");
  assert.equal(rowText(L, undefined), "all");
});
test("rowShown", () => {
  const show = (o) => rowShown({ list: L, choice: undefined, app: "shop", view: "samples", ...o });
  assert.equal(show({}), true);
  assert.equal(show({ list: branchList([{ value: null, seq: 1 }]) }), false);
  assert.equal(show({ list: [], choice: "gone" }), true);
  assert.equal(show({ list: [], choice: null }), true);
  assert.equal(show({ app: "*" }), false);
  assert.equal(show({ view: "trace" }), false);
});
test("isBranchPath", () => {
  assert.equal(isBranchPath("vcs.ref.head.name") && isBranchPath("otel.resource.vcs.ref.head.name"), true);
  assert.equal(isBranchPath("branch"), false);
});
test("ageText is a past time's age, none for a future or unset one", () => {
  const now = Date.parse("2026-12-26T12:00:00Z");
  const at = (s) => ageText(new Date(now - s * 1000).toISOString(), now);
  assert.equal(at(20), "just now");
  assert.equal(at(120), "2 min ago");
  assert.equal(at(3599), "59 min ago");
  assert.equal(at(3600), "1 h ago");
  assert.equal(at(47 * 3600), "47 h ago");
  assert.equal(at(48 * 3600), "2 d ago");
  assert.equal(at(-1), "");
  for (const v of ["0001-01-01T00:00:00Z", "", null, undefined, "junk"]) assert.equal(ageText(v, now), "");
});
