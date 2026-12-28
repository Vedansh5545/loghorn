// reading.js is the pure logic of Samples' rows: how many the page asks for,
// and in which order.

export const LOG_LIMIT = 2500; // logs in Samples, read as a text file
export const DEFAULT_LIMIT = 100; // every other list; serve's default
export const MAX_ROWS = 10000; // the largest LIMIT: serve's MaxLimit

// defaultLimit is the row limit of a view and source when LIMIT is unset.
export function defaultLimit(view, source) {
  return view === "samples" && source === "log" ? LOG_LIMIT : DEFAULT_LIMIT;
}

// isReading reports whether the rows read as a text file does: the newest
// matches, oldest first, opened at the last one. That is Samples of logs with
// no sort chosen.
export function isReading(view, source, sort) {
  return view === "samples" && source === "log" && !sort.field;
}

// orderChoices are ORDER's choices for timestamp, the default first; none where
// ORDER has a direction button instead.
export function orderChoices(view, source) {
  if (view !== "samples" || source !== "log") return [];
  return [
    { value: "latest", label: "latest, reading down", sort: { field: "", desc: true } },
    { value: "newest", label: "newest first", sort: { field: "timestamp", desc: true } },
    { value: "oldest", label: "oldest first", sort: { field: "timestamp", desc: false } },
  ];
}
