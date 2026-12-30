package query

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/schema"
)

// sqlSchema has one field of every type, sorted by path as Schema needs.
var sqlSchema = schema.Schema{Fields: []schema.Field{
	{Path: "a\"b", Type: schema.TString},
	{Path: "at", Type: schema.TTimestamp},
	{Path: "body", Type: schema.TJSON},
	{Path: "code", Type: schema.TInt},
	{Path: "duration_ms", Type: schema.TFloat},
	{Path: "latency", Type: schema.TDuration},
	{Path: "message", Type: schema.TString},
	{Path: "ok", Type: schema.TBool},
	{Path: "ratio", Type: schema.TFloat},
	{Path: "time", Type: schema.TString},
}}

// samplesRes is a run result whose columns the SQL selects.
func samplesRes(paths ...string) *Result {
	r := &Result{View: "samples"}
	for _, p := range paths {
		r.Columns = append(r.Columns, Column{Path: p})
	}
	return r
}

// toSQLBody runs ToSQL and returns what follows the header.
func toSQLBody(t *testing.T, q Query, r *Result) string {
	t.Helper()
	got, err := ToSQL(q, sqlSchema, r)
	if err != nil {
		t.Fatalf("ToSQL: %v", err)
	}
	if !strings.HasPrefix(got, SQLHeader) {
		t.Fatalf("no header:\n%s", got)
	}
	return strings.TrimPrefix(got, SQLHeader)
}

// pageReadsOldestFirst is the comment line on logs with no sort chosen.
const pageReadsOldestFirst = "-- The page shows these rows oldest first.\n"

// LogPageLimit and the page's LOG_LIMIT are one number.
func TestLogPageLimitMatchesPage(t *testing.T) {
	b, err := os.ReadFile("../web/static/reading.js")
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("\nexport const LOG_LIMIT = %d;", LogPageLimit)
	if !strings.Contains(strings.ReplaceAll(string(b), "\r\n", "\n"), want) {
		t.Errorf("reading.js has no line %q", want[1:])
	}
}

func TestToSQLHeader(t *testing.T) {
	got, err := ToSQL(Query{}, sqlSchema, samplesRes("message"))
	if err != nil {
		t.Fatal(err)
	}
	// The header is paid for in every answer: one line, naming the help topic.
	if strings.Count(SQLHeader, "\n") != 1 || !strings.Contains(SQLHeader, "'loghorn help query sql'") {
		t.Errorf("header = %q; want one line that names the help topic", SQLHeader)
	}
	want := SQLHeader + pageReadsOldestFirst + `SELECT "message"
FROM logs
WHERE test = false
ORDER BY time DESC NULLS LAST, seq DESC
LIMIT 2500;
`
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

func TestToSQLSamples(t *testing.T) {
	cases := []struct {
		name string
		q    Query
		r    *Result
		want string
	}{
		{"app", Query{App: "api"}, samplesRes("message", "code"),
			pageReadsOldestFirst + `SELECT "message", "code"
FROM logs
WHERE
  app_key = 'api'
  AND test = false
ORDER BY time DESC NULLS LAST, seq DESC
LIMIT 2500;
`},
		{"all apps", Query{App: "*"}, samplesRes("message"),
			pageReadsOldestFirst + `SELECT "message"
FROM logs
WHERE test = false
ORDER BY time DESC NULLS LAST, seq DESC
LIMIT 2500;
`},
		{"spans all kinds", Query{Source: "otel"}, samplesRes("duration_ms"),
			`SELECT "duration_ms"
FROM spans
WHERE test = false
ORDER BY time DESC NULLS LAST, seq DESC
LIMIT 100;
`},
		{"no columns", Query{Source: "otel"}, samplesRes(),
			`SELECT *
FROM spans
WHERE test = false
ORDER BY time DESC NULLS LAST, seq DESC
LIMIT 100;
`},
		{"query columns without result", Query{Columns: []string{"ok"}}, nil,
			pageReadsOldestFirst + `SELECT "ok"
FROM logs
WHERE test = false
ORDER BY time DESC NULLS LAST, seq DESC
LIMIT 2500;
`},
		{"log samples take the page's rows", Query{Source: "log"}, samplesRes("message"),
			pageReadsOldestFirst + `SELECT "message"
FROM logs
WHERE test = false
ORDER BY time DESC NULLS LAST, seq DESC
LIMIT 2500;
`},
		{"log samples with a limit", Query{Source: "log", Limit: 40}, samplesRes("message"),
			pageReadsOldestFirst + `SELECT "message"
FROM logs
WHERE test = false
ORDER BY time DESC NULLS LAST, seq DESC
LIMIT 40;
`},
		{"log samples, newest first chosen", Query{Source: "log", Sort: Sort{Field: "timestamp", Desc: true}}, samplesRes("message"),
			`SELECT "message"
FROM logs
WHERE test = false
ORDER BY time DESC NULLS LAST, seq DESC
LIMIT 2500;
`},
		{"sort field asc offset", Query{Sort: Sort{Field: "code"}, Offset: 200}, samplesRes("code"),
			`SELECT "code"
FROM logs
WHERE test = false
ORDER BY "code" ASC NULLS LAST, seq ASC
LIMIT 2500
OFFSET 200;
`},
		{"sort field desc limit capped", Query{Sort: Sort{Field: "code", Desc: true}, Limit: 50000}, samplesRes("code"),
			`SELECT "code"
FROM logs
WHERE test = false
ORDER BY "code" DESC NULLS LAST, seq DESC
LIMIT 10000;
`},
		{"sort time asc", Query{Sort: Sort{Field: "timestamp"}, Limit: 5}, samplesRes("code"),
			`SELECT "code"
FROM logs
WHERE test = false
ORDER BY time ASC NULLS FIRST, seq ASC
LIMIT 5;
`},
		{"search", Query{Search: "Ab%"}, samplesRes("message"),
			pageReadsOldestFirst + `SELECT "message"
FROM logs
WHERE
  test = false
  AND raw ILIKE '%ab\%%' ESCAPE '\'
ORDER BY time DESC NULLS LAST, seq DESC
LIMIT 2500;
`},
		{"injection", Query{Filters: []Filter{{Field: "a\"b", Op: "=", Values: []string{"x' OR 1=1 --"}}}}, samplesRes("a\"b"),
			pageReadsOldestFirst + `SELECT "a""b"
FROM logs
WHERE
  test = false
  AND "a""b" = 'x'' OR 1=1 --'
ORDER BY time DESC NULLS LAST, seq DESC
LIMIT 2500;
`},
		{"long select list", Query{}, samplesRes("message", "code", "ratio", "latency", "ok", "at", "body", "duration_ms", "nope"),
			pageReadsOldestFirst + `SELECT
  "message",
  "code",
  "ratio",
  "latency",
  "ok",
  "at",
  "body",
  "duration_ms",
  "nope"
FROM logs
WHERE test = false
ORDER BY time DESC NULLS LAST, seq DESC
LIMIT 2500;
`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := toSQLBody(t, c.q, c.r); got != c.want {
				t.Errorf("got\n%s\nwant\n%s", got, c.want)
			}
		})
	}
}

// whereOf returns the WHERE clause of a samples statement over message.
func whereOf(t *testing.T, q Query) string {
	t.Helper()
	body := toSQLBody(t, q, samplesRes("message"))
	body = strings.TrimPrefix(body, pageReadsOldestFirst)
	body = strings.TrimPrefix(body, `SELECT "message"`+"\nFROM logs\n")
	i := strings.Index(body, "ORDER BY")
	if i < 0 {
		t.Fatalf("no ORDER BY: %s", body)
	}
	return body[:i]
}

func TestToSQLRange(t *testing.T) {
	cases := []struct {
		name string
		rg   Range
		want string
	}{
		{"relative hours", Range{From: "24h"}, "WHERE\n  test = false\n  AND time >= now() - INTERVAL '24 hours'\n"},
		{"relative fraction", Range{From: "3.7h"}, "WHERE\n  test = false\n  AND time >= now() - INTERVAL '13320 seconds'\n"},
		{"days as hours", Range{From: "1d"}, "WHERE\n  test = false\n  AND time >= now() - INTERVAL '24 hours'\n"},
		{"milliseconds", Range{From: "1500ms"}, "WHERE\n  test = false\n  AND time >= now() - INTERVAL '1500 milliseconds'\n"},
		{"absolute", Range{From: "2026-11-23T10:00:00+02:00", To: "2026-11-23T12:00:00.5Z"},
			"WHERE\n  test = false\n  AND time >= TIMESTAMPTZ '2026-11-23T08:00:00Z'\n  AND time <= TIMESTAMPTZ '2026-11-23T12:00:00.5Z'\n"},
		{"to only keeps timeless", Range{To: "2026-11-23T12:00:00Z"},
			"WHERE\n  test = false\n  AND (time IS NULL OR time <= TIMESTAMPTZ '2026-11-23T12:00:00Z')\n"},
		{"all and now", Range{From: "all", To: "now"}, "WHERE test = false\n"},
		{"empty", Range{}, "WHERE test = false\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := whereOf(t, Query{Range: c.rg}); got != c.want {
				t.Errorf("got\n%s\nwant\n%s", got, c.want)
			}
		})
	}
	t.Run("sub-microsecond is an error", func(t *testing.T) {
		if _, err := ToSQL(Query{Range: Range{From: "2026-11-23T10:00:00.0000001Z"}}, sqlSchema, nil); err == nil {
			t.Error("want error")
		}
	})
}

func TestToSQLFilters(t *testing.T) {
	f := func(field, op string, vals ...string) Query {
		return Query{Filters: []Filter{{Field: field, Op: op, Values: vals}}}
	}
	cases := []struct {
		name string
		q    Query
		want string
	}{
		// a log's line as emitted
		{"raw contains", f("log.record.original", "contains", "conn.go:88"), `coalesce(nullif(json_extract_string(attributes, '/log.record.original'), ''), CASE WHEN NOT starts_with(raw, '{') OR NOT json_valid(raw) THEN raw END) ILIKE '%conn.go:88%' ESCAPE '\'`},
		// string
		{"string =", f("message", "=", "hi"), `"message" = 'hi'`},
		{"string !=", f("message", "!=", "hi"), `("message" IS NULL OR "message" <> 'hi')`},
		{"string in", f("message", "in", "a", "b'c"), `"message" IN ('a', 'b''c')`},
		{"string not-in", f("message", "not-in", "a", "b"), `("message" IS NULL OR "message" NOT IN ('a', 'b'))`},
		{"string = several", f("message", "=", "a", "b"), `"message" IN ('a', 'b')`},
		{"string != several", f("message", "!=", "a", "b"), `("message" IS NULL OR "message" NOT IN ('a', 'b'))`},
		{"string in, one value", f("message", "in", "a"), `"message" = 'a'`},
		{"string not-in, one value", f("message", "not-in", "a"), `("message" IS NULL OR "message" <> 'a')`},
		{"string contains several", f("message", "contains", "a", "b"), `("message" ILIKE '%a%' ESCAPE '\' OR "message" ILIKE '%b%' ESCAPE '\')`},
		{"string not-contains several", f("message", "not-contains", "a", "b"), `("message" IS NULL OR NOT ("message" ILIKE '%a%' ESCAPE '\' OR "message" ILIKE '%b%' ESCAPE '\'))`},
		{"string starts-with", f("message", "starts-with", "50%"), `"message" ILIKE '50\%%' ESCAPE '\'`},
		{"string starts-with several", f("message", "starts-with", "A_", "b"), `("message" ILIKE 'a\_%' ESCAPE '\' OR "message" ILIKE 'b%' ESCAPE '\')`},
		{"string like", f("message", "like", "/api/%"), `"message" LIKE '/api/%' ESCAPE '\'`},
		{"string like several", f("message", "like", "A%", "it's"), `("message" LIKE 'A%' ESCAPE '\' OR "message" LIKE 'it''s' ESCAPE '\')`},
		{"string not-like", f("message", "not-like", "/api/%"), `("message" IS NULL OR "message" NOT LIKE '/api/%' ESCAPE '\')`},
		{"string not-like several", f("message", "not-like", "a%", "b%"), `("message" IS NULL OR NOT ("message" LIKE 'a%' ESCAPE '\' OR "message" LIKE 'b%' ESCAPE '\'))`},
		{"int = several", f("code", "=", "200", " 204"), `"code" IN (200, 204)`},
		{"int != several", f("code", "!=", "200", "204"), `("code" IS NULL OR "code" NOT IN (200, 204))`},
		{"float = several", f("ratio", "=", "1.5", "2"), `"ratio" IN (1.5, 2)`},
		{"duration = several", f("latency", "=", "250ms", "1s"), `"latency" IN (250, 1000)`},
		{"duration != several", f("latency", "!=", "250ms", "1s"), `("latency" IS NULL OR "latency" NOT IN (250, 1000))`},
		{"string contains", f("message", "contains", `50%_Off\x`), `"message" ILIKE '%50\%\_off\\x%' ESCAPE '\'`},
		{"string not-contains", f("message", "not-contains", "Err%"), `("message" IS NULL OR "message" NOT ILIKE '%err\%%' ESCAPE '\')`},
		{"string regex", f("message", "regex", `^it's \d+$`), `regexp_matches("message", '^it''s \d+$')`},
		{"string empty", f("message", "empty"), `("message" IS NULL OR "message" = '')`},
		{"string not-empty", f("message", "not-empty"), `("message" IS NOT NULL AND "message" <> '')`},
		{"unknown field is a string", f("nope", "=", "x"), `"nope" = 'x'`},
		// int
		{"int =", f("code", "=", " 200"), `"code" = 200`},
		{"int !=", f("code", "!=", "200"), `("code" IS NULL OR "code" <> 200)`},
		{"int <", f("code", "<", "-3"), `"code" < -3`},
		{"int <=", f("code", "<=", "9223372036854775807"), `"code" <= 9223372036854775807`},
		{"int >", f("code", ">", "0"), `"code" > 0`},
		{"int >=", f("code", ">=", "500"), `"code" >= 500`},
		{"int empty", f("code", "empty"), `"code" IS NULL`},
		{"int not-empty", f("code", "not-empty"), `"code" IS NOT NULL`},
		// float
		{"float =", f("ratio", "=", "0.30000000000000004"), `"ratio" = 0.30000000000000004`},
		{"float !=", f("ratio", "!=", "1.5"), `("ratio" IS NULL OR "ratio" <> 1.5)`},
		{"float <", f("ratio", "<", "1e300"), `"ratio" < 1e+300`},
		{"float <=", f("ratio", "<=", "2"), `"ratio" <= 2`},
		{"float >", f("ratio", ">", "-0.5"), `"ratio" > -0.5`},
		{"float >=", f("ratio", ">=", "0"), `"ratio" >= 0`},
		{"float empty", f("ratio", "empty"), `"ratio" IS NULL`},
		{"float not-empty", f("ratio", "not-empty"), `"ratio" IS NOT NULL`},
		// duration: the model stores ms
		{"duration =", f("latency", "=", "250ms"), `"latency" = 250`},
		{"duration !=", f("latency", "!=", "1.5s"), `("latency" IS NULL OR "latency" <> 1500)`},
		{"duration <", f("latency", "<", "0.1ms"), `"latency" < 0.1`},
		{"duration <=", f("latency", "<=", "2s"), `"latency" <= 2000`},
		{"duration >", f("latency", ">", "1m"), `"latency" > 60000`},
		{"duration >=", f("latency", ">=", "87ms"), `"latency" >= 87`},
		{"duration empty", f("latency", "empty"), `"latency" IS NULL`},
		{"duration not-empty", f("latency", "not-empty"), `"latency" IS NOT NULL`},
		// timestamp
		{"timestamp =", f("at", "=", "2026-11-23T10:00:00Z"), `"at" = TIMESTAMPTZ '2026-11-23T10:00:00Z'`},
		{"timestamp !=", f("at", "!=", "2026-11-23T10:00:00Z"), `("at" IS NULL OR "at" <> TIMESTAMPTZ '2026-11-23T10:00:00Z')`},
		{"timestamp <", f("at", "<", "2026-11-23T10:00:00-05:00"), `"at" < TIMESTAMPTZ '2026-11-23T15:00:00Z'`},
		{"timestamp <=", f("at", "<=", "2026-11-23T10:00:00.25Z"), `"at" <= TIMESTAMPTZ '2026-11-23T10:00:00.25Z'`},
		{"timestamp >", f("at", ">", "2026-11-23T10:00:00Z"), `"at" > TIMESTAMPTZ '2026-11-23T10:00:00Z'`},
		{"timestamp >=", f("at", ">=", "2026-11-23T10:00:00Z"), `"at" >= TIMESTAMPTZ '2026-11-23T10:00:00Z'`},
		{"timestamp empty", f("at", "empty"), `"at" IS NULL`},
		{"timestamp not-empty", f("at", "not-empty"), `"at" IS NOT NULL`},
		// bool
		{"bool =", f("ok", "=", "true"), `"ok" = true`},
		{"bool = false", f("ok", "=", "0"), `"ok" = false`},
		{"bool empty", f("ok", "empty"), `"ok" IS NULL`},
		{"bool not-empty", f("ok", "not-empty"), `"ok" IS NOT NULL`},
		// json
		{"json contains", f("body", "contains", `"Id":`), `"body" ILIKE '%"id":%' ESCAPE '\'`},
		{"json not-contains", f("body", "not-contains", "x"), `("body" IS NULL OR "body" NOT ILIKE '%x%' ESCAPE '\')`},
		{"json regex", f("body", "regex", `"id":\s*1`), `regexp_matches("body", '"id":\s*1')`},
		{"json empty", f("body", "empty"), `"body" IS NULL`},
		{"json not-empty", f("body", "not-empty"), `"body" IS NOT NULL`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got, want := whereOf(t, c.q), "WHERE\n  test = false\n  AND "+c.want+"\n"; got != want {
				t.Errorf("got\n%s\nwant\n%s", got, want)
			}
		})
	}
	// Every operator of every type has a case above.
	seen := map[string]bool{}
	for _, c := range cases {
		fl := c.q.Filters[0]
		seen[string(fieldType(sqlSchema, fl.Field))+" "+fl.Op] = true
	}
	for _, typ := range []schema.Type{schema.TString, schema.TInt, schema.TFloat, schema.TDuration, schema.TTimestamp, schema.TBool, schema.TJSON} {
		for _, op := range OpsFor(typ) {
			if !seen[string(typ)+" "+op] {
				t.Errorf("no case for %s %s", typ, op)
			}
		}
	}
}

func TestToSQLCombined(t *testing.T) {
	q := Query{App: "api", Range: Range{From: "1h"}, Search: "boom",
		Filters: []Filter{{Field: "code", Op: ">=", Values: []string{"500"}}, {Field: "message", Op: "not-empty"}}}
	want := `WHERE
  app_key = 'api'
  AND test = false
  AND time >= now() - INTERVAL '1 hours'
  AND raw ILIKE '%boom%' ESCAPE '\'
  AND "code" >= 500
  AND ("message" IS NOT NULL AND "message" <> '')
`
	if got := whereOf(t, q); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

func TestToSQLCell(t *testing.T) {
	lo := 1.5
	from := time.Date(2026, 11, 23, 10, 0, 0, 0, time.UTC)
	q := Query{Source: "otel", Cell: &HeatCell{From: from, To: from.Add(time.Minute), Lo: &lo, Hi: 2.5}}
	want := `WHERE
  test = false
  AND time >= TIMESTAMPTZ '2026-11-23T10:00:00Z'
  AND time < TIMESTAMPTZ '2026-11-23T10:01:00Z'
  AND "duration_ms" >= 1.5
  AND "duration_ms" < 2.5
`
	body := toSQLBody(t, Query{Source: q.Source, Cell: q.Cell}, samplesRes("message"))
	if !strings.Contains(body, want) {
		t.Errorf("got\n%s\nwant\n%s", body, want)
	}
	q.Cell.Lo = nil
	body = toSQLBody(t, Query{Source: q.Source, Cell: q.Cell}, samplesRes("message"))
	if strings.Contains(body, `"duration_ms" >=`) || !strings.Contains(body, `"duration_ms" < 2.5`) {
		t.Errorf("no lo:\n%s", body)
	}
}

func TestToSQLErrors(t *testing.T) {
	cases := []struct {
		name string
		q    Query
		r    *Result
	}{
		{"model column in columns", Query{}, samplesRes("time")},
		{"model column any case", Query{}, samplesRes("App_Key")},
		{"model column in filter", Query{Filters: []Filter{{Field: "raw", Op: "empty"}}}, samplesRes("message")},
		{"model column in sort", Query{Sort: Sort{Field: "seq"}}, samplesRes("message")},
		{"NUL in value", Query{Filters: []Filter{{Field: "message", Op: "=", Values: []string{"a\x00b"}}}}, samplesRes("message")},
		{"infinite float", Query{Filters: []Filter{{Field: "ratio", Op: "<", Values: []string{"inf"}}}}, samplesRes("message")},
		{"invalid query", Query{Filters: []Filter{{Field: "code", Op: "contains", Values: []string{"1"}}}}, samplesRes("message")},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got, err := ToSQL(c.q, sqlSchema, c.r); err == nil {
				t.Errorf("want error, got\n%s", got)
			}
		})
	}
}

// TestToSQLUsesSourceTable: the table is the query's source (spans for
// otel) and the app is a filter on app_key; no stream is needed.
func TestToSQLUsesSourceTable(t *testing.T) {
	body := toSQLBody(t, Query{Source: "otel", App: "shop-api"}, samplesRes())
	for _, want := range []string{"\nFROM spans\n", "app_key = 'shop-api'"} {
		if !strings.Contains(body, want) {
			t.Errorf("SQL lacks %q:\n%s", want, body)
		}
	}
}

func TestToSQLOr(t *testing.T) {
	q := Query{Filters: []Filter{{Field: "code", Op: "=", Values: []string{"5"}, Or: []Filter{{Field: "message", Op: "empty"}}}}}
	sql, err := ToSQL(q, sqlSchema, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := `("code" = 5 OR ("message" IS NULL OR "message" = ''))`
	if !strings.Contains(sql, want) {
		t.Errorf("SQL lacks %s:\n%s", want, sql)
	}
}

// TestToSQLThisRunIsAll: the retired this-run range translates as all (no
// condition).
func TestToSQLThisRunIsAll(t *testing.T) {
	got, err := ToSQL(Query{Range: Range{From: "this-run", To: "now"}}, sqlSchema, samplesRes("message"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got, "this_run") || strings.Contains(got, "this-run") {
		t.Errorf("SQL still names the run:\n%s", got)
	}
	if body := strings.TrimPrefix(got, SQLHeader); !strings.Contains(body, "WHERE test = false\n") || strings.Contains(body, "AND") {
		t.Errorf("this-run kept a condition beside the mode:\n%s", body)
	}
}
