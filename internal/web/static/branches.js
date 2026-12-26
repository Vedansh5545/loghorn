// loghorn branches: the pure logic of the Filters pane's Branch row (no DOM,
// no localStorage). A branch choice is undefined (all: no branch condition),
// null (records without a branch) or a branch name. Absent and null are
// different states everywhere: in the URL, no branch= against branch=.

import { timeSet } from "./columns.js";
import { arrival } from "./envs.js";

export const NO_BRANCH = "(no branch)";
// MENU_MAX is how many branches the menu lists before a search.
export const MENU_MAX = 8;

// branchList is the facet values of /api/focus/facets' branch list as
// {value, first, last, seq}: latest arrival first, ties by text. A null value
// (records without a branch) is kept; anything but null or a non-empty string
// is dropped.
export function branchList(values) {
  const vs = (Array.isArray(values) ? values : [])
    .filter((v) => v && (v.value === null || (typeof v.value === "string" && v.value !== "")))
    .map(({ value, first, last, seq }) => ({ value, first, last, seq }));
  vs.sort((a, b) => arrival(b) - arrival(a) || (a.value < b.value ? -1 : a.value > b.value ? 1 : 0));
  return vs;
}

// branchFromParams reads the choice of URL parameters.
export function branchFromParams(p) {
  const v = p.get("branch");
  if (v === null) return undefined;
  return v === "" ? null : v;
}

// branchParam is the choice's part of a query string.
export function branchParam(choice) {
  if (choice === undefined) return "";
  return "&branch=" + (choice === null ? "" : encodeURIComponent(choice));
}

export function branchText(choice) {
  if (choice === undefined) return "all";
  return choice === null ? NO_BRANCH : choice;
}

// listed reports whether list holds choice; all is always there.
export function listed(list, choice) {
  return choice === undefined || list.some((b) => b.value === choice);
}

// rowText is the closed box's text.
export function rowText(list, choice) {
  return branchText(choice) + (listed(list, choice) ? "" : " (nothing yet)");
}

// branchMenu is the menu for the typed text: all, (no branch) when such
// records exist, then the branches; more counts those left out. Without text
// it lists the MENU_MAX latest branches; a search matches every label by
// substring, case ignored, and lists every match.
export function branchMenu(list, text) {
  const t = String(text || "").toLowerCase();
  const item = (choice, last) => ({ choice, label: branchText(choice), last });
  const matches = (i) => i.label.toLowerCase().includes(t);
  const head = [item(undefined, null)];
  const none = list.find((b) => b.value === null);
  if (none) head.push(item(null, none.last));
  const named = list.filter((b) => b.value !== null).map((b) => item(b.value, b.last)).filter(matches);
  const shown = t ? named : named.slice(0, MENU_MAX);
  return { items: head.filter(matches).concat(shown), more: named.length - shown.length };
}

// ageText is how long before now (ms) the time last is, for the menu; "" for
// no time or one in the future (a record's own time can lie).
export function ageText(last, now) {
  const min = Math.floor((now - Date.parse(timeSet(last))) / 60000);
  if (!(min >= 0)) return "";
  if (min < 1) return "just now";
  if (min < 60) return min + " min ago";
  const h = Math.floor(min / 60);
  return h < 48 ? h + " h ago" : Math.floor(h / 24) + " d ago";
}

// rowShown reports whether the row shows: not under All apps, not in the
// Trace view, and only when some record has a branch or a choice is set.
export function rowShown({ list, choice, app, view }) {
  if (app === "*" || view === "trace") return false;
  return choice !== undefined || list.some((b) => b.value !== null);
}

// isBranchPath reports whether a field path is a record's branch.
export function isBranchPath(path) {
  return path === "vcs.ref.head.name" || path === "otel.resource.vcs.ref.head.name";
}
