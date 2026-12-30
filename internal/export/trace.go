package export

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/jimbeveridge/loghorn/internal/query"
	"github.com/jimbeveridge/loghorn/internal/trace"
)

// TraceColumns are the columns of the flat Trace export: one row per node
// of the tree, in the tree's pre-order.
var TraceColumns = []string{"depth", "name", "kind", "app", "offset_ms", "start", "end", "duration_ms", "self_ms", "wait_ms", "critical", "serial", "error", "severity_text", "severity_number", "message", "skew_ms", "span_id", "parent_id", "trace_id"}

// WriteTraces writes the trace trees ts, ordered by start then trace ID, in
// format f: tsv, csv, jsonl (one row per node, trace_id on each), md or
// json (one section or element per trace).
func WriteTraces(w io.Writer, f Format, ts []trace.Trace) error {
	switch f {
	case TSV, CSV, JSONL, MD, JSON:
	default:
		return fmt.Errorf("%w for traces: %s (want tsv, csv, md, json or jsonl)", ErrUnsupported, f)
	}
	ts = append([]trace.Trace(nil), ts...)
	sort.SliceStable(ts, func(i, j int) bool {
		if !ts[i].Start.Equal(ts[j].Start) {
			return ts[i].Start.Before(ts[j].Start)
		}
		return ts[i].TraceID < ts[j].TraceID
	})
	switch f {
	case MD:
		return writeTracesMD(w, ts)
	case JSON:
		arr := make([]any, len(ts))
		for i := range ts {
			arr[i] = traceObject(&ts[i])
		}
		return writeIndented(w, arr)
	}
	var rows [][]any
	for i := range ts {
		rows = append(rows, traceRows(&ts[i])...)
	}
	return writeTable(w, f, table{header: TraceColumns, rows: rows})
}

// TraceNotes returns one note for each trace the export shows cut short.
func TraceNotes(ts []trace.Trace) []string {
	var notes []string
	for _, t := range ts {
		if t.Truncated {
			notes = append(notes, fmt.Sprintf("trace %s has more than %d records; the export shows the first %d", t.TraceID, trace.Limit, trace.Limit))
		}
	}
	return notes
}

// writeIndented writes v (an export document) as indented JSON.
func writeIndented(w io.Writer, v any) error {
	var out bytes.Buffer
	if err := json.Indent(&out, appendJSON(nil, v), "", "  "); err != nil {
		return err
	}
	out.WriteByte('\n')
	_, err := out.WriteTo(w)
	return err
}

// indentName prefixes name with two non-breaking spaces per depth level, so
// Markdown keeps the tree's shape.
func indentName(depth int, name string) string {
	return strings.Repeat("\u00a0\u00a0", depth) + name
}

// ms is a duration in milliseconds as an export number.
func ms(v float64) float64 { return query.Round15(v) }

// nodeTime is the instant ms after the trace start, as RFC 3339 text.
func nodeTime(start time.Time, ms float64) string {
	return timeText(start.Add(time.Duration(ms * float64(time.Millisecond))))
}

// idText is a node ID as the export names it: without the "missing:" prefix.
func idText(id string) string { return strings.TrimPrefix(id, "missing:") }

// traceRows builds one row of TraceColumns per node of t.
func traceRows(t *trace.Trace) [][]any {
	waits := trace.Waits(t)
	serial := map[string]int64{}
	for i, r := range t.SerialRuns {
		for _, id := range r.Spans {
			serial[id] = int64(i + 1)
		}
	}
	rows := make([][]any, 0, len(t.Nodes))
	for _, n := range t.Nodes {
		row := make([]any, len(TraceColumns))
		row[0] = int64(n.Depth)
		row[1] = n.Name
		row[2] = n.Kind
		row[3] = nilIfEmpty(n.App)
		row[4] = ms(n.StartMs)
		row[5] = nodeTime(t.Start, n.StartMs)
		span := n.Kind == trace.KindSpan
		if span || n.Kind == trace.KindMissing {
			row[6] = nodeTime(t.Start, n.StartMs+n.DurationMs)
			row[7] = ms(n.DurationMs)
		}
		if span {
			row[8] = ms(n.SelfMs)
			row[9] = ms(waits[n.ID])
			row[10] = n.Critical
			if s, ok := serial[n.ID]; ok {
				row[11] = s
			}
			row[16] = ms(n.SkewMs)
			row[17] = n.ID
		} else if n.Kind == trace.KindMissing {
			row[17] = idText(n.ID)
		}
		row[12] = n.Error
		row[13] = nilIfEmpty(n.SeverityText)
		if n.SeverityNumber != 0 {
			row[14] = int64(n.SeverityNumber)
		}
		row[15] = nilIfEmpty(n.Message)
		row[18] = nilIfEmpty(idText(n.Parent))
		row[19] = t.TraceID
		rows = append(rows, row)
	}
	return rows
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// traceObject is the JSON element of one trace.
func traceObject(t *trace.Trace) object {
	var o object
	o.add("trace_id", t.TraceID)
	o.add("start", timeText(t.Start))
	o.add("duration_ms", ms(t.DurationMs))
	o.add("span_count", int64(t.SpanCount))
	o.add("log_count", int64(t.LogCount))
	o.add("event_count", int64(t.EventCount))
	apps := []any{}
	for _, a := range t.Apps {
		apps = append(apps, a)
	}
	o.add("apps", apps)
	o.add("truncated", t.Truncated)
	nodes := []any{}
	for _, row := range traceRows(t) {
		var n object
		for i, c := range TraceColumns {
			if c != "trace_id" {
				n.add(c, row[i])
			}
		}
		nodes = append(nodes, n)
	}
	o.add("nodes", nodes)
	runs := []any{}
	for i, r := range t.SerialRuns {
		var ro object
		ro.add("run", int64(i+1))
		ro.add("parent_id", nilIfEmpty(idText(r.Parent)))
		ro.add("count", int64(r.Count))
		ro.add("wall_ms", ms(r.WallMs))
		spans := []any{}
		for _, s := range r.Spans {
			spans = append(spans, s)
		}
		ro.add("span_ids", spans)
		runs = append(runs, ro)
	}
	o.add("serial_runs", runs)
	self := []any{}
	for _, nt := range t.SelfTime {
		var s object
		s.add("name", nt.Name)
		s.add("count", int64(nt.Count))
		s.add("total_ms", ms(nt.TotalMs))
		s.add("self_ms", ms(nt.SelfMs))
		self = append(self, s)
	}
	o.add("self_time", self)
	return o
}

func writeTracesMD(w io.Writer, ts []trace.Trace) error {
	for i := range ts {
		t := &ts[i]
		if i > 0 {
			io.WriteString(w, "\n")
		}
		fmt.Fprintf(w, "## Trace %s\n\n", t.TraceID)
		fmt.Fprintf(w, "- start: %s\n- duration_ms: %s\n- spans: %d\n- logs: %d\n- events: %d\n- apps: %s\n- truncated: %t\n\n",
			timeText(t.Start), floatText(ms(t.DurationMs)), t.SpanCount, t.LogCount, t.EventCount, mdEscape(strings.Join(t.Apps, ", ")), t.Truncated)
		rows := traceRows(t)
		for j, n := range t.Nodes {
			rows[j][1] = indentName(n.Depth, n.Name)
		}
		if err := writeMD(w, table{header: TraceColumns, rows: rows}); err != nil {
			return err
		}
		if len(t.SerialRuns) > 0 {
			io.WriteString(w, "\n### Serial runs\n\n")
			var rr [][]any
			for k, r := range t.SerialRuns {
				rr = append(rr, []any{int64(k + 1), nilIfEmpty(idText(r.Parent)), int64(r.Count), ms(r.WallMs), strings.Join(r.Spans, ",")})
			}
			if err := writeMD(w, table{header: []string{"run", "parent_id", "count", "wall_ms", "span_ids"}, rows: rr}); err != nil {
				return err
			}
		}
		if len(t.SelfTime) > 0 {
			io.WriteString(w, "\n### Self time by name\n\n")
			var rr [][]any
			for _, nt := range t.SelfTime {
				rr = append(rr, []any{nt.Name, int64(nt.Count), ms(nt.TotalMs), ms(nt.SelfMs)})
			}
			if err := writeMD(w, table{header: []string{"name", "count", "total_ms", "self_ms"}, rows: rr}); err != nil {
				return err
			}
		}
	}
	return nil
}
