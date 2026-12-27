// loghorn environments: the pure logic of the header's mode switch and
// environment box (no DOM, no localStorage). An environment is a record's
// env_key, "<provider>/<name>" (local/dev, gcp/staging); All environments
// (ALL_ENVS) is no env condition. The mode (App or Tests) is not an
// environment: it is the focus's tests flag.

export const ALL_ENVS = "*";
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

// ---- the focus ----

// FOCUS_FACETS are the facets the page's focus constrains
// (pageurl.js sets their order in a URL).
export const FOCUS_FACETS = ["env", "branch"];

// nextFocus is the focus ({tests, constraints}) after a pick in the header's
// ordered group: mode, (app,) environment. part is "tests" (value: true for
// Tests, false for App) or "env" (value: an env, or ALL_ENVS). A mode clears
// the environment (the caller fills in the new mode's); an environment keeps the
// mode. Both keep the branch, a null one too; whether the new place has it is
// settled when its branches load (focus.js).
export function nextFocus(focus, part, value) {
  const constraints = part === "env" ? { env: value } : {};
  const c = (focus && focus.constraints) || {};
  if (c.branch !== undefined) constraints.branch = c.branch;
  return { tests: part === "tests" ? !!value : !!(focus && focus.tests), constraints };
}
