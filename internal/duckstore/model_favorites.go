package duckstore

import (
	"strings"
	"unicode/utf8"
)

// Model is the SQL table model: the logs and spans tables and the favorites
// that loghorn.favorites lists.
type Model struct {
	Tables    []ModelTable
	Favorites []ModelFavorite
	// Tests is the mode: logs, spans and loghorn.instances hold only test
	// records (and test processes) when set, only app ones otherwise.
	// loghorn.fields covers both.
	Tests bool
	// BaseBranch is the repo's base branch, "" for "main".
	BaseBranch string
}

// ModelFavorite is one row of loghorn.favorites. An empty string and a nil
// (or empty) Columns read as NULL, except in ID, Name, Scope, Table,
// RangeFrom and RangeTo. Table is the model table the favorite selects from
// (logs or spans); WhereSQL is its search and filters as a condition over
// that table, "" when they don't compile for the model.
type ModelFavorite struct {
	ID, Name, Description, Scope, App, Table, WhereSQL, RangeFrom, RangeTo, URL string
	Columns                                                                     []string
	// View is the body of the favorite's own view; "" for none.
	View string
}

// favoriteColumns are loghorn.favorites' columns in order: each its name,
// SQL type and the literal of a favorite's value.
var favoriteColumns = []struct {
	name, typ string
	val       func(ModelFavorite) string
}{
	{"id", "VARCHAR", func(f ModelFavorite) string { return lit(f.ID) }},
	{"name", "VARCHAR", func(f ModelFavorite) string { return lit(f.Name) }},
	{"description", "VARCHAR", func(f ModelFavorite) string { return litOrNull(f.Description) }},
	{"scope", "VARCHAR", func(f ModelFavorite) string { return lit(f.Scope) }},
	{"app_key", "VARCHAR", func(f ModelFavorite) string { return litOrNull(f.App) }},
	{"source", "VARCHAR", func(f ModelFavorite) string { return lit(f.Table) }},
	{"where_sql", "VARCHAR", func(f ModelFavorite) string { return litOrNull(f.WhereSQL) }},
	{"range_from", "VARCHAR", func(f ModelFavorite) string { return lit(f.RangeFrom) }},
	{"range_to", "VARCHAR", func(f ModelFavorite) string { return lit(f.RangeTo) }},
	{"columns", "VARCHAR[]", func(f ModelFavorite) string { return listOrNull(f.Columns) }},
	{"url", "VARCHAR", func(f ModelFavorite) string { return litOrNull(f.URL) }},
}

// litOrNull is lit(s), or a VARCHAR NULL for "".
func litOrNull(s string) string {
	if s == "" {
		return "CAST(NULL AS VARCHAR)"
	}
	return lit(s)
}

// listOrNull is the VARCHAR[] literal of l, or a VARCHAR[] NULL when l is
// empty.
func listOrNull(l []string) string {
	if len(l) == 0 {
		return "CAST(NULL AS VARCHAR[])"
	}
	parts := make([]string, len(l))
	for i, s := range l {
		parts[i] = lit(s)
	}
	return "CAST([" + strings.Join(parts, ", ") + "] AS VARCHAR[])"
}

// SQLText reports whether s can be an identifier or a plain literal in the
// model's DDL: valid UTF-8 with no NUL byte.
//
// Every favorite text that reaches the DDL must pass it before the tables
// are built: filter fields and saved columns become model columns, not only
// literals, and one bad text would fail the whole core transaction and so
// every -sql query.
func SQLText(s string) bool {
	return utf8.ValidString(s) && strings.IndexByte(s, 0) < 0
}

// favoriteOK reports whether every text of f can be a literal.
func favoriteOK(f ModelFavorite) bool {
	for _, s := range append([]string{f.ID, f.Name, f.Description, f.Scope, f.App, f.Table, f.WhereSQL, f.RangeFrom, f.RangeTo, f.URL}, f.Columns...) {
		if !SQLText(s) {
			return false
		}
	}
	return true
}

// favoritesView is loghorn.favorites: every value a literal, so no text of a
// favorite is ever read as SQL. A favorite whose text no literal can hold is
// left out (the caller warns). With no favorites it is an empty view of the
// same columns.
func favoritesView(favs []ModelFavorite) string {
	names := make([]string, len(favoriteColumns))
	for i, c := range favoriteColumns {
		names[i] = c.name
	}
	var rows []string
	for _, f := range favs {
		if !favoriteOK(f) {
			continue
		}
		vals := []string{itoa(len(rows))}
		for _, c := range favoriteColumns {
			vals = append(vals, c.val(f))
		}
		rows = append(rows, "("+strings.Join(vals, ", ")+")")
	}
	if len(rows) == 0 {
		cols := make([]string, len(favoriteColumns))
		for i, c := range favoriteColumns {
			cols[i] = "CAST(NULL AS " + c.typ + ") AS " + c.name
		}
		return "CREATE VIEW memory.loghorn.favorites AS SELECT " + strings.Join(cols, ", ") + " WHERE false"
	}
	// _n keeps the rows in the order given.
	return "CREATE VIEW memory.loghorn.favorites AS SELECT " + strings.Join(names, ", ") +
		" FROM (VALUES\n" + strings.Join(rows, ",\n") + "\n) f(_n, " + strings.Join(names, ", ") + ") ORDER BY _n"
}
