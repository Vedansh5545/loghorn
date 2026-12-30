package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/jimbeveridge/loghorn/internal/store"
)

// The SQL view's limits. The page can't change them: it holds every row.
const (
	sqlViewRows  = 1000
	sqlViewCell  = 2 << 10 // bytes of one value
	sqlViewBytes = 4 << 20 // of all rows
	maxSQLText   = 64 << 10
	maxSQLTitle  = 200 // characters
)

// maxSafeInt is the largest whole number that JavaScript holds exactly.
const maxSafeInt = 1<<53 - 1

// sqlView is the SQL view in the page's q: a read-only query over the table
// model, what its result shows and how to draw it, and the repo's base branch
// ("" for main).
type sqlView struct {
	Text  string     `json:"text"`
	Title string     `json:"title,omitempty"`
	Base  string     `json:"base,omitempty"`
	Chart *chartSpec `json:"chart,omitempty"`
}

// check refuses a view without a query, or one too long for a page's URL.
func (v sqlView) check() error {
	switch {
	case strings.TrimSpace(v.Text) == "":
		return errors.New("the SQL is empty")
	case len(v.Text) > maxSQLText:
		return fmt.Errorf("the SQL is longer than %d KB", maxSQLText>>10)
	case utf8.RuneCountInString(v.Title) > maxSQLTitle:
		return fmt.Errorf("the title is longer than %d characters", maxSQLTitle)
	case len(v.Base) > maxSQLTitle:
		return fmt.Errorf("the base branch is longer than %d bytes", maxSQLTitle)
	}
	return nil
}

type sqlColumn struct {
	Name string `json:"name"`
	Type string `json:"type"` // DuckDB's: "BIGINT"
}

// sqlAnswer is a SQL view's result. Each row is a JSON array with a string,
// number, bool or null for each column (sqlCell). When the chart asked for
// doesn't fit the result, ChartError says why.
type sqlAnswer struct {
	Columns    []sqlColumn       `json:"columns"`
	Rows       []json.RawMessage `json:"rows"`
	Truncated  bool              `json:"truncated"`
	Notes      []string          `json:"notes"`
	Chart      *sqlChart         `json:"chart,omitempty"`
	ChartError string            `json:"chart_error,omitempty"`
}

// sqlEnded is a query that ran out of time, with what to do about it.
type sqlEnded string

func (e sqlEnded) Error() string { return string(e) }
func (e sqlEnded) Unwrap() error { return context.DeadlineExceeded }

// sqlForPage answers POST /api/sql/view, the page's way to run SQL: the body
// is {"sql": sqlView, "tests": bool}. Unlike /api/sql it is served on the TCP
// port, so its limits are fixed. guard lets only the page's own origin POST
// here, and what a query may read is CheckReadOnly's to say. An error is the
// whole message: the user reads it, beside their own query.
func (s *server) sqlForPage(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SQL   sqlView `json:"sql"`
		Tests bool    `json:"tests"`
	}
	if err := decode(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	res, err := s.runSQLView(r.Context(), req.SQL, req.Tests)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// runSQLView runs v under the view's limits, over the records of the mode
// tests, with a note for each limit that cut its result.
func (s *server) runSQLView(ctx context.Context, v sqlView, tests bool) (sqlAnswer, error) {
	if err := v.check(); err != nil {
		return sqlAnswer{}, err
	}
	reqCtx := ctx
	ctx, cancel := context.WithTimeout(ctx, store.SQLTimeout)
	defer cancel()
	favs, favNote := s.sqlFavorites(tests)
	res, err := s.o.Store.SQL(ctx, v.Text, sqlViewRows, favs, store.SQLOptions{Tests: tests, BaseBranch: v.Base})
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			if errors.Is(err, store.ErrSQLBusy) {
				return sqlAnswer{}, sqlEnded(fmt.Sprintf("the query didn't start: it waited %v for another one to end. Run it again.", store.SQLTimeout))
			}
			return sqlAnswer{}, sqlEnded(fmt.Sprintf("the query ran longer than %v and was stopped. "+
				"Bound time (WHERE time >= now() - INTERVAL 1 HOUR) and name only the columns you need.", store.SQLTimeout))
		}
		return sqlAnswer{}, err
	}
	out := sqlAnswer{Columns: []sqlColumn{}, Rows: []json.RawMessage{}, Truncated: res.Truncated, Notes: []string{}}
	for i, name := range res.Columns {
		out.Columns = append(out.Columns, sqlColumn{Name: name, Type: res.Types[i]})
	}
	for _, row := range res.Rows {
		for i := range row {
			row[i] = sqlCell(row[i], res.Types[i])
		}
	}
	cuts := capCells(res.Rows, sqlViewCell)
	size, cut := 0, 0
	for i, row := range res.Rows {
		b, err := json.Marshal(row)
		if err != nil {
			return sqlAnswer{}, err
		}
		if size += len(b) + 1; size > sqlViewBytes && i > 0 {
			out.Truncated = true
			break
		}
		cut += cuts[i]
		out.Rows = append(out.Rows, b)
	}
	switch {
	case len(out.Rows) < len(res.Rows):
		out.Notes = append(out.Notes, fmt.Sprintf("showing the first %d rows, about %d MB; select fewer or narrower columns", len(out.Rows), sqlViewBytes>>20))
	case out.Truncated:
		out.Notes = append(out.Notes, fmt.Sprintf("showing the first %d rows; there are more", len(out.Rows)))
	}
	if cut > 0 {
		out.Notes = append(out.Notes, fmt.Sprintf("%d long values cut to %d bytes", cut, sqlViewCell))
	}
	if favNote != "" {
		out.Notes = append(out.Notes, favNote)
	}
	if v.Chart.wanted() {
		var notes []string
		var err error
		if out.Chart, notes, err = buildChart(*v.Chart, out.Columns, res.Rows, out.Truncated); err != nil {
			out.ChartError = err.Error()
		}
		out.Notes = append(out.Notes, notes...)
	}
	if len(out.Rows) == 0 && s.modeHint(reqCtx, tests, "", "") != "" {
		if tests {
			out.Notes = append(out.Notes, "there are no test records at all; app records are separate")
		} else {
			out.Notes = append(out.Notes, "there are no app records at all; test records are separate")
		}
	}
	return out, nil
}

// sqlCell is v, a value of store.SQLResult in a column of DuckDB type typ, as
// the page gets it: a string, number, bool or nil. A number that JavaScript
// would round is its text, and so are NaN, the infinities and a nested value.
func sqlCell(v any, typ string) any {
	switch x := v.(type) {
	case int64:
		if x > maxSafeInt || x < -maxSafeInt {
			return strconv.FormatInt(x, 10)
		}
	case json.Number: // a HUGEINT, UBIGINT or DECIMAL
		whole, frac, _ := strings.Cut(strings.TrimPrefix(x.String(), "-"), ".")
		if n, err := strconv.ParseInt(whole, 10, 64); frac == "" && (err != nil || n > maxSafeInt) ||
			frac != "" && len(strings.TrimLeft(whole+frac, "0")) > 15 {
			return x.String()
		}
	case float64:
		switch {
		case math.IsNaN(x):
			return "NaN"
		case math.IsInf(x, 1):
			return "Infinity"
		case math.IsInf(x, -1):
			return "-Infinity"
		}
	case json.RawMessage:
		return string(x)
	case string:
		// The driver gives a DATE and a TIME as a moment.
		switch day, clock, ok := strings.Cut(x, "T"); {
		case ok && typ == "DATE":
			return day
		case ok && typ == "TIME":
			return strings.TrimSuffix(clock, "Z")
		}
	}
	return v
}
