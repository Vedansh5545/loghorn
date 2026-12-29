// Dragged column widths. They are the tab's alone (sessionStorage): a width
// depends on this screen and window, so no settings file, favorite, URL or
// request holds one.

const key = (source) => "loghorn.widths." + source;

// tabWidths keeps each source's widths, in pixels by path, in store: a
// Storage-like object, or null. What it has read or set stays in memory, so
// a blocked, full or garbled store costs only the widths after a reload.
export function tabWidths(store) {
  const loaded = new Map(); // by source: Map of path to px

  const widthsOf = (source) => {
    let m = loaded.get(source);
    if (m) return m;
    let kept = null;
    try {
      kept = JSON.parse(store.getItem(key(source)));
    } catch {
      // none
    }
    if (!kept || typeof kept !== "object" || Array.isArray(kept)) kept = {};
    m = new Map(Object.entries(kept).filter(([, px]) => Number.isFinite(px) && px > 0));
    loaded.set(source, m);
    return m;
  };

  return {
    // all is a copy of the source's widths.
    all: (source) => Object.fromEntries(widthsOf(source)),
    // set keeps path's width; 0 drops it.
    set(source, path, px) {
      const m = widthsOf(source);
      if (px > 0) m.set(path, px);
      else m.delete(path);
      try {
        store.setItem(key(source), JSON.stringify(Object.fromEntries(m)));
      } catch {
        // until reload
      }
    },
  };
}
