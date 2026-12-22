# Environments and worktrees

[← README](../../README.md) · the focus (app, environment, worktree) and app data versus test data.

The page, `ui` and `query` show one focus at a time: an **app**, an **environment**
and, within it, a **worktree** (one checkout's repo and branch). The page's header
shows the focus as a path after the title, `<app> › <environment> › <worktree>`, and
each box picks its part. A record's environment is `<provider>/<name>`: its
`cloud.provider` and `deployment.environment.name` as sent, `local` and `dev` when it
sends none (`local/dev`, `gcp/staging`). The environment box picks one, or All
environments; the default is the app's most recently active one, preferring a `local/`
one.

App data and test data are two **modes**, never mixed: a test process (one whose
records carry a `test.*` key such as `test.case.name` or `otel.resource.test.*`, or
`deployment.environment.name` `test`) has all its records in test data, everything else
is app data. App data is the default; `-tests` on `query`, `ui` and `here` reads test
data, and a page link in test mode carries `mode=tests`. A query that finds nothing
says on stderr when the other mode has records. `loghorn help tests` has the details.

The worktree box lists the worktrees that sent records in the
environment (empty under All environments); the From box's "since this checkout
began" reads the chosen worktree's records from its first one. Narrow to one process
or one `loghorn run` with a filter on `"service.instance.id"` or `"loghorn.run.id"`.
The focus is in the URL (`env=local/dev&repo=…&branch=main`) and in `-focus` for
`query` (`-focus env=local/dev,branch=main`; `env=*` for every environment). The first
time the page opens it picks the most recently active worktree; after that it
remembers each app's focus. Old links with `run`, `at`, `host`, `service` or `commit`
open without those keys.

`loghorn run` stamps the command's records with the checkout's repo URL, branch and
commit. An app that exports OpenTelemetry on its own, without `run`, can send the same
identity:

```
OTEL_RESOURCE_ATTRIBUTES=vcs.repository.url.full=$(git remote get-url origin),vcs.ref.head.name=$(git branch --show-current)
```

The page notes when an app's records in a local environment carry neither. For a
tool that isn't tied to a repo, **Not tied to a repo** hides that note for the app in
this browser.

`loghorn ui` and `loghorn query`, run inside a git checkout, open on that checkout's
worktree in its environment; `query` names it on stderr, and `-focus env=*` reads every
environment and worktree of the URL's app instead. Before the checkout has sent
anything, `ui` opens the app that its records will most likely reach; an app that sends under a new name (a new worktree's
first `loghorn run`) needs `loghorn ui` again once its records arrive. `loghorn here`
shows what they will use: the git checkout, its app, environment and worktree, how it
matched, the app's other worktrees in that environment and the page's URL. `loghorn
here -json` prints the same as JSON.

An app that names its own runs (a deploy id, a test run id) can say which attribute does, in
`~/.config/loghorn/services/<app>/runs.toml` (under `$XDG_CONFIG_HOME` when that
is set), read when `serve` starts:

```toml
run_attribute = "acme.run.id"
```
