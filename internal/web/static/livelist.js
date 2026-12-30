// livelist.js draws the Live view's lines: a scroller with one tall spacer and
// only the rows near the visible part in the DOM. Every row is ROW_H high and
// every column has a set width, so no code here measures a row (livelayout.js
// has the arithmetic). Log text is untrusted: it goes in as textContent only.

import { ROW_H, OVERSCAN, maxTop, visibleOf, windowOf, atBottom, scrollFor } from "./livelayout.js";

// The most rows kept outside the window for a selection that covers them. Its
// two end rows are always kept, so the selection itself never changes.
const HELD_MAX = 500;
const POOL_MAX = 4 * OVERSCAN;

function div(cls) {
  const d = document.createElement("div");
  d.className = cls;
  return d;
}

// createList fills root, which gives the list its size. line(i) is what row i
// shows, count() how many there are; the list asks for both when it draws.
//   onScroll({ byUser, atBottom }): the scroll position changed.
//   onOpen(i): a click on line i that selected no text.
//   onSelect(): a text selection started in the list.
//   stick(): whether a list at its end stays there when its height changes;
//     else its top stays.
export function createList({ root, line, count, onScroll, onOpen, onSelect, stick = () => true }) {
  const scroller = div("ll");
  scroller.tabIndex = 0; // the scroll keys work once it has the focus
  const head = div("ll-head");
  const body = div("ll-body");
  // The rows are in a box that stays with the visible part (position: sticky)
  // and is moved by draw(). Chrome scrolls a list before its page has drawn the
  // rows for the new place: in body itself, a fast scroll showed an empty list;
  // so it shows, for that frame, the rows of the last one.
  const pane = div("ll-rows");
  body.append(pane);
  scroller.append(head, body);
  root.append(scroller);

  let columns = [];
  let rows = []; // the drawn rows, by index, which is also their DOM order
  let pool = []; // spare ones, out of the DOM
  let viewH = 0; // the height the rows have; 0 until measured
  let hidden = true; // no box, so no scroll position to read or set
  let top = 0; // where the list should be; draw() moves the scroller there
  let seen = 0; // the scroller's own position, as last read or set
  let wrote = false; // draw() set the position, and its scroll event is due
  let pinned = false; // go to the end at the next draw, however many rows then
  let drawn = 0; // count() at the last draw, moved along by shift()
  let height = -1; // the spacer's, in rows
  let frame = 0;
  let selecting = false; // a selection started in the list
  let selected = false; // one has an end in it

  function schedule() {
    if (!frame) frame = requestAnimationFrame(draw);
  }

  // settle applies what was asked for since the last draw to top.
  function settle(n) {
    const max = maxTop(viewH, n);
    top = pinned ? max : Math.max(0, Math.min(top, max));
  }

  function setCells(row) {
    while (row.cells.length > columns.length) {
      row.cells.pop().remove();
      row.texts.pop();
      row.classes.pop();
    }
    while (row.cells.length < columns.length) {
      const c = div("ll-cell");
      if (!row.note) row.el.append(c);
      row.cells.push(c);
      row.texts.push("");
      row.classes.push("ll-cell");
    }
    row.cells.forEach((c, i) => { c.style.width = columns[i].width + "px"; });
  }

  function newRow() {
    const row = { el: div("ll-row"), cls: "ll-row", index: -1, at: -1, cells: [], texts: [], classes: [], note: null };
    setCells(row);
    return row;
  }

  // fill shows line i in row, and touches only what differs.
  function fill(row, i) {
    const l = line(i);
    if (row.at !== i) {
      row.el.style.transform = `translateY(${i * ROW_H}px)`;
      row.at = i;
    }
    let cls = "ll-row";
    if (l.notice !== undefined) cls += " ll-notice";
    if (l.hit) cls += " ll-hit";
    if (l.current) cls += " ll-current";
    if (row.cls !== cls) row.el.className = row.cls = cls;
    if (l.notice !== undefined) {
      if (!row.note) {
        row.note = div("ll-note");
        row.el.replaceChildren(row.note);
      }
      if (row.note.textContent !== l.notice) row.note.textContent = l.notice;
      return;
    }
    if (row.note) {
      row.note = null;
      row.el.replaceChildren(...row.cells);
    }
    for (let c = 0; c < columns.length; c++) {
      const text = l.cells[c] ?? "";
      if (row.texts[c] !== text) row.cells[c].textContent = row.texts[c] = text;
      let cc = "ll-cell";
      const own = text && columns[c].cls?.(text, l);
      if (own) cc += " " + own;
      if (l.bad?.includes(c)) cc += " ll-bad";
      if (row.classes[c] !== cc) row.cells[c].className = row.classes[c] = cc;
    }
  }

  // selection is the text selection when one of its ends is in the list.
  function selection() {
    const s = document.getSelection();
    if (!s || s.isCollapsed || !s.rangeCount) return null;
    return body.contains(s.anchorNode) || body.contains(s.focusNode) ? s : null;
  }

  // holder tells which rows outside the window stay for the selection.
  function holder() {
    // Asking for the selection makes Chrome lay out the page there and then, so
    // a draw while nothing is selected doesn't.
    const s = selected ? selection() : null;
    if (!s) return () => false;
    const range = s.getRangeAt(0);
    let room = HELD_MAX;
    return ({ el }) => range.intersectsNode(el) &&
      (el.contains(s.anchorNode) || el.contains(s.focusNode) || room-- > 0);
  }

  function draw() {
    frame = 0;
    if (hidden) return;
    const n = count();
    settle(n);
    pinned = false;
    drawn = n;
    if (height !== n) {
      body.style.height = n * ROW_H + "px";
      height = n;
    }
    const move = Math.abs(top - seen) >= 1;
    if (!move) top = seen; // only the browser's rounding
    const { first, last } = windowOf(top, viewH, n);
    const held = holder();
    const have = new Map();
    const spare = [];
    for (const row of rows) {
      const i = row.index;
      if ((i >= first && i <= last) || (i >= 0 && i < n && held(row))) have.set(i, row);
      else spare.push(row);
    }
    // Spare rows are taken in DOM order, so after a jump they already stand in
    // the order they are needed.
    const fresh = new Set();
    for (let i = first; i <= last; i++) {
      if (have.has(i)) continue;
      const row = spare.shift() ?? pool.pop() ?? newRow();
      row.index = i;
      have.set(i, row);
      fresh.add(row);
    }
    for (const row of spare) {
      row.el.remove();
      if (pool.length < POOL_MAX) pool.push(row);
    }
    rows = [...have.values()].sort((a, b) => a.index - b.index);
    // The DOM order must be the lines' order, or a selection over several rows
    // covers the wrong ones. Only rows new to their place move: moving a kept
    // one would end a selection in it.
    let next = null;
    for (let k = rows.length - 1; k >= 0; k--) {
      const row = rows[k];
      if (fresh.has(row) && (row.el.parentNode !== pane || row.el.nextSibling !== next)) pane.insertBefore(row.el, next);
      next = row.el;
      fill(row, row.index);
    }
    pane.style.transform = `translateY(${-top}px)`;
    // Last, because it lays the list out: that is then the frame's one layout.
    if (move) {
      scroller.scrollTop = top;
      seen = top;
      wrote = true;
    }
  }

  function scrolled() {
    if (hidden) return;
    // A list that grew at its end (an error banner went) is scrolled by the
    // browser, and the event comes before the observer below hears of the size.
    // It is no reader's move; the observer takes the new place.
    if (Math.abs(scroller.clientHeight - ROW_H - viewH) >= 1) return;
    const now = scroller.scrollTop;
    const by = now - seen;
    if (!by && !wrote) return; // sideways
    // The browser may round a position it is given, by less than a pixel.
    const byUser = !(wrote && Math.abs(by) < 1) && by !== 0;
    wrote = false;
    seen = now;
    if (byUser) {
      // Added to what a waiting draw will do, so neither is lost.
      const n = count();
      settle(n);
      pinned = false;
      top += by;
      settle(n);
      schedule();
    } else if (!pinned) top += by;
    onScroll?.({ byUser, atBottom: place().atBottom });
  }

  const sizes = new ResizeObserver(([e]) => {
    const h = e.contentRect.height - ROW_H; // less the header row
    if (h <= 0) {
      hidden = true;
      return;
    }
    if (viewH && stick() && atBottom(top, viewH, drawn)) top = maxTop(h, drawn);
    viewH = h;
    hidden = false;
    // The browser may have moved the scroller for the new size.
    seen = scroller.scrollTop;
    schedule();
  });
  sizes.observe(scroller);

  function selectionChanged() {
    const s = selection();
    selected = s !== null;
    const now = s !== null && body.contains(s.anchorNode);
    if (now && !selecting) onSelect?.();
    if (!now && selecting) schedule(); // lets go of the rows it held
    selecting = now;
  }

  function clicked(e) {
    if (selection()) return;
    const row = rows.find((r) => r.el.contains(e.target));
    if (row && !row.note) onOpen?.(row.index);
  }

  scroller.addEventListener("scroll", scrolled, { passive: true });
  body.addEventListener("click", clicked);
  document.addEventListener("selectionchange", selectionChanged);

  // place is the rows that show ({ first, last }, last included) and whether
  // the end does, with every change so far, drawn or not.
  function place() {
    const n = count();
    settle(n);
    return { ...visibleOf(top, viewH, n), atBottom: atBottom(top, viewH, n) };
  }

  return {
    // setColumns takes [{ path, label, width, cls }]: width in px, cls(text, line)
    // the class names of a cell with that text, or "".
    setColumns(cols) {
      columns = cols.slice();
      const width = columns.reduce((sum, c) => sum + c.width, 0) + "px";
      head.style.width = body.style.width = width;
      head.replaceChildren(...columns.map((c) => {
        const h = div("ll-th");
        h.style.width = c.width + "px";
        h.dataset.path = c.path;
        h.textContent = h.title = c.label;
        return h;
      }));
      pool = [];
      rows.forEach(setCells);
      schedule();
    },
    // refresh draws again, once, in the next frame.
    refresh: schedule,
    toBottom() {
      pinned = true;
      schedule();
    },
    // shift tells that rows lines came in above the place (+) or went (-), so
    // that the text on screen stays where it is. Call it after the change.
    shift(n) {
      if (!n) return;
      top += n * ROW_H;
      drawn += n;
      for (const row of rows) row.index += n;
      schedule();
    },
    reveal(i) {
      const n = count();
      settle(n);
      pinned = false;
      top = scrollFor(i, top, viewH, n);
      schedule();
    },
    place,
    // selected is the lines the text selection covers ({ first, last }, last
    // included), or null. Lines between its ends may not be in the DOM.
    selected() {
      const s = selection();
      if (!s) return null;
      const range = s.getRangeAt(0);
      // A selection may end just before a row's text or start just after it:
      // that row has none of the text.
      const covered = rows.filter(({ el }) => {
        if (!range.intersectsNode(el)) return false;
        const part = document.createRange();
        part.selectNodeContents(el);
        if (el.contains(range.startContainer)) part.setStart(range.startContainer, range.startOffset);
        if (el.contains(range.endContainer)) part.setEnd(range.endContainer, range.endOffset);
        return part.toString() !== "";
      });
      return covered.length ? { first: covered[0].index, last: covered[covered.length - 1].index } : null;
    },
    destroy() {
      cancelAnimationFrame(frame);
      frame = -1; // schedule() does nothing from now on
      sizes.disconnect();
      document.removeEventListener("selectionchange", selectionChanged);
      scroller.remove();
    },
  };
}
