package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/jimbeveridge/loghorn/internal/export"
	"github.com/jimbeveridge/loghorn/internal/ghjob"
	"github.com/jimbeveridge/loghorn/internal/pageurl"
	"github.com/jimbeveridge/loghorn/internal/query"
	"github.com/jimbeveridge/loghorn/internal/sock"
	"github.com/jimbeveridge/loghorn/internal/store"
	"github.com/jimbeveridge/loghorn/internal/web"
)

// queryUsage is query's help: what it does, an example of each mode, and the
// topics (helpTopics) that hold the rest, so a reader fetches only what it
// needs.
var queryUsage = `Usage: loghorn query [flags] <url | @file | @->
       loghorn query -sql <'SELECT …' | @file | @-> [flags]

Print the data of the web view that a page URL names, as TSV (default), CSV,
Markdown, JSON, JSON lines, YAML or TOON, or its DuckDB SQL with -to-sql. The
URL is a page URL (http://127.0.0.1:PORT/app/shop?from=1h), without the host
(/app/shop/logs) for the running serve, or @file / @- to read it from a file
or stdin. With no env or branch, a URL reads this checkout's worktree in its
environment.

With -sql, run one read-only DuckDB query over the running serve's records
(tables logs and spans) and print its rows. At most 1000 rows (-limit), each
value cut to 500 bytes (-max-cell), about 64 KiB in all (-max-bytes), and
10 s (-timeout); a note on stderr says when rows or values were cut.
  loghorn query -sql 'SELECT * FROM loghorn.tables'
  loghorn query -sql 'SELECT * FROM loghorn.columns'
  loghorn query -sql 'SELECT app_key, count(*) AS n FROM logs GROUP BY ALL'
-view trace and -view aggregate print those views of the traces that -trace
names (IDs, prefixes, @file, @-) or -sql picks (trace_id); see 'loghorn help query views'
  loghorn query -view aggregate -sql 'SELECT trace_id FROM spans WHERE duration_ms > 500'

-tests  with -sql, test data instead of app data ('loghorn help tests')

` + topicList()

func cmdQuery(args []string, env cliEnv) int {
	fs := newFlagSet("query", queryUsage, env)
	var o opts
	fs.StringVar(&o.out, "o", "", "write the output to this file; its extension picks the format")
	fs.StringVar(&o.format, "format", "", "output format: csv, tsv, md, json, jsonl, yaml, toon or sql (default tsv, or -o's extension)")
	fs.IntVar(&o.limit, "limit", 0, "rows: overrides the URL's limit (samples) or top (table, graph)")
	fs.BoolVar(&o.toSQL, "to-sql", false, "print the DuckDB SQL of the URL's query instead of its data")
	fs.StringVar(&o.focus, "focus", "", "narrow the URL's query to a focus, e.g. env=local/dev,branch=main (wins over the URL's own focus)")
	fs.BoolVar(&o.tests, "tests", false, "test data instead of app data in -sql's tables; a URL names its own mode (see 'loghorn help tests')")
	fs.StringVar(&o.sql, "sql", "", "run this read-only DuckDB query (or @file, @-) over serve's records instead of a URL")
	fs.IntVar(&o.maxCell, "max-cell", web.DefaultSQLMaxCell, "-sql: cut each value to this many bytes (0: whole; default none with -o)")
	fs.StringVar(&o.view, "view", "", "print this view of a set of traces: trace or aggregate (see 'loghorn help query views')")
	fs.StringVar(&o.trace, "trace", "", "trace IDs or prefixes (at least 6 hex digits), separated by commas or whitespace, or @file, @-")
	fs.DurationVar(&o.timeout, "timeout", store.SQLTimeout, fmt.Sprintf("-sql, -view: stop after this long (at most %v; a long query holds up archiving and the page)", store.MaxSQLTimeout))
	fs.IntVar(&o.maxBytes, "max-bytes", web.DefaultSQLMaxBytes, "-sql: leave out rows past about this many bytes of output (0: all; default none with -o)")
	pos, code, ok := parseCmd(fs, args, true)
	if !ok {
		return code
	}
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "limit":
			o.limitSet = true
		case "max-cell":
			o.maxCellSet = true
		case "max-bytes":
			o.maxBytesSet = true
		case "timeout":
			o.timeoutSet = true
		}
	})
	switch {
	case len(pos) > 1:
		return usageError(env, "query takes one URL (or @file, @-); run 'loghorn help query'")
	case len(pos) == 1:
		o.url = pos[0]
	case o.sql == "" && o.view == "" && o.trace == "":
		return usageError(env, "query takes one URL (or @file, @-), -sql or -trace; run 'loghorn help query'")
	}
	cwd, _ := os.Getwd()
	return runQuery(o, queryEnv{stdin: env.stdin, stdout: env.stdout, stderr: env.stderr, socket: sock.DefaultPath(), cwd: cwd})
}

// queryEnv is what query reads and writes, injectable for tests. stdin is read
// only for @-; socket is serve's, for a host-less URL.
type queryEnv struct {
	stdin          io.Reader
	stdout, stderr io.Writer
	socket         string
	// cwd is where the command ran; "" never locates a focus.
	cwd string
}

// maxURLArg bounds what @- and @file read.
const maxURLArg = 1 << 20

// isQueryURL reports whether a positional argument is a loghorn page URL
// rather than a command: it starts with http://127.0.0.1 or http://localhost.
// The host is checked exactly later, so http://localhost.example.com is a
// refused query, never a command to launch.
func isQueryURL(s string) bool {
	return strings.HasPrefix(s, "http://127.0.0.1") || strings.HasPrefix(s, "http://localhost")
}

// readURLArg resolves query's argument: @- reads stdin, @path reads the file, both
// trimmed of surrounding whitespace; anything else is the URL itself.
func readURLArg(v string, stdin io.Reader) (string, error) {
	var b []byte
	var err error
	switch {
	case v == "@-":
		b, err = io.ReadAll(io.LimitReader(stdin, maxURLArg))
	case strings.HasPrefix(v, "@"):
		var f *os.File
		if f, err = os.Open(v[1:]); err == nil {
			b, err = io.ReadAll(io.LimitReader(f, maxURLArg))
			f.Close()
		}
	default:
		return v, nil
	}
	return strings.TrimSpace(string(b)), err
}

// runQuery sends the view a page URL names to that loghorn view's /api/query in an export format and writes the answer to -o
// or stdout. It never launches anything and reads stdin only for @-.
// Exit codes: 2 for usage errors, 1 for a failed query, 0 otherwise.
func runQuery(o opts, env queryEnv) int {
	if o.view != "" || o.trace != "" {
		return runViewFlags(o, env)
	}
	if o.sql != "" {
		return runSQL(o, env)
	}
	usage := func(format string, a ...any) int {
		fmt.Fprintf(env.stderr, "loghorn: "+format+"\n", a...)
		return 2
	}
	fail := func(format string, a ...any) int {
		fmt.Fprintf(env.stderr, "loghorn: "+format+"\n", a...)
		return 1
	}
	raw, err := readURLArg(o.url, env.stdin)
	if err != nil {
		return usage("%s: %v", o.url, err)
	}
	if raw == "" {
		return usage("%s: no URL in it", o.url)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return usage("bad URL: %v", err)
	}
	viaSocket := u.Scheme == "" && u.Host == ""
	if !viaSocket {
		if u.Scheme != "http" {
			return usage("loghorn serves only http://127.0.0.1 and http://localhost; refusing %s", ghjob.CleanText(u.Scheme+"://"+u.Host))
		}
		if h := u.Hostname(); h != "127.0.0.1" && h != "localhost" {
			return usage("loghorn serves only 127.0.0.1 and localhost; refusing host %q", h)
		}
	}

	page, err := pageurl.Parse(u)
	switch {
	case page.Last && u.RawQuery != "":
		return usage("that is an old page URL; the app is now in the path, as in /app/shop-api/checkout.submit?from=1h")
	case err != nil:
		return usage("%v", err)
	case page.Last:
		return usage("/ names no query: name an app, as in /app/shop-api")
	case page.App == "" && page.Bare: // the page's last query, which only it knows
		return usage("%s names no query: name an app, as in %s", page, pageurl.New("shop-api", page.Tests))
	}
	// A URL names its mode, so -tests adds nothing to a test-mode one and
	// contradicts an app-mode one.
	if o.tests && !page.Tests {
		return usage("this link is in app mode: drop -tests")
	}
	o.tests = page.Tests
	q := pageQuery(page)
	isAgg := q.View == "aggregate"
	switch {
	case q.View == "sql":
		return usage("a SQL view's link is not run here: read its SQL in the page, then pass it to 'loghorn query -sql'")
	case q.View == "trace":
		o.url = raw
		return runTraceURL(o, env, page.Trace.IDs)
	case isAgg:
		if msg := viewChecks(o, true); msg != "" {
			return usage("%s", msg)
		}
	case o.maxCellSet || o.maxBytesSet || o.timeoutSet:
		return usage("-max-cell and -max-bytes apply to -sql only, and -timeout to -sql and the Trace and Aggregate views; run 'loghorn help query'")
	}
	note := ""
	switch {
	case o.focus != "":
		f, err := query.ParseFocusFlag(o.focus)
		if err != nil {
			return usage("%v", err)
		}
		f.Tests = o.tests
		q.Focus = &f
	default:
		q.Focus = page.Focus()
		// A branch with no environment: say which records that is. Only All
		// apps drops the branch; serve reads no app as the app "default".
		if page.HasBranch && page.Env == nil && page.App != "*" {
			branch := "records with no branch"
			if page.Branch != nil {
				branch = "branch " + ghjob.CleanText(*page.Branch) // a link can hold escape sequences
			}
			note = "no env in the URL: reading " + branch + " in every environment"
		}
	}

	f, err := queryFormat(o)
	if isAgg {
		f, err = viewFormat(o)
	}
	if err != nil {
		return usage("%v", err)
	}
	if !isAgg {
		q.Format = string(f)
	}
	if o.limitSet {
		if o.limit < 1 {
			return usage("-limit must be at least 1")
		}
		switch q.View {
		case "heatmap":
			return usage("-limit does not apply to the heatmap, which has no row limit")
		case "table", "graph":
			q.Top = o.limit
		default:
			q.Limit = o.limit
		}
	}

	wait := sock.ResponseTimeout
	if isAgg && o.timeoutSet {
		wait = max(wait, o.timeout+15*time.Second) // serve answers only once the export ends
	}
	client, endpoint, where, base := (*http.Client)(nil), "", "", ""
	var sess sock.Session
	if viaSocket {
		sess, err = sock.Probe(env.socket)
		if err != nil {
			if errors.Is(err, sock.ErrNotRunning) {
				return fail("%s", notRunningMessage(env.socket))
			}
			return fail("%v", err)
		}
		client, base, where = sock.ClientWait(env.socket, wait), "http://loghorn", "serve on "+env.socket
	} else {
		client = tcpClient(wait)
		base, where = "http://"+u.Host, u.Host
	}
	endpoint = base + "/api/query"
	if isAgg {
		endpoint = base + "/api/view"
	}

	if note != "" {
		fmt.Fprintln(env.stderr, "loghorn:", note)
	}
	if page.Query.View == "live" {
		fmt.Fprintln(env.stderr, "loghorn: a Live link is printed as Samples: the newest records, search matched against the raw record")
	}
	// No focus from the URL or -focus: inside a git repo, open on that
	// checkout's workspace, as ui does.
	// The focus belongs to the located app: a query for another app, or for
	// All apps, keeps no focus; one naming no app is for the located one.
	if q.Focus == nil && env.cwd != "" && q.App != "*" {
		l, _, inGit, err := repoFocus(client, base, sess, env.cwd, o.tests)
		switch {
		case err != nil:
			fmt.Fprintf(env.stderr, "loghorn: can't place %s on its checkout (%v); querying without a focus\n", env.cwd, err)
		case inGit && (q.App == "" || q.App == l.App):
			q.App = l.App
			q.Focus = &l.Focus
			fmt.Fprintf(env.stderr, "loghorn: focus %s (this checkout)\n", l.Focus)
		}
	}
	// Still no focus: the mode alone (all environments of the test mode;
	// none is the app mode).
	if q.Focus == nil && o.tests {
		q.Focus = &query.Focus{Tests: true}
	}
	var body []byte
	if isAgg {
		req := viewRequest{View: "aggregate", Format: string(f), Query: &q}
		if o.timeoutSet {
			req.TimeoutMS = o.timeout.Milliseconds()
		}
		body, err = json.Marshal(req)
	} else {
		body, err = json.Marshal(q)
	}
	if err != nil {
		return fail("%v", err)
	}

	return post(o, env, client, endpoint, where, body)
}

// post sends a query body to endpoint and writes the answer to -o or stdout,
// and its note to stderr. Exit codes as runQuery's: an error body marked
// "usage" is the caller's mistake (2).
func post(o opts, env queryEnv, client *http.Client, endpoint, where string, body []byte) int {
	fail := func(format string, a ...any) int {
		fmt.Fprintf(env.stderr, "loghorn: "+format+"\n", a...)
		return 1
	}
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return fail("%v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return fail("can't reach loghorn at %s: %v\nloghorn: is it still running? 'loghorn status' shows whether serve is", where, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		var e struct {
			Error string `json:"error"`
			Usage bool   `json:"usage"`
		}
		if json.Unmarshal(b, &e) == nil && e.Error != "" {
			if e.Usage {
				fmt.Fprintf(env.stderr, "loghorn: %s\n", e.Error)
				return 2
			}
			return fail("%s", e.Error)
		}
		return fail("%s answered %s: %s", where, resp.Status, strings.TrimSpace(string(b)))
	}

	if o.out != "" {
		// Created only now, so a failed query leaves an existing file alone.
		out, err := os.Create(o.out)
		if err != nil {
			return fail("%v", err)
		}
		_, err = io.Copy(out, resp.Body)
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return fail("%s: %v", o.out, err)
		}
	} else if _, err := io.Copy(env.stdout, resp.Body); err != nil {
		return fail("%v", err)
	}
	if note := resp.Header.Get("X-Loghorn-Note"); note != "" {
		fmt.Fprintln(env.stderr, "loghorn:", note)
	}
	return 0
}

// runSQL sends -sql's query to the running serve's /api/sql and writes the
// rows like runQuery. It talks only to serve's socket: SQL is not answered
// over TCP.
func runSQL(o opts, env queryEnv) int {
	usage := func(format string, a ...any) int {
		fmt.Fprintf(env.stderr, "loghorn: "+format+"\n", a...)
		return 2
	}
	switch {
	case o.url != "":
		return usage("-sql takes no URL; run 'loghorn help query'")
	case o.toSQL:
		return usage("-to-sql prints a URL's SQL; it can't be combined with -sql")
	case o.focus != "":
		return usage("-focus doesn't apply to -sql; filter on loghorn.instances instead")
	case o.limitSet && o.limit < 1:
		return usage("-limit must be at least 1")
	case o.limitSet && o.limit > web.MaxSQLLimit:
		return usage("-limit must be at most %d", web.MaxSQLLimit)
	case o.maxCellSet && o.maxCell < 0:
		return usage("-max-cell must be at least 0 (0: whole values)")
	case o.maxBytesSet && o.maxBytes < 0:
		return usage("-max-bytes must be at least 0 (0: every row)")
	case o.timeoutSet && (o.timeout < time.Millisecond || o.timeout > store.MaxSQLTimeout):
		return usage("-timeout must be between 1ms and %v", store.MaxSQLTimeout)
	}
	text, err := readURLArg(o.sql, env.stdin)
	if err != nil {
		return usage("%s: %v", o.sql, err)
	}
	if text == "" {
		return usage("%s: no SQL in it", o.sql)
	}
	f, err := queryFormat(o)
	if err != nil {
		return usage("%v", err)
	}
	switch f {
	case export.TSV, export.CSV, export.MD, export.JSON, export.JSONL:
	default:
		return usage("-sql prints tsv, csv, md, json or jsonl, not %s", f)
	}
	req := struct {
		SQL      string `json:"sql"`
		Format   string `json:"format"`
		Limit    int    `json:"limit,omitempty"`
		MaxCell  *int   `json:"max_cell,omitempty"`
		MaxBytes *int   `json:"max_bytes,omitempty"`
		Timeout  int64  `json:"timeout_ms,omitempty"`
		Tests    bool   `json:"tests,omitempty"`
		// BaseBranch is the base of loghorn.test_regressions (test mode
		// only): the checkout's default branch, main outside one.
		BaseBranch string `json:"base_branch,omitempty"`
	}{SQL: text, Format: string(f), Tests: o.tests}
	if o.tests && env.cwd != "" {
		req.BaseBranch = defaultBranch(env.cwd)
	}
	wait := sock.ResponseTimeout
	if o.timeoutSet {
		req.Timeout = o.timeout.Milliseconds()
		wait = max(wait, o.timeout+15*time.Second) // serve answers only once the query ends
	}
	if o.limitSet {
		req.Limit = o.limit
	}
	// The caps keep a terminal (or an agent's context) from filling up; a
	// file written with -o gets every byte unless a cap is given.
	none := 0
	switch {
	case o.maxCellSet:
		req.MaxCell = &o.maxCell
	case o.out != "":
		req.MaxCell = &none
	}
	switch {
	case o.maxBytesSet:
		req.MaxBytes = &o.maxBytes
	case o.out != "":
		req.MaxBytes = &none
	}
	body, err := json.Marshal(req)
	if err != nil {
		fmt.Fprintf(env.stderr, "loghorn: %v\n", err)
		return 1
	}
	if _, err := sock.Probe(env.socket); err != nil {
		if errors.Is(err, sock.ErrNotRunning) {
			fmt.Fprintf(env.stderr, "loghorn: %s\n", notRunningMessage(env.socket))
		} else {
			fmt.Fprintf(env.stderr, "loghorn: %v\n", err)
		}
		return 1
	}
	return post(o, env, sock.ClientWait(env.socket, wait), "http://loghorn/api/sql", "serve on "+env.socket, body)
}

// pageQuery is the query page p's request sends (request and aggRequest in
// app.js), without its focus: what only another view uses is left out, or
// serve would check it too.
func pageQuery(p pageurl.Page) query.Query {
	q := p.Query
	q.App = p.App
	switch q.View {
	case "live": // serve has no Live view to print: the newest records, as Samples
		q.View, q.Range, q.Sort = "samples", query.Range{From: "all", To: "now"}, query.Sort{Desc: true}
		fallthrough
	case "samples", "heatmap":
		q.GroupBy, q.Aggregates, q.Plot, q.Order, q.Top = nil, nil, nil, nil, 0
	case "aggregate": // the view has no search box
		q = query.Query{Source: q.Source, App: q.App, View: q.View, Range: q.Range, Filters: q.Filters}
	}
	return q
}

// queryFormat picks the output format: -format, else -to-sql's sql, else -o's
// extension, else tsv.
func queryFormat(o opts) (export.Format, error) {
	switch {
	case o.format != "":
		f, err := export.ParseFormat(o.format)
		if err != nil {
			return "", err
		}
		if o.toSQL && f != export.SQL {
			return "", fmt.Errorf("-to-sql prints SQL; it can't be combined with -format %s", f)
		}
		return f, nil
	case o.toSQL:
		return export.SQL, nil
	case o.out != "":
		if f, ok := export.FormatFromPath(o.out); ok {
			return f, nil
		}
	}
	return export.TSV, nil
}

// tcpClient is the client for a page URL's host: no proxy, a short dial and
// no reuse, waiting at most wait for the answer's headers.
func tcpClient(wait time.Duration) *http.Client {
	return &http.Client{Transport: &http.Transport{
		Proxy:                 nil,
		DialContext:           (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
		DisableKeepAlives:     true,
		ResponseHeaderTimeout: wait,
	}}
}

// viewRequest is the body of serve's POST /api/view; its fields and JSON
// names are those of internal/web's own viewRequest.
type viewRequest struct {
	View       string       `json:"view"`
	Format     string       `json:"format"`
	IDs        []string     `json:"ids,omitempty"`
	SQL        string       `json:"sql,omitempty"`
	Tests      bool         `json:"tests,omitempty"`
	BaseBranch string       `json:"base_branch,omitempty"`
	TimeoutMS  int64        `json:"timeout_ms,omitempty"`
	Query      *query.Query `json:"query,omitempty"`
}

// viewChecks refuses, as a usage message, the flags that mean nothing to
// the Trace and Aggregate views; focusOK is an Aggregate URL, whose query
// -focus narrows as it does the other views'. "" when all is well.
func viewChecks(o opts, focusOK bool) string {
	for _, c := range []struct {
		set  bool
		flag string
	}{{o.limitSet, "-limit"}, {o.toSQL, "-to-sql"}, {o.maxCellSet, "-max-cell"}, {o.maxBytesSet, "-max-bytes"}} {
		if c.set {
			return c.flag + " doesn't apply to the Trace and Aggregate views; drop it (see 'loghorn help query views')"
		}
	}
	switch {
	case o.focus != "" && !focusOK:
		return "-focus narrows only an Aggregate URL's query; traces named by ID are read whole, so drop -focus"
	case o.timeoutSet && (o.timeout < time.Millisecond || o.timeout > store.MaxSQLTimeout):
		return fmt.Sprintf("-timeout must be between 1ms and %v", store.MaxSQLTimeout)
	}
	return ""
}

// viewFormat is the format of a view's export: queryFormat's pick, refused
// unless the views print it.
func viewFormat(o opts) (export.Format, error) {
	f, err := queryFormat(o)
	if err != nil {
		return "", err
	}
	switch f {
	case export.TSV, export.CSV, export.MD, export.JSON, export.JSONL:
		return f, nil
	}
	return "", fmt.Errorf("-view prints tsv, csv, md, json or jsonl, not %s", f)
}

// runViewFlags exports the view -view names (trace when only -trace is
// given) of the traces -trace or -sql picks, from the running serve.
func runViewFlags(o opts, env queryEnv) int {
	usage := func(format string, a ...any) int {
		fmt.Fprintf(env.stderr, "loghorn: "+format+"\n", a...)
		return 2
	}
	view := o.view
	if view == "" {
		view = "trace"
	}
	switch {
	case view != "trace" && view != "aggregate":
		return usage("-view is trace or aggregate, not %q; run 'loghorn help query views'", view)
	case o.url != "":
		return usage("a URL names its own view: drop -view and -trace, or the URL")
	case o.trace != "" && o.sql != "":
		return usage("give the traces one way: -trace or -sql, not both")
	case o.trace == "" && o.sql == "":
		return usage("-view %s needs -trace or -sql; run 'loghorn help query views'", view)
	case o.trace != "" && o.tests:
		return usage("-tests picks the tables -sql reads; traces named by -trace are read in both modes, so drop -tests")
	}
	if msg := viewChecks(o, false); msg != "" {
		return usage("%s", msg)
	}
	f, err := viewFormat(o)
	if err != nil {
		return usage("%v", err)
	}
	req := viewRequest{View: view, Format: string(f)}
	if o.trace != "" {
		text, err := readURLArg(o.trace, env.stdin)
		if err != nil {
			return usage("%s: %v", o.trace, err)
		}
		req.IDs = strings.FieldsFunc(text, func(r rune) bool {
			return r == ',' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
		})
		if len(req.IDs) == 0 {
			return usage("%s: no trace IDs in it", o.trace)
		}
	} else {
		text, err := readURLArg(o.sql, env.stdin)
		if err != nil {
			return usage("%s: %v", o.sql, err)
		}
		if text == "" {
			return usage("%s: no SQL in it", o.sql)
		}
		req.SQL, req.Tests = text, o.tests
		if o.tests && env.cwd != "" {
			req.BaseBranch = defaultBranch(env.cwd)
		}
	}
	return runView(o, env, req)
}

// runTraceURL exports the Trace view a page URL names: the traces of its ID
// row, read whole in both modes (so -focus is refused).
func runTraceURL(o opts, env queryEnv, ids []string) int {
	usage := func(format string, a ...any) int {
		fmt.Fprintf(env.stderr, "loghorn: "+format+"\n", a...)
		return 2
	}
	if msg := viewChecks(o, false); msg != "" {
		return usage("%s", msg)
	}
	if len(ids) == 0 {
		return usage("the URL's Trace view names no trace; open one in the page and copy its URL again, or pass -trace")
	}
	f, err := viewFormat(o)
	if err != nil {
		return usage("%v", err)
	}
	return runView(o, env, viewRequest{View: "trace", Format: string(f), IDs: ids})
}

// runView posts req to /api/view, on the host of o.url when it names one,
// else on serve's socket, and writes the answer as post does.
func runView(o opts, env queryEnv, req viewRequest) int {
	wait := sock.ResponseTimeout
	if o.timeoutSet {
		req.TimeoutMS = o.timeout.Milliseconds()
		wait = max(wait, o.timeout+15*time.Second) // serve answers only once the export ends
	}
	body, err := json.Marshal(req)
	if err != nil {
		fmt.Fprintf(env.stderr, "loghorn: %v\n", err)
		return 1
	}
	if u, err := url.Parse(o.url); err == nil && o.url != "" && u.Host != "" {
		return post(o, env, tcpClient(wait), "http://"+u.Host+"/api/view", u.Host, body)
	}
	if _, err := sock.Probe(env.socket); err != nil {
		if errors.Is(err, sock.ErrNotRunning) {
			fmt.Fprintf(env.stderr, "loghorn: %s\n", notRunningMessage(env.socket))
		} else {
			fmt.Fprintf(env.stderr, "loghorn: %v\n", err)
		}
		return 1
	}
	return post(o, env, sock.ClientWait(env.socket, wait), "http://loghorn/api/view", "serve on "+env.socket, body)
}
