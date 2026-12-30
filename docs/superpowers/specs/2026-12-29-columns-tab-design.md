# Columns tab: checkboxes, and field settings for every app

- **Date:** 2026-12-29
- **Status:** Approved 2026-12-29

## Why

- The Columns tab marks a shown column with a dot. Nothing says how to turn one
  on, and the keyboard can't move through the list well.
- A click on a shown column opens its options panel, so hiding it takes three
  steps: open the panel, click the eye, click outside.
- Under All services the panel's visualizer, unit and label are disabled, since
  they are saved per app. Only a tooltip says so, so they look broken.
- A dragged width is saved in the settings, though it depends on the screen and
  the window.

## What you get

```
[x] message                   100%  ⋯
[x] module        (italic)    100%  ⋯
[ ] service.name              100%
```

**The list**

- Each field has a checkbox: checked when it is a column. A click on the box or
  the name shows or hides the column and never opens the panel.
- `⋯`, on shown columns only and always visible, opens the options panel. A
  click on a table heading still opens it too.
- Tab enters the list at one field; ↑ ↓ Home End move, Space toggles, → goes to
  the field's `⋯` and ← back. Focus and scroll stay when the list is redrawn.
- An adaptive column is checked and italic. Unchecking it hides it, so it is not
  added again. A pinned column that none of the results hold is checked.
- Every unchecked field's name is slightly dimmed and every checked one's is not, so
  the shown columns stand out in a quick look down the list. Today only hidden
  fields and those in none of the results are dimmed.
- Fields at 0% stay at the end, below a plain divider in place of the heading "Not in
  these results": the percentage says it, and on a large result, where only the
  newest matches are counted, the heading could be wrong.
- The last shown column's checkbox is disabled.
- *Add / Move* leaves the panel, with its submenu.
- The *filter by* and *group by* icons leave the panel: they changed the Query tab,
  which is not on show while the Columns tab is.

**Field settings**

- Type, unit, visualizer, label, hidden and wrap are saved per column name for
  every app, in `~/.config/loghorn/fields-log.toml` and `fields-otel.toml`. They
  work the same with one app chosen and under All, in the panel and in the
  Schema dialog.
- Which columns are on show, and their order, is part of the query (URL,
  remembered query, favorite), as before. No edit of it changes a default.

**Width**

- A dragged width is kept per column name and mode in the browser tab
  (`sessionStorage`), across reloads, apps and favorites. It is in no settings
  file, favorite or link. "Fit width" and a double-click still drop it.

## Non-goals

- Dragging headings to reorder columns (issue #64).
- Settings of one app that override the global ones.
- Converting old files. The per-app `fields-*.toml` are no longer read and stay
  where they are.

**It fails if** changing the column list writes to a settings file, or if a
control in the panel looks usable and isn't.

## Approaches

- **Global settings per column name. Chosen by the user.** An app's own columns
  generally have names of their own, so one setting per name is enough.
- **Formatting as part of the view**, saved only with a favorite. The same
  change would be needed again in every view.
- **Temporary formatting.** A label or unit could not be kept at all.
- **Global settings with a layer per app.** Useful only when two apps use one
  name for different things, and each save would have to ask where it goes.

## Left to the builder

- The look of the checkbox and `⋯`, within the list's present density.
