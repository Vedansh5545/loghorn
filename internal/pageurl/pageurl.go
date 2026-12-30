// Package pageurl reads and writes the web page's URLs:
//
//	/<app|tests>/<app>[/logs | /<span name>][?env=&branch=&from=&to=&view=&fav=&span=&focus=&q=]
//
// It has a twin for the page, internal/web/static/pageurl.js; both run
// testdata/cases.json, and nothing else builds or takes apart a page URL. The
// span name is a way to write one filter row, name = X. q is JSON of the
// settings that aren't at their default, the default built-in favorite's
// (All spans, All logs).
package pageurl

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jimbeveridge/loghorn/internal/query"
	"github.com/jimbeveridge/loghorn/internal/record"
)

// Page is what a page URL names. Pointers and flags keep "left out" apart
// from "empty". Start one from New: a zero Query is not the default view.
type Page struct {
	Last  bool   // "/": the last app, mode and query; nothing else is set
	Tests bool   // test data
	App   string // "" when the URL names none; "*" is All apps
	// Query holds the source, range, view and filters (the span name's row
	// included) and the rest, defaults filled in; App and Focus are unset.
	// Its View may be trace, aggregate or sql, which are the page's alone.
	Query     query.Query
	Trace     Trace   // the Trace view's IDs; set only in that view
	SQL       SQL     // the SQL view's query; set only in that view
	Env       *string // nil: not named; "*": All environments
	Branch    *string // with HasBranch: nil is (no branch)
	HasBranch bool
	Fav       *string // nil: the default built-in; "": none
	// Span and SpanFocus are the Trace view's selected span and the span it
	// is focused on.
	Span, SpanFocus string
	Bare            bool // no parameters at all
}

// Trace is the Trace view's row: trace IDs, or with Op "starts" prefixes.
type Trace struct {
	IDs []string `json:"ids"`
	Op  string   `json:"op"`
}

// SQL is the SQL view's query: its text, what its result shows, the repo's
// base branch ("" for main), and how the result is drawn (nil for the table
// alone).
type SQL struct {
	Text, Title, Base string
	Chart             *Chart
}

// Chart is how a SQL view's result is drawn, by the names of its columns. A
// line and a bar have X, Y and Series; a timeline Label, Start and End; a line
// and a timeline the range of time that the query read, From and To. Whether
// it fits the result is serve's to say.
type Chart struct {
	Type              string
	X                 string
	Y                 []string
	Series            string
	Label, Start, End string
	From, To          string
}

// ErrNotPage is Parse's error for a path that isn't a page's. With any other
// error the page is usable: the parts named are at their defaults.
var ErrNotPage = errors.New("not a page URL")

const (
	viewSamples = "samples"
	viewTrace   = "trace"
	viewSQL     = "sql"
	allSpans    = "global:all_spans"
	allLogs     = "global:all_logs"
)

// New is the default view of app ("" for none), as its URL without
// parameters reads. Clear Bare on a page with no app that is to open as it
// says: a bare one opens the last query.
func New(app string, tests bool) Page {
	return Page{Tests: tests, App: app, Query: defaultQuery(record.SourceOtel), Bare: !isDots(app)}
}

// NewLogs is New for app's logs.
func NewLogs(app string, tests bool) Page {
	p := New(app, tests)
	p.Query = defaultQuery(record.SourceLog)
	return p
}

// defaultQuery is the default built-in's query of source as the page opens
// it. TestDefaultsMatchBuiltins ties it to the built-ins.
// testdata/web/page_bodies.json at the repo's root holds these columns too
// (TestQuerySendsPageBody).
func defaultQuery(source string) query.Query {
	q := normal(query.Query{Source: source})
	if source == record.SourceLog {
		q.Columns = []string{"timestamp", "severity_text", "message"}
	} else {
		q.Columns = []string{"timestamp", "name", "duration_ms", "service.name"}
	}
	return q
}

func defaultFav(source string) string {
	if source == record.SourceLog {
		return allLogs
	}
	return allSpans
}

// isDots reports a path segment browsers collapse.
func isDots(s string) bool { return s == "." || s == ".." }

// Focus is the page's focus: its mode, environment and branch. It is nil when
// the URL names neither an environment nor a branch; the mode is then Tests.
func (p Page) Focus() *query.Focus {
	if p.Env == nil && !p.HasBranch {
		return nil
	}
	f := &query.Focus{App: p.App, Tests: p.Tests}
	set := func(fc query.Facet, v *string) {
		if f.Constraints == nil {
			f.Constraints = map[query.Facet]*string{}
		}
		f.Constraints[fc] = v
	}
	if p.Env != nil && *p.Env != "" && *p.Env != "*" {
		set(query.FacetEnv, p.Env)
	}
	if p.HasBranch {
		set(query.FacetBranch, p.Branch)
	}
	return f
}

// ---- reading ----

// Parse reads a page URL; its host and fragment are ignored. A path that
// isn't a page's is ErrNotPage. A parameter that can't be read is at its
// default, and the error names each such part.
func Parse(u *url.URL) (Page, error) {
	if u.Opaque != "" { // localhost:4380/app/shop: "localhost" is a scheme
		return Page{}, fmt.Errorf("%w: %s has no path; a host needs http:// before it", ErrNotPage, u)
	}
	path, ok := decodePath(u)
	if !ok {
		return Page{}, fmt.Errorf("%w: the path %s can't be read", ErrNotPage, u.EscapedPath())
	}
	if len(path) == 0 {
		return Page{Last: true}, nil
	}
	if (path[0] != "app" && path[0] != "tests") || len(path) > 3 ||
		slices.ContainsFunc(path[1:], func(s string) bool { return s == "" || isDots(s) }) {
		return Page{}, fmt.Errorf("%w: the path %s isn't /app or /tests, then /<app>, then /logs or /<span name>", ErrNotPage, u.EscapedPath())
	}
	p := Page{Tests: path[0] == "tests", Bare: true}
	if len(path) > 1 {
		p.App = path[1]
	}
	name, source := "", record.SourceOtel
	if len(path) > 2 {
		name = path[2]
	}
	if name == "logs" {
		name, source = "", record.SourceLog
	}

	params := splitParams(u.RawQuery)
	var errs []string
	bad := func(part, detail string) { errs = append(errs, "can't read "+part+" in the URL: "+detail) }
	// param is a parameter's value; false when it is absent or unreadable.
	param := func(key string) (string, bool) {
		raw, ok := params[key]
		if !ok {
			return "", false
		}
		v, ok := decodeParam(raw)
		if key == "env" && ok && v == "" {
			return "", false // as if it weren't there
		}
		p.Bare = false
		if !ok {
			bad(key, "a bad % escape")
			return "", false
		}
		return v, true
	}

	if raw, ok := params["app"]; ok && p.App == "" {
		if v, ok := decodeParam(raw); ok && isDots(v) {
			p.App, p.Bare = v, false
		}
	}
	if v, ok := param("env"); ok {
		p.Env = &v
	}
	if v, ok := param("branch"); ok {
		p.HasBranch = true
		if v != "" {
			p.Branch = &v
		}
	}
	from, to := "all", "now"
	if v, ok := param("from"); ok {
		if from, ok = readFrom(v); !ok {
			from = "all"
			bad("from", strconv.Quote(v)+" isn't all, a time such as 1h, or RFC 3339")
		}
	}
	if v, ok := param("to"); ok {
		if to, ok = readTo(v); !ok {
			to = "now"
			bad("to", strconv.Quote(v)+" isn't now or RFC 3339")
		}
	}
	view, hasView := param("view")
	fav, hasFav := param("fav")
	p.Span, _ = param("span")
	p.SpanFocus, _ = param("focus")
	var q map[string]any
	if v, ok := param("q"); ok {
		if q, ok = readObject(v); !ok {
			bad("q", "it isn't a JSON object")
		}
	}

	// With no app in the path, its other parts are in q.
	if v := q["source"]; v != nil && len(path) == 1 {
		if v == record.SourceOtel || v == record.SourceLog {
			source = v.(string)
		} else {
			bad("q", "source isn't otel or log")
		}
	}
	p.Query = defaultQuery(source)
	p.Query.Range = query.Range{From: from, To: to}
	if hasView {
		if v, ok := readView(view, source); ok {
			p.Query.View = v
		} else {
			bad("view", strconv.Quote(view)+" isn't a view of "+map[string]string{record.SourceOtel: "spans", record.SourceLog: "logs"}[source])
		}
	}
	if hasFav && fav != defaultFav(source) {
		p.Fav = &fav
	}
	for _, s := range settings {
		if v := q[s.key]; v != nil {
			if err := s.read(&p, v); err != nil {
				bad("q", s.key+" "+err.Error())
			}
		}
	}
	p.Query = normal(p.Query)
	p.Trace = normalTrace(p.Trace, p.Query.View)
	p.SQL = normalSQL(p.SQL, p.Query.View)
	if name != "" {
		p.Query.Filters = append([]query.Filter{nameRow(name)}, p.Query.Filters...)
	}
	if len(errs) > 0 {
		return p, errors.New(strings.Join(errs, "; "))
	}
	return p, nil
}

func nameRow(name string) query.Filter {
	return query.Filter{Field: "name", Op: "=", Values: []string{name}}
}

// decodePath is u's path as decoded segments, none for "/". It takes the path
// as it was written: u.Path has lost which slashes were escaped, and
// u.EscapedPath falls back to it when some other character wasn't escaped.
func decodePath(u *url.URL) ([]string, bool) {
	raw := u.EscapedPath()
	if s, err := url.PathUnescape(u.RawPath); err == nil && s == u.Path && u.RawPath != "" {
		raw = u.RawPath
	}
	if raw == "" || raw == "/" {
		return nil, true
	}
	if raw[0] != '/' {
		return nil, false
	}
	segs := strings.Split(raw[1:], "/")
	for i, s := range segs {
		d, err := url.PathUnescape(s)
		if err != nil || !utf8.ValidString(d) {
			return nil, false
		}
		segs[i] = d
	}
	return segs, true
}

// splitParams maps each parameter to its value as written; the first of a
// repeated one wins. url.ParseQuery would drop a pair holding ";".
func splitParams(raw string) map[string]string {
	out := map[string]string{}
	for _, pair := range strings.Split(raw, "&") {
		k, v, _ := strings.Cut(pair, "=")
		key, ok := decodeParam(k)
		if _, seen := out[key]; ok && !seen {
			out[key] = v
		}
	}
	return out
}

func decodeParam(raw string) (string, bool) {
	s, err := url.QueryUnescape(raw)
	return s, err == nil && utf8.ValidString(s)
}

// readObject reads a JSON object, its numbers as json.Number: one float64
// can't hold must not spoil the keys beside it.
func readObject(s string) (map[string]any, bool) {
	if !json.Valid([]byte(s)) { // Decode alone would take trailing text
		return nil, false
	}
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil {
		return nil, false
	}
	m, ok := v.(map[string]any)
	return m, ok
}

// stamp is an RFC 3339 time, stricter than time.Parse, which also takes a
// one-digit hour and a decimal comma. The page checks the same expression.
var stamp = regexp.MustCompile(`^\d{4}-(?:0[1-9]|1[0-2])-(?:0[1-9]|[12]\d|3[01])T(?:[01]\d|2[0-3]):[0-5]\d:[0-5]\d(?:\.\d+)?(?:Z|[+-](?:[01]\d|2[0-3]):[0-5]\d)$`)

func isStamp(s string) bool {
	if !stamp.MatchString(s) {
		return false
	}
	_, err := time.Parse(time.RFC3339Nano, s) // the day is in the month
	return err == nil
}

const space = " \t\r\n"

func readFrom(s string) (string, bool) {
	s = strings.Trim(s, space)
	if strings.ContainsFunc(s, unicode.IsSpace) {
		return "", false
	}
	_, ago := query.ParseAgo(s)
	return s, s == "all" || ago || isStamp(s)
}

func readTo(s string) (string, bool) {
	s = strings.Trim(s, space)
	return s, s == "now" || isStamp(s)
}

// readView reports whether logs or spans (source) have view v. Logs have no
// durations or root spans.
func readView(v, source string) (string, bool) {
	switch v {
	case viewSamples, "table", "graph", viewTrace, "live", viewSQL:
		return v, true
	case "heatmap", "aggregate":
		return v, source == record.SourceOtel
	}
	return "", false
}

// setting is one key of q. read sets it from its JSON value, never null, or
// leaves it at its default with an error saying what it should be.
type setting struct {
	key  string
	read func(*Page, any) error
	json func(Page) any
}

var settings = []setting{
	{"filters", func(p *Page, v any) error { return into(&p.Query.Filters, v, listOf(readFilter)) },
		func(p Page) any { return filtersJSON(p.Query.Filters) }},
	{"search", func(p *Page, v any) error { return into(&p.Query.Search, v, readText) },
		func(p Page) any { return p.Query.Search }},
	{"columns", func(p *Page, v any) error { return into(&p.Query.Columns, v, listOf(readText)) },
		func(p Page) any { return p.Query.Columns }},
	{"hide", func(p *Page, v any) error { return into(&p.Query.Hide, v, listOf(readText)) },
		func(p Page) any { return p.Query.Hide }},
	{"fill", func(p *Page, v any) error {
		on, err := readBool(v)
		if err == nil {
			p.Query.Fill = &on
		}
		return err
	}, func(p Page) any { return p.Query.FillOn() }},
	{"sort", func(p *Page, v any) error { return into(&p.Query.Sort, v, readSort) },
		func(p Page) any { return map[string]any{"field": p.Query.Sort.Field, "desc": p.Query.Sort.Desc} }},
	{"limit", func(p *Page, v any) error { return into(&p.Query.Limit, v, readCount) },
		func(p Page) any { return p.Query.Limit }},
	{"groupBy", func(p *Page, v any) error { return into(&p.Query.GroupBy, v, listOf(readText)) },
		func(p Page) any { return p.Query.GroupBy }},
	{"aggregates", func(p *Page, v any) error { return into(&p.Query.Aggregates, v, listOf(readAggregate)) },
		func(p Page) any {
			out := []any{}
			for _, a := range p.Query.Aggregates {
				out = append(out, metricJSON(a.Op, a.Field, false))
			}
			return out
		}},
	{"bucket", func(p *Page, v any) error { return into(&p.Query.Bucket, v, oneOf(query.Buckets)) },
		func(p Page) any { return p.Query.Bucket }},
	{"plot", func(p *Page, v any) error {
		a, err := readAggregate(v)
		if err == nil {
			p.Query.Plot = &a
		}
		return err
	}, func(p Page) any { return metricJSON(p.Query.Plot.Op, p.Query.Plot.Field, false) }},
	{"order", func(p *Page, v any) error {
		o, err := readOrder(v)
		if err == nil {
			p.Query.Order = &o
		}
		return err
	}, func(p Page) any { return metricJSON(p.Query.Order.Op, p.Query.Order.Field, p.Query.Order.Asc) }},
	{"chart", func(p *Page, v any) error { return into(&p.Query.Chart, v, oneOf(query.Charts)) },
		func(p Page) any { return p.Query.Chart }},
	{"top", func(p *Page, v any) error { return into(&p.Query.Top, v, readCount) },
		func(p Page) any { return p.Query.Top }},
	{"trace", func(p *Page, v any) error { return into(&p.Trace, v, readTrace) },
		func(p Page) any { return p.Trace }},
	{"sql", func(p *Page, v any) error { return into(&p.SQL, v, readSQL) },
		func(p Page) any { return sqlJSON(p.SQL) }},
}

func into[T any](dst *T, v any, read func(any) (T, error)) error {
	x, err := read(v)
	if err == nil {
		*dst = x
	}
	return err
}

// The readers below take null, inside a setting, as Go's zero value.

func readText(v any) (string, error) {
	s, ok := v.(string)
	if !ok && v != nil {
		return "", errors.New("isn't text")
	}
	return s, nil
}

func readBool(v any) (bool, error) {
	b, ok := v.(bool)
	if !ok && v != nil {
		return false, errors.New("isn't true or false")
	}
	return b, nil
}

func readCount(v any) (int, error) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, errors.New("isn't a number")
	}
	f, err := n.Float64()
	if err != nil || f != math.Trunc(f) || f < 0 || f > query.MaxLimit {
		return 0, fmt.Errorf("isn't a whole number from 0 to %d", query.MaxLimit)
	}
	return int(f), nil
}

func readMap(v any) (map[string]any, error) {
	m, ok := v.(map[string]any)
	if !ok && v != nil {
		return nil, errors.New("isn't an object")
	}
	return m, nil
}

func listOf[T any](read func(any) (T, error)) func(any) ([]T, error) {
	return func(v any) ([]T, error) {
		l, ok := v.([]any)
		if !ok && v != nil {
			return nil, errors.New("isn't a list")
		}
		out := make([]T, len(l))
		for i, x := range l {
			var err error
			if out[i], err = read(x); err != nil {
				return nil, fmt.Errorf("holds a value that %w", err)
			}
		}
		return out, nil
	}
}

func oneOf(values []string) func(any) (string, error) {
	return func(v any) (string, error) {
		s, err := readText(v)
		if err == nil && s != "" && !slices.Contains(values, s) {
			err = errors.New("isn't one of " + strings.Join(values, ", "))
		}
		return s, err
	}
}

func readFilter(v any) (f query.Filter, err error) {
	m, err := readMap(v)
	return f, errors.Join(err, into(&f.Field, m["field"], readText), into(&f.Op, m["op"], readText),
		into(&f.Values, m["values"], listOf(readText)), into(&f.Or, m["or"], listOf(readFilter)))
}

// readSort reads a sort; without desc it is descending, as on the page.
func readSort(v any) (s query.Sort, err error) {
	m, err := readMap(v)
	s.Desc = true
	if m["desc"] != nil {
		err = errors.Join(err, into(&s.Desc, m["desc"], readBool))
	}
	return s, errors.Join(err, into(&s.Field, m["field"], readText))
}

func readAggregate(v any) (a query.Aggregate, err error) {
	m, err := readMap(v)
	return a, errors.Join(err, into(&a.Op, m["op"], readText), into(&a.Field, m["field"], readText))
}

func readOrder(v any) (o query.Order, err error) {
	m, err := readMap(v)
	return o, errors.Join(err, into(&o.Op, m["op"], readText), into(&o.Field, m["field"], readText), into(&o.Asc, m["asc"], readBool))
}

func readTrace(v any) (t Trace, err error) {
	m, err := readMap(v)
	return t, errors.Join(err, into(&t.IDs, m["ids"], listOf(readText)), into(&t.Op, m["op"], readText))
}

func readSQL(v any) (s SQL, err error) {
	m, err := readMap(v)
	return s, errors.Join(err, into(&s.Text, m["text"], readText), into(&s.Title, m["title"], readText), into(&s.Base, m["base"], readText),
		into(&s.Chart, m["chart"], readChart))
}

func readChart(v any) (*Chart, error) {
	m, err := readMap(v)
	if m == nil {
		return nil, err
	}
	c := &Chart{}
	for k, dst := range c.names() {
		err = errors.Join(err, into(dst, m[k], readText))
	}
	return c, errors.Join(err, into(&c.Type, m["type"], readText), into(&c.Y, m["y"], listOf(readText)))
}

// names is c's settings that are one text each.
func (c *Chart) names() map[string]*string {
	return map[string]*string{"x": &c.X, "series": &c.Series, "label": &c.Label, "start": &c.Start, "end": &c.End, "from": &c.From, "to": &c.To}
}

// chartHas is the settings that each type of chart has, besides Type and Y.
var chartHas = map[string][]string{
	"line":     {"x", "series", "from", "to"},
	"bar":      {"x", "series"},
	"timeline": {"label", "start", "end", "from", "to"},
}

// ---- the normal form ----

// normal is q in the one form both languages compare and write: no nil part,
// a value the page wouldn't take at its default, and fill as FillOn has it.
// Its slices are q's or fresh, never changed in place. A source of "" is
// logs, as in query.Query.
func normal(q query.Query) query.Query {
	out := query.Query{Source: record.SourceOtel, Range: query.Range{From: "all", To: "now"}, View: viewSamples}
	if src, ok := record.ParseSource(q.Source); ok {
		out.Source = src
	}
	if v, ok := readFrom(q.Range.From); ok {
		out.Range.From = v
	}
	if v, ok := readTo(q.Range.To); ok {
		out.Range.To = v
	}
	if v, ok := readView(q.View, out.Source); ok {
		out.View = v
	}
	out.Filters = normalFilters(q.Filters)
	out.Search = clean(q.Search)
	out.Columns, out.Hide, out.GroupBy = cleanAll(q.Columns), cleanAll(q.Hide), cleanAll(q.GroupBy)
	fill := q.FillOn()
	out.Fill = &fill
	out.Sort = query.Sort{Desc: true}
	if q.Sort.Field != "" {
		out.Sort = query.Sort{Field: clean(q.Sort.Field), Desc: q.Sort.Desc}
	}
	if q.Limit > 0 && q.Limit <= query.MaxLimit {
		out.Limit = q.Limit
	}
	out.Aggregates = []query.Aggregate{}
	for _, a := range q.Aggregates {
		out.Aggregates = append(out.Aggregates, query.Aggregate{Op: clean(a.Op), Field: clean(a.Field)})
	}
	out.Plot, out.Order = &query.Aggregate{Op: "count"}, &query.Order{Op: "count"}
	if q.Plot != nil && q.Plot.Op != "" {
		out.Plot = &query.Aggregate{Op: clean(q.Plot.Op), Field: clean(q.Plot.Field)}
	}
	if q.Order != nil && q.Order.Op != "" {
		out.Order = &query.Order{Op: clean(q.Order.Op), Field: clean(q.Order.Field), Asc: q.Order.Asc}
	}
	out.Bucket, out.Chart, out.Top = "auto", "line", query.DefaultTop
	if slices.Contains(query.Buckets, q.Bucket) {
		out.Bucket = q.Bucket
	}
	if slices.Contains(query.Charts, q.Chart) {
		out.Chart = q.Chart
	}
	if q.Top > 0 && q.Top <= query.MaxLimit {
		out.Top = q.Top
	}
	return out
}

func normalFilters(fs []query.Filter) []query.Filter {
	out := make([]query.Filter, len(fs))
	for i, f := range fs {
		out[i] = query.Filter{Field: clean(f.Field), Op: query.CanonOp(clean(f.Op)), Values: cleanAll(f.Values)}
		if len(f.Or) > 0 {
			out[i].Or = normalFilters(f.Or)
		}
	}
	return out
}

// normalTrace is t as the page's normTrace (viewstate.js) has it: IDs split
// on commas and white space, each once whatever its case. The IDs belong to
// the Trace view: in another there are none.
func normalTrace(t Trace, view string) Trace {
	if view != viewTrace {
		return Trace{}
	}
	out := Trace{IDs: []string{}, Op: "="}
	seen := map[string]bool{}
	for _, id := range strings.FieldsFunc(clean(strings.Join(t.IDs, ",")), func(r rune) bool {
		return r == ',' || jsSpace(r)
	}) {
		if k := strings.ToLower(id); !seen[k] {
			seen[k] = true
			out.IDs = append(out.IDs, id)
		}
	}
	switch {
	case t.Op == "starts":
		out.Op = "starts"
	case t.Op == "in" || len(out.IDs) > 1:
		out.Op = "in"
	}
	return out
}

// normalSQL is s as the page's sqlFromQ (viewstate.js) has it: nothing without
// a text. It belongs to the SQL view: in another there is none.
func normalSQL(s SQL, view string) SQL {
	if view != viewSQL || strings.TrimFunc(s.Text, jsSpace) == "" {
		return SQL{}
	}
	return SQL{Text: clean(s.Text), Title: clean(s.Title), Base: clean(s.Base), Chart: normalChart(s.Chart)}
}

// normalChart is c as the page's chartFromQ has it: only what its type has,
// and nil for a type that draws nothing.
func normalChart(c *Chart) *Chart {
	if c == nil || chartHas[c.Type] == nil {
		return nil
	}
	out := &Chart{Type: c.Type}
	from, to := c.names(), out.names()
	for _, k := range chartHas[c.Type] {
		*to[k] = clean(*from[k])
	}
	if c.Type == "timeline" {
		return out
	}
	out.Y = []string{}
	for _, y := range c.Y {
		if y = clean(y); y != "" && !slices.Contains(out.Y, y) {
			out.Y = append(out.Y, y)
		}
	}
	return out
}

// sqlJSON is s as q holds it, nil for none: an empty part is left out.
func sqlJSON(s SQL) any {
	if s.Text == "" {
		return nil
	}
	m := map[string]any{"text": s.Text}
	if s.Title != "" {
		m["title"] = s.Title
	}
	if s.Base != "" {
		m["base"] = s.Base
	}
	if s.Chart != nil {
		c := map[string]any{"type": s.Chart.Type}
		if s.Chart.Y != nil {
			c["y"] = s.Chart.Y
		}
		for k, v := range s.Chart.names() {
			if *v != "" {
				c[k] = *v
			}
		}
		m["chart"] = c
	}
	return m
}

// jsSpace is JavaScript's \s: Go's white space but for U+0085, and U+FEFF.
func jsSpace(r rune) bool { return r == '\ufeff' || unicode.IsSpace(r) && r != '\u0085' }

// clean is s as valid UTF-8, as a URL and JSON must be.
func clean(s string) string { return strings.ToValidUTF8(s, "\ufffd") }

func cleanAll(list []string) []string {
	out := make([]string, len(list))
	for i, s := range list {
		out[i] = clean(s)
	}
	return out
}

// ---- writing ----

// String is the page's URL without a host, in the one form the page writes
// too: what is at its default is left out, and q's keys are sorted.
func (p Page) String() string {
	if p.Last {
		return "/"
	}
	p.Query = normal(p.Query)
	p.Trace = normalTrace(p.Trace, p.Query.View)
	p.SQL = normalSQL(p.SQL, p.Query.View)
	source := p.Query.Source
	q := map[string]any{}
	path := "/app"
	if p.Tests {
		path = "/tests"
	}
	inPath := p.App != "" && !isDots(p.App)
	switch {
	case inPath && source == record.SourceLog:
		path += "/" + escape(p.App, false) + "/logs"
	case inPath:
		path += "/" + escape(p.App, false)
		if i := pathRow(p.Query.Filters); i >= 0 {
			path += "/" + escape(p.Query.Filters[i].Values[0], false)
			p.Query.Filters = slices.Delete(p.Query.Filters, i, i+1) // normal's copy
		}
	case source == record.SourceLog:
		q["source"] = source
	}
	d := Page{Query: defaultQuery(source), Trace: normalTrace(Trace{}, p.Query.View)}
	for _, s := range settings {
		if v := s.json(p); encode(v) != encode(s.json(d)) {
			q[s.key] = v
		}
	}

	var params []string
	add := func(key, v string) { params = append(params, key+"="+escape(v, true)) }
	if isDots(p.App) {
		add("app", p.App)
	}
	if p.Env != nil && *p.Env != "" {
		add("env", *p.Env)
	}
	if p.HasBranch {
		branch := ""
		if p.Branch != nil {
			branch = *p.Branch
		}
		add("branch", branch)
	}
	if v := p.Query.Range.From; v != "all" {
		add("from", v)
	}
	if v := p.Query.Range.To; v != "now" {
		add("to", v)
	}
	if v := p.Query.View; v != viewSamples {
		add("view", v)
	}
	if p.Fav != nil && *p.Fav != defaultFav(source) {
		add("fav", *p.Fav)
	}
	if p.Span != "" {
		add("span", p.Span)
	}
	if p.SpanFocus != "" {
		add("focus", p.SpanFocus)
	}
	if len(q) > 0 {
		add("q", encode(q))
	}
	if len(params) == 0 && p.App == "" && !p.Bare {
		add("fav", defaultFav(source)) // without a parameter it would open the last query
	}
	if len(params) == 0 {
		return path
	}
	return path + "?" + strings.Join(params, "&")
}

// pathRow is the index of the filter row the path can hold: the only
// name = X row with one value and no alternatives, unless a segment X would
// read as something else. -1 is none.
func pathRow(fs []query.Filter) int {
	at := -1
	for i, f := range fs {
		if f.Field != "name" || f.Op != "=" || len(f.Values) != 1 || len(f.Or) > 0 {
			continue
		}
		if at >= 0 {
			return -1
		}
		at = i
	}
	if at >= 0 {
		if name := fs[at].Values[0]; name == "" || name == "logs" || isDots(name) {
			return -1
		}
	}
	return at
}

func filtersJSON(fs []query.Filter) []any {
	out := []any{}
	for _, f := range fs {
		m := map[string]any{"field": f.Field, "op": f.Op, "values": f.Values}
		if len(f.Or) > 0 {
			m["or"] = filtersJSON(f.Or)
		}
		out = append(out, m)
	}
	return out
}

func metricJSON(op, field string, asc bool) map[string]any {
	m := map[string]any{"op": op}
	if field != "" {
		m["field"] = field
	}
	if asc {
		m["asc"] = true
	}
	return m
}

// lineSeparators undoes the two escapes Go's encoder always writes and
// JSON.stringify doesn't. An escaped backslash is matched first, so that text
// that merely looks like one stays.
var lineSeparators = strings.NewReplacer(`\\`, `\\`, `\u2028`, "\u2028", `\u2029`, "\u2029")

// encode is v as JSON.stringify writes it, an object's keys sorted. v is
// built of maps, whose keys Go sorts, but for a Trace, whose fields are.
func encode(v any) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		panic(err) // v holds only strings, numbers, booleans, lists and maps
	}
	return lineSeparators.Replace(strings.TrimSuffix(b.String(), "\n"))
}

// escape percent-encodes s for a path segment, or a parameter's value, where
// "/", ":" and "," stay as they are. The rest that stays is safe unquoted or
// between single quotes in a shell.
func escape(s string, value bool) string {
	const hex = "0123456789ABCDEF"
	s = clean(s)
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' ||
			strings.IndexByte("-_.~*", c) >= 0 || value && strings.IndexByte("/:,", c) >= 0 {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hex[c>>4])
		b.WriteByte(hex[c&15])
	}
	return b.String()
}
