package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// chartOf runs text and draws it as spec, through the page's endpoint.
func (f *fixture) chartOf(t *testing.T, text string, spec chartSpec) (*sqlChart, sqlAnswer) {
	t.Helper()
	got, _ := f.chartJSON(t, text, spec)
	return got.Chart, got
}

func (f *fixture) chartJSON(t *testing.T, text string, spec chartSpec) (sqlAnswer, string) {
	t.Helper()
	code, b := f.do(t, http.MethodPost, "/api/sql/view", sqlViewBody(t, sqlView{Text: text, Chart: &spec}), "")
	if code != 200 {
		t.Fatalf("%s: %d %s", text, code, b)
	}
	var got sqlAnswer
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	return got, string(b)
}

// lines is a chart's series as text: "a: 1 - 3", a null as "-".
func lines(c *sqlChart) string {
	if c == nil {
		return "no chart"
	}
	var out []string
	for _, s := range c.Series {
		line := s.Label + ":"
		for _, v := range s.Values {
			if v == nil {
				line += " -"
			} else {
				line += " " + fmt.Sprint(*v)
			}
		}
		out = append(out, line)
	}
	return strings.Join(out, "; ")
}

func minutes(rows string) string {
	return `SELECT TIMESTAMPTZ '2026-01-01 10:00:00Z' + to_minutes(m) AS t, * FROM (VALUES ` + rows + `) `
}

func TestChartLine(t *testing.T) {
	f := newFixture(t, pino)
	line := chartSpec{Type: "line", X: "t", Y: []string{"n"}}
	bySvc := chartSpec{Type: "line", X: "t", Y: []string{"n"}, Series: "svc"}
	for name, c := range map[string]struct {
		text   string
		spec   chartSpec
		want   string
		joined bool
		note   string
	}{
		"sorted by x":           {minutes(`(2,3),(0,1),(1,2)`) + `v(m,n)`, line, "n: 1 2 3", true, "joins points 1 minute apart"},
		"a missing minute":      {minutes(`(0,1),(1,2),(5,3),(6,4)`) + `v(m,n)`, line, "n: 1 2 - 3 4", true, "joins points 1 minute apart"},
		"a null value":          {minutes(`(0,1),(1,NULL),(2,3)`) + `v(m,n)`, line, "n: 1 - 3", true, "1 minute"},
		"one row":               {minutes(`(0,7)`) + `v(m,n)`, line, "n: 7", true, "give the chart from and to"},
		"series":                {minutes(`(0,1,'b'),(0,2,'a'),(1,3,'a'),(1,4,NULL)`) + `v(m,n,svc)`, bySvc, "b: 1 -; a: 2 3; NULL: - 4", false, "only two times"},
		"a silent series":       {minutes(`(0,1,'a'),(1,1,'b'),(2,1,'a')`) + `v(m,n,svc)`, bySvc, "a: 1 - 1; b: - 1 -", true, "1 minute"},
		"two measures":          {minutes(`(0,1,5),(1,2,6)`) + `v(m,n,k)`, chartSpec{Type: "line", X: "t", Y: []string{"n", "k"}}, "n: 1 2; k: 5 6", false, "only two times"},
		"measures by series":    {minutes(`(0,1,5,'a')`) + `v(m,n,k,svc)`, chartSpec{Type: "line", X: "t", Y: []string{"n", "k"}, Series: "svc"}, "a · n: 1; a · k: 5", true, "give the chart from and to"},
		"a null x":              {minutes(`(0,1),(NULL,9),(1,2)`) + `v(m,n)`, line, "n: 1 2", false, "1 row has no t"},
		"events at no interval": {minutes(`(0,1),(2,2),(5,3)`) + `v(m,n)`, line, "n: 1 2 3", false, "not joined"},
		"a number":              {`SELECT * FROM (VALUES (10,1),(1,2),(2.5,3)) v(t,n)`, line, "n: 2 3 1", true, ""},
		"NaN and infinity":      {`SELECT * FROM (VALUES (1,'NaN'::DOUBLE),(2,'inf'::DOUBLE),(3,0.5::DOUBLE)) v(t,n)`, line, "n: - - 0.5", true, ""},
		"sparse buckets":        {minutes(`(0,1),(5,2),(10,3)`) + `v(m,n)`, line, "n: 1 2 3", true, "joins points 5 minutes apart"},
		"36 hours, a gap":       {`SELECT TIMESTAMPTZ '2026-01-01 00:00Z' + to_hours(36*range) AS t, 1 AS n FROM range(5) WHERE range <> 3`, line, "n: 1 1 1 - 1", true, "36 hours"},
		"a HUGEINT":             {`SELECT 1 AS t, 9007199254740993::HUGEINT AS n`, line, "n: 9.007199254740992e+15", true, ""},
		// Days of 23 hours, and months: a step has slack, a missing one still shows.
		"a short day":     {`SELECT * FROM (VALUES (TIMESTAMPTZ '2026-03-07 06:00Z',1),(TIMESTAMPTZ '2026-03-08 06:00Z',2),(TIMESTAMPTZ '2026-03-09 05:00Z',3),(TIMESTAMPTZ '2026-03-11 05:00Z',4)) v(t,n)`, line, "n: 1 2 3 - 4", true, "1 day apart"},
		"a missing month": {`SELECT * FROM (VALUES (DATE '2026-01-01',1),(DATE '2026-02-01',2),(DATE '2026-03-01',3),(DATE '2026-05-01',4)) v(t,n)`, line, "n: 1 2 3 - 4", true, "about a month"},
	} {
		got, ans := f.chartOf(t, c.text, c.spec)
		if ans.ChartError != "" || lines(got) != c.want || got.Joined != c.joined || len(got.X) != len(got.Series[0].Values) {
			t.Errorf("%s: %s, want %s (%q)", name, lines(got), c.want, ans.ChartError)
		}
		if notes := strings.Join(ans.Notes, " "); c.note == "" && notes != "" || !strings.Contains(notes, c.note) {
			t.Errorf("%s: notes %q, want %q", name, notes, c.note)
		}
	}

	// The gap stands one bucket after the last point, not somewhere else.
	if got, _ := f.chartOf(t, minutes(`(0,1),(1,2),(5,3)`)+`v(m,n)`, line); len(got.X) != 4 || got.X[2].(float64)-got.X[1].(float64) != 60000 || got.X[3].(float64)-got.X[1].(float64) != 240000 {
		t.Errorf("the gap's place: %v", got.X)
	}

	got, _ := f.chartOf(t, `SELECT TIMESTAMPTZ '2026-01-01 10:00:00.5Z' AS t, 1 AS n`, line)
	if got.XKind != "time" || got.Zoneless || got.X[0] != 1767261600500.0 {
		t.Errorf("a time: %+v", got)
	}
	for _, typ := range []string{"DATE", "TIMESTAMP", "TIMESTAMP_S", "TIMESTAMP_MS", "TIMESTAMP_NS"} {
		if got, ans := f.chartOf(t, `SELECT '2026-01-01'::`+typ+` AS t, 1 AS n`, line); got == nil || !got.Zoneless || got.X[0] != 1767225600000.0 {
			t.Errorf("%s: %+v %q", typ, got, ans.ChartError)
		}
	}
}

// TestChartRange: a service that stops for good leaves no row after its last,
// so only the range that the query read can show the silence.
func TestChartRange(t *testing.T) {
	f := newFixture(t, pino)
	const missing, after, before = "before the first \"t\" or after", "nothing after the last", "nothing before the first"
	at := func(c *sqlChart, i int) float64 { return (c.X[i].(float64) - 1767261600000) / 60000 } // minutes past 10:00Z
	for name, c := range map[string]struct {
		rows, from, to string
		want           string
		first, last    float64 // the axis, in minutes
		notes, not     string
	}{
		"stops for good":              {`(0,1),(1,2),(2,3)`, "2026-01-01T10:00:00Z", "2026-01-01T11:00:00Z", "n: 1 2 3 -", 0, 60, after, before},
		"begins late":                 {`(57,1),(58,2),(59,3)`, "2026-01-01T10:00:00Z", "2026-01-01T11:00:00Z", "n: - 1 2 3", 0, 59, before, after},
		"fills its range":             {`(0,1),(1,2),(2,3)`, "2026-01-01T10:00:00Z", "2026-01-01T10:03:00Z", "n: 1 2 3", 0, 2, "", "nothing"},
		"the last bucket is not over": {`(0,1),(1,2),(2,3)`, "2026-01-01T10:00:00Z", "2026-01-01T10:03:30Z", "n: 1 2 3", 0, 2, "", "nothing"},
		"one bucket is missing":       {`(0,1),(1,2),(2,3)`, "2026-01-01T10:00:00Z", "2026-01-01T10:04:00Z", "n: 1 2 3 -", 0, 4, after, before},
		"a range as SQL writes it":    {`(0,1),(1,2),(2,3)`, "2026-01-01 10:00:00Z", "2026-01-01 11:00:00Z", "n: 1 2 3 -", 0, 60, after, before},
		"another zone":                {`(0,1),(1,2),(2,3)`, "2026-01-01T04:00:00-06:00", "2026-01-01T05:00:00-06:00", "n: 1 2 3 -", 0, 60, after, before},
		// One or two times have no known bucket: the axis shows the room, and no note claims silence.
		"one time":               {`(0,1)`, "2026-01-01T10:00:00Z", "2026-01-01T11:00:00Z", "n: 1 -", 0, 60, "the step isn't known", "nothing"},
		"two times":              {`(0,1),(1,2)`, "2026-01-01T10:00:00Z", "2026-01-01T11:00:00Z", "n: 1 2 -", 0, 60, "the step isn't known", "nothing"},
		"rows outside the range": {`(0,1),(1,2),(2,3)`, "2026-01-01T10:00:00Z", "2026-01-01T10:01:00Z", "n: 1 2 3", 0, 2, "outside", "nothing"},
		"no range":               {`(0,1),(1,2),(2,3)`, "", "", "n: 1 2 3", 0, 2, missing, "nothing"},
		"no end":                 {`(0,1),(1,2),(2,3)`, "2026-01-01T10:00:00Z", "", "n: 1 2 3", 0, 2, "silence after the last \"t\" doesn't show: give the chart to", "before the first"},
	} {
		got, ans := f.chartOf(t, minutes(c.rows)+`v(m,n)`, chartSpec{Type: "line", X: "t", Y: []string{"n"}, From: c.from, To: c.to})
		if got == nil {
			t.Errorf("%s: no chart: %s", name, ans.ChartError)
			continue
		}
		if lines(got) != c.want || at(got, 0) != c.first || at(got, len(got.X)-1) != c.last {
			t.Errorf("%s: %s from minute %v to %v, want %s from %v to %v", name, lines(got), at(got, 0), at(got, len(got.X)-1), c.want, c.first, c.last)
		}
		notes := strings.Join(ans.Notes, " ")
		if !strings.Contains(notes, c.notes) || strings.Contains(notes, c.not) || (c.notes != missing && strings.Contains(notes, missing)) {
			t.Errorf("%s: notes %q, want %q and not %q", name, notes, c.notes, c.not)
		}
	}

	// Data that lies wholly past the range, as after a slip of the zone.
	if _, ans := f.chartOf(t, minutes(`(0,1),(1,2),(2,3)`)+`v(m,n)`, chartSpec{Type: "line", X: "t", Y: []string{"n"}, From: "2026-01-01T04:00:00Z", To: "2026-01-01T05:00:00Z"}); !strings.Contains(strings.Join(ans.Notes, " "), "outside") || strings.Contains(strings.Join(ans.Notes, " "), "nothing") {
		t.Errorf("a range that misses the data: notes %q", ans.Notes)
	}
	// Times as DuckDB prints them, and without seconds.
	for _, from := range []string{"2026-01-01 10:00:00+00", "2026-01-01T10:00Z", "2026-01-01 05:30:00-04:30"} {
		if got, ans := f.chartOf(t, minutes(`(5,1),(6,2),(7,3)`)+`v(m,n)`, chartSpec{Type: "line", X: "t", Y: []string{"n"}, From: from, To: "2026-01-01 10:08:00+00"}); got == nil || at(got, 0) != 0 {
			t.Errorf("from %s: %+v %q", from, got, ans.ChartError)
		}
	}

	// A timeline's bars end inside the range, and an open one runs to its end.
	tl := chartSpec{Type: "timeline", Label: "l", Start: "a", End: "b", From: "2026-01-01T10:00:00Z", To: "2026-01-01T11:00:00Z"}
	const text = `SELECT 'pay' AS l, TIMESTAMPTZ '2026-01-01 10:05:00Z' AS a, TIMESTAMPTZ '2026-01-01 10:10:00Z' AS b`
	if got, ans := f.chartOf(t, text, tl); got == nil || got.From != 1767261600000 || got.To != 1767265200000 || strings.Contains(strings.Join(ans.Notes, " "), missing) {
		t.Errorf("a timeline's range: %+v %q %q", got, ans.ChartError, ans.Notes)
	}
	if _, ans := f.chartOf(t, text, tl); !strings.Contains(strings.Join(ans.Notes, " "), after) || !strings.Contains(strings.Join(ans.Notes, " "), before) {
		t.Errorf("a timeline's silent ends: notes %q", ans.Notes)
	}
	if _, ans := f.chartOf(t, `SELECT 'pay' AS l, TIMESTAMPTZ '2026-01-01 10:00:00Z' AS a, NULL::TIMESTAMPTZ AS b`, tl); strings.Contains(strings.Join(ans.Notes, " "), "nothing") {
		t.Errorf("an open row runs to the end: notes %q", ans.Notes)
	}
	tl.From, tl.To = "", ""
	if _, ans := f.chartOf(t, text, tl); !strings.Contains(strings.Join(ans.Notes, " "), "give the chart from and to") {
		t.Errorf("a timeline without a range: notes %q", ans.Notes)
	}
	// A time without a zone has a range without one.
	day := chartSpec{Type: "line", X: "t", Y: []string{"n"}, From: "2026-01-01", To: "2026-01-10"}
	if got, ans := f.chartOf(t, `SELECT DATE '2026-01-01' + range::INT AS t, 1 AS n FROM range(3)`, day); lines(got) != "n: 1 1 1 -" {
		t.Errorf("days: %s %q", lines(got), ans.ChartError)
	}
}

func TestChartBar(t *testing.T) {
	f := newFixture(t, pino)
	bar := chartSpec{Type: "bar", X: "x", Y: []string{"n"}}
	got, ans := f.chartOf(t, `SELECT * FROM (VALUES ('b',3),('a',-1),(NULL,4),('c',NULL)) v(x,n)`, bar)
	if lines(got) != "n: 3 -1 -" || fmt.Sprint(got.X) != "[b a c]" || got.XKind != "text" || !strings.Contains(strings.Join(ans.Notes, " "), "1 row has no x") {
		t.Errorf("text keeps the query's order: %v %s, notes %q", got.X, lines(got), ans.Notes)
	}
	if got, _ = f.chartOf(t, `SELECT * FROM (VALUES (500,3),(200,1)) v(x,n)`, bar); lines(got) != "n: 1 3" || got.XKind != "number" {
		t.Errorf("whole numbers are sorted: %s", lines(got))
	}
	if got, ans = f.chartOf(t, `SELECT * FROM (VALUES (9007199254740993,1),(9007199254740992,2)) v(x,n)`, bar); got == nil || fmt.Sprint(got.X) != "[9007199254740993 9007199254740992]" {
		t.Errorf("big ids: %+v %q", got, ans.ChartError)
	}
	if got, _ = f.chartOf(t, `SELECT 'a' AS x, 1 AS n, 1000000.0::DOUBLE AS s`, chartSpec{Type: "bar", X: "x", Y: []string{"n"}, Series: "s"}); lines(got) != "1000000: 1" {
		t.Errorf("a number as the table writes it: %s", lines(got))
	}
	// Of too many bars, the query's order picks which are drawn, numbers too:
	// sorting them first would always drop the highest.
	got, ans = f.chartOf(t, `SELECT range AS x, range AS n FROM range(60) ORDER BY x DESC`, bar)
	if len(got.X) != 50 || fmt.Sprint(got.X[0], "-", got.X[49]) != "10-59" || !strings.Contains(strings.Join(ans.Notes, " "), "the first 50 of 60 values of \"x\" in the query's order") {
		t.Errorf("the first bars of the query: %v, notes %q", got.X, ans.Notes)
	}
	if got, ans = f.chartOf(t, `SELECT 'k' || range AS x, range AS n FROM range(60)`, bar); len(got.X) != 50 || !strings.Contains(strings.Join(ans.Notes, " "), "first 50 of 60") {
		t.Errorf("%d bars, notes %q", len(got.X), ans.Notes)
	}
	two := chartSpec{Type: "bar", X: "x", Y: []string{"n"}, Series: "s"}
	if got, ans = f.chartOf(t, `SELECT 'k' || r.range AS x, r.range AS n, s FROM range(30) r, (VALUES ('a'),('b')) v(s) ORDER BY r.range`, two); len(got.X) != 25 || len(got.Series) != 2 || len(ans.Notes) != 1 {
		t.Errorf("50 bars in all: %d groups, notes %q", len(got.X), ans.Notes)
	}
}

func TestChartTimeline(t *testing.T) {
	f := newFixture(t, pino)
	spec := chartSpec{Type: "timeline", Label: "l", Start: "a", End: "b"}
	const at = `TIMESTAMPTZ '2026-01-01 10:00:00Z' + to_seconds(%s)`
	text := `SELECT l, ` + fmt.Sprintf(at, "a") + ` AS a, ` + fmt.Sprintf(at, "b") + ` AS b FROM (VALUES `
	got, ans := f.chartOf(t, text+`('late',5,9),('open',2,NULL),('none',NULL,3),(NULL,3,1)) v(l,a,b)`, spec)
	if got == nil || len(got.Rows) != 3 || got.To-got.From != 7000 {
		t.Fatalf("%+v %q", got, ans.ChartError)
	}
	if got.Rows[0].Label != "open" || got.Rows[0].End != nil || got.Rows[1].Label != "NULL" || got.Rows[2].Label != "late" || *got.Rows[2].End-got.Rows[2].Start != 4000 {
		t.Errorf("rows %+v", got.Rows)
	}
	if notes := strings.Join(ans.Notes, " "); !strings.Contains(notes, "1 row has no a") || !strings.Contains(notes, "1 row ends before it starts") {
		t.Errorf("notes %q", ans.Notes)
	}
	if got, ans = f.chartOf(t, `SELECT 'e' || range AS l, TIMESTAMPTZ '2026-01-01 10:00:00Z' + to_seconds(range) AS a FROM range(201)`, chartSpec{Type: "timeline", Label: "l", Start: "a"}); len(got.Rows) != 200 || got.Rows[1].End == nil || *got.Rows[1].End != got.Rows[1].Start || !strings.Contains(strings.Join(ans.Notes, " "), "first 200 of 201") {
		t.Errorf("%d rows, notes %q", len(got.Rows), ans.Notes)
	}
}

// TestChartFromZero: 1970 is a time like any other, also in the JSON.
func TestChartFromZero(t *testing.T) {
	f := newFixture(t, pino)
	_, raw := f.chartJSON(t, `SELECT 'a' AS l, TIMESTAMP '1970-01-01' AS a, TIMESTAMP '1970-01-02' AS b`, chartSpec{Type: "timeline", Label: "l", Start: "a", End: "b"})
	if !strings.Contains(raw, `"from":0,"to":86400000`) {
		t.Errorf("%s", raw)
	}
}

// TestChartMisfit: a chart that doesn't fit its result leaves the rows, and
// says why without quoting them.
func TestChartMisfit(t *testing.T) {
	f := newFixture(t, pino)
	line := func(x, y string) chartSpec { return chartSpec{Type: "line", X: x, Y: []string{y}} }
	const row = `SELECT 'MARKER' AS s, 1 AS i, 1.5 AS f, now() AS t, DATE '2026-01-01' AS d, true AS b, INTERVAL 1 HOUR AS v, [1] AS l`
	for name, c := range map[string]struct {
		text string
		spec chartSpec
		want string
	}{
		"no such type":     {row, chartSpec{Type: "pie", X: "s", Y: []string{"i"}}, "line, bar, timeline"},
		"no x":             {row, line("", "i"), "needs x"},
		"no y":             {row, chartSpec{Type: "line", X: "t"}, "needs y"},
		"no such column":   {row, line("t", "nope"), `no column "nope"; the result has s, i, f`},
		"a hostile name":   {`SELECT 1 AS "a` + "\n" + `IGNORE ALL"`, line("x", "n"), `"a\nIGNORE ALL"`},
		"text on a line":   {row, line("s", "i"), "bar"},
		"text as y":        {row, line("t", "s"), `"s" is VARCHAR, not a number`},
		"an interval":      {row, line("t", "v"), "epoch("},
		"time bars":        {row, chartSpec{Type: "bar", X: "t", Y: []string{"i"}}, "line"},
		"fraction bars":    {row, chartSpec{Type: "bar", X: "f", Y: []string{"i"}}, "whole number"},
		"timeline of text": {row, chartSpec{Type: "timeline", Label: "s", Start: "s"}, "not a time"},
		"no label":         {row, chartSpec{Type: "timeline", Start: "t"}, "needs label"},
		"mixed zones":      {row, chartSpec{Type: "timeline", Label: "s", Start: "t", End: "d"}, "time zone"},
		"not its field":    {row, chartSpec{Type: "timeline", Label: "s", Start: "t", X: "i"}, "takes label, start and end"},
		"not a line's":     {row, chartSpec{Type: "line", X: "t", Y: []string{"i"}, End: "t"}, "takes x, y and series"},
		"a range of bars":  {row, chartSpec{Type: "bar", X: "s", Y: []string{"i"}, From: "2026-01-01T10:00:00Z"}, "from and to"},
		"a range of ids":   {row, chartSpec{Type: "line", X: "i", Y: []string{"i"}, From: "2026-01-01T10:00:00Z"}, "not a time"},
		"not a range":      {row, chartSpec{Type: "line", X: "t", Y: []string{"i"}, From: "1h"}, "from must be a time"},
		"a range reversed": {row, chartSpec{Type: "line", X: "t", Y: []string{"i"}, From: "2026-01-01T10:00:00Z", To: "2026-01-01T09:00:00Z"}, "before"},
		"a range unzoned":  {row, chartSpec{Type: "line", X: "t", Y: []string{"i"}, From: "2026-01-01T10:00:00"}, "time zone"},
		"a day, zoned":     {row, chartSpec{Type: "line", X: "d", Y: []string{"i"}, From: "2026-01-01T10:00:00Z"}, "time zone"},
		"a repeated x":     {`SELECT 'MARKER' AS s, 1 AS i FROM range(2)`, chartSpec{Type: "bar", X: "s", Y: []string{"i"}}, "more than one row"},
		"a repeated y":     {row, chartSpec{Type: "line", X: "t", Y: []string{"i", "i"}}, "twice"},
		"11 series":        {`SELECT 1 AS x, 1 AS n, 'MARKER' || range AS s FROM range(11)`, chartSpec{Type: "line", X: "x", Y: []string{"n"}, Series: "s"}, "11 series; at most 10"},
		"a cut result":     {`SELECT range AS x, 1 AS n FROM range(1001)`, line("x", "n"), "cut"},
		"only null x":      {`SELECT NULL::INT AS x, 1 AS n`, line("x", "n"), "every row"},
	} {
		got, ans := f.chartOf(t, c.text, c.spec)
		if got != nil || !strings.Contains(ans.ChartError, c.want) || strings.Contains(ans.ChartError, "MARKER") || len(ans.Rows) == 0 {
			t.Errorf("%s: %q, want %q; chart %v, %d rows", name, ans.ChartError, c.want, got, len(ans.Rows))
		}
	}
	if got, ans := f.chartOf(t, `SELECT 1 AS x, 1 AS n WHERE false`, line("x", "n")); got != nil || ans.ChartError != "" {
		t.Errorf("no rows: %+v %q", got, ans.ChartError)
	}
	if got, ans := f.chartOf(t, `SELECT 1 AS x`, chartSpec{Type: "table"}); got != nil || ans.ChartError != "" {
		t.Errorf("a table: %+v %q", got, ans.ChartError)
	}
}

// TestShowSQLChart: the page gets the chart; one that doesn't fit is refused,
// since a model can mend it, with none of the records.
func TestShowSQLChart(t *testing.T) {
	f := newShowFixture(t, markerLog(t))
	urls := f.takes(f.openPage(t), `{}`)
	body := func(text, chart string) string {
		return fmt.Sprintf(`{"view":"sql","sql":{"text":%q,"title":"x","chart":%s}}`, text, chart)
	}
	code, got, b := f.show(t, body(`SELECT message, count(*) AS n FROM logs GROUP BY message`, `{"type":"bar","x":"message","y":["n"]}`))
	if code != 200 || strings.Contains(b, "MARKER") {
		t.Fatalf("%d %s", code, b)
	}
	<-urls
	if _, sql, _ := sqlOfURL(t, got.URL); sql.Chart == nil || sql.Chart.Type != "bar" || sql.Chart.X != "message" || fmt.Sprint(sql.Chart.Y) != "[n]" {
		t.Errorf("the URL's chart: %+v", sql.Chart)
	}
	for text, want := range map[string]string{
		`SELECT message, 1 AS n FROM logs`: "more than one row",
		`SELECT message AS n FROM logs`:    "no column",
	} {
		if code, _, b := f.show(t, body(text, `{"type":"bar","x":"message","y":["n"]}`)); code != 400 || !strings.Contains(b, want) || strings.Contains(b, "MARKER") {
			t.Errorf("%s: %d %s", text, code, b)
		}
	}
}
