package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"
)

type sqlViewAnswer struct {
	Columns   []sqlColumn `json:"columns"`
	Rows      [][]any     `json:"rows"`
	Truncated bool        `json:"truncated"`
	Notes     []string    `json:"notes"`
}

func sqlViewBody(t *testing.T, v sqlView) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"sql": v})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// sqlView runs text through the page's endpoint.
func (f *fixture) sqlView(t *testing.T, text string) (sqlViewAnswer, string) {
	t.Helper()
	code, b := f.do(t, http.MethodPost, "/api/sql/view", sqlViewBody(t, sqlView{Text: text}), "")
	if code != 200 {
		t.Fatalf("%s: %d %s", text, code, b)
	}
	var got sqlViewAnswer
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	return got, string(b)
}

func TestSQLViewOrigin(t *testing.T) {
	f := newFixture(t, pino)
	body := `{"sql":{"text":"SELECT 1"}}`
	for origin, want := range map[string]int{"-": 403, "http://evil.example": 403, "": 200} {
		if code, b := f.do(t, http.MethodPost, "/api/sql/view", body, origin); code != want {
			t.Errorf("origin %q: %d %s", origin, code, b)
		}
	}
	if code, _ := f.do(t, http.MethodPost, "/api/sql", `{"sql":"SELECT 1"}`, ""); code != 403 {
		t.Errorf("/api/sql over TCP: %d", code)
	}
}

// TestSQLViewColumns: columns keep their order whatever their names. DuckDB
// renames the second of two alike.
func TestSQLViewColumns(t *testing.T) {
	f := newFixture(t, pino)
	got, raw := f.sqlView(t, `SELECT 1 AS "200", 'x' AS a, 3 AS a`)
	if want := []sqlColumn{{"200", "INTEGER"}, {"a", "VARCHAR"}, {"a_1", "INTEGER"}}; fmt.Sprint(got.Columns) != fmt.Sprint(want) {
		t.Errorf("columns %v", got.Columns)
	}
	if fmt.Sprint(got.Rows) != "[[1 x 3]]" {
		t.Errorf("rows %v", got.Rows)
	}
	got, raw = f.sqlView(t, `SELECT seq, message FROM logs WHERE false`)
	if len(got.Columns) != 2 || !strings.Contains(raw, `"rows":[]`) || !strings.Contains(raw, `"notes":[]`) {
		t.Errorf("no rows: %s", raw)
	}
}

func TestSQLViewValues(t *testing.T) {
	f := newFixture(t, pino)
	for expr, want := range map[string]string{
		`9007199254740993`:                        `"9007199254740993"`,
		`-9007199254740993`:                       `"-9007199254740993"`,
		`9007199254740991`:                        `9007199254740991`,
		`9007199254740991::HUGEINT`:               `9007199254740991`,
		`170141183460469231731687303715884105727`: `"170141183460469231731687303715884105727"`,
		`1.5::DECIMAL(5,2)`:                       `1.50`,
		`1234567890123456.789::DECIMAL(30,3)`:     `"1234567890123456.789"`,
		`'NaN'::DOUBLE`:                           `"NaN"`,
		`'-inf'::DOUBLE`:                          `"-Infinity"`,
		`0.1::DOUBLE`:                             `0.1`,
		`DATE '2026-01-01'`:                       `"2026-01-01"`,
		`TIME '10:00'`:                            `"10:00:00"`,
		`TIMESTAMPTZ '2026-01-01 10:00:00.5Z'`:    `"2026-01-01T10:00:00.5Z"`,
		`NULL`:                                    `null`,
		`true`:                                    `true`,
		`[9007199254740993]`:                      `"[9007199254740993]"`,
	} {
		_, raw := f.sqlView(t, "SELECT "+expr)
		if !strings.Contains(raw, `"rows":[[`+want+`]]`) {
			t.Errorf("%s: %s, want %s", expr, raw, want)
		}
	}
}

func TestSQLViewLimits(t *testing.T) {
	f := newFixture(t, pino)
	got, _ := f.sqlView(t, `FROM range(1001)`)
	if len(got.Rows) != 1000 || !got.Truncated || !strings.Contains(strings.Join(got.Notes, " "), "first 1000 rows") {
		t.Errorf("%d rows, truncated %v, notes %q", len(got.Rows), got.Truncated, got.Notes)
	}
	if got, _ = f.sqlView(t, `FROM range(1000)`); len(got.Rows) != 1000 || got.Truncated || len(got.Notes) > 0 {
		t.Errorf("exactly 1000: %d rows, %q", len(got.Rows), got.Notes)
	}
	got, _ = f.sqlView(t, `SELECT 'a' || repeat('é', 1500) AS v`)
	v, _ := got.Rows[0][0].(string)
	if cut, _, ok := strings.Cut(v, "…["); !ok || len(cut) != 2047 || !utf8.ValidString(v) || len(got.Notes) != 1 {
		t.Errorf("a long value: %d bytes, notes %q", len(v), got.Notes)
	}
	got, raw := f.sqlView(t, `SELECT repeat('x', 2000) a, repeat('x', 2000) b, repeat('x', 2000) c, repeat('x', 2000) d, repeat('x', 2000) e FROM range(1000)`)
	if len(raw) > 4<<20+1<<10 || len(raw) < 3<<20 || !got.Truncated || !strings.Contains(strings.Join(got.Notes, " "), "4 MB") {
		t.Errorf("%d bytes, truncated %v, notes %q", len(raw), got.Truncated, got.Notes)
	}
}

func TestSQLViewRefuses(t *testing.T) {
	f := newFixture(t, pino)
	for name, c := range map[string]struct {
		v    sqlView
		want string
	}{
		"empty":       {sqlView{Text: " \n"}, "empty"},
		"long text":   {sqlView{Text: "SELECT 1" + strings.Repeat(" ", 64<<10)}, "64 KB"},
		"long title":  {sqlView{Text: "SELECT 1", Title: strings.Repeat("é", 201)}, "200"},
		"a write":     {sqlView{Text: "DELETE FROM logs"}, "only one query"},
		"a bad value": {sqlView{Text: "SELECT CAST(message AS INT) FROM logs"}, "Could not convert"}, // whole: the user reads it
	} {
		code, b := f.do(t, http.MethodPost, "/api/sql/view", sqlViewBody(t, c.v), "")
		if code != 400 || !strings.Contains(string(b), c.want) {
			t.Errorf("%s: %d %s", name, code, b)
		}
	}
	if code, b := f.do(t, http.MethodPost, "/api/sql/view", sqlViewBody(t, sqlView{Text: "SELECT 1", Title: strings.Repeat("é", 200)}), ""); code != 200 {
		t.Errorf("a title of 200: %d %s", code, b)
	}
}

// TestSQLViewMode: the tables hold the request's mode, and an answer without
// rows says when the other mode has records.
func TestSQLViewMode(t *testing.T) {
	f := newFixture(t, pino)
	var got sqlViewAnswer
	f.postJSON(t, "/api/sql/view", `{"tests":true,"sql":{"text":"SELECT seq FROM logs"}}`, &got)
	if len(got.Rows) != 0 || !strings.Contains(strings.Join(got.Notes, " "), "no test records") || strings.Contains(strings.Join(got.Notes, " "), "-tests") {
		t.Errorf("%d rows, notes %q", len(got.Rows), got.Notes)
	}
}
