package store

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/favorites"
	"github.com/jimbeveridge/loghorn/internal/query"
	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/schema"
)

// favSQL runs q over s's model with favs.
func favSQL(t *testing.T, s *Store, q string, favs []SQLFavorite) SQLResult {
	t.Helper()
	res, err := s.SQL(context.Background(), q, 1000, favs, SQLOptions{})
	if err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return res
}

func eqFilter(field, v string) query.Filter {
	return query.Filter{Field: field, Op: "=", Values: []string{v}}
}

// whereOf is the where_sql of favorite id, "<NULL>" when it is NULL; the
// test fails when the row is missing.
func whereOf(t *testing.T, s *Store, favs []SQLFavorite, id string) string {
	t.Helper()
	res := favSQL(t, s, `SELECT where_sql FROM loghorn.favorites WHERE id = '`+strings.ReplaceAll(id, "'", "''")+`'`, favs)
	if len(res.Rows) != 1 {
		t.Fatalf("favorite %q: %d rows", id, len(res.Rows))
	}
	if res.Rows[0][0] == nil {
		return "<NULL>"
	}
	return res.Rows[0][0].(string)
}

// rowsText is fmt.Sprint(rows) with JSON cells as text: before Go 1.27
// json.RawMessage prints as bytes.
func rowsText(rows [][]any) string {
	out := make([][]any, len(rows))
	for i, r := range rows {
		out[i] = make([]any, len(r))
		for j, v := range r {
			if m, ok := v.(json.RawMessage); ok {
				v = string(m)
			}
			out[i][j] = v
		}
	}
	return fmt.Sprint(out)
}

func TestFavoritesTable(t *testing.T) {
	s := sqlStore(t, 2)
	favs := []SQLFavorite{
		{ID: "errs", Name: "Errors", Scope: "global", URL: "/?fav=global:errs",
			Query: query.Query{Source: record.SourceLog, Range: query.Range{From: "1h", To: "now"}, Columns: []string{"message", "code"},
				Filters: []query.Filter{eqFilter("severity_text", "ERROR")}}},
		{ID: "slow", Name: "Slow", Scope: "app", App: "shop-api",
			Query: query.Query{Source: record.SourceOtel, Range: query.Range{From: "this-run"}}},
	}
	res := favSQL(t, s, `SELECT * FROM loghorn.favorites ORDER BY id`, favs)
	want := "id,name,description,scope,app_key,source,where_sql,range_from,range_to,columns,url"
	if got := strings.Join(res.Columns, ","); got != want {
		t.Fatalf("columns %s\nwant    %s", got, want)
	}
	got := rowsText(res.Rows)
	wantRows := `[[errs Errors <nil> global <nil> logs "severity_text" = 'ERROR' 1h now ["message","code"] /?fav=global:errs] [slow Slow <nil> app shop-api spans TRUE all now <nil> <nil>]]`
	if got != wantRows {
		t.Fatalf("rows %s\nwant %s", got, wantRows)
	}
	res = favSQL(t, s, `SELECT DISTINCT typeof(columns) FROM loghorn.favorites`, favs)
	if got := fmt.Sprint(res.Rows); got != "[[VARCHAR[]]]" {
		t.Fatalf("columns type %s", got)
	}
	// Rows keep the order given.
	res = favSQL(t, s, `SELECT id FROM loghorn.favorites`, []SQLFavorite{favs[1], favs[0]})
	if got := fmt.Sprint(res.Rows); got != "[[slow] [errs]]" {
		t.Fatalf("order %s", got)
	}
	// No favorites: an empty view of the same columns.
	res = favSQL(t, s, `SELECT * FROM loghorn.favorites`, nil)
	if strings.Join(res.Columns, ",") != want || len(res.Rows) != 0 {
		t.Fatalf("empty: %v %v", res.Columns, res.Rows)
	}
}

func TestFavoritesQuoting(t *testing.T) {
	s := sqlStore(t, 3)
	var warned []string
	s.warn = func(m string) { warned = append(warned, m) }
	name := `it's "x" -- ; */`
	desc := "back\\slash\nnext line"
	val := `a'); DROP VIEW logs; --`
	search := `%_'\`
	favs := []SQLFavorite{
		{ID: "q", Name: name, Description: desc, Scope: "global",
			Query: query.Query{Search: search, Filters: []query.Filter{eqFilter("message", val)}}},
		{ID: "nul", Name: "bad\x00name", Scope: "global"},
		{ID: "nulfield", Name: "f", Scope: "global", Query: query.Query{Filters: []query.Filter{{Field: "a\x00b", Op: "not-empty"}}}},
		{ID: "nulcol", Name: "c", Scope: "global", Query: query.Query{Source: record.SourceOtel, Columns: []string{"x\x00"}}},
		{ID: "utf8", Name: "u", Scope: "global", Query: query.Query{Filters: []query.Filter{{Field: "b\xff", Op: "=", Values: []string{"v"}}}}},
		{ID: "ok", Name: "fine", Scope: "global"},
	}
	for range 2 {
		res := favSQL(t, s, `SELECT id, name, description, where_sql FROM loghorn.favorites ORDER BY id`, favs)
		if len(res.Rows) != 2 || res.Rows[0][0] != "ok" || res.Rows[1][0] != "q" {
			t.Fatalf("rows %v", res.Rows)
		}
		r := res.Rows[1]
		if r[1] != name || r[2] != desc {
			t.Errorf("name %q description %q", r[1], r[2])
		}
		w := r[3].(string)
		want := `raw ILIKE '%\%\_''\\%' ESCAPE '\' AND "message" = 'a''); DROP VIEW logs; --'`
		if w != want {
			t.Errorf("where_sql %s\nwant      %s", w, want)
		}
		if n := favSQL(t, s, `SELECT count(*) FROM logs WHERE `+w, favs).Rows[0][0]; n != int64(0) {
			t.Errorf("count %v", n)
		}
		if n := favSQL(t, s, `SELECT count(*) FROM logs`, favs).Rows[0][0]; n != int64(3) {
			t.Errorf("logs count %v", n)
		}
	}
	if len(warned) != 4 {
		t.Errorf("warnings %q, want one each for nul, nulfield, nulcol and utf8", warned)
	}
}

func TestFavoritesBadFilter(t *testing.T) {
	s := sqlStore(t, 2)
	favs := []SQLFavorite{
		{ID: "a", Name: "A", Scope: "global", Query: query.Query{Filters: []query.Filter{eqFilter("code", "200")}}},
		{ID: "host", Name: "Host", Scope: "global", Query: query.Query{Filters: []query.Filter{eqFilter("host.name", "x")}}},
		{ID: "z", Name: "Z", Scope: "global", Query: query.Query{Filters: []query.Filter{{Field: "message", Op: ">", Values: []string{"m"}}}}},
		{ID: "b", Name: "B", Scope: "global", Query: query.Query{Search: "m1"}},
	}
	for id, want := range map[string]string{"a": `"code" = 200`, "host": "<NULL>", "z": "<NULL>", "b": `raw ILIKE '%m1%' ESCAPE '\'`} {
		if got := whereOf(t, s, favs, id); got != want {
			t.Errorf("%s: where_sql %s, want %s", id, got, want)
		}
	}
}

func TestWhereSQLAbsentField(t *testing.T) {
	s := New(ModeLive)
	at := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	s.Add(span(t, "1", "1", "", "GET /", "shop-api", at), time.Time{})
	s.Flush()
	favs := []SQLFavorite{{ID: "db", Name: "DB", Scope: "global", Query: query.Query{Source: record.SourceOtel,
		Filters: []query.Filter{{Field: "db.system.name", Op: "not-empty"}}}}}
	w := whereOf(t, s, favs, "db")
	if w == "<NULL>" {
		t.Fatal("where_sql is NULL")
	}
	if n := favSQL(t, s, `SELECT count(*) FROM spans WHERE `+w, favs).Rows[0][0]; n != int64(0) {
		t.Fatalf("count %v", n)
	}
}

// parityStore holds spans of every kind and shape the built-ins select, and
// logs with errors and stack traces.
func parityStore(t *testing.T) *Store {
	t.Helper()
	s := New(ModeLive)
	at := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	spans := []string{
		`"kind":"server","attributes":{"http.request.method":"GET","http.route":"/cart"}`,
		`"kind":"server","attributes":{"http.method":"POST"}`,
		`"kind":"server"`,
		`"kind":"client","attributes":{"http.request.method":"GET"}`,
		`"kind":"client","attributes":{"http.method":"GET"}`,
		`"kind":"client","attributes":{"db.system.name":"postgresql"}`,
		`"kind":"client","attributes":{"db.system":"mysql"}`,
		`"kind":"client","attributes":{"rpc.system":"grpc"}`,
		`"kind":"client","attributes":{"http.request.method":"POST","gen_ai.operation.name":"chat"}`,
		`"kind":"client","attributes":{"gen_ai.system":"openai"}`,
		`"kind":"internal"`,
		`"kind":"producer","attributes":{"messaging.system":"kafka"}`,
		`"kind":"consumer","attributes":{"messaging.system.name":"rabbitmq"}`,
		`"kind":"server","attributes":{"rpc.system.name":"grpc"}`,
		`"kind":"internal","status":"error","status_message":"boom"`,
		`"kind":"internal","events":[{"name":"exception","attributes":{"exception.stacktrace":"panic: boom\n\tat x"}}]`,
		`"kind":"internal","events":[{"name":"note","attributes":{"text":"fine"}}]`,
		`"kind":"client","status":"error","attributes":{"exception.message":"nope","exception.stacktrace":"Error\n    at f (x.js:1)"}`,
	}
	for i, extra := range spans {
		t0 := at.Add(time.Duration(i) * time.Second)
		line := fmt.Sprintf(`{"trace_id":"%032d","span_id":"%016d","parent_span_id":"","name":"op%d","start":%q,"end":%q,"duration_ms":1,"service.name":"shop-api",%s}`,
			i+1, i+1, i, t0.Format(time.RFC3339Nano), t0.Add(time.Millisecond).Format(time.RFC3339Nano), extra)
		r, ok := record.NormalizeSpan([]byte(line))
		if !ok {
			t.Fatalf("bad span %s", line)
		}
		s.Add(r, time.Time{})
	}
	logs := []string{
		`"severity":"INFO","message":"hello"`,
		`"severity":"ERROR","message":"failed"`,
		`"severity":"CRITICAL","message":"worse"`,
		`"severity":"WARNING","message":"meh"`,
		`"severity":"INFO","message":"starting worker\npanic: boom"`,
		`"severity":"INFO","message":"starting\n\tat com.x.Y"`,
		`"severity":"INFO","message":"with a stack","stack":"at f (x.js:1)"`,
		`"severity":"INFO","message":"with a trace","exception":{"stacktrace":"Traceback"}`,
		`"severity":"INFO","message":"panic: in the middle of a line"`,
		`"severity":" error ","message":"padded"`,
	}
	for i, extra := range logs {
		line := fmt.Sprintf(`{"time":"2026-11-17T13:00:%02d.000Z","labels":{"schema":"app"},"service":{"name":"mail-worker"},%s}`, i, extra)
		s.Add(logRecord(t, line), time.Time{})
	}
	s.Flush()
	return s
}

// pageIDs is the ids Store.Query returns for q under app, over all time.
func pageIDs(t *testing.T, s *Store, app string, q query.Query) []int64 {
	t.Helper()
	src := record.SourceLog
	if q.Source == record.SourceOtel {
		src = record.SourceOtel
	}
	sch, err := s.Schema(app, src)
	if err != nil {
		t.Fatal(err)
	}
	q.App, q.Range, q.Limit = app, query.Range{From: "all"}, query.MaxLimit
	res, err := s.Query(context.Background(), schema.Effective(sch, nil), q, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for _, r := range res.Rows {
		ids = append(ids, int64(r.Seq))
	}
	slices.Sort(ids)
	return ids
}

// sqlIDs is the seq of the rows q selects, sorted.
func sqlIDs(t *testing.T, s *Store, q string, favs []SQLFavorite) []int64 {
	t.Helper()
	var ids []int64
	for _, r := range favSQL(t, s, q, favs).Rows {
		ids = append(ids, r[0].(int64))
	}
	slices.Sort(ids)
	return ids
}

func TestBuiltinsWhereSQLParity(t *testing.T) {
	s := parityStore(t)
	var favs []SQLFavorite
	for _, b := range favorites.Builtins() {
		favs = append(favs, SQLFavorite{ID: b.ID, Name: b.Name, Description: b.Description, Scope: "global", Query: b.Query})
	}
	nonEmpty := 0
	for _, b := range favorites.Builtins() {
		t.Run(b.ID, func(t *testing.T) {
			w := whereOf(t, s, favs, b.ID)
			if w == "<NULL>" {
				t.Fatal("where_sql is NULL")
			}
			table := "logs"
			if b.Query.Source == record.SourceOtel {
				table = "spans"
			}
			got := sqlIDs(t, s, `SELECT seq FROM `+table+` WHERE `+w+` ORDER BY seq`, favs)
			// The page's rows of a table built-in are its samples' rows.
			q := b.Query
			q.View, q.GroupBy, q.Aggregates, q.Order = "", nil, nil, nil
			want := pageIDs(t, s, "*", q)
			if !slices.Equal(got, want) {
				t.Fatalf("where_sql %s\nSQL ids  %v\npage ids %v", w, got, want)
			}
			if len(want) > 0 {
				nonEmpty++
			}
		})
	}
	// The fixture is meant to give every built-in something to select.
	if nonEmpty != len(favs) {
		t.Errorf("%d of %d built-ins select rows", nonEmpty, len(favs))
	}
}

// TestSpanStackDumpsBothForms: Stack dumps selects a span whose stack trace
// is on an exception event and one whose stack trace is a span attribute
// (as some exporters write it), and nothing else.
func TestSpanStackDumpsBothForms(t *testing.T) {
	s := parityStore(t)
	for _, b := range favorites.Builtins() {
		if b.ID != "span_stack_dumps" {
			continue
		}
		if got := pageIDs(t, s, "*", b.Query); len(got) != 2 {
			t.Errorf("span_stack_dumps selects %v, want 2 spans", got)
		}
		return
	}
	t.Fatal("span_stack_dumps missing")
}

func TestWhereSQLWidenedField(t *testing.T) {
	s := New(ModeLive)
	for i, l := range []string{
		`"service":{"name":"shop-api"},"retries":3`,
		`"service":{"name":"shop-api"},"retries":4`,
		`"service":{"name":"mail-worker"},"retries":"three"`,
		`"service":{"name":"mail-worker"},"retries":"3"`,
	} {
		s.Add(logRecord(t, fmt.Sprintf(`{"time":"2026-11-17T13:00:%02d.000Z","severity":"INFO","message":"m%d","labels":{"schema":"app"},%s}`, i, i, l)), time.Time{})
	}
	s.Flush()
	q := query.Query{Source: record.SourceLog, Filters: []query.Filter{eqFilter("retries", "3")}}
	favs := []SQLFavorite{{ID: "r", Name: "R", Scope: "app", App: "shop-api", Query: q}}
	w := whereOf(t, s, favs, "r")
	if w == "<NULL>" {
		return
	}
	got := sqlIDs(t, s, `SELECT seq FROM logs WHERE app_key = 'shop-api' AND `+w, favs)
	if want := pageIDs(t, s, "shop-api", q); !slices.Equal(got, want) {
		t.Fatalf("where_sql %s\nSQL ids  %v\npage ids %v", w, got, want)
	}
}

// viewStore holds three spans of shop-api, one a second from viewAt:
// /cart in 100 ms, /cart in 900 ms and /pay in 700 ms; and two log lines.
func viewStore(t *testing.T) *Store {
	t.Helper()
	s := sqlStore(t, 2)
	for i, sp := range []struct {
		route string
		ms    int
	}{{"/cart", 100}, {"/cart", 900}, {"/pay", 700}} {
		t0 := viewAt.Add(time.Duration(i) * time.Second)
		line := fmt.Sprintf(`{"trace_id":"%032d","span_id":"%016d","parent_span_id":"","name":"op%d","kind":"server","start":%q,"end":%q,"duration_ms":%d,"service.name":"shop-api","attributes":{"http.route":%q}}`,
			i+1, i+1, i, t0.Format(time.RFC3339Nano), t0.Add(time.Duration(sp.ms)*time.Millisecond).Format(time.RFC3339Nano), sp.ms, sp.route)
		r, ok := record.NormalizeSpan([]byte(line))
		if !ok {
			t.Fatalf("bad span %s", line)
		}
		s.Add(r, time.Time{})
	}
	s.Flush()
	return s
}

var viewAt = time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)

func slowCart() SQLFavorite {
	return SQLFavorite{ID: "slow_cart", Name: "Slow cart", Scope: "global", Query: query.Query{
		Source: record.SourceOtel, Columns: []string{"http.route", "duration_ms"},
		Filters: []query.Filter{{Field: "duration_ms", Op: ">", Values: []string{"500"}}}}}
}

// sqlErr is the error s.SQL gives q, failing the test when there is none.
func sqlErr(t *testing.T, s *Store, q string, favs []SQLFavorite) error {
	t.Helper()
	_, err := s.SQL(context.Background(), q, 10, favs, SQLOptions{})
	if err == nil {
		t.Fatalf("%s: no error", q)
	}
	return err
}

func TestFavoriteView(t *testing.T) {
	s := viewStore(t)
	favs := []SQLFavorite{
		slowCart(),
		{ID: "app_cols", Name: "a", Scope: "app", App: "shop-api", Query: query.Query{Source: record.SourceOtel, Columns: []string{"http.route"}}},
		{ID: "no_cols", Name: "n", Scope: "global", Query: query.Query{Source: record.SourceOtel}},
	}
	res := favSQL(t, s, `SELECT * FROM favorites.slow_cart ORDER BY seq`, favs)
	if got := strings.Join(res.Columns, ","); got != "seq,time,app_key,service.instance.id,http.route,duration_ms" {
		t.Fatalf("columns %s", got)
	}
	if len(res.Rows) != 2 || res.Rows[0][4] != "/cart" || res.Rows[1][4] != "/pay" || fmt.Sprint(res.Rows[0][5], res.Rows[1][5]) != "900 700" {
		t.Fatalf("rows %v", res.Rows)
	}
	res = favSQL(t, s, `SELECT "http.route" FROM favorites.slow_cart WHERE "time" >= TIMESTAMPTZ '2026-11-17 12:00:02Z'`, favs)
	if fmt.Sprint(res.Rows) != "[[/pay]]" {
		t.Fatalf("narrowed by time: %v", res.Rows)
	}
	for _, id := range []string{"app_cols", "no_cols"} {
		if err := sqlErr(t, s, `SELECT * FROM favorites.`+id, favs); !strings.Contains(err.Error(), id) {
			t.Errorf("favorites.%s: %v", id, err)
		}
	}
}

// TestFavoriteViewOfLiveQuery: a favorite saved from the Live view has a SQL
// view like any other.
func TestFavoriteViewOfLiveQuery(t *testing.T) {
	s := viewStore(t)
	favs := []SQLFavorite{{ID: "live_logs", Name: "l", Scope: "global", Query: query.Query{View: "live", Columns: []string{"message"}}}}
	if got := fmt.Sprint(favSQL(t, s, `SELECT count(*) FROM favorites.live_logs`, favs).Rows); got != "[[2]]" {
		t.Fatalf("count %s", got)
	}
}

func TestFavoriteViewKeywordID(t *testing.T) {
	s := viewStore(t)
	favs := []SQLFavorite{{ID: "select", Name: "s", Scope: "global", Query: query.Query{Columns: []string{"message"}}}}
	if got := fmt.Sprint(favSQL(t, s, `SELECT count(*) FROM favorites."select"`, favs).Rows); got != "[[2]]" {
		t.Fatalf("count %s", got)
	}
}

func TestFavoriteViewAbsentColumn(t *testing.T) {
	s := viewStore(t)
	favs := []SQLFavorite{{ID: "carts", Name: "c", Scope: "global", Query: query.Query{Columns: []string{"cart.size"}}}}
	res := favSQL(t, s, `SELECT count(*), count("cart.size") FROM favorites.carts`, favs)
	if got := fmt.Sprint(res.Rows); got != "[[2 0]]" {
		t.Fatalf("count, count(cart.size) = %s", got)
	}
}

func TestFavoriteViewSkipsBadFavorite(t *testing.T) {
	s := viewStore(t)
	favs := []SQLFavorite{
		{ID: "bad", Name: "b", Scope: "global", Query: query.Query{Columns: []string{"message"}, Filters: []query.Filter{eqFilter("host.name", "x")}}},
		slowCart(),
	}
	res := favSQL(t, s, `SELECT name FROM loghorn.tables WHERE name LIKE 'favorites.%' ORDER BY name`, favs)
	if got := fmt.Sprint(res.Rows); got != "[[favorites.slow_cart]]" {
		t.Fatalf("favorite views %s", got)
	}
	if got := fmt.Sprint(favSQL(t, s, `SELECT id, where_sql IS NULL FROM loghorn.favorites ORDER BY id`, favs).Rows); got != "[[bad true] [slow_cart false]]" {
		t.Fatalf("loghorn.favorites %s", got)
	}
}

func TestFavoriteViewBodyChecked(t *testing.T) {
	s := viewStore(t)
	var warned []string
	kept := keepReadOnly(context.Background(), s.e.DB(), map[string]string{
		"ok":  "SELECT seq FROM memory.main.logs",
		"bad": "SELECT * FROM read_text('x')",
	}, func(m string) { warned = append(warned, m) })
	if len(kept) != 1 || kept["ok"] != "SELECT seq FROM memory.main.logs" {
		t.Fatalf("kept %v", kept)
	}
	if len(warned) != 1 || !strings.Contains(warned[0], `"bad"`) {
		t.Fatalf("warnings %q", warned)
	}
}

// TestTablesListsModel pins every name loghorn.tables lists: a new view of
// memory.loghorn or memory.favorites must be added here, in byte order
// (loghorn.* sorts before logs).
func TestTablesListsModel(t *testing.T) {
	s := viewStore(t)
	favs := []SQLFavorite{
		slowCart(),
		{ID: "select", Name: "s", Scope: "global", Query: query.Query{Columns: []string{"message"}}},
	}
	res := favSQL(t, s, `SELECT name FROM loghorn.tables ORDER BY name`, favs)
	want := `[[favorites."select"] [favorites.slow_cart] [loghorn."columns"] [loghorn.favorites] [loghorn.fields] [loghorn.flaky_tests] [loghorn.instances] [loghorn.test_cases] [loghorn.test_regressions] [logs] [spans]]`
	if got := fmt.Sprint(res.Rows); got != want {
		t.Fatalf("names %s\nwant  %s", got, want)
	}
	res = favSQL(t, s, `SELECT columns FROM loghorn.tables WHERE name = 'favorites.slow_cart'`, favs)
	if got := fmt.Sprint(res.Rows); got != `[[seq BIGINT, "time" TIMESTAMPTZ, app_key VARCHAR, "service.instance.id" VARCHAR, "http.route" VARCHAR, duration_ms BIGINT]]` {
		t.Fatalf("columns %s", got)
	}
}

// A built-in with pinned columns is a view of those columns, both OTel names
// included (the absent-drop rule has no SQL form); a fully adaptive one is
// not a view.
func TestBuiltinFavoriteViews(t *testing.T) {
	s := viewStore(t)
	var favs []SQLFavorite
	var pins []string
	for _, b := range favorites.Builtins() {
		favs = append(favs, SQLFavorite{ID: b.ID, Name: b.Name, Scope: "global", Query: b.Query})
		if b.ID == "server_http" {
			pins = b.Query.Columns
		}
	}
	res := favSQL(t, s, `SELECT * FROM favorites.server_http`, favs)
	for _, p := range pins {
		if p != "timestamp" && !slices.Contains(res.Columns, p) {
			t.Errorf("favorites.server_http lacks pinned %s: %v", p, res.Columns)
		}
	}
	for _, p := range []string{"http.method", "http.request.method"} {
		if !slices.Contains(res.Columns, p) {
			t.Errorf("favorites.server_http lacks %s: %v", p, res.Columns)
		}
	}
	if err := sqlErr(t, s, `SELECT * FROM favorites.kind_server`, favs); !strings.Contains(err.Error(), "kind_server") {
		t.Errorf("favorites.kind_server: %v", err)
	}
}

// TestRunsFavoriteSkipped: a global favorite of the old runs source with
// saved columns gets no row in loghorn.favorites and no view; the others
// keep theirs.
func TestRunsFavoriteSkipped(t *testing.T) {
	s := sqlStore(t, 2)
	favs := []SQLFavorite{
		{ID: "main-runs", Name: "Main runs", Scope: "global",
			Query: query.Query{Source: "runs", Columns: []string{"key", "branch"}, Filters: []query.Filter{eqFilter("branch", "main")}}},
		{ID: "errs", Name: "Errors", Scope: "global",
			Query: query.Query{Source: record.SourceLog, Columns: []string{"message"}, Filters: []query.Filter{eqFilter("severity_text", "ERROR")}}},
	}
	if got := fmt.Sprint(favSQL(t, s, `SELECT id FROM loghorn.favorites`, favs).Rows); got != "[[errs]]" {
		t.Errorf("loghorn.favorites %s", got)
	}
	if got := fmt.Sprint(favSQL(t, s, `SELECT name FROM loghorn.tables WHERE name LIKE 'favorites.%' ORDER BY name`, favs).Rows); got != "[[favorites.errs]]" {
		t.Errorf("views %s", got)
	}
}
