package query

import (
	"context"
	"database/sql"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/schema"
)

// Limits of one Live answer.
const (
	DefaultLiveLimit = 1000
	MaxLiveLimit     = MaxLimit
	// MaxLiveCell is how many runes of a cell the page shows. An answer
	// carries one more, which tells the page that the text was cut.
	MaxLiveCell = 2048
)

// liveCountCap is where LiveRequest.Count stops counting.
var liveCountCap = 50001 // a var so tests can count a few records

// LiveRequest says which of a query's records a Live answer holds, by record
// id (arrival order). With After, the first Limit of those after it, up to
// Upto (0: the newest written); else the newest Limit of those before Before
// (0: no bound).
type LiveRequest struct {
	After  int64 `json:"after"`
	Upto   int64 `json:"upto"`
	Before int64 `json:"before"`
	Limit  int   `json:"limit"` // 0: DefaultLiveLimit; at most MaxLiveLimit
	// Count asks only how many records follow After, up to liveCountCap.
	Count bool `json:"count"`
	// Instance is the serve instance the ids came from; "" is this one.
	Instance string `json:"instance"`
	// Restarted is set by the web handler when Instance is another serve's:
	// ids past the highest stored at this one's open may have been reused.
	Restarted bool `json:"-"`
}

// LiveResult is a Live answer.
type LiveResult struct {
	Columns []Column  `json:"columns"` // the asked columns, in order
	Rows    []LiveRow `json:"rows"`    // ascending by ID
	// Cursor is how far the answer looked: with After, up to this id; else
	// down to it, 0 at the store's start. It passes records that don't match.
	// With Count it stays at After.
	Cursor  int64 `json:"cursor"`
	More    bool  `json:"more"` // rows remain between Cursor and the bound
	Written int64 `json:"written"`
	Skipped int   `json:"skipped"` // records this serve lost to a full queue
	Count   int   `json:"count,omitempty"`
	// Reset means the request's ids may not name the records the page knew
	// by them (serve restarted and reuses ids): load the lines again.
	Reset bool `json:"reset,omitempty"`
	// Instance is the serve instance the ids are from (the web handler).
	Instance string `json:"instance"`
}

// LiveRow is one record of a Live answer.
type LiveRow struct {
	ID    int64 `json:"id"`
	Time  int64 `json:"t"`             // Unix ms, 0 for none
	Cells []any `json:"c"`             // per column; text cut to MaxLiveCell+1 runes
	Bad   []int `json:"bad,omitempty"` // cells whose value doesn't fit the type: raw text
	Sev   int   `json:"sev,omitempty"` // as Row.Sev
}

// LiveOnly is q with only what Live reads: the source, app, focus, filters
// and columns. The range, search, sort, limit and grouping don't apply.
func (q Query) LiveOnly() Query {
	return Query{Source: q.Source, App: q.App, Focus: q.Focus, Filters: q.Filters, Columns: q.Columns}
}

// Live answers r over the records q selects (LiveOnly) with an id of at most
// written, the highest the live writer has finished with
// (duckstore.Engine.Written). A higher id can be stored already, by an
// import, while a live record below it still waits to be written: passing it
// would lose that record. The caller reads written before it opens the
// transaction b reads in, and has dealt with r.Restarted.
func Live(ctx context.Context, b Backend, s schema.Schema, q Query, r LiveRequest, written int64) (LiveResult, error) {
	q = q.LiveOnly()
	if err := q.Validate(s); err != nil {
		return LiveResult{}, err
	}
	src := q.Source
	if src == "" {
		src = s.Source
	}
	src, _ = record.ParseSource(src)
	x := &liveRun{sqlRun: sqlRun{ctx: ctx, b: b, s: s, q: q}, src: src}
	conds := x.where(time.Time{}, time.Time{})
	x.match = conds()

	res := LiveResult{Columns: []Column{}, Rows: []LiveRow{}, Written: written}
	fields := make([]schema.Field, len(q.Columns))
	for i, p := range q.Columns {
		f := lookupField(s, p)
		fields[i] = f
		label := f.Label
		if label == "" {
			label = p
		}
		res.Columns = append(res.Columns, Column{Path: p, Label: label, Type: f.Type, Unit: f.Unit, Visualizer: f.Visualizer})
	}

	limit := r.Limit
	if limit <= 0 {
		limit = DefaultLiveLimit
	}
	limit = min(limit, MaxLiveLimit)
	forward := r.After > 0 || r.Count
	lo, hi := int64(0), written // the ids to look at: lo < _id <= hi
	order := "DESC"
	if forward {
		lo, order = max(r.After, 0), "ASC"
		if r.Upto > 0 {
			hi = min(hi, r.Upto)
		}
		res.Cursor = max(lo, hi)
	} else if r.Before > 0 {
		hi = min(hi, r.Before-1)
	}
	if r.Count {
		res.Cursor = lo
	}
	if hi <= lo {
		return res, nil
	}
	if r.Count {
		x.bound(lo, hi)
		err := x.row("SELECT count(*) FROM (SELECT _id FROM m LIMIT "+strconv.Itoa(liveCountCap)+")", nil, &res.Count)
		return res, err
	}

	// Two steps, as timeBound reads a page: the ids alone, then the columns
	// of that stretch of ids, so no sort or scan carries the columns of
	// every matching record.
	x.bound(lo, hi)
	ids, err := x.ids(order, limit+1)
	if err != nil {
		return LiveResult{}, err
	}
	if len(ids) > limit {
		ids, res.More = ids[:limit], true
		res.Cursor = ids[limit-1]
	}
	if len(ids) == 0 {
		return res, nil
	}
	first, last := ids[0], ids[len(ids)-1]
	if !forward {
		first, last = last, first
	}
	if res.Rows, err = x.rows(fields, first, last, len(ids)); err != nil {
		return LiveResult{}, err
	}
	return res, nil
}

// liveRun is a sqlRun whose relation is bounded by record id.
type liveRun struct {
	sqlRun
	src   string
	match string // the filters, over the relation's columns
	fargs []any  // the filters' arguments, once bound has added the relation's
	ready bool
}

// bound builds the WITH clause for the records with lo < _id <= hi. The
// bounds join the focus in the relation's innermost WHERE, so they reach the
// scan. It is called again after a column is added or for other bounds.
func (x *liveRun) bound(lo, hi int64) {
	if !x.ready {
		x.fargs, x.ready = x.args, true
	}
	cond, args := x.q.Focus.ForApp(x.q.App).Bound()
	cond = "(" + cond + ") AND _id > ? AND _id <= ?"
	args = append(args, lo, hi)
	rel, relArgs := x.b.Relation(x.src, x.q.App, x.q.Focus.Mode(), x.cols, cond, args)
	x.with = "WITH r AS (" + rel + "), m AS (SELECT * FROM r WHERE " + x.match + ") "
	x.args = append(relArgs, x.fargs...)
}

// ids is the first n matching ids in order.
func (x *liveRun) ids(order string, n int) ([]int64, error) {
	rows, err := x.query("SELECT _id FROM m ORDER BY _id "+order+" LIMIT "+strconv.Itoa(n), nil)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// rows is the n matching records from id first to last, with their values of
// fields. Text is cut in SQL, so a long message is never read out whole.
func (x *liveRun) rows(fields []schema.Field, first, last int64, n int) ([]LiveRow, error) {
	cut := func(e string) string { return "left(" + e + ", " + strconv.Itoa(MaxLiveCell+1) + ")" }
	sel := []string{"_id", "_time"}
	for _, f := range fields {
		i := x.need(f)
		val := v(i)
		if f.Type == schema.TString || f.Type == schema.TJSON {
			val = cut(val)
		}
		// attributes is parsed again only for a value that doesn't fit. A
		// promoted field's value is its column, which may come from the
		// resource attribute and not be at the field's own path.
		text := "json_extract_string(attributes, " + jsonPointer(f.Path) + ")"
		if slices.Contains(record.PromotedColumns, f.Path) {
			text = v(x.need(schema.Field{Path: f.Path, Type: schema.TString}))
		}
		raw := "CASE WHEN " + xb(i) + " THEN " + cut(text) + " END"
		sel = append(sel, val, xb(i), raw)
	}
	sevCol := "NULL"
	if slices.ContainsFunc(fields, func(f schema.Field) bool { return f.Path == "severity_text" }) {
		sevCol = v(x.need(schema.Field{Path: "severity_number", Type: schema.TInt}))
	}
	sel = append(sel, sevCol)
	x.bound(first-1, last)
	rows, err := x.query("SELECT "+strings.Join(sel, ", ")+" FROM m ORDER BY _id", nil)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]LiveRow, 0, n)
	vals := make([]any, len(fields))
	bad := make([]sql.NullBool, len(fields))
	raws := make([]sql.NullString, len(fields))
	var id int64
	var tm sql.NullTime
	var sev sql.NullInt64
	dest := []any{&id, &tm}
	for i := range fields {
		dest = append(dest, &vals[i], &bad[i], &raws[i])
	}
	dest = append(dest, &sev)
	for rows.Next() {
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		row := LiveRow{ID: id, Sev: int(sev.Int64), Cells: make([]any, len(fields))}
		if tm.Valid {
			row.Time = tm.Time.UnixMilli()
		}
		for i, f := range fields {
			if bad[i].Bool {
				row.Bad = append(row.Bad, i)
				row.Cells[i] = raws[i].String
				continue
			}
			row.Cells[i] = sqlCell(vals[i], f).V
		}
		out = append(out, row)
	}
	return out, rows.Err()
}
