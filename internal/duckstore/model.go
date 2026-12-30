package duckstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/schema"
	"github.com/jimbeveridge/loghorn/internal/severity"
)

// ModelTable is one table of the SQL table model ('loghorn help query sql'): the
// records of Source (logs for log records, spans for spans), with a typed
// column per field.
type ModelTable struct {
	Source string
	Fields []schema.Field
}

// modelColumns are the model's own columns; a field with one of these names
// (in any case) has no column.
var modelColumns = []string{"seq", "time", "app_key", "env_key", "test", "raw", "attributes"}

// FixedFields are the fields every model table has a column for, in column
// order, whether or not any record carries them. The type is the default,
// used only when the schema has no field of that path (see WithFixed).
var FixedFields = []schema.Field{
	{Path: "service.namespace", Type: schema.TString},
	{Path: "otel.scope.name", Type: schema.TString},
	{Path: "trace_id", Type: schema.TString},
	{Path: "span_id", Type: schema.TString},
	{Path: "parent_span_id", Type: schema.TString},
	{Path: "span.kind", Type: schema.TString},
	{Path: "severity_text", Type: schema.TString},
	{Path: "severity_number", Type: schema.TInt},
	{Path: "message", Type: schema.TString},
	{Path: "duration_ms", Type: schema.TFloat},
}

// SpanFixedFields are the fields the spans table has a column for even when
// no stored span carries them (an unset status is left out of the span), so
// a query naming them binds on any store.
var SpanFixedFields = []schema.Field{
	{Path: "status", Type: schema.TString},
	{Path: "status_message", Type: schema.TString},
	{Path: "events", Type: schema.TJSON},
}

// WithFixed is a copy of s whose Fields hold every FixedFields path, and for
// spans every SpanFixedFields path: the schema's own field when it has one,
// else the default.
func WithFixed(s schema.Schema) schema.Schema {
	out := s
	out.Fields = slices.Clone(s.Fields)
	fixed := FixedFields
	if s.Source == record.SourceOtel {
		fixed = append(slices.Clone(FixedFields), SpanFixedFields...)
	}
	for _, f := range fixed {
		if !slices.ContainsFunc(s.Fields, func(g schema.Field) bool { return g.Path == f.Path }) {
			out.Fields = append(out.Fields, f)
		}
	}
	return out
}

// ModelDDL is the statements that make the table model m. core makes the
// schema favorites, empty; views memory.main.logs and memory.main.spans over
// the records and their archives (one per table of m.Tables); and the schema
// loghorn with the macro loghorn.attr and the views loghorn.tables,
// loghorn.fields, loghorn.columns, loghorn.instances, loghorn.favorites (m.Favorites) and, with
// spans, the test views (testViews). Everything is dropped and made again, so
// a table that is gone loses its view. logs, spans, loghorn.instances and the
// test views hold only m.Tests's mode; loghorn.fields covers both. views makes favorites."<id>" for each
// favorite with a View body; WithModel applies them after core, one by one.
//
// A view added to the loghorn schema changes the loghorn.tables list that
// TestModelViews (here) and store's TestTablesListsModel and
// TestStoreSQLOneTablePerSource assert; update all three.
func ModelDDL(m Model) (core, views []string) {
	core = []string{
		"DROP SCHEMA IF EXISTS memory.favorites CASCADE",
		"CREATE SCHEMA memory.favorites",
		"DROP VIEW IF EXISTS memory.main.logs",
		"DROP VIEW IF EXISTS memory.main.spans",
		"DROP SCHEMA IF EXISTS memory.loghorn CASCADE",
		"CREATE SCHEMA memory.loghorn",
		instancesView(m.Tests),
		attrMacro,
	}
	seen := map[string]bool{}
	hasSpans := false
	for _, t := range m.Tables {
		name := ModelTableName(t.Source)
		if !seen[name] {
			seen[name] = true
			core = append(core, "CREATE VIEW memory.main."+name+" AS "+modelSelect(t, m.Tests))
			hasSpans = hasSpans || name == "spans"
		}
	}
	if hasSpans {
		core = append(core, testViews(m.Tests, m.BaseBranch)...)
	}
	for _, f := range m.Favorites {
		if f.View != "" && favoriteOK(f) {
			views = append(views, "CREATE VIEW memory.favorites."+ident(f.ID)+" AS "+f.View)
		}
	}
	return append(core, fieldsView(m), columnsView(m), favoritesView(m.Favorites), tablesView), views
}

// ModelTableName is the model's table name for source: spans for spans, logs
// for everything else.
func ModelTableName(source string) string {
	if source == record.SourceOtel {
		return "spans"
	}
	return "logs"
}

// runKeySQL is the key of an _instances row's run: "run:" and its run attribute's
// value when it has one, else "test:" and its test run when it is a test
// row with one, else its own key.
const runKeySQL = `CASE WHEN run_value IS NOT NULL THEN 'run:' || run_value WHEN test AND test_run IS NOT NULL THEN 'test:' || test_run ELSE key END`

// instancesView is loghorn.instances: the instance index as the model shows
// it, times as TIMESTAMPTZ, run_key the key of the instance's run
// (runKeySQL), test whether any of its records is a test record and
// test_run its test run's id. It lists only the processes of the mode:
// test ones when tests is set, app ones otherwise.
func instancesView(tests bool) string {
	return `CREATE VIEW memory.loghorn.instances AS
SELECT kind, key, ` + runKeySQL + ` AS run_key, app_key, env_key, host, repo, branch, env, service, "commit", pid, day,
  CAST(timezone('UTC', first_time) AS TIMESTAMPTZ) AS first_time, CAST(timezone('UTC', last_time) AS TIMESTAMPTZ) AS last_time,
  first_id, last_id, n, test, test_run
FROM ` + sessionSchema + `all_instances WHERE test = ` + boolLit(tests)
}

// testViews are the test-mode views over the mode's records (tests):
// loghorn.test_cases, one row per test result; loghorn.flaky_tests, the
// tests that both passed and failed on one commit; and
// loghorn.test_regressions, the tests whose latest result on a branch is a
// failure while their latest on base (the repo's base branch, "" for main)
// is a pass. They read the records' test flag, so in app mode they are
// empty.
//
// A test result is a span with test.case.result.status, a log with it and
// test.case.name, or a span named after its own test.case.name (a test's
// span that names no result). A span that only carries test.case.name is
// not one: an app may stamp the name on every span a test makes. Its status
// is the result as given, lowercased (pass, fail, or the app's own value
// such as skip), else fail for a span with status error or a log with an
// error's severity_number, else pass. Its test is test.case.name, else the
// span's name. An app should report a result once, on the test's span or as a
// log: a span named after its test with no status is a pass, so a failure sent
// only as a log would also show that pass (rows aren't matched across sources:
// that needs a join the caller's range can't bound).
//
// test_cases reads the records view itself (testCaseSelect), once per
// source, with no self-join or shared CTE, so a "time" filter on it reaches
// every records scan: a check across a trace (does any span of it name a
// test?) can't be bounded by the caller's range, and over a large store it
// ran out of memory. A test is one per app, repo, name and suite: results
// of another app or repo never meet.
func testViews(tests bool, base string) []string {
	if base == "" {
		base = "main"
	}
	parts := []string{testCaseSelect(record.SourceOtel, tests), testCaseSelect(record.SourceLog, tests)}
	cases := `CREATE VIEW memory.loghorn.test_cases AS
SELECT "time", trace_id, span_id, coalesce(case_name, name) AS test, suite,
  CASE WHEN coalesce(result, '') <> '' THEN lower(result)
    WHEN failed THEN 'fail' ELSE 'pass' END AS status,
  coalesce(nullif(status_message, ''), nullif(exception_message, ''), nullif(exception_type, '')) AS error,
  duration_ms, "commit", branch, env_key, app_key, repo
FROM (
` + strings.Join(parts, "\nUNION ALL\n") + `
)`
	flaky := `CREATE VIEW memory.loghorn.flaky_tests AS
SELECT test, suite, "commit", count(*) FILTER (WHERE status = 'pass') AS passed,
  count(*) FILTER (WHERE status = 'fail') AS failed, max("time") AS last, app_key, repo
FROM memory.loghorn.test_cases
WHERE "commit" IS NOT NULL
GROUP BY app_key, repo, test, suite, "commit"
HAVING count(*) FILTER (WHERE status = 'pass') > 0 AND count(*) FILTER (WHERE status = 'fail') > 0`
	b := lit(base)
	regressions := `CREATE VIEW memory.loghorn.test_regressions AS
WITH latest AS (
  SELECT app_key, repo, test, suite, branch, status, "time", error, trace_id
  FROM memory.loghorn.test_cases
  WHERE branch IS NOT NULL
  QUALIFY row_number() OVER (PARTITION BY app_key, repo, test, suite, branch ORDER BY "time" DESC, span_id DESC) = 1
)
SELECT h.test, h.suite, h.branch, h."time" AS failed_at, h.error, h.trace_id,
  o.branch AS base_branch, o."time" AS base_passed_at, h.app_key, h.repo
FROM latest h JOIN latest o ON o.app_key = h.app_key AND o.repo IS NOT DISTINCT FROM h.repo
  AND o.test = h.test AND o.suite IS NOT DISTINCT FROM h.suite
WHERE h.branch <> ` + b + ` AND h.status = 'fail' AND o.branch = ` + b + ` AND o.status = 'pass'`
	return []string{cases, flaky, regressions}
}

// testCaseSelect is one source's part of loghorn.test_cases: the test
// records of source in the mode's records view with
// test.case.result.status, and for spans also those named after their own
// test.case.name. It reads the stored columns and single attributes, never
// the logs and spans model views: a model column there comes from one
// extraction of every field the model has (relation), and over every test
// span of a large store that ran out of memory. The condition is in the
// same SELECT as the extracted columns, on the raw expressions, so only the
// records it keeps pay for the other extractions.
func testCaseSelect(source string, tests bool) string {
	attr := func(key string) string { return "memory.loghorn.attr(attributes, " + lit(key) + ")" }
	result, caseName := attr("test.case.result.status"), attr("test.case.name")
	// A log has no name of its own: it is a result only with the test's.
	name, failed := "NULL", "severity_number >= "+itoa(severity.Error)
	cond := "(" + result + " IS NOT NULL AND " + caseName + " IS NOT NULL)"
	if source == record.SourceOtel {
		name, failed = attr("name"), "status = 'error'"
		cond = "(" + result + " IS NOT NULL OR " + name + " = " + caseName + ")"
	}
	return `  SELECT _ts AS "time", trace_id, span_id, ` + failed + ` AS failed, ` + attr("status_message") + ` AS status_message,
    duration_ms, ` + caseName + ` AS case_name, ` + name + ` AS name,
    ` + result + ` AS result, ` + attr("test.suite.name") + ` AS suite,
    ` + attr("exception.message") + ` AS exception_message, ` + attr("exception.type") + ` AS exception_type,
    ` + identityColumn(record.AttrCommit) + ` AS "commit", ` + ident(record.AttrBranch) + ` AS branch,
    _env AS env_key, _app_key AS app_key, ` + ident(record.AttrRepo) + ` AS repo
  FROM ` + recordsView(tests) + ` WHERE _source = ` + lit(source) + ` AND _test AND ` + cond
}

// boolLit is b as a SQL literal.
func boolLit(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

// attrMacro is loghorn.attr(j, key): the string at the flat key of the JSON
// object j, read as a JSON pointer so any key (one starting with $ or /, or
// holding a dot) is the key itself.
//
// attributes is stored flat: a nested object becomes dotted keys (a clash
// goes under _nested.<key>), so attributes->>'$.a.b' finds nothing. Read a
// dotted key with this macro or ->>'a.b'. A macro body can't name a column,
// so the JSON is the first argument.
const attrMacro = `CREATE MACRO memory.loghorn.attr(j, key) AS json_extract_string(j, '/' || replace(replace(key, '~', '~0'), '/', '~1'))`

// modelSQLType is the SQL type of the view column for a field of type t, as
// modelValue makes it.
func modelSQLType(t schema.Type) string {
	switch norm(t) {
	case schema.TTimestamp:
		return "TIMESTAMPTZ"
	case schema.TJSON:
		return "JSON"
	}
	return sqlType(norm(t))
}

// fieldsView is loghorn.fields: the tallies (all_fields), one row per table,
// app, arrival day and path, with the column each path has in the model's
// table (sql_name, sql_type; NULL when it has none). day is NULL for replayed
// records (day 0).
func fieldsView(m Model) string {
	var rows []string
	seen := map[string]bool{}
	for _, t := range m.Tables {
		name := ModelTableName(t.Source)
		if seen[name] {
			continue
		}
		seen[name] = true
		// The identity columns are in every table, tallied or not.
		for _, a := range record.IdentityColumns {
			typ := "VARCHAR"
			if a == "process.pid" {
				typ = "BIGINT"
			}
			rows = append(rows, "("+lit(t.Source)+", "+lit(a)+", "+lit(typ)+")")
		}
		for _, f := range modelColumnsOf(t) {
			rows = append(rows, "("+lit(t.Source)+", "+lit(f.Path)+", "+lit(modelSQLType(f.Type))+")")
		}
	}
	cols := "(SELECT NULL::VARCHAR AS src, NULL::VARCHAR AS path, NULL::VARCHAR AS sql_type WHERE false) AS c"
	if len(rows) > 0 {
		cols = "(VALUES " + strings.Join(rows, ", ") + ") AS c(src, path, sql_type)"
	}
	return `CREATE VIEW memory.loghorn.fields AS
SELECT CASE f.source WHEN ` + lit(record.SourceOtel) + ` THEN 'spans' ELSE 'logs' END AS source, f.app_key,
  CASE WHEN f.day > 0 THEN DATE '1970-01-01' + CAST(f.day AS INTEGER) END AS day, f.path,
  ` + sqlName("c.path") + ` AS sql_name, c.sql_type, f.n
FROM ` + sessionSchema + `all_fields f LEFT JOIN ` + cols + ` ON c.src = f.source AND c.path = f.path`
}

// columnsView is loghorn.columns: one row per column of logs and spans, with
// its name as SQL reads it, its type, whether it is fast, and in how many
// records of both modes its path is tallied (n). Fast columns come first,
// then the most used. n is NULL for a column that isn't read from the one
// key it is named after, whose tally would be some other count: the model's
// own (seq, raw), those read resource first (identity and promoted), and a
// log's trace_id and span_id (isLogID).
//
// A fast column is read from a stored column of its own (storedRead,
// isLogID); any other parses each record's attributes, and naming one
// such column costs as much as naming them all (relation extracts them
// together). raw is stored, but holds the whole record, so it isn't fast.
func columnsView(m Model) string {
	var rows []string
	seen := map[string]bool{}
	for _, t := range m.Tables {
		name := ModelTableName(t.Source)
		if seen[name] {
			continue
		}
		seen[name] = true
		add := func(col, typ string, fast, counted bool) {
			rows = append(rows, "("+lit(name)+", "+lit(t.Source)+", "+lit(col)+", "+lit(typ)+", "+boolLit(fast)+", "+boolLit(counted)+")")
		}
		add("seq", "BIGINT", true, false)
		add("time", "TIMESTAMPTZ", true, false)
		add("app_key", "VARCHAR", true, false)
		add("env_key", "VARCHAR", true, false)
		add("test", "BOOLEAN", true, false)
		add("raw", "VARCHAR", false, false)
		for _, a := range record.IdentityColumns {
			typ := "VARCHAR"
			if a == "process.pid" {
				typ = "BIGINT"
			}
			add(a, typ, slices.Contains(record.PromotedColumns, a), false)
		}
		for _, f := range modelColumnsOf(t) {
			if isLogID(t.Source, f.Path) {
				add(f.Path, modelSQLType(f.Type), true, false)
				continue
			}
			_, form := storedRead(t.Source, f)
			add(f.Path, modelSQLType(f.Type), form != readJSON && form != readColumnElseJSON, !promoted(t.Source, f.Path))
		}
		add("attributes", "JSON", false, false)
	}
	cols := "(SELECT NULL::VARCHAR AS source, NULL::VARCHAR AS src, NULL::VARCHAR AS path, NULL::VARCHAR AS sql_type, NULL::BOOLEAN AS fast, NULL::BOOLEAN AS counted WHERE false) AS c"
	if len(rows) > 0 {
		cols = "(VALUES " + strings.Join(rows, ", ") + ") AS c(source, src, path, sql_type, fast, counted)"
	}
	return `CREATE VIEW memory.loghorn.columns AS
SELECT c.source, ` + sqlName("c.path") + ` AS sql_name, c.sql_type, c.fast,
  CASE WHEN c.counted THEN CAST(coalesce(f.n, 0) AS BIGINT) END AS n
FROM ` + cols + ` LEFT JOIN (SELECT source, path, sum(n) AS n FROM ` + sessionSchema + `all_fields GROUP BY ALL) f
  ON f.source = c.src AND f.path = c.path
ORDER BY c.source, c.fast DESC, n DESC NULLS FIRST, c.path`
}

// identityColumn is the model's column for identity attribute attr: the
// promoted column where there is one, else the attributes' value read
// resource first, strings only, "" as NULL (record.Identity).
func identityColumn(attr string) string {
	if slices.Contains(record.PromotedColumns, attr) {
		return ident(attr)
	}
	return attrIdentitySQL(attr)
}

// attrIdentitySQL is attribute attr's identity value over the attributes
// column: JSON, resource first, strings only, "" as NULL (record.Identity).
// The vcs columns are stored from it, and TestPromotedVcsColumns holds them to it.
func attrIdentitySQL(attr string) string {
	one := func(key string) string {
		p := lit(jsonPointer(key))
		return "CASE WHEN json_type(attributes, " + p + ") = 'VARCHAR' THEN nullif(json_extract_string(attributes, " + p + "), '') END"
	}
	return "coalesce(" + one("otel.resource."+attr) + ", " + one(attr) + ")"
}

// promotedIdentity are the identity columns read from all_records' own
// columns, which relation passes through.
func promotedIdentity() []string {
	var out []string
	for _, a := range record.IdentityColumns {
		if slices.Contains(record.PromotedColumns, a) {
			out = append(out, ident(a))
		}
	}
	return out
}

// tablesView lists the model's tables for discovery: logs, spans, every
// view of the loghorn schema but this one, and every favorite view. name is
// ready to paste (schema-qualified but for logs and spans), and columns are
// each "name TYPE"; every name is quoted where SQL needs it.
var tablesView = `CREATE VIEW memory.loghorn.tables AS
SELECT CASE c.schema_name WHEN 'main' THEN '' ELSE c.schema_name || '.' END || ` + sqlName("c.table_name") + ` AS name,
  string_agg(` + sqlName("c.column_name") + `
    || ' ' || replace(c.data_type, 'TIMESTAMP WITH TIME ZONE', 'TIMESTAMPTZ'), ', ' ORDER BY c.column_index) AS columns
FROM duckdb_columns() c
WHERE c.database_name = 'memory' AND (c.schema_name = 'main' AND c.table_name IN ('logs', 'spans')
  OR c.schema_name = 'loghorn' AND c.table_name <> 'tables'
  OR c.schema_name = 'favorites')
GROUP BY c.schema_name, c.table_name
ORDER BY name`

// sqlName is the SQL expression that writes the name in x as SQL reads it:
// bare when it is a plain lower-case name and no keyword that needs quotes,
// else double-quoted.
func sqlName(x string) string {
	return "CASE WHEN regexp_full_match(" + x + ", '[a-z_][a-z0-9_]*')" +
		" AND " + x + " NOT IN (SELECT keyword_name FROM duckdb_keywords() WHERE keyword_category <> 'unreserved')" +
		` THEN ` + x + ` ELSE '"' || replace(` + x + `, '"', '""') || '"' END`
}

// modelColumnsOf is the fields of t that get a column, in column order: the
// fixed fields first, in FixedFields order, then the others as t lists them.
// A log's trace_id and span_id are strings whatever type their fields have
// (isLogID), and so is its log.record.original (schema.IsOriginal).
func modelColumnsOf(t ModelTable) []schema.Field {
	// DuckDB names are case-insensitive: of fields whose names differ only
	// in case, the one with the most values gets the column.
	best := map[string]schema.Field{}
	for _, f := range t.Fields {
		// No identifier can hold such a name (a JSON key may), and one would
		// fail the whole model: the field stays in attributes only.
		if !SQLText(f.Path) {
			continue
		}
		k := strings.ToLower(f.Path)
		if b, ok := best[k]; !ok || f.Count > b.Count {
			best[k] = f
		}
	}
	for _, c := range modelColumns {
		delete(best, c)
	}
	// A fixed path wins a case clash with a tallied field, whatever the counts:
	// it overrides the most-counted variant's entry, never deletes it, or the
	// column is lost. DuckDB names are case-insensitive, and query.fieldIdent
	// doesn't refuse a case variant, so a filter on Severity_Text reads
	// severity_text.
	for _, fx := range FixedFields {
		for _, f := range t.Fields {
			if f.Path == fx.Path {
				best[strings.ToLower(fx.Path)] = f
				break
			}
		}
	}
	// A field named like an identity column would read the record's
	// top-level value where the identity column reads the resource first;
	// the view keeps only the identity column (tosql's fieldIdent refuses
	// such a field for the same reason).
	for _, c := range record.IdentityColumns {
		delete(best, strings.ToLower(c))
	}
	// The fixed columns come first, in FixedFields order, then the others.
	var cols, rest []schema.Field
	for _, fx := range FixedFields {
		if b, ok := best[strings.ToLower(fx.Path)]; ok && b.Path == fx.Path {
			if isLogID(t.Source, b.Path) {
				b.Type = schema.TString
			}
			cols = append(cols, b)
		}
	}
	for _, f := range t.Fields {
		if b, ok := best[strings.ToLower(f.Path)]; ok && b.Path == f.Path && !slices.ContainsFunc(FixedFields, func(x schema.Field) bool { return x.Path == f.Path }) {
			// relation reads it as text, whatever its own values look like.
			if schema.IsOriginal(t.Source, f.Path) {
				f.Type = schema.TString
			}
			rest = append(rest, f)
		}
	}
	return append(cols, rest...)
}

// modelSelect is the body of t's view, of the records of one mode: that
// mode's records view, with _test equal to tests (a literal in the
// relation's innermost WHERE). Its "time"
// is the stored _ts, not a cast of _time, so a filter on it
// reaches the scans and prunes.
func modelSelect(t ModelTable, tests bool) string {
	cols := modelColumnsOf(t)
	out := []string{"_id AS seq", `_ts AS "time"`, "_app_key AS app_key", "_env AS env_key", "_test AS test", "_text AS raw"}
	for _, a := range record.IdentityColumns {
		out = append(out, identityColumn(a)+" AS "+ident(a))
	}
	extra := append(promotedIdentity(), "_ts", "_env", "_test")
	var read []schema.Field // the fields relation reads
	for _, f := range cols {
		if isLogID(t.Source, f.Path) {
			extra = append(extra, ident(f.Path))
			out = append(out, ident(f.Path))
			continue
		}
		out = append(out, modelValue("v"+itoa(len(read)), f.Type)+" AS "+ident(f.Path))
		read = append(read, f)
	}
	out = append(out, "attributes")
	return "SELECT " + strings.Join(out, ", ") + " FROM (" + relation(t.Source, "*", tests, read, "_test = "+boolLit(tests), extra, lit) + ")"
}

// isLogID reports whether path of source is a log's trace_id or span_id,
// which the model reads from the column of that name (record.TraceRef) and
// not from the field: a line may give its trace as trace, the normalizer
// renames a line's span_id, OTLP's too, to spanId, and an ID may be in upper
// case, so the field is missing from logs that have the ID, or differs from
// their span's.
func isLogID(source, path string) bool {
	return source != record.SourceOtel && (path == "trace_id" || path == "span_id")
}

// modelValue is the model's value of v, Relation's value of a field of type
// t: durations in milliseconds rounded to 15 significant digits (as
// query.Round15), times as TIMESTAMPTZ, JSON as JSON.
func modelValue(v string, t schema.Type) string {
	switch norm(t) {
	case schema.TDuration:
		return "(CASE WHEN " + v + " IS NOT NULL THEN CAST(format('{:.15g}', " + v + " * 1000) AS DOUBLE) END)"
	case schema.TTimestamp:
		return "CAST(timezone('UTC', " + v + ") AS TIMESTAMPTZ)"
	case schema.TJSON:
		return "TRY_CAST(" + v + " AS JSON)"
	}
	return v
}

// ReadOnly runs fn on a connection of its own inside a read-only
// transaction, so nothing fn runs can write.
func (e *Engine) ReadOnly(ctx context.Context, fn func(conn *sql.Conn) error) error {
	conn, err := e.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN TRANSACTION READ ONLY"); err != nil {
		return err
	}
	defer conn.ExecContext(context.Background(), "ROLLBACK")
	return fn(conn)
}

// modelShares is all of Engine.modelSem: more than the queries that ever run
// at once.
const modelShares = 1 << 30

// ErrModelBusy is a WithModel call whose context ended while it waited for
// calls on another model.
var ErrModelBusy = errors.New("another query was running on other tables")

// WithModel makes the table model of core and views (ModelDDL), unless it
// is what was made last, and runs fn while no other call can replace it.
// Calls on one model run together. A call that needs another one waits for
// them, until ctx ends (ErrModelBusy, with ctx's error).
// core runs in one transaction; views run after it, one statement each. A
// view that fails (a favorite view that doesn't bind) is left out with a
// warning naming it, once per model text; fn runs either way.
func (e *Engine) WithModel(ctx context.Context, core, views []string, fn func() error) error {
	text := strings.Join(core, ";\n") + ";\n-- views\n" + strings.Join(views, ";\n")
	if err := e.lockModel(ctx, 1); err != nil {
		return err
	}
	if text != e.model {
		// One share can't grow into all of them: two calls would each wait
		// for the other's.
		e.modelSem.Release(1)
		if err := e.lockModel(ctx, modelShares); err != nil {
			return err
		}
		if text != e.model { // another call may have made it meanwhile
			if err := e.applyModel(ctx, core, views); err != nil {
				e.model = ""
				e.modelSem.Release(modelShares)
				return err
			}
			e.model = text
		}
		e.modelSem.Release(modelShares - 1) // keep one: no call replaces it before fn
	}
	defer e.modelSem.Release(1)
	return fn()
}

// lockModel takes n shares of modelSem. It is ErrModelBusy only when others
// hold them: Acquire alone fails on an ended ctx, also when they are free.
func (e *Engine) lockModel(ctx context.Context, n int64) error {
	if e.modelSem.TryAcquire(n) {
		return nil
	}
	if err := e.modelSem.Acquire(ctx, n); err != nil {
		return fmt.Errorf("%w: %w", ErrModelBusy, err)
	}
	return nil
}

func (e *Engine) applyModel(ctx context.Context, core, views []string) error {
	// ctx stops the statements, not the transaction: database/sql rolls back
	// a transaction whose own context ends on another goroutine, and the
	// Rollback below would return before that is done, so the next call would
	// conflict with this one's schemas.
	if err := ctx.Err(); err != nil {
		return err
	}
	tx, err := e.db.BeginTx(context.WithoutCancel(ctx), nil)
	if err != nil {
		return err
	}
	for _, s := range core {
		if _, err := tx.ExecContext(ctx, s); err != nil {
			tx.Rollback()
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	for _, s := range views {
		if _, err := e.db.ExecContext(ctx, s); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			msg, _, _ := strings.Cut(err.Error(), "\n")
			e.Warn("SQL leaves out the favorite view " + viewName(s) + ": " + msg)
		}
	}
	return nil
}

// viewName is the name a "CREATE VIEW memory.<schema>.<name> AS" statement
// makes, as SQL reads it (favorites."my id"): the text up to the first
// space outside double quotes.
func viewName(stmt string) string {
	s := strings.TrimPrefix(strings.TrimPrefix(stmt, "CREATE VIEW "), "memory.")
	quoted := false
	for i, r := range s {
		switch {
		case r == '"':
			quoted = !quoted
		case r == ' ' && !quoted:
			return s[:i]
		}
	}
	return s
}
