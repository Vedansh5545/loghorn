// loghorn Branch row: the first row of the Filters pane, a text box with a
// menu of the app's branches. branches.js holds its logic; focus.js holds the
// choice and says when to draw. The menu behaves as the field picker's does
// (app.js), except that Enter never runs the query, menu open or closed.
// Branch names reach the DOM through textContent, values and titles only.

import { ageText, branchMenu, rowShown, rowText } from "./branches.js";

const $ = (id) => document.getElementById(id);

let row = { list: [], choice: undefined, app: null, view: "" }; // as last drawn
let menu = null; // {text, items, active} while open; text is the search
let onPick = null; // from initBranchRow

// placeUnder puts the popup m under input, as wide at least, and shows it.
export function placeUnder(m, input) {
  const r = input.getBoundingClientRect();
  m.style.left = r.left + "px";
  m.style.top = r.bottom + 2 + "px";
  m.style.minWidth = r.width + "px";
  m.style.maxHeight = Math.max(120, Math.min(320, window.innerHeight - r.bottom - 8)) + "px";
  m.hidden = false;
}

// drawBranchRow shows the row for the branches of app's list (branchList) and
// the choice, or hides it (rowShown). While the menu is open the typed text
// stays and the menu follows the list.
export function drawBranchRow({ list, choice, app, view }) {
  row = { list, choice, app, view };
  const shown = rowShown(row);
  $("sb-branch").hidden = !shown;
  if (!shown) menu = null;
  if (!menu) {
    restoreText();
    drawMenu();
    return;
  }
  const on = menu.items[menu.active];
  menu.items = branchMenu(list, menu.text).items;
  menu.active = on ? menu.items.findIndex((i) => i.choice === on.choice) : -1;
  drawMenu();
}

// restoreText puts the choice back in the box, selected when the box has the
// focus, so that typing searches afresh.
function restoreText() {
  const input = $("branch");
  input.value = rowText(row.list, row.choice);
  input.title = row.choice === undefined ? "records of every branch, and those without one" : input.value;
  if (document.activeElement === input) input.select();
}

function openMenu(text) {
  menu = { text, items: [], active: -1 };
  drawMenu();
}

function closeMenu() {
  menu = null;
  drawMenu();
  restoreText();
}

// drawMenu draws the open menu: all and (no branch), a line, the branches,
// then how many more a search would find.
function drawMenu() {
  const m = $("branch-menu");
  const input = $("branch");
  input.removeAttribute("aria-activedescendant");
  const got = menu ? branchMenu(row.list, menu.text) : { items: [], more: 0 };
  if (menu) menu.items = got.items;
  input.setAttribute("aria-expanded", String(got.items.length > 0));
  if (!got.items.length) {
    m.hidden = true;
    return;
  }
  const now = Date.now();
  const named = (i) => typeof i.choice === "string";
  const lines = [];
  got.items.forEach((item, i) => {
    if (i > 0 && named(item) && !named(got.items[i - 1])) lines.push(line("div", "field-sep", "", "separator"));
    const o = line("div", "field-opt", "", "option");
    o.id = "branch-opt-" + i;
    o.append(line("span", "fo-path", item.label), line("span", "fo-type", ageText(item.last, now)));
    o.addEventListener("click", () => pick(item.choice));
    const on = i === menu.active;
    o.classList.toggle("active", on);
    o.setAttribute("aria-selected", String(on));
    if (on) input.setAttribute("aria-activedescendant", o.id);
    lines.push(o);
  });
  if (got.more > 0) lines.push(line("div", "field-more", "… " + got.more.toLocaleString() + " more: type to search", "presentation"));
  m.replaceChildren(...lines);
  placeUnder(m, input);
  const on = m.querySelector(".active");
  if (on) on.scrollIntoView({ block: "nearest" });
}

function line(tag, cls, text, role) {
  const n = document.createElement(tag);
  n.className = cls;
  n.textContent = text;
  if (role) n.setAttribute("role", role);
  return n;
}

function pick(choice) {
  closeMenu();
  onPick(choice);
}

function onKey(e) {
  if (e.key === "Enter") {
    // Enter is the box's own: it never reaches Apply (wireSubmit).
    e.stopPropagation();
    if (e.isComposing) return;
    e.preventDefault();
    const on = menu && menu.items[menu.active];
    if (on) pick(on.choice);
    else closeMenu();
  } else if (e.key === "ArrowDown" || e.key === "ArrowUp") {
    if (!menu) {
      if (e.key === "ArrowDown") openMenu("");
      return;
    }
    e.preventDefault();
    const n = menu.items.length;
    if (!n) return;
    const step = e.key === "ArrowDown" ? 1 : -1;
    menu.active = menu.active < 0 ? (step > 0 ? 0 : n - 1) : (menu.active + step + n) % n;
    drawMenu();
  } else if (e.key === "Escape" && menu) {
    e.preventDefault();
    closeMenu();
  }
}

// initBranchRow wires the box. onPick(choice) gets a choice from the menu:
// undefined (all), null (no branch) or a name.
export function initBranchRow(deps) {
  onPick = deps.onPick;
  const m = line("div", "field-menu", "", "listbox");
  m.id = "branch-menu";
  m.setAttribute("aria-label", "branches");
  m.hidden = true;
  // Keep focus in the box, so its blur doesn't close the menu first.
  m.addEventListener("mousedown", (e) => e.preventDefault());
  document.body.append(m);
  const input = $("branch");
  const open = () => {
    input.select();
    openMenu("");
  };
  // A press that opens the menu would put the caret where it landed and drop
  // the selection. With the menu open, it places the caret as usual.
  input.addEventListener("mousedown", (e) => {
    if (menu || e.button !== 0) return;
    e.preventDefault();
    if (document.activeElement === input) open();
    else input.focus();
  });
  input.addEventListener("focus", open);
  input.addEventListener("input", () => openMenu(input.value.trim()));
  input.addEventListener("blur", closeMenu);
  input.addEventListener("keydown", onKey);
  // The menu is placed once, so a scroll anywhere but in it closes it.
  document.addEventListener("scroll", (e) => {
    if (menu && e.target !== m && e.target !== input) closeMenu();
  }, true);
}
