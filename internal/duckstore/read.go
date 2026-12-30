package duckstore

import (
	"bytes"
	"context"
	"database/sql"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jimbeveridge/loghorn/internal/ghjob"
	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/schema"
	"github.com/jimbeveridge/loghorn/internal/textformat"
)

var bg = context.Background()

// Relation is a SELECT over the records of source and app ("" or "*": every
// app) in one mode: the test records when tests, else the app's. Its columns are _id, _time, _time_inherited, _app_key, _source, _raw
// (the bytes), attributes (the stored JSON, for runIDSQL; read it only for
// the rows shown, as parsing it is costly), _text (_raw as text for
// searching; escaped where it is not valid UTF-8), then for each field i: vi, the value converted to cols[i].Type (NULL when
// missing, empty or not convertible), and xi, true when the value is present
// but not convertible ("bad"). Values are read from the attributes JSON, or
// from the field's own column where it holds the same value (storedRead), and
// converted per record as schema.Convert converts them.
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
	// One parse of attributes per record extracts every field read from
	// JSON. A field the records table holds as a column (storedRead) is
	// read from it: a filter on a bare column (readColumn,
	// readColumnOrBad) reaches the scan; one read column first
	// (readColumnElseJSON) skips the parse where the column has a value.
	var ptrs, inner []string
	mids := make([]string, len(cols))
	out := make([]string, len(cols))
	for i, f := range cols {
		j, c, n := "j"+itoa(i), "c"+itoa(i), itoa(i)
		fromJSON := func() {
			ptrs = append(ptrs, lit(jsonPointer(f.Path)))
			mids[i] = "js[" + itoa(len(ptrs)) + "] AS " + j
		}
		// A log's line as emitted is read from the line itself, whatever
		// type the schema gives it; it is never bad.
		if schema.IsOriginal(source, f.Path) {
			mids[i] = schema.OriginalSQL("_text", "attributes") + " AS " + c
			out[i] = c + " AS v" + n + ", false AS x" + n
			continue
		}
		col, form := readOf(source, f)
		if form != readJSON {
			ref := ident(col)
			if col == "severity_number" {
				// An INTEGER, where a field of type int is a BIGINT. A
				// filter on it still runs in the scan, as an expression.
				ref = "CAST(" + ref + " AS BIGINT)"
			}
			inner = append(inner, ref+" AS "+c)
		}
		switch form {
		case readColumn:
			mids[i] = c
			out[i] = c + " AS v" + n + ", false AS x" + n
			continue
		case readPromotedJSON:
			// The column as JSON, so it converts exactly as the attribute
			// would.
			mids[i] = "to_json(" + c + ") AS " + j
		case readColumnOrBad, readColumnElseJSON:
			// The JSON is needed only where the column is NULL: a lazy
			// extraction of its own, not a place in the shared one, which
			// every row pays for before any filter.
			mids[i] = c + ", (CASE WHEN " + c + " IS NULL THEN json_extract(attributes, " + lit(jsonPointer(f.Path)) + ") END) AS " + j
		default:
			fromJSON()
		}
		v := jsonConv(j, f)
		bad := present(j) + " AND " + v + " IS NULL"
		switch form {
		case readColumnOrBad:
			v, bad = c, c+" IS NULL AND "+bad
		case readColumnElseJSON:
			v, bad = "(CASE WHEN "+c+" IS NOT NULL THEN "+c+" ELSE "+v+" END)", c+" IS NULL AND "+bad
		}
		out[i] = v + " AS v" + n + ", (" + bad + ") AS x" + n
	}
	if len(ptrs) > 0 {
		inner = append(inner, "json_extract(attributes, ["+strings.Join(ptrs, ", ")+"]) AS js")
	}
	in := "SELECT " + strings.Join(append([]string{text}, inner...), ", ") + " FROM " + from + where
	mid := "SELECT " + base + ", " + strings.Join(mids, ", ") + " FROM (" + in + ")"
	return "SELECT " + base + ", " + strings.Join(out, ", ") + " FROM (" + mid + ")"
}

// How relation reads a field (storedRead).
const (
	// readJSON: from the attributes JSON.
	readJSON = iota
	// readColumn: the column is the value, never bad. For a promoted column
	// that is every value the field can hold; for a level and a span's
	// status and IDs, every one the writer makes (storedRead).
	readColumn
	// readPromotedJSON: the column as JSON, converted as the attribute
	// would be: a promoted column whose type is not the field's.
	readPromotedJSON
	// readColumnOrBad: the column is the value; where it is NULL, the JSON
	// tells whether the value is bad.
	readColumnOrBad
	// readColumnElseJSON: a non-NULL column is the value; where it is NULL
	// the value is read from JSON. For a column that holds the field's value
	// whenever it holds one, but not every value the field can hold.
	readColumnElseJSON
)

// readOf is storedRead; a test replaces it to compare with reading JSON.
var readOf = storedRead

// durationField is how the duration_ms column is filled from a span's field
// (row), so that the column is what relation's JSON read of a float field
// gives.
var durationField = schema.Field{Path: "duration_ms", Type: schema.TFloat}

// storedRead is the column relation reads field f of source from, and how
// (readJSON: from attributes alone). Each column is used only where row
// fills it with exactly the value the JSON read gives:
//   - a promoted column (promoted) is the field's value by definition,
//     resource first; it is never "", so it is read as it is when its type
//     is the field's.
//   - duration_ms of a span is schema.Convert's float (durationField).
//   - severity_text and severity_number hold a log's level, a string and an
//     integer: only package record writes the two fields (setLevel), and no
//     span has either. The text is read bare and the number through a cast to
//     BIGINT (relation); a filter on either reaches the scan. A value of
//     another kind would be NULL.
//   - a span's status is a string ("error", "ok") or missing, and is read
//     bare too, so a query for errors reads no attributes. A value of another
//     kind (a span attribute named status, on a span with none of its own)
//     leaves the column, and so the field, NULL; attributes still hold it. A
//     log's status is a field of its own (an HTTP status, say): read from JSON.
//   - a span's IDs (record.SpanIDs; NormalizeSpan writes them normalized)
//     hold the field when it is a string, and are read bare too. A value of
//     another kind, or an ID that doesn't normalize (all zeros, as some tools
//     write a root's parent), leaves the column, and so the field, NULL, from
//     any source; its raw value stays in attributes.
//   - a log's message holds the field when it is a string, and is read
//     column first (readColumnElseJSON): a JSON log may carry a number or a
//     bool as its message, and the Logs table must show it.
//
// A log's trace and span IDs are normalized from other fields (trace,
// spanId), a span's message column holds its name, and a log's duration_ms
// column is empty: those are read from JSON. (The SQL table model reads a
// log's IDs from their columns all the same: isLogID.)
func storedRead(source string, f schema.Field) (string, int) {
	t := norm(f.Type)
	text := t == schema.TString || t == schema.TJSON
	if promoted(source, f.Path) {
		if text && f.Path != "process.pid" || t == schema.TInt && f.Path == "process.pid" {
			return f.Path, readColumn
		}
		return f.Path, readPromotedJSON
	}
	spans := source == record.SourceOtel
	switch f.Path {
	case "duration_ms":
		if spans && t == schema.TFloat {
			return f.Path, readColumnOrBad
		}
	case "severity_text":
		if text {
			return f.Path, readColumn
		}
	case "severity_number":
		if t == schema.TInt {
			return f.Path, readColumn
		}
	case "status":
		if text && spans {
			return f.Path, readColumn
		}
	case "message":
		if text && !spans {
			return f.Path, readColumnElseJSON
		}
	case "trace_id", "span_id", "parent_span_id":
		if text && spans {
			return f.Path, readColumn
		}
	}
	return "", readJSON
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

// ModeRecords is Records over one mode's records (RecordsView(tests)): test
// data when tests is true, app data otherwise.
func (e *Engine) ModeRecords(ctx context.Context, tests bool, where string, args ...any) ([]record.Record, error) {
	return e.rowsToRecords(ctx, "SELECT "+carried+" FROM "+recordsView(tests)+" WHERE "+where+" ORDER BY _id", args...)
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
// for none) when the line doesn't give one. A zero t means no time. Unless
// inherited, t is also what a time the line prints only in part, or without
// a zone, resolves to, so that the record equals the one first stored. A line
// that no longer normalizes, or normalizes as another source (the input
// config changed, or a record made by hand), keeps the row's source with no
// fields but the run id. A GitHub line an earlier loghorn gave an INFO of its
// own has no level (madeUpLevel).
func (e *Engine) Rebuild(id int64, t time.Time, inherited bool, app, source, raw, runID string) record.Record {
	var ref textformat.Reference
	if !inherited && !t.IsZero() {
		ref = textformat.Reference{Time: t, Exact: true}
	}
	r, ok := e.rebuild(source, []byte(raw), ref)
	if !ok || r.SourceOrLog() != source {
		r = record.Record{Source: source, Fields: map[string]any{}, Raw: []byte(raw)}
	}
	if madeUpLevel(r) {
		delete(r.Fields, "severity_text")
		delete(r.Fields, "severity_number")
	}
	if _, has := r.Fields[record.RunIDField]; !has && runID != "" {
		r.Fields[record.RunIDField] = runID
	}
	r.Seq, r.AppKey, r.TimeInherited, r.Time = int(id), app, inherited, t
	return r
}

// madeUpLevel reports whether r is a job log line stored before schema 6 with
// the "severity":"INFO" that ghjob.LogEntries then wrote into every line
// without a marker. A line stored since says severity_text, and only when it
// has a marker, so this can go once no record from before is kept. It works
// only when a record is read back: an old GitHub capture imported since is
// stored with INFO in its level columns, which SQL and filters see, and is
// shown with none.
func madeUpLevel(r record.Record) bool {
	return r.Fields["severity_text"] == "INFO" && r.Fields["labels.schema"] == ghjob.EntriesStream &&
		bytes.Contains(r.Raw, []byte(`"severity":"INFO"`))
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
