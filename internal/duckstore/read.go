package duckstore

import (
	"context"
	"database/sql"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/schema"
)

var bg = context.Background()

// Relation is a SELECT over the records of source and app ("" or "*": every
// app) in one mode: the test records when tests, else the app's. Its columns are _id, _time, _time_inherited, _app_key, _source, _raw
// (the bytes), attributes (the stored JSON, for runIDSQL; read it only for
// the rows shown, as parsing it is costly), _text (_raw as text for
// searching; escaped where it is not valid UTF-8), then for each field i: vi, the value converted to cols[i].Type (NULL when
// missing, empty or not convertible), and xi, true when the value is present
// but not convertible ("bad"). Values are read from the attributes JSON, or
// for a field in record.PromotedColumns from its own column, and converted
// per record as schema.Convert converts them.
//
// A non-empty cond (a focus's query.Focus.Bound, over all_records'
// columns) is ANDed into the innermost WHERE, beside the
// source and app, before any field is read; its arguments condArgs follow
// the source and app arguments.
func (e *Engine) Relation(source, app string, tests bool, cols []schema.Field, cond string, condArgs []any) (string, []any) {
	var args []any
	q := relation(source, app, tests, cols, cond, nil, func(v string) string {
		args = append(args, v)
		return "?"
	})
	return q, append(args, condArgs...)
}

// relation is Relation with each compared value written by bind: a
// parameter, or a literal for a view. cond's own values are already in it.
// extra names all_records columns the table model reads (its identity
// columns), passed through after _text.
func relation(source, app string, tests bool, cols []schema.Field, cond string, extra []string, bind func(string) string) string {
	base := "_id, _time, _time_inherited, _app_key, _source, _raw, attributes"
	from := recordsView(tests)
	text := base + ", coalesce(try(decode(_raw)), CAST(_raw AS VARCHAR)) AS _text"
	if len(extra) > 0 {
		text += ", " + strings.Join(extra, ", ")
	}
	where := " WHERE _source = " + bind(source)
	if app != "" && app != "*" {
		where += " AND _app_key = " + bind(app)
	}
	if cond != "" {
		where += " AND (" + cond + ")"
	}
	if len(cols) == 0 {
		return "SELECT " + text + " FROM " + from + where
	}
	base += ", _text"
	if len(extra) > 0 {
		base += ", " + strings.Join(extra, ", ")
	}
	// One parse of attributes per record extracts every field that has no
	// column of its own; a promoted field is its column, as JSON, so it
	// converts exactly as the attribute would.
	var ptrs, inner []string
	js := make([]string, len(cols))
	out := make([]string, len(cols))
	for i, f := range cols {
		j := "j" + itoa(i)
		if promoted(source, f.Path) {
			inner = append(inner, "to_json("+ident(f.Path)+") AS "+j)
			js[i] = j
		} else {
			ptrs = append(ptrs, lit(jsonPointer(f.Path)))
			js[i] = "js[" + itoa(len(ptrs)) + "] AS " + j
		}
		v := jsonConv(j, f)
		out[i] = v + " AS v" + itoa(i) + ", (" + present(j) + " AND " + v + " IS NULL) AS x" + itoa(i)
	}
	if len(ptrs) > 0 {
		inner = append(inner, "json_extract(attributes, ["+strings.Join(ptrs, ", ")+"]) AS js")
	}
	in := "SELECT " + text + ", " + strings.Join(inner, ", ") + " FROM " + from + where
	mid := "SELECT " + base + ", " + strings.Join(js, ", ") + " FROM (" + in + ")"
	return "SELECT " + base + ", " + strings.Join(out, ", ") + " FROM (" + mid + ")"
}

// promoted reports whether path is read from a column of its own
// (record.PromotedColumns) for records of source. The "span.kind" column is
// filled only for spans (record.PromotedOf), so a log's own span.kind field
// is read from its attributes.
func promoted(source, path string) bool {
	if path == "span.kind" && source != record.SourceOtel {
		return false
	}
	return slices.Contains(record.PromotedColumns, path)
}

func itoa(i int) string { return strconv.Itoa(i) }

// present is true when JSON value j is there and not empty: neither
// missing, null nor "" (schema.Convert's Empty).
func present(j string) string {
	return "coalesce(json_type(" + j + ") NOT IN ('NULL') AND NOT (json_type(" + j + ") = 'VARCHAR' AND json_extract_string(" + j + ", '$') = ''), false)"
}

// jsonConv is the SQL giving schema.Convert's value for JSON value j read as
// field f, from the kind of JSON value it is: a string as text, a number as
// json.Number, true and false as bool, an array as []any. NULL means
// missing, empty or not convertible.
func jsonConv(j string, f schema.Field) string {
	t := norm(f.Type)
	text := "json_extract_string(" + j + ", '$')"
	str := "(CASE WHEN " + text + " <> '' THEN " + conv(text, schema.TString, f) + " END)"
	jsonText := "CAST(" + j + " AS VARCHAR)"
	var integer, float, boolean, array string
	switch t {
	case schema.TString, schema.TJSON:
		integer, float, array = jsonText, jsonText, jsonText
		boolean = "CAST(CAST(" + j + " AS BOOLEAN) AS VARCHAR)"
	case schema.TInt:
		// A number that is not an integer literal fails strconv.ParseInt.
		integer, float, boolean, array = "CAST("+j+" AS BIGINT)", nullOf(t), nullOf(t), nullOf(t)
	default:
		integer = conv("CAST("+j+" AS BIGINT)", schema.TInt, f)
		float = conv("CAST("+j+" AS DOUBLE)", schema.TFloat, f)
		boolean = conv("CAST("+j+" AS BOOLEAN)", schema.TBool, f)
		array = nullOf(t)
	}
	return "(CASE json_type(" + j + ")" +
		" WHEN 'VARCHAR' THEN " + str +
		" WHEN 'BIGINT' THEN " + integer +
		// A non-negative integer is UBIGINT; past BIGINT it is read as a
		// float, as strconv.ParseInt would reject it.
		" WHEN 'UBIGINT' THEN (CASE WHEN TRY_CAST(" + j + " AS BIGINT) IS NOT NULL THEN " + integer + " ELSE " + float + " END)" +
		" WHEN 'DOUBLE' THEN " + float +
		" WHEN 'BOOLEAN' THEN " + boolean +
		" WHEN 'ARRAY' THEN " + array +
		" WHEN 'OBJECT' THEN " + array +
		" END)"
}

// runIDSQL is a stored row's run id (record.RunIDField in its attributes),
// the one stored value besides _id, _time, _time_inherited, _app_key and
// _source that _raw can't reproduce: the recorder adds it to plain-text
// records. Rebuild sets it back when the rebuilt fields lack it.
var runIDSQL = "json_extract_string(attributes, " + lit(jsonPointer(record.RunIDField)) + ")"

// carried are the columns of a stored row that Rebuild takes: _id, _time,
// _time_inherited, _app_key, _source, _raw and the run id (runIDSQL).
var carried = "_id, _time, _time_inherited, _app_key, _source, _raw, " + runIDSQL

// Records returns the records of all_records matching where (SQL over its
// columns), oldest _id first, rebuilt from _raw as they were first built.
func (e *Engine) Records(ctx context.Context, where string, args ...any) ([]record.Record, error) {
	return e.rowsToRecords(ctx, "SELECT "+carried+" FROM "+sessionSchema+"all_records WHERE "+where+" ORDER BY _id", args...)
}

// Context returns the log records just before and after the record with id
// anchor, in _id order, that share its run (runID != "") or else its app key:
// at most nBefore before and nAfter after, each oldest first. moreBefore and
// moreAfter report whether a further matching record exists beyond them.
// Spans are never part of the context. Values are bound, never spliced.
func (e *Engine) Context(ctx context.Context, anchor int, runID, app string, nBefore, nAfter int) (before, after []record.Record, moreBefore, moreAfter bool, err error) {
	match, arg := "_app_key = ?", app
	if runID != "" {
		match, arg = runIDSQL+" = ?", runID
	}
	side := func(cmp, order string, n int) ([]record.Record, bool, error) {
		q := "SELECT " + carried + " FROM " + sessionSchema + "all_records" +
			" WHERE _source = 'log' AND " + match + " AND _id " + cmp + " ? ORDER BY _id " + order + " LIMIT " + strconv.Itoa(n+1)
		recs, err := e.rowsToRecords(ctx, q, arg, int64(anchor))
		if err != nil {
			return nil, false, err
		}
		more := len(recs) > n
		if more {
			recs = recs[:n]
		}
		return recs, more, nil
	}
	if before, moreBefore, err = side("<", "DESC", nBefore); err != nil {
		return nil, nil, false, false, err
	}
	for i, j := 0, len(before)-1; i < j; i, j = i+1, j-1 {
		before[i], before[j] = before[j], before[i]
	}
	if after, moreAfter, err = side(">", "ASC", nAfter); err != nil {
		return nil, nil, false, false, err
	}
	return before, after, moreBefore, moreAfter, nil
}

// rowsToRecords rebuilds the records of a query returning _id, _time,
// _time_inherited, the app key, _source, _raw and the run id.
func (e *Engine) rowsToRecords(ctx context.Context, q string, args ...any) ([]record.Record, error) {
	rows, err := e.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	return e.scanRecords(rows)
}

// scanRecords rebuilds the records of rows (as for rowsToRecords) and
// closes them.
func (e *Engine) scanRecords(rows *sql.Rows) ([]record.Record, error) {
	defer rows.Close()
	var out []record.Record
	for rows.Next() {
		var id int64
		var tm sql.NullTime
		var inh sql.NullBool
		var app, src string
		var run sql.NullString
		var raw []byte
		if err := rows.Scan(&id, &tm, &inh, &app, &src, &raw, &run); err != nil {
			return nil, err
		}
		out = append(out, e.Rebuild(id, tm.Time, inh.Bool, app, src, string(raw), run.String))
	}
	return out, rows.Err()
}

// Rebuild is the record a stored row stands for: its line normalized again,
// with the row's id, time and app key, and its stored run id (runIDSQL; ""
// for none) when the line doesn't give one. A zero t means no time. A line
// that no longer normalizes, or normalizes as another source (the input
// config changed, or a record made by hand), keeps the row's source with no
// fields but the run id.
func (e *Engine) Rebuild(id int64, t time.Time, inherited bool, app, source, raw, runID string) record.Record {
	r, ok := e.rebuild(source, []byte(raw))
	if !ok || r.SourceOrLog() != source {
		r = record.Record{Source: source, Fields: map[string]any{}, Raw: []byte(raw)}
	}
	if _, has := r.Fields[record.RunIDField]; !has && runID != "" {
		r.Fields[record.RunIDField] = runID
	}
	r.Seq, r.AppKey, r.TimeInherited, r.Time = int(id), app, inherited, t
	return r
}

// Tallies merges the per-path tallies of source for one app ("" or "*":
// every app).
func (e *Engine) Tallies(source, app string) (map[string]schema.Tally, error) {
	every := app == "" || app == "*"
	rows, err := e.db.Query("SELECT path, CAST(sum(n) AS BIGINT), bit_or(kinds) FROM "+sessionSchema+"all_fields WHERE source = ? AND (? OR app_key = ?) GROUP BY path",
		source, every, app)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]schema.Tally{}
	for rows.Next() {
		var p string
		var n int64
		var k int32
		if err := rows.Scan(&p, &n, &k); err != nil {
			return nil, err
		}
		out[p] = schema.Tally{Count: int(n), Kinds: schema.KindSet(k)}
	}
	return out, rows.Err()
}

// MaxSeq is the highest per-day sequence stored for day, or 0 when it
// holds none.
func (e *Engine) MaxSeq(day int) (int, error) {
	var id *int64
	lo := int64(day) << 32
	if err := e.db.QueryRow("SELECT max(_id) FROM "+sessionSchema+"all_records WHERE _id >= ? AND _id < ?", lo, lo+1<<32).Scan(&id); err != nil {
		return 0, err
	}
	if id == nil {
		return 0, nil
	}
	return int(*id - lo), nil
}

// Count is how many records are stored.
func (e *Engine) Count() (int, error) {
	var n int
	if err := e.db.QueryRow("SELECT count(*) FROM " + sessionSchema + "all_records").Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

// Warn reports msg to the user through the engine's warn function.
func (e *Engine) Warn(msg string) { e.warn(msg) }

// Failed reports whether a file write failed this session, sending later
// records to memory.
func (e *Engine) Failed() bool {
	e.wmu.Lock()
	defer e.wmu.Unlock()
	return e.failed
}
