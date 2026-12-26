package duckstore

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/jimbeveridge/loghorn/internal/record"
)

// columns are the fixed columns of the records table, in table order.
// Every normalized field is in attributes; the common ones are copied to
// their own columns for filtering and trace correlation. Columns named
// after an OTel attribute (record.PromotedColumns) are quoted.
var columns = []struct{ name, typ string }{
	{"_id", "BIGINT"}, {"_time", "TIMESTAMP_NS"}, {"_time_inherited", "BOOLEAN"},
	{"_source", "VARCHAR"}, {"_app_key", "VARCHAR"},
	{`"service.name"`, "VARCHAR"}, {`"service.namespace"`, "VARCHAR"}, {`"service.instance.id"`, "VARCHAR"},
	{`"deployment.environment.name"`, "VARCHAR"}, {`"process.pid"`, "BIGINT"}, {`"otel.scope.name"`, "VARCHAR"},
	{"trace_id", "VARCHAR"}, {"span_id", "VARCHAR"}, {"parent_span_id", "VARCHAR"},
	{`"span.kind"`, "VARCHAR"},
	{"severity", "VARCHAR"}, {"message", "VARCHAR"}, {"duration_ms", "DOUBLE"},
	{"attributes", "JSON"}, {"_raw", "BLOB"},
	// _ts is _time as the model shows it (tsExpr), stored so a filter on
	// the model's "time" prunes: on the cast, nothing does. Last, so a
	// DuckDB file migrated by ALTER TABLE ... ADD COLUMN has this order.
	{"_ts", "TIMESTAMPTZ"},
	// The worktree's repo and branch (record.Identity: resource first,
	// strings only) and the record's environment (envSQL), stored so the
	// focus filters on columns. Last, in the order the version 4 ALTER adds
	// them.
	{`"vcs.repository.url.full"`, "VARCHAR"}, {`"vcs.ref.head.name"`, "VARCHAR"}, {"_env", "VARCHAR"},
	// _test: the record marks a test (markSQL, isTestMark). Last, as the
	// version 5 ALTER adds it.
	{"_test", "BOOLEAN"},
}

// testKeysSQL is isTestRecord over the attributes column: the one SQL form
// (its key list is testMarkKeys).
const testKeysSQL = `coalesce(len(list_filter(json_keys(attributes), lambda k: starts_with(k, 'test.') OR starts_with(k, 'otel.resource.test.') OR k IN ('gh.job_id', 'otel.resource.gh.job_id', 'gh.run_attempt', 'otel.resource.gh.run_attempt', 'gh.artifact_id', 'otel.resource.gh.artifact_id', 'loghorn.test', 'otel.resource.loghorn.test'))) > 0, false)`

// envSQL is _env as SQL computes it (envOf is the Go form):
// "<cloud.provider or local>/<deployment.environment.name or dev>". The
// provider is read from attributes, resource first, strings only
// (attrIdentitySQL); the environment from its promoted column. Both are used
// as received.
var envSQL = "coalesce(" + attrIdentitySQL(record.AttrCloudProvider) + `, 'local') || '/' || coalesce(nullif("deployment.environment.name", ''), 'dev')`

// markSQL is isTestMark over the stored columns: a test.* key, or the
// environment named test. It is the record's own mark (_test).
const markSQL = "(" + testKeysSQL + ` OR coalesce("deployment.environment.name" = 'test', false))`

// tsExpr is _ts as SQL computes it from _time: the model's "time". Every
// writer of _time writes _ts too; in an UPDATE, from the new value, not the
// column.
const tsExpr = "CAST(timezone('UTC', _time) AS TIMESTAMPTZ)"

// columnList is the columns' names, comma separated.
func columnList() string {
	names := make([]string, len(columns))
	for i, c := range columns {
		names[i] = c.name
	}
	return strings.Join(names, ", ")
}

func tableDDL(ref string) string {
	defs := make([]string, len(columns))
	for i, c := range columns {
		defs[i] = c.name + " " + c.typ
	}
	return "CREATE TABLE IF NOT EXISTS " + ref + " (" + strings.Join(defs, ", ") + ")"
}

// fieldsDDL is the per-day tallies of field paths, per app and source, that
// schema inference reads (schema.FromTallies).
func fieldsDDL(ref string) string {
	return "CREATE TABLE IF NOT EXISTS " + ref + " (day INTEGER, app_key VARCHAR, source VARCHAR, path VARCHAR, n BIGINT, kinds INTEGER, PRIMARY KEY (day, app_key, source, path))"
}

// recordsTable holds logs and spans alike; _source tells them apart.
const recordsTable = "records"

// part is one records table: in memory, in the database file, or in an
// import sink's scratch file (imported: written by the sink, never by the
// writer, and not hot).
type part struct {
	alias    string // catalog
	writable bool
	file     bool
	imported bool
}

func (p *part) ref() string          { return ident(p.alias) + ".main." + recordsTable }
func (p *part) fieldsRef() string    { return ident(p.alias) + ".main._fields" }
func (p *part) instancesRef() string { return ident(p.alias) + ".main._instances" }

// sessionSchema is the session's own catalog, where the views live.
const sessionSchema = "memory.main."

// The _test conditions that part the tables and the mixed archives by mode.
// A row with a NULL _test is an app row, as the archive writes it.
const (
	appRowCond  = "_test IS NOT TRUE"
	testRowCond = "_test"
)

// recordsView is the view of one mode's records: test records, or the app's.
func recordsView(tests bool) string {
	if tests {
		return sessionSchema + "all_test_records"
	}
	return sessionSchema + "all_app_records"
}

// countRanges is how many id ranges CountModes puts in one query.
const countRanges = 200

// ModeCount is how many logs and spans one mode holds.
type ModeCount struct{ Logs, Spans int }

// CountModes counts the app and the test records whose id is in one of ids,
// each a first and a last id. The caller holds ReadLock.
func (e *Engine) CountModes(ids [][2]int64) (app, tests ModeCount, err error) {
	for chunk := range slices.Chunk(ids, countRanges) {
		cond := make([]string, len(chunk))
		for i, r := range chunk {
			cond[i] = fmt.Sprintf("_id BETWEEN %d AND %d", r[0], r[1])
		}
		for _, n := range []*ModeCount{&app, &tests} {
			var all, spans int
			if err := e.db.QueryRow("SELECT count(*), count(*) FILTER (WHERE _source = "+lit(record.SourceOtel)+") FROM "+recordsView(n == &tests)+
				" WHERE "+strings.Join(cond, " OR ")).Scan(&all, &spans); err != nil {
				return app, tests, err
			}
			n.Logs += all - spans
			n.Spans += spans
		}
	}
	return app, tests, nil
}

// RecordsView is the view holding one mode's records, with all_records'
// columns: a read of one mode scans only that mode's archives.
func RecordsView(tests bool) string { return recordsView(tests) }

// rebuildViews replaces all_app_records, all_test_records, all_records (both),
// all_fields and all_instances with views over the current parts and
// archives. Writer side, with schemaMu held or before readers start.
func (e *Engine) rebuildViews() error {
	var app, test, fields, insts []string
	for _, p := range e.parts {
		sel := "SELECT " + columnList() + " FROM " + p.ref() + " WHERE "
		app = append(app, sel+appRowCond)
		test = append(test, sel+testRowCond)
		fields = append(fields, "SELECT * FROM "+p.fieldsRef())
		insts = append(insts, p.instancesRef())
	}
	app = append(app, e.archiveSelects(tagApp)...)
	test = append(test, e.archiveSelects(tagTest)...)
	for _, q := range []string{
		"CREATE OR REPLACE VIEW " + recordsView(false) + " AS " + strings.Join(app, " UNION ALL "),
		"CREATE OR REPLACE VIEW " + recordsView(true) + " AS " + strings.Join(test, " UNION ALL "),
		"CREATE OR REPLACE VIEW " + sessionSchema + "all_records AS SELECT * FROM " + recordsView(false) +
			" UNION ALL SELECT * FROM " + recordsView(true),
		"CREATE OR REPLACE VIEW " + sessionSchema + "all_fields AS " + strings.Join(fields, " UNION ALL "),
		allInstancesView(insts),
	} {
		if err := e.exec(q); err != nil {
			return err
		}
	}
	return nil
}

// attributes is r's fields as one flat JSON object, numbers as written.
func attributes(fields map[string]any) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if enc.Encode(fields) != nil {
		// A json.Number that is not valid JSON (from YAML, say) is kept as
		// text rather than losing the record's attributes.
		b.Reset()
		enc.Encode(numbersAsText(fields))
	}
	return strings.TrimSuffix(b.String(), "\n")
}

func numbersAsText(fields map[string]any) map[string]any {
	out := make(map[string]any, len(fields))
	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		out[k] = numberText(fields[k])
	}
	return out
}

func numberText(v any) any {
	switch x := v.(type) {
	case json.Number:
		if !json.Valid([]byte(x)) {
			return string(x)
		}
	case []any:
		out := make([]any, len(x))
		for i, y := range x {
			out[i] = numberText(y)
		}
		return out
	case map[string]any:
		return numbersAsText(x)
	}
	return v
}

// jsonPointer is the JSON pointer of a top-level key.
func jsonPointer(key string) string {
	return "/" + strings.ReplaceAll(strings.ReplaceAll(key, "~", "~0"), "/", "~1")
}
