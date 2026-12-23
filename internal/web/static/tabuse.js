// loghorn tabs: which of the open tabs was used last (no DOM). A tab holds
// /api/events while it is visible, and the last used one while hidden too, so
// a view sent from an AI client reaches the page behind the client's window
// instead of opening another tab. Only that one: Chrome allows six HTTP/1.1
// connections per host across every tab.

const KEY = "loghorn.used";

// makeTabUse tracks this tab over channel, a BroadcastChannel its other tabs
// share; null (the browser has none) means a hidden tab never holds the
// stream. onLost runs when another tab is used. store, the tab's
// sessionStorage, carries its use over a reload: a hidden page that a view
// reloaded is still the last used one. now is the clock.
export function makeTabUse(channel, onLost, store = null, now = Date.now) {
  let last = false;
  let at = 0;
  try {
    const e = JSON.parse(store.getItem(KEY));
    last = e.last === true;
    at = Number.isInteger(e.at) ? e.at : 0;
  } catch {
    // no store, or nothing in it yet
  }
  const save = () => {
    try {
      store.setItem(KEY, JSON.stringify({ last, at }));
    } catch {
      // the use is then forgotten at a reload
    }
  };
  if (channel) {
    channel.onmessage = () => {
      last = false;
      save();
      onLost();
    };
  }
  return {
    // use marks this tab as used now. The server ranks tabs by the at their
    // stream opened with, so the caller then opens its stream anew: each
    // time, since a tab of another browser, or on localhost instead of
    // 127.0.0.1, may have been used since and shares no channel.
    use() {
      last = true;
      at = now();
      save();
      if (channel) channel.postMessage("used");
    },
    // at is when this tab was last used, in ms; 0 if it never was.
    at: () => at,
    // holds reports whether the tab should hold the stream.
    holds: (hidden) => !hidden || (last && !!channel),
  };
}
