package query

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/schema"
)

// TestNumberOnlyLogsShowSeverityText: logs that hold a level number and no
// text (loghorn's import records) show the severity_text column, by default
// and as the log built-ins pin it, and their Errors filter runs.
func TestNumberOnlyLogsShowSeverityText(t *testing.T) {
	var recs []record.Record
	for i, n := range []string{"9", "17"} {
		r := rec(i+1, t0, "x")
		r.Fields["severity_number"] = json.Number(n)
		recs = append(recs, r)
	}
	b := newBackend(t, recs)
	s := b.schema(t, "*", "log")
	if !slices.Contains(s.Columns, "severity_text") {
		t.Errorf("schema columns = %v, want severity_text", s.Columns)
	}
	fill := true
	pins := []string{"timestamp", "severity_text", "message"}
	errors := []Filter{{Field: "severity_number", Op: ">=", Values: []string{"17"}}}
	for name, c := range map[string]struct {
		q    Query
		rows int
	}{
		"no columns":     {Query{}, 2},
		"all logs":       {Query{Columns: pins, Fill: &fill}, 2},
		"errors":         {Query{Columns: pins, Fill: &fill, Filters: errors}, 1},
		"nothing filled": {Query{Keep: []string{"severity_text"}, Fill: &fill}, 2},
	} {
		c.q.Source = record.SourceLog
		res := run(t, recs, s, c.q)
		i := slices.IndexFunc(res.Columns, func(col Column) bool { return col.Path == "severity_text" })
		if i < 0 || res.Columns[i].Visualizer != schema.VSeverity || len(res.Rows) != c.rows {
			t.Errorf("%s: columns %+v, %d rows", name, res.Columns, len(res.Rows))
		}
	}
	// A schema of records with no level still types the number.
	if err := (Query{Source: record.SourceLog, Filters: errors}).Validate(schema.Schema{}); err != nil {
		t.Errorf("Errors filter over an empty schema: %v", err)
	}
}

// TestRowSev: Samples and Live send the severity number with a log's row when
// severity_text is one of its columns, and only then.
func TestRowSev(t *testing.T) {
	var recs []record.Record
	for i, f := range []map[string]any{
		{"severity_text": "warn", "severity_number": json.Number("13")},
		{"severity_number": json.Number("18")},
		{"severity_text": "odd"},
		{},
	} {
		recs = append(recs, liveRec(i+1, f))
	}
	b := newBackend(t, recs)
	s := b.schema(t, "*", "log")
	pinned := false
	for _, c := range []struct {
		cols []string
		sevs []int
		json string
	}{
		{[]string{"severity_text"}, []int{13, 18, 0, 0}, `"sev":13`},
		{[]string{"severity_number", "severity_text"}, []int{13, 18, 0, 0}, `"sev":13`},
		{[]string{"severity_number"}, []int{0, 0, 0, 0}, ""},
		{[]string{"timestamp"}, []int{0, 0, 0, 0}, ""},
	} {
		q := Query{Source: record.SourceLog, App: "shop", Columns: c.cols, Fill: &pinned, Sort: Sort{Field: "timestamp"}}
		res := run(t, recs, s, q)
		var samples, lines []int
		for _, r := range res.Rows {
			samples = append(samples, r.Sev)
		}
		lv := live(t, b, s, q, LiveRequest{})
		for _, r := range lv.Rows {
			lines = append(lines, r.Sev)
		}
		if !slices.Equal(samples, c.sevs) || !slices.Equal(lines, c.sevs) {
			t.Errorf("%v: samples %v, live %v, want %v", c.cols, samples, lines, c.sevs)
		}
		for _, rows := range []any{res.Rows, lv.Rows} {
			out, err := json.Marshal(rows)
			if err != nil {
				t.Fatal(err)
			}
			if got := string(out); !strings.Contains(got, c.json) || c.json == "" && strings.Contains(got, `"sev"`) {
				t.Errorf("%v: %s, want %q", c.cols, got, c.json)
			}
		}
	}
}
