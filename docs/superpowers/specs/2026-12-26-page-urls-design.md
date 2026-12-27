# Page URLs: app and dataset in the path — design

Date: 2026-12-26. Status: approved by the user 2026-12-26.

Built after `2026-12-26-branch-row-design.md`, which takes the worktree out
of the page's focus. This spec assumes it.

## Intent

A page URL today is one JSON blob in `q`: it can't be read, typed or
edited, and doesn't show which app it is about. The user works with one tab
per service and wants the mode and app visible in the URL. The span name
belongs there too: a span created on purpose, with its own attributes, is
loghorn's equivalent of a Scuba dataset, so `name = X` is the filter that
says what is being looked at.

## Goals

- The path says what is looked at: mode, app, and spans, logs or one span
  name. The parameters say how.
- Everyday URLs are short enough to read and type.
- A tab stays on its service: a bookmark that doesn't name an app doesn't
  move it to the one another tab used last.
- The page and the CLI read and write the same URLs.

## Non-goals

- Old URLs. `/?q=…`, `/?app=…` and `mode=tests` stop working, and the code
  that reads them, and older pages' keys, is deleted.
- `/api/*`: no change to paths or bodies.
- A span-name picker, and field settings per span name. The picker is the
  natural next step and needs its own design.
- Datasets for logs (`/app/<app>/logs/<event>`): the path is left free.
- A syntax for filters, columns or metrics outside `q`.

## Anti-goals

- A separate "current dataset" state. The path is a way of writing one
  filter row, nothing more.

## Approaches

- **A. Mode and app in the path, `q` unchanged.** Smallest, but `q` stays a
  long blob.
- **B. Mode, app and span name in the path; view and range as parameters;
  the rest in a `q` that holds only what differs from the defaults**
  (chosen).
- **C. No `q`.** Every setting gets a parameter. Filters would need a syntax
  for operators, OR and quoting: much work for the part least often edited
  by hand.

## Design

### Shape

    /<app|tests>/<app name>[/logs | /<span name>][?parameters]

    /app/shop-api                              all spans
    /app/shop-api/checkout.submit              one dataset
    /app/shop-api/logs                         logs
    /tests/shop-api/checkout.submit            the same dataset, test data
    /app/*                                     All apps
    /app/shop-api/checkout.submit?env=local/dev&branch=feature-x&from=1h&view=graph

Each segment is percent-encoded, so `GET /users/{id}` is
`GET%20%2Fusers%2F%7Bid%7D`.

Three short forms name no app:

| URL | Opens |
|---|---|
| `/` | the last app, mode and query (see "What fills the gaps") |
| `/app`, `/tests` | that mode; the app is chosen as for `/` |

`/app` and `/tests` accept parameters. They replace `/?mode=tests`, and are
the links of global favorites, which belong to no app.

### Parameters

| Parameter | Meaning | Left out |
|---|---|---|
| `env` | environment; `*` is all | the page picks one, and writes it |
| `branch` | branch; empty is `(no branch)` | all branches |
| `from`, `to` | the range, as in `q` today (`1h`, `all`, a time) | `all`, `now` |
| `view` | `table`, `graph`, `heatmap`, `trace`, `aggregate` | `samples` |
| `fav` | the open favorite; empty is none | the default favorite (All spans, All logs) |
| `span`, `focus` | the Trace view's, as today | none |
| `q` | JSON of every other setting that isn't at its default | all defaults |

`q` no longer holds the source, app, range or view. A key in `q` that the
path or a parameter owns is ignored.

### The span name

The segment and the filter row are the same thing:

- **Writing:** on Spans, when the filters hold exactly one `name = X` row
  with one value and no OR, it is written as the segment and left out of
  `q`. Any other condition on `name` (several values, `contains`, two rows)
  stays in `q`.
- **Reading:** the segment becomes a `name = X` row, placed first.
- **Reserved:** `logs` in that position means Logs. A span named `logs`, `.`
  or `..` (browsers collapse the last two in a path) stays in `q`. A word
  reserved later takes the same fallback.

So a name typed in the sidebar and applied moves into the path, and removing
the row removes the segment.

### A URL without parameters

`/app/shop-api/checkout.submit` opens that dataset with default settings,
not the query remembered for the app. The environment is the one part the
page fills in, and it then writes it into the address bar, so a link copied
from the page is exact.

The remembered query still returns for `/`, `/app` and `/tests` without
parameters, and when the app, mode or Spans/Logs is switched in the page.

`loghorn ui` and `here` name an app, so they open the default query, where
today they return to the app's remembered one.

### What fills the gaps

For what the URL leaves out, in order:

1. what this tab last used (`sessionStorage`);
2. what this browser last used (`localStorage`);
3. the defaults, as today: the only app in the range, else the one with
   most records; the newest `local/` environment, else the newest.

Every write goes to both stores. This covers the last app and mode, each
app's environment (one per mode, so Tests' doesn't replace App's), and the
remembered queries. The branch is never filled in, for `/` too.

For a tab on `shop-api` in `local/dev`, whatever other tabs did:

| Bookmark | Opens |
|---|---|
| `/` | `shop-api`, `local/dev`, its last query, all branches |
| `/app/shop-api/checkout.submit` | that dataset in `local/dev` |
| `/app/billing` | `billing`: the URL names it, so the tab switches |

### History

As today: a run replaces the entry, and opening a favorite or a view from a
link pushes one. Back and Forward restore the path and the parameters.

### Server

`index.html` is served at `/`, `/app`, `/tests`, `/<mode>/{app}` and
`/<mode>/{app}/{name}`; anything else stays a 404. Assets are already
linked from the root (`/static/…`).

### One definition, two languages

The page (JS) and the commands (Go) each need to build and read these URLs.
Each gets one module for it, and nothing else assembles a page URL. Both
run the same file of cases: a URL, the state it means, and whether it is
the form that gets written. The defaults are listed once in that file too,
so the two can't drift.

Go code that builds page URLs today and moves to it: the favorites' links
(`favoriteURL`), the checkout's (`focusURL`), and the `?mode=tests` that
`ui`, `here` and `import` append.

### `loghorn query <url>`

- Reads the new URLs, with or without a host. A URL with no `q` is now
  complete, so this works:
  `loghorn query '/app/shop-api/checkout.submit?from=1h'`
- The path carries the mode, so a `/tests/` URL needs no `-tests`; `-tests` with an
  `/app/` URL is refused (changed 2026-12-26: `-tests` first had to agree).
- With no `env` or `branch`, a URL for the checkout's app still reads the
  checkout's worktree, and says so on stderr.
- An old `/?q=…` URL is refused with a message showing the new form.
- Help topics, the guide and README follow.

## Acceptance

1. Each example under "Shape" opens what its line says, and is what the page
   then writes, plus `env`.
2. For every case in the shared file, Go and JS read the same state and
   write the same URL.
3. `GET /users/{id}`, `a//b`, `50%`, `logs`, `.`, `..` and a name with a `?`,
   `#` or non-ASCII letters each survive: filter, copy the link, open it.
4. An untouched default view has no `q`.
5. Adding and removing a `name =` row moves the segment in and out;
   `name contains x` stays in `q`.
6. Two tabs on two services: `/` in each stays on its own, and so does a
   reload.
7. Back and Forward cross a change of app, mode, dataset and view.
8. `loghorn query` on a URL copied from the page returns the page's records.
9. Copy link (exact times) writes `from` and `to` and changes nothing else.

## My calls, to check

These weren't discussed; each is a proposal.

- `/app` and `/tests` without an app, for `/?mode=tests` and global
  favorites' links.
- `loghorn ui` opens the default query, not the remembered one.
- The remembered environment is kept per app and mode.
- `query` refuses old URLs with a message instead of a generic error.

## Left to the builder

- Which characters stay unescaped, for readable URLs (`/` in `env`, `:` in
  times).
- How an app named `.` or `..` is written, if one can exist.
- `docs/DECISIONS.md` gets an entry, and CLAUDE.md's lines on the page's URL,
  the focus parameters and hand-written `/?q=` links are updated.
