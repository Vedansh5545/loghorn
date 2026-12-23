# Competitors

Tools for ingesting, searching and analyzing logs and spans on a developer's own
machine without complex configuration or security management. Surveyed 2026-11-24.
Star counts and release dates are from the GitHub API on that date; items marked
(unverified) were inferred rather than read in the project's docs.

## Bottom line

No tool found matches loghorn's whole package:

- a single binary with no Docker and no login;
- a wrapper (`run --`) that passes the dev server's output through unchanged while
  recording it;
- plain, JSON and GCP logs plus OTLP traces in one store;
- group-by tables with p50/p95/p99, latency heatmaps, and a trace waterfall with log
  lines attached;
- views exportable from the CLI as CSV, JSON or the DuckDB SQL behind them.

Many tools match one or two of these. None captures a wrapped command's stdout and
also receives OTLP traces. A cluster of small, very new projects is aiming at the same
space: otel-desktop-viewer and otelop (Go or DuckDB, single binary), and Kopai (the
same "local-first OTel" pitch).

## Tier 1: direct rivals (local-first, laptop-sized, OTLP)

| Tool | Form | Signals | Storage | Analysis | Security default | Maturity | vs loghorn |
|---|---|---|---|---|---|---|---|
| [otel-desktop-viewer](https://github.com/CtrlSpice/otel-desktop-viewer) | Go binary (cgo), brew | OTLP traces, logs, metrics | in-memory; `--db` DuckDB file | traces, logs, metric heatmaps and percentile curves; `query` CLI | not stated | 1.3k★, v0.8.0 (2026-11-21) | The closest technical twin. Has metrics. No stdout capture, no group-by/percentile tables for logs or spans (unverified). |
| [Aspire Dashboard (standalone)](https://aspire.dev/dashboard/standalone/) | Docker image or `aspire` CLI | OTLP traces, logs, metrics | in-memory, optional persistence modes | polished log and trace views, CLI queries, MCP server | token login by default | Microsoft, v17 | The best-polished free option. Needs Docker or the .NET tooling. No aggregates or percentiles, no stdout capture. |
| [Kopai](https://kopai.app) | Node 22 (`npx`) or Docker | OTLP/HTTP traces, logs, metrics | SQLite | web UI, CLI, MCP endpoint | not stated | 10★, no releases, active | Same pitch, very early. Analysis depth unproven. No wrapper. |
| [otelop](https://github.com/mashiro/otelop) | single binary | OTLP traces, logs, metrics | embedded DuckDB, 7-day retention / 4 GB cap | waterfall, filters, GraphQL | — | 20★ | Storage model almost identical to loghorn's. No aggregates, heatmap or SQL export. |
| [otelite](https://github.com/planetf1/otelite) | Rust binary | OTLP traces, logs, metrics | SQLite + FTS5 | web UI, TUI, CLI, MCP, LLM cost/latency percentiles | — | 99★ | Aimed at LLM workloads. |
| [humanlog](https://humanlog.io) | CLI + localhost web UI | stdin logs, OTLP 4317/4318 | local DB | pipeline query language with histograms and charts | — | 971★, last release 2024-10, cloud service paused | The closest concept for logs + traces. Release cadence has stalled. Pipe-only, no wrapper. |
| [otel-tui](https://github.com/ymtdzzz/otel-tui) | TUI binary | OTLP, Zipkin, Prometheus | memory ring of ~1000 roots | browse only | binds 0.0.0.0, no auth | 1.1k★ | Quick and terminal-native. Little analysis, nothing persists. |
| [Jaeger v2 all-in-one](https://www.jaegertracing.io) | Docker, or binary (unverified) | traces only | in-memory | search + waterfall | OTLP on localhost | 23k★ | The default trace UI everyone knows. No logs, no aggregates. |

## Tier 2: full backends that fit on a laptop with effort

| Tool | Local footprint | License | First-run auth | Notes |
|---|---|---|---|---|
| [OpenObserve](https://github.com/openobserve/openobserve) | single Rust binary | AGPL-3.0 | must set root email/password | All three signals, SQL, waterfall, dashboards. The strongest single-binary rival, but a general-purpose server, not dev-loop tooling. |
| [ClickStack / HyperDX](https://github.com/hyperdxio/hyperdx) | one all-in-one container (ClickHouse + Mongo + collector + UI), ~2–4 GB (unverified) | MIT | register a user (unverified) | The best search UX among Docker options. |
| [grafana/otel-lgtm](https://github.com/grafana/docker-otel-lgtm) | one container (Collector, Prometheus, Tempo, Loki, Pyroscope, Grafana) | Apache-2.0 / AGPL | admin/admin (unverified) | The de facto "local OTel backend". Ad-hoc group-by means learning LogQL/TraceQL. |
| [VictoriaLogs](https://github.com/VictoriaMetrics/VictoriaLogs) + [VictoriaTraces](https://github.com/VictoriaMetrics/VictoriaTraces) | two static binaries, very light | Apache-2.0 | none | LogsQL stats include quantiles. Thin UI; the waterfall comes through Grafana/Jaeger. VictoriaTraces is young. |
| [Parseable](https://github.com/parseablehq/parseable) | single binary | AGPL-3.0 | default login (unverified) | SQL-first over Parquet. Weak traces. |
| [Quickwit](https://github.com/quickwit-oss/quickwit) | single binary | Apache-2.0 | none | A search engine, not a dev UI. Acquired by Datadog. |
| [Seq](https://datalust.co) | Docker or Windows server | proprietary, free for 1 user | API keys/admin | OTLP logs and traces, rich queries. A licensed server product. |
| SigNoz, Uptrace, Coroot, OpenSearch, Highlight, Tayga | Docker Compose with ClickHouse/Postgres/JVM, 4–8 GB | various | logins | The feature benchmarks (SigNoz especially), but not "simple on a dev machine". Highlight is being folded into LaunchDarkly. Tayga explains why a request failed but runs on ClickHouse + Redpanda. |

## Tier 3: log-only tools that overlap the plain-text rung

- **[lnav](https://lnav.org)**: the mature tool for SQL over logs (SQLite), as a TUI. No
  web UI, no traces, no wrapper.
- **[Logdy](https://logdy.dev)**: closest to `loghorn run` in workflow.
  `logdy stdin "npm run dev"` gives a web UI on 127.0.0.1. No OTLP, no aggregates,
  memory only, maintenance slowing.
- **[Dozzle](https://github.com/amir20/dozzle)**: Docker container logs only, nothing
  persists. Covers Docker, which loghorn doesn't.
- **hl, fblog, jlv, klp, Toolong, klogg**: CLI/TUI pretty-printers and filters. They
  compete only with `-filter`.
- **In-app dev dashboards** (Laravel Telescope, Django/Rails toolbars,
  [Sentry Spotlight](https://spotlightjs.com), [Encore](https://encore.dev)): no setup
  within their own framework or SDK, but locked to it. Spotlight needs the Sentry SDK;
  Encore needs Encore apps.

## Not competitors

Of the ~48 vendors listed in the
[OpenTelemetry demo README](https://github.com/open-telemetry/opentelemetry-demo#demos-featuring-the-astronomy-shop),
most are SaaS-only and need an account (Datadog, Dynatrace, New Relic, Honeycomb,
Splunk, Dash0, Axiom, Coralogix, the cloud providers, and others). The self-hostable
ones are covered in the tiers above; Elastic, Apache Doris, Tinybird and Kloudfuse are
heavy server stacks.

## The raw → structured → OTel ladder

One of loghorn's points is progressive conversion: start with raw logs (glog-style
text), move to structured logs, then to OpenTelemetry, getting value at each rung.
Several tools cover one or two rungs; none frames it as a ladder you climb in one tool
without changing setup.

| Tool | Raw text | Structured logs | OTel traces | How the rungs connect |
|---|---|---|---|---|
| Aspire Dashboard, under an AppHost | console output of each launched process | yes, over OTLP | yes | Closest in spirit: launches the processes and shows console output beside their OTel logs and traces. Only with a .NET AppHost running the services; the standalone dashboard drops console capture. |
| Grafana Loki + Tempo | yes: stored as text, parsed at query time (`pattern`, `regexp`, `logfmt`, `json`) | yes | yes, in Tempo | "Derived fields" pull a trace ID out of a raw line and link to the trace. Needs Alloy or promtail to ship logs, plus LogQL; the one-container `otel-lgtm` accepts only OTLP. |
| lnav | yes, the strongest: many built-in formats, glog likely among them (unverified) | yes, JSON with SQL over fields | no | Covers the first two rungs very well and stops there. |
| humanlog | lines it can't parse pass through | JSON and logfmt | yes, OTLP | Rungs two and three; raw text is only displayed. Releases have stalled. |
| Seq | through `seqcli ingest` with extraction patterns | yes, its home ground | yes, OTLP | All three, but a licensed server, and each rung is a separate way of getting data in. |
| OpenObserve, Parseable, VictoriaLogs | through syslog, collectors, or parsing functions (VRL) | yes | yes (Parseable's is weak) | Each rung is separate pipeline configuration. Servers, not dev-loop tools. |
| OTel Collector `filelog` receiver | regex operators turn raw lines into OTel logs | — | — | The conversion machinery itself, configured in YAML, with no viewer. |
| Logdy | yes, with custom TypeScript parsers | yes | no | First two rungs. |

What nobody else does:

- The same `run -- cmd` gives value at every rung; nothing in the setup changes as the
  app moves from glog-style lines to JSON to OTLP.
- The rungs coexist within one service: once OTLP logs arrive, loghorn stops storing
  the stdout JSON lines that duplicate them.
- Every rung lands in one store with one query model. The pitch that each rung pays
  off on its own is uncommon; the closest are Grafana's derived fields and Aspire
  under an AppHost.

Gap: glog lines aren't parsed into time, severity and file:line fields yet (see the
README's TODO). Plain-text lines are recorded and searchable, but lnav is ahead on the
raw-text rung until that lands.

## Where loghorn is ahead

1. **Command wrapping with a pty passthrough.** Only Logdy does anything similar, and
   it has no OTLP. Every OTel tool here requires instrumentation before it shows
   anything.
2. **Analysis depth with no login.** Group-by with p50/p95/p99, heatmaps and the
   aggregate per-operation tree. Elsewhere these sit behind SigNoz/Grafana-class setup,
   if they exist at all.
3. **Log formats beyond OTel**: GCP LogEntry, gcloud's JSON/YAML, GitHub Actions job
   logs.
4. **Security posture.** Loopback only with a Host guard, an owner-only data folder, no
   default credentials. Contrast otel-tui on 0.0.0.0, and the admin/admin defaults in
   Grafana and Parseable (unverified).

## Where loghorn is behind or exposed

1. **MCP / agent access.** Aspire, Kopai, otelite and Spotlight expose MCP so a coding
   agent can query telemetry. loghorn's MCP server only shows views and SQL results in its web page; its
   `query` CLI is agent-safe, but agents don't discover it the way they discover an MCP
   server.
2. **Metrics.** Every Tier 1 OTel rival accepts them; `serve` discards them.
3. **Distribution.** Rivals ship brew casks, deb/rpm and Docker images; loghorn needs
   `go install`.
4. **Recognition.** Jaeger, Aspire and otel-lgtm are what tutorials tell people to use.

## Worth a hands-on trial

- otel-desktop-viewer, Kopai and Aspire standalone, against the same instrumented app.
- Watch otelop, otelite and loggi: tiny now, but close to loghorn in form factor.

The ranked feature gaps that follow from this survey are in
[docs/ROADMAP.md](docs/ROADMAP.md), under "Competitive gaps". OTLP/gRPC on 4317, a gap
when this survey was written, has since shipped.

Open questions: whether Sentry Spotlight accepts OTLP, and whether Jaeger ships a
supported standalone binary.
