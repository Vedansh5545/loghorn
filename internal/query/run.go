package query

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/schema"
	"github.com/jimbeveridge/loghorn/internal/sqlcolor"
	"github.com/jimbeveridge/loghorn/internal/sqlfmt"
)

// Column describes one result column.
type Column struct {
	Path       string      `json:"path"`
	Label      string      `json:"label"`
	Type       schema.Type `json:"type"`
	Unit       string      `json:"unit"`
	Visualizer string      `json:"visualizer"`
	Group      bool        `json:"group,omitempty"` // a group-by column (table view)
	// Adaptive marks a samples column fill added, not a pinned one.
	Adaptive bool `json:"adaptive,omitempty"`
	// Total is a grouped table's count or sum over every group, those Top
	// cut included, for the page's percentages; nil for any other column.
	Total *float64 `json:"total,omitempty"`
}

// Cell is one value; V is nil for empty, the raw string with Bad set when the
// value does not fit the column's type.
type Cell struct {
	V   any  `json:"v"`
	Bad bool `json:"bad,omitempty"`
	// SQL colours a string in a column shown with the sql visualizer.
	SQL []sqlcolor.Token `json:"sql,omitempty"`
	// Stack is, on a message, the start of the record's stack trace, for the
	// cell's tooltip.
	Stack string `json:"stack,omitempty"`
}

// Row is one matched record.
type Row struct {
	Seq           int       `json:"seq"`
	Time          time.Time `json:"time"`
	TimeInherited bool      `json:"timeInherited,omitempty"`
	// SpanRoot is true for a span record with no parent span, the entry
	// point to the aggregate operation view.
	SpanRoot bool `json:"spanRoot,omitempty"`
	// Sev is a log's severity_number, for the name and the color of its
	// severity_text cell; set only with that column.
	Sev   int    `json:"sev,omitempty"`
	Cells []Cell `json:"cells"`
}

// Result is the answer to a query. A zero From means unbounded.
type Result struct {
	View        string   `json:"view"`
	Groups      int      `json:"groups,omitempty"` // table: groups before the limit
	Columns     []Column `json:"columns"`
	Rows        []Row    `json:"rows"`
	Graph       *Graph   `json:"graph,omitempty"`
	Heatmap     *Heatmap `json:"heatmap,omitempty"`
	Matched     int      `json:"matched"`
	StreamTotal int      `json:"streamTotal"`
	Truncated   bool     `json:"truncated"`
	// Remaining is, for a samples query, the matches past this page in the
	// query's order; Truncated is Remaining > 0.
	Remaining int       `json:"remaining,omitempty"`
	From      time.Time `json:"from"`
	To        time.Time `json:"to"`
	// FieldCounts is, for a samples query, how many of the tallied records
	// (the newest FieldCountsOf matched ones) hold each field path.
	FieldCounts   map[string]int `json:"fieldCounts,omitempty"`
	FieldCountsOf int            `json:"fieldCountsOf,omitempty"`
}

// maxExactInt is the largest magnitude a browser number holds exactly.
const maxExactInt = 1 << 53

type compiled struct {
	field   string
	typ     schema.Type
	sfield  schema.Field
	op      string
	targets []target
	or      []compiled
}

func compile(s schema.Schema, q Query) []compiled {
	return compileFilters(s, q.Filters)
}

func compileFilters(s schema.Schema, fs []Filter) []compiled {
	out := make([]compiled, 0, len(fs))
	for _, f := range fs {
		t := fieldType(s, f.Field)
		sf, ok := s.Field(f.Field)
		if !ok {
			sf = schema.Field{Path: f.Field, Type: t}
		}
		c := compiled{field: f.Field, typ: t, sfield: sf, op: CanonOp(f.Op)}
		for _, v := range f.Values {
			tg, _ := parseOperand(t, v) // Validate has checked
			if t == schema.TString || t == schema.TJSON {
				switch c.op {
				case "contains", "not-contains", "starts-with":
					tg.s = strings.ToLower(v)
				}
			}
			c.targets = append(c.targets, tg)
		}
		if len(f.Or) > 0 {
			c.or = compileFilters(s, f.Or)
		}
		out = append(out, c)
	}
	return out
}

// maxColumns is how many columns fill tops the samples view up to.
const maxColumns = schema.MaxColumns

// constantBatches is how many batches of fill candidates the constant
// check reads; past them, candidates are taken unchecked.
const constantBatches = 3

// droppedWhenAbsent are the pins left out while no matched record holds them:
// those of the built-in favorites that not every record has. The built-ins pin
// both names of an attribute OTel renamed, so that the one in use shows. Any
// other absent pin is the user's own choice and stays, empty.
var droppedWhenAbsent = map[string]bool{
	"http.request.method": true, "http.method": true,
	"http.response.status_code": true, "http.status_code": true,
	"http.route": true, "server.address": true,
	"url.full": true, "http.url": true,
	"db.system.name": true, "db.system": true,
	"db.query.text": true, "db.statement": true,
	"exception.type": true, "status_message": true, "service.name": true,
	"error.type":        true,
	"exception.message": true, "test.case.name": true, "test.suite.name": true,
}

// DroppedWhenAbsent reports whether a pin of path is left out of a result
// whose records don't hold it.
func DroppedWhenAbsent(path string) bool { return droppedWhenAbsent[path] }

// pickedColumn is one samples column: a pinned path or one fill added.
type pickedColumn struct {
	path     string
	adaptive bool
}

// constantFunc reports, for each path asked, whether every matched record
// holds the same value there.
type constantFunc func(paths []string) (map[string]bool, error)

func asPicked(paths []string, adaptive bool) []pickedColumn {
	out := make([]pickedColumn, len(paths))
	for i, p := range paths {
		out[i] = pickedColumn{p, adaptive}
	}
	return out
}

// samplesColumns picks the samples view's columns from counts, how many of
// the tallied records (tallied of the matched ones) hold each field path:
// the pins (q.Columns), in order and never cut by the limit, without those of
// droppedWhenAbsent that no tallied record holds (unless the tally left
// records out, one of which may hold it, or q.Keep has it); then, when
// q.FillOn() or no pin is shown, the other q.Keep paths some matched record
// holds (or may, past the tally), and fill's picks from schema.FillRanking until maxColumns are shown. Fill skips pinned and hidden (q.Hide) paths, and a
// non-basic field every matched record holds with one value (constant),
// unless that would leave no column at all.
// When nothing matched, the pins as given and q.Keep, or the schema's own
// default columns without any, so the table keeps its headings.
func samplesColumns(counts map[string]int, tallied, matched int, s schema.Schema, q Query, constant constantFunc) ([]pickedColumn, error) {
	none := matched == 0 || len(counts) == 0
	counts = schema.LevelCounts(s.Source, counts)
	keep := map[string]bool{}
	for _, p := range q.Keep {
		keep[p] = true
	}
	var cols []pickedColumn
	skip := map[string]bool{}
	for _, p := range q.Columns {
		skip[p] = true
		held := counts[p] > 0 || tallied < matched || none && len(keep) == 0
		if held || keep[p] || !droppedWhenAbsent[p] {
			cols = append(cols, pickedColumn{p, false})
		}
	}
	if !q.FillOn() && len(cols) > 0 {
		return cols, nil
	}
	for _, p := range q.Hide {
		skip[p] = true
	}
	for _, p := range q.Keep {
		if !skip[p] && (none || counts[p] > 0 || tallied < matched) {
			skip[p] = true
			cols = append(cols, pickedColumn{p, true})
		}
	}
	if none {
		if len(cols) == 0 {
			return asPicked(s.Columns, false), nil
		}
		return cols, nil
	}
	var cands []schema.FillCandidate
	for _, c := range schema.FillRanking(s.Source, intervalFields(counts, s), tallied) {
		if !skip[c.Path] {
			cands = append(cands, c)
		}
	}
	// Only a non-basic field every tallied record holds can be constant; one
	// record proves nothing (every field would be).
	check := func(c schema.FillCandidate) bool { return tallied > 1 && !c.Basic && counts[c.Path] == tallied }
	isConst := map[string]bool{}
	checked := map[string]bool{}
	batches := 0
	var skipped []string
	for i := 0; i < len(cands) && len(cols) < maxColumns; {
		c := cands[i]
		if check(c) && !checked[c.Path] && batches < constantBatches {
			// The next unchecked candidates, enough to fill the remaining
			// columns with a few to spare.
			var batch []string
			for _, d := range cands[i:] {
				if len(batch) == maxColumns-len(cols)+4 {
					break
				}
				if check(d) && !checked[d.Path] {
					batch = append(batch, d.Path)
				}
			}
			got, err := constant(batch)
			if err != nil {
				return nil, err
			}
			for _, p := range batch {
				checked[p], isConst[p] = true, got[p]
			}
			batches++
			continue
		}
		if isConst[c.Path] {
			skipped = append(skipped, c.Path)
		} else {
			cols = append(cols, pickedColumn{c.Path, true})
		}
		i++
	}
	if len(cols) == 0 {
		// Every candidate was constant: show them rather than no columns.
		cols = asPicked(skipped[:min(len(skipped), maxColumns)], true)
	}
	return cols, nil
}

// samplesRows fills res's columns and rows from the page of matched records.
func samplesRows(matched []*record.Record, picked []pickedColumn, s schema.Schema, res *Result) {
	res.Columns = []Column{}
	fields := make([]schema.Field, len(picked))
	for i, pc := range picked {
		p := pc.path
		f, ok := s.Field(p)
		if !ok {
			f = schema.Field{Path: p, Type: schema.TString, Visualizer: schema.DefaultVisualizer(p, schema.TString)}
		}
		fields[i] = f
		label := f.Label
		if label == "" {
			label = p
		}
		res.Columns = append(res.Columns, Column{Path: p, Label: label, Type: f.Type, Unit: f.Unit, Visualizer: f.Visualizer, Adaptive: pc.adaptive})
	}
	res.Rows = make([]Row, 0, len(matched))
	for _, r := range matched {
		row := Row{Seq: r.Seq, Time: r.Time, TimeInherited: r.TimeInherited, Cells: make([]Cell, len(fields))}
		if r.Source == record.SourceOtel {
			ps, has := r.Fields["parent_span_id"]
			str, isStr := ps.(string)
			row.SpanRoot = !has || ps == nil || (isStr && str == "")
		}
		for i, f := range fields {
			row.Cells[i] = cell(r.Fields[f.Path], f)
			if s, ok := row.Cells[i].V.(string); ok && f.Visualizer == schema.VSQL && !row.Cells[i].Bad {
				row.Cells[i].SQL = sqlcolor.Tokens(s, sqlfmt.SystemOf(r.Fields))
			}
			switch f.Path {
			case "severity_text":
				_, row.Sev = record.Level(r.Fields)
			case "message":
				row.Cells[i].Stack = tooltipStack(r.Fields)
			}
		}
		res.Rows = append(res.Rows, row)
	}
}

// maxTooltipStack bounds the stack trace sent with each message, in bytes: a
// tooltip shows no more, and a trace may be a megabyte.
const maxTooltipStack = 4000

// tooltipStack is the record's stack trace, cut after a whole line, or "" for
// none or one that the message holds already.
func tooltipStack(fields map[string]any) string {
	stack, _ := fields["exception.stacktrace"].(string)
	if msg, _ := fields["message"].(string); stack == "" || strings.Contains(msg, stack) {
		return ""
	}
	if len(stack) <= maxTooltipStack {
		return stack
	}
	cut := strings.ToValidUTF8(stack[:maxTooltipStack], "")
	if i := strings.LastIndexByte(cut, '\n'); i > 0 {
		cut = cut[:i]
	}
	return cut + "\n…"
}

// intervalFields is s's fields as the matched records hold them: each
// field's Count becomes counts[path], the number of matched records holding
// it, and fields with none are dropped.
func intervalFields(counts map[string]int, s schema.Schema) []schema.Field {
	fs := make([]schema.Field, 0, len(s.Fields))
	for _, f := range s.Fields {
		if f.Count = counts[f.Path]; f.Count > 0 {
			fs = append(fs, f)
		}
	}
	return fs
}

// cell encodes a record value for the browser.
func cell(raw any, f schema.Field) Cell {
	v := schema.Convert(raw, f)
	switch {
	case v.Bad:
		return Cell{V: rawString(raw), Bad: true}
	case v.Empty:
		return Cell{}
	}
	switch f.Type {
	case schema.TInt:
		if v.Int > maxExactInt || v.Int < -maxExactInt {
			return Cell{V: strconv.FormatInt(v.Int, 10)}
		}
		return Cell{V: v.Int}
	case schema.TFloat, schema.TDuration:
		return Cell{V: v.Num}
	case schema.TTimestamp:
		return Cell{V: v.Time.UTC().Format(time.RFC3339Nano)}
	case schema.TBool:
		return Cell{V: v.Bool}
	case schema.TJSON:
		// JSON text, not the decoded value: the browser's JSON.parse would
		// round integers above 2^53, and json.Marshal keeps json.Number digits.
		return Cell{V: rawString(raw)}
	}
	return Cell{V: v.Str}
}

func rawString(raw any) string {
	switch x := raw.(type) {
	case string:
		return x
	case json.Number:
		return x.String()
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return ""
	}
	return string(b)
}
