package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jimbeveridge/loghorn/internal/duckstore"
	"github.com/jimbeveridge/loghorn/internal/query"
	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/schema"
)

// SQLResult is the answer to a SQL query: its columns' names and DuckDB types
// and at most the asked number of rows, as export values. Truncated is true
// when the query had more rows.
type SQLResult struct {
	Columns   []string
	Types     []string // one per column, as "BIGINT"
	Rows      [][]any
	Truncated bool
}

// SQLTimeout bounds one SQL query whose context has no deadline. The query
// holds the store's read lock, so this is also how long it can keep an
// archive, and every reader queued behind that archive, waiting.
const SQLTimeout = 10 * time.Second

// MaxSQLTimeout is the longest a caller may let one SQL query run (the
// deadline /api/sql sets from its request), for that same reason.
const MaxSQLTimeout = 60 * time.Second

// ErrSQLBusy is a query whose time ran out while it waited for others that
// need another table model: the other mode's, or one of changed fields.
var ErrSQLBusy = duckstore.ErrModelBusy

// errTrailingText is the answer to a query the row cap cannot wrap: most
// often text after it, but any statement that can't run as a subquery.
var errTrailingText = errors.New("the query can't take the row cap: it must be one SELECT that works as a subquery, with nothing after it (not even a comment)")

// SQLFavorite is a favorite as loghorn.favorites lists it: Scope is app or
// global, App the app of an app favorite, URL its page link.
type SQLFavorite struct {
	ID, Name, Description, Scope, App string
	Query                             query.Query
	URL                               string
}

// SQLOptions is how SQL builds the table model: Tests picks the mode (test
// records and processes in logs, spans and loghorn.instances, else app
// ones); BaseBranch is the repo's base branch, "" for "main".
type SQLOptions struct {
	Tests      bool
	BaseBranch string
}

// SQL runs a read-only query over the table model of 'loghorn help query sql', in
// opt's mode:
// logs and spans, built from the stored records and the schema inferred now,
// and loghorn.favorites, one row per favorite of favs (of logs or spans). Anything but one
// query over those tables is refused. At most max rows are read: the row cap
// is part of the query, and a query it cannot wrap is refused.
func (s *Store) SQL(ctx context.Context, q string, max int, favs []SQLFavorite, opt SQLOptions) (SQLResult, error) {
	q = trimSQL(q)
	var res SQLResult
	columns := 0 // of a result that ran out of memory
	err := s.withSQLModel(ctx, q, favs, opt, func(ctx context.Context) error {
		done := false
		err := s.e.ReadOnly(ctx, func(conn *sql.Conn) error {
			if err := duckstore.CheckReadOnly(ctx, conn, q); err != nil {
				return err
			}
			// DuckDB builds the whole answer before the first row is read,
			// so the row cap goes into the query. Text the wrapper cannot
			// hold (such as a comment after a ;) is refused, never run
			// without the cap.
			if duckstore.CheckReadOnly(ctx, conn, capped(q, max)) != nil {
				return errTrailingText
			}
			var err error
			res, done, err = runTopN(ctx, conn, q, max)
			return err
		})
		if done || err != nil {
			return err
		}
		// A transaction of its own: a failed step has ended the first.
		err = s.e.ReadOnly(ctx, func(conn *sql.Conn) (err error) {
			res, err = runCapped(ctx, conn, q, max)
			return err
		})
		if outOfMemory(err) {
			columns = s.countColumns(ctx, q)
		}
		return err
	})
	return res, memoryHint(err, q, columns)
}

// trimSQL drops the semicolons and space a query may end with.
func trimSQL(q string) string { return strings.TrimRight(q, "; \t\r\n\f\v") }

// withSQLModel builds SQL's table model (favs, opt's mode), takes the
// store's read lock and calls fn while the model is in place; fn opens its
// own read-only transactions (s.e.ReadOnly) and must run q, already trimmed
// by trimSQL, only after duckstore.CheckReadOnly has passed it. A ctx with
// no deadline gets SQLTimeout. fn's error comes back with dottedHint's hint.
func (s *Store) withSQLModel(ctx context.Context, q string, favs []SQLFavorite, opt SQLOptions, fn func(ctx context.Context) error) error {
	// A favorite whose text no literal can hold is left out before its
	// paths can reach the tables' DDL. One of a source no table holds (the
	// retired runs source) is left out without a word: it stays saved.
	var valid []SQLFavorite
	for _, f := range favs {
		if _, ok := record.ParseSource(f.Query.Source); !ok {
			continue
		}
		if favoriteTextOK(f) {
			valid = append(valid, f)
		} else {
			s.warnFavorite(f.ID)
		}
	}
	tables, err := s.modelTables(valid)
	if err != nil {
		return err
	}
	fields := map[string][]schema.Field{}
	for _, t := range tables {
		fields[t.Source] = t.Fields
	}
	base := opt.BaseBranch
	if base == "" {
		base = "main"
	}
	model := duckstore.Model{Tables: tables, Tests: opt.Tests, BaseBranch: base}
	bodies := map[string]string{} // by id: the body of each favorite view
	owner := map[string]int{}     // by id: the row whose view it is
	for _, f := range valid {
		src := sourceOf(f.Query)
		sch := schema.Schema{Source: src, Fields: fields[src]}
		row, ok := favoriteRow(f, sch)
		if !ok {
			continue
		}
		if body := favoriteView(f, row); body != "" {
			if _, dup := bodies[f.ID]; !dup {
				bodies[f.ID] = body
				owner[f.ID] = len(model.Favorites)
			}
		}
		model.Favorites = append(model.Favorites, row)
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, SQLTimeout)
		defer cancel()
	}
	for id, body := range keepReadOnly(ctx, s.e.DB(), bodies, func(m string) { s.warnOnce("view "+m, m) }) {
		model.Favorites[owner[id]].View = body
	}
	core, views := duckstore.ModelDDL(model)
	defer s.read()()
	err = s.e.WithModel(ctx, core, views, func() error { return fn(ctx) })
	return dottedHint(err, q, tables)
}

// wrapSQL is q inside a wrapper (prefix, q, suffix) that CheckReadOnly
// passes, else errTrailingText: text the wrapper cannot hold (such as a
// comment after a ;) is refused, never run without the wrapper.
func wrapSQL(ctx context.Context, conn *sql.Conn, prefix, q, suffix string) (string, error) {
	run := prefix + "\n" + q + "\n" + suffix
	if duckstore.CheckReadOnly(ctx, conn, run) != nil {
		return "", errTrailingText
	}
	return run, nil
}

// ErrNoTraceID is SQLTraceIDs' answer to a query with no trace_id column.
var ErrNoTraceID = errors.New("the query must return a trace_id column: it picks the traces, and loghorn reads each one whole")

// SQLTraceIDs runs q over SQL's table model (same checks, same refusals)
// and returns the distinct, normalized trace IDs of its trace_id column
// (found case-insensitively; else ErrNoTraceID), NULL, empty and all-zero
// dropped, at most max+1 of them in no set order, so a caller can tell a set
// over max. matched is how many distinct IDs q returns in all.
// The caller passes max (trace.AggCap): package store can't import
// internal/trace, a cycle through trace's in-package tests.
func (s *Store) SQLTraceIDs(ctx context.Context, q string, favs []SQLFavorite, opt SQLOptions, max int) (ids []string, matched int, err error) {
	q = trimSQL(q)
	err = s.withSQLModel(ctx, q, favs, opt, func(ctx context.Context) error {
		return s.e.ReadOnly(ctx, func(conn *sql.Conn) error {
			if err := duckstore.CheckReadOnly(ctx, conn, q); err != nil {
				return err
			}
			probe, err := wrapSQL(ctx, conn, "SELECT * FROM (", q, ") LIMIT 0")
			if err != nil {
				return err
			}
			rows, err := conn.QueryContext(ctx, probe)
			if err != nil {
				return unwrapLines(err)
			}
			cols, err := rows.Columns()
			rows.Close()
			if err != nil {
				return err
			}
			col := ""
			for _, c := range cols {
				if strings.EqualFold(c, "trace_id") {
					col = c
					break
				}
			}
			if col == "" {
				return ErrNoTraceID
			}
			// Normalize and drop empty IDs in SQL, before the LIMIT: filtered in Go
			// afterwards, max+1 rows could shrink to max and hide a set over max.
			qc := `"` + strings.ReplaceAll(col, `"`, `""`) + `"`
			run, err := wrapSQL(ctx, conn,
				"SELECT trace_id, count(*) OVER () FROM (SELECT DISTINCT lower(trim(CAST("+qc+" AS VARCHAR))) AS trace_id FROM (",
				q, ")) WHERE NOT regexp_full_match(trace_id, '0*') LIMIT "+strconv.Itoa(max+1))
			if err != nil {
				return err
			}
			rows, err = conn.QueryContext(ctx, run)
			if err != nil {
				return unwrapLines(err)
			}
			defer rows.Close()
			seen := map[string]bool{}
			read := 0
			for rows.Next() {
				var id string
				if err := rows.Scan(&id, &matched); err != nil {
					return err
				}
				read++
				if n := record.NormalizeTraceID(id); n != "" && !seen[n] {
					seen[n] = true
					ids = append(ids, n)
				}
			}
			if err := rows.Err(); err != nil {
				return unwrapLines(err)
			}
			if read <= max {
				matched = len(ids) // every row read: the count after normalizing
			}
			return nil
		})
	})
	if err != nil {
		return nil, 0, err
	}
	return ids, matched, nil
}

// countColumns is how many columns q's result has, without running q, or 0
// when that can't be told (ctx has ended, say).
func (s *Store) countColumns(ctx context.Context, q string) (n int) {
	err := s.e.ReadOnly(ctx, func(conn *sql.Conn) error {
		return conn.QueryRowContext(ctx, "SELECT count(*) FROM (DESCRIBE\n"+q+"\n)").Scan(&n)
	})
	if err != nil {
		return 0
	}
	return n
}

// capped is q as SQL runs it: at most max+1 rows, one more than it returns,
// to tell whether there are more.
func capped(q string, max int) string {
	return "SELECT * FROM (\n" + q + "\n) LIMIT " + strconv.Itoa(max+1)
}

// runCapped runs q under the row cap max.
func runCapped(ctx context.Context, conn *sql.Conn, q string, max int) (SQLResult, error) {
	rows, err := conn.QueryContext(ctx, capped(q, max))
	if err != nil {
		return SQLResult{}, unwrapLines(err)
	}
	defer rows.Close()
	var res SQLResult
	if res.Columns, err = rows.Columns(); err != nil {
		return SQLResult{}, err
	}
	types, err := rows.ColumnTypes()
	if err != nil {
		return SQLResult{}, err
	}
	for _, t := range types {
		res.Types = append(res.Types, t.DatabaseTypeName())
	}
	for rows.Next() {
		if len(res.Rows) == max {
			res.Truncated = true
			break
		}
		vals := make([]any, len(res.Columns))
		ptrs := make([]any, len(vals))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return SQLResult{}, err
		}
		for i, v := range vals {
			vals[i] = duckstore.SQLValue(v)
			if f, ok := vals[i].(float64); ok {
				vals[i] = query.Round15(f) // as exports round computed numbers
			}
		}
		res.Rows = append(res.Rows, vals)
	}
	return res, unwrapLines(rows.Err())
}

// topNFailed is told why a query FindTopN split ran as written after all; a
// test replaces it.
var topNFailed = func(q string, err error) {}

// runTopN runs q in the two steps of duckstore.TopN when it has that shape.
// ok is false when it hasn't, or when a step fails: the query then runs as
// written, so its caller sees the error of its own text. Only an ended ctx
// is an error here. Both steps run on conn, whose transaction gives them the
// same records and the same now(); a failed step aborts that transaction.
func runTopN(ctx context.Context, conn *sql.Conn, q string, max int) (res SQLResult, ok bool, err error) {
	top, ok := duckstore.FindTopN(ctx, conn, q, max+1)
	if !ok {
		return SQLResult{}, false, ctx.Err()
	}
	// The guard passed q, not the text Rows makes of it by the parser's
	// positions, so that is checked too, with no ids: integers can't change
	// how the rest reads, and parsing 100,000 of them is slow.
	rows := top.Rows(nil)
	err = duckstore.CheckReadOnly(ctx, conn, rows)
	if err == nil {
		err = duckstore.CheckReadOnly(ctx, conn, capped(rows, max))
	}
	var ids []int64
	if err == nil {
		ids, err = queryIDs(ctx, conn, top.IDs)
	}
	if err == nil {
		res, err = runCapped(ctx, conn, top.Rows(ids), max)
	}
	if err == nil {
		return res, true, nil
	}
	if ctx.Err() != nil {
		return SQLResult{}, false, err
	}
	topNFailed(q, err)
	return SQLResult{}, false, nil
}

// queryIDs is the one BIGINT column q returns.
func queryIDs(ctx context.Context, conn *sql.Conn, q string) ([]int64, error) {
	rows, err := conn.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// modelTables is the logs and spans tables, each with its source's schema
// over every app, the fixed fields, and a string field for every path a
// favorite of that source names (in a filter, an alternative or its saved
// columns) that the schema lacks, so every favorite's where_sql binds.
func (s *Store) modelTables(favs []SQLFavorite) ([]duckstore.ModelTable, error) {
	var out []duckstore.ModelTable
	for _, src := range []string{record.SourceLog, record.SourceOtel} {
		inferred, err := s.Schema("*", src)
		if err != nil {
			return nil, err
		}
		sch := duckstore.WithFixed(schema.Effective(inferred, nil))
		have := map[string]bool{}
		for _, f := range sch.Fields {
			have[f.Path] = true
		}
		add := func(path string) {
			if path != "" && !have[path] {
				have[path] = true
				sch.Fields = append(sch.Fields, schema.Field{Path: path, Type: schema.TString})
			}
		}
		for _, f := range favs {
			if sourceOf(f.Query) != src {
				continue
			}
			for _, fl := range f.Query.Filters {
				add(fl.Field)
				for _, a := range fl.Or {
					add(a.Field)
				}
			}
			for _, c := range f.Query.Columns {
				add(c)
			}
		}
		out = append(out, duckstore.ModelTable{Source: src, Fields: sch.Fields})
	}
	return out, nil
}

// sourceOf is q's source: record.SourceOtel or record.SourceLog.
func sourceOf(q query.Query) string {
	if src, ok := record.ParseSource(q.Source); ok && src != record.SourceLog {
		return src
	}
	return record.SourceLog
}

// favoriteRow is f's row of loghorn.favorites, its where_sql compiled
// against s, the model's schema of f's source ("" when it doesn't compile).
// It is false when a text of f is not valid UTF-8 or holds a NUL byte: no
// literal can hold it, so the row is left out.
func favoriteRow(f SQLFavorite, s schema.Schema) (duckstore.ModelFavorite, bool) {
	if !favoriteTextOK(f) {
		return duckstore.ModelFavorite{}, false
	}
	q := f.Query
	row := duckstore.ModelFavorite{
		ID: f.ID, Name: f.Name, Description: f.Description, Scope: f.Scope, App: f.App,
		Table: "logs", RangeFrom: q.Range.From, RangeTo: q.Range.To, URL: f.URL,
		Columns: q.Columns,
	}
	if sourceOf(q) == record.SourceOtel {
		row.Table = "spans"
	}
	if row.RangeFrom == "" || row.RangeFrom == "this-run" {
		row.RangeFrom = "all"
	}
	if row.RangeTo == "" {
		row.RangeTo = "now"
	}
	if w, err := query.WhereSQL(q, s); err == nil {
		row.WhereSQL = w
	}
	return row, true
}

// favoriteTextOK reports whether every text of f (its paths, values and
// saved columns included) can be a literal or identifier in the model's DDL.
func favoriteTextOK(f SQLFavorite) bool {
	q := f.Query
	texts := []string{f.ID, f.Name, f.Description, f.Scope, f.App, f.URL, q.Search, q.Range.From, q.Range.To}
	texts = append(texts, q.Columns...)
	for _, fl := range q.Filters {
		for _, g := range append([]query.Filter{fl}, fl.Or...) {
			texts = append(texts, g.Field, g.Op)
			texts = append(texts, g.Values...)
		}
	}
	for _, t := range texts {
		if !duckstore.SQLText(t) {
			return false
		}
	}
	return true
}

// warnFavorite warns, once per id, that favorite id was left out of
// loghorn.favorites.
func (s *Store) warnFavorite(id string) {
	s.warnOnce("text "+id, fmt.Sprintf("loghorn.favorites leaves out favorite %q: a text holds a NUL byte or is not valid UTF-8", id))
}

// warnOnce warns msg the first time it is called with key.
func (s *Store) warnOnce(key, msg string) {
	s.mu.Lock()
	if s.favWarned == nil {
		s.favWarned = map[string]bool{}
	}
	first := !s.favWarned[key]
	s.favWarned[key] = true
	s.mu.Unlock()
	if first {
		s.warn(msg)
	}
}

// favoriteView is the body of f's view favorites."<id>" (row is f's row of
// loghorn.favorites): seq, "time", app_key, "service.instance.id" and f's
// saved columns, of the rows of row.Table that row.WhereSQL selects. A saved
// column that is one of the first four (in any case), repeats one, or has no
// column of its own (query.FieldIdent) is left out. Only a global favorite
// with saved columns and a where_sql has a view; for any other it is "".
func favoriteView(f SQLFavorite, row duckstore.ModelFavorite) string {
	if f.Scope != "global" || len(f.Query.Columns) == 0 || row.WhereSQL == "" {
		return ""
	}
	cols := []string{"seq", `"time"`, "app_key", `"service.instance.id"`}
	seen := map[string]bool{"seq": true, "time": true, "app_key": true, "service.instance.id": true}
	for _, c := range f.Query.Columns {
		id, err := query.FieldIdent(c)
		if err != nil || seen[strings.ToLower(c)] {
			continue
		}
		seen[strings.ToLower(c)] = true
		cols = append(cols, id)
	}
	return "SELECT " + strings.Join(cols, ", ") + " FROM memory.main." + row.Table + " WHERE (" + row.WhereSQL + ")"
}

// keepReadOnly is the bodies, by id, that duckstore.CheckReadOnly passes (it
// parses them and binds nothing), so a favorite view can read only what a
// query from the command line can. It calls warn once for each body it drops.
func keepReadOnly(ctx context.Context, db *sql.DB, bodies map[string]string, warn func(string)) map[string]string {
	out := map[string]string{}
	for id, body := range bodies {
		if err := duckstore.CheckReadOnly(ctx, db, body); err != nil {
			if ctx.Err() == nil {
				warn(fmt.Sprintf("SQL leaves out the view of favorite %q: %v", id, err))
			}
			continue
		}
		out[id] = body
	}
	return out
}

// StoredSpansSQL is the SQL a stored GitHub import asks /api/sql (in test
// mode) to learn which of ids, span IDs of spans that started in [from, to),
// are stored. Job span IDs can be worked out from the job's number, so a file
// or a job's log could name one: a span an artifact holds doesn't count, nor
// one that came as a log line or from a folder (HoldsRunSQL). That read of
// attributes comes after the materialized rows, so it parses only those whose
// ID matched; the time bound prunes archives (TestDedupQueryPrunesArchives).
func StoredSpansSQL(ids []string, from, to time.Time) string {
	quoted := make([]string, len(ids))
	for i, id := range ids {
		quoted[i] = "'" + strings.ReplaceAll(id, "'", "''") + "'"
	}
	const ts = "2006-01-02 15:04:05.999999-07:00"
	return "WITH found AS MATERIALIZED (\nSELECT span_id, attributes FROM spans\nWHERE span_id IN (" + strings.Join(quoted, ", ") + ")\n" +
		"  AND time >= TIMESTAMPTZ '" + from.UTC().Format(ts) + "'\n" +
		"  AND time <  TIMESTAMPTZ '" + to.UTC().Format(ts) + "')\n" +
		"SELECT span_id FROM found WHERE json_exists(attributes, '/" + duckstore.ArtifactResourceKey + "') IS NOT TRUE\n" +
		"  AND NOT " + duckstore.HoldsRunSQL
}

// StoredImportsSQL is the SQL an import asks /api/sql to learn what the import
// records say is stored, as distinct rows of a kind and an id: "started" and
// "finished" with an artifact's ID ("empty" for one finished with no telemetry
// in it, whose record is below INFO, 9), and a loghorn.run.id a finished import
// stored: "run" from an artifact, "local" from a folder or file. Those rows
// also have the seq of the import's start record (first; the start of the day
// when that has expired) and of its finish record (last): what it stored lies
// between them (HeldRunsSQL). A row that holds a job's ID, whatever its value, is a job's log line that claims to be
// an import record, and doesn't count.
const StoredImportsSQL = `WITH found AS MATERIALIZED (
SELECT seq, "service.instance.id" AS import, attributes, severity_number FROM logs WHERE "otel.scope.name" = '` + duckstore.ImportScope + `'),
marks AS MATERIALIZED (
SELECT attributes ->> '/event.name' AS event, attributes ->> '/` + duckstore.ArtifactResourceKey + `' AS artifact,
  attributes -> '/` + duckstore.ImportRunIDs + `' AS runs, severity_number, seq, import
FROM found
WHERE NOT ` + duckstore.HoldsJobSQL + `),
starts AS MATERIALIZED (
SELECT import, min(seq) AS first FROM marks WHERE event = '` + duckstore.ImportStarted + `' GROUP BY import)
SELECT DISTINCT kind, id, first, last FROM (
SELECT 'started' AS kind, artifact AS id, 0 AS first, 0 AS last FROM marks WHERE event = '` + duckstore.ImportStarted + `'
UNION ALL
SELECT CASE WHEN severity_number < 9 THEN 'empty' ELSE 'finished' END, artifact, 0, 0 FROM marks WHERE event = '` + duckstore.ImportFinished + `'
UNION ALL
SELECT CASE WHEN artifact IS NULL THEN 'local' ELSE 'run' END, unnest(json_extract_string(runs, '$[*]')), coalesce(starts.first, (seq >> 32) << 32), seq
FROM marks LEFT JOIN starts USING (import) WHERE event = '` + duckstore.ImportFinished + `' AND json_type(runs) = 'ARRAY')
WHERE id IS NOT NULL`

// HeldRunsSQL is the SQL an import asks /api/sql, in one mode, to learn which
// loghorn.run.ids that mode holds records of among ids, the first and last seq
// of earlier imports (StoredImportsSQL). An import's finish record is app data
// though serve may have stored its records as test data, or some of them.
func HeldRunsSQL(ids [][2]int64) string {
	cond := make([]string, len(ids))
	for i, r := range ids {
		cond[i] = fmt.Sprintf("seq BETWEEN %d AND %d", r[0], r[1])
	}
	in := "(" + strings.Join(cond, " OR ") + ")"
	return `SELECT DISTINCT coalesce(attributes ->> '/otel.resource.` + record.RunIDField + `', attributes ->> '/` + record.RunIDField + `') AS id FROM (
SELECT attributes FROM logs WHERE ` + in + ` AND "otel.scope.name" IS DISTINCT FROM '` + duckstore.ImportScope + `'
UNION ALL
SELECT attributes FROM spans WHERE ` + in + `)
WHERE id IS NOT NULL`
}
