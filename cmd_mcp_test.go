package main

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/url"
	"os/exec"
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
	if !slices.Equal(names, []string{"list_fields", "show_view"}) {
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

func TestWriteFields(t *testing.T) {
	var fields []schema.Field
	for range maxMCPFields + 3 {
		fields = append(fields, schema.Field{Path: "a", Type: schema.TInt, Count: 1})
	}
	fields = append(fields, schema.Field{Path: "x\u202ey\x1b", Type: schema.TString, Count: 9})
	var b strings.Builder
	writeFields(&b, fields, map[schema.Type][]string{schema.TInt: {"=", "<"}, schema.TString: {"in"}}, "")
	out := b.String()
	if !strings.Contains(out, "(name, type):\n  \"x\\u202ey\\x1b\", string\n") || !strings.Contains(out, "… and 4 more") || !strings.Contains(out, "  int: =* <\n") {
		t.Error(out)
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
