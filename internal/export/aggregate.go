package export

import (
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/jimbeveridge/loghorn/internal/trace"
)

// OperationColumns are the columns of the flat Aggregate export: one row
// per merged node, in the tree's pre-order. With one trace, duration_ms,
// the mean per call, replaces p50_ms and p95_ms.
var OperationColumns = []string{"depth", "name", "type", "apps", "traces", "calls", "calls_per_trace", "p50_ms", "p95_ms", "total_ms", "total_pct", "self_ms", "self_pct", "errors", "serial_calls", "serial_pct", "slowest_trace_id", "slowest_span_id", "slowest_ms"}

// operationColumns is the header for op: OperationColumns, or with one
// trace the single duration_ms column in place of the percentiles.
func operationColumns(op trace.Operation) []string {
	if op.Traces != 1 {
		return OperationColumns
	}
	cols := make([]string, 0, len(OperationColumns)-1)
	for _, c := range OperationColumns {
		switch c {
		case "p50_ms":
			cols = append(cols, "duration_ms")
		case "p95_ms":
		default:
			cols = append(cols, c)
		}
	}
	return cols
}

// operationRows builds one row of operationColumns(op) per node.
func operationRows(op trace.Operation) [][]any {
	rows := make([][]any, 0, len(op.Nodes))
	for _, n := range op.Nodes {
		row := []any{int64(n.Depth), n.Name, nilIfEmpty(n.Type), nilIfEmpty(strings.Join(n.Apps, ",")), int64(n.Traces), int64(n.Calls), ms(n.CallsPerTrace)}
		if op.Traces == 1 {
			d := 0.0
			if n.Calls > 0 {
				d = n.TotalMs / float64(n.Calls)
			}
			row = append(row, ms(d))
		} else {
			row = append(row, ms(n.P50Ms), ms(n.P95Ms))
		}
		row = append(row, ms(n.TotalMs), ms(n.TotalPct), ms(n.SelfMs), ms(n.SelfPct), int64(n.Errors), int64(n.SerialCalls), ms(n.SerialPct),
			nilIfEmpty(n.Slowest.TraceID), nilIfEmpty(n.Slowest.SpanID), ms(n.Slowest.DurationMs))
		rows = append(rows, row)
	}
	return rows
}

// WriteOperation writes the aggregate op in format f: tsv, csv, jsonl (one
// row per node), md or json (one document).
// Its json keys are snake_case (trace_ids), not trace.Operation's camelCase
// tags: a test decodes an export with its own struct, not trace.Operation.
func WriteOperation(w io.Writer, f Format, op trace.Operation) error {
	switch f {
	case TSV, CSV, JSONL:
		return writeTable(w, f, table{header: operationColumns(op), rows: operationRows(op)})
	case MD:
		return writeOperationMD(w, op)
	case JSON:
		return writeIndented(w, operationObject(op))
	}
	return fmt.Errorf("%w for the aggregate: %s (want tsv, csv, md, json or jsonl)", ErrUnsupported, f)
}

// OperationNotes returns one note for each condition that makes the
// aggregate less than the whole answer.
func OperationNotes(op trace.Operation) []string {
	var notes []string
	if op.Capped {
		// Matched is the kept count, not how many matched: only Capped says
		// that there were more.
		notes = append(notes, fmt.Sprintf("merged the newest %d traces; more matched (at most %d)", op.Traces, op.Cap))
	}
	if op.IncompleteTraces > 0 {
		notes = append(notes, fmt.Sprintf("%d traces incomplete", op.IncompleteTraces))
	}
	if op.TruncatedTraces > 0 {
		notes = append(notes, fmt.Sprintf("%d traces truncated at %d records", op.TruncatedTraces, trace.Limit))
	}
	if op.OutsideSpans > 0 {
		notes = append(notes, fmt.Sprintf("%d spans outside the operation's root left out", op.OutsideSpans))
	}
	if op.NodesTruncated {
		notes = append(notes, fmt.Sprintf("the merged tree was cut at %d nodes", len(op.Nodes)))
	}
	if len(op.Missing) > 0 {
		notes = append(notes, "no root found in "+strings.Join(op.Missing, ", "))
	}
	return notes
}

func operationObject(op trace.Operation) object {
	var o object
	o.add("name", op.Name)
	o.add("from", zeroNil(op.From))
	o.add("to", zeroNil(op.To))
	o.add("traces", int64(op.Traces))
	o.add("matched", int64(op.Matched))
	o.add("capped", op.Capped)
	o.add("cap", int64(op.Cap))
	o.add("incomplete_traces", int64(op.IncompleteTraces))
	o.add("truncated_traces", int64(op.TruncatedTraces))
	o.add("outside_spans", int64(op.OutsideSpans))
	o.add("nodes_truncated", op.NodesTruncated)
	o.add("trace_ids", stringList(op.TraceIDs))
	o.add("missing", stringList(op.Missing))
	cols := operationColumns(op)
	nodes := []any{}
	for _, row := range operationRows(op) {
		var n object
		for i, c := range cols {
			n.add(c, row[i])
		}
		nodes = append(nodes, n)
	}
	o.add("nodes", nodes)
	return o
}

func stringList(ss []string) []any {
	out := []any{}
	for _, s := range ss {
		out = append(out, s)
	}
	return out
}

// zeroNil is t as RFC 3339 text, or null when unset.
func zeroNil(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return timeText(t)
}

func writeOperationMD(w io.Writer, op trace.Operation) error {
	title := "selected traces"
	if op.Name != "" {
		title = op.Name
	}
	fmt.Fprintf(w, "## Aggregate %s\n\n", mdEscape(title))
	if op.Name != "" {
		fmt.Fprintf(w, "- name: %s\n", mdEscape(op.Name))
	}
	if !op.From.IsZero() || !op.To.IsZero() {
		fmt.Fprintf(w, "- range: %s to %s\n", rangeEnd(op.From), rangeEnd(op.To))
	}
	fmt.Fprintf(w, "- traces: %d of %d\n- capped: %t\n- incomplete traces: %d\n- truncated traces: %d\n- outside spans: %d\n- nodes truncated: %t\n",
		op.Traces, op.Matched, op.Capped, op.IncompleteTraces, op.TruncatedTraces, op.OutsideSpans, op.NodesTruncated)
	if len(op.TraceIDs) > 0 {
		fmt.Fprintf(w, "- trace IDs: %s\n", strings.Join(op.TraceIDs, ", "))
	}
	if len(op.Missing) > 0 {
		fmt.Fprintf(w, "- missing: %s\n", strings.Join(op.Missing, ", "))
	}
	io.WriteString(w, "\n")
	rows := operationRows(op)
	for i, n := range op.Nodes {
		rows[i][1] = indentName(n.Depth, n.Name)
	}
	return writeMD(w, table{header: operationColumns(op), rows: rows})
}

// rangeEnd is one end of a range as text, "open" when unset.
func rangeEnd(t time.Time) string {
	if t.IsZero() {
		return "open"
	}
	return timeText(t)
}
