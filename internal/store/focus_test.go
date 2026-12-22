package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/query"
	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/schema"
)

const res = "otel.resource."

// identRec is a log record of app shop at at, with message msg and the
// resource attributes kv (attr, value pairs, without the otel.resource.
// prefix).
func identRec(at time.Time, msg string, kv ...string) record.Record {
	f := map[string]any{"message": msg}
	for i := 0; i < len(kv); i += 2 {
		f[res+kv[i]] = kv[i+1]
	}
	return record.Record{Source: record.SourceLog, AppKey: "shop", Time: at, Fields: f, Raw: []byte(msg)}
}

// ws is the identity of a checkout of branch on host laptop.
func ws(branch string, kv ...string) []string {
	return append([]string{record.AttrHost, "laptop", record.AttrRepo, "git@github.com:me/shop.git", record.AttrBranch, branch}, kv...)
}

// focusBase is a time a few hours back, so as-of now sees every record.
func focusBase() time.Time { return time.Now().UTC().Add(-3 * time.Hour).Truncate(time.Second) }

// addAll adds recs and returns their ids in order.
func addAll(s *Store, recs []record.Record) []int {
	start := len(s.Records())
	for _, r := range recs {
		s.Add(r, time.Time{})
	}
	s.Flush()
	ids := make([]int, len(recs))
	for i := range recs {
		ids[i] = start + i + 1
	}
	return ids
}

// focusQuery runs a samples query of app's logs over all time with focus f.
func focusQuery(t *testing.T, s *Store, app string, f *query.Focus) query.Result {
	t.Helper()
	sch, err := s.Schema(app, record.SourceLog)
	if err != nil {
		t.Fatal(err)
	}
	sch = schema.Effective(sch, nil)
	q := query.Query{Source: record.SourceLog, App: app, Range: query.Range{From: "all"}, Limit: query.MaxLimit, Focus: f}
	r, err := s.Query(context.Background(), sch, q, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func rowSeqs(r query.Result) []int {
	var out []int
	for _, row := range r.Rows {
		out = append(out, row.Seq)
	}
	sort.Ints(out)
	return out
}

func sp(s string) *string { return &s }

// workspaceRecs is two worktrees of shop on laptop (main and fix-bids),
// each with two restarts of shop-api: ids 1-2 and 3-4 are main's, 5-6 and
// 7-8 fix-bids'. fix-bids' second instance starts at base+40m.
func workspaceRecs(base time.Time) []record.Record {
	inst := func(branch, id string, at time.Time, msg string) record.Record {
		return identRec(at, msg, ws(branch, "service.name", "shop-api", "service.instance.id", id)...)
	}
	return []record.Record{
		inst("main", "I1", base, "ok"),
		inst("main", "I1", base.Add(5*time.Minute), "err"),
		inst("main", "I2", base.Add(20*time.Minute), "ok"),
		inst("main", "I2", base.Add(25*time.Minute), "err"),
		inst("fix-bids", "I3", base.Add(time.Second), "ok"),
		inst("fix-bids", "I3", base.Add(5*time.Minute+time.Second), "err"),
		inst("fix-bids", "I4", base.Add(40*time.Minute), "ok"),
		inst("fix-bids", "I4", base.Add(45*time.Minute), "err"),
	}
}

// TestQueryFocusColumns: a focus selects records by their own env, repo and
// branch columns, whatever identity they carry: an instance id, a pid only,
// a launch id only, or none; NULL matches records without the attribute.
func TestQueryFocusColumns(t *testing.T) {
	s := New(ModeHistorical)
	defer s.Close()
	base := focusBase()
	at := func(i int) time.Time { return base.Add(time.Duration(i) * time.Minute) }
	launch := identRec(at(3), "launch", ws("fix-bids", "service.name", "shop-api")...)
	launch.Fields[record.RunIDField] = "L1"
	pid := identRec(at(1), "pid", ws("fix-bids", "service.name", "shop-worker")...)
	pid.Fields[res+"process.pid"] = json.Number("77")
	test := identRec(at(5), "test", ws("fix-bids")...)
	test.Fields["deployment.environment.name"] = "staging"
	ids := addAll(s, []record.Record{
		identRec(at(0), "inst", ws("fix-bids", "service.name", "shop-api", "service.instance.id", "I1")...),
		pid,
		identRec(at(2), "none", ws("fix-bids")...),
		launch,
		identRec(at(4), "main", ws("main", "service.instance.id", "I2")...),
		test,
		identRec(at(6), "no git", record.AttrHost, "laptop"),
	})
	branch := func(b *string, env string) *query.Focus {
		f := &query.Focus{Constraints: map[query.Facet]*string{query.FacetBranch: b}}
		if env != "" {
			f.Constraints[query.FacetEnv] = &env
		}
		return f
	}
	for _, c := range []struct {
		name string
		f    *query.Focus
		want []int
	}{
		{"fix-bids", branch(sp("fix-bids"), ""), []int{ids[0], ids[1], ids[2], ids[3], ids[5]}},
		{"fix-bids local/dev", branch(sp("fix-bids"), record.EnvDefault), ids[:4]},
		{"fix-bids local/staging", branch(sp("fix-bids"), envStaging), ids[5:6]},
		{"main", branch(sp("main"), ""), ids[4:5]},
		{"no branch", branch(nil, ""), ids[6:]},
		{"worktree", func() *query.Focus {
			f := query.WorktreeFocus("", sp(record.EnvDefault), sp("git@github.com:me/shop.git"), sp("fix-bids"))
			return &f
		}(), ids[:4]},
	} {
		r := focusQuery(t, s, "shop", c.f)
		if got := rowSeqs(r); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s = %v; want %v", c.name, got, c.want)
		}
		if r.StreamTotal != len(c.want) {
			t.Errorf("%s: stream total %d; want %d", c.name, r.StreamTotal, len(c.want))
		}
		if c.f.App != "" {
			t.Errorf("%s: the caller's focus was changed: App %q", c.name, c.f.App)
		}
	}
	// Without a focus: every record.
	if r := focusQuery(t, s, "shop", nil); r.Matched != len(ids) {
		t.Errorf("no focus: matched %d", r.Matched)
	}
}

func TestQueryFocusEmpty(t *testing.T) {
	s := New(ModeHistorical)
	defer s.Close()
	addAll(s, workspaceRecs(focusBase()))
	f := &query.Focus{Constraints: map[query.Facet]*string{query.FacetBranch: sp("nope")}}
	r := focusQuery(t, s, "shop", f)
	if r.Matched != 0 || len(r.Rows) != 0 || r.StreamTotal != 0 {
		t.Errorf("matched %d, rows %d, total %d", r.Matched, len(r.Rows), r.StreamTotal)
	}
}

func TestQueryFocusAllApps(t *testing.T) {
	s := New(ModeHistorical)
	defer s.Close()
	addAll(s, workspaceRecs(focusBase()))
	f := &query.Focus{Constraints: map[query.Facet]*string{query.FacetBranch: sp("nope")}}
	r := focusQuery(t, s, "*", f)
	if r.Matched != 8 {
		t.Errorf("All apps: matched %d", r.Matched)
	}
}

// countingBackend counts the statements sent through it.
type countingBackend struct {
	query.Backend
	n *int
}

func (c countingBackend) QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	*c.n++
	return c.Backend.QueryContext(ctx, q, args...)
}

func TestCountsFocus(t *testing.T) {
	s := New(ModeHistorical)
	defer s.Close()
	addAll(s, workspaceRecs(focusBase()))
	sch, err := s.Schema("shop", record.SourceLog)
	if err != nil {
		t.Fatal(err)
	}
	var stmts int
	queryBackend = func(b query.Backend) query.Backend { return countingBackend{b, &stmts} }
	defer func() { queryBackend = func(b query.Backend) query.Backend { return b } }()
	specs := []query.CountSpec{{App: "shop"}, {App: "shop", Search: "err"}}
	count := func(f *query.Focus) []int {
		t.Helper()
		got, err := s.Counts(context.Background(), sch, record.SourceLog, specs, time.Time{}, time.Time{}, f)
		if err != nil {
			t.Fatal(err)
		}
		var out []int
		for _, c := range got {
			if c.Err != "" {
				t.Fatalf("count error %s", c.Err)
			}
			out = append(out, c.N)
		}
		return out
	}
	stmts = 0
	f := &query.Focus{App: "shop", Constraints: map[query.Facet]*string{query.FacetBranch: sp("fix-bids")}}
	if got := count(f); !reflect.DeepEqual(got, []int{4, 2}) || stmts != 1 {
		t.Errorf("fix-bids counts = %v in %d statements; want [4 2] in 1", got, stmts)
	}
	if got := count(nil); !reflect.DeepEqual(got, []int{8, 4}) {
		t.Errorf("no focus counts = %v; want [8 4]", got)
	}
	// All apps: the focus does not apply.
	f.App = "*"
	if got := count(f); !reflect.DeepEqual(got, []int{8, 4}) {
		t.Errorf("All apps counts = %v; want [8 4]", got)
	}
}

func TestAggregateFocus(t *testing.T) {
	s := New(ModeHistorical)
	defer s.Close()
	base := focusBase()
	in := func(r record.Record, branch, inst string) record.Record {
		r.AppKey = "shop"
		kv := ws(branch, "service.instance.id", inst)
		for i := 0; i < len(kv); i += 2 {
			r.Fields[res+kv[i]] = kv[i+1]
		}
		return r
	}
	for _, r := range []record.Record{
		in(span(t, "1", "11", "", "GET /a", "shop-api", base), "main", "I1"),
		// Root 11's child, in the other workspace.
		in(span(t, "1", "12", "0000000000000011", "db", "shop-api", base.Add(time.Millisecond)), "fix-bids", "I2"),
		in(span(t, "2", "21", "", "GET /a", "shop-api", base.Add(time.Second)), "fix-bids", "I2"),
		in(span(t, "3", "31", "", "GET /a", "shop-api", base.Add(2*time.Second)), "main", "I1"),
	} {
		s.Add(r, time.Time{})
	}
	s.Flush()
	f := &query.Focus{Constraints: map[query.Facet]*string{query.FacetBranch: sp("main")}}
	got := aggregate(t, s, query.Query{App: "shop", Range: rng(time.Time{}, time.Time{}), Filters: named("GET /a"), Focus: f}).Records
	if ids := spanIDs(got); !reflect.DeepEqual(ids, []string{"11", "12", "31"}) {
		t.Errorf("main = %v; want [11 12 31]", ids)
	}
	if f.App != "" {
		t.Errorf("the caller's focus was changed: App %q", f.App)
	}
	// All apps: the focus does not apply.
	got = aggregate(t, s, query.Query{App: "*", Range: rng(time.Time{}, time.Time{}), Filters: named("GET /a"), Focus: f}).Records
	if ids := spanIDs(got); !reflect.DeepEqual(ids, []string{"11", "12", "21", "31"}) {
		t.Errorf("All apps = %v", ids)
	}
}
