package store

import (
	"context"
	"fmt"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/query"
	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/schema"
)

// envStaging is the _env of a record whose deployment.environment.name is
// staging.
const envStaging = "local/staging"

// envFocus is f with env constrained to env.
func envFocus(f query.Focus, env string) query.Focus {
	if f.Constraints == nil {
		f.Constraints = map[query.Facet]*string{}
	}
	f.Constraints[query.FacetEnv] = &env
	return f
}

// envRecs is shop's instance I1 on fix-bids writing B (no environment,
// local/dev) then A (staging, local/staging): one process split between two
// environments; then two test processes (T-a, T-b) of test run T1 by
// test.run.id, in staging: ids 1-4.
func envRecs(base time.Time) []record.Record {
	test := func(r record.Record) record.Record {
		r.Fields["deployment.environment.name"] = "staging"
		return r
	}
	inst := func(id string, at time.Duration, kv ...string) record.Record {
		return identRec(base.Add(at), id, ws("fix-bids", append([]string{"service.name", "shop-api", "service.instance.id", id}, kv...)...)...)
	}
	return []record.Record{
		identRec(base, "B", ws("fix-bids", "service.name", "shop-api", "service.instance.id", "I1")...),
		test(identRec(base.Add(time.Minute), "A", ws("fix-bids", "service.name", "shop-api", "service.instance.id", "I1")...)),
		test(inst("T-a", 2*time.Minute, "test.run.id", "T1")),
		test(inst("T-b", 3*time.Minute, "test.run.id", "T1")),
	}
}

// TestQueryFocusEnvSplitProcess: a process whose records split shows only
// its staging records under local/staging, only the others under local/dev, and both
// with no env; facet values follow the env. The test processes show only in
// test mode.
func TestQueryFocusEnvSplitProcess(t *testing.T) {
	s := New(ModeHistorical)
	defer s.Close()
	ids := addAll(s, envRecs(focusBase()))
	ctx := context.Background()
	f := query.WorktreeFocus("", nil, sp("git@github.com:me/shop.git"), sp("fix-bids"))
	if got := rowSeqs(focusQuery(t, s, "shop", &f)); !reflect.DeepEqual(got, ids[:2]) {
		t.Errorf("no env = %v; want %v", got, ids[:2])
	}
	tf := f
	tf.Tests = true
	if got := rowSeqs(focusQuery(t, s, "shop", &tf)); !reflect.DeepEqual(got, ids[2:]) {
		t.Errorf("tests, no env = %v; want %v", got, ids[2:])
	}
	for _, c := range []struct {
		env  string
		want []int
	}{
		{record.EnvDefault, ids[:1]},
		{envStaging, ids[1:2]},
	} {
		ef := envFocus(f, c.env)
		if got := rowSeqs(focusQuery(t, s, "shop", &ef)); !reflect.DeepEqual(got, c.want) {
			t.Errorf("env %s = %v; want %v", c.env, got, c.want)
		}
	}
	vals, err := s.FacetValues(ctx, envFocus(query.Focus{App: "shop"}, record.EnvDefault), []query.Facet{query.FacetBranch})
	if err != nil || len(vals[query.FacetBranch]) != 1 || vals[query.FacetBranch][0].N != 1 {
		t.Errorf("local/dev branch values %+v, %v", vals, err)
	}
}

// modeSpan is a span (no process: it marks only itself) of app in trace
// tid; test gives it a test.* key, so it is a test record.
func modeSpan(t *testing.T, app, tid, sid, parent string, at time.Time, test bool) record.Record {
	t.Helper()
	r := span(t, tid, sid, parent, "op", app, at)
	r.AppKey = app
	if test {
		r.Fields["test.case.name"] = "case"
	}
	return r
}

// TestAllAppsKeepsMode: under All apps a test-mode focus keeps only the test
// spans of every app and app mode (no focus) only the app spans, in the page
// query, the favorites' counts and the aggregate's roots.
func TestAllAppsKeepsMode(t *testing.T) {
	s := New(ModeHistorical)
	defer s.Close()
	base := focusBase()
	ids := addAll(s, []record.Record{
		modeSpan(t, "shop", "a1", "1", "", base, false),
		modeSpan(t, "shop", "a2", "2", "", base.Add(time.Minute), true),
		modeSpan(t, "cart", "a3", "3", "", base.Add(2*time.Minute), false),
		modeSpan(t, "cart", "a4", "4", "", base.Add(3*time.Minute), true),
	})
	ctx := context.Background()
	sch, err := s.Schema("*", record.SourceOtel)
	if err != nil {
		t.Fatal(err)
	}
	sch = schema.Effective(sch, nil)
	run := func(f *query.Focus) []int {
		t.Helper()
		q := query.Query{Source: record.SourceOtel, App: "*", Range: query.Range{From: "all"}, Limit: query.MaxLimit, Focus: f}
		r, err := s.Query(ctx, sch, q, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return rowSeqs(r)
	}
	tests, apps := []int{ids[1], ids[3]}, []int{ids[0], ids[2]}
	if got := run(&query.Focus{Tests: true}); !reflect.DeepEqual(got, tests) {
		t.Errorf("tests = %v; want %v", got, tests)
	}
	// A single app's facets don't apply under All apps; its mode does.
	env := envFocus(query.Focus{App: "shop", Tests: true}, record.EnvDefault)
	if got := run(&env); !reflect.DeepEqual(got, tests) {
		t.Errorf("tests with an env = %v; want %v", got, tests)
	}
	if got := run(nil); !reflect.DeepEqual(got, apps) {
		t.Errorf("no focus = %v; want %v", got, apps)
	}
	if got := run(&query.Focus{}); !reflect.DeepEqual(got, apps) {
		t.Errorf("app mode = %v; want %v", got, apps)
	}
	for _, c := range []struct {
		f    *query.Focus
		want int
	}{{nil, 2}, {&query.Focus{App: "*", Tests: true}, 2}, {&query.Focus{App: "shop", Tests: true}, 1}} {
		res, err := s.Counts(ctx, sch, record.SourceOtel, []query.CountSpec{{App: "*"}}, time.Time{}, time.Time{}, c.f)
		if err != nil || len(res) != 1 || res[0].N != c.want {
			t.Errorf("counts %+v = %+v, %v; want %d", c.f, res, err, c.want)
		}
	}
	for _, c := range []struct {
		f    *query.Focus
		want []int
	}{{nil, apps}, {&query.Focus{Tests: true}, tests}} {
		var got []int
		for _, r := range aggregate(t, s, query.Query{Range: rng(time.Time{}, time.Time{}), Filters: named("op"), Focus: c.f}).Records {
			got = append(got, r.Seq)
		}
		sort.Ints(got)
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("aggregate %+v = %v; want %v", c.f, got, c.want)
		}
	}
}

// TestTraceShowsBothModes: a trace is shown whole, its app and test spans
// alike.
func TestTraceShowsBothModes(t *testing.T) {
	s := New(ModeHistorical)
	defer s.Close()
	base := focusBase()
	root := modeSpan(t, "shop", "b1", "1", "", base, false)
	ids := addAll(s, []record.Record{root, modeSpan(t, "shop", "b1", "2", "1", base.Add(time.Millisecond), true)})
	recs, err := s.TraceRecords(root.Fields["trace_id"].(string))
	var got []int
	for _, r := range recs {
		got = append(got, r.Seq)
	}
	sort.Ints(got)
	if err != nil || !reflect.DeepEqual(got, ids) {
		t.Errorf("trace = %v, %v; want %v", got, err, ids)
	}
}

// TestAppsByMode: Apps counts one mode's records: an app with only test
// records is absent in app mode, and test mode counts only test records.
func TestAppsByMode(t *testing.T) {
	s := New(ModeHistorical)
	defer s.Close()
	base := focusBase()
	addAll(s, []record.Record{
		modeSpan(t, "shop", "b1", "1", "", base, false),
		modeSpan(t, "shop", "b2", "2", "", base.Add(time.Minute), false),
		modeSpan(t, "shop", "b3", "3", "", base.Add(2*time.Minute), true),
		modeSpan(t, "runner", "b4", "4", "", base.Add(3*time.Minute), true),
		modeSpan(t, "runner", "b5", "5", "", base.Add(4*time.Minute), true),
	})
	if a, err := s.Apps("otel", false, time.Time{}, time.Time{}); err != nil || !reflect.DeepEqual(a, []Count{{"shop", 2}}) {
		t.Errorf("app mode = %v, %v; want shop's 2 app spans alone", a, err)
	}
	if a, err := s.Apps("otel", true, time.Time{}, time.Time{}); err != nil || !reflect.DeepEqual(a, []Count{{"runner", 2}, {"shop", 1}}) {
		t.Errorf("test mode = %v, %v; want runner 2, shop 1", a, err)
	}
}

// TestTracesRecords: the named traces come whole, app and test mode alike,
// whatever the case of the IDs; another trace does not.
func TestTracesRecords(t *testing.T) {
	s := New(ModeHistorical)
	defer s.Close()
	base := focusBase()
	ids := addAll(s, []record.Record{
		modeSpan(t, "shop", "b1", "1", "", base, false),
		modeSpan(t, "runner", "b2", "2", "", base.Add(time.Millisecond), true),
		modeSpan(t, "shop", "b3", "3", "", base.Add(2*time.Millisecond), false),
	})
	recs, err := s.TracesRecords(context.Background(), []string{fmt.Sprintf("%032s", "B1"), " ", fmt.Sprintf("%032s", "b2"), fmt.Sprintf("%032s", "b1")})
	var got []int
	for _, r := range recs {
		got = append(got, r.Seq)
	}
	sort.Ints(got)
	if err != nil || !reflect.DeepEqual(got, ids[:2]) {
		t.Errorf("traces = %v, %v; want %v", got, err, ids[:2])
	}
	if recs, err := s.TracesRecords(context.Background(), []string{"", "0000"}); recs != nil || err != nil {
		t.Errorf("no ids = %v, %v; want nil, nil", recs, err)
	}
}
