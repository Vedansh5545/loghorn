# Query from the command line

[← README](../../README.md) · `loghorn query`: a page URL's data, its SQL, or your own read-only SQL.

The web view can be queried without a browser. Copy the page URL from the address bar
and give it to `loghorn query`; it prints the same view's data, TSV by default:

```
loghorn query 'http://127.0.0.1:4380/app/shop?from=1h'
loghorn 'http://127.0.0.1:4380/app/shop/checkout.submit'   # the same: a URL alone is a query
loghorn query @query-url.txt -format csv
loghorn query 'http://127.0.0.1:4380/app/shop/logs' -o errors.yaml
loghorn query -to-sql 'http://127.0.0.1:4380/app/*?from=24h&view=table'
loghorn query '/app/shop?from=1h'                          # no host: the running serve, via its socket
```

- Quote the URL: `?`, `&` and `*` mean something to the shell.
- The URL (`http://127.0.0.1` or `http://localhost` only) names the [view](web-view.md#page-urls):
  mode, app, span name, range, filters and the rest. A trace or aggregate URL prints that
  view (`loghorn help query views`). `@file` and `@-` read a long URL from a file or stdin.
  A URL from an `import -temp` view works while that view is up.
- A [Live](web-view.md#live-view) URL isn't followed: it prints what Samples would for
  the same filters and columns, the newest records up to the limit, and says so on
  stderr. Its search text is matched against the whole record, not the columns on show.
- `/`, `/app` and `/tests` alone name no query (only the page knows its last one). An old
  `/?q=…` URL is refused, with the new form.
- The URL names the mode: `/tests/…` reads test data with no `-tests`, and `-tests` with an
  `/app/…` URL is refused.
- `-format` is one of `tsv` (default), `csv`, `md`, `json`, `jsonl`, `yaml`, `toon` or
  `sql`. `-o FILE` writes a file instead of stdout and picks the format from the
  extension (`.csv`, `.md`, `.json`, `.jsonl`, `.yaml`, `.toon`, `.sql`).
- `-to-sql` prints DuckDB SQL that reproduces the view instead of its data. The SQL of a
  `/tests/…` URL runs under `loghorn query -tests -sql`, as its comment says.
  `loghorn help query sql` explains the tables and columns, and where the SQL and the page differ.
- `-limit N` overrides the URL's row limit (samples) or top (table, graph).
- `-sql <text | @file | @->` runs one read-only DuckDB query against the running
  serve instead of a URL: `loghorn query -sql 'SELECT count(*) FROM loghorn.tables'`.
  `loghorn.tables` lists the tables and views to query (`SHOW TABLES` is not the
  way). `loghorn.favorites` lists every favorite (built-ins, global and each app's) with its
  filter as `where_sql` and its page link; a global favorite with pinned columns
  (built-ins included) is also a view, `favorites."<id>"`, holding those columns, with
  both names where OTel renamed an attribute. `loghorn.fields` lists field paths with their SQL names
  and counts per day, and `loghorn.attr(attributes, 'key')` reads a flat dotted key.
  `loghorn.columns` lists the columns of `logs` and `spans`, marking the fast ones: those stored on
  their own rather than parsed from each record's JSON. `DESCRIBE` before any query lists its
  result's columns without running it.
  `logs`, `spans` and `loghorn.instances` hold app data only, or test data only with
  `-tests`. Under `-tests`, `loghorn.test_cases` has a row per test case, and
  `loghorn.flaky_tests` and `loghorn.test_regressions` are built over it (`loghorn help tests`).
  `logs` and `spans` carry each record's environment as `env_key`
  (`local/dev`); one worktree's records are
  `WHERE app_key = 'shop' AND env_key = 'local/dev' AND "vcs.ref.head.name" = 'main'`,
  and one process or one `loghorn run` is a filter on `"service.instance.id"` or
  `"loghorn.run.id"`.
  `loghorn help query sql` describes the tables, `loghorn help focus` the focus, and
  `loghorn help query incident` finds why something broke with them, step by step. The answer is at most 1,000 rows unless `-limit` says more, never more than
  100,000, and a query that runs longer than 10 s (`-timeout`, at most 60 s) is stopped. Each value is cut to
  500 bytes (`-max-cell`) and rows past about 64 KiB are left out (`-max-bytes`); 0
  turns a cap off, and with `-o` both are off unless given. DESCRIBE, SHOW and
  SUMMARIZE are accepted. Text after a trailing `;` is refused.
- Flags may come before or after the URL.
- The page's Copy button copies the same export for Samples, Table and Graph. In the
  Heatmap view it copies the span list under the heatmap; the heatmap itself is
  exported only from the command line.
- `query` never launches a command, never records anything and ignores stdin (except
  for `@-`), so it is safe to run from a script or an agent shell.
