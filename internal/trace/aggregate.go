package trace

import (
	"math"
	"sort"
	"strconv"
	"time"

	"github.com/jimbeveridge/loghorn/internal/record"
)

// AggCap is the most traces one aggregate merges; the most recent are kept.
const AggCap = 1000

// MaxPicked is the most traces an aggregate over hand-picked traces merges.
const MaxPicked = 20

// pickedName names the synthetic root over hand-picked traces whose roots
// carry more than one name.
const pickedName = "selected traces"

// AggOptions selects the traces Aggregate merges.
type AggOptions struct {
	Name string
	App  string    // "" or "*": every app
	From time.Time // zero: open
	To   time.Time // zero: open
	Cap  int       // <= 0 means AggCap
	// TraceIDs, when non-empty, are the only candidate traces (the first
	// MaxPicked after normalizing and deduping); App, From, To and Cap are
	// ignored and Name is optional (see aggregatePicked).
	TraceIDs []string
}

// Slowest names the longest call of a merged node.
type Slowest struct {
	TraceID    string  `json:"traceId"`
	SpanID     string  `json:"spanId"`
	DurationMs float64 `json:"durationMs"`
}

// OpNode is the merge of the spans at one path of span names below the
// operation root, over every aggregated trace.
type OpNode struct {
	ID             string   `json:"id"`     // "n<index>"
	Parent         string   `json:"parent"` // "" for the root
	Depth          int      `json:"depth"`
	Children       int      `json:"children"`
	Name           string   `json:"name"`
	Type           string   `json:"type"`
	Apps           []string `json:"apps"`
	Traces         int      `json:"traces"`
	Calls          int      `json:"calls"`
	CallsPerTrace  float64  `json:"callsPerTrace"`
	P50Ms          float64  `json:"p50Ms"`
	P95Ms          float64  `json:"p95Ms"`
	TotalMs        float64  `json:"totalMs"`
	SelfMs         float64  `json:"selfMs"`
	TotalPct       float64  `json:"totalPct"`
	SelfPct        float64  `json:"selfPct"`
	Errors         int      `json:"errors"`
	SerialCalls    int      `json:"serialCalls"`
	SerialMs       float64  `json:"serialMs"`
	SerialPerTrace float64  `json:"serialPerTrace"`
	SerialPct      float64  `json:"serialPct"`
	Slowest        Slowest  `json:"slowest"`
}

// Operation is the aggregate of the traces whose operation root is named Name.
type Operation struct {
	Name             string    `json:"name"`
	App              string    `json:"app"`
	From             time.Time `json:"from,omitzero"`
	To               time.Time `json:"to,omitzero"`
	Traces           int       `json:"traces"`
	Matched          int       `json:"matched"`
	Capped           bool      `json:"capped"`
	Cap              int       `json:"cap"`
	OpTotalMs        float64   `json:"opTotalMs"`
	OutsideSpans     int       `json:"outsideSpans"`
	IncompleteTraces int       `json:"incompleteTraces"`
	TruncatedTraces  int       `json:"truncatedTraces"`
	NodesTruncated   bool      `json:"nodesTruncated"`
	Nodes            []OpNode  `json:"nodes"` // pre-order; never null
	// Hand-picked traces only: the normalized IDs merged, and those named
	// with no merged root (absent, or no root named Name).
	TraceIDs []string `json:"traceIds,omitempty"`
	Missing  []string `json:"missing,omitempty"`
}

// opRoot is a candidate operation root.
type opRoot struct {
	traceID, spanID, parent string
	time                    time.Time
	seq                     int
}

// later reports whether a starts after b (Seq breaks a tie).
func (a opRoot) later(b opRoot) bool {
	if !a.time.Equal(b.time) {
		return a.time.After(b.time)
	}
	return a.seq > b.seq
}

// merged accumulates one OpNode.
type merged struct {
	parent    int // -1 for the root
	name      string
	kids      []int
	durs      []float64
	selfMs    float64
	startSum  float64
	errors    int
	types     map[string]int
	apps      map[string]bool
	traces    int
	lastTrace int // index of the last trace that counted in traces
	serial    int
	serialMs  float64
	slow      Slowest
	slowTrace int
	slowSeq   int
}

// Aggregate merges the traces whose operation root (a span named o.Name whose
// parent is absent or not in recs) matches o. One root per trace, the
// earliest; the most recent o.Cap traces. It reports false when no root
// matches. With o.TraceIDs it merges those traces instead (aggregatePicked).
func Aggregate(recs []record.Record, o AggOptions) (Operation, bool) {
	if len(o.TraceIDs) > 0 {
		return aggregatePicked(recs, o)
	}
	limit := o.Cap
	if limit <= 0 {
		limit = AggCap
	}
	anyApp := o.App == "" || o.App == "*"

	// Pass 1: every span ID, and the candidate roots.
	ids := map[string]bool{}
	var cands []opRoot
	for i := range recs {
		r := &recs[i]
		if r.Source != record.SourceOtel {
			continue
		}
		tid, sid := record.TraceRef(r.Fields)
		if sid == "" {
			continue
		}
		ids[sid] = true
		if tid == "" {
			continue
		}
		if name, _ := r.Fields["name"].(string); name != o.Name {
			continue
		}
		if !anyApp && appOf(r) != o.App {
			continue
		}
		if (!o.From.IsZero() && r.Time.Before(o.From)) || (!o.To.IsZero() && r.Time.After(o.To)) {
			continue
		}
		p, _ := r.Fields["parent_span_id"].(string)
		cands = append(cands, opRoot{tid, sid, record.NormalizeSpanID(p), r.Time, r.Seq})
	}
	first := map[string]opRoot{}
	for _, c := range cands {
		if c.parent != "" && c.parent != c.spanID && ids[c.parent] {
			continue // a nested call
		}
		if f, ok := first[c.traceID]; !ok || f.later(c) {
			first[c.traceID] = c
		}
	}
	if len(first) == 0 {
		return Operation{}, false
	}
	roots := make([]opRoot, 0, len(first))
	for _, c := range first {
		roots = append(roots, c)
	}
	sort.Slice(roots, func(i, j int) bool { return roots[i].later(roots[j]) })
	out := Operation{Name: o.Name, App: o.App, From: o.From, To: o.To, Matched: len(roots), Cap: limit, Nodes: []OpNode{}}
	if len(roots) > limit {
		roots, out.Capped = roots[:limit], true
	}

	// Pass 2: the span records of the kept traces.
	slot := make(map[string]int, len(roots))
	for i, c := range roots {
		slot[c.traceID] = i
	}
	groups := make([][]record.Record, len(roots))
	for i := range recs {
		r := &recs[i]
		if r.Source != record.SourceOtel {
			continue
		}
		tid, _ := record.TraceRef(r.Fields)
		if k, ok := slot[tid]; ok {
			groups[k] = append(groups[k], *r)
		}
	}

	// Merge each trace's operation subtree, most recent trace first.
	mg := newMerger(&out)
	for ti, c := range roots {
		tr, ok := Build(groups[ti], c.traceID, Limit)
		groups[ti] = nil
		if ok {
			mg.add(tr, map[string]bool{c.spanID: true}, ti)
		}
	}
	return mg.finish()
}

// aggregatePicked merges the traces o.TraceIDs names, in that order. A
// trace's roots are its spans with no parent (or itself as parent), and, for
// each parent ID absent from the trace, its earliest child (as opRoot.later
// orders them); with o.Name, only those of that name. Every root of a trace
// merges: a second root of one name is a second call of its node. Roots of
// more than one name go under a synthetic root named pickedName, whose calls
// are the traces' extents (earliest root start to latest root end). It
// reports false when no trace has a root.
func aggregatePicked(recs []record.Record, o AggOptions) (Operation, bool) {
	var want []string
	slot := map[string]int{}
	for _, id := range o.TraceIDs {
		n := record.NormalizeTraceID(id)
		if _, dup := slot[n]; n == "" || dup || len(want) >= MaxPicked {
			continue
		}
		slot[n] = len(want)
		want = append(want, n)
	}
	groups := make([][]record.Record, len(want))
	for i := range recs {
		r := &recs[i]
		if r.Source != record.SourceOtel {
			continue
		}
		tid, _ := record.TraceRef(r.Fields)
		if k, ok := slot[tid]; ok {
			groups[k] = append(groups[k], *r)
		}
	}
	out := Operation{Name: o.Name, Cap: MaxPicked, Nodes: []OpNode{}}
	mg := newMerger(&out)
	for ti, tid := range want {
		rootIDs := pickedRoots(groups[ti], o.Name)
		merged := false
		if len(rootIDs) > 0 {
			if tr, ok := Build(groups[ti], tid, Limit); ok {
				merged = mg.add(tr, rootIDs, ti)
			}
		}
		groups[ti] = nil
		if merged {
			out.TraceIDs = append(out.TraceIDs, tid)
		} else {
			out.Missing = append(out.Missing, tid)
		}
	}
	out.Matched = out.Traces
	op, ok := mg.finish()
	if !ok {
		return Operation{}, false
	}
	if op.Name == "" {
		op.Name = pickedName
		if roots := mg.roots(); len(roots) == 1 {
			op.Name = mg.ms[roots[0]].name
		}
	}
	return op, true
}

// pickedRoots is the span IDs of one trace's roots (see aggregatePicked).
func pickedRoots(recs []record.Record, name string) map[string]bool {
	ids := map[string]bool{}
	for i := range recs {
		if _, sid := record.TraceRef(recs[i].Fields); sid != "" {
			ids[sid] = true
		}
	}
	roots := map[string]bool{}
	orphan := map[string]opRoot{} // absent parent ID -> its earliest child
	for i := range recs {
		r := &recs[i]
		tid, sid := record.TraceRef(r.Fields)
		if sid == "" {
			continue
		}
		if n, _ := r.Fields["name"].(string); name != "" && n != name {
			continue
		}
		p, _ := r.Fields["parent_span_id"].(string)
		p = record.NormalizeSpanID(p)
		switch {
		case p == "" || p == sid:
			roots[sid] = true
		case !ids[p]:
			c := opRoot{tid, sid, p, r.Time, r.Seq}
			if f, ok := orphan[p]; !ok || f.later(c) {
				orphan[p] = c
			}
		}
	}
	for _, c := range orphan {
		roots[c.spanID] = true
	}
	return roots
}

// merger merges the operation subtrees of traces into an Operation.
type merger struct {
	out   *Operation
	ms    []*merged
	index map[string]int // parent index + "\x00" + name -> merged index
	// Per merged trace: its extent (earliest root start to latest root end),
	// its earliest root's span ID, its trace ID and its trace index.
	extents []float64
	firstID []string
	traceID []string
	traceIx []int
}

func newMerger(out *Operation) *merger {
	return &merger{out: out, index: map[string]int{}}
}

// add merges the subtrees of tr rooted at the spans in rootIDs; ti orders
// traces for Slowest's ties. It reports whether any root merged.
func (mg *merger) add(tr Trace, rootIDs map[string]bool, ti int) bool {
	out := mg.out
	if tr.Truncated {
		out.TruncatedTraces++
	}
	var ris []int // pre-order
	spans := 0
	for i := range tr.Nodes {
		if tr.Nodes[i].Kind == KindSpan {
			spans++
			if rootIDs[tr.Nodes[i].ID] {
				ris = append(ris, i)
			}
		}
	}
	if len(ris) == 0 {
		return false // the roots fell past Build's limit
	}
	serial := map[string]bool{}
	for _, run := range tr.SerialRuns {
		for _, id := range run.Spans {
			serial[id] = true
		}
	}
	base, end := tr.Nodes[ris[0]].StartMs, 0.0
	for _, ri := range ris {
		n := &tr.Nodes[ri]
		base = math.Min(base, n.StartMs)
		end = math.Max(end, n.StartMs+n.DurationMs)
	}
	out.Traces++
	mg.extents = append(mg.extents, math.Max(end-base, 0))
	mg.firstID = append(mg.firstID, tr.Nodes[ris[0]].ID)
	mg.traceID = append(mg.traceID, tr.TraceID)
	mg.traceIx = append(mg.traceIx, ti)
	at := map[string]int{} // node ID -> merged index; -1 when dropped
	inside := 0
	for _, ri := range ris {
		if _, done := at[tr.Nodes[ri].ID]; done {
			continue // inside an earlier root's subtree
		}
		root := tr.Nodes[ri]
		out.OpTotalMs += root.DurationMs
		for i := ri; i < len(tr.Nodes); i++ {
			n := &tr.Nodes[i]
			if i > ri && n.Depth <= root.Depth {
				break
			}
			if n.Kind != KindSpan {
				continue
			}
			inside++
			p := -1
			if i > ri {
				var ok bool
				if p, ok = at[n.Parent]; !ok || p < 0 {
					at[n.ID] = -1
					continue
				}
			}
			key := strconv.Itoa(p) + "\x00" + n.Name
			m, ok := mg.index[key]
			if !ok {
				if len(mg.ms) >= Limit {
					out.NodesTruncated = true
					at[n.ID] = -1
					continue
				}
				m = len(mg.ms)
				mg.index[key] = m
				mg.ms = append(mg.ms, &merged{parent: p, name: n.Name, types: map[string]int{}, apps: map[string]bool{}, lastTrace: -1})
				if p >= 0 {
					mg.ms[p].kids = append(mg.ms[p].kids, m)
				}
			}
			at[n.ID] = m
			g := mg.ms[m]
			if g.lastTrace != ti {
				g.lastTrace = ti
				g.traces++
			}
			g.durs = append(g.durs, n.DurationMs)
			g.selfMs += n.SelfMs
			g.startSum += n.StartMs - base
			if n.Error {
				g.errors++
			}
			g.types[n.Type]++
			if n.App != "" {
				g.apps[n.App] = true
			}
			if serial[n.ID] {
				g.serial++
				g.serialMs += n.DurationMs
			}
			if len(g.durs) == 1 || n.DurationMs > g.slow.DurationMs ||
				(n.DurationMs == g.slow.DurationMs && (ti < g.slowTrace || ti == g.slowTrace && n.Seq < g.slowSeq)) {
				g.slow = Slowest{TraceID: tr.TraceID, SpanID: n.ID, DurationMs: n.DurationMs}
				g.slowTrace, g.slowSeq = ti, n.Seq
			}
		}
	}
	if outside := spans - inside; outside > 0 {
		out.OutsideSpans += outside
		out.IncompleteTraces++
	}
	return true
}

// roots is the merged indexes of the root nodes, in creation order.
func (mg *merger) roots() []int {
	var rs []int
	for i, g := range mg.ms {
		if g.parent < 0 {
			rs = append(rs, i)
		}
	}
	return rs
}

// finish emits the merged nodes, under a synthetic root when the roots
// carry more than one name. It reports false when nothing merged.
func (mg *merger) finish() (Operation, bool) {
	out, ms := mg.out, mg.ms
	if len(ms) == 0 {
		return Operation{}, false
	}
	roots := mg.roots()
	if len(roots) > 1 {
		out.OpTotalMs = 0
		for _, e := range mg.extents {
			out.OpTotalMs += e
		}
	}

	// Emit in pre-order: children by mean start offset, then name.
	pct := func(v float64) float64 {
		if out.OpTotalMs <= 0 {
			return 0
		}
		return finite(v / out.OpTotalMs * 100)
	}
	bySpot := func(xs []int) {
		sort.SliceStable(xs, func(i, j int) bool {
			a, b := ms[xs[i]], ms[xs[j]]
			sa, sb := a.startSum/float64(len(a.durs)), b.startSum/float64(len(b.durs))
			if sa != sb {
				return sa < sb
			}
			return a.name < b.name
		})
	}
	var emit func(m int, parent string, depth int)
	emit = func(m int, parent string, depth int) {
		g := ms[m]
		bySpot(g.kids)
		calls := len(g.durs)
		sort.Float64s(g.durs)
		total := 0.0
		for _, d := range g.durs {
			total += d
		}
		n := OpNode{
			ID:             "n" + strconv.Itoa(len(out.Nodes)),
			Parent:         parent,
			Depth:          depth,
			Children:       len(g.kids),
			Name:           g.name,
			Type:           mostCommon(g.types),
			Apps:           sortedKeys(g.apps),
			Traces:         g.traces,
			Calls:          calls,
			CallsPerTrace:  finite(float64(calls) / float64(g.traces)),
			P50Ms:          finite(nearestRank(g.durs, 50)),
			P95Ms:          finite(nearestRank(g.durs, 95)),
			TotalMs:        finite(total),
			SelfMs:         finite(g.selfMs),
			TotalPct:       pct(total),
			SelfPct:        pct(g.selfMs),
			Errors:         g.errors,
			SerialCalls:    g.serial,
			SerialMs:       finite(g.serialMs),
			SerialPerTrace: finite(float64(g.serial) / float64(g.traces)),
			SerialPct:      pct(g.serialMs),
			Slowest:        g.slow,
		}
		n.Slowest.DurationMs = finite(n.Slowest.DurationMs)
		out.Nodes = append(out.Nodes, n)
		id := n.ID
		for _, k := range g.kids {
			emit(k, id, depth+1)
		}
	}
	if len(roots) == 1 {
		emit(roots[0], "", 0)
	} else {
		out.Nodes = append(out.Nodes, mg.syntheticRoot(roots, pct))
		bySpot(roots)
		for _, r := range roots {
			emit(r, "n0", 1)
		}
	}
	out.OpTotalMs = finite(out.OpTotalMs)
	return *out, true
}

// syntheticRoot is the node above roots of more than one name: one call
// per trace, each its extent.
func (mg *merger) syntheticRoot(roots []int, pct func(float64) float64) OpNode {
	apps := map[string]bool{}
	for _, r := range roots {
		for a := range mg.ms[r].apps {
			apps[a] = true
		}
	}
	durs := append([]float64(nil), mg.extents...)
	total := 0.0
	slow := -1
	for i, d := range durs {
		total += d
		if slow < 0 || d > durs[slow] || d == durs[slow] && mg.traceIx[i] < mg.traceIx[slow] {
			slow = i
		}
	}
	slowest := Slowest{TraceID: mg.traceID[slow], SpanID: mg.firstID[slow], DurationMs: finite(durs[slow])}
	sort.Float64s(durs)
	n := len(durs)
	return OpNode{
		ID:            "n0",
		Children:      len(roots),
		Name:          pickedName,
		Type:          "span",
		Apps:          sortedKeys(apps),
		Traces:        n,
		Calls:         n,
		CallsPerTrace: 1,
		P50Ms:         finite(nearestRank(durs, 50)),
		P95Ms:         finite(nearestRank(durs, 95)),
		TotalMs:       finite(total),
		TotalPct:      pct(total),
		Slowest:       slowest,
	}
}

// nearestRank is the p-th percentile (0–100) of sorted: sorted[ceil(p/100·n)−1].
func nearestRank(sorted []float64, p float64) float64 {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	i := int(math.Ceil(p/100*float64(n))) - 1
	return sorted[min(max(i, 0), n-1)]
}

// mostCommon is the key with the highest count; ties go to the
// alphabetically first.
func mostCommon(c map[string]int) string {
	best, bestN := "", 0
	for k, n := range c {
		if n > bestN || (n == bestN && k < best) {
			best, bestN = k, n
		}
	}
	return best
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
