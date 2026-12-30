# Branch row: the worktree leaves the header — design

Date: 2026-12-26. Status: approved by the user 2026-12-26.

Amends `2026-12-08-focus-env-design.md`: the page's focus becomes mode,
app and environment. The worktree is no longer a level of it.

## Intent

The header's worktree box is a major mode. The page picks the most recently
active worktree by itself, so it hides every other branch, and every record
that carries no branch, without the user having asked. With hundreds of
worktrees, of which a handful are in use, the box is also hard to pick
from. Narrowing to a branch should be a quick, visible choice in the query,
and off until chosen.

## Goals

- The header is `mode › app › environment`.
- A `Branch` row in the sidebar's Query pane narrows to one branch, or to
  the records without one. The default is `all`.
- The page never picks a branch itself. With no `branch` in the URL, it
  shows all branches.
- Records without a branch are common: they show by default, can be
  picked, and an app that has only those sees no Branch row.
- Picking an active branch takes two clicks, then Apply, with hundreds of
  others present.

## Non-goals

- The new page URLs: `2026-12-26-page-urls-design.md`, built after this.
- Choosing several branches at once: that is an ordinary filter on
  `vcs.ref.head.name`, or a GROUP BY on it.
- Any change to stored data or to the index.

## Anti-goals

- A branch condition that isn't visible. Whenever one applies to the view
  on show, the row shows it.

## Approaches

1. **A row of its own, sent as the focus's `branch`** (chosen). `branch` is
   already a focus facet, with NULL support, applied to every record
   request and favorite count, and separate from `q`. Opening a favorite
   replaces `q`, so the branch stays with no extra code.
2. **An ordinary filter on `vcs.ref.head.name`, with a shortcut to add it.**
   No special case, but opening a favorite drops it, and its value box
   doesn't know which branches are recent.
3. **Keep the header box, defaulting to All worktrees.** Smallest change,
   but it still looks like a mode, and still can't be searched.

## Design

### The row

It is the first row under the `Filters` heading, above the filter rows, in
the `.sb-field` shape:

    Filters
    Branch   [ all                 ▾ ]
               all
               (no branch)     5 min ago
               ─────────────
               feature-x       2 min ago
               main            1 h ago
               fix-login       3 h ago
               … 212 more: type to search

- The control is a text box with a menu, like the field picker, since a
  native select can't be searched. Arrow keys, Enter and Escape work as
  they do there.
- `all` is first. `(no branch)` is second, and is listed only when such
  records exist. Then the 8 most recent branches, then the count of the
  rest. Typing searches every branch by substring.
- Branches rank by arrival (`seq`), as the lists do today, since a record's
  own time can lie. The age shown is the last record's time; one in the
  future shows no age.
- The list covers the app, mode and environment on show, whatever the
  time range.
- A branch named in the URL but not in the list shows as
  `feature-x (nothing yet)`.
- **A pick waits for Apply** (decided by the user): it turns Apply green, as
  the other Query controls do, so a complex query can be built up without
  running at each step. Enter in the row's box picks the highlighted
  branch; it does not also run the query.
- **Until it is applied, a pick changes nothing else.** The page holds the
  picked branch apart from the applied one. Requests, the favorites'
  counts, the URL and the empty note use the applied branch. The next run,
  whatever starts it, applies the pick, as it does every pending change.
- **Reset** (both of them) sets the row to `all` and runs, as it does today.

The row is hidden when:

- no record in the list's scope has a branch, and none is set;
- the app is All apps (no focus facet applies there);
- the view is Trace, which reads whole traces by ID. The chosen branch is
  kept and applies again in the other views.

### Setting it from the results

In Samples and Table, a `vcs.ref.head.name` value is a link, as a trace ID
is: clicking it sets the row, and waits for Apply like a pick in the row. An
`(empty)` group in a Table grouped by that field sets `(no branch)`.

### The three states

| Row | Records | Focus JSON | URL |
|---|---|---|---|
| `all` | every one, with or without a branch | no `branch` | no `branch` |
| `(no branch)` | those without one | `"branch": null` | `branch=` |
| `feature-x` | that branch's | `"branch": "feature-x"` | `branch=feature-x` |

The URL and JSON forms are today's; only the meaning of a missing `branch`
in the page's URL changes, from "pick one" to "all".

### What keeps the branch, and what clears it

These hold for the applied branch and for a pick still waiting:

- **Keeps it:** opening a favorite, changing the view, Spans/Logs, a
  reload, Back and Forward (each history entry has its own).
- **Keeps it if the new place has it, else `all`:** changing environment,
  mode (App/Tests) or app. All environments keeps it. The new list must be
  known before the query runs, so that the change runs one query, not two.
- **Never remembered.** `loghorn.focus.<app>` stores the mode and
  environment only. A `repo` or `branch` stored there earlier is ignored.
- **Not saved in a favorite.**

### Repo

The page stops reading and writing `repo`. An app normally lives in one
repository; for one that doesn't, `vcs.repository.url.full` is an ordinary
filter. The list groups by branch alone, so one name used in two
repositories is one entry.

The server's `repo` facet stays: `-focus repo=…`, `query`'s own focus and
the matching of a checkout (`Store.Locate`) use it.

### Server default

`Store.DefaultFocus`, used when a request names no focus, returns the
default environment alone, in both modes. The page adopts that environment
as today and no worktree.

### Commands

- **`ui` and `here`** match the checkout as today. Their URL carries
  `branch` only when the index has records of the checkout's match and that
  match has a branch. Otherwise (nothing from this checkout yet, or an app
  that sends no branch) it carries the environment alone, so the page opens
  on all branches, not on an empty result.
- **`ui`** already says on stderr when nothing has arrived from the
  checkout; the line adds that it opens on all branches.
- **`here`** still prints the worktree and how it matched.
- **`query`** is unchanged. With no focus in the URL and none given, it
  reads the current checkout's worktree and says so on stderr: being in
  the checkout is the choice. A URL copied from the page carries its
  environment, so it reads what the page showed.
- Help text and `docs/guide/focus.md`, `docs/guide/web-view.md` and
  README follow.

### Smaller consequences

- From's "since this checkout began" becomes "since this branch began": the
  first record of the chosen branch in the environment. It is disabled for
  `all` and `(no branch)`.
- With a branch set and nothing found, the empty note reads
  `Nothing from feature-x in local/dev`, and `Show all branches` sets the
  row to `all` and runs, as `Clear the search` does. For `(no branch)` it reads
  `Nothing without a branch in local/dev`.
- The banner saying that an app's records carry no repo or branch goes,
  with its `Not tied to a repo` button and `loghorn.norepo.*` keys. Having
  no branch is now an ordinary state. The guide keeps the instructions for
  sending one.

## Acceptance

1. With records on two branches and some with none, a first visit shows all
   of them and the URL has no `branch`.
2. Each of the three states selects exactly its records in Samples, Table,
   Graph, Heatmap and Aggregate, and in the favorites' counts.
3. An app whose records all lack a branch shows no row and no banner.
4. With 300 branches, the menu lists 8 and the count of the rest, and
   typing part of an old one's name finds it.
5. Opening a favorite with a branch set keeps it. Reset clears it.
6. Changing environment, mode or app keeps a branch that exists there and
   clears one that doesn't, with one query each time.
7. A new tab opened without `branch`, after another tab chose one, shows
   all.
8. `loghorn here` in a checkout with records gives a URL with its branch;
   in one with none, a URL without.
9. `loghorn query` in a checkout reads the same records as before.
10. Picking a branch, then adding a filter, runs nothing until Apply; Apply
    runs one query with both. Before it, the results, the URL and the
    favorites' counts still show the earlier branch.

## My calls, to check

These weren't discussed; each is a proposal.

- Reset clears the branch.
- The branch follows a change of app or mode when it exists there.
- `query` keeps narrowing to the current checkout.
- The no-branch banner is removed.
- 8 recent branches in the menu.

## Left to the builder

- Whether the menu shares code with the field picker.
- How the lists and the query are ordered to run one query.
- `docs/DECISIONS.md` gets an entry (the next free number), and CLAUDE.md's
  lines on the header's group and the default focus are updated.
