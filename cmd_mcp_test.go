package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/schema"
	"github.com/jimbeveridge/loghorn/internal/sock"
	"github.com/jimbeveridge/loghorn/internal/store"
	"github.com/jimbeveridge/loghorn/internal/testenv"
	"github.com/jimbeveridge/loghorn/internal/web"
)

// mcpClient is an AI client's session with the MCP server for cwd, and the
// URLs the server opened in a browser.
type mcpClient struct {
	*mcp.ClientSession
	opened *[]string
}

func newMCPClient(t *testing.T, cwd string) mcpClient {
	t.Helper()
	opened := &[]string{}
	old := openBrowser
	openBrowser = func(u string) error { *opened = append(*opened, u); return nil }
	t.Cleanup(func() { openBrowser = old })
	ct, st := mcp.NewInMemoryTransports()
	ctx := context.Background()
	ss, err := newMCPServer(cwd).Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ss.Close() })
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return mcpClient{cs, opened}
}

// call calls a tool and returns its text and whether it is an error.
func (c mcpClient) call(t *testing.T, name string, args map[string]any) (string, bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	res, err := c.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	var b strings.Builder
	for _, part := range res.Content {
		b.WriteString(part.(*mcp.TextContent).Text)
	}
	return b.String(), res.IsError
}

// serveStore answers as serve, on LOGHORN_SOCKET, over the records of files.
func serveStore(t *testing.T, files ...string) {
	t.Helper()
	testenv.SetHome(t, t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	st := store.New(store.ModeHistorical)
	if err := store.Preload(st, files, config.Input{}); err != nil {
		t.Fatal(err)
	}
	path := sockPath(t)
	ln, err := sock.Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: web.New(web.Options{Store: st, ConfigBase: t.TempDir(), Port: 4380})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { srv.Close() })
	t.Setenv("LOGHORN_SOCKET", path)
}

func TestMCPTools(t *testing.T) {
	c := newMCPClient(t, "")
	res, err := c.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
		if !strings.Contains(mcpUsage, "    "+tool.Name+" ") {
			t.Errorf("the help doesn't list %s", tool.Name)
		}
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"list_fields", "show_sql", "show_view"}) {
		t.Errorf("tools = %v", names)
	}
}

func TestMCPShowView(t *testing.T) {
	serveStore(t, "testdata/web/aggregate.jsonl")
	c := newMCPClient(t, nonGitDir(t))
	out, bad := c.call(t, "show_view", map[string]any{
		"view": "graph", "from": "all", "group_by": []string{"name"},
		"metrics": []map[string]any{{"op": "count"}, {"op": "p95", "field": "duration_ms"}},
		"plot":    map[string]any{"op": "p95", "field": "duration_ms"},
		"filters": []map[string]any{{"field": "name", "op": "=", "values": []string{"GET /orders", "auth check"}}},
	})
	if bad || !strings.Contains(out, " spans selected in every app. They are opening in a new browser tab.") || strings.HasPrefix(out, "0 ") || strings.Contains(out, "Note:") {
		t.Fatalf("show_view (error %v):\n%s", bad, out)
	}
	if len(*c.opened) != 1 || !strings.HasPrefix((*c.opened)[0], "http://127.0.0.1:4380/app/*?") || !strings.Contains(out, "URL: "+(*c.opened)[0]+"\n") {
		t.Fatalf("opened %q; answer:\n%s", *c.opened, out)
	}
	u, err := url.Parse((*c.opened)[0])
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query().Get("q")
	if v := u.Query().Get("view"); v != "graph" {
		t.Errorf("view = %q", v)
	}
	for _, want := range []string{`"aggregates":[{"field":"duration_ms","op":"p95"}]`, `"filters":[{"field":"name","op":"=","values":["GET /orders","auth check"]}]`} {
		if !strings.Contains(q, want) {
			t.Errorf("q lacks %s: %s", want, q)
		}
	}

	// What the server or the schema refuses comes back as a tool error, and
	// opens nothing.
	for _, tc := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"filters": []map[string]any{{"field": "duration_ms", "op": ">", "values": []string{"fast"}}}}, "duration_ms"},
		{map[string]any{"trace_ids": []string{"a1"}}, `view "trace"`},
		{map[string]any{"view": "pie"}, "pie"},
		{map[string]any{"filters": []map[string]any{{"field": "duration_ms", "op": ">", "values": []string{"1", "2"}}}}, "duration_ms"},
		{map[string]any{"filters": []map[string]any{{"field": "name", "op": "=", "values": []string{"a"}, "or": []any{}}}}, "or"},
		{map[string]any{"source": "otel"}, "otel"},
		{map[string]any{"app": "api-server", "env": "prod/nope"}, "it has "},
		{map[string]any{"env": "prod/nope"}, "env needs an app"},
		{map[string]any{"app": "*", "env": "prod/nope"}, "env needs an app"},
	} {
		if out, bad := c.call(t, "show_view", tc.args); !bad || !strings.Contains(out, tc.want) {
			t.Errorf("%v (error %v): %s", tc.args, bad, out)
		}
	}
	if len(*c.opened) != 1 {
		t.Errorf("a refused view opened %q", (*c.opened)[1:])
	}
	openBrowser = func(string) error { return errors.New("no display") }
	if out, bad := c.call(t, "show_view", map[string]any{"app": "api-server", "env": "*"}); bad || !strings.Contains(out, "Nothing shows them yet") || !strings.Contains(out, "no display") {
		t.Errorf("no browser (error %v): %s", bad, out)
	}
}

func TestMCPListFields(t *testing.T) {
	serveStore(t, "testdata/web/aggregate.jsonl")
	c := newMCPClient(t, nonGitDir(t))
	out, bad := c.call(t, "list_fields", nil)
	if bad || !strings.Contains(out, "api-server (") || !strings.Contains(out, "App: * (every app)") || !strings.Contains(out, "  duration_ms, ") || !strings.Contains(out, "string: =* !=* contains*") {
		t.Errorf("every app (error %v):\n%s", bad, out)
	}
	for _, want := range []string{
		"\nSQL columns of every record: seq, \"time\", app_key, env_key\n",
		"\n  duration_ms, int, sql: duration_ms\n",
		"\n  service.name, string, sql: \"service.name\" (fast)\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("list_fields lacks %q:\n%s", want, out)
		}
	}
	out, bad = c.call(t, "list_fields", map[string]any{"app": "api-server", "contains": "DURATION"})
	if bad || !strings.Contains(out, "App: api-server\n") || !strings.Contains(out, "Environments: ") || !strings.Contains(out, "duration_ms") || strings.Contains(out, "trace_id") {
		t.Errorf("one app (error %v):\n%s", bad, out)
	}
}

// TestMCPCheckout: with no app named, a view opens on the client's checkout.
func TestMCPCheckout(t *testing.T) {
	f := newFakeServe(t)
	f.env = "local/dev"
	t.Setenv("LOGHORN_SOCKET", f.path)
	m := mcpTools{cwd: namedRepo(t, "shop", "fix-bids")}
	c, err := dialServe()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		app, env string
		tests    bool
		wantApp  string
		want     string // the focus as JSON
	}{
		{"", "", false, "shop", `{"env":"local/dev","branch":"fix-bids"}`},
		{"shop", "", false, "shop", `{"env":"local/dev","branch":"fix-bids"}`},
		{"", "", true, "shop", `{"tests":true,"env":"local/dev","branch":"fix-bids"}`},
		{"", "gcp/staging", false, "shop", `{"env":"gcp/staging"}`},
		{"", "*", false, "shop", `{}`},
		{"other", "", false, "other", `null`},
		{"other", "", true, "other", `{"tests":true}`},
		{"*", "", false, "*", `null`},
	} {
		app, focus, note, err := m.scope(c, tc.app, tc.env, tc.tests)
		got := "null"
		if focus != nil {
			b, _ := focus.MarshalJSON()
			got = string(b)
		}
		if err != nil || app != tc.wantApp || got != tc.want || note != "" {
			t.Errorf("scope(%q, %q, %v) = %q, %s, %q, %v; want %q, %s", tc.app, tc.env, tc.tests, app, got, note, err, tc.wantApp, tc.want)
		}
	}
	f.step = "none"
	if _, _, note, _ := m.scope(c, "", "", false); !strings.Contains(note, "nothing is recorded from this checkout yet") {
		t.Errorf("note = %q", note)
	}
	// A serve from before 'loghorn mcp' has no /api/show.
	cl := newMCPClient(t, m.cwd)
	if out, bad := cl.call(t, "show_view", nil); !bad || !strings.Contains(out, "older than this command; restart it") {
		t.Errorf("old serve (error %v): %s", bad, out)
	}
}

// TestMCPShowSQL: the client gets the count and the column names, never a
// value, and a page that isn't open yet is opened by a one-time link.
func TestMCPShowSQL(t *testing.T) {
	serveStore(t, markerLog(t))
	c := newMCPClient(t, nonGitDir(t))
	out, bad := c.call(t, "show_sql", map[string]any{"title": "Who failed", "sql": "SELECT message, \"user\", count(*) AS n FROM logs GROUP BY ALL"})
	if bad || !strings.HasPrefix(out, "1 row, columns: message, user, n. They are opening in a new browser tab.") || strings.Contains(out, "MARKER") {
		t.Fatalf("show_sql (error %v):\n%s", bad, out)
	}
	if len(*c.opened) != 1 || !strings.HasPrefix((*c.opened)[0], "http://127.0.0.1:4380/?show=") {
		t.Errorf("opened %q", *c.opened)
	}
	_, link, _ := strings.Cut(out, "URL: ")
	u, err := url.Parse(strings.TrimSpace(link))
	if err != nil {
		t.Fatal(err)
	}
	if q := u.Query().Get("q"); u.Path != "/app" || u.Query().Get("view") != "sql" || !strings.Contains(q, `"title":"Who failed"`) {
		t.Errorf("URL %s", link)
	}
	if out, bad := c.call(t, "show_sql", map[string]any{"title": "Every number", "sql": "SELECT range AS i FROM range(5000)"}); bad || !strings.HasPrefix(out, "1000 rows (cut at the page's limit; the query has more), columns: i. ") {
		t.Errorf("a cut result (error %v): %s", bad, out)
	}

	opened := len(*c.opened)
	for _, tc := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"title": "x", "sql": "SELECT CAST(message AS INT) FROM logs"}, "loghorn query -sql"},
		{map[string]any{"title": "x", "sql": "DELETE FROM logs"}, ""},
		{map[string]any{"title": "x", "sql": "SELECT nope FROM logs"}, "nope"},
		{map[string]any{"title": "x", "sql": " "}, "empty"},
		{map[string]any{"sql": "SELECT 1"}, "title"},
		{map[string]any{"title": "x"}, "sql"},
	} {
		if out, bad := c.call(t, "show_sql", tc.args); !bad || !strings.Contains(out, tc.want) || strings.Contains(out, "MARKER") {
			t.Errorf("%v (error %v): %s", tc.args, bad, out)
		}
	}
	if len(*c.opened) != opened {
		t.Errorf("a refused query opened %q", (*c.opened)[opened:])
	}
	openBrowser = func(string) error { return errors.New("no display") }
	if out, bad := c.call(t, "show_sql", map[string]any{"title": "x", "sql": "SELECT 1"}); bad || !strings.Contains(out, "Nothing shows them yet") || !strings.Contains(out, "Apply") {
		t.Errorf("no browser (error %v): %s", bad, out)
	}
}

// TestMCPShowSQLChart: the chart goes with the view, and one that doesn't fit
// is refused in words a model can act on, which hold no record.
func TestMCPShowSQLChart(t *testing.T) {
	serveStore(t, markerLog(t))
	c := newMCPClient(t, nonGitDir(t))
	const byMessage = "SELECT message, count(*) AS n FROM logs GROUP BY message"
	bar := map[string]any{"type": "bar", "x": "message", "y": []string{"n"}}
	out, bad := c.call(t, "show_sql", map[string]any{"title": "Messages", "sql": byMessage, "chart": bar})
	if bad || !strings.HasPrefix(out, "1 row, drawn as a bar chart, columns: message, n. ") || strings.Contains(out, "MARKER") {
		t.Fatalf("show_sql (error %v):\n%s", bad, out)
	}
	_, link, _ := strings.Cut(out, "URL: ")
	if u, err := url.Parse(strings.TrimSpace(link)); err != nil || !strings.Contains(u.Query().Get("q"), `"chart":{"type":"bar","x":"message","y":["n"]}`) {
		t.Errorf("URL %s", link)
	}
	// The range reaches serve and the page, and the model learns of silence at its end.
	const perMinute = "SELECT TIMESTAMPTZ '2026-01-31 13:30:00Z' + to_minutes(range::INT) AS minute, 1 AS n FROM range(3)"
	line := map[string]any{"type": "line", "x": "minute", "y": []string{"n"}, "from": "2026-01-31T13:30:00Z", "to": "2026-01-31T14:30:00Z"}
	out, bad = c.call(t, "show_sql", map[string]any{"title": "Rate", "sql": perMinute, "chart": line})
	if _, link, _ := strings.Cut(out, "URL: "); bad || !strings.Contains(out, "nothing after the last") || !strings.Contains(link, "%22to%22:%222026-01-31T14:30:00Z%22") {
		t.Errorf("a range (error %v): %s", bad, out)
	}
	if out, bad := c.call(t, "show_sql", map[string]any{"title": "x", "sql": byMessage + " HAVING false", "chart": bar}); bad || !strings.HasPrefix(out, "0 rows, columns: ") {
		t.Errorf("no rows (error %v): %s", bad, out)
	}
	opened := len(*c.opened)
	for want, chart := range map[string]map[string]any{
		"use a bar chart":     {"type": "line", "x": "message", "y": []string{"n"}},
		`no column "minute"`:  {"type": "line", "x": "minute", "y": []string{"n"}},
		"needs y":             {"type": "bar", "x": "message"},
		"type":                {"type": "pie"},
		"label, start or end": {"type": "bar", "x": "message", "y": []string{"n"}, "end": "n"},
	} {
		if out, bad := c.call(t, "show_sql", map[string]any{"title": "x", "sql": byMessage, "chart": chart}); !bad || !strings.Contains(out, want) || strings.Contains(out, "MARKER") {
			t.Errorf("%v (error %v): %s", chart, bad, out)
		}
	}
	if len(*c.opened) != opened {
		t.Errorf("a refused chart opened %q", (*c.opened)[opened:])
	}
}

// markerLog is a log whose every value holds MARKER.
func markerLog(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "marker.log")
	line := `{"time":"2026-11-17T17:00:01Z","severity":"ERROR","message":"MARKER charge failed","user":"MARKER","service":{"name":"api"}}` + "\n"
	if err := os.WriteFile(path, []byte(strings.Repeat(line, 3)), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestMCPShowSQLOldServe: a serve that shows views but not SQL ones refuses
// the view in words of its own; the client is told to restart it.
func TestMCPShowSQLOldServe(t *testing.T) {
	path := sockPath(t)
	ln, err := sock.Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/session", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(sock.Session{PID: 1, Port: 4380})
	})
	mux.HandleFunc("POST /api/show", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"unknown view \"sql\""}`))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"not found"}`))
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { srv.Close() })
	t.Setenv("LOGHORN_SOCKET", path)
	out, bad := newMCPClient(t, nonGitDir(t)).call(t, "show_sql", map[string]any{"title": "x", "sql": "SELECT 1"})
	if !bad || !strings.Contains(out, "older than this command; restart it") {
		t.Errorf("error %v: %s", bad, out)
	}
}

func TestWriteFields(t *testing.T) {
	var fields []schema.Field
	for range maxMCPFields + 3 {
		fields = append(fields, schema.Field{Path: "a", Type: schema.TInt, Count: 1})
	}
	fields = append(fields, schema.Field{Path: "x\u202ey\x1b", Type: schema.TString, Count: 9})
	var b strings.Builder
	writeFields(&b, fields, map[schema.Type][]string{schema.TInt: {"=", "<"}, schema.TString: {"in"}}, "", nil)
	out := b.String()
	if !strings.Contains(out, "(name, type):\n  \"x\\u202ey\\x1b\", string\n") || !strings.Contains(out, "… and 4 more") || !strings.Contains(out, "  int: =* <\n") {
		t.Error(out)
	}
}

// TestSQLNameOf: a field whose name another column takes has no column.
func TestSQLNameOf(t *testing.T) {
	cols := sqlColumns{`"user"`: false, `duration_ms`: true, `"seq"`: true, `a`: false}
	for path, want := range map[string]string{
		"duration_ms": "sql: duration_ms (fast)",
		"user":        `sql: "user"`,
		"A":           "no column", // DuckDB would read a
		"seq":         "no column", // the model's own
		"gone":        "no column",
	} {
		if got := cols.of(path); got != want {
			t.Errorf("%s: %q, want %q", path, got, want)
		}
	}
}

// TestMCPStdio runs the binary as a client does: with serve down a call
// fails with what to do, stdout carries only the protocol, and the process
// ends with its client.
func TestMCPStdio(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := loghornCmd(t, ctx, t.TempDir(), "mcp")
	cmd.Env = append(cmd.Env, "CLAUDECODE=1") // an agent starts it
	var errb bytes.Buffer
	cmd.Stderr = &errb
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatalf("%v; stderr %q", err, errb.String())
	}
	out, bad := mcpClient{ClientSession: cs}.call(t, "show_view", nil)
	if !bad || !strings.Contains(out, "loghorn serve") {
		t.Errorf("serve down (error %v): %s", bad, out)
	}
	var ee *exec.ExitError
	if err := cs.Close(); errors.As(err, &ee) || errb.Len() > 0 {
		t.Errorf("close: %v; stderr %q", err, errb.String())
	}
}

// The model is sent to the method for a why question, and told what reading
// records means: the tools themselves return none.
func TestMCPInstructionsInvestigate(t *testing.T) {
	for _, want := range []string{"'loghorn help query incident'", "in a shell", "go to your provider", "Without a shell"} {
		if !strings.Contains(mcpInstructions, want) {
			t.Errorf("the instructions lack %q", want)
		}
	}
}
