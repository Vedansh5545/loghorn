# Environments and branches

[← README](../../README.md) · the focus (app, environment, branch) and app data versus test data.

The page, `ui` and `query` show one focus at a time: an **app** and an **environment**,
optionally narrowed to a **branch**. The page's header shows the app and environment
as a path after the title, `<app> › <environment>`, and each box picks its part. A
record's environment is `<provider>/<name>`: its `cloud.provider` and
`deployment.environment.name` as sent, `local` and `dev` when it sends none
(`local/dev`, `gcp/staging`). The environment box picks one, or All environments; the
default is the app's most recently active one, preferring a `local/` one.

App data and test data are two **modes**, never mixed: a test process (one whose
records carry a `test.*` key such as `test.case.name` or `otel.resource.test.*`, or
`deployment.environment.name` `test`) has all its records in test data, everything else
is app data. App data is the default; `-tests` on `query`, `ui` and `here` reads test
data, and a page link in test mode starts `/tests/` (app data: `/app/`). A query that finds nothing
says on stderr when the other mode has records. `loghorn help tests` has the details.

## The Branch row

The page shows every branch, and the records without one, until you choose. The
**Branch** row, first under *Filters*, has three states: `all` (the default),
`(no branch)` (only the records that carry none) and a branch's name (only its
records). The menu lists `all`, `(no branch)` when such records exist, then the 8
branches whose records arrived most recently; typing searches all of them. A branch
that has sent nothing here shows as `<branch> (nothing yet)`. In Samples and Table a
`vcs.ref.head.name` value is a link that sets the row.

A pick waits for **Apply**, as the other query controls do; until then the results,
the URL and the favorites' counts keep the earlier branch. **Reset** goes back to
`all`. Changing app, mode or environment keeps a branch that the new place has, else
shows all. The branch is not remembered between visits or saved in a favorite. The
row is hidden under All apps, in the Trace view, and when no record has a branch and
none is chosen. The From box's "since this branch began" reads from the chosen
branch's first record in the environment.

## The URL and the commands

Narrow to one process or one `loghorn run` with a filter on `"service.instance.id"`
or `"loghorn.run.id"`. The [page URL](web-view.md#page-urls) names the mode and app in its
path and the rest of the focus as parameters (`/app/shop?env=local/dev&branch=main`;
`branch=` alone is the records without a branch, and no `branch` is all of them). `query`
also takes `-focus` (`-focus env=local/dev,branch=main`; `env=*` for every environment).
The page remembers the last app and mode, and each app's environment in each mode.

`loghorn run` stamps the command's records with the checkout's repo URL, branch and
commit. An app that exports OpenTelemetry on its own, without `run`, can send the same
identity:

```
OTEL_RESOURCE_ATTRIBUTES=vcs.repository.url.full=$(git remote get-url origin),vcs.ref.head.name=$(git branch --show-current)
```

Records that carry no branch are ordinary: they show under `all` and `(no branch)`.

`loghorn ui`, run inside a git checkout, opens the page on the checkout's app,
environment and branch, or on all branches when nothing has arrived from the checkout
yet or the app sends no branch. `loghorn query`, given a URL with no `env` or `branch`, reads the
checkout's worktree (repo and branch) in its environment and names it on stderr;
`-focus env=*` reads every environment and branch of the URL's app instead. A URL
copied from the page carries its environment, so `query` reads what the page showed.
Before the checkout has sent anything, `ui` opens the app that its records will most
likely reach; an app that sends under a new name (a new worktree's first
`loghorn run`) needs `loghorn ui` again once its records arrive. `loghorn here` shows
the git checkout, its app, environment and worktree, how it matched, the app's other
worktrees in that environment and the page's URL. `loghorn here -json` prints the same
as JSON.

An app that names its own runs (a deploy id, a test run id) can say which attribute does, in
`~/.config/loghorn/services/<app>/runs.toml` (under `$XDG_CONFIG_HOME` when that
is set), read when `serve` starts:

```toml
run_attribute = "acme.run.id"
```
