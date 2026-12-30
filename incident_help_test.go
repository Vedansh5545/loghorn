package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/sock"
	"github.com/jimbeveridge/loghorn/internal/store"
	"github.com/jimbeveridge/loghorn/internal/testenv"
	"github.com/jimbeveridge/loghorn/internal/web"
)

// incidentApp is the app 'shop' over the hour that the queries of 'loghorn
// help query incident' name: healthy from 13:30, in trouble from 14:00.
type incidentApp struct {
	t     *testing.T
	spans []record.Record
	logs  []string
	n     int
}

type incidentSpan struct {
	svc, name, kind string
	trace, parent   string
	at              time.Time
	ms              float64
	err             string // the status message; "" is no error
	to              string // server.address
	version, inst   string // 1.0.0 and <svc>-1 when empty
	link            [2]string
}

func (a *incidentApp) id(width int) string {
	a.n++
	return fmt.Sprintf("%0*x", width, a.n)
}

// add records s and returns its span id.
func (a *incidentApp) add(s incidentSpan) string {
	a.t.Helper()
	id := a.id(16)
	if s.version == "" {
		s.version = "1.0.0"
	}
	if s.inst == "" {
		s.inst = s.svc + "-1"
	}
	m := map[string]any{
		"trace_id": s.trace, "span_id": id, "parent_span_id": s.parent, "name": s.name, "kind": s.kind,
		"start": s.at.Format(time.RFC3339Nano), "end": s.at.Add(time.Duration(s.ms * 1e6)).Format(time.RFC3339Nano),
		"duration_ms": s.ms, "service.name": s.svc,
		"otel.resource": map[string]any{"service.namespace": "shop", "service.version": s.version, "service.instance.id": s.inst},
	}
	if s.err != "" {
		m["status"], m["status_message"] = "error", s.err
	}
	if s.to != "" {
		m["attributes"] = map[string]any{"server.address": s.to}
	}
	if s.link[0] != "" {
		m["links"] = []any{map[string]any{"trace_id": s.link[0], "span_id": s.link[1]}}
	}
	line, _ := json.Marshal(m)
	r, ok := record.NormalizeSpan(line)
	if !ok {
		a.t.Fatalf("bad span %s", line)
	}
	a.spans = append(a.spans, r)
	return id
}

func (a *incidentApp) log(svc, severity, message string, at time.Time) {
	line, _ := json.Marshal(map[string]any{
		"timestamp": at.Format(time.RFC3339Nano), "severity": severity, "message": message, "service.name": svc,
		"otel.resource": map[string]any{"service.namespace": "shop", "service.version": "1.0.0", "service.instance.id": svc + "-1"},
	})
	a.logs = append(a.logs, string(line))
}

// requests calls f for four requests a minute over the hour.
func (a *incidentApp) requests(f func(at time.Time, minute, k int, bad bool)) {
	for m := range 60 {
		for k := range 4 {
			f(incidentStart.Add(time.Duration(m)*time.Minute+time.Duration(k)*14*time.Second), m, k, m >= 30)
		}
	}
}

var incidentStart = time.Date(2026, 1, 31, 13, 30, 0, 0, time.UTC)

// serve answers 'loghorn query' over the app's records; ask runs the query of
// the help that has the column named, and returns its rows by column.
func (a *incidentApp) serve() (ask func(column string) []map[string]any) {
	t := a.t
	t.Helper()
	testenv.SetHome(t, t.TempDir())
	st := store.New(store.ModeLive)
	for _, r := range a.spans {
		st.Add(r, time.Time{})
	}
	if len(a.logs) > 0 {
		f := filepath.Join(t.TempDir(), "app.log")
		if err := os.WriteFile(f, []byte(strings.Join(a.logs, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := store.Preload(st, []string{f}, config.Input{}); err != nil {
			t.Fatal(err)
		}
	}
	st.Flush()
	path := sockPath(t)
	ln, err := sock.Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	srv := &http.Server{Handler: web.New(web.Options{Store: st, ConfigBase: t.TempDir(), Now: func() time.Time { return now }, PID: 4001, Port: 5001, Started: now})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { srv.Close() })
	return func(column string) []map[string]any {
		t.Helper()
		var sql string
		for _, e := range helpExamplesOf(incidentHelp) {
			if strings.Contains(e.sql, "AS "+column) {
				if sql != "" {
					t.Fatalf("two queries of the help have %s", column)
				}
				sql = e.sql
			}
		}
		if sql == "" {
			t.Fatalf("no query of the help has %s", column)
		}
		r := runCLI(t, opts{sql: "@-", format: "jsonl"}, strings.NewReader(sql), path)
		if r.code != 0 {
			t.Fatalf("%s: exit %d %s", column, r.code, r.stderr)
		}
		var rows []map[string]any
		for _, l := range strings.Split(strings.TrimSpace(r.stdout), "\n") {
			var row map[string]any
			if err := json.Unmarshal([]byte(l), &row); err != nil {
				t.Fatalf("%s: %v in %q", column, err, l)
			}
			rows = append(rows, row)
		}
		return rows
	}
}

// cells is a row's values of the columns, for comparing.
func cells(row map[string]any, columns ...string) string {
	var out []string
	for _, c := range columns {
		v, ok := row[c]
		if !ok {
			v = "no column " + c
		}
		out = append(out, fmt.Sprint(v))
	}
	return strings.Join(out, " ")
}

// where is the first row whose column has the value.
func where(t *testing.T, rows []map[string]any, column, value string) map[string]any {
	t.Helper()
	for _, r := range rows {
		if fmt.Sprint(r[column]) == value {
			return r
		}
	}
	t.Fatalf("no row has %s = %s in %v", column, value, rows)
	return nil
}

func wantCells(t *testing.T, what string, row map[string]any, want string, columns ...string) {
	t.Helper()
	if got := cells(row, columns...); got != want {
		t.Errorf("%s: %s = %q, want %q", what, strings.Join(columns, " "), got, want)
	}
}

// pricing crashes. postgres never sent a span, geo sends one in five, and
// profile always answers 404: all healthy.
func TestIncidentHelpCrash(t *testing.T) {
	a := &incidentApp{t: t}
	a.requests(func(at time.Time, m, k int, bad bool) {
		tr := a.id(32)
		ms, e := 160.0, ""
		if bad {
			ms, e = 1200, "pricing unavailable"
		}
		p := a.add(incidentSpan{svc: "pay", name: "POST /pay", kind: "server", trace: tr, at: at, ms: ms, err: e})
		a.add(incidentSpan{svc: "pay", name: "SELECT cart", kind: "client", trace: tr, parent: p, at: at, ms: 5, to: "postgres"})
		x := a.add(incidentSpan{svc: "pay", name: "GET /geo", kind: "client", trace: tr, parent: p, at: at, ms: 8, to: "geo"})
		if (m*4+k)%5 == 0 {
			a.add(incidentSpan{svc: "geo", name: "GET /geo", kind: "server", trace: tr, parent: x, at: at, ms: 6})
		}
		x = a.add(incidentSpan{svc: "pay", name: "GET /profile", kind: "client", trace: tr, parent: p, at: at, ms: 8, err: "404", to: "profile"})
		a.add(incidentSpan{svc: "profile", name: "GET /profile", kind: "server", trace: tr, parent: x, at: at, ms: 6})
		if bad {
			a.add(incidentSpan{svc: "pay", name: "GET /price", kind: "client", trace: tr, parent: p, at: at, ms: 1000, err: "timeout", to: "pricing"})
			return
		}
		x = a.add(incidentSpan{svc: "pay", name: "GET /price", kind: "client", trace: tr, parent: p, at: at, ms: 30, to: "pricing"})
		a.add(incidentSpan{svc: "pricing", name: "GET /price", kind: "server", trace: tr, parent: x, at: at, ms: 25})
	})
	a.log("pricing", "WARNING", "connection pool 96/100 in use", incidentStart.Add(28*time.Minute))
	a.log("pricing", "INFO", "price list loaded", incidentStart)
	ask := a.serve()

	wantCells(t, "apps", ask("records")[0], "shop", "app_key")

	var rate []map[string]any
	for _, r := range ask("minute") {
		if r["service"] == "pay" {
			rate = append(rate, r)
		}
	}
	if len(rate) != 60 {
		t.Fatalf("%d minutes", len(rate))
	}
	first := -1
	for i, r := range rate {
		if fmt.Sprint(r["errors"]) != "0" {
			first = i
			break
		}
	}
	if first != 30 {
		t.Errorf("the rate changes at minute %d, want 30: %v", first, rate[max(0, first)])
	}

	wantCells(t, "onset", ask("first_failure")[0], "pay POST /pay 2026-01-31T14:00:00Z 2026-01-31T13:59:42Z", "service", "name", "first_failure", "last_success")

	ops := ask("err_pct_before")
	wantCells(t, "compare", ops[0], "pay POST /pay 0 100", "service", "name", "err_pct_before", "err_pct_after")
	wantCells(t, "an operation that is gone", ops[1], "pricing 120 0", "service", "n_before", "n_after")

	// Of failures that rose alike, the deepest first.
	deep := ask("fails_before")
	wantCells(t, "deepest failure", deep[0], "pay GET /price pricing timeout 0 120 0", "service", "name", "callee", "latest_message", "fails_before", "fails_after", "failed_below_pct")
	wantCells(t, "its caller", deep[1], "pay POST /pay 0 120 100", "service", "name", "fails_before", "fails_after", "failed_below_pct")
	wantCells(t, "constant failure", where(t, deep, "callee", "profile"), "120 120", "fails_before", "fails_after")

	if tr := ask("parent"); len(tr) != 7 || tr[0]["name"] != "POST /pay" {
		t.Errorf("a failing trace, root first: %v", tr)
	}

	silent := ask("silent_pct_before")
	wantCells(t, "new silence", silent[0], "pay pricing 0 100", "caller", "callee", "silent_pct_before", "silent_pct_after")
	wantCells(t, "never sent spans", where(t, silent, "callee", "postgres"), "100 100", "silent_pct_before", "silent_pct_after")
	wantCells(t, "sampled", where(t, silent, "callee", "geo"), "80 80", "silent_pct_before", "silent_pct_after")

	// The one whose records stopped comes first.
	wantCells(t, "last records", ask("last_record")[0], "pricing 1.0.0 1 0", "service", "version", "instances_before", "instances_after")

	logs := ask("first_seen")
	if len(logs) != 1 {
		t.Errorf("only warnings and worse: %v", logs)
	}
	wantCells(t, "the suspect's logs", logs[0], "pricing WARNING connection pool 96/100 in use 1 0", "service", "severity_text", "latest_message", "n_before", "n_after")
}

// inventory turned slow, and orders tries five times: the retries keep it so.
func TestIncidentHelpRetryStorm(t *testing.T) {
	a := &incidentApp{t: t}
	a.requests(func(at time.Time, m, k int, bad bool) {
		tr := a.id(32)
		tries, ms, answer, e := 1, 80.0, 45.0, ""
		if bad {
			tries, ms, answer, e = 5, 2520, 900, "stock lookup failed"
		}
		o := a.add(incidentSpan{svc: "orders", name: "POST /order", kind: "server", trace: tr, at: at, ms: ms, err: e})
		a.add(incidentSpan{svc: "orders", name: "INSERT order", kind: "client", trace: tr, parent: o, at: at, ms: 4, to: "postgres"})
		for q := range tries {
			c := incidentSpan{svc: "orders", name: "GET /stock", kind: "client", trace: tr, parent: o, at: at.Add(time.Duration(q) * 500 * time.Millisecond), ms: 60, to: "inventory"}
			if bad {
				c.ms, c.err = 500, "timeout"
			}
			x := a.add(c)
			a.add(incidentSpan{svc: "inventory", name: "GET /stock", kind: "server", trace: tr, parent: x, at: c.at, ms: answer})
		}
	})
	ask := a.serve()

	calls := ask("per_request_before")
	wantCells(t, "calls", calls[0], "orders inventory 1 5", "caller", "callee", "per_request_before", "per_request_after")
	wantCells(t, "calls that didn't grow", where(t, calls, "callee", "postgres"), "1 1", "per_request_before", "per_request_after")

	own := ask("own_p95_before")
	wantCells(t, "own time", own[0], "inventory GET /stock 45 900", "service", "name", "own_p95_before", "own_p95_after")
	for _, r := range own {
		if f, _ := r["own_p95_after"].(float64); f < 0 {
			t.Errorf("a child that outlives its parent: %v", r)
		}
	}
}

// catalog 1.5.0, rolled out from 14:00 to 14:04, makes a query slow. gateway
// 2.1.0, out a minute earlier, is innocent.
func TestIncidentHelpSlowRelease(t *testing.T) {
	a := &incidentApp{t: t}
	a.requests(func(at time.Time, m, k int, bad bool) {
		tr := a.id(32)
		ver, ms, gw := "1.4.2", 35.0, "2.0.0"
		if m >= 30+4*(k%2) {
			ver, ms = "1.5.0", 1200
		}
		if m >= 29 {
			gw = "2.1.0"
		}
		inst := fmt.Sprintf("catalog-%d-%s", k%2, ver)
		g := a.add(incidentSpan{svc: "gateway", name: "GET /products", kind: "server", trace: tr, at: at, ms: ms + 30, version: gw})
		x := a.add(incidentSpan{svc: "gateway", name: "GET", kind: "client", trace: tr, parent: g, at: at, ms: ms + 25, to: "catalog", version: gw})
		c := a.add(incidentSpan{svc: "catalog", name: "GET /products", kind: "server", trace: tr, parent: x, at: at, ms: ms + 20, version: ver, inst: inst})
		a.add(incidentSpan{svc: "catalog", name: "SELECT products", kind: "client", trace: tr, parent: c, at: at, ms: ms, to: "postgres", version: ver, inst: inst})
	})
	ask := a.serve()

	wantCells(t, "own time", ask("own_p95_before")[0], "catalog SELECT products", "service", "name")

	vs := ask("p50_ms")
	wantCells(t, "new version", where(t, vs, "version", "1.5.0"), "catalog 1220", "service", "p50_ms")
	wantCells(t, "old version, same minutes", where(t, vs, "version", "1.4.2"), "catalog 55", "service", "p50_ms")
	for _, r := range vs {
		if r["version"] == "2.0.0" {
			t.Errorf("gateway's old version had no request in those minutes: %v", r)
		}
	}
}

// orders 2.0.0 sends messages that mailer can't read; mailer didn't change,
// and stops at 14:15.
func TestIncidentHelpBadMessages(t *testing.T) {
	a := &incidentApp{t: t}
	a.requests(func(at time.Time, m, k int, bad bool) {
		tr, ver, e := a.id(32), "1.9.0", ""
		if bad {
			ver, e = "2.0.0", "KeyError: currency"
		}
		o := a.add(incidentSpan{svc: "orders", name: "POST /orders", kind: "server", trace: tr, at: at, ms: 30, version: ver})
		p := a.add(incidentSpan{svc: "orders", name: "send orders", kind: "producer", trace: tr, parent: o, at: at, ms: 4, version: ver})
		if m < 45 {
			a.add(incidentSpan{svc: "mailer", name: "process orders", kind: "consumer", trace: a.id(32), at: at.Add(400 * time.Millisecond), ms: 20, err: e, link: [2]string{tr, p}})
		}
	})
	ask := a.serve()

	sent := ask("sent_before")
	wantCells(t, "the new version's messages", where(t, sent, "version", "2.0.0"), "orders mailer 120 60 60", "producer", "consumer", "sent_after", "read_after", "failed_after")
	wantCells(t, "the old version's messages", where(t, sent, "version", "1.9.0"), "orders mailer 120 120 0", "producer", "consumer", "sent_before", "read_before", "failed_before")
	last := ask("last_record")
	wantCells(t, "the version that was replaced", last[0], "orders 1.9.0", "service", "version")
	wantCells(t, "the consumer that stopped", last[1], "mailer", "service")
}

// One of cart's three replicas restarts every two minutes; the others answer.
func TestIncidentHelpOneReplica(t *testing.T) {
	a := &incidentApp{t: t}
	a.requests(func(at time.Time, m, k int, bad bool) {
		tr, inst := a.id(32), fmt.Sprintf("cart-%d-a", k%3)
		if bad && k%3 == 0 {
			inst = fmt.Sprintf("cart-0-r%d", m/2)
		}
		a.add(incidentSpan{svc: "cart", name: "GET /cart", kind: "server", trace: tr, at: at, ms: 30, inst: inst})
	})
	ask := a.serve()

	wantCells(t, "instances", ask("last_record")[0], "cart 3 17", "service", "instances_before", "instances_after")
	lives := ask("last_seen")
	wantCells(t, "the newest life", lives[0], "cart-0-r29 2026-01-31T14:28:00Z 2026-01-31T14:29:42Z", "instance", "started", "last_seen")
	if len(lives) != 18 {
		t.Errorf("%d instances, want 18", len(lives))
	}
}

// Nothing happened at 14:00: no query may show a change.
func TestIncidentHelpNothingWrong(t *testing.T) {
	a := &incidentApp{t: t}
	a.requests(func(at time.Time, m, k int, bad bool) {
		tr := a.id(32)
		p := a.add(incidentSpan{svc: "pay", name: "POST /pay", kind: "server", trace: tr, at: at, ms: 50})
		a.add(incidentSpan{svc: "pay", name: "GET /profile", kind: "client", trace: tr, parent: p, at: at, ms: 8, err: "404", to: "profile"})
	})
	ask := a.serve()
	for column, after := range map[string]string{"err_pct_before": "err_pct_after", "fails_before": "fails_after", "silent_pct_before": "silent_pct_after", "own_p95_before": "own_p95_after", "per_request_before": "per_request_after", "instances_before": "instances_after"} {
		for _, r := range ask(column) {
			if fmt.Sprint(r[column]) != fmt.Sprint(r[after]) {
				t.Errorf("a change where there is none: %v", r)
			}
			for _, extra := range []string{"extra_failures", "extra_seconds", "extra_own_seconds", "extra_silent"} {
				if v, ok := r[extra]; ok && fmt.Sprint(v) != "0" {
					t.Errorf("%s where nothing changed: %v", extra, r)
				}
			}
		}
	}
}

// pay breaks by itself, with an id in each message, while its call to profile
// fails as ever. Requests that a cache answered now go to the database.
func TestIncidentHelpOwnFailure(t *testing.T) {
	a := &incidentApp{t: t}
	a.requests(func(at time.Time, m, k int, bad bool) {
		tr, e := a.id(32), ""
		if bad {
			e = fmt.Sprintf("order %d failed", a.n)
		}
		p := a.add(incidentSpan{svc: "pay", name: "POST /pay", kind: "server", trace: tr, at: at, ms: 50, err: e})
		a.add(incidentSpan{svc: "pay", name: "GET /profile", kind: "client", trace: tr, parent: p, at: at, ms: 8, err: "404", to: "profile"})
		if bad || (m*4+k)%10 == 0 {
			a.add(incidentSpan{svc: "pay", name: "SELECT price", kind: "client", trace: tr, parent: p, at: at, ms: 5, to: "postgres"})
		}
	})
	ask := a.serve()
	deep := ask("fails_before")
	wantCells(t, "its own failure", deep[0], "pay POST /pay 0 120", "service", "name", "fails_before", "fails_after")
	if len(deep) != 2 {
		t.Errorf("messages that differ by an id are one failure: %v", deep)
	}
	wantCells(t, "a cache that stopped", ask("per_request_before")[0], "pay SELECT price 12 120 0.1 1", "caller", "name", "calls_before", "calls_after", "per_request_before", "per_request_after")
}

// Two in five requests turn slow in web's own work, which three calls side by
// side overlap; a new operation is slow, but was never faster.
func TestIncidentHelpPartlySlow(t *testing.T) {
	a := &incidentApp{t: t}
	a.requests(func(at time.Time, m, k int, bad bool) {
		tr, ms := a.id(32), 210.0
		if bad && (m*4+k)%5 < 2 {
			ms = 1100
		}
		p := a.add(incidentSpan{svc: "web", name: "GET /", kind: "server", trace: tr, at: at, ms: ms})
		for q := range 3 {
			a.add(incidentSpan{svc: "web", name: fmt.Sprintf("GET /part%d", q), kind: "client", trace: tr, parent: p, at: at.Add(5 * time.Millisecond), ms: 200, to: "parts"})
		}
		if bad {
			a.add(incidentSpan{svc: "web", name: "GET /export", kind: "server", trace: a.id(32), at: at, ms: 3000})
		}
	})
	wantCells(t, "own time", a.serve()("own_p95_before")[0], "web GET / 10 900 10 10", "service", "name", "own_p95_before", "own_p95_after", "own_p50_before", "own_p50_after")
}

// On one machine every callee is localhost, and the client library adds a
// span of its own under each call. price goes silent.
func TestIncidentHelpLocalhost(t *testing.T) {
	a := &incidentApp{t: t}
	a.requests(func(at time.Time, m, k int, bad bool) {
		tr := a.id(32)
		p := a.add(incidentSpan{svc: "pay", name: "POST /pay", kind: "server", trace: tr, at: at, ms: 50})
		for _, callee := range []string{"price", "stock", "db"} {
			x := a.add(incidentSpan{svc: "pay", name: "GET /" + callee, kind: "client", trace: tr, parent: p, at: at, ms: 8, to: "localhost"})
			a.add(incidentSpan{svc: "pay", name: "connect", kind: "internal", trace: tr, parent: x, at: at, ms: 1})
			if callee == "stock" || callee == "price" && !bad {
				a.add(incidentSpan{svc: callee, name: "GET /" + callee, kind: "server", trace: tr, parent: x, at: at, ms: 6})
			}
		}
	})
	silent := a.serve()("silent_pct_before")
	wantCells(t, "new silence", silent[0], "GET /price localhost 0 100", "name", "callee", "silent_pct_before", "silent_pct_after")
	wantCells(t, "healthy", where(t, silent, "name", "GET /stock"), "0 0", "silent_pct_before", "silent_pct_after")
	wantCells(t, "never sent spans", where(t, silent, "name", "GET /db"), "100 100", "silent_pct_before", "silent_pct_after")
}

// audit reads each message in the sender's trace, without a link; mailer's
// first try always fails and its second works, until it stops.
func TestIncidentHelpConsumerStops(t *testing.T) {
	a := &incidentApp{t: t}
	a.requests(func(at time.Time, m, k int, bad bool) {
		tr := a.id(32)
		p := a.add(incidentSpan{svc: "orders", name: "send orders", kind: "producer", trace: tr, at: at, ms: 4})
		a.add(incidentSpan{svc: "audit", name: "process orders", kind: "consumer", trace: tr, parent: p, at: at.Add(time.Second), ms: 5})
		if !bad {
			for _, e := range []string{"busy", ""} {
				a.add(incidentSpan{svc: "mailer", name: "process orders", kind: "consumer", trace: a.id(32), at: at.Add(time.Second), ms: 5, err: e, link: [2]string{tr, p}})
			}
		}
	})
	sent := a.serve()("sent_before")
	const columns = "sent_before read_before failed_before sent_after read_after failed_after"
	wantCells(t, "the consumer that stopped", sent[0], "mailer 120 120 0 120 0 0", strings.Fields("consumer "+columns)...)
	wantCells(t, "the healthy one", where(t, sent, "consumer", "audit"), "120 120 0 120 120 0", strings.Fields(columns)...)
}

// Two services use one database, and only pay's calls to it turn slow: the
// database isn't the cause.
func TestIncidentHelpSharedDependency(t *testing.T) {
	a := &incidentApp{t: t}
	a.requests(func(at time.Time, m, k int, bad bool) {
		ms := 20.0
		if bad {
			ms = 1000
		}
		a.add(incidentSpan{svc: "pay", name: "SELECT stock", kind: "client", trace: a.id(32), at: at, ms: ms, to: "postgres"})
		a.add(incidentSpan{svc: "cart", name: "SELECT cart", kind: "client", trace: a.id(32), at: at, ms: 5, to: "postgres"})
	})
	callers := a.serve()("callers_p95_before")
	wantCells(t, "slow for one caller", callers[0], "shop pay SELECT stock 20 1000", "app_key", "caller", "name", "callers_p95_before", "callers_p95_after")
	wantCells(t, "fast for another", where(t, callers, "caller", "cart"), "5 5", "callers_p95_before", "callers_p95_after")
}

// The noise that a percentage ranks first: 45 operations, each called once in
// each period, whose one call after the start failed, slow and unanswered.
func (a *incidentApp) noise() {
	for i := range 45 {
		for _, bad := range []bool{false, true} {
			at, tr, ms, e := incidentStart.Add(10*time.Minute), a.id(32), 20.0, ""
			if bad {
				at, ms, e = at.Add(30*time.Minute), 9000, "boom"
			}
			p := a.add(incidentSpan{svc: "admin", name: fmt.Sprintf("GET /admin/%d", i), kind: "server", trace: tr, at: at, ms: ms, err: e})
			x := a.add(incidentSpan{svc: "admin", name: fmt.Sprintf("GET /tool/%d", i), kind: "client", trace: tr, parent: p, at: at, ms: 1, to: "tools"})
			if !bad {
				a.add(incidentSpan{svc: "tools", name: "GET /tool", kind: "server", trace: tr, parent: x, at: at, ms: 1})
			}
		}
	}
}

// Rare failures of a busy operation, a slowdown, and one that lost most of its
// calls each stay in sight beside the noise.
func TestIncidentHelpNoiseCompare(t *testing.T) {
	a := &incidentApp{t: t}
	a.noise()
	for i := range 6000 { // 3000 before, 3000 after
		at, ms, e := incidentStart.Add(time.Duration(i)*600*time.Millisecond), 50.0, ""
		if i >= 3000 {
			ms = 400
			if i%250 == 0 {
				e = "declined"
			}
		}
		a.add(incidentSpan{svc: "checkout", name: "POST /checkout", kind: "server", trace: a.id(32), at: at, ms: 50, err: e})
		if i%5 == 0 {
			a.add(incidentSpan{svc: "cart", name: "GET /cart", kind: "server", trace: a.id(32), at: at, ms: ms})
		}
		if i < 3000 && i%5 == 0 || i%500 == 0 {
			a.add(incidentSpan{svc: "feed", name: "GET /feed", kind: "server", trace: a.id(32), at: at, ms: 50})
		}
	}
	ops := a.serve()("err_pct_before")
	wantCells(t, "rare failures", ops[0], "checkout 0 0.4 12", "service", "err_pct_before", "err_pct_after", "extra_failures")
	wantCells(t, "slower", where(t, ops, "service", "cart"), "50 400 210", "p95_before", "p95_after", "extra_seconds")
	wantCells(t, "fewer calls", where(t, ops, "service", "feed"), "600 6", "n_before", "n_after")
}

// Failures that only follow the traffic are no change, and a new operation's
// failures are all extra.
func TestIncidentHelpMoreTraffic(t *testing.T) {
	a := &incidentApp{t: t}
	a.requests(func(at time.Time, m, k int, bad bool) {
		n := 1
		if bad {
			n = 3
		}
		for q := range n {
			e := ""
			if k == 0 {
				e = "404"
			}
			a.add(incidentSpan{svc: "web", name: "GET /", kind: "server", trace: a.id(32), at: at.Add(time.Duration(q) * time.Second), ms: 10, err: e})
		}
		if bad && k == 1 {
			a.add(incidentSpan{svc: "web", name: "GET /new", kind: "server", trace: a.id(32), at: at, ms: 10, err: "boom"})
		}
	})
	ops := a.serve()("err_pct_before")
	wantCells(t, "a new operation", ops[0], "GET /new 0 30 30", "name", "n_before", "n_after", "extra_failures")
	wantCells(t, "more traffic", where(t, ops, "name", "GET /"), "25 25 0", "err_pct_before", "err_pct_after", "extra_failures")
}

// Small operations whose change is total stay in sight beside busy ones that
// only drift: one that stopped, one that always fails now, and a new slow one.
func TestIncidentHelpSmallButTotal(t *testing.T) {
	a := &incidentApp{t: t}
	a.noise()
	before, after := incidentStart.Add(5*time.Minute), incidentStart.Add(35*time.Minute)
	add := func(name string, at time.Time, n, failed int, ms float64) {
		for i := range n {
			e := ""
			if i < failed {
				e = "boom"
			}
			a.add(incidentSpan{svc: "shop", name: name, kind: "server", trace: a.id(32), at: at.Add(time.Duration(i) * time.Second), ms: ms, err: e})
		}
	}
	for i := range 16 { // busy ones: a few calls fewer, a few failures more
		add(fmt.Sprintf("GET /busy/%d", i), before, 505, 25, 20)
		add(fmt.Sprintf("GET /busy/%d", i), after, 495, 32, 21)
	}
	add("POST /invoice", before, 8, 0, 20)
	add("POST /refund", before, 12, 0, 20)
	add("POST /refund", after, 12, 12, 20)
	add("GET /export", after, 10, 0, 30000)
	ops := a.serve()("err_pct_before")
	wantCells(t, "stopped", where(t, ops, "name", "POST /invoice"), "8 0", "n_before", "n_after")
	wantCells(t, "always fails", where(t, ops, "name", "POST /refund"), "0 100 12", "err_pct_before", "err_pct_after", "extra_failures")
	wantCells(t, "new and slow", where(t, ops, "name", "GET /export"), "0 10 30000", "n_before", "n_after", "p95_after")
	if len(ops) > 55 {
		t.Errorf("%d rows", len(ops))
	}
}

// The steps that follow the calls rank by what the change adds up to as well.
func TestIncidentHelpNoiseCalls(t *testing.T) {
	a := &incidentApp{t: t}
	a.noise()
	a.requests(func(at time.Time, m, k int, bad bool) {
		tr := a.id(32)
		// report's own work slows down, and one in two of its calls to stock
		// goes silent.
		ms := 100.0
		if bad {
			ms = 5000
		}
		p := a.add(incidentSpan{svc: "report", name: "GET /report", kind: "server", trace: tr, at: at, ms: ms})
		x := a.add(incidentSpan{svc: "report", name: "GET /stock", kind: "client", trace: tr, parent: p, at: at, ms: 5, to: "stock"})
		if !bad || k%2 == 0 {
			a.add(incidentSpan{svc: "stock", name: "GET /stock", kind: "server", trace: tr, parent: x, at: at, ms: 4})
		}
	})
	ask := a.serve()
	wantCells(t, "own time", ask("own_p95_before")[0], "report GET /report", "service", "name")
	wantCells(t, "new silence", ask("silent_pct_before")[0], "report stock 0 50", "caller", "callee", "silent_pct_before", "silent_pct_after")
}

// Text of the help that was read in the wrong encoding.
func TestHelpIsUTF8(t *testing.T) {
	for _, text := range append(helpTexts(), mcpUsage, mcpInstructions) {
		if strings.Contains(text, "\u00e2\u20ac") {
			t.Error("the help has garbled characters")
		}
	}
}
