// livelayout.js is the arithmetic of the Live view's list. Every row has the
// same height, so a row's place is its index times ROW_H and nothing is ever
// measured. No DOM, so node can test it.

export const ROW_H = 22, OVERSCAN = 10;

const clamp = (v, lo, hi) => Math.max(lo, Math.min(v, hi));

// maxTop is the scrollTop that shows the end of the list.
export function maxTop(viewH, count) {
  return Math.max(0, count * ROW_H - viewH);
}

// visibleOf is the rows that show, wholly or in part: { first, last }, both
// included; last is first - 1 when there are none.
export function visibleOf(scrollTop, viewH, count) {
  if (!count) return { first: 0, last: -1 };
  const top = clamp(scrollTop, 0, maxTop(viewH, count));
  const first = clamp(Math.floor(top / ROW_H), 0, count - 1);
  return { first, last: clamp(Math.ceil((top + viewH) / ROW_H) - 1, first, count - 1) };
}

// windowOf is the rows to draw: the visible ones and OVERSCAN on each side.
export function windowOf(scrollTop, viewH, count) {
  const { first, last } = visibleOf(scrollTop, viewH, count);
  return { first: Math.max(0, first - OVERSCAN), last: Math.min(count - 1, last + OVERSCAN) };
}

// atBottom allows half a row: scroll positions are fractional on some screens.
export function atBottom(scrollTop, viewH, count) {
  return scrollTop >= maxTop(viewH, count) - ROW_H / 2;
}

// scrollFor is the scrollTop that brings row index wholly into view, moving as
// little as it can: scrollTop itself when the row already shows.
export function scrollFor(index, scrollTop, viewH, count) {
  const top = clamp(index, 0, Math.max(0, count - 1)) * ROW_H;
  let to = scrollTop;
  if (top < scrollTop || viewH < ROW_H) to = top;
  else if (top + ROW_H > scrollTop + viewH) to = top + ROW_H - viewH;
  return clamp(to, 0, maxTop(viewH, count));
}

// columnChars is the width a column has until the user drags it, in characters:
// from what the column holds, never from the rows, so a new line can't change
// it. The heading always fits.
export function columnChars({ path, type, visualizer }, heading) {
  return Math.max(wants(path, type, visualizer), heading.length + 1);
}

function wants(path, type, visualizer) {
  if (path === "message") return 72;
  if (visualizer === "local-time") return 23; // with the date, for older days
  if (visualizer === "severity") return 9;
  if (visualizer === "sql" || visualizer === "json" || visualizer === "multiline") return 80;
  if (/(^|\.)(trace|trace_id)$/.test(path)) return 32;
  if (/(^|\.)(\w+_)?span_?id$/i.test(path)) return 16;
  if (type === "bool") return 6;
  if (type === "int" || type === "float" || type === "duration") return 10;
  return path === "name" ? 40 : 24;
}
