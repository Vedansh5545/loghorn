package query

import (
	"encoding/json"
	"slices"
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
