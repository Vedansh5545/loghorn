// loghorn page focus: the mode (App or Tests), the environment and the branch
// of one app the page looks at. The focus is not part of the query (q): it
// lives in the URL as the parameters env and branch beside app, then
// mode=tests in test mode (env=* is All environments; branch= is the records
// without a branch; an older page's run, at, tests, host, commit and service
// are dropped as they are read: dropLegacyFocus, its repo is ignored, and its
// env dev/app or dev/test reads as a mode). The mode and environment are
// remembered per app in localStorage, the branch never. Every request that
// selects records sends the focus (focusJSON, which leaves All environments
// out: no env condition). The mode is known first; the environment is adopted
// next among the mode's (adoptEnv: the chosen one when the app has it, else
// the newest local one, else the newest), so old state never lands on an
// empty view. The page never picks a branch: with none named it shows all.
//
// The header's group is mode › app › environment, ordered: a pick keeps only
// what still holds below it (nextFocus). The branch is the Filters pane's row
// (branchrow.js). A branch choice is undefined (all), null (no branch) or a
// name; a pick in the row waits, apart from the focus, until a run of the
// query applies it (applyBranchPick). A change of environment, mode or app
// carries the branch along: until the new place's branches are in, no request
// that selects records goes out (branchSettled); then the branch stays if it
// is among them, else all branches show. Every value reaches the DOM through
// textContent or attributes.

import { branchFromParams, branchList, branchText, listed } from "./branches.js";
import { drawBranchRow, initBranchRow } from "./branchrow.js";
import { ALL_ENVS, ENV_FILTER_MIN, FOCUS_FACETS, dropLegacyFocus, envFromParams, envList, filterEnvs, namesMode, nextFocus, pickEnv, testsFromParams } from "./envs.js";

const $ = (id) => document.getElementById(id);
const enc = encodeURIComponent;

const ALL_APPS = "*";
const FACETS = FOCUS_FACETS;
const KEY = "loghorn.focus."; // localStorage: loghorn.focus.<app> = the focus's URL parameters but the branch

// focus is the page's focus: tests is the mode (true: Tests); constraints
// maps a facet to a string, or null for NULL; a facet absent from it is
// unconstrained, and env is ALL_ENVS for All environments (never null).
// The mode holds with or without constraints, and under All apps.
export const focus = { tests: false, constraints: {} };

let present = false; // the page has a focus (a constraint); without one, only the mode is sent
let pendingEnv = ""; // with no focus yet, the env adoptEnv chose; adoptDefault makes the focus
let latestEnvs = 0; // the newest loadEnvs call; an older answer is dropped
let envs = []; // the app's environments the box lists, newest first
let owner = null; // the app the focus belongs to; null before the first app
let latestBranches = 0; // the newest loadBranches call; an older answer is dropped
let shown = []; // the branches the row lists (branchList)
let rowView = ""; // the view on show, for the row (syncBranchRow)
// waiting is the branch picked in the row and not applied yet, {choice}, or
// null for none: a choice of undefined is a pick of all.
let waiting = null;
// carried is set while the focus's branch came along from another
// environment, mode or app and the new place's branches aren't in yet:
// {settled, done}, a promise and what resolves it. Only a carried branch is
// ever dropped for not being listed.
let carried = null;
let d = null; // deps from initFocus

// remembers reports whether app keeps a focus of its own: a single app,
// not All apps or none.
const remembers = (app) => !!app && app !== ALL_APPS;

const has = (o, k) => Object.prototype.hasOwnProperty.call(o, k);

// hasFocus reports whether the page has a focus (else the server's default
// applies).
export function hasFocus() {
  return present;
}

// setFocus makes f ({tests, constraints}) the page's focus. One with no
// constraint is no focus yet, in f's mode: the mode's default is adopted
// (adoptEnv, adoptDefault). null is no focus in app mode. A branch pick
// still waiting belonged to the focus before, and goes. carry marks f's
// branch, if it has one, as carried from the focus before.
function setFocus(f, carry = false) {
  focus.tests = !!(f && f.tests);
  focus.constraints = f ? Object.assign({}, f.constraints) : {};
  present = Object.keys(focus.constraints).length > 0;
  pendingEnv = "";
  waiting = null;
  if (carry && has(focus.constraints, "branch")) {
    latestBranches = 0; // an answer on its way lists the place left
    if (!carried) {
      carried = {};
      carried.settled = new Promise((done) => (carried.done = done));
    }
  } else {
    endCarry();
  }
  syncTestsSwitch();
  redrawRow();
}

// endCarry lets go whoever waits for the carried branch (branchSettled).
function endCarry() {
  if (!carried) return;
  const { done } = carried;
  carried = null;
  done();
}

// branchCarried reports whether the focus's branch still waits for the new
// place's branches: until then nothing may read records with it, nor the URL
// name it.
export function branchCarried() {
  return !!carried;
}

// branchSettled resolves once no carried branch waits: at once when none does.
export function branchSettled() {
  return carried ? carried.settled : Promise.resolve();
}

// settleBranch keeps the carried branch if list, the new place's branches,
// has it, and else goes to all branches. A pick waiting in the row stays.
function settleBranch(list) {
  if (!carried) return;
  shown = list;
  if (!listed(list, focus.constraints.branch)) {
    delete focus.constraints.branch;
    present = Object.keys(focus.constraints).length > 0;
    if (waiting && waiting.choice === undefined) waiting = null;
  }
  endCarry();
  redrawRow();
}

// sent are the focus's constraints as requests carry them: All environments
// is no env condition.
function sent(constraints) {
  const o = Object.assign({}, constraints);
  if (o.env === ALL_ENVS || o.env === null || o.env === "") delete o.env;
  return o;
}

// focusFromParams reads a focus ({tests, constraints}) from URL parameters
// (p is left as it is); null when they name neither a facet nor a mode. An
// older page's keys (dropLegacyFocus) are dropped; its tests=only and
// env=dev/test read as test mode, env=dev/app as app mode, each with no
// env (the mode's default applies). Its repo is ignored.
export function focusFromParams(p) {
  p = new URLSearchParams(p);
  const tests = testsFromParams(p);
  const mode = namesMode(p);
  const env = envFromParams(p);
  dropLegacyFocus(p);
  if (env === null && !mode && !FACETS.some((fc) => p.has(fc))) return null;
  const constraints = {};
  if (env !== null) constraints.env = env;
  const branch = branchFromParams(p);
  if (branch !== undefined) constraints.branch = branch;
  return { tests, constraints };
}

// focusParams is the focus as URL parameters, "&env=…&branch=…", then
// "&mode=tests" in test mode: facets in a fixed order, NULL as an empty
// value; "" with no focus in app mode. A pick still waiting isn't in it.
export function focusParams() {
  let s = "";
  for (const fc of present ? FACETS : []) {
    if (!has(focus.constraints, fc)) continue;
    const v = focus.constraints[fc];
    s += "&" + fc + "=" + (v === null ? "" : enc(v));
  }
  if (focus.tests) s += "&mode=tests";
  return s;
}

// focusJSON is the focus as the server reads it (q.focus, ?focus=), with
// "tests": true in test mode. With no focus it is null in app mode, so the
// request carries none and the server's default applies; in test mode it
// is the mode and the env adoptEnv chose, if any (none: All environments
// of the mode, until the default is adopted).
export function focusJSON() {
  if (!present && !focus.tests) return null;
  const o = {};
  if (focus.tests) o.tests = true;
  const c = sent(present ? focus.constraints : { env: pendingEnv });
  for (const fc of FACETS) if (has(c, fc)) o[fc] = c[fc];
  return o;
}

// rememberFocus stores the mode and environment as app's, for the next
// visit; neither forgets app's. Never the branch, and never for All apps.
export function rememberFocus(app) {
  if (!remembers(app)) return;
  const p = new URLSearchParams(focusParams());
  p.delete("branch");
  try {
    if (p.size === 0) localStorage.removeItem(KEY + app);
    else localStorage.setItem(KEY + app, p.toString());
  } catch {
    // the remembered focus is a per-browser convenience only
  }
}

// recalledFocus is app's remembered focus, or null. An older page's keys in
// it are dropped as it is read (focusFromParams), and so is the branch it
// stored; one holding only those (run=all) is none.
export function recalledFocus(app) {
  if (!remembers(app)) return null;
  try {
    const s = localStorage.getItem(KEY + app);
    if (!s) return null;
    const p = new URLSearchParams(s);
    p.delete("branch");
    return focusFromParams(p);
  } catch {
    return null;
  }
}

// useFocusFor gives the focus to app, unless it is app's already: fromURL
// (which becomes app's remembered focus) when given; else under All apps
// only the mode; else on the first app the remembered one (its mode
// included); else the remembered one when it is of the page's mode (a new
// app keeps the mode: nextFocus's order), else no focus in the mode, so
// the mode's default applies until the environments load. Without fromURL the
// branch of the app left is carried along, but not to All apps. It reports
// whether the focus changed hands.
export function useFocusFor(app, fromURL) {
  if (owner === app) return false;
  const first = owner === null;
  const branch = fromURL || !remembers(app) ? undefined : shownBranch();
  owner = app;
  if (branch === undefined) shown = []; // else they stay until app's are in, so the row doesn't blink
  envs = [];
  pendingEnv = "";
  if (fromURL) {
    setFocus(remembers(app) ? fromURL : { tests: fromURL.tests, constraints: {} });
    rememberFocus(app);
    return true;
  }
  const mode = { tests: focus.tests, constraints: {} };
  if (!remembers(app)) {
    setFocus(mode);
    return true;
  }
  const r = recalledFocus(app);
  const f = r && (first || r.tests === focus.tests) ? r : mode;
  setFocus({ tests: f.tests, constraints: withBranch(f.constraints, branch) }, true);
  return true;
}

// adoptDefault makes the environment adoptEnv chose the page's focus when app
// has none yet. Until then requests carry no focus in app mode, so the
// server's default (the same environment) applies, and in test mode the mode
// and that env. It reports whether it made one; the caller writes the URL.
export function adoptDefault(app) {
  if (present || !remembers(app) || app !== owner || !pendingEnv) return false;
  focus.constraints = { env: pendingEnv };
  present = true;
  pendingEnv = "";
  rememberFocus(app);
  return true;
}

// ---- the environment box ----

// loadEnvs fetches app's environments in the focus's mode, newest first.
// mine is the caller's sequence number; the answer is null when a newer
// call superseded this one. Under All apps there are none; a failed fetch
// lists none.
export async function loadEnvs(app, mine) {
  latestEnvs = mine;
  if (!remembers(app)) return [];
  const mode = focus.tests ? "&focus=" + enc(JSON.stringify({ tests: true })) : "";
  let data = null;
  try {
    data = await d.api("GET", "/api/focus/facets?app=" + enc(app) + "&facets=env" + mode);
  } catch {
    data = null;
  }
  if (mine !== latestEnvs) return null;
  return envList(data && data.facets ? data.facets.env : null);
}

// adoptEnv makes the focus's environment one app has (pickEnv): the
// focus's when it is All or listed, else the default. With no focus yet it
// only notes the default (pendingEnv) for adoptDefault. It reports whether the
// env requests carry changed: with no focus in app mode, the server's default
// env, which is the one noted (defaultEnv picks as the server does). An app
// with no environments yet keeps its focus as it is.
export function adoptEnv(app, list) {
  if (!remembers(app) || app !== owner || !list || !list.length) return false;
  if (!present) {
    const was = pendingEnv;
    pendingEnv = pickEnv(null, list);
    return focus.tests && pendingEnv !== was;
  }
  const was = sent(focus.constraints).env ?? null;
  const env = pickEnv(focus.constraints.env ?? null, list);
  if (focus.constraints.env === env) return false;
  focus.constraints.env = env;
  rememberFocus(app);
  return (env === ALL_ENVS ? null : env) !== was;
}

// renderEnvs draws the environment box: All environments, then app's
// environments (list) that #env-filter's text matches, the focus's always
// listed. The filter shows when the list is long (ENV_FILTER_MIN). Under
// All apps the box is disabled and shows "—".
export function renderEnvs(app, list) {
  const sel = $("env");
  const filter = $("env-filter");
  sel.replaceChildren();
  if (!remembers(app)) {
    envs = [];
    sel.append(option("—", ""));
    sel.disabled = true;
    sel.title = "Choose an app to pick an environment";
    sel.style.width = "";
    filter.hidden = true;
    filter.value = "";
    return;
  }
  envs = list || [];
  sel.disabled = false;
  filter.hidden = envs.length < ENV_FILTER_MIN;
  if (filter.hidden) filter.value = "";
  const cur = present ? focus.constraints.env || ALL_ENVS : pendingEnv || ALL_ENVS;
  sel.append(option("All environments", ALL_ENVS, "every environment: no env condition"));
  const listed = filterEnvs(envs, filter.value);
  if (cur !== ALL_ENVS && !listed.includes(cur)) listed.unshift(cur);
  for (const e of listed) sel.append(option(e, e));
  sel.value = cur;
  fullTitle(sel); // sized to the chosen env; CSS's width covers no measure
}

// shownFocus is the focus with the branch the row shows: a change of
// environment or mode runs the query, so it takes a waiting pick along.
function shownFocus() {
  return { tests: focus.tests, constraints: withBranch(focus.constraints, shownBranch()) };
}

// pickEnvBox applies the environment box's choice (nextFocus). The branches
// listed stay until the new environment's are in, so the row doesn't blink.
// All environments keeps the branch whatever it is, unless it was carried to
// an app or mode that may not have it.
function pickEnvBox() {
  const v = $("env").value;
  if (!remembers(owner) || !v || (present && focus.constraints.env === v)) return;
  setFocus(nextFocus(shownFocus(), "env", v), v !== ALL_ENVS || branchCarried());
  rememberFocus(owner);
  renderEnvs(owner, envs);
  d.onChange();
}

function option(text, value, title) {
  const o = document.createElement("option");
  o.textContent = text;
  o.value = value;
  if (title) o.title = title;
  return o;
}

// ---- the branch ----

// appliedBranch is the focus's branch choice: undefined for all, null for the
// records without one, or a name.
export function appliedBranch() {
  return present && has(focus.constraints, "branch") ? focus.constraints.branch : undefined;
}

// shownBranch is the choice the row shows: the pick still waiting, if any,
// else the applied one.
export function shownBranch() {
  return waiting ? waiting.choice : appliedBranch();
}

// withBranch is constraints with choice as their branch (undefined: none).
function withBranch(constraints, choice) {
  const c = Object.assign({}, constraints);
  delete c.branch;
  if (choice !== undefined) c.branch = choice;
  return c;
}

// setBranch makes choice the focus's branch, and drops a waiting pick.
function setBranch(choice) {
  const constraints = present ? focus.constraints : pendingEnv ? { env: pendingEnv } : {};
  setFocus({ tests: focus.tests, constraints: withBranch(constraints, choice) });
}

// pickBranch holds choice until the next run of the query applies it: until
// then requests, the URL and the notes keep the applied branch.
export function pickBranch(choice) {
  if (!remembers(owner) || choice === shownBranch()) return;
  waiting = choice === appliedBranch() ? null : { choice };
  redrawRow();
  d.onPick();
}

// applyBranchPick makes the waiting pick the focus's branch. It reports
// whether the focus changed.
export function applyBranchPick() {
  if (!waiting) return false;
  setBranch(waiting.choice);
  return true;
}

// clearBranch goes back to all branches, as a pick does: the caller runs the
// query, which applies it. A Reset loads its lists first; were the focus
// changed before its run, a query still in flight would rerun for the new
// focus and write it into the history entry being left.
export function clearBranch() {
  pickBranch(undefined);
}

// loadBranches fetches the branches of app in the focus's mode and
// environment (All environments: the mode alone), latest arrival first; never
// narrowed by the focus's own branch. mine is the caller's sequence number;
// the answer is null when a newer call superseded this one. Under All apps
// there are none; a failed fetch lists none, so the rest of the page still
// loads. The answer settles a carried branch; a superseded one leaves that to
// its successor.
export async function loadBranches(app, mine) {
  latestBranches = mine;
  if (!remembers(app)) return [];
  const f = sent(present ? focus.constraints : { env: pendingEnv });
  delete f.branch;
  if (focus.tests) f.tests = true;
  let data = null;
  try {
    data = await d.api("GET", "/api/focus/facets?app=" + enc(app) + "&facets=branch&focus=" + enc(JSON.stringify(f)));
  } catch {
    data = null;
  }
  if (mine !== latestBranches) return null;
  const list = branchList(data && data.facets ? data.facets.branch : null);
  settleBranch(list);
  return list;
}

// renderBranches draws the row with app's branches (loadBranches).
export function renderBranches(app, list) {
  if (app !== owner) return;
  shown = list;
  redrawRow();
}

// syncBranchRow draws the row for the view on show.
export function syncBranchRow(view) {
  rowView = view;
  redrawRow();
}

function redrawRow() {
  drawBranchRow({ list: shown, choice: shownBranch(), app: owner, view: rowView });
  d.onRow();
}

// currentBranch is the applied branch's list entry ({value, first, last}),
// or null: all, no branch, or one not listed.
export function currentBranch() {
  const b = appliedBranch();
  return typeof b === "string" ? shown.find((x) => x.value === b) || null : null;
}

// emptyText is the empty result's note. With a branch applied: "Nothing from
// <branch> in <env>" or "Nothing without a branch in <env>", without the
// environment under All environments. Else, for a focus that matches nothing
// yet: "Nothing in <env> yet", or "Nothing in this focus yet" under All
// environments.
export function emptyText() {
  const c = present ? focus.constraints : {};
  const env = c.env && c.env !== ALL_ENVS ? c.env : "";
  const b = appliedBranch();
  if (b !== undefined) return "Nothing " + (b === null ? "without a branch" : "from " + branchText(b)) + (env ? " in " + env : "");
  return env ? "Nothing in " + env + " yet" : "Nothing in this focus yet";
}

const pad = (n) => String(n).padStart(2, "0");

// shortLocal is a time as local "HH:MM" today, else "YYYY-MM-DD HH:MM".
export function shortLocal(iso) {
  const d = new Date(iso);
  if (isNaN(d.getTime())) return "";
  const t = pad(d.getHours()) + ":" + pad(d.getMinutes());
  const now = new Date();
  if (d.getFullYear() === now.getFullYear() && d.getMonth() === now.getMonth() && d.getDate() === now.getDate()) return t;
  return d.getFullYear() + "-" + pad(d.getMonth() + 1) + "-" + pad(d.getDate()) + " " + t;
}

// fullTitle puts the selected option's full text in sel's title, since the
// header truncates long labels, and sizes sel to that text (a select is
// otherwise as wide as its longest option); CSS max-width caps it.
export function fullTitle(sel) {
  const o = sel.selectedOptions[0];
  if (!o) return;
  sel.title = o.title && o.title !== o.textContent ? o.textContent + " — " + o.title : o.textContent;
  const ctx = (measure ||= document.createElement("canvas").getContext("2d"));
  if (!ctx) return;
  const cs = getComputedStyle(sel);
  ctx.font = cs.fontWeight + " " + cs.fontSize + " " + cs.fontFamily;
  sel.style.width = Math.ceil(ctx.measureText(o.textContent).width) + 30 + "px"; // padding and the arrow
}

let measure = null; // fullTitle's canvas context

// setFocusFromURL gives app the focus a page URL names (Back or Forward to
// another entry), or when it names none, app mode: the remembered focus
// when it is app mode's, else no focus. Under All apps only the mode. Each
// entry has its own branch, so a pick still waiting goes.
export function setFocusFromURL(app, f) {
  if (owner !== app) return;
  if (!remembers(app)) {
    setFocus({ tests: !!(f && f.tests), constraints: {} });
    return;
  }
  const r = f ? null : recalledFocus(app);
  setFocus(f || (r && !r.tests ? r : null));
  rememberFocus(app);
}

// pickTests applies the mode switch's choice (on: Tests): nextFocus clears
// the environment, so the new mode's default is adopted as the lists reload,
// and the branch is carried along. It keeps the app, All apps included. The page
// remembers the query of the mode left (beforeMode), then shows the new
// mode's (onMode).
function pickTests(on) {
  if (owner === null || on === focus.tests) return;
  d.beforeMode();
  const next = nextFocus(shownFocus(), "tests", on);
  if (!has(next.constraints, "branch")) shown = [];
  setFocus(next, true);
  rememberFocus(owner);
  d.onMode();
}

// syncTestsSwitch marks the mode switch's button of the focus's mode.
function syncTestsSwitch() {
  const sw = typeof document === "undefined" ? null : $("ctx-tests");
  if (!sw) return;
  for (const b of sw.querySelectorAll("[data-tests]")) {
    const on = (b.dataset.tests === "1") === focus.tests;
    b.classList.toggle("active", on);
    b.setAttribute("aria-pressed", on ? "true" : "false");
  }
}

// initFocus wires the header's mode switch and environment box and the Branch
// row; call it before anything draws. deps: api (app.js's); onChange, called
// after the user changed the environment (write the URL, refresh); beforeMode
// and onMode, around a pick of the mode; onPick, called when a branch pick
// starts to wait; onRow, called whenever the Branch row is drawn.
export function initFocus(deps) {
  d = deps;
  for (const b of $("ctx-tests").querySelectorAll("[data-tests]")) {
    b.addEventListener("click", () => pickTests(b.dataset.tests === "1"));
  }
  syncTestsSwitch();
  $("env").addEventListener("change", pickEnvBox);
  $("env-filter").addEventListener("input", () => renderEnvs(owner, envs));
  initBranchRow({ onPick: pickBranch });
}
