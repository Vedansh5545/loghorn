// loghorn environments: the pure logic of the header's mode switch and
// environment box (no DOM, no localStorage). An environment is a record's
// env_key, "<provider>/<name>" (local/dev, gcp/staging); All environments
// (ALL_ENVS) is no env condition. The mode (App or Tests) is not an
// environment: it is the focus's tests flag. The old dev/app and dev/test
// were modes as environments; they are read for one release as a mode.

export const ALL_ENVS = "*";
export const DEV_APP = "dev/app"; // read for one release: app mode
export const DEV_TEST = "dev/test"; // read for one release: test mode
// ENV_FILTER_MIN is the list length from which the box shows its filter.
export const ENV_FILTER_MIN = 6;

// arrival is a facet value's or pair's latest arrival (seq: store order), 0
// when unknown. Lists rank by it, never by last: a record's own time can lie
// (a test on a fake clock stamps records weeks ahead).
export const arrival = (v) => (v && Number.isFinite(v.seq) ? v.seq : 0);

// envList is the env strings of facet values (/api/focus/facets' env list),
// latest arrival first, ties by text; null and empty values are dropped.
export function envList(values) {
  const vs = (Array.isArray(values) ? values : []).filter((v) => v && typeof v.value === "string" && v.value !== "");
  vs.sort((a, b) => arrival(b) - arrival(a) || (a.value < b.value ? -1 : a.value > b.value ? 1 : 0));
  return vs.map((v) => v.value);
}

// filterEnvs keeps the envs of list containing text, case ignored; "" keeps all.
export function filterEnvs(list, text) {
  const t = String(text || "").toLowerCase();
  return t ? list.filter((e) => e.toLowerCase().includes(t)) : list.slice();
}

// defaultEnv is the env a focus gets when none is chosen, as the server's
// default picks it: the latest-arriving local one (local/…), else the latest, else
// "" (the app has none yet in the mode). list is newest first.
export function defaultEnv(list) {
  const local = list.find((e) => typeof e === "string" && e.startsWith("local/"));
  if (local !== undefined) return local;
  return list.length ? list[0] : "";
}

// pickEnv is the env the page uses: current when it is All or one of list's,
// else the default (an old or retired value never lands on an empty view).
export function pickEnv(current, list) {
  if (current === ALL_ENVS || (current && list.includes(current))) return current;
  return defaultEnv(list);
}

// isLegacyEnv reports whether v is an old mode-as-environment value.
const isLegacyEnv = (v) => v === DEV_APP || v === DEV_TEST;

// envFromParams reads the env of URL parameters: env= when set, else null
// (not chosen). The old dev/app and dev/test are null too: they name a mode
// (testsFromParams), and the mode's default env applies.
export function envFromParams(p) {
  const v = p.get("env");
  if (v === null || v === "" || isLegacyEnv(v)) return null;
  return v;
}

// testsFromParams reads the mode of URL parameters: true (Tests) for
// mode=tests, and for an older page's tests=only or env=dev/test; else
// false (App).
export function testsFromParams(p) {
  return p.get("mode") === "tests" || p.get("tests") === "only" || p.get("env") === DEV_TEST;
}

// namesMode reports whether URL parameters name a mode: mode=, or an older
// page's tests= or env=dev/app or dev/test.
export function namesMode(p) {
  return p.has("mode") || p.has("tests") || isLegacyEnv(p.get("env"));
}

// onlyAppMode reports whether p names app mode (mode=app) and no place in
// it, as the URL of a view an AI client shows does.
export function onlyAppMode(p) {
  return p.get("mode") === "app" && !FOCUS_FACETS.some((fc) => p.has(fc));
}

// firstFocus is the focus a page opens with on a URL that names f, when its
// app's remembered focus is recalled (null: none). A URL that names only app
// mode (f.open) keeps the remembered place, unless that is of test mode.
export function firstFocus(f, recalled) {
  if (!f.open) return f;
  return recalled && !recalled.tests ? recalled : { tests: false, constraints: {} };
}

// LEGACY_KEYS are the focus parameters an older page wrote, read for one
// release and dropped: run and at (runs are gone), tests (testsFromParams
// reads it as a mode first), and host and commit (the focus is env, repo
// and branch now).
const LEGACY_KEYS = ["run", "at", "tests", "host", "commit"];

// dropLegacyFocus deletes the legacy focus keys from p (URL parameters or a
// remembered focus) and reports whether it deleted any. service goes too
// when app is present; alone it is the page's alias of app and stays. env
// goes when it is dev/app or dev/test (a mode). Call it after
// testsFromParams, which reads tests and env.
export function dropLegacyFocus(p) {
  let dropped = false;
  if (isLegacyEnv(p.get("env"))) {
    p.delete("env");
    dropped = true;
  }
  const keys = p.has("app") ? LEGACY_KEYS.concat("service") : LEGACY_KEYS;
  for (const k of keys) {
    if (!p.has(k)) continue;
    p.delete(k);
    dropped = true;
  }
  return dropped;
}

// ---- the worktree box ----

// FOCUS_FACETS are the facets a focus constrains, in the order the URL
// writes them: the environment, then the worktree (repo and branch).
export const FOCUS_FACETS = ["env", "repo", "branch"];

const val = (v) => (v === undefined ? null : v);
const hasKey = (o, k) => !!o && Object.prototype.hasOwnProperty.call(o, k);

// isWorktree reports whether a pair's values name a worktree: a repo or a
// branch. Records with neither are no worktree and are never listed.
export function isWorktree(values) {
  return !!values && (val(values.repo) !== null || val(values.branch) !== null);
}

// sameWorktree reports whether focus f names exactly values' repo and
// branch (NULL equal to NULL).
function sameWorktree(f, values) {
  return hasKey(f, "repo") && hasKey(f, "branch") && f.repo === val(values.repo) && f.branch === val(values.branch);
}

// nextFocus is the focus ({tests, constraints}) after a pick in the ordered
// group: mode, (app,) environment, worktree. part is "tests" (value: true
// for Tests, false for App), "env" (value: an env, or ALL_ENVS) or
// "worktree" (value: a pair's values {repo, branch}, or null for All
// worktrees). worktrees are the new env's listed pairs ({values}). A mode
// clears the environment (the new mode's default applies) and the
// worktree; All environments clears the worktree; a new env keeps it only
// when worktrees list it; a worktree sets both repo and branch, a missing
// one as NULL. Every pick but a mode keeps the mode.
export function nextFocus(focus, part, value, worktrees) {
  const tests = !!(focus && focus.tests);
  const f = (focus && focus.constraints) || {};
  const out = {};
  if (part === "tests") return { tests: !!value, constraints: out };
  const result = { tests, constraints: out };
  if (part === "env") {
    out.env = value;
    if (value === ALL_ENVS) return result;
    if ((hasKey(f, "repo") || hasKey(f, "branch")) && (worktrees || []).some((p) => p && sameWorktree(f, p.values || {}))) {
      out.repo = f.repo;
      out.branch = f.branch;
    }
    return result;
  }
  if (hasKey(f, "env")) out.env = f.env;
  if (value) {
    out.repo = val(value.repo);
    out.branch = val(value.branch);
  }
  return result;
}

// repoName is a repo URL's last path element without .git.
export function repoName(repo) {
  if (repo === null || repo === undefined) return "(no repo)";
  const parts = String(repo).replace(/\/+$/, "").replace(/\.git$/, "").split(/[/:]/);
  return parts[parts.length - 1] || String(repo);
}

// worktreeLabels labels each of pairs (worktrees only: see isWorktree): its
// branch, or "(no branch)"; where two listed pairs share a branch, " · " and
// the repo's name follow.
export function worktreeLabels(pairs) {
  const branch = (p) => val(p.values.branch);
  const n = new Map();
  for (const p of pairs) n.set(branch(p), (n.get(branch(p)) || 0) + 1);
  return pairs.map((p) => {
    const b = branch(p);
    const s = b === null ? "(no branch)" : String(b);
    return n.get(b) > 1 ? s + " · " + repoName(p.values.repo) : s;
  });
}
