// Package query runs typed filters, a time range, a text search and a sort
// over the records of one source.
package query

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/schema"
)

// Row limits.
const (
	DefaultLimit = 100
	MaxLimit     = 10000
	// LogPageLimit is how many logs the page's Samples shows with no LIMIT,
	// which SQL from a page URL takes too (ToSQL). The page's twin is
	// LOG_LIMIT in internal/web/static/reading.js.
	LogPageLimit = 2500
)

// Group limits (Top): how many groups the table shows and the graph draws
// before the rest fold into "other".
const (
	DefaultTop  = 10
	MaxGraphTop = 50
)

// Range is the time window of a query.
type Range struct {
	From string `json:"from" toml:"from"`
	To   string `json:"to" toml:"to"`
}

// Filter is one field condition; filters combine with AND. Several values are
// alternatives: any of them matches, or for !=, not-contains and not-like none
// may. MultiValue says which operators take more than one.
type Filter struct {
	Field  string   `json:"field" toml:"field"`
	Op     string   `json:"op" toml:"op"`
	Values []string `json:"values" toml:"values"`
	// Or lists alternatives: the filter matches a record when it or any
	// alternative does. An alternative has no alternatives of its own.
	Or []Filter `json:"or,omitempty" toml:"or,omitempty"`
}

// Sort orders the result.
type Sort struct {
	Field string `json:"field" toml:"field"`
	Desc  bool   `json:"desc" toml:"desc"`
}

// newestByTime reports whether s is Samples' newest-first time order, the
// only one a Cursor or Reading works in.
func (s Sort) newestByTime() bool {
	return s.Field == "" || s.Field == "timestamp" && s.Desc
}

// Cursor pages a samples query in newest-first time order from a record
// instead of an offset: the records older than it, or, with Include, it too.
type Cursor struct {
	Seq     int64 `json:"seq"`
	Include bool  `json:"include,omitempty"`
}

// Aggregate is one metric: an operator over a numeric field. Op "count"
// needs no field (used by Plot).
type Aggregate struct {
	Op    string `json:"op" toml:"op"`
	Field string `json:"field,omitempty" toml:"field,omitempty"`
}

// Query is the saved/serialised query model.
type Query struct {
	// Source is record.SourceLog or record.SourceOtel
	// (record.ParseSource); "" means log.
	Source string `json:"source,omitempty" toml:"source,omitempty"`
	// App restricts a run to one app's records (record.Record.AppKey, the
	// _app_key column); "" and "*" mean every app. It is not saved with a
	// favorite. It is not the OTel service.name, which keeps its name.
	App     string   `json:"app,omitempty" toml:"-"`
	Range   Range    `json:"range" toml:"range"`
	Filters []Filter `json:"filters" toml:"filters"`
	Search  string   `json:"search" toml:"search"`
	// Columns are the samples view's pinned columns, shown in this order
	// first. One that no matched record holds shows empty, except a pin of
	// the built-in favorites (droppedWhenAbsent), which is left out.
	Columns []string `json:"columns" toml:"columns"`
	// Hide lists paths fill never adds; a pinned path in it is still shown.
	Hide []string `json:"hide,omitempty" toml:"hide,omitempty"`
	// Fill adds columns inferred from the matched records after the pins,
	// up to the column limit. nil means on when Columns is empty and off
	// otherwise (FillOn), so links and favorites saved before it keep
	// their columns.
	Fill  *bool `json:"fill,omitempty" toml:"fill,omitempty"`
	Sort  Sort  `json:"sort" toml:"sort"`
	Limit int   `json:"limit" toml:"limit"`
	// Offset skips that many sorted rows of a samples query, for the page's
	// "load more". It is not saved with a favorite.
	Offset int `json:"offset,omitempty" toml:"-"`
	// Cursor pages a samples query from a record instead of an offset. It
	// is not saved with a favorite.
	Cursor *Cursor `json:"cursor,omitempty" toml:"-"`
	// Reading returns a samples page's rows oldest first. Which records the
	// page holds doesn't change. It is not saved with a favorite.
	Reading bool `json:"reading,omitempty" toml:"-"`
	// Keep lists the columns the page has on show, so an edited query keeps
	// them: a pin in it shows even when no matched record holds it, and any
	// other path stays, as an adaptive column, while some matched record
	// holds it, past the column limit too (past the tally of the newest
	// matches nothing can tell, so it stays). It is not saved with a favorite.
	Keep []string `json:"keep,omitempty" toml:"-"`

	// Explore views. View is samples (default), table, graph or heatmap
	// (spans only). GroupBy and
	// Aggregates drive table and graph; Bucket and Plot drive graph.
	GroupBy    []string    `json:"groupBy,omitempty" toml:"groupBy,omitempty"`
	Aggregates []Aggregate `json:"aggregates,omitempty" toml:"aggregates,omitempty"`
	Bucket     string      `json:"bucket,omitempty" toml:"bucket,omitempty"`
	View       string      `json:"view,omitempty" toml:"view,omitempty"`
	Plot       *Aggregate  `json:"plot,omitempty" toml:"plot,omitempty"`
	Order      *Order      `json:"order,omitempty" toml:"order,omitempty"`
	// Chart is how the page draws a graph: "line" (the default) or
	// "stacked". The server only checks it, so favorites keep it.
	Chart string `json:"chart,omitempty" toml:"chart,omitempty"`
	// Top is how many groups the table and graph keep, ranked by Order;
	// 0 means DefaultTop. The table falls back to Limit when Top is 0 and
	// Limit is set. The graph keeps at most MaxGraphTop.
	Top int `json:"top,omitempty" toml:"top,omitempty,omitzero"`
	// Cell narrows any view to one heatmap cell, after the range, filters
	// and search. It is not saved with a favorite.
	Cell *HeatCell `json:"cell,omitempty" toml:"-"`
	// Focus narrows the records to an app's environment and worktree, as
	// plain column conditions (see Focus.Bound). It travels with a request
	// and is not saved with a favorite; its App comes from the query's.
	Focus *Focus `json:"focus,omitempty" toml:"-"`
	// Format asks /api/query for an export format (csv, tsv, md, json,
	// jsonl, yaml, toon, sql) instead of the page's JSON; "" means the
	// page's JSON. It is not saved with a favorite.
	Format string `json:"format,omitempty" toml:"-"`
}

// UnmarshalJSON reads a Query, taking the old "service" key for App when
// "app" is absent. The alias is kept for one release, for old links and
// clients; Marshal writes only "app".
//
// Because Query has this method, a struct that embeds Query anonymously
// promotes it: json.Unmarshal of the outer struct calls it, fills only the
// Query, and drops the outer struct's own fields. Give an embedded Query a
// field name, or decode the outer fields separately.
func (q *Query) UnmarshalJSON(b []byte) error {
	type plain Query
	aux := struct {
		*plain
		Service *string `json:"service"`
	}{plain: (*plain)(q)}
	if err := json.Unmarshal(b, &aux); err != nil {
		return err
	}
	if aux.Service != nil {
		var has struct {
			App *string `json:"app"`
		}
		if err := json.Unmarshal(b, &has); err != nil {
			return err
		}
		if has.App == nil {
			q.App = *aux.Service
		}
	}
	return nil
}

// MatchOnly returns q without what only shapes a result (the view, sort,
// groups, metrics, graph settings, columns and paging), leaving how it
// matches records: range, search, filters and focus.
func (q Query) MatchOnly() Query {
	q.View, q.Sort, q.GroupBy, q.Aggregates, q.Plot, q.Order = "", Sort{}, nil, nil, nil, nil
	q.Top, q.Columns, q.Limit, q.Offset, q.Bucket, q.Chart = 0, nil, 0, 0, "", ""
	q.Cursor, q.Reading = nil, false
	return q
}

// FillOn reports whether fill adds columns: Fill when set, otherwise on
// exactly when no column is pinned.
func (q Query) FillOn() bool {
	if q.Fill != nil {
		return *q.Fill
	}
	return len(q.Columns) == 0
}

// Charts are the graph styles the page can draw.
var Charts = []string{"line", "stacked"}

// Order ranks the groups of the table and graph by a metric: count or one of
// the aggregates. Groups with no value for the metric always come last.
type Order struct {
	Op    string `json:"op" toml:"op"`
	Field string `json:"field,omitempty" toml:"field,omitempty"`
	Asc   bool   `json:"asc,omitempty" toml:"asc,omitempty"`
}

// OpsFor lists the operators valid for a field type.
func OpsFor(t schema.Type) []string {
	var ops []string
	switch t {
	case schema.TInt, schema.TFloat, schema.TDuration, schema.TTimestamp:
		ops = []string{"=", "!=", "<", "<=", ">", ">="}
	case schema.TString:
		ops = []string{"=", "!=", "contains", "not-contains", "starts-with", "like", "not-like", "regex"}
	case schema.TBool:
		ops = []string{"="}
	case schema.TJSON:
		ops = []string{"contains", "not-contains", "regex"}
	}
	return append(ops, "empty", "not-empty")
}

// CanonOp is op under its current name: "in" is "=" and "not-in" is "!=",
// which take several values. Old links, saved favorites and clients still send
// them.
func CanonOp(op string) string {
	switch op {
	case "in":
		return "="
	case "not-in":
		return "!="
	}
	return op
}

// MultiValue reports whether op, under its current name (CanonOp), takes
// several values on a field of type t. It doesn't say that op is valid for t:
// OpsFor does.
func MultiValue(t schema.Type, op string) bool {
	switch op {
	case "=", "!=":
		return t != schema.TBool && t != schema.TTimestamp
	case "contains", "not-contains", "starts-with", "like", "not-like":
		return true
	}
	return false
}

// endsInLoneBackslash reports whether a LIKE pattern ends in an escape
// character with nothing to escape, which DuckDB fails a query on.
func endsInLoneBackslash(v string) bool {
	return (len(v)-len(strings.TrimRight(v, `\`)))%2 == 1
}

func hasOp(t schema.Type, op string) bool {
	for _, o := range OpsFor(t) {
		if o == op {
			return true
		}
	}
	return false
}

func fieldType(s schema.Schema, path string) schema.Type {
	// Read as text, whatever a log's own values made the schema infer.
	if schema.IsOriginal(s.Source, path) {
		return schema.TString
	}
	if f, ok := s.Field(path); ok && f.Type != "" {
		return f.Type
	}
	// A log's level number is a number in a store that holds none too: the
	// Errors built-in compares it.
	if path == "severity_number" {
		return schema.TInt
	}
	return schema.TString
}

// target is a filter operand parsed for its field type.
type target struct {
	i int64
	f float64
	b bool
	t time.Time
	s string
}

// parseOperand parses one filter value for type t.
func parseOperand(t schema.Type, v string) (target, error) {
	var out target
	switch t {
	case schema.TInt:
		n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		if err != nil {
			return out, fmt.Errorf("%q is not an integer", v)
		}
		out.i, out.f = n, float64(n)
	case schema.TFloat:
		n, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil {
			return out, fmt.Errorf("%q is not a number", v)
		}
		out.f = n
	case schema.TDuration:
		n, ok := schema.ParseDuration(v)
		if !ok {
			return out, fmt.Errorf("%q is not a duration", v)
		}
		out.f = n
	case schema.TTimestamp:
		tm, err := ParseTime(v)
		if err != nil {
			return out, fmt.Errorf("%q is not a timestamp", v)
		}
		out.t = tm
	case schema.TBool:
		b, err := strconv.ParseBool(strings.TrimSpace(v))
		if err != nil {
			return out, fmt.Errorf("%q is not a boolean", v)
		}
		out.b = b
	default:
		out.s = v
	}
	return out, nil
}

// ParseTime accepts RFC 3339 or "2006-01-02 15:04:05[.000]" in local time.
func ParseTime(v string) (time.Time, error) {
	v = strings.TrimSpace(v)
	if t, err := time.Parse(time.RFC3339Nano, v); err == nil {
		return t, nil
	}
	return time.ParseInLocation("2006-01-02 15:04:05", v, time.Local)
}

// Validate rejects an unknown source, an operator that does not fit the
// field's type, a value that does not parse for it, and an unparseable range.
func (q Query) Validate(s schema.Schema) error {
	if _, ok := record.ParseSource(q.Source); !ok {
		return fmt.Errorf("unknown source %q", q.Source)
	}
	if err := validateFilters(s, q.Filters); err != nil {
		return err
	}
	if _, _, err := q.Range.Resolve(time.Now()); err != nil {
		return err
	}
	return q.validateExplore(s)
}

// FilterError is a filter Validate refused, and where it is: Index in
// Query.Filters, and Alt in that filter's Or (-1: the filter itself). The
// page puts the message on that filter's row.
type FilterError struct {
	Index, Alt int
	Err        error
}

func (e *FilterError) Error() string { return e.Err.Error() }
func (e *FilterError) Unwrap() error { return e.Err }

// validateFilters checks each filter and each of its alternatives, which
// can't have alternatives of their own. Its error is a *FilterError.
func validateFilters(s schema.Schema, filters []Filter) error {
	for i, f := range filters {
		if err := validateFilter(s, f); err != nil {
			return &FilterError{Index: i, Alt: -1, Err: err}
		}
		for j, a := range f.Or {
			if len(a.Or) != 0 {
				return &FilterError{Index: i, Alt: j, Err: fmt.Errorf("filter on %q: an alternative can't have alternatives", a.Field)}
			}
			if err := validateFilter(s, a); err != nil {
				return &FilterError{Index: i, Alt: j, Err: err}
			}
		}
	}
	return nil
}

// validateFilter checks one filter's operator and values against its field.
func validateFilter(s schema.Schema, f Filter) error {
	f.Op = CanonOp(f.Op)
	t := fieldType(s, f.Field)
	if !hasOp(t, f.Op) {
		return fmt.Errorf("operator %q is not valid for %s field %q", f.Op, t, f.Field)
	}
	switch f.Op {
	case "empty", "not-empty":
		if len(f.Values) != 0 {
			return fmt.Errorf("operator %q takes no value", f.Op)
		}
		return nil
	}
	if MultiValue(t, f.Op) {
		if len(f.Values) == 0 {
			return fmt.Errorf("operator %q needs at least one value", f.Op)
		}
	} else if len(f.Values) != 1 {
		return fmt.Errorf("operator %q on %q needs exactly one value", f.Op, f.Field)
	}
	for _, v := range f.Values {
		if _, err := parseOperand(t, v); err != nil {
			return fmt.Errorf("field %q: %w", f.Field, err)
		}
		if (f.Op == "like" || f.Op == "not-like") && endsInLoneBackslash(v) {
			return fmt.Errorf(`field %q: the pattern ends in a single \ (write \\ for a backslash)`, f.Field)
		}
	}
	if f.Op == "regex" {
		// DuckDB's regexp_matches and Go's regexp both use RE2 syntax.
		if _, err := regexp.Compile(f.Values[0]); err != nil {
			return fmt.Errorf("field %q: bad regex: %w", f.Field, err)
		}
	}
	return nil
}

func (q Query) validateExplore(s schema.Schema) error {
	switch q.View {
	case "", "samples", "table", "graph", "live":
	case "heatmap":
		if src, _ := record.ParseSource(q.Source); src != record.SourceOtel {
			return fmt.Errorf("view heatmap needs spans (source otel)")
		}
	default:
		return fmt.Errorf("view %q: want samples, table, graph, heatmap or live", q.View)
	}
	if q.Cell != nil {
		if err := q.Cell.validate(); err != nil {
			return err
		}
	}
	if q.Focus != nil {
		if err := q.Focus.Validate(); err != nil {
			return err
		}
	}
	if err := q.refuseOriginal(s); err != nil {
		return err
	}
	for _, g := range q.GroupBy {
		if g == "" {
			return fmt.Errorf("group-by field is empty")
		}
	}
	for _, a := range q.Aggregates {
		if !inList(AggregateOps, a.Op) {
			return fmt.Errorf("aggregate operator %q: want one of %s", a.Op, strings.Join(AggregateOps, ", "))
		}
		if a.Op == "error_rate" {
			if a.Field != "" {
				return fmt.Errorf("aggregate %q takes no field", a.Op)
			}
			continue
		}
		if a.Field == "" {
			return fmt.Errorf("aggregate %q needs a field", a.Op)
		}
		if t := fieldType(s, a.Field); !isNumericType(t) {
			return fmt.Errorf("aggregate %q needs a numeric field; %q is %s", a.Op, a.Field, t)
		}
	}
	if q.Offset < 0 {
		return fmt.Errorf("offset %d: want 0 or more", q.Offset)
	}
	if q.Cursor != nil && q.Offset > 0 {
		return errors.New("cursor and offset: want one of them")
	}
	if (q.Cursor != nil || q.Reading) && !q.Sort.newestByTime() {
		return errors.New("cursor and reading: want the newest-first time order")
	}
	if q.Top < 0 || q.Top > MaxLimit {
		return fmt.Errorf("top %d: want 1 to %d", q.Top, MaxLimit)
	}
	if q.Chart != "" && !inList(Charts, q.Chart) {
		return fmt.Errorf("chart %q: want one of %s", q.Chart, strings.Join(Charts, ", "))
	}
	if q.Bucket != "" && !inList(Buckets, q.Bucket) {
		return fmt.Errorf("bucket %q: want one of %s", q.Bucket, strings.Join(Buckets, ", "))
	}
	if p := q.Plot; p != nil && !(p.Op == "count" && p.Field == "") {
		found := false
		for _, a := range q.Aggregates {
			if a == *p {
				found = true
			}
		}
		if !found {
			return fmt.Errorf("plot %s(%s) must be count or one of the aggregates", p.Op, p.Field)
		}
	}
	if o := q.Order; o != nil && !(o.Op == "count" && o.Field == "") {
		found := false
		for _, a := range q.Aggregates {
			if a == (Aggregate{Op: o.Op, Field: o.Field}) {
				found = true
			}
		}
		if !found {
			return fmt.Errorf("order %s(%s) must be count or one of the aggregates", o.Op, o.Field)
		}
	}
	return nil
}

// refuseOriginal refuses a log's line as emitted (schema.OriginalPath) as a
// group, a sort or a metric's field: nearly every value is unique.
func (q Query) refuseOriginal(s schema.Schema) error {
	source := orSource(q.Source, s.Source)
	paths := append(slices.Clone(q.GroupBy), q.Sort.Field)
	for _, a := range q.Aggregates {
		paths = append(paths, a.Field)
	}
	for _, p := range paths {
		if schema.IsOriginal(source, p) {
			return fmt.Errorf("%s (%s) can only be a column or a filter", schema.OriginalLabel, schema.OriginalPath)
		}
	}
	return nil
}

// agoUnits are the units ParseAgo accepts, longest first so "ms" wins over "m".
var agoUnits = []struct {
	name string
	d    time.Duration
}{
	{"ms", time.Millisecond}, {"s", time.Second}, {"m", time.Minute},
	{"h", time.Hour}, {"d", 24 * time.Hour}, {"w", 7 * 24 * time.Hour},
}

// ParseAgo reads a positive relative time such as "24m", "3.7h", "1d" or
// "1d12h": one or more decimal numbers, each with a unit of ms, s, m, h, d
// (24 h) or w (7 d), case-insensitive.
func ParseAgo(s string) (time.Duration, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return 0, false
	}
	var total float64
	for s != "" {
		i := 0
		dot := false
		for i < len(s) && (s[i] >= '0' && s[i] <= '9' || s[i] == '.' && !dot) {
			dot = dot || s[i] == '.'
			i++
		}
		n, err := strconv.ParseFloat(s[:i], 64)
		if i == 0 || err != nil {
			return 0, false
		}
		s = s[i:]
		unit := time.Duration(0)
		for _, u := range agoUnits {
			if strings.HasPrefix(s, u.name) {
				unit = u.d
				s = s[len(u.name):]
				break
			}
		}
		if unit == 0 {
			return 0, false
		}
		total += n * float64(unit)
	}
	if total <= 0 || total > float64(math.MaxInt64) {
		return 0, false
	}
	return time.Duration(total), true
}

// Resolve turns the range into bounds. A zero from is unbounded; a zero to is
// unbounded above (the window ends "now", and records never arrive from the
// future on purpose, so a clock-skewed one is kept rather than hidden).
func (r Range) Resolve(now time.Time) (from, to time.Time, err error) {
	switch f := strings.TrimSpace(r.From); f {
	// this-run is a retired range: a saved link or favorite still holding it
	// reads as all.
	case "", "all", "this-run":
	default:
		if d, ok := ParseAgo(f); ok {
			from = now.Add(-d)
		} else if t, terr := time.Parse(time.RFC3339Nano, f); terr == nil {
			from = t
		} else {
			return from, to, fmt.Errorf("range from %q: want all, a relative time such as 1d or 3.7h, or RFC 3339", r.From)
		}
	}
	switch t := strings.TrimSpace(r.To); t {
	case "", "now":
	default:
		tm, terr := time.Parse(time.RFC3339Nano, t)
		if terr != nil {
			return from, to, fmt.Errorf("range to %q: want now or RFC 3339", r.To)
		}
		to = tm
	}
	return from, to, nil
}
