# Configuration

[← README](../../README.md) · `config.toml`, where it is found, and the input formats it tunes.

Settings live in `.config/loghorn/config.toml`. Every key is optional, and every
default is the behaviour loghorn has without a file at all, which is why the file is
worth creating only when a producer needs something unusual.

```toml
[input]
format       = "auto"   # auto | json | yaml | text
field-naming = "auto"   # auto | camel | snake
severity     = "auto"   # auto | string | numeric

[serve]                 # read from the user-level file only
web-port       = 4380
otlp-http-port = 4318
otlp-grpc-port = 4317
keep-days      = 60        # days before today the archive keeps; 1–3650
archive-cap    = "10GiB"   # the archive's size limit; "0" = none

[run]                   # read from the user-level file only
spool = false           # true: with serve down, record to the data folder
```

- **`format`** — how the stream is split into records. `auto` decides from the first
  line. `json` forces JSON-array framing, which is what a tail attached *mid-stream*
  needs, having missed the opening `[`. `yaml` forces `---` documents. `text` turns
  off JSON and YAML grouping, one record per line, except that stack traces are
  still joined.
- **`field-naming`** — `auto` accepts either spelling of a `LogEntry` field name;
  `camel` and `snake` restrict it to one.
- **`severity`** — which values of a JSON or YAML entry's `severity` are read as its
  level: `auto` accepts a name or gcloud's numeric code; `string` and `numeric` restrict
  it to one. A value it refuses is still stored as `severity_text`, with no
  `severity_number`.
- **`[serve]`** — the ports `serve` binds; `serve -web-port`, `-otlp-http-port` and
  `-otlp-grpc-port` override them for one start. Clients ask `serve` which ports it bound, so they follow
  an override.
- **`keep-days`, `archive-cap`** — how much of the Parquet archive `serve` keeps (see
  [Where data lives](data.md)). The cap takes bytes with an optional `KiB`, `MiB`, `GiB` or
  `TiB` suffix.
- **`[run] spool`** — with `serve` not running, `run` records to the data folder
  for `serve` to adopt instead of failing (see [Running loghorn](running.md#when-serve-isnt-running)).

`[serve]` and `[run]` are read only the user-level file
(`~/.config/loghorn/config.toml`), never a repository's: `serve` has no project
directory, and whether a run spools when `serve` is down is your call. `[input]` is applied by
`run` and `import`, which read the file nearest the directory they start in.
A `display` section, which configured the terminal UI of older versions, is ignored with a warning.

## Where the file is found

loghorn walks up from the directory it starts in, and **the first
`.config/loghorn/config.toml` it finds wins outright** — nothing is merged across
levels, so one file explains all of loghorn's configured behaviour. If the walk
reaches the root without a match, it makes one final stop at
`$XDG_CONFIG_HOME/loghorn/config.toml`, or `~/.config/loghorn/config.toml` when
`XDG_CONFIG_HOME` is unset.

That final stop is what makes personal defaults apply when you run loghorn from
outside your home directory. Note the consequence of "nearest wins" for a working
directory *inside* your home tree: once `~/.config/loghorn/config.toml` exists, the
walk finds that literal path first, so `XDG_CONFIG_HOME` no longer redirects anything.

To see which file is in effect and what it resolves to:

```sh
loghorn config
```

`.config/loghorn/` is hand-written and belongs in version control.

## gcloud output

Both shapes gcloud emits are read as-is:

```sh
gcloud beta logging tail --json | loghorn run
gcloud logging read --format=yaml | loghorn import -
```

`--json` produces a JSON array whose first line is a bare `[`, with each entry
pretty-printed across many lines; `--format=yaml` produces `---`-separated documents.
loghorn detects either from the stream's first line and groups each entry into one
record. A line that isn't JSON — a gcloud warning on a merged stderr, say — stays a
plain-text line. A tail stopped with `Ctrl-C` leaves its last entry cut off mid-key;
that partial record is kept and flagged rather than dropped.

gcloud also names `LogEntry` fields in snake_case (`json_payload`, `http_request`)
and encodes severity numerically (`200` for `INFO`, `500` for `ERROR`; loghorn stores
the name). Both are accepted by default, alongside the canonical camelCase-and-string schema.
