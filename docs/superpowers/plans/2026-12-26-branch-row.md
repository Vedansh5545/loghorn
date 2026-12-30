# Branch Row Implementation Plan (plan 1 of 2)

> **For agentic workers:** executed with the `orchestrating-plans` skill: one task runner per task, each with its own fresh reviewer. Steps use checkbox (`- [ ]`) syntax.

**Goal:** The header's worktree box goes; a `Branch` row in the sidebar's Query pane narrows to one branch or to records without one, `all` by default, applied by Apply.

**Architecture:** `branch` stays a facet of the page's focus (`focusJSON()`, beside `q`), so every record request and favorite count already honours it. The page stops reading, writing and adopting `repo`; its focus becomes mode, environment and branch, with a separate waiting pick that the next run applies. On the server, only the default focus and the checkout's page URL change.

**Tech Stack:** Go (cgo, DuckDB), vanilla ES modules, `node --test` via `TestColumnsJS`, Playwright browser checks against `internal/web/demo`.

**Spec:** `docs/superpowers/specs/2026-12-26-branch-row-design.md`. Read it and `CLAUDE.md` before your task; both are binding, and the spec wins where CLAUDE.md describes the worktree box. Plan 2 (page URLs, `2026-12-26-page-urls-design.md`) follows after this lands: change no URL shape here beyond dropping `repo`.

## Global Constraints

- Three branch states everywhere: `all` = no `branch` key and no URL parameter; `(no branch)` = JSON `null`, URL `branch=`; a name = that string. Never conflate "absent" with "null".
- The page never chooses a branch itself, never remembers one in `localStorage`, and never saves one in a favorite.
- The page neither reads nor writes `repo`. The server's `repo` facet, `-focus repo=…`, `query`'s own focus in a checkout and `Store.Locate`'s focus stay as they are.
- No branch condition applies to the view on show without the row showing it.
- A pick waits for Apply: until a run applies it, requests, counts, the URL and the empty note use the applied branch.
- Lists rank by arrival (`seq`), never by a record's own time.
- Exact copy: `all`, `(no branch)`, `<branch> (nothing yet)`, `Nothing from <branch> in <env>`, `Nothing without a branch in <env>`, `Show all branches`, `since this branch began`.
- loghorn is public: no private app names in code, docs, tests or commit messages; use `shop`, `shop-api`, `feature-x`.
- Tests and demos never reach a real serve, data folder or `~/.config/loghorn`: `HOME` at a temp dir, `LOGHORN_SOCKET` and `LOGHORN_DATA_DIR` exported one by one (zsh does not split `$VARS`). Never pipe into `loghorn`.
- Browser checks: build the demo once (`go build -o <scratch>/lhdemo ./internal/web/demo`), run it with a temp `HOME` on port 8797 after checking `lsof -nP -iTCP:8797 -sTCP:LISTEN`, and stop only the demo you started. If the shared Playwright MCP browser is locked, run a standalone headless Playwright from the scratch folder (cached `chromium_headless_shell-1228`).
- macOS: no `sed -i`; use `perl -pi` or Edit. Commit explicit paths only, with the session's `Co-Authored-By` line.

## Review Focus

1. **NULL against absent:** picking `(no branch)` must select only records without a branch, survive a reload (`branch=`), and never read as `all`. Tests: Task 2 `branchFromParams`, Task 3 browser check.
2. **A waiting pick leaking:** a background list load, a favorite count or `saveURL` between the pick and Apply must still use the applied branch. Test: Task 3 browser check of the requests sent.
3. **A carried branch the new app, mode or environment lacks:** it is cleared before the query runs; no query runs with it, and none runs twice. A failed or superseded list load must not leave the page waiting forever. Test: Task 4 browser check, including a failed `/api/focus/facets`.
4. **A branch named in the URL but not listed** (an old link, a branch with nothing yet) is kept and shown as `<branch> (nothing yet)`, never silently dropped. Test: Task 2 `branchMenu`, Task 4 browser check.
5. **Awkward names:** a branch holding `<`, `&`, `"`, `=`, `/` or `#`, or one named `all`, is shown as text, survives the URL, and is distinct from the `all` choice. Tests: Task 2.

## File Structure

- `internal/web/static/branches.js` (new): pure logic of the row: list, menu, labels, URL parameter. No DOM.
- `internal/web/static/branchrow.js` (new): the row's DOM: text box and menu.
- `internal/web/static/focus.js`: the focus (mode, env, branch), the waiting pick, loading and carrying.
- `internal/web/static/envs.js`: loses the worktree logic.
- `internal/web/static/app.js`, `index.html`, `app.css`: wiring and markup.
- `internal/store/facets.go`, `internal/web/focus.go`, `cmd_ui.go`, `cmd_here.go`: default focus and checkout links.

---

### Task 1: Server default and checkout links

**Files:**
- Modify: `internal/store/facets.go` (`DefaultFocus`), `internal/web/focus.go` (`focusLocate`, `focusURL`, comments), `cmd_ui.go`, `cmd_here.go` (`hereText`'s default lines)
- Test: `internal/store/facets_test.go`, `internal/web/focus_test.go`, `internal/web/server_test.go`, `internal/web/favorites_test.go`, `cmd_ui_test.go`, `cmd_here_test.go`

**Interfaces:**
- Produces: `func (s *Store) DefaultFocus(ctx context.Context, app string, tests bool) (*query.Focus, error)`, same signature, now constraining `env` only. `func pageFocus(step string, f query.Focus) query.Focus` in `internal/web/focus.go`: `f` as the page's URL carries it. `focusURL(app, f)` keeps its signature. `/api/focus/locate`'s `focus` is unchanged; only its `url` changes.

- [ ] **Step 1: Update and add the failing tests**
  - `TestDefaultFocusStore`, `TestDefaultFocusPrefersLocalDev`, `TestDefaultFocusByMode`, `TestDefaultsRankByArrival`, `TestDefaultFocusFollowsArrival`: the default is the same environment as today and has exactly one constraint, `env`.
  - New `TestPageFocus` in `internal/web/focus_test.go`, for `f` = env `local/dev`, repo `r`, and the branch shown:

    | step | branch in `f` | constraints of the result |
    |---|---|---|
    | `repo+branch` | `main` | env, branch `main` |
    | `branch` | `main` | env, branch `main` |
    | `repo+commit` | `main` | env, branch `main` |
    | `repo+commit` | NULL | env |
    | `no-branch` | absent | env |
    | `none` | `new` | env |

    and `Tests` is kept in each.
  - `TestLocateNothing`: the `none` answer keeps its `focus` (env, repo, branch) and its `url` is `/?app=shop-api&env=local%2Fdev`; the `branch` answer's `url` is `/?app=shop-api&env=local%2Fdev&branch=fix-bids`.
  - `TestUIPrintInRepo`: with step `none`, stderr contains `nothing from this checkout yet; opening shop on all branches`.
  - `TestHereOutsideRepo`: the focus line reads `default: most recently active environment, all branches` (test mode: `default: most recently active test environment, all branches (tests)`).
  - Tests in `server_test.go` and `favorites_test.go` that rely on "no focus = main's worktree" now expect every branch of the default environment; change the expected counts, not the fixtures, and keep a case with an explicit `{"branch":"main"}`.
- [ ] **Step 2: Run them and see them fail**

  Run: `go test ./internal/store/ ./internal/web/ . -run 'DefaultFocus|DefaultsRank|PageFocus|Locate|FocusURL|UIPrint|HereOutside|Focus|Favorites' -count=1`
- [ ] **Step 3: Implement**
  - `DefaultFocus` drops its second statement (the worktree) and returns `env` alone.
  - `pageFocus` drops `repo` always, and `branch` when it is NULL or the step is `StepNone` or `StepNoBranch`. `focusLocate` builds `URL` with it. `focusURL` itself still writes whatever facets it is given.
  - `ui`'s note for `StepNone` (not the import one): `loghorn: nothing from this checkout yet; opening <app> on all branches (run ui again if its records arrive under another app)`.
  - Correct the comments of `focusFor`, `modeFocus` and `DefaultFocus` that promise a worktree.
- [ ] **Step 4: Run the same command; it passes.** Then `go build ./... && go vet ./...`, clean. `TestQuery*` in `cmd_query_test.go` must pass unchanged: `go test . -run TestQuery -count=1`.
- [ ] **Step 5: Commit** `focus: the default is an environment, not a worktree`

### Task 2: The row's pure logic

**Files:**
- Create: `internal/web/static/branches.js`, `internal/web/jstest/branches.test.mjs`

**Interfaces:**
- Consumes: `arrival(v)` from `./envs.js`; facet values of `/api/focus/facets?facets=branch`, `{value: string|null, first, last, seq}`.
- Produces (a branch choice is `undefined` = all, `null` = no branch, or a string):

  ```js
  export const NO_BRANCH = "(no branch)";
  export const MENU_MAX = 8;
  export function branchList(values);          // facet values → [{value, first, last, seq}], named ones by arrival then text, a null one kept, junk dropped
  export function branchFromParams(p);         // URLSearchParams → undefined | null | string
  export function branchParam(choice);         // "" | "&branch=" | "&branch=<encoded>"
  export function branchText(choice);          // "all" | "(no branch)" | the name
  export function listed(list, choice);        // whether list holds choice; true for undefined
  export function rowText(list, choice);       // the closed box's text; unlisted → "<text> (nothing yet)"
  export function branchMenu(list, text);      // {items: [{choice, label, last}], more: number}
  export function rowShown({ list, choice, app, view }); // whether the row shows
  export function isBranchPath(path);          // the two field paths below
  ```

- [ ] **Step 1: Write the failing tests**

  ```js
  const L = branchList([
    { value: "main", seq: 5 }, { value: null, seq: 9 }, { value: "feature-x", seq: 7 }, { value: 3, seq: 1 }, null,
  ]);
  assert.deepEqual(L.filter((b) => b.value !== null).map((b) => b.value), ["feature-x", "main"]);

  const P = (s) => branchFromParams(new URLSearchParams(s));
  assert.equal(P(""), undefined);
  assert.equal(P("branch="), null);
  assert.equal(P("branch=a%2Fb%23c"), "a/b#c");
  for (const c of [undefined, null, "all", "a/b#c&d=e", '<b>"x"</b>']) {
    assert.equal(P(branchParam(c).slice(1)), c);
  }

  assert.deepEqual(branchMenu(L, "").items.map((i) => i.label), ["all", "(no branch)", "feature-x", "main"]);
  assert.deepEqual(branchMenu(L, "MAI").items.map((i) => i.choice), ["main"]);
  assert.deepEqual(branchMenu(branchList([{ value: "main", seq: 1 }]), "").items.map((i) => i.label), ["all", "main"]);

  const many = branchList(Array.from({ length: 300 }, (_, i) => ({ value: "b" + i, seq: i })));
  assert.equal(branchMenu(many, "").items.length, 1 + MENU_MAX);
  assert.equal(branchMenu(many, "").more, 292);
  assert.deepEqual(branchMenu(many, "b17").items.map((i) => i.label).includes("b17"), true);
  assert.equal(branchMenu(many, "b17").more, 0); // a search lists every match

  assert.equal(rowText(L, "gone"), "gone (nothing yet)");
  assert.equal(rowText(L, undefined), "all");

  const show = (o) => rowShown({ list: L, choice: undefined, app: "shop", view: "samples", ...o });
  assert.equal(show({}), true);
  assert.equal(show({ list: branchList([{ value: null, seq: 1 }]) }), false);
  assert.equal(show({ list: [], choice: "gone" }), true);
  assert.equal(show({ app: "*" }), false);
  assert.equal(show({ view: "trace" }), false);
  assert.equal(isBranchPath("vcs.ref.head.name") && isBranchPath("otel.resource.vcs.ref.head.name"), true);
  assert.equal(isBranchPath("branch"), false);
  ```

  A search also matches `all` and `(no branch)` by their labels; a branch really named `all` is an item whose `choice` is `"all"`, beside the first item whose `choice` is `undefined`. Add an assertion for that pair.
- [ ] **Step 2: Run** `go test ./internal/web/ -run TestColumnsJS -count=1`. Expected: FAIL, no `branches.js`.
- [ ] **Step 3: Implement** the module. Substring match, case ignored.
- [ ] **Step 4: Run it again**, and on CI's Node: `PATH="/opt/homebrew/opt/node@24/bin:$PATH" go test ./internal/web/ -run TestColumnsJS -count=1`. Both pass.
- [ ] **Step 5: Commit** `web: the Branch row's logic`

### Task 3: The row replaces the header box

Model: opus

**Files:**
- Create: `internal/web/static/branchrow.js`
- Modify: `internal/web/static/focus.js`, `envs.js`, `app.js`, `index.html`, `app.css`
- Test: `internal/web/jstest/envs.test.mjs`

**Interfaces:**
- Consumes: Task 2's exports; Task 1's default (env only).
- Produces, in `focus.js`:

  ```js
  export function appliedBranch();             // the focus's choice: undefined | null | string
  export function shownBranch();               // the waiting pick if any, else appliedBranch()
  export function pickBranch(choice);          // sets the waiting pick, redraws the row, calls deps.onPick()
  export function applyBranchPick();           // makes the pick the focus's branch; true when the focus changed
  export function clearBranch();               // branch and pick to all, for Reset and "Show all branches"
  export async function loadBranches(app, mine); // branchList of the app, mode and env; null when superseded; [] on failure
  export function adoptDefault(app);           // the env adoptEnv chose becomes the focus; true when it made one
  export function currentBranch();             // the applied branch's list entry, or null (all, no branch, unlisted)
  ```

  In `branchrow.js`: `initBranchRow({ onPick })` and `drawBranchRow({ list, choice, app, view })`.
  In `envs.js`: `FOCUS_FACETS = ["env", "branch"]`; `nextFocus(focus, part, value)` for parts `"tests"` and `"env"`, each clearing the branch (Task 4 carries it); `isWorktree`, `worktreeLabels`, `repoName` and the `"worktree"` part are deleted with their tests.

- [ ] **Step 1: Change the node tests** in `envs.test.mjs` to the new `FOCUS_FACETS` and `nextFocus`, deleting the worktree ones. Run `go test ./internal/web/ -run TestColumnsJS -count=1`; it fails.
- [ ] **Step 2: Focus state.** Remove from `focus.js` everything about worktrees, the `#focus-banner` note and `loghorn.norepo.*`. `focusFromParams` takes the branch from `branchFromParams` and ignores `repo`; `rememberFocus` stores the env and mode only and `recalledFocus` drops a stored `repo` or `branch`. `loadLists` adopts the env (`adoptEnv`, `adoptDefault`) without waiting for branches, then loads `loadBranches` beside the apps and favorites. `/api/focus/facets` is asked with `facets=branch` and the focus's mode and env, never its branch; under All environments, with the mode alone; under All apps, not at all.
- [ ] **Step 3: Markup.** Delete `#ctx-worktree`, `#focus-banner` and their CSS. In `#sb-filters`, directly under its `<h2>`, add the row in the `.sb-field` shape: `id="sb-branch"`, label `Branch`, a text input `#branch` with `role="combobox"`. The menu copies the field picker's behaviour and classes (`.field-menu`, `.field-opt`: `mousedown` prevented, arrows, Enter, Escape, closes on scroll), with a separator after the fixed items, each branch's age at the right (none for a time in the future) and a last line `… <n> more: type to search`. Text reaches the DOM through `textContent`.
- [ ] **Step 4: Picking.** Opening the box selects its text so typing searches. Choosing an item calls `pickBranch`; leaving without choosing restores the text. Enter in this box picks the highlighted item and must not reach `wireSubmit`. `pickBranch` calls `markPending()`. `runQuery` calls `applyBranchPick()` first; when it changed the focus, the lists reload as for a new range. `syncView` redraws the row. Both Resets (`resetQuery` and `#fav-reset`) call `clearBranch()`; opening any other favorite keeps the branch.
- [ ] **Step 5: From's option** `value="checkout"` becomes `value="branch"`, text `since this branch began`, enabled only when `currentBranch()` has a `first` time; its title when disabled is `choose a branch first`.
- [ ] **Step 6: Run** `go test ./internal/web/ -count=1`; it passes. `grep -rnE 'worktree|norepo|focus-banner' internal/web/static` finds nothing.
- [ ] **Step 7: Browser check** with a span file made for it: app `shop` with branches `main` and `feature-x` and records with none; app `billing` with none at all. Record each result in the report:
  1. First visit to `shop`: all records, no `branch` in the URL, the header is mode › app › environment.
  2. Pick `feature-x`: Apply turns green, no `/api/query` is sent, the URL is unchanged; trigger `Refresh`'s list load separately (`loadLists` from the console) and see its requests still carry no branch. Add a filter, press Apply: one `/api/query`, holding both.
  3. `(no branch)`: only records without one; reload keeps it.
  4. Open a favorite: the branch stays. Both Resets clear it.
  5. `billing`: no row, no banner. All apps: no row. Trace view: no row, and the branch returns with Samples.
  6. A second tab opened at `/?app=shop` shows all branches.
- [ ] **Step 8: Commit** `web: a Branch row replaces the header's worktree box`

### Task 4: Carrying the branch, and the ways in and out

Model: opus

**Files:**
- Modify: `internal/web/static/focus.js`, `envs.js`, `app.js`, `app.css`
- Test: `internal/web/jstest/envs.test.mjs`

**Interfaces:**
- Consumes: Task 3's exports; `isBranchPath`, `listed` from Task 2.
- Produces: `nextFocus(focus, part, value)` keeps `branch` for `"tests"` and `"env"`; in `focus.js`, `export function branchSettled(): Promise<void>`, resolved at once unless a carried branch still waits for its list.

- [ ] **Step 1: Failing node tests:** `nextFocus` keeps a string and a `null` branch through both parts, and adds no `branch` key when there was none.
- [ ] **Step 2: Carry.** On a change of environment, mode or app, the branch (a waiting pick is applied first, since the change runs the query) goes along, marked as carried. `runResultsIn` awaits `branchSettled()` before it writes the URL or sends anything, then checks it is still the newest run. The first `loadBranches` answer for the new place settles it: `listed` keeps it, else it becomes `all`. All environments always keeps it. A failed load settles it as `all`; a superseded one leaves settling to its successor. Only a carried branch is ever dropped: one from the URL, from Back or Forward, or picked in the row stays even if unlisted. All apps drops it.
- [ ] **Step 3: Results links.** In Samples and Table, a cell of an `isBranchPath` column holding a non-empty string is a link (as `traceLinked` makes, title `show only this branch`) that calls `pickBranch(value)`, opens the sidebar's Query pane so the row is seen, and doesn't toggle the row's detail. In a Table grouped by such a field, the `(empty)` cell is a link calling `pickBranch(null)`.
- [ ] **Step 4: Empty note.** `emptyText()` gives `Nothing from <branch> in <env>` or `Nothing without a branch in <env>` when a branch is applied, without ` in <env>` under All environments; the wording with no branch stays. `syncNoRecords` shows it whenever a branch is applied and the result is empty, followed by a `Show all branches` link that calls `clearBranch()` and runs the query. A set search still offers `Clear the search` as well.
- [ ] **Step 5: Run** `go test ./internal/web/ -count=1`; it passes.
- [ ] **Step 6: Browser check**, counting `/api/query` requests, with a fixture where `feature-x` exists in `shop` (App and Tests, two environments) and in `billing`, and `main` only in `shop` App in one environment:
  1. On `feature-x`: change environment, mode and app: kept each time, one query each.
  2. On `main`: the same three changes clear it, one query each, none of them carrying `main`.
  3. With `/api/focus/facets` made to fail: the change still ends in one query, on all branches.
  4. `/?app=shop&branch=gone` shows `gone (nothing yet)`, the empty note, and `Show all branches` recovers.
  5. Clicking a branch cell and an `(empty)` group sets the row and waits for Apply. Back and Forward restore each entry's branch.
- [ ] **Step 7: Commit** `web: the branch follows app, mode and environment where it exists`

### Task 5: Help, guide and records of the decision

**Files:**
- Modify: `help_topics.go` (`focusHelp`), `cmd_ui.go` and `cmd_here.go` usage if they promise a worktree by default, `docs/guide/focus.md`, `docs/guide/web-view.md`, `docs/guide/commands.md`, `README.md`, `docs/DECISIONS.md`, `CLAUDE.md`
- Test: the existing help tests

- [ ] **Step 1: Help and guide.** `focusHelp` says that a URL with no `branch` reads every branch, that `query` in a checkout still reads that checkout's worktree, and that `ui` opens on the checkout's branch or, with nothing from it yet, on all. The guide describes the header as `<app> › <environment>`, the Branch row with its three states and Apply, and `since this branch began`; it keeps the `OTEL_RESOURCE_ATTRIBUTES` instructions and loses `Not tied to a repo`.
- [ ] **Step 2: Decision.** Append `D-061` (or the next free number) to `docs/DECISIONS.md` in the file's format: decided by the user; why (a mode chosen by the page hid other branches and every record without one; hundreds of worktrees); the alternatives from the spec's Approaches; what would reopen it.
- [ ] **Step 3: CLAUDE.md.** Correct the lines on the header group (`mode › app › environment › worktree`, `nextFocus`), the focus's URL parameters, and the default focus. Add one line: a branch pick waits in `focus.js` until `runQuery` applies it, so a new request reads `focusJSON()`, never the row.
- [ ] **Step 4: Run** `go test . -run 'Help|Readme|Usage|Docs' -count=1 && go build ./... && go vet ./...`; it passes. `grep -rniE 'worktree box|Not tied to a repo|All worktrees' README.md docs/guide *.go internal/web` finds nothing.
- [ ] **Step 5: Commit** `docs: the Branch row`
