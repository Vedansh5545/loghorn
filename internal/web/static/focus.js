// loghorn page focus: the mode (App or Tests) and the environment and
// worktree of one app the page looks at. The focus is not part of the
// query (q): it lives in the URL as the parameters env, repo and branch
// beside app, then mode=tests in test mode (an empty value is NULL; env=*
// is All environments; an older page's run, at, tests, host, commit and
// service are dropped as they are read: dropLegacyFocus, and its env
// dev/app or dev/test reads as a mode), is remembered per app in
// localStorage, and every request that selects records sends it
// (focusJSON, which leaves All environments out: no env condition). The
// mode is known first; the environment is adopted next among the mode's
// (adoptEnv: the chosen one when the app has it, else the newest local one,
// else the newest), so old state never lands on an empty view; with no
// focus yet, the page then adopts the most recently active worktree of that
// environment. The header's group: mode › app › environment › worktree,
// ordered: a pick keeps only what still holds below it (nextFocus). Every
// value reaches the DOM through textContent or attributes.

import { ALL_ENVS, ENV_FILTER_MIN, FOCUS_FACETS, dropLegacyFocus, envFromParams, envList, filterEnvs, isWorktree, arrival, firstFocus, namesMode, onlyAppMode, nextFocus, pickEnv, repoName, testsFromParams, worktreeLabels } from "./envs.js";

const $ = (id) => document.getElementById(id);
const enc = encodeURIComponent;

const ALL_APPS = "*";
const FACETS = FOCUS_FACETS;
const WORKTREE = ["repo", "branch"];
const KEY = "loghorn.focus."; // localStorage: loghorn.focus.<app> = the focus's URL parameters
const ALL_WORKTREES = "all"; // the select's value for All worktrees
const CURRENT = "current"; // the select's value for a focus no listed worktree matches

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
let latest = 0; // the newest loadWorktrees call; an older answer is dropped
let envPick = 0; // the newest environment pick; an older one's worktrees are dropped
let shown = []; // the worktrees the box lists, latest activity first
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
// (adoptEnv, adoptDefault). null is no focus in app mode.
function setFocus(f) {
  focus.tests = !!(f && f.tests);
  focus.constraints = f ? Object.assign({}, f.constraints) : {};
  present = Object.keys(focus.constraints).length > 0;
  pendingEnv = "";
  syncTestsSwitch();
}

// envAll reports whether the focus is on All environments.
const envAll = () => present && focus.constraints.env === ALL_ENVS;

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
// env (the mode's default applies). open is set when they name only app mode
// (firstFocus).
export function focusFromParams(p) {
  p = new URLSearchParams(p);
  const tests = testsFromParams(p);
  const mode = namesMode(p);
  const open = onlyAppMode(p);
  const env = envFromParams(p);
  dropLegacyFocus(p);
  if (env === null && !mode && !FACETS.some((fc) => p.has(fc))) return null;
  const constraints = {};
  for (const fc of FACETS) {
    if (fc === "env" || !p.has(fc)) continue;
    const v = p.get(fc);
    constraints[fc] = v === "" ? null : v;
  }
  if (env !== null) constraints.env = env;
  return open ? { tests, constraints, open } : { tests, constraints };
}

// focusParams is the focus as URL parameters, "&env=…&repo=…&branch=…",
// then "&mode=tests" in test mode: facets in a fixed order, NULL as an
// empty value; "" with no focus in app mode.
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

// rememberFocus stores the focus, mode included, as app's, for the next
// visit; no focus in app mode forgets app's. Never for All apps.
export function rememberFocus(app) {
  if (!remembers(app)) return;
  try {
    if (!present && !focus.tests) localStorage.removeItem(KEY + app);
    else localStorage.setItem(KEY + app, focusParams().slice(1));
  } catch {
    // the remembered focus is a per-browser convenience only
  }
}

// recalledFocus is app's remembered focus, or null. An older page's keys in
// it are dropped as it is read (focusFromParams); one holding only those
// (run=all) is none.
export function recalledFocus(app) {
  if (!remembers(app)) return null;
  try {
    const s = localStorage.getItem(KEY + app);
    return s ? focusFromParams(new URLSearchParams(s)) : null;
  } catch {
    return null;
  }
}

// useFocusFor gives the focus to app, unless it is app's already: fromURL
// (which becomes app's remembered focus) when given; else under All apps
// only the mode; else on the first app the remembered one (its mode
// included); else the remembered one when it is of the page's mode (a new
// app keeps the mode: nextFocus's order), else no focus in the mode, so
// the mode's default applies until the worktrees load. It reports whether
// the focus changed hands.
export function useFocusFor(app, fromURL) {
  if (owner === app) return false;
  const first = owner === null;
  owner = app;
  shown = [];
  envs = [];
  pendingEnv = "";
  if (fromURL) {
    setFocus(remembers(app) ? firstFocus(fromURL, recalledFocus(app)) : { tests: fromURL.tests, constraints: {} });
    rememberFocus(app);
    return true;
  }
  const mode = { tests: focus.tests, constraints: {} };
  if (!remembers(app)) {
    setFocus(mode);
    return true;
  }
  const r = recalledFocus(app);
  setFocus(r && (first || r.tests === focus.tests) ? r : mode);
  return true;
}

// envOf is the env requests carry, for the worktree list: the focus's, or
// with no focus yet the one adoptEnv chose; "" for All environments.
function envOf() {
  const c = sent(present ? focus.constraints : { env: pendingEnv });
  return c.env ?? "";
}

// fetchWorktrees fetches app's worktrees in env (repo × branch pairs that
// name a worktree: isWorktree), latest activity first. "" (All
// environments) has none listed; a failed fetch lists none, so the rest of
// the page still loads.
async function fetchWorktrees(app, env) {
  if (!remembers(app) || !env) return [];
  const f = focus.tests ? { tests: true, env } : { env };
  const path = "/api/focus/facets?pairs=" + WORKTREE.join(",") + "&app=" + enc(app) + "&focus=" + enc(JSON.stringify(f));
  let data = null;
  try {
    data = await d.api("GET", path);
  } catch {
    data = null;
  }
  const pairs = data && Array.isArray(data.pairs) ? data.pairs.filter((p) => p && isWorktree(p.values)) : [];
  return pairs.sort((a, b) => arrival(b) - arrival(a));
}

// loadWorktrees fetches app's worktrees in the focus's environment (with no
// focus yet, the one adoptEnv chose), latest activity first. mine is the
// caller's sequence number; the answer is null when a newer call superseded
// this one. Under All apps or All environments there are none.
export async function loadWorktrees(app, mine) {
  latest = mine;
  const pairs = await fetchWorktrees(app, envOf());
  if (mine !== latest) return null;
  return pairs;
}

// adoptDefault makes the page's focus when app has none yet: the env
// adoptEnv chose and the most recently active of pairs (loadWorktrees'
// order, loaded in that env); with no pairs, the env alone. Until then
// requests carry no focus in app mode, so the server's default (its
// default env, the latest worktree) applies, and in test mode the mode
// and that env. It reports whether it made one; the caller writes the
// URL.
export function adoptDefault(app, pairs) {
  if (present || !remembers(app) || app !== owner) return false;
  const named = !!(pairs && pairs.length);
  if (!named && !pendingEnv) return false;
  const constraints = {};
  if (pendingEnv) constraints.env = pendingEnv;
  if (named) for (const fc of WORKTREE) constraints[fc] = pairs[0].values[fc] ?? null;
  setFocus({ tests: focus.tests, constraints });
  rememberFocus(app);
  return true;
}

// needsDefault reports whether app has no focus yet: adoptDefault makes it.
export function needsDefault(app) {
  return remembers(app) && app === owner && !present;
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
// only notes the default (pendingEnv) for adoptDefault, so nothing is sent
// before the worktree is named in app mode (in test mode requests carry the
// mode and that env). It reports whether the env requests carry changed:
// with no focus in app mode, the server's default env, which is the one
// noted (defaultEnv picks as the server does). An app with no environments
// yet keeps its focus as it is.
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

// pickEnvBox applies the environment box's choice (nextFocus): All
// environments drops the worktree; another env keeps it only when that env
// lists it, so the new env's worktrees load first. A newer pick, or another
// app, drops this one.
async function pickEnvBox() {
  const v = $("env").value;
  const app = owner;
  if (!remembers(app) || !v || (present && focus.constraints.env === v)) return;
  const mine = ++envPick;
  const pairs = v === ALL_ENVS ? [] : await fetchWorktrees(app, v);
  if (mine !== envPick || owner !== app) return;
  const base = present ? focus.constraints : defaultConstraints();
  setFocus(nextFocus({ tests: focus.tests, constraints: base }, "env", v, pairs));
  rememberFocus(app);
  renderEnvs(app, envs);
  renderWorktrees(app, pairs);
  d.onChange();
}

function option(text, value, title) {
  const o = document.createElement("option");
  o.textContent = text;
  o.value = value;
  if (title) o.title = title;
  return o;
}

// ---- the worktree box ----

// fits reports whether worktree v has every worktree value the focus
// constrains; one the focus leaves out (an old link's branch alone) takes
// any value.
function fits(v) {
  return WORKTREE.every((fc) => !has(focus.constraints, fc) || focus.constraints[fc] === (v[fc] ?? null));
}

// selectedIndex is the listed worktree the focus names: the one with its
// repo and branch, or the only one it fits when it constrains just one of
// them; -1 for none (no worktree in the focus, or none listed fits).
function selectedIndex(pairs) {
  if (!present || WORKTREE.every((fc) => !has(focus.constraints, fc))) return -1;
  const fit = pairs.map((p, j) => (fits(p.values) ? j : -1)).filter((j) => j >= 0);
  return fit.length === 1 ? fit[0] : -1;
}

// currentWorktree is the listed worktree the focus names ({values, first,
// last}), or null.
export function currentWorktree() {
  const i = selectedIndex(shown);
  if (i < 0) return null;
  const p = shown[i];
  return { values: p.values, first: p.first, last: p.last };
}

// worktreeText labels the focus's own worktree: its branch, "(no branch)",
// or its repo's name when it names only a repo.
function worktreeText(c) {
  if (has(c, "branch")) return c.branch === null ? "(no branch)" : String(c.branch);
  return repoName(c.repo);
}

const hasWorktree = () => present && WORKTREE.some((fc) => has(focus.constraints, fc));

// renderWorktrees draws the worktree box: the env's worktrees, latest
// activity first, then All worktrees. Under All apps, All environments, or
// an env with no worktree, the box is disabled and shows "—". A focus
// naming a worktree the env doesn't list (an old link) shows it, marked
// "(nothing yet)".
export function renderWorktrees(app, pairs) {
  const sel = $("worktree");
  sel.replaceChildren();
  shown = remembers(app) && !envAll() ? pairs || [] : [];
  if (!shown.length) {
    sel.append(option("—", ""));
    sel.disabled = true;
    sel.title = !remembers(app)
      ? "Choose an app to pick a worktree"
      : envAll()
        ? "Choose an environment to pick a worktree"
        : "No worktree in this environment";
    sel.style.width = "";
    syncBranchBanner(app);
    return;
  }
  sel.disabled = false;
  sel.removeAttribute("title");
  const labels = worktreeLabels(shown);
  shown.forEach((p, i) => sel.append(option(labels[i], String(i), p.values.repo ?? "no repo")));
  sel.append(option("All worktrees", ALL_WORKTREES, "every worktree of the environment"));
  const i = selectedIndex(shown);
  let cur = i >= 0 ? String(i) : ALL_WORKTREES;
  if (i < 0 && hasWorktree()) {
    const repo = has(focus.constraints, "repo") ? focus.constraints.repo ?? "no repo" : "any repo";
    sel.prepend(option(worktreeText(focus.constraints) + " (nothing yet)", CURRENT, repo));
    cur = CURRENT;
  }
  sel.value = cur;
  fullTitle(sel);
  syncBranchBanner(app);
}

// syncBranchBanner shows the no-branch note above the results while the
// env is a local one (local/…) in which app has no worktree: its records
// carry neither repo nor branch. Missing attributes can't tell an app that
// wasn't tagged from a tool that isn't tied to a repo, so the user can hide
// the note per app (NO_REPO_KEY, wired in hideBranchBanner). It is not the
// error banner, so clearError leaves it.
const NO_REPO_KEY = "loghorn.norepo."; // localStorage: loghorn.norepo.<app> = "1"
let bannerApp = "";
function syncBranchBanner(app) {
  const env = envOf();
  bannerApp = app;
  $("focus-banner").hidden = !(remembers(app) && env.startsWith("local/") && !shown.length
    && !noRepo(app));
}

// noRepo reports whether the user hid the banner for app (false when
// storage can't be read).
function noRepo(app) {
  try {
    return !!localStorage.getItem(NO_REPO_KEY + app);
  } catch {
    return false;
  }
}

// hideBranchBanner remembers that the banner's app isn't tied to a repo.
export function hideBranchBanner() {
  if (!remembers(bannerApp)) return;
  try {
    localStorage.setItem(NO_REPO_KEY + bannerApp, "1");
  } catch {
    // hidden for this page only
  }
  $("focus-banner").hidden = true;
}

// emptyText is the empty result's note when the focus matches nothing yet:
// "Nothing from <branch> in <env> yet", "Nothing in <env> yet" with no
// worktree, "Nothing in this focus yet" under All environments.
export function emptyText() {
  const c = present ? focus.constraints : {};
  const env = c.env && c.env !== ALL_ENVS ? c.env : "";
  if (WORKTREE.some((fc) => has(c, fc))) return "Nothing from " + worktreeText(c) + (env ? " in " + env : "") + " yet";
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

// defaultConstraints are the focus the server's default picks (the env
// adoptEnv chose and the most recently active listed worktree), for a pick
// made before the page adopted it.
function defaultConstraints() {
  const c = {};
  if (pendingEnv) c.env = pendingEnv;
  if (!shown.length) return c;
  for (const fc of WORKTREE) c[fc] = shown[0].values[fc] ?? null;
  return c;
}

// pickWorktree applies the worktree box's choice (nextFocus): a listed
// worktree's repo and branch, or neither for All worktrees.
function pickWorktree() {
  const v = $("worktree").value;
  if (!remembers(owner) || v === CURRENT || v === "") return;
  let value = null;
  if (v !== ALL_WORKTREES) {
    const p = shown[Number(v)];
    if (!p) return;
    value = p.values;
  }
  const base = present ? focus.constraints : defaultConstraints();
  setFocus(nextFocus({ tests: focus.tests, constraints: base }, "worktree", value, shown));
  rememberFocus(owner);
  renderWorktrees(owner, shown);
  d.onChange();
}

// setFocusFromURL gives app the focus a page URL names (Back or Forward to
// another entry), or when it names none, or only app mode, app mode: the remembered focus
// when it is app mode's, else no focus. Under All apps only the mode.
export function setFocusFromURL(app, f) {
  if (owner !== app) return;
  if (!remembers(app)) {
    setFocus({ tests: !!(f && f.tests), constraints: {} });
    return;
  }
  if (f && f.open) f = null;
  const r = f ? null : recalledFocus(app);
  setFocus(f || (r && !r.tests ? r : null));
  rememberFocus(app);
}

// pickTests applies the mode switch's choice (on: Tests): nextFocus clears
// the environment and the worktree, so the new mode's default is adopted
// as the lists reload. It keeps the app, All apps included. The page
// remembers the query of the mode left (beforeMode), then shows the new
// mode's (onMode).
function pickTests(on) {
  if (owner === null || on === focus.tests) return;
  d.beforeMode();
  envPick++; // an environment pick still on its way belongs to the old mode
  shown = [];
  setFocus(nextFocus({ tests: focus.tests, constraints: focus.constraints }, "tests", on, []));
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

// initFocus wires the header's mode switch and environment and worktree
// segments. deps: api (app.js's); onChange, called after the user changed
// the environment or worktree (write the URL, refresh); beforeMode and
// onMode, around a pick of the mode.
export function initFocus(deps) {
  d = deps;
  for (const b of $("ctx-tests").querySelectorAll("[data-tests]")) {
    b.addEventListener("click", () => pickTests(b.dataset.tests === "1"));
  }
  syncTestsSwitch();
  $("env").addEventListener("change", pickEnvBox);
  $("env-filter").addEventListener("input", () => renderEnvs(owner, envs));
  $("worktree").addEventListener("change", pickWorktree);
}
