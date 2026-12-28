# Live view: performance in Chrome

Measured on 2026-12-27 with `internal/web/demo/livebench.mjs`: the installed Chrome
159.0.8154.113 on a MacBook Pro (Apple M5 Pro, macOS 26.6.2, a 60 Hz screen), a page of
1440×900, 50,000 lines held and 1,000 more a second. A tenth of the lines have line
breaks and one in 200 a message of over 2 KB. The numbers come from DevTools
performance traces.

Every target is met on this Mac. With the page's CPU slowed down fourfold, the 16 ms
frames hold while following and miss by 0.7 ms once while scrolling; tasks over 50 ms
remain only while loading 100 MB of wide columns (see below).

## Against the targets

"Before" and "after" are the runs in a **visible** window, before and after the fixes
below; "headless" is the same Chrome without a window, after them.

| Target | Before (visible) | After (visible) | After (headless) |
|---|---|---|---|
| Script, style and layout under 16 ms a frame, following for 30 s: worst (99th percentile) | 9.7 ms (6.9) | 5.5 ms (4.3) | 4.3 ms (4.1) |
| The same, scrolling end to end and back in 5 s, paused | 4.4 ms (1.4) | 4.9 ms (1.2) | 4.3 ms (1.4) |
| No task over 50 ms: longest, following | 29 ms | 6 ms | 3 ms |
| … scrolling | 5 ms | 5 ms | 5 ms |
| … typing in Filter, in Find | 9, 4 ms | 6, 5 ms | 28, 5 ms |
| … adding a column while following | 12 ms | 9 ms | 12 ms |
| … opening and loading 50,000 lines | 8 ms | 8 ms | 7 ms |
| … wide columns up to 100 MB | **70 ms, 2 over 50** | 31 ms | 17 ms |
| A search result within 100 ms: slowest key of `timeout`, Filter, Find | 10, 11 ms | 14, 6 ms | 8, 13 ms |
| First rows within 500 ms of clicking Live, worst of 5 | 82 ms | 74 ms | 79 ms |
| About 12 MB for four columns: heap added by Live (text alone) | 9.3 MB (7.1) | 9.4 MB (7.1) | 9.3 MB (7.1) |
| Never much over 100 MB of text (heap added) | 100 MB (100.8) | 100 MB (100.8) | 100 MB (100.8) |

A search result is timed from the key to the end of the frame that shows the match
count. Heap is after a forced garbage collection, less that of the page showing
Samples.

Also measured: all 50,000 lines are held 1.4 s after opening. An added column is
filled for all of them in 1.4 s (1.1 s before: its first answer is now a small one).
A request to `/api/live` while following takes 20 ms (median), at most 25 ms
(visible, after; headless, over two runs, 20 to 24 and at most 39 ms).

## Layout

- The list lays out a bounded number of nodes, whatever it holds: at most 302 while
  following and 948 while scrolling, of at most 997 in the page's layout.
- While following and while scrolling there is no forced synchronous layout. Before,
  asking for the text selection forced one or two in most redraws (169 in 30 s).
- While the list is still growing, each redraw forces one layout, by setting the scroll
  position after the new height (22 ms altogether for 100 MB of wide columns, 13 ms
  before, over fewer redraws). It comes last in the redraw, so it is that frame's own layout done
  early, not a second one. The browser offers no way to set a position it hasn't laid
  out. Adding a column forces one in redrawing the Columns tab (under 1 ms).

## What was fixed

1. **A fast scroll showed an empty list.** Chrome scrolls the list before the page has
   drawn the rows for the new place, and 10 spare rows are not enough above about
   10,000 px/s. The frame times didn't show it; pictures of the frames did. The rows are now in a
   box that stays with the visible part, so such a frame shows the rows of the last one.

   | Scroll speed | Pictures with a blank part, before | After (visible and headless) |
   |---|---|---|
   | 440,000 px/s (end to end in 2.5 s) | 239 of 242, some wholly blank | 0 |
   | 40,000 px/s | 236 of 240 | 0 |
   | 20,000 px/s | 177 of 242 | 0 |
   | 10,000 and 5,000 px/s | 0 | 0 |

   How much was blank before varied from run to run, from none to nearly all.
2. **Wide lines came 10,000 at a time**, tens of MB parsed and added in one task. The page
   now asks for about 8 MB of text at once, by the width of the lines it holds.
3. **The text selection is asked for only while there is one** in the list.

## On a slower machine

With the page's CPU slowed down fourfold (`SLOWER=4`, **headless**, after the fixes; the
visible run of this was spoilt by a click in its window):

- Following: at worst 15.8 ms a frame, longest task 44 ms.
- Scrolling: 6.5 ms at the 99th percentile; one frame of 305 took **16.7 ms**. No blank part.
- Search: at most 71 ms (Filter) and 61 ms (Find).
- First rows: at most 100 ms. Longest task on opening 37 ms, on adding a column 45 ms.
  While the 50,000 lines load, 8 of 21 frames took over 16 ms, the worst 64 ms.
- Loading wide columns up to 100 MB: **2 tasks over 50 ms, the longest 70 ms.** That
  part of the visible run, which the click didn't reach, was worse: **7 tasks over
  50 ms, the longest 87 ms.**

## Repeating it

```
go build -o /tmp/lhdemo ./internal/web/demo
PLAYWRIGHT=<folder of the npm package playwright> \
  node internal/web/demo/livebench.mjs /tmp/lhdemo /tmp/traces
```

It starts the demo itself (`-seed 50000 -rate 1000`) and takes under two minutes. Name
scenarios after the folder to run only those (`follow scroll`). It runs headless;
`--visible` opens a window, in which a click pauses the view and spoils the run. The
folder gets the traces, for DevTools' Performance panel.
