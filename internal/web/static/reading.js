// reading.js is the pure logic of Samples' rows: how many the page asks for.

export const LOG_LIMIT = 2500; // logs in Samples, read as a text file
export const DEFAULT_LIMIT = 100; // every other list; serve's default
export const MAX_ROWS = 10000; // the largest LIMIT: serve's MaxLimit

// defaultLimit is the row limit of a view and source when LIMIT is unset.
export function defaultLimit(view, source) {
  return view === "samples" && source === "log" ? LOG_LIMIT : DEFAULT_LIMIT;
}
