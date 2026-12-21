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

// SQLResult is the answer to a SQL query: its column names and at most the
// asked number of rows, as export values. Truncated is true when the query
// had more rows.
type SQLResult struct {
	Columns   []string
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

// SQL runs a read-only query over the table model of query.SQLHeader, in
// opt's mode:
// logs and spans, built from the stored records and the schema inferred now,
// and loghorn.favorites, one row per favorite of favs (of logs or spans). Anything but one
// query over those tables is refused. At most max rows are read: the row cap
// is part of the query, and a query it cannot wrap is refused.
func (s *Store) SQL(ctx context.Context, q string, max int, favs []SQLFavorite, opt SQLOptions) (SQLResult, error) {
	q = strings.TrimRight(q, "; \t\r\n\f\v")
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
		return SQLResult{}, err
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
	var res SQLResult
	err = s.e.WithModel(ctx, core, views, func() error {
		return s.e.ReadOnly(ctx, func(conn *sql.Conn) error {
			if err := duckstore.CheckReadOnly(ctx, conn, q); err != nil {
				return err
			}
			// DuckDB builds the whole answer before the first row is read,
			// so the row cap goes into the query. Text the wrapper cannot
			// hold (such as a comment after a ;) is refused, never run
			// without the cap.
			run := "SELECT * FROM (\n" + q + "\n) LIMIT " + strconv.Itoa(max+1)
			if duckstore.CheckReadOnly(ctx, conn, run) != nil {
				return errTrailingText
			}
			rows, err := conn.QueryContext(ctx, run)
			if err != nil {
				return unwrapLines(err)
			}
			defer rows.Close()
			if res.Columns, err = rows.Columns(); err != nil {
				return err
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
					return err
				}
				for i, v := range vals {
					vals[i] = duckstore.SQLValue(v)
					if f, ok := vals[i].(float64); ok {
						vals[i] = query.Round15(f) // as exports round computed numbers
					}
				}
				res.Rows = append(res.Rows, vals)
			}
			return unwrapLines(rows.Err())
		})
	})
	return res, dottedHint(err, q, tables)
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
		if !duckstore.FavoriteText(t) {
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
// are stored. It reads span_id and the time column only, and the time bound
// prunes archives (TestDedupQueryPrunesArchives).
func StoredSpansSQL(ids []string, from, to time.Time) string {
	quoted := make([]string, len(ids))
	for i, id := range ids {
		quoted[i] = "'" + strings.ReplaceAll(id, "'", "''") + "'"
	}
	const ts = "2006-01-02 15:04:05.999999-07:00"
	return "SELECT span_id FROM spans\nWHERE span_id IN (" + strings.Join(quoted, ", ") + ")\n" +
		"  AND time >= TIMESTAMPTZ '" + from.UTC().Format(ts) + "'\n" +
		"  AND time <  TIMESTAMPTZ '" + to.UTC().Format(ts) + "'"
}
