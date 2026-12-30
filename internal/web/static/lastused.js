// loghorn's last used app, environments and queries: what fills in the parts
// a page URL leaves out. Each is kept twice, for the tab (sessionStorage) and
// for the browser (localStorage). A tab reads its own first, so another tab's
// doesn't reach it; a new tab starts from the browser's. The branch is never
// kept. Settings of the page itself (the sidebar, the copy format, …) are not
// kept here: they are the browser's alone.

// lastUsed is a memory over two Storage-like objects, either of which may be
// null. get is the tab's value, else the browser's, else null; set writes
// both. A store that throws (blocked, full) is skipped: what is remembered
// is a convenience only.
export function lastUsed(tab, browser) {
  const stores = [tab, browser].filter(Boolean);
  return {
    get(key) {
      for (const s of stores) {
        try {
          const v = s.getItem(key);
          if (v !== null) return v;
        } catch {
          // the next store may answer
        }
      }
      return null;
    },
    set(key, value) {
      for (const s of stores) {
        try {
          s.setItem(key, value);
        } catch {
          // the other store may take it
        }
      }
    },
  };
}

const mode = (tests) => (tests ? "test" : "app");

// KEYS names the entries: place holds {app, tests, source} as JSON, env an
// app's environment in a mode, state an app's query over a source in a mode.
// An app's key may hold dots, so the fixed parts come last: no two apps share
// an entry.
export const KEYS = {
  place: "loghorn.last",
  env: (app, tests) => "loghorn.env." + app + "." + mode(tests),
  state: (app, source, tests) => "loghorn.state." + (app || "default") + "." + mode(tests) + "." + source,
};

// lastPlace is the place last (a lastUsed) remembers: app "", App mode and
// Spans where there is none or it can't be read.
export function lastPlace(last) {
  let p = null;
  try {
    p = JSON.parse(last.get(KEYS.place) || "null");
  } catch {
    // as none
  }
  const { app, tests, source } = p || {};
  return { app: typeof app === "string" ? app : "", tests: tests === true, source: source === "log" ? "log" : "otel" };
}

// opened is the window's storage called name; null when reading it throws
// (storage blocked) or there is no window (the tests).
export function opened(name) {
  try {
    return window[name];
  } catch {
    return null;
  }
}

// memory is the page's own.
export const memory = lastUsed(opened("sessionStorage"), opened("localStorage"));
