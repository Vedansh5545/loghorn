package main

import (
	"fmt"
	"io"
	"strings"
)

// helpTopic is a 'loghorn help <topic>' page: guidance that is not one
// command's flags. topicList in queryUsage and topHelp names each one.
type helpTopic struct {
	name, summary, text string
}

// helpTopics are the topics in the order topicList lists them.
var helpTopics = []helpTopic{
	{"sql", "the tables and columns, quoting, wide columns and the output caps", sqlHelp},
	{"focus", "the focus: app, environment, worktree; one process or one run as a filter", focusHelp},
	{"tests", "test data: a mode apart from app data, -tests on query, ui and here", testsHelp},
	{"favorites", "favorites and field statistics as SQL", favoritesHelp},
	{"incident", "investigating an incident in SQL, step by step", incidentHelp},
}

func findTopic(name string) (helpTopic, bool) {
	for _, t := range helpTopics {
		if t.name == name {
			return t, true
		}
	}
	return helpTopic{}, false
}

// topicList is the list of topics as queryUsage ends it.
func topicList() string {
	var b strings.Builder
	b.WriteString("More (loghorn help <topic>):\n")
	for _, t := range helpTopics {
		fmt.Fprintf(&b, "  %-10s %s\n", t.name, t.summary)
	}
	fmt.Fprintf(&b, "  %-10s %s\n", "all", "every command's help and every topic ('loghorn docs': as Markdown)")
	return b.String()
}

// helpNode is one page of the help tree that 'all' prints: loghorn's top
// help, each command's help (its -h) and, under query, every topic.
type helpNode struct {
	name     string // the word that leads to it from its parent: "query", "sql"
	title    string // the command line that shows the page, e.g. "loghorn help sql"
	text     func() string
	children []helpNode
}

// helpOrder is the commands in topHelp's order.
var helpOrder = []string{"serve", "service", "run", "open", "ui", "here", "query", "status", "config", "docs"}

// helpTree is the whole help: loghorn, then its commands, with the topics
// under query, whose help lists them (topicList).
func helpTree() helpNode {
	root := helpNode{title: "loghorn", text: func() string { return topHelp }}
	for _, name := range helpOrder {
		n := helpNode{name: name, title: "loghorn " + name, text: commandHelp(name)}
		if name == "query" {
			for _, t := range helpTopics {
				n.children = append(n.children, helpNode{name: t.name, title: "loghorn help " + t.name, text: func() string { return t.text }})
			}
		}
		root.children = append(root.children, n)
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
// "query sql"); a topic is also found by its name alone ("sql").
func findHelp(path []string) (helpNode, bool) {
	n := helpTree()
	if len(path) == 1 {
		if _, ok := findTopic(path[0]); ok {
			path = []string{"query", path[0]}
		}
	}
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
// heading, # for n and one more # per level down, with its text in a fenced
// block; as text the pages follow one another, each after a rule.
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
			fmt.Fprintf(w, "%s %s\n\n```text\n%s\n```\n", strings.Repeat("#", depth), n.title, text)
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
		fmt.Fprintf(env.stderr, "loghorn: no help for %q; the commands are %s, the topics %s\n", strings.Join(path, " "), commandNames(), topicNames())
		return 2
	}
	writeHelp(env.stdout, n, markdown)
	return 0
}

const docsUsage = `Usage: loghorn docs [command | topic]

Print loghorn's help as Markdown: the top help, every command's help and
every topic. Each page is a heading with its text in a fenced block: # for
loghorn, ## for a command, ### for a topic (under ## loghorn query). A
command or topic prints only its part, from #: 'loghorn docs query',
'loghorn docs sql'. 'loghorn help all' prints the same pages as plain text.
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
		names = append(names, t.name)
	}
	return strings.Join(names, ", ")
}

const sqlHelp = `loghorn help sql: query the store with 'loghorn query -sql'

One read-only DuckDB query over the running serve's records; its rows print
as TSV (-format csv, md, json or jsonl). SQL string literals take single
quotes, so pass such SQL on stdin:
  loghorn query -sql @- <<'SQL'
  SELECT time, message FROM logs WHERE severity = 'ERROR' ORDER BY seq DESC LIMIT 20
  SQL

Tables: logs for log records and spans for spans. Each has seq (store
order), time (TIMESTAMPTZ, printed in UTC), app_key, raw (the original
line), then the fixed columns "service.namespace", "otel.scope.name",
trace_id, span_id, parent_span_id, "span.kind", severity, message and
duration_ms, then one typed column per other field, named by its path, and
attributes (JSON, the stored object: attributes->>'a.b'). "span.kind" is client, server,
internal, producer or consumer (lower case) for spans. Both tables also have
identity columns, read from the resource first: "service.instance.id",
"process.pid", "service.name", "deployment.environment.name", "host.name",
"vcs.repository.url.full", "vcs.ref.head.name" and "vcs.ref.head.revision".
List every table with its columns, ready to paste, or one table's columns
(SHOW TABLES lists internal tables that -sql cannot read):
  loghorn query -sql 'SELECT * FROM loghorn.tables'
  loghorn query -sql 'DESCRIBE spans'
Count each app's log records:
  loghorn query -sql 'SELECT app_key, count(*) AS n FROM logs GROUP BY ALL'

Span columns: name (the span's name; message is NULL on spans), kind (as
"span.kind"), start and end (TIMESTAMPTZ; start equals the time column), duration_ms
(DOUBLE, milliseconds), status ('error', 'ok', or NULL when unset: use
status IS DISTINCT FROM 'error' for the rest), status_message, trace_id, span_id,
parent_span_id (NULL at the root), events (JSON array) and
"span.event_count". severity on spans is made from status (ERROR or INFO),
not logged. timestamp is a copy of start, as logs have their own timestamp;
use the time column to line up logs and spans and to bound a range: a range
on time skips archived records outside it unread, where start, end and timestamp
are read from every record. A log written inside a span carries
its trace_id and span_id. One trace, root first:
  loghorn query -sql @- <<'SQL'
  SELECT span_id, parent_span_id, name, duration_ms, status FROM spans
  WHERE trace_id = (SELECT trace_id FROM spans ORDER BY seq DESC LIMIT 1) ORDER BY start
  SQL
TSV prints NULL as NULL, so an empty cell is the empty string.

Quote dotted names and reserved words: "http.route", "end"; service.name unquoted
is table service. loghorn.attr(attributes, 'key') reads a flat dotted key of
attributes; attributes->>'$.a.b' reads the nested form, which is not stored.

Wide columns: raw and attributes each hold a whole record, often over a
kilobyte, as can events, exception.stacktrace and db.query.text: name the
columns you need instead of SELECT *. To see which attribute paths a query's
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

const focusHelp = `loghorn help focus: the focus: app, environment, worktree; one process or one run as a filter

A focus narrows a query to one app's records in one environment and, within
it, one worktree (a repo and a branch). ui, query and here fill it from the
git checkout they run in: the app whose records came from that checkout,
its most recently active environment, and the checkout's repo and branch;
query notes it on stderr. 'loghorn here' shows the focus of the current
directory. A focus is always in one mode, app data or test data (-tests;
loghorn help tests).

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

const favoritesHelp = `loghorn help favorites: favorites and field statistics in SQL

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

const incidentHelp = `loghorn help incident: investigate an incident in SQL

Find the favorite, count by minute, break down, compare with a baseline,
then read samples. (loghorn help sql explains the tables.)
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
6. A favorite view (here favorites.slow_cart), narrowed to one worktree's
app records by joining spans on seq (loghorn help focus):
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
  loghorn query -tests '/?app=shop&mode=tests&q=…'
A page link carries its mode (mode=tests), and query refuses a link whose
mode -tests contradicts, naming the fix. A query that finds nothing says
on stderr when the other mode has records.

What makes a test: a record marks one when it has a key starting test.
(test.case.name, test.suite.name, or the resource's otel.resource.test.*),
or its deployment.environment.name is test. The process is the unit: once
one record of a process (its service.instance.id, else its pid, else its
loghorn run) marks a test, all of that process's records are test
records, those it sent before the mark included.

The environment stays a facet in either mode (loghorn help focus):
  loghorn query -tests -focus env=gcp/staging '…'

With -sql, logs, spans and loghorn.instances hold the mode's records and
processes only, and the favorites' views follow them; loghorn.fields counts
the fields of both modes. Traces opened by id show both. The SQL that
query -tests -to-sql prints runs under -tests -sql.
  loghorn query -tests -sql 'SELECT app_key, env_key, count(*) AS n FROM spans GROUP BY ALL ORDER BY ALL'
  loghorn query -tests -sql 'SELECT app_key, kind, key, last_time FROM loghorn.instances ORDER BY last_time DESC LIMIT 10'

The built-ins Test failures and Slowest tests are listed in test mode only.
Three views answer questions across runs. loghorn.test_cases has a row per
test result: a span with test.case.result.status, a log with it and
test.case.name, or a span named after its own test.case.name (a span that
only carries the name is not one). Report each result once, on the span
or as a log. Its test is test.case.name, else the span's name; its status
is test.case.result.status lowercased (pass, fail, skip…), else fail at
ERROR severity or worse; its error is status_message, else
exception.message, else exception.type.
  loghorn query -tests -sql 'SELECT test, status, error, branch FROM loghorn.test_cases WHERE status = '\''fail'\'' ORDER BY time DESC LIMIT 20'
loghorn.flaky_tests lists the tests that both passed and failed on one
commit; loghorn.test_regressions the tests whose latest result on a branch
failed while their latest on the base branch (origin's HEAD of the checkout
query runs in, else main) passed.
  loghorn query -tests -sql 'SELECT test, "commit", passed, failed FROM loghorn.flaky_tests ORDER BY failed DESC'
  loghorn query -tests -sql 'SELECT test, branch, failed_at, error, base_passed_at FROM loghorn.test_regressions ORDER BY failed_at DESC'

Older links named the mode as an environment: env=dev/test reads as test
mode and env=dev/app as app mode, for one more release. -focus refuses both.
`
