package store

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/duckdb/duckdb-go/v2"

	"github.com/jimbeveridge/loghorn/internal/duckstore"
	"github.com/jimbeveridge/loghorn/internal/record"
)

// sqlError is an error from DuckDB with its text rewritten for the caller;
// Unwrap keeps errors.Is working (a deadline, say).
type sqlError struct {
	msg string
	err error
}

func (e *sqlError) Error() string { return e.msg }
func (e *sqlError) Unwrap() error { return e.err }

// SafeSQLError reports whether the message of err, an error of Store.SQL, can
// hold only the query's own text and the names of tables and columns. DuckDB
// quotes the value it failed on in others ("Could not convert string '…'"),
// which is a stored record's. The kind comes from the error's type, never its
// text, which a query can choose with error(). A kind not known here isn't
// safe.
func SafeSQLError(err error) bool {
	var refused *duckstore.QueryRefused
	var de *duckdb.Error
	switch {
	case errors.As(err, &refused), errors.Is(err, errTrailingText),
		errors.Is(err, ErrSQLBusy), errors.Is(err, context.DeadlineExceeded):
		return true
	case errors.As(err, &de):
		switch de.Type {
		case duckdb.ErrorTypeParser, duckdb.ErrorTypeSyntax, duckdb.ErrorTypeBinder,
			duckdb.ErrorTypeCatalog, duckdb.ErrorTypeOutOfMemory:
			return true
		}
	}
	return false
}

// SQLErrorClass is the kind of err, an error of Store.SQL, as DuckDB names it
// ("Conversion Error"), without its message; "an error" when it has no kind.
func SQLErrorClass(err error) string {
	var de *duckdb.Error
	if errors.As(err, &de) && de.Type != duckdb.ErrorTypeInvalid {
		if class, _, ok := strings.Cut(de.Msg, ": "); ok {
			return class
		}
	}
	return "an error"
}

// rewrite is err with its text replaced by msg, or err itself when msg is
// its text already.
func rewrite(err error, msg string) error {
	if msg == err.Error() {
		return err
	}
	return &sqlError{msg: msg, err: err}
}

var lineRE = regexp.MustCompile(`(?m)^LINE (\d+):`)

// unwrapLines renumbers the LINE n: of an error from the query as Store.SQL
// runs it, inside a wrapper whose first line is not the caller's, so the
// number counts the caller's lines. The prefix keeps its width, so the
// caret line under it still lines up.
func unwrapLines(err error) error {
	if err == nil {
		return nil
	}
	msg := lineRE.ReplaceAllStringFunc(err.Error(), func(m string) string {
		n, _ := strconv.Atoi(lineRE.FindStringSubmatch(m)[1])
		if n < 2 {
			return m
		}
		out := fmt.Sprintf("LINE %d:", n-1)
		return out + strings.Repeat(" ", len(m)-len(out))
	})
	return rewrite(err, msg)
}

// outOfMemory reports whether err is DuckDB running out of memory.
func outOfMemory(err error) bool {
	return err != nil && strings.HasPrefix(err.Error(), "Out of Memory Error")
}

// wideResult is the column count from which memoryHint blames the columns:
// more than anyone names by hand, so the query has a SELECT *.
const wideResult = 40

// memoryHint is err, when DuckDB ran out of memory, with the way out in
// place of DuckDB's own advice, which is to change settings -sql can't.
// columns is how many columns q returns (0: unknown); a wide result is told
// to name its columns, and how to list them.
func memoryHint(err error, q string, columns int) error {
	if !outOfMemory(err) {
		return err
	}
	first, _, _ := strings.Cut(err.Error(), "\n")
	if columns < wideResult {
		return rewrite(err, first+`
A sort, join or GROUP BY holds every column it carries. Name fewer columns (raw and attributes
are the widest), bound time, or pick the rows by seq first and read their columns after:
  SELECT * FROM spans WHERE seq IN (SELECT seq FROM spans WHERE … ORDER BY time DESC LIMIT 20)`)
	}
	table := "spans"
	if readsLogs.MatchString(q) && !readsSpans.MatchString(q) {
		table = "logs"
	}
	return rewrite(err, fmt.Sprintf(`%s
This query returns %d columns, and a sort, join or window function holds all of them for every
row. Name the columns you need instead of SELECT *. To list the columns:
  a table's, the fast ones first, then the most used, names quoted ready to paste:
    SELECT * FROM loghorn.columns WHERE source = '%s' LIMIT 60
  every column this query returns, without running it (quote a name with a dot):
    DESCRIBE <this query>
If it still runs out, pick the rows by seq in a subquery that names only fast columns, and read
the others outside:
    SELECT <columns> FROM %s WHERE seq IN (SELECT seq FROM %s WHERE …)`, first, columns, table, table, table))
}

var (
	// DuckDB's answer to a.b where no table or alias a exists.
	missingTableRE = regexp.MustCompile(`Referenced table "([^"]+)" not found`)
	// DuckDB's answer to t.a.b where t is a table or alias without a
	// column a.
	missingColumnRE = regexp.MustCompile(`(?:Table|Values list) "([^"]+)" does not have a column named "([^"]+)"`)
)

// dottedHint adds a hint to a DuckDB error that comes from an unquoted
// dotted column name (http.route read as column route of table http): the
// quoted name and an example. tables are the model's tables; a path that is
// no column of one gets no hint, so other binder errors stay as they are.
func dottedHint(err error, q string, tables []duckstore.ModelTable) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	// pat matches the start of the name in the query; the path starts
	// with prefix and goes on with the segments after pat.
	var pat, prefix string
	if m := missingTableRE.FindStringSubmatch(msg); m != nil {
		pat, prefix = regexp.QuoteMeta(m[1]), m[1]
	} else if m := missingColumnRE.FindStringSubmatch(msg); m != nil {
		pat, prefix = regexp.QuoteMeta(m[1])+`\.`+regexp.QuoteMeta(m[2]), m[2]
	} else {
		return err
	}
	// The unquoted name: pat and one or more .segments, not opening a
	// quoted name or string, nor after another dot.
	re, rerr := regexp.Compile(`(?i)(?:^|[^\w."'])` + pat + `((?:\.[A-Za-z_]\w*)+)`)
	if rerr != nil {
		return err
	}
	for _, m := range re.FindAllStringSubmatch(q, -1) {
		segs := strings.Split(strings.TrimPrefix(m[1], "."), ".")
		// The longest path that is a column: http.route.x may be
		// http.route with a struct field after it. DuckDB reads a.b.c as
		// column c of table a.b, so prefix alone may be the path.
		least := 1
		if strings.Contains(prefix, ".") {
			least = 0
		}
		for n := len(segs); n >= least; n-- {
			path := strings.Join(append([]string{prefix}, segs[:n]...), ".")
			if table := columnTable(path, q, tables); table != "" {
				return rewrite(err, fmt.Sprintf("%s\n%q is a column: quote dotted names, e.g. SELECT %q FROM %s", msg, path, path, table))
			}
		}
	}
	return err
}

// columnTable is the model table with a column path (case-insensitive, as
// DuckDB binds names), or "". A column of both tables is named by the table
// the query reads, spans when it reads both or neither.
func columnTable(path, q string, tables []duckstore.ModelTable) string {
	in := map[string]bool{}
	for _, id := range record.IdentityColumns {
		if strings.EqualFold(id, path) {
			in["logs"], in["spans"] = true, true
		}
	}
	for _, t := range tables {
		for _, f := range t.Fields {
			if strings.EqualFold(f.Path, path) {
				in[duckstore.ModelTableName(t.Source)] = true
			}
		}
	}
	switch {
	case in["logs"] && in["spans"]:
		if readsLogs.MatchString(q) && !readsSpans.MatchString(q) {
			return "logs"
		}
		return "spans"
	case in["logs"]:
		return "logs"
	case in["spans"]:
		return "spans"
	}
	return ""
}

var (
	readsLogs  = regexp.MustCompile(`(?i)\blogs\b`)
	readsSpans = regexp.MustCompile(`(?i)\bspans\b`)
)
