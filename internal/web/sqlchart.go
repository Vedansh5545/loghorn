package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// The most that a SQL view's chart draws.
const (
	maxChartSeries   = 10
	maxChartBars     = 50
	maxTimelineRows  = 200
	maxNamedColumns  = 20 // in a message
	chartTypesInText = "line, bar, timeline or table"
)

// chartSpec is how the page's q asks for a SQL view's result to be drawn, by
// column names. Type "table", or "", is no chart. A line and a bar take X, Y
// and Series; a timeline takes Label, Start and End.
type chartSpec struct {
	Type   string   `json:"type"`
	X      string   `json:"x,omitempty"`
	Y      []string `json:"y,omitempty"`
	Series string   `json:"series,omitempty"`
	Label  string   `json:"label,omitempty"`
	Start  string   `json:"start,omitempty"`
	End    string   `json:"end,omitempty"`
	// Of a line over time and a timeline: the range that the query read, which
	// the axis covers. Without it silence at either end doesn't show.
	From string `json:"from,omitempty"`
	To   string `json:"to,omitempty"`
}

// sqlChart is a chart ready to draw. A time is milliseconds since 1970.
type sqlChart struct {
	Type string `json:"type"`
	// Of a line and a bar: X are the places along the axis, each with one
	// value (null for none) in every series.
	XKind  string        `json:"x_kind,omitempty"` // time, number or text
	X      []any         `json:"x,omitempty"`
	Series []chartSeries `json:"series,omitempty"`
	// Joined is false for a line whose times have no bucket: whether two
	// points have a gap between them isn't known, so none is drawn as if not.
	Joined bool `json:"joined"`
	// Zoneless times (DATE, TIMESTAMP) are written as if in UTC: show them so.
	Zoneless bool `json:"zoneless,omitempty"`
	// Of a timeline: its rows by start, and the span of time drawn: the range
	// asked for, and any row outside it.
	Rows []chartRow `json:"rows,omitempty"`
	From float64    `json:"from"`
	To   float64    `json:"to"`
}

type chartSeries struct {
	Label  string     `json:"label"`
	Values []*float64 `json:"values"`
}

type chartRow struct {
	Label string   `json:"label"`
	Start float64  `json:"start"`
	End   *float64 `json:"end"` // null: open to the chart's To; Start for an event
}

// wanted reports whether c asks for a chart beside the table.
func (c *chartSpec) wanted() bool { return c != nil && c.Type != "" && c.Type != "table" }

// check refuses a chart that no result could fit.
func (c chartSpec) check() error {
	needs := func(what string) error {
		return fmt.Errorf("a %s chart needs %s, a column of the result", c.Type, what)
	}
	switch c.Type {
	case "line", "bar":
		switch {
		case c.Label != "" || c.Start != "" || c.End != "":
			return fmt.Errorf("a %s chart takes x, y and series, not label, start or end", c.Type)
		case c.X == "":
			return needs("x")
		case len(c.Y) == 0 || slices.Contains(c.Y, ""):
			return needs("y")
		}
		for i, y := range c.Y {
			if slices.Contains(c.Y[:i], y) {
				return fmt.Errorf("y names the column %q twice", y)
			}
		}
	case "timeline":
		switch {
		case c.X != "" || len(c.Y) > 0 || c.Series != "":
			return errors.New("a timeline chart takes label, start and end, not x, y or series")
		case c.Label == "":
			return needs("label")
		case c.Start == "":
			return needs("start")
		}
	default:
		return errors.New("the chart's type must be " + chartTypesInText)
	}
	if c.Type == "bar" && (c.From != "" || c.To != "") {
		return errors.New("a bar chart takes no from and to: it has no time axis")
	}
	return c.checkRange()
}

// checkRange refuses a From or To that is no time, or that are in the wrong
// order. Whether they need a zone is the time column's to say (timeRange).
func (c chartSpec) checkRange() error {
	var at [2]float64
	for i, b := range []struct{ name, text string }{{"from", c.From}, {"to", c.To}} {
		if b.text == "" {
			continue
		}
		t, _, ok := rangeTime(b.text)
		if !ok {
			return fmt.Errorf("the chart's %s must be a time such as 2026-01-31T14:00:00Z, not %q", b.name, b.text)
		}
		at[i] = t
	}
	if c.From != "" && c.To != "" && at[0] >= at[1] {
		return errors.New("the chart's from must be before its to")
	}
	return nil
}

// rangeTime reads a From or To as an ISO time or as DuckDB prints one, with a
// space before the clock and "+00" for a zone; zoned is whether it names one.
func rangeTime(s string) (at float64, zoned, ok bool) {
	s = strings.Replace(strings.TrimSpace(s), " ", "T", 1)
	for _, zone := range []string{"Z07:00", "Z07", ""} {
		for _, clock := range []string{"2006-01-02T15:04:05.999999999", "2006-01-02T15:04"} {
			if t, err := time.Parse(clock+zone, s); err == nil {
				return float64(t.UnixMicro()) / 1e3, zone != "", true
			}
		}
	}
	t, err := time.Parse(time.DateOnly, s)
	return float64(t.UnixMilli()), false, err == nil
}

// rangeNotes tells what the ends of c's range show about the times first to
// last of the column names, which are first and last in it. lead and tail are
// whether the range reaches past them there; step is 0 when the bucket isn't
// known, so that room may be no silence. The notes hold no time: they reach a
// model.
func (c chartSpec) rangeNotes(from, to, first, last, step float64, lead, tail bool, firstOf, lastOf string) []string {
	var notes []string
	if first < from-step || last > to {
		notes = append(notes, "some times lie outside the chart's from and to: check the range and its time zone")
	}
	if lead && first < to {
		notes = append(notes, fmt.Sprintf("the chart's range begins earlier: the result has nothing before the first %q", firstOf))
	}
	if tail && last >= from {
		notes = append(notes, fmt.Sprintf("the chart's range goes on: the result has nothing after the last %q", lastOf))
	}
	const advice = " doesn't show: give the chart "
	switch {
	case c.From == "" && c.To == "":
		notes = append(notes, fmt.Sprintf("silence before the first %q or after the last %q"+advice+"from and to, the range that the query reads", firstOf, lastOf))
	case c.From == "":
		notes = append(notes, fmt.Sprintf("silence before the first %q"+advice+"from too", firstOf))
	case c.To == "":
		notes = append(notes, fmt.Sprintf("silence after the last %q"+advice+"to too", lastOf))
	}
	return notes
}

// timeRange is the range asked for, for the time column name of DuckDB type
// typ: an infinity where there is none.
func (c chartSpec) timeRange(name, typ string) (from, to float64, err error) {
	from, to = math.Inf(-1), math.Inf(1)
	for _, b := range []struct {
		text string
		at   *float64
	}{{c.From, &from}, {c.To, &to}} {
		if b.text == "" {
			continue
		}
		at, zoned, _ := rangeTime(b.text) // check has refused what isn't a time
		if zoned == isZoneless(typ) {
			if zoned {
				return 0, 0, fmt.Errorf("the column %q is %s, without a time zone: write from and to without one", name, typ)
			}
			return 0, 0, fmt.Errorf("the column %q has a time zone: write from and to with one, as 2026-01-31T14:00:00Z", name)
		}
		*b.at = at
	}
	return from, to, nil
}

// The kinds of column a chart tells apart.
const (
	kindTime   = "time"
	kindNumber = "number"
	kindText   = "text"
)

func isZoneless(typ string) bool { return typ != "TIMESTAMPTZ" }

// columnKind is what a chart can do with a column of DuckDB type typ; "" for
// one that it can only show as text.
func columnKind(typ string) string {
	base, _, _ := strings.Cut(typ, "(")
	switch base {
	case "TIMESTAMPTZ", "TIMESTAMP", "TIMESTAMP_S", "TIMESTAMP_MS", "TIMESTAMP_NS", "DATE":
		return kindTime
	case "FLOAT", "DOUBLE", "DECIMAL":
		if strings.HasSuffix(typ, "]") {
			return ""
		}
		return kindNumber
	case "VARCHAR", "BOOLEAN", "UUID", "ENUM":
		if strings.HasSuffix(typ, "]") {
			return ""
		}
		return kindText
	}
	if isWhole(typ) {
		return kindNumber
	}
	return ""
}

func isWhole(typ string) bool {
	switch strings.TrimPrefix(typ, "U") {
	case "TINYINT", "SMALLINT", "INTEGER", "BIGINT", "HUGEINT":
		return true
	}
	return false
}

// buildChart draws the rows of a result (values as sqlCell gives them) as c
// asks. It returns notes on what the chart leaves out, or why the result
// can't be drawn so. No message holds a value: show_sql passes them to a
// model. A result without rows has no chart.
func buildChart(c chartSpec, cols []sqlColumn, rows [][]any, truncated bool) (*sqlChart, []string, error) {
	if err := c.check(); err != nil {
		return nil, nil, err
	}
	r := chartResult{cols: cols, rows: rows}
	build := r.plot
	if c.Type == "timeline" {
		build = r.timeline
	}
	return build(c, truncated)
}

var errChartCut = errors.New("the result is cut, so a chart would miss rows: group the rows, or select fewer")

type chartResult struct {
	cols []sqlColumn
	rows [][]any
}

// column finds the column called name.
func (r chartResult) column(name string) (int, error) {
	i := slices.IndexFunc(r.cols, func(c sqlColumn) bool { return c.Name == name })
	if i >= 0 {
		return i, nil
	}
	var names []string
	for _, c := range r.cols[:min(len(r.cols), maxNamedColumns)] {
		names = append(names, printable(c.Name))
	}
	more := ""
	if n := len(r.cols) - len(names); n > 0 {
		more = fmt.Sprintf(" and %d more", n)
	}
	return 0, fmt.Errorf("there is no column %q; the result has %s%s", name, strings.Join(names, ", "), more)
}

// printable is a column's name for a message, quoted when it holds what doesn't
// print: SELECT * takes its names from the recorded programs.
func printable(name string) string {
	if strings.ContainsFunc(name, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return strconv.Quote(name)
	}
	return name
}

// number finds the column called name, which must hold numbers.
func (r chartResult) number(name string) (int, error) {
	i, err := r.column(name)
	if err != nil {
		return 0, err
	}
	if typ := r.cols[i].Type; columnKind(typ) != kindNumber {
		hint := ""
		if typ == "INTERVAL" {
			hint = "; epoch(…) gives its seconds"
		}
		return 0, fmt.Errorf("the column %q is %s, not a number%s", name, typ, hint)
	}
	return i, nil
}

// time finds the column called name, which must hold times.
func (r chartResult) time(name string) (int, error) {
	i, err := r.column(name)
	if err != nil {
		return 0, err
	}
	if typ := r.cols[i].Type; columnKind(typ) != kindTime {
		return 0, fmt.Errorf("the column %q is %s, not a time", name, typ)
	}
	return i, nil
}

// plot is a line or a bar chart: one series for each y column and value of
// the series column, in the order in which they first come.
func (r chartResult) plot(c chartSpec, truncated bool) (*sqlChart, []string, error) {
	xi, err := r.column(c.X)
	if err != nil {
		return nil, nil, err
	}
	typ := r.cols[xi].Type
	kind := columnKind(typ)
	switch {
	case c.Type == "line" && kind != kindTime && kind != kindNumber:
		return nil, nil, fmt.Errorf("the column %q is %s: a line needs a time or a number as x; use a bar chart for names", c.X, typ)
	case c.Type == "bar" && kind == kindTime:
		return nil, nil, fmt.Errorf("the column %q is a time: use a line chart", c.X)
	case c.Type == "bar" && kind != kindText && !isWhole(typ):
		return nil, nil, fmt.Errorf("the column %q is %s: a bar chart needs a text or a whole number as x", c.X, typ)
	}
	from, to := math.Inf(-1), math.Inf(1)
	if kind == kindTime {
		if from, to, err = c.timeRange(c.X, typ); err != nil {
			return nil, nil, err
		}
	} else if c.From != "" || c.To != "" {
		return nil, nil, fmt.Errorf("the column %q is %s, not a time: a chart over it takes no from and to", c.X, typ)
	}
	var ys []int
	for _, name := range c.Y {
		i, err := r.number(name)
		if err != nil {
			return nil, nil, err
		}
		ys = append(ys, i)
	}
	si := -1
	if c.Series != "" {
		if si, err = r.column(c.Series); err != nil {
			return nil, nil, err
		}
	}
	switch {
	case len(r.rows) == 0:
		return nil, nil, nil
	case truncated:
		return nil, nil, errChartCut
	}

	out := &sqlChart{Type: c.Type, XKind: kind, Joined: true, Zoneless: kind == kindTime && isZoneless(typ)}
	type point struct {
		x      any
		num    float64 // of a time or a number
		values map[int]*float64
	}
	points := map[string]*point{} // by the text of x: a float64 can't tell big ids apart
	var order []*point
	groups := map[any]int{} // a value of the series column -> its place
	var groupNames []string
	dropped := 0
	for _, row := range r.rows {
		key, num, ok := cellText(row[xi]), 0.0, row[xi] != nil
		if kind != kindText {
			num, ok = place(row[xi], kind)
		}
		x := any(num)
		if c.Type == "bar" {
			x = key // a name, also when it is a number
		}
		if !ok {
			dropped++
			continue
		}
		g := 0
		if si >= 0 {
			v := row[si]
			if _, seen := groups[v]; !seen {
				groups[v] = len(groups)
				groupNames = append(groupNames, cellText(v))
			}
			g = groups[v]
		}
		p := points[key]
		if p == nil {
			p = &point{x: x, num: num, values: map[int]*float64{}}
			points[key] = p
			order = append(order, p)
		}
		if _, twice := p.values[g*len(ys)]; twice {
			by := fmt.Sprintf("for one %q", c.X)
			if si >= 0 {
				by += fmt.Sprintf(" and %q", c.Series)
			}
			return nil, nil, fmt.Errorf("there is more than one row %s: group the rows by it, or name the column that tells them apart as series", by)
		}
		for i, yi := range ys {
			p.values[g*len(ys)+i] = value(row[yi])
		}
	}
	if len(order) == 0 {
		return nil, nil, fmt.Errorf("%q is empty in every row", c.X)
	}
	n := max(1, len(groupNames)) * len(ys)
	if n > maxChartSeries {
		return nil, nil, fmt.Errorf("the chart has %d series; at most %d can be told apart. Keep the largest, or group the rest", n, maxChartSeries)
	}
	var notes []string
	if dropped > 0 {
		notes = append(notes, emptyNote(dropped, c.X))
	}
	// Before the sort: the query's ORDER BY picks the bars, not their size.
	if most := max(1, maxChartBars/n); c.Type == "bar" && len(order) > most {
		notes = append(notes, fmt.Sprintf("the chart shows the first %d of %d values of %q in the query's order, which ORDER BY sets; the table has them all", most, len(order), c.X))
		order = order[:most]
	}
	if kind != kindText {
		slices.SortStableFunc(order, func(a, b *point) int {
			switch {
			case a.num < b.num:
				return -1
			case a.num > b.num:
				return 1
			}
			return 0
		})
	}
	gaps := map[int]float64{} // a place in order -> a bucket missing before it
	// The ends of the range, where the axis must reach past the points.
	var lead, tail *float64
	if c.Type == "line" && kind == kindTime {
		times := make([]float64, len(order))
		for i, p := range order {
			times[i] = p.num
		}
		var step float64
		step, gaps, out.Joined = missingBuckets(times)
		switch {
		case len(times) == 1:
		case !out.Joined && len(times) == 2:
			notes = append(notes, fmt.Sprintf("the points are not joined: with only two times in %q, a gap can't be told from a step", c.X))
		case !out.Joined:
			notes = append(notes, fmt.Sprintf("the points are not joined: the times in %q are not evenly spaced, so a gap can't be told from a pause. time_bucket gives even times", c.X))
		default:
			// Buckets that are all far apart look like wider ones, so say
			// what was taken for the step.
			notes = append(notes, fmt.Sprintf("the line joins points %s apart, the smallest step in %q, and breaks at a longer one", stepText(step), c.X))
		}
		if len(times) < 3 || !out.Joined {
			step = 0 // unknown
		}
		first, last := times[0], times[len(times)-1]
		if missesBucket(first-step-from, step) && !math.IsInf(from, 0) {
			lead = &from
		}
		if missesBucket(to-last-2*step, step) && !math.IsInf(to, 0) {
			tail = &to
		}
		known := step > 0
		notes = append(notes, c.rangeNotes(from, to, first, last, step, known && lead != nil, known && tail != nil, c.X, c.X)...)
		if !known && (lead != nil || tail != nil) {
			notes = append(notes, fmt.Sprintf("the chart's range reaches past the times in %q, but the step isn't known, so that may be silence or only a pause", c.X))
		}
	}
	out.Series = make([]chartSeries, n)
	for i := range out.Series {
		label := c.Y[i%len(ys)]
		if si >= 0 {
			label = groupNames[i/len(ys)]
			if len(ys) > 1 {
				label += " · " + c.Y[i%len(ys)]
			}
		}
		out.Series[i].Label = label
	}
	empty := func(at float64) {
		out.X = append(out.X, at)
		for j := range out.Series {
			out.Series[j].Values = append(out.Series[j].Values, nil)
		}
	}
	if lead != nil {
		empty(*lead)
	}
	for i, p := range order {
		if at, ok := gaps[i]; ok {
			empty(at)
		}
		out.X = append(out.X, p.x)
		for j := range out.Series {
			out.Series[j].Values = append(out.Series[j].Values, p.values[j])
		}
	}
	if tail != nil {
		empty(*tail)
	}
	return out, notes, nil
}

// missesBucket reports whether a whole bucket of step lies between the points
// and an end of the range, room being what is left beside that bucket. A step
// of 0 is one that isn't known: any room then counts.
func missesBucket(room, step float64) bool {
	if step == 0 {
		return room > 0
	}
	return room >= -step/20 // days and months vary in length
}

const (
	hourMS = 3600e3
	dayMS  = 24 * hourMS
)

// missingBuckets takes the bucket of sorted, distinct times as the smallest
// step between two, and returns it and, by the place of the time after it, one
// bucket of each gap. ok is false when the times are not whole steps apart, or
// are only two, which could be any number of steps apart. The length of a day
// and a month varies, so their steps have slack.
func missingBuckets(times []float64) (step float64, gaps map[int]float64, ok bool) {
	if len(times) == 2 {
		return 0, nil, false
	}
	step = math.Inf(1)
	for i := 1; i < len(times); i++ {
		step = min(step, times[i]-times[i-1])
	}
	slack, perStep := 1.0, 0.0 // a time's microseconds are rounded
	switch {
	case step >= 28*dayMS:
		slack, perStep = dayMS, 3*dayMS // 28 to 31 days
	case step >= 23*hourMS && math.Abs(step-math.Round(step/dayMS)*dayMS) <= hourMS:
		step = math.Round(step/dayMS) * dayMS
		slack = hourMS
	case step < 10:
		slack = step / 10
	}
	gaps = map[int]float64{}
	for i := 1; i < len(times); i++ {
		d := times[i] - times[i-1]
		k := math.Round(d / step)
		if k < 1 || math.Abs(d-k*step) > slack+k*perStep {
			return 0, nil, false
		}
		if k > 1 {
			gaps[i] = times[i-1] + step
		}
	}
	return step, gaps, true
}

// stepText is a step of ms milliseconds in words: "5 minutes".
func stepText(ms float64) string {
	if ms >= 28*dayMS {
		if n := math.Round(ms / (30.4 * dayMS)); n > 1 {
			return fmt.Sprintf("about %v months", n)
		}
		return "about a month"
	}
	for _, u := range []struct {
		ms   float64
		name string
	}{{dayMS, "day"}, {hourMS, "hour"}, {60e3, "minute"}, {1e3, "second"}} {
		if n := ms / u.ms; n >= 1 && n == math.Trunc(n) {
			if n == 1 {
				return "1 " + u.name
			}
			return fmt.Sprintf("%v %ss", n, u.name)
		}
	}
	return strconv.FormatFloat(ms, 'f', -1, 64) + " ms"
}

// timeline has a row for each row of the result that has a start.
func (r chartResult) timeline(c chartSpec, truncated bool) (*sqlChart, []string, error) {
	li, err := r.column(c.Label)
	if err != nil {
		return nil, nil, err
	}
	ai, err := r.time(c.Start)
	if err != nil {
		return nil, nil, err
	}
	from, to, err := c.timeRange(c.Start, r.cols[ai].Type)
	if err != nil {
		return nil, nil, err
	}
	bi := -1
	if c.End != "" {
		if bi, err = r.time(c.End); err != nil {
			return nil, nil, err
		}
		if isZoneless(r.cols[ai].Type) != isZoneless(r.cols[bi].Type) {
			return nil, nil, fmt.Errorf("only one of %q (%s) and %q (%s) has a time zone: cast both to TIMESTAMPTZ", c.Start, r.cols[ai].Type, c.End, r.cols[bi].Type)
		}
	}
	switch {
	case len(r.rows) == 0:
		return nil, nil, nil
	case truncated:
		return nil, nil, errChartCut
	}
	out := &sqlChart{Type: c.Type, Zoneless: isZoneless(r.cols[ai].Type)}
	dropped, backwards := 0, 0
	for _, row := range r.rows {
		start, ok := place(row[ai], kindTime)
		if !ok {
			dropped++
			continue
		}
		cr := chartRow{Label: cellText(row[li]), Start: start}
		if bi < 0 { // events, which only start
			cr.End = &start
		} else {
			if end, ok := place(row[bi], kindTime); ok {
				if end < start {
					backwards++
					end = start
				}
				cr.End = &end
			}
		}
		out.Rows = append(out.Rows, cr)
	}
	if len(out.Rows) == 0 {
		return nil, nil, fmt.Errorf("%q is empty in every row", c.Start)
	}
	slices.SortStableFunc(out.Rows, func(a, b chartRow) int {
		switch {
		case a.Start < b.Start:
			return -1
		case a.Start > b.Start:
			return 1
		}
		return 0
	})
	var notes []string
	if dropped > 0 {
		notes = append(notes, emptyNote(dropped, c.Start))
	}
	if backwards == 1 {
		notes = append(notes, "1 row ends before it starts, and is drawn as a point")
	} else if backwards > 1 {
		notes = append(notes, fmt.Sprintf("%d rows end before they start, and are drawn as points", backwards))
	}
	if n := len(out.Rows); n > maxTimelineRows {
		notes = append(notes, fmt.Sprintf("the chart shows the first %d of %d rows by %q; the table has them all", maxTimelineRows, n, c.Start))
		out.Rows = out.Rows[:maxTimelineRows]
	}
	out.From, out.To = out.Rows[0].Start, out.Rows[0].Start
	for _, cr := range out.Rows {
		out.To = max(out.To, cr.Start)
		if cr.End != nil {
			out.To = max(out.To, *cr.End)
		}
	}
	endOf := c.Start
	if c.End != "" {
		endOf = c.End
	}
	open := slices.ContainsFunc(out.Rows, func(r chartRow) bool { return r.End == nil })
	first, last := out.From, out.To
	out.From, out.To = min(first, from), max(last, to)
	if math.IsInf(from, 0) {
		out.From = first
	}
	if math.IsInf(to, 0) {
		out.To = last
	}
	notes = append(notes, c.rangeNotes(from, to, first, last, 0, out.From < first, out.To > last && !open, c.Start, endOf)...)
	return out, notes, nil
}

func emptyNote(n int, column string) string {
	if n == 1 {
		return fmt.Sprintf("1 row has no %s, and is not in the chart", column)
	}
	return fmt.Sprintf("%d rows have no %s, and are not in the chart", n, column)
}

// place is v on an axis of kind time or number; false for none.
func place(v any, kind string) (float64, bool) {
	if kind == kindNumber {
		f := value(v)
		if f == nil {
			return 0, false
		}
		return *f, true
	}
	s, _ := v.(string)
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999", time.DateOnly} {
		if t, err := time.Parse(layout, s); err == nil {
			return float64(t.Unix())*1e3 + float64(t.Nanosecond())/1e6, true
		}
	}
	return 0, false
}

// value is the number v; nil for a null, NaN or an infinity.
func value(v any) *float64 {
	var f float64
	switch x := v.(type) {
	case int64:
		f = float64(x)
	case float64:
		f = x
	case json.Number:
		f, _ = x.Float64()
	case string: // one that JavaScript would round (sqlCell)
		var err error
		if f, err = strconv.ParseFloat(x, 64); err != nil {
			return nil
		}
	default:
		return nil
	}
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return nil
	}
	return &f
}

// cellText is v as the table writes it.
func cellText(v any) string {
	switch x := v.(type) {
	case nil:
		return "NULL"
	case float64: // as JavaScript does: 1000000, not 1e+06
		if b, err := json.Marshal(x); err == nil {
			return string(b)
		}
	}
	return fmt.Sprint(v)
}
