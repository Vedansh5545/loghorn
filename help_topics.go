package main

import (
	"fmt"
	"io"
	"strings"
)

// helpTopic is a help page that is not one command's flags. A command's
// topic (cmd "query") is 'loghorn help query <topic>' and sits under that
// command in the help tree; a shared one (cmd "", a concept several
// commands use) is 'loghorn help <topic>'. topicList in queryUsage and
// topHelp name each one.
type helpTopic struct {
	cmd, name, summary, text string
}

// helpTopics are the topics in the order the help lists them.
var helpTopics = []helpTopic{
	{"query", "sql", "the tables and columns, quoting, wide columns and the output caps", sqlHelp},
	{"query", "views", "the Trace and Aggregate views of a set of traces: -view, -trace, -sql", viewsHelp},
	{"query", "favorites", "favorites and field statistics as SQL", favoritesHelp},
	{"query", "incident", "investigating an incident in SQL, step by step", incidentHelp},
	{"", "focus", "the focus: app, environment, branch; one process or one run as a filter", focusHelp},
	{"", "tests", "test data: a mode apart from app data, -tests on query, ui and here", testsHelp},
}

// path is the words after 'loghorn help' that show t: "query sql", "focus".
func (t helpTopic) path() string {
	if t.cmd == "" {
		return t.name
	}
	return t.cmd + " " + t.name
}

// topicsOf is cmd's topics ("": the shared ones).
func topicsOf(cmd string) []helpTopic {
	var ts []helpTopic
	for _, t := range helpTopics {
		if t.cmd == cmd {
			ts = append(ts, t)
		}
	}
	return ts
}

// topicList is the list of topics as queryUsage ends it.
func topicList() string {
	var b strings.Builder
	b.WriteString("More ('loghorn help query <topic>'):\n")
	for _, t := range topicsOf("query") {
		fmt.Fprintf(&b, "  %-10s %s\n", t.name, t.summary)
	}
	fmt.Fprintf(&b, "  %-10s %s\n", "all", "query's help and these topics, one after another")
	b.WriteString("Shared with ui and here: 'loghorn help focus', 'loghorn help tests'.\n")
	return b.String()
}

// helpNode is one page of the help tree that 'all' prints: loghorn's top
// help, each command's help (its -h) and, under query, every topic.
type helpNode struct {
	name     string // the word that leads to it from its parent: "query", "sql"
	title    string // the command line that shows the page, e.g. "loghorn help query sql"
	text     func() string
	children []helpNode
}

// helpOrder is the commands in topHelp's order.
var helpOrder = []string{"serve", "service", "run", "collect", "import", "ui", "mcp", "here", "query", "status", "config", "docs", "bug"}

// helpTree is the whole help: loghorn, then its commands, each with its own
// topics under it, then the shared topics.
func helpTree() helpNode {
	topic := func(t helpTopic) helpNode {
		return helpNode{name: t.name, title: "loghorn help " + t.path(), text: func() string { return t.text }}
	}
	root := helpNode{title: "loghorn", text: func() string { return topHelp }}
	for _, name := range helpOrder {
		n := helpNode{name: name, title: "loghorn " + name, text: commandHelp(name)}
		for _, t := range topicsOf(name) {
			n.children = append(n.children, topic(t))
		}
		root.children = append(root.children, n)
	}
	for _, t := range topicsOf("") {
		root.children = append(root.children, topic(t))
	}
	return root
}

// commandHelp is what 'loghorn help <name>' prints, captured. 'help all' and
// docs run every command's -h, so each command must parse its flags
// (parseCmd) before it touches the socket, the data folder, config or stdin.
func commandHelp(name string) func() string {
	return func() string {
		var b strings.Builder
		commands()[name]([]string{"-h"}, cliEnv{stdout: &b, stderr: io.Discard})
		return b.String()
	}
}

// findHelp is the node a path of names leads to from the root ("service",
// "query sql", "focus").
func findHelp(path []string) (helpNode, bool) {
	n := helpTree()
next:
	for _, name := range path {
		for _, c := range n.children {
			if c.name == name {
				n = c
				continue next
			}
		}
		return helpNode{}, false
	}
	return n, true
}

// writeHelp prints n and everything under it. As Markdown each page is a
// heading, # for n and one more # per level down, then its text
// (helpMarkdown); as text the pages follow one another, each after a rule.
func writeHelp(w io.Writer, n helpNode, markdown bool) {
	first := true
	var walk func(n helpNode, depth int)
	walk = func(n helpNode, depth int) {
		text := strings.TrimRight(n.text(), "\n")
		switch {
		case markdown:
			if !first {
				fmt.Fprintln(w)
			}
			// A topic's first line repeats its title, which the heading holds.
			text = strings.TrimPrefix(text, n.title+": ")
			fmt.Fprintf(w, "%s %s\n\n%s", strings.Repeat("#", depth), n.title, helpMarkdown(text))
		case first:
			fmt.Fprintf(w, "%s\n", text)
		default:
			fmt.Fprintf(w, "\n%s\n\n%s\n", strings.Repeat("─", 72), text)
		}
		first = false
		for _, c := range n.children {
			walk(c, depth+1)
		}
	}
	walk(n, 1)
}

// printHelp prints the help under path (nil: all of it), as text for 'all'
// in a command's place ('loghorn all', 'loghorn help [path...] all',
// 'loghorn service all') or as Markdown for 'loghorn docs [path...]'.
func printHelp(path []string, markdown bool, env cliEnv) int {
	n, ok := findHelp(path)
	if !ok {
		return noHelp(path, env)
	}
	writeHelp(env.stdout, n, markdown)
	return 0
}

// noHelp reports a help path that leads nowhere, naming a command topic's
// full path when the path is its bare name ('help sql').
func noHelp(path []string, env cliEnv) int {
	if len(path) == 1 {
		for _, t := range helpTopics {
			if t.cmd != "" && t.name == path[0] {
				fmt.Fprintf(env.stderr, "loghorn: %s is a topic of %s: run 'loghorn help %s'\n", t.name, t.cmd, t.path())
				return 2
			}
		}
	}
	fmt.Fprintf(env.stderr, "loghorn: no help for %q; the commands are %s, the topics %s\n", strings.Join(path, " "), commandNames(), topicNames())
	return 2
}

const docsUsage = `Usage: loghorn docs [command [topic] | topic]

Print loghorn's help as Markdown: the top help, every command's help and
every topic. Each page is a heading over its text, which keeps commands,
flags and SQL in code blocks: # for loghorn, ## for a command or a shared
topic, ### for a command's topic. A command or topic prints only its part,
from #: 'loghorn docs query', 'loghorn docs query sql', 'loghorn docs focus'.
'loghorn help all' prints the same pages as plain text.
`

func cmdDocs(args []string, env cliEnv) int {
	fs := newFlagSet("docs", docsUsage, env)
	pos, code, ok := parseCmd(fs, args, true)
	if !ok {
		return code
	}
	return printHelp(pos, true, env)
}

func topicNames() string {
	var names []string
	for _, t := range helpTopics {
		names = append(names, t.path())
	}
	return strings.Join(names, ", ")
}

const sqlHelp = `loghorn help query sql: query the store with 'loghorn query -sql'

One read-only DuckDB query over the running serve's records; its rows print
as TSV (-format csv, md, json or jsonl). SQL string literals take single
quotes, so pass such SQL on stdin:
  loghorn query -sql @- <<'SQL'
  SELECT time, message FROM logs WHERE severity_number >= 17 ORDER BY seq DESC LIMIT 20
  SQL

Tables: logs for log records and spans for spans. Each has seq (store
order), time (TIMESTAMPTZ, printed in UTC), app_key, raw (the original
line, which the page's search matches), env_key (the environment), test
(BOOLEAN, the mode), then the fixed columns "service.namespace", "otel.scope.name",
trace_id, span_id, parent_span_id, "span.kind", severity_text and
severity_number (a log's level as written, and OpenTelemetry's number for it:
17 or higher is an error; NULL on spans), message and
duration_ms, then one typed column per other field, named by its path, and
attributes (JSON, the stored object: attributes->>'a.b'). "span.kind" is client, server,
internal, producer or consumer (lower case) for spans. Both tables also have
identity columns, read from the resource first: "service.instance.id",
"process.pid", "service.name", "deployment.environment.name", "host.name",
"vcs.repository.url.full", "vcs.ref.head.name", "vcs.ref.head.revision" and
"loghorn.run.id" (all VARCHAR but "process.pid", a BIGINT).
List the tables (SHOW TABLES lists internal ones that -sql cannot read):
  loghorn query -sql 'SELECT name FROM loghorn.tables'
logs and spans can have hundreds of columns, most of them NULL in most rows.
loghorn.columns lists them, names quoted ready to paste: the fast ones first
('Fast columns' below), then the most used. n is how many records of both
modes hold it; NULL means it isn't counted, not that it is empty.
DESCRIBE lists the columns of a table or of any query's result, and does not
run the query:
  loghorn query -sql "SELECT * FROM loghorn.columns WHERE source = 'spans' LIMIT 60"
  loghorn query -sql 'DESCRIBE spans'
  loghorn query -sql 'DESCRIBE SELECT s.*, l.message FROM spans s JOIN logs l USING (trace_id)'
Count each app's log records:
  loghorn query -sql 'SELECT app_key, count(*) AS n FROM logs GROUP BY ALL'

Span columns: name (the span's name; message is NULL on spans), kind (as
"span.kind"), start and end (TIMESTAMPTZ; start equals the time column), duration_ms
(DOUBLE, milliseconds), status ('error', 'ok', or NULL when unset: use
status IS DISTINCT FROM 'error' for the rest), status_message, trace_id, span_id,
parent_span_id (NULL at the root), events (JSON array) and
"span.event_count". A failed span is status = 'error', as spans have no severity:
  loghorn query -sql "SELECT time, name, status_message FROM spans WHERE status = 'error' ORDER BY seq DESC LIMIT 20"
timestamp is a copy of start, as logs have their own timestamp;
use the time column to line up logs and spans and to bound a range: a range
on time skips archived records outside it unread, where start, end and timestamp
are read from every record. A log written inside a span carries
its trace_id and span_id. One trace, root first:
  loghorn query -sql @- <<'SQL'
  SELECT span_id, parent_span_id, name, duration_ms, status FROM spans
  WHERE trace_id = (SELECT trace_id FROM spans ORDER BY seq DESC LIMIT 1) ORDER BY start
  SQL
To read a trace as a tree, with self time, waits and serial runs, use
'loghorn query -view trace -trace <id>' instead ('loghorn help query views').
TSV prints NULL as NULL, so an empty cell is the empty string.

Quote dotted names and reserved words: "http.route", "end"; service.name unquoted
is table service. loghorn.attr(attributes, 'key') reads a flat dotted key of
attributes; attributes->>'$.a.b' reads the nested form, which is not stored.

Types and NULL: a string field is VARCHAR, int BIGINT, float DOUBLE, duration
DOUBLE (milliseconds), bool BOOLEAN, time TIMESTAMPTZ and json JSON. A missing
value, a null and an empty string are all NULL, and so is a bad value, one
that does not fit its field's type. time is the effective time, inherited
times included, and NULL when the record has none. A field named like one of
the tables' own columns (seq, time, app_key, env_key, test, raw or attributes,
in any case) has no column; read it with loghorn.attr.

SQL from a page URL ('loghorn query -to-sql <url>') selects the rows that the
page shows, with these notes:
- A bad value matches only not-empty on the page. In SQL it is NULL: it fails
  not-empty and matches empty, !=, not-contains and not-like.
- Durations are milliseconds rounded to 15 significant digits, and so is the
  value that a filter compares with, so one within rounding of a filter's
  edge can fall on the other side.
- On logs the trace_id and span_id columns are the log's IDs, bare and
  lower-case, whichever keys the line gives them with (such as trace and
  spanId). The page reads the log's own field of that name, so SQL made from
  a URL reads it from attributes: the column can select other rows.
- Every sort breaks ties on seq.
- With no LIMIT in the link, SQL of a link to log samples takes the page's
  2500 rows, where 'loghorn query <url>' prints 100.
- On logs with no sort chosen, the SQL is newest first where the page shows
  the rows oldest first.
- A query on a field named "host.name", "loghorn.run.id" or
  "vcs.ref.head.revision" (an identity column takes the name), or like one of
  the tables' own columns, is refused.

loghorn.instances has a row per instance, launch and group of records, by
identity. Its run_key is run:<value> for an app's run attribute, else
test:<test_run> for a test row with a test run (the first of
cicd.pipeline.run.id, test.run.id, test.run_id and loghorn.run.id), else the
row's key. For loghorn.favorites, the favorites' views and loghorn.fields see
'loghorn help query favorites'.

Fast columns: a few columns are stored on their own, and a query that filters,
sorts or groups on them alone reads millions of records in under a second:
time, seq, app_key, env_key, "service.name" and other well-known
OpenTelemetry attributes, trace_id, span_id, on logs severity_text and
severity_number, and on spans "span.kind", status and duration_ms.
List them all:
  loghorn query -sql 'SELECT source, sql_name, sql_type FROM loghorn.columns WHERE fast'
Every other column is parsed from each record's JSON, 5 to 40 times slower:
the app's own attributes, but also name, start, "host.name" and
"http.route". So filter on fast columns first: the rest are then parsed only
for the rows that match. Use time for start.

When picking the rows takes a sort, a window function or a join, pick their
seq in a subquery that names only fast columns, and read the other columns
in the outer SELECT. The five slowest client spans of each service:
  loghorn query -sql @- <<'SQL'
  SELECT "service.name", time, name, duration_ms, attributes FROM spans
  WHERE seq IN (
    SELECT seq FROM spans WHERE "span.kind" = 'client' AND time >= now() - INTERVAL 7 DAY
    QUALIFY row_number() OVER (PARTITION BY "service.name" ORDER BY duration_ms DESC) <= 5)
  ORDER BY "service.name", duration_ms DESC
  SQL
A filter on another column goes in the subquery too when it decides which
rows are picked; keep a fast filter beside it.

Wide columns: raw and attributes each hold a whole record, often over a
kilobyte, as can events, exception.stacktrace and db.query.text: name the
columns that you need instead of SELECT *. A sort holds every column it
carries, so a wide one over many rows can run out of memory; the subquery
above avoids that. A plain SELECT … FROM spans or logs WHERE … ORDER BY …
LIMIT n needs no subquery: only the rows shown are read whole.
To see which attribute paths a query's
rows carry, in what share of rows, and how long their values run (biggest
first):
  loghorn query -sql @- <<'SQL'
  WITH r AS (SELECT attributes FROM spans WHERE time >= now() - INTERVAL 1 HOUR)
  SELECT k AS path, count(*) AS n, round(100.0 * count(*) / (SELECT count(*) FROM r), 1) AS pct,
         round(avg(length(CAST(loghorn.attr(attributes, k) AS VARCHAR)))) AS avg_len
  FROM (SELECT attributes, unnest(json_keys(attributes)) AS k FROM r)
  GROUP BY k ORDER BY avg_len * n DESC LIMIT 20
  SQL

Output caps: at most 1000 rows are printed unless -limit says more (at most
100000). Each value is cut to 500 bytes (-max-cell; a cut value ends
"…[+N bytes]") and rows past about 64 KiB of output are left out
(-max-bytes), so a stray raw or attributes column can't flood the terminal.
0 turns a cap off, and with -o both are off unless given; a note on stderr
says when rows or values were cut.

A query is stopped after 10 s; -timeout allows up to 60 s. While it runs it
holds up the day's archiving, and the page and other queries wait behind
that, so narrow a slow query before lengthening it: name fewer columns, and
bound seq, which skips older records unread. seq >> 32 is the day a record
arrived (seq counts from 0 each day), so this reads today's spans only;
subtract from the day to reach back further:
  loghorn query -sql 'SELECT name, count(*) AS n FROM spans WHERE seq >= ((SELECT max(seq) FROM spans) >> 32) << 32 GROUP BY ALL ORDER BY n DESC LIMIT 10'
A range on the time column skips older records unread too.
`

const focusHelp = `loghorn help focus: the focus: app, environment, branch; one process or one run as a filter

A focus narrows a query to one app's records in one environment and,
optionally, one branch or one worktree (a repo and a branch). A page URL
names the mode and app in its path (/app/shop, /tests/shop), and the
environment and branch as parameters:
  loghorn query '/app/shop?env=local/dev&branch=main'
With env= and no branch= it reads every branch, and the records with none.
With branch= and no env= it reads that branch in every environment, and
query says so on stderr.

In a git checkout, query reads the checkout's worktree when the URL has no
env and no branch: the app whose records came from that checkout, its most
recently active environment, and the checkout's repo and branch; it notes that
on stderr. ui opens on the checkout's branch or, with nothing from it yet, on
all branches. 'loghorn here' shows the checkout's match and ui's URL. A
focus is always in one mode, app data or test data (-tests;
'loghorn help tests').

query's -focus sets the focus of a URL's query, winning over the URL's own:
  -focus env=local/dev,repo=https://github.com/acme/shop,branch=main
An empty value is NULL (branch= reads records with no branch), and env=* is
every environment. -focus no longer takes run=, at=, host=, service= or
commit=: filter on the columns below instead, or set the range.

Environments: a record's environment is <provider>/<name>, its
cloud.provider and its deployment.environment.name as sent (local and dev
when it sends none), such as local/dev or gcp/staging. logs and spans have
it as env_key, and loghorn.instances has one row per instance and
environment, so a process that wrote two has a row in each:
  loghorn query -sql 'SELECT app_key, env_key, count(*) AS n FROM spans GROUP BY ALL ORDER BY ALL'

A worktree's records in SQL (-to-sql prints this condition for a focus):
  loghorn query -sql @- <<'SQL'
  SELECT time, name, duration_ms FROM spans
  WHERE app_key = 'shop' AND env_key = 'local/dev' AND "vcs.ref.head.name" = 'main'
  ORDER BY time DESC LIMIT 20
  SQL

One process, or one 'loghorn run', is a filter rather than a focus: on
"service.instance.id" = '…', or on "loghorn.run.id" = '…'. A run's id starts
with its UTC start time, so this lists the latest runs first:
  loghorn query -sql 'SELECT DISTINCT "loghorn.run.id" FROM spans WHERE "loghorn.run.id" IS NOT NULL ORDER BY "loghorn.run.id" DESC LIMIT 10'
  loghorn query -sql @- <<'SQL'
  SELECT time, name, duration_ms FROM spans
  WHERE "loghorn.run.id" = '20261119T204012Z-3fa2' ORDER BY time
  SQL
`

const favoritesHelp = `loghorn help query favorites: favorites and field statistics in SQL

loghorn.favorites lists every favorite (id, name, description, scope, app_key,
source, where_sql, range_from, range_to, columns, url): source is the table to
query and where_sql the favorite's filter over it, ready to paste (NULL when
it cannot be written for every app).
  loghorn query -sql 'SELECT id, name, source, where_sql FROM loghorn.favorites'
favorites."<id>" is a view of each global favorite (built-ins included) with
pinned columns, its source filtered and cut to those columns; where OTel
renamed an attribute it holds both names, one of them empty. It has no range
and no focus, so add WHERE time ….

loghorn.fields counts each field path per arrival day, with its SQL name and
type. The most common span fields:
  loghorn query -sql @- <<'SQL'
  SELECT path, sum(n) AS n FROM loghorn.fields WHERE source = 'spans' GROUP BY ALL ORDER BY n DESC LIMIT 20
  SQL
`

const incidentHelp = `loghorn help query incident: investigate an incident in SQL

Find the favorite, count by minute, break down, compare with a baseline,
then read samples and see where their time went. ('loghorn help query sql'
explains the tables.)
1. Which favorites are there, and what do they select?
  loghorn query -sql 'SELECT id, name, source, where_sql FROM loghorn.favorites'
2. The rate of what kind_server selects (its where_sql, pasted), per minute:
  loghorn query -sql @- <<'SQL'
  SELECT time_bucket(INTERVAL 1 MINUTE, time) AS minute, count(*) AS n FROM spans
  WHERE time >= now() - INTERVAL 1 HOUR AND "span.kind" = 'server' GROUP BY ALL ORDER BY minute
  SQL
3. Which fields can break it down, then the breakdown:
  loghorn query -sql @- <<'SQL'
  SELECT path, sum(n) AS n FROM loghorn.fields WHERE source = 'spans' GROUP BY ALL ORDER BY n DESC LIMIT 20
  SQL
  loghorn query -sql @- <<'SQL'
  SELECT "http.route", count(*) AS n, avg(duration_ms) AS avg_ms FROM spans
  WHERE time >= now() - INTERVAL 1 HOUR AND "span.kind" = 'server' GROUP BY ALL ORDER BY n DESC
  SQL
4. The same breakdown for the hour a day earlier, as a baseline:
  loghorn query -sql @- <<'SQL'
  SELECT "http.route", count(*) AS n, avg(duration_ms) AS avg_ms FROM spans
  WHERE time >= now() - INTERVAL 25 HOUR AND time < now() - INTERVAL 24 HOUR AND "span.kind" = 'server' GROUP BY ALL ORDER BY n DESC
  SQL
5. The slowest samples of the hour:
  loghorn query -sql @- <<'SQL'
  SELECT time, trace_id, "http.route", duration_ms, message FROM spans
  WHERE time >= now() - INTERVAL 1 HOUR AND "span.kind" = 'server' ORDER BY duration_ms DESC LIMIT 20
  SQL
6. Where the slow requests spend their time: the aggregate of their traces,
then the slowest one as a tree ('loghorn help query views'):
  loghorn query -view aggregate -sql @- <<'SQL'
  SELECT trace_id FROM spans
  WHERE time >= now() - INTERVAL 1 HOUR AND "span.kind" = 'server' ORDER BY duration_ms DESC LIMIT 200
  SQL
  loghorn query -view trace -sql @- <<'SQL'
  SELECT trace_id FROM spans
  WHERE time >= now() - INTERVAL 1 HOUR AND "span.kind" = 'server' ORDER BY duration_ms DESC LIMIT 1
  SQL
7. A favorite view (here favorites.slow_cart), narrowed to one worktree's
app records by joining spans on seq ('loghorn help focus'):
  loghorn query -sql @- <<'SQL'
  SELECT f.time, f."http.route", f.duration_ms FROM favorites.slow_cart f
  JOIN spans s ON s.seq = f.seq
  WHERE f.time >= now() - INTERVAL 1 DAY AND s.time >= now() - INTERVAL 1 DAY
    AND s.env_key = 'local/dev' AND s."vcs.ref.head.name" = 'fix-bids'
  ORDER BY f.duration_ms DESC
  SQL
`

const testsHelp = `loghorn help tests: test data, a mode apart from app data

loghorn keeps two kinds of records apart: app records, sent while an app
ran, and test records, sent by test processes. Every page, query and table
reads one mode, never both. App data is the default; -tests switches
query, ui and here to test data:
  loghorn ui -tests
  loghorn here -tests
  loghorn query -tests -sql 'SELECT count(*) FROM spans'
A page link names its mode in the path (/app/… or /tests/…), so query needs no
-tests with one, and refuses -tests with an /app/ link. A query that finds
nothing says on stderr when the other mode has records.
  loghorn query '/tests/shop?from=1h'

What makes a test: a record marks one when it has a key starting test.
(test.case.name, test.suite.name, or the resource's otel.resource.test.*),
or one of gh.job_id, gh.run_attempt, gh.artifact_id or loghorn.test
(whatever its value; a GitHub import's records carry the first two, or for
a run's artifacts gh.artifact_id, and 'loghorn import -tests' adds the
last), or its deployment.environment.name is test. The process is
the unit: once one record of a process (its service.instance.id, else its pid,
else its loghorn run) marks a test, all of that process's records are test
records, those that it sent before the mark included.

The environment stays a facet in either mode ('loghorn help focus'):
  loghorn query -focus env=gcp/staging '/tests/shop'

With -sql, logs, spans and loghorn.instances hold the mode's records and
processes only, and the favorites' views follow them; loghorn.fields counts
the fields of both modes. Traces opened by id show both. The SQL that
query -to-sql prints for a /tests/ link runs under -tests -sql.
  loghorn query -tests -sql 'SELECT app_key, env_key, count(*) AS n FROM spans GROUP BY ALL ORDER BY ALL'
  loghorn query -tests -sql 'SELECT app_key, kind, key, last_time FROM loghorn.instances ORDER BY last_time DESC LIMIT 10'

The built-ins Test failures and Slowest tests are listed in test mode only.
Three views answer questions across runs. loghorn.test_cases has a row per
test result: a span with test.case.result.status, a log with it and
test.case.name, or a span named after its own test.case.name (a span that
only carries the name is not one). Report each result once, on the span
or as a log. Its test is test.case.name, else the span's name; its status
is test.case.result.status lowercased (pass, fail, skip…), else fail for a
span with status error or a log with severity_number 17 or higher, else
pass; its error is status_message, else
exception.message, else exception.type.
  loghorn query -tests -sql 'SELECT test, status, error, branch FROM loghorn.test_cases WHERE status = '\''fail'\'' ORDER BY time DESC LIMIT 20'
loghorn.flaky_tests lists the tests that both passed and failed on one
commit; loghorn.test_regressions the tests whose latest result on a branch
failed while their latest on the base branch (origin's HEAD of the checkout
that query runs in, else main) passed.
  loghorn query -tests -sql 'SELECT test, "commit", passed, failed FROM loghorn.flaky_tests ORDER BY failed DESC'
  loghorn query -tests -sql 'SELECT test, branch, failed_at, error, base_passed_at FROM loghorn.test_regressions ORDER BY failed_at DESC'
`

const viewsHelp = `loghorn help query views: the Trace and Aggregate views of a set of traces

'loghorn query -view trace' prints the page's Trace view and '-view aggregate'
its Aggregate view, for a set of traces that you name or pick:
  loghorn query -view trace -trace 4bf92f,0af765
  loghorn query -view aggregate -trace @ids.txt
  loghorn query -view aggregate -sql 'SELECT trace_id FROM spans WHERE duration_ms > 500'
-trace without -view means -view trace.

Use these views rather than rebuilding a trace in SQL: self time needs the
union of overlapping child spans, the merge needs the path of span names, and
a filter or LIMIT that drops spans leaves a tree that looks complete.

A page URL of either view (copied from the address bar) works as is, with no
-view or -trace: 'loghorn query <url>'. A Trace URL (view=trace) names its
traces by the IDs in its trace_id row; they are read whole, in both modes and
every app. An Aggregate URL is its query: the range, search, filters, app and
focus select spans, and the traces holding one are merged, as on the page, in the focus's
mode. -focus narrows it as it does the other views (and a URL with no env or
branch reads this checkout's worktree). At most 1000 traces are merged, the
newest; stderr says when more matched.

The set. -trace takes trace IDs separated by commas, spaces or newlines, or
@file or @- to read them (a list pasted from a log or a ticket works, and so
does Cloud Trace's projects/x/traces/<id> form). The order and duplicates
don't change the output. A set holds at most 1000 traces: a bigger one is
refused with its count, never cut. -sql gives the same set as a query: its
rows pick the traces and only its trace_id column is read (the name is
case-blind; NULLs and repeats are dropped), so other columns and a LIMIT on
spans inside the query do not cut a trace. A -sql with no trace_id column is
refused. Give -trace or -sql, not both.

Traces named by -trace or picked by -sql are read whole, in both modes and
every app, with no range: the set is chosen by ID. So -focus is refused, and
-tests picks only the tables -sql reads (it is refused with -trace).

An ID is a prefix. Each entry matches the trace IDs that start with it, as
git matches short hashes: give at least 6 hex digits, a prefix must match
exactly one trace (the error lists the first few matches and asks for more
digits), and a prefix that matches nothing is an error, not a smaller set.
A full ID goes through the same rule. When an entry was shorter than its
ID, stderr says what was resolved, as '3 prefixes → 3 traces'. Only trace
IDs match, never span IDs.

-view trace prints one row per node of each trace, in tree order, traces by
start. Columns: depth, name, kind (span, log, event or missing), app,
offset_ms (from the trace's start), start, end, duration_ms, self_ms,
wait_ms, critical (on the path that set the trace's length), serial (the
number of its run of queries one after another, as in the serial runs of
json and md; empty outside one), error, severity_text and
severity_number (a log's level), message, skew_ms (a clock
correction moved the span), span_id, parent_id and trace_id. wait_ms is the
time a span waited in its parent: its start minus the latest of its parent's
start and the end of every earlier sibling, never below 0; it is 0 while a
sibling still ran (parallel work is not waiting) and empty for logs, events
and missing nodes. Summed under one parent it is the parent's self time up to
its last child's start; self_ms says how much, wait_ms where. json has one
object per trace, with its serial runs and its self time by name.

-view aggregate merges the traces by name path, one row per merged node:
depth, name, type, apps, traces, calls, calls_per_trace, p50_ms, p95_ms,
total_ms, total_pct, self_ms, self_pct, errors, serial_calls, serial_pct and
the slowest call's slowest_trace_id, slowest_span_id and slowest_ms. Over one
trace duration_ms, the mean per call, replaces p50_ms and p95_ms. What was cut
or partial (traces missing from the store, truncated traces, nodes) is told on
stderr.

Which traces a slow operation has, then the aggregate of them:
  loghorn query -view aggregate -sql 'SELECT trace_id FROM spans WHERE "span.kind" = '\''server'\'' AND duration_ms > 500 ORDER BY time DESC LIMIT 200'
  loghorn query -view trace -sql 'SELECT trace_id FROM spans ORDER BY duration_ms DESC LIMIT 3'
Quote SQL that holds single quotes on stdin, as 'loghorn help query sql' does:
  loghorn query -view trace -sql @- <<'SQL'
  SELECT DISTINCT trace_id FROM spans WHERE "http.route" = '/cart' LIMIT 5
  SQL

Flags:
  -view       trace or aggregate
  -trace      the set: IDs or prefixes, @file, @-
  -sql        a query whose trace_id column picks the set
  -tests      with -sql: its tables hold test data
  -focus      an Aggregate URL's query only
  -format     tsv (default), csv, md, json or jsonl; -o picks it by extension
  -o          write the output to this file
  -timeout    stop after this long (default 10 s, at most 60 s); a stopped
              export prints nothing and leaves an -o file as it was

-limit, -to-sql, -max-cell and -max-bytes do not apply to these views. stdout
holds only the view's data.
`
