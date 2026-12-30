# Columns Tab Implementation Plan

> **For agentic workers:** run this plan with the `orchestrating-plans` skill. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** the Columns tab's fields toggle with a checkbox and the keyboard, field settings are saved for every app (also under All), and a column's width stays in the browser tab.

**Architecture:** `putSchema` and `effective` read and write `fields-<source>.toml` in the config base folder instead of an app's folder, and the page's "no saving under All" guard for field settings goes. Widths leave `schema.Field` for a small module over `sessionStorage`. The Columns tab's list is rebuilt from rows of a checkbox, a name and a `⋯` button, with one tab stop.

**Tech Stack:** Go, plain JavaScript modules tested with `node --test` (through `go test ./internal/web/`), headless Playwright for hand checks.

**Spec:** `docs/superpowers/specs/2026-12-29-columns-tab-design.md`

## Global Constraints

- Field settings are per column name for every app, in `<config base>/fields-log.toml` and `fields-otel.toml`. No per-app layer, no migration code; the old per-app files are neither read, changed nor deleted.
- No edit of the column list (show, hide, move, A→Z, show all, restore defaults) writes a settings file.
- Width is in no settings file, favorite, page URL or request.
- App favorites stay per app: `readOnly()`, `favWritable` and the favorites' `NEED_APP` texts keep their behavior.
- A field save sends `type` and `visualizer` only when the user set them (CLAUDE.md).
- `internal/web/static/columns.js` and other pure modules have no DOM; their tests are in `internal/web/jstest/`.
- Tests and demos never touch the real `~/.config/loghorn`, serve or data folder: set `HOME` to a temp folder. Build the demo with `go build -o <scratch>/lhdemo ./internal/web/demo` and run it with `-seed 300` on a free port; stop only the process you started.
- The repository is public: no private app names, paths or IDs anywhere.

## Review Focus

- Two columns are on show and the user unchecks both before the first query answers: one stays shown, and its box ends up checked. (Task 3)
- The query after a toggle fails or is superseded: the boxes show the real state, not the click. (Task 3)
- The user checks several fields in a row by keyboard while results come in: focus stays on the field moved to last, not on the one toggled, and the list doesn't jump. (Task 3)
- A settings file from an earlier version still has `width` keys: it loads, and its other settings apply. (Task 2)
- `sessionStorage` is blocked or holds garbage: widths work until reload, with no error shown. (Task 2)

---

### Task 1: Field settings for every app

Review: full

**Files:**
- Modify: `internal/web/server.go` (`saveApp`, `effective`, `putSchema`)
- Modify: `internal/web/static/app.js` (`NEED_APP`, `syncReadOnly`, `noSaveWhy`, `columnIcons`, `drawColumnMenu`, `saveFieldFormat`, `fillSchemaDialog`, `saveSchema`)
- Test: `internal/web/server_test.go`
- Docs: `docs/guide/web-view.md`, `docs/DECISIONS.md`, `CLAUDE.md`

**Interfaces:**
- Produces: `PUT /api/schema?source=S[&app=A]` saves to `<ConfigBase>/fields-S.toml` whatever `app` is (absent, one app, `*`) and answers `{"path": …}`. `GET /api/schema` applies those settings for every `app`, `*` included.

- [ ] **Step 1: Change the tests first.** In `server_test.go`:
  - `TestSchemaPutWritesFile`: `want := filepath.Join(f.base, "fields-log.toml")`.
  - `TestSchemaPutMergesBySource`: `want := filepath.Join(f.base, "fields-otel.toml")`. Replace the "Another app and the all-apps view apply nothing" block: for `shop-api` and `*`, `duration_ms` has `Saved` and type `duration`. Replace the 400 for `app=*` by: `PUT …&app=*` with `{"fields":[{"path":"name","label":"op"}]}` answers 200 with the same path; then `GET` for `shop-api` shows label `op` on `name`, and the file holds two `[[field]]` tables.
  - `TestSchemaPutConcurrentMerge`: read from `f.base`; send half the requests with `app=*`.
  - `TestSchemaPutOtelWritesOtelDir` and the setup near line 379 (which writes `fields-log.toml` into an app's folder): use `f.base`.
  - New `TestSchemaIgnoresAppFile`: write `fields-otel.toml` with a label for `name` into `f.svcDir("shop-api")`; `GET /api/schema?source=otel&app=shop-api` shows no label and `Saved` false for `name`; after a `PUT` of another field, the app's file is byte for byte unchanged.
- [ ] **Step 2: Run them, see them fail.** `go test ./internal/web/ -run 'TestSchema' -count=1`
- [ ] **Step 3: Server.** `effective` loads `schema.LoadFields(s.o.ConfigBase, source)` for every app. `putSchema` merges into `s.o.ConfigBase`. Remove `saveApp`, and `appDir` if nothing uses it. Correct the comments that say settings are the app's.
- [ ] **Step 4: Run the tests, see them pass.** `go test ./internal/web/ ./internal/schema/ -count=1`
- [ ] **Step 5: Page.** Remove `noSaveWhy` and each use: the Schema dialog's Save, the panel's controls and the wrap icon work under All. In `saveFieldFormat` remove the whole "Under All nothing is saved" branch. `syncReadOnly` has nothing left to do: remove it and its calls. The Schema dialog's title is `Schema · Logs` or `Schema · Spans`, with no app. Keep `NEED_APP` for favorites. An edit made just before the user changes app must still be saved: in `saveFieldFormat`'s `run`, a changed app no longer cancels the `PUT` (build the body when the edit is made if `schemaData` was replaced), only the redraw after it.
- [ ] **Step 6: Check in a browser** (demo, `/app/*/logs`): set message's visualizer to `json` and a label in the panel. Both show in the table, survive a reload, and show under `/app/synthetic/logs`. Same for `unit` on `timestamp`, the wrap icon, and a label saved from the Schema dialog under All.
- [ ] **Step 7: Docs.** In `web-view.md`, "Favorites and field settings": favorites are per service or global; field settings are global, in `~/.config/loghorn/fields-log.toml` and `fields-otel.toml`, for a column name in every service; per-service `fields-*.toml` of earlier versions are no longer read, and their `[[field]]` entries can be pasted into the global file. Correct "saved to the app's field settings at once". Add `D-079 Field settings are per column name, for every app` to `DECISIONS.md` in D-078's form (decided by the user; cost: two apps can't format one name differently; rejected: the spec's other approaches; also that width is the tab's, Task 2). In `CLAUDE.md`, correct the bullets "Field settings in `fields-<source>.toml` …" and "App favorites and field settings belong to the selected app …".
- [ ] **Step 8: Commit** `feat(web): field settings apply to every app and save under All`

### Task 2: Column widths stay in the browser tab

**Files:**
- Create: `internal/web/static/widths.js`, `internal/web/jstest/widths.test.mjs`
- Modify: `internal/web/static/app.js` (`savedWidths`, `resizeGrip`, `startResize`, `columnIcons`, `fitColumn`, `saveFieldFormat`, `schemaFieldBody`, `initLive`'s `widths` and `saveWidth`), `internal/schema/types.go`, `internal/schema/saved.go`
- Test: `internal/schema/saved_test.go`
- Docs: `docs/guide/web-view.md`, `CLAUDE.md`

**Interfaces:**
- Consumes: Task 1's `saveFieldFormat` (no branch for All).
- Produces, in `widths.js`: `export function tabWidths(store)` → `{ all(source), set(source, path, px) }`. `store` is a Storage-like object or null. `all` returns a plain `{path: px}` copy; `set` with `px` 0 drops the entry. Kept as JSON under the key `loghorn.widths.<source>`. In `app.js`: `saveWidth(path, px)`, used by Samples and Live.

- [ ] **Step 1: Write the failing JS tests** in `widths.test.mjs`:
  - `set("log","message",300)` then `all("log")` is `{message:300}` and `all("otel")` is `{}`.
  - A second `tabWidths` over the same store reads the same widths.
  - `set(…, 0)` removes the entry.
  - With a null store, and with one whose `getItem` and `setItem` throw, `set` then `all` still answers the width, and nothing throws.
  - Stored text `nonsense`, `[]`, `{"a":"x","b":-5,"c":null,"d":120}`: `all` is `{}`, `{}`, `{d:120}`.
  - A path named `__proto__` is kept as an ordinary entry or ignored, and changes no other object.
- [ ] **Step 2: Run, see them fail.** `go test ./internal/web/ -run TestColumnsJS -count=1`
- [ ] **Step 3: Write `widths.js`;** run again, see them pass.
- [ ] **Step 4: Go tests.** In `saved_test.go`, drop the negative-width case and replace `Width` in the merge tests by `Label` or `Wrap`, keeping what each test proves. Add `TestLoadFieldsIgnoresWidth`: a file with `path = "a"`, `label = "A"`, `width = 120` loads with label `A`; after a `MergeFields` of another field the file holds no `width`.
- [ ] **Step 5: Remove `Width`** from `schema.Field`, `validateField` and `Effective`. Run `go vet ./... && go test ./internal/schema/ ./internal/web/ -count=1`.
- [ ] **Step 6: Page.** `savedWidths()` is the tab's widths for `state.source`, with `tempWidths` over them. `saveWidth(path, px)` sets the tab's width and lays out again (`holdPlace(applyWidths)`; Live: its `layoutLive`), with no request. The grip's drag and double-click, `fitColumn` and Live use it; the panel's "fit width" icon is on when the tab has a width. `saveFieldFormat` and `schemaFieldBody` no longer know width. `tempWidths` stays, for the Table view's metric columns only. Opening a favorite, changing app or "restore defaults" does not clear the tab's widths.
- [ ] **Step 7: Check in a browser:** drag a column in Samples: no `PUT` is sent; the width survives a reload and an app change, also under All; double-click and "fit width" drop it; the page URL and "Copy link" don't change. The same in Live.
- [ ] **Step 8: Docs.** `web-view.md`: a dragged width lasts for the browser tab. `CLAUDE.md`: the `omitzero` bullet no longer names `schema.Field.Width` (drop the example, keep the rule); "a width or label edit freezes" names only a label.
- [ ] **Step 9: Commit** `feat(web): keep column widths in the browser tab`

### Task 3: Checkboxes and keyboard in the Columns tab

Model: opus

**Files:**
- Modify: `internal/web/static/columns.js`, `internal/web/static/app.js` (`fieldMark`, `renderColumnNames`, `columnName`, `hideColumn`, `refreshColumnMenu`, `drawColumnMenu`, `openColumnSubmenu`, `closeColumnMenu`, `wireColumns`), `internal/web/static/app.css`, `internal/web/static/index.html` (`#col-sub`)
- Test: `internal/web/jstest/columns.test.mjs`
- Docs: `docs/guide/web-view.md`

**Interfaces:**
- Produces, in `columns.js`:
  - `export function fieldBox({ path, cols, pins, hide, live })` → `{ checked, mark, tip }`. `cols` is the shown columns (`{path, adaptive}`), `pins` and `hide` path lists. It replaces `fieldMark`; marks and tips are `fieldMark`'s, except that `mark` is never `hid`: `""` with the tip `hidden`.
  - `export function listMove(key, i, n)` → the index to go to for `ArrowDown`, `ArrowUp`, `Home`, `End` in a list of `n` (no wrap-around), or -1 for any other key or an empty list.

- [ ] **Step 1: Write the failing tests** in `columns.test.mjs`:
  - `fieldBox`: shown pin → checked, `pin`; adaptive → checked, `auto`; pin in no result → checked, `pin`, tip `pinned, but in none of these results`; hidden → unchecked; other → unchecked, no tip; with `live`, only `cols` decides, whatever `pins` and `hide` hold.
  - `listMove("ArrowDown",0,3)=1`, `("ArrowDown",2,3)=2`, `("ArrowUp",0,3)=0`, `("Home",2,3)=0`, `("End",0,3)=2`, `("a",1,3)=-1`, `("ArrowDown",0,0)=-1`.
- [ ] **Step 2: Run, see them fail,** write both functions, see them pass. `go test ./internal/web/ -run TestColumnsJS -count=1`
- [ ] **Step 3: The row.** `columnName` returns a `div.colname` with `data-path`, holding a `label` (checkbox, path and `flabel`, percent) and, for a column on show, a `button.col-more` `⋯` with `aria-haspopup`, `aria-label` `options for <path>` and title `options`. The checkbox's `aria-label` is the present button's text. Checking calls `addColumn`, unchecking `hideColumn`. `⋯` calls `openColumnMenu(path, button)`; `refreshColumnMenu` must find that button again after a redraw. The checkbox of the only checked field is disabled, with the title `the last column cannot be hidden`.
- [ ] **Step 4: Toggling before the answer.** `hideColumn` decides "last column" from the columns that will be left counting toggles not yet answered, not from the last result alone; a refused hide redraws the list. When the query a toggle started fails, the list is redrawn from the real state (a superseded one is redrawn by its successor).
- [ ] **Step 5: Keyboard and focus.** One checkbox has `tabIndex` 0 (the last one focused, else the first); the others and every `⋯` have -1. Keys per the spec; → does nothing on a field with no `⋯`; Esc in the panel closes it and puts focus back on its `⋯`. `renderColumnNames` keeps the list's scroll position, and focus by path and part (box or `⋯`; the box when the `⋯` is gone); a field the filter box removed gives its place to the first one. It never takes focus from elsewhere.
- [ ] **Step 6: Remove Add / Move:** the menu item, `openColumnSubmenu`, `moveColumnAfter`, `#col-sub` in the HTML, its CSS, and what only they used (`menu-list`, `menu-empty` if unused elsewhere). Remove the CSS of `.col-mark` and `.col-hid`.
  Also remove the panel's **filter by** and **group by** icons (`columnIcons`), with `filterByColumn`, `groupByColumn`, their entries in the icon table and any helper only they used. The gap before them goes too, so the row keeps one gap between the move arrows and fit width / wrap.
- [ ] **Step 7: Style.** Rows keep their present height or within 2 px of it. `⋯` looks like the favorites' button but is always visible, muted. The path of every unchecked field is `var(--muted)`, in both parts of the list, and that of a checked one `var(--fg)`, also among the 0% fields (this replaces the `.col-group ~ .colname` rule); hover and focus stay readable. No strike-through. The 0% fields stay last, A to Z, but the "Not in these results" heading becomes a plain divider line (an `hr`, no text), drawn only when there are fields on both sides of it; remove the `.col-group` CSS and correct the comment of `renderColumnNames`. Focus rings are visible on the box and `⋯`. A long path is cut with an ellipsis and never pushes the percent or `⋯` out. Check the light and the dark theme.
- [ ] **Step 8: Check in a browser** with real key presses and clicks (screenshots of both themes): toggle by box, name and Space; uncheck an adaptive column (it doesn't come back); each Review Focus line of Task 3, with `/api/query` delayed and then failed through Playwright's `route`; the panel from `⋯` stays open and placed after a visualizer change; the same list in Live; the filter box; the 0% fields below the divider.
- [ ] **Step 9: Docs.** `web-view.md`: the checkbox, `⋯`, the keys; no *Add / Move*, trash icon or dot, and no filter by or group by in the panel.
- [ ] **Step 10: Commit** `feat(web): Columns tab with checkboxes and keyboard control`
