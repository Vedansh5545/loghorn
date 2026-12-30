package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/duckstore/duckstoretest"
	"github.com/jimbeveridge/loghorn/internal/duckstore/plantest"
	"github.com/jimbeveridge/loghorn/internal/query"
	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/trace"
)

// recordingBackend notes every statement and its arguments before running it.
type recordingBackend struct {
	query.Backend
	mu    *sync.Mutex
	stmts *[]recorded
}

type recorded struct {
	q    string
	args []any
}

func (r recordingBackend) QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	r.mu.Lock()
	*r.stmts = append(*r.stmts, recorded{q, args})
	r.mu.Unlock()
	return r.Backend.QueryContext(ctx, q, args...)
}

// TestPageQueriesPushTimeDown: every statement a page query sends over the
// records reads each records scan with a filter on _time, so a time range
// skips archives outside it. A new page query that selects records by time
// adds a case here.
func TestPageQueriesPushTimeDown(t *testing.T) {
	e := duckstoretest.OpenPushdown(t, t.TempDir())
	defer e.Close()
	s := wrap(e, ModeHistorical)
	var mu sync.Mutex
	var stmts []recorded
	queryBackend = func(b query.Backend) query.Backend { return recordingBackend{b, &mu, &stmts} }
	t.Cleanup(func() { queryBackend = func(b query.Backend) query.Backend { return b } })

	from, to := duckstoretest.PushdownFrom, duckstoretest.PushdownTo
	rng := query.Range{From: from.Format(time.RFC3339), To: to.Format(time.RFC3339)}
	devApp := record.EnvDefault
	focus := &query.Focus{App: "shop", Constraints: map[query.Facet]*string{query.FacetEnv: &devApp, query.FacetBranch: sp("main")}}
	lo := 0.0
	type pushCase struct {
		name   string
		source string
		q      query.Query
		edges  bool         // the SQL export's Edges, not Query
		counts *query.Focus // non-nil: the favorites list's Counts, with this focus
		agg    bool         // the Aggregate view's trace set (AggregateRecords)
	}
	cases := []struct {
		name   string
		source string
		q      query.Query
	}{
		{"samples", record.SourceLog, query.Query{Range: rng, Limit: 20}},
		// The cursor is the hot day's log at its mid time.
		{"samples cursor", record.SourceLog, query.Query{Range: rng, Limit: 20,
			Cursor: &query.Cursor{Seq: duckstoretest.PushdownToday<<32 + 3}}},
		{"samples to only", record.SourceLog, query.Query{Range: query.Range{From: "all", To: to.Format(time.RFC3339)}, Limit: 20}},
		// A focus is column conditions with no time window of its own: over
		// all time it has no bound to push, as samples over all time has none.
		{"focus", record.SourceLog, query.Query{Range: query.Range{From: "all", To: to.Format(time.RFC3339)}, Focus: focus, Limit: 20}},
		{"focus and range", record.SourceLog, query.Query{Range: rng, Focus: focus, Limit: 20}},
		{"focus env", record.SourceLog, query.Query{Range: rng, Focus: &query.Focus{App: "shop",
			Constraints: map[query.Facet]*string{query.FacetEnv: &devApp}}, Limit: 20}},
		{"focus tests", record.SourceOtel, query.Query{Range: rng, Focus: &query.Focus{App: "shop", Tests: true}, Limit: 20}},
		{"search", record.SourceLog, query.Query{Range: rng, Search: "m", Limit: 20}},
		{"table", record.SourceLog, query.Query{Range: rng, View: "table", GroupBy: []string{"message"}}},
		{"graph", record.SourceLog, query.Query{Range: rng, View: "graph", Bucket: "1h"}},
		{"heatmap", record.SourceOtel, query.Query{Range: rng, View: "heatmap"}},
		{"heatmap cell", record.SourceOtel, query.Query{Range: rng, View: "heatmap", Cell: &query.HeatCell{
			From: from.Add(24 * time.Hour), To: to.Add(-24 * time.Hour), Lo: &lo, Hi: 100}}},
	}
	var all []pushCase
	for _, c := range cases {
		all = append(all, pushCase{c.name, c.source, c.q, false, nil, false})
	}
	all = append(all,
		pushCase{"edges graph", record.SourceLog, query.Query{Range: rng, View: "graph", Bucket: "1h", Focus: focus}, true, nil, false},
		pushCase{"edges heatmap", record.SourceOtel, query.Query{Range: rng, View: "heatmap", Focus: focus}, true, nil, false},
		// The favorites list counts every favorite in one statement over
		// the page's range, with or without the page's focus.
		pushCase{"counts", record.SourceLog, query.Query{}, false, &query.Focus{}, false},
		pushCase{"counts focus", record.SourceLog, query.Query{}, false, focus, false},
		// The Aggregate view's trace set: the traces of the matching spans,
		// with and without a focus (the whole-trace read is
		// TestAggregateRecordsPushTimeDown). Never filter on a made-up trace_id:
		// the fixture IDs are %032x of large seqs, and an ID outside a file's
		// statistics drops its scan; use trace_id IS NOT NULL.
		pushCase{"aggregate trace set", record.SourceOtel, query.Query{Range: rng, Filters: []query.Filter{{Field: "name", Op: "=", Values: []string{"GET /x"}}}}, false, nil, true},
		pushCase{"aggregate trace set focus", record.SourceOtel, query.Query{Range: rng, Focus: focus}, false, nil, true})
	now := to.Add(time.Hour)
	for _, c := range all {
		t.Run(c.name, func(t *testing.T) {
			sch, err := s.Schema("shop", c.source)
			if err != nil {
				t.Fatal(err)
			}
			c.q.App, c.q.Source = "shop", c.source
			mu.Lock()
			stmts = nil
			mu.Unlock()
			if c.counts != nil {
				var f *query.Focus
				if c.counts.App != "" {
					f = c.counts
				}
				specs := []query.CountSpec{{App: "shop"}, {App: "shop", Search: "m"}}
				if _, err := s.Counts(context.Background(), sch, c.source, specs, from, to, f); err != nil {
					t.Fatal(err)
				}
			} else if c.agg {
				if _, err := s.AggregateRecords(context.Background(), sch, c.q, now, trace.AggCap); err != nil {
					t.Fatal(err)
				}
			} else {
				run := s.Query
				if c.edges {
					run = s.Edges
				}
				if _, err := run(context.Background(), sch, c.q, now); err != nil {
					t.Fatal(err)
				}
			}
			mu.Lock()
			got := append([]recorded(nil), stmts...)
			mu.Unlock()
			checked := 0
			for _, r := range got {
				if c.edges && strings.Contains(r.q, "count(*) FROM r") {
					t.Errorf("Edges sent a count statement: %s", r.q)
				}
				if strings.HasSuffix(strings.TrimSpace(r.q), "SELECT (SELECT count(*) FROM r), (SELECT count(*) FROM m)") {
					continue
				}
				want := duckstoretest.PushdownScans
				// The cursor's record is looked up by _id, so statistics drop
				// the archives that can't hold it; a scan left still filters.
				if strings.Contains(r.q, "SELECT _time FROM m WHERE _id = ?") {
					want = plantest.Scans{}
				}
				plantest.TimeFilters(t, e.DB(), r.q, r.args, "_time", want)
				checked++
			}
			if checked == 0 {
				t.Fatalf("no statement checked of %d recorded", len(got))
			}
		})
	}
}

// TestSpanErrorsReadNoAttributes: what counts the failed spans, on the page
// and in SQL, reads their status from its column: no records scan reads
// attributes (over ten million spans that took 12 s, past the 10 s limit).
func TestSpanErrorsReadNoAttributes(t *testing.T) {
	e := duckstoretest.OpenPushdown(t, t.TempDir())
	defer e.Close()
	s := wrap(e, ModeHistorical)
	var mu sync.Mutex
	var stmts []recorded
	queryBackend = func(b query.Backend) query.Backend { return recordingBackend{b, &mu, &stmts} }
	t.Cleanup(func() { queryBackend = func(b query.Backend) query.Backend { return b } })
	sch, err := s.Schema("shop", record.SourceOtel)
	if err != nil {
		t.Fatal(err)
	}
	now := duckstoretest.PushdownTo.Add(time.Hour)
	noAttributes := func(name, q string, args []any) {
		t.Helper()
		reading, all, err := plantest.Reading(e.DB(), q, args, "attributes")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if min := duckstoretest.PushdownScans; all.Tables < min.Tables || all.Parquet < min.Parquet {
			t.Errorf("%s: %+v records scans, want at least %+v:\n%s", name, all, min, q)
		}
		if reading != (plantest.Scans{}) {
			t.Errorf("%s: %+v of %+v scans read attributes:\n%s", name, reading, all, q)
		}
	}

	failed := []query.Filter{{Field: "status", Op: "=", Values: []string{"error"}}}
	rate := []query.Aggregate{{Op: "error_rate"}}
	page := func(name string, run func() error) {
		t.Helper()
		mu.Lock()
		stmts = nil
		mu.Unlock()
		if err := run(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		mu.Lock()
		got := append([]recorded(nil), stmts...)
		mu.Unlock()
		if len(got) == 0 {
			t.Errorf("%s: no statement recorded", name)
		}
		for _, r := range got {
			noAttributes(name, r.q, r.args)
		}
	}
	for name, q := range map[string]query.Query{
		"table of errors":  {View: "table", Filters: failed},
		"error_rate table": {View: "table", GroupBy: []string{"service.name"}, Aggregates: rate},
		"error_rate graph": {View: "graph", Bucket: "1h", Aggregates: rate, Plot: &rate[0]},
	} {
		q.App, q.Source, q.Range = "shop", record.SourceOtel, query.Range{From: "all"}
		page(name, func() error {
			_, err := s.Query(context.Background(), sch, q, now)
			return err
		})
	}
	page("favorite count", func() error {
		specs := []query.CountSpec{{App: "shop", Filters: failed}}
		_, err := s.Counts(context.Background(), sch, record.SourceOtel, specs, duckstoretest.PushdownFrom, duckstoretest.PushdownTo, nil)
		return err
	})

	const errors = "SELECT count(*) FROM spans WHERE status = 'error'"
	res, err := s.SQL(context.Background(), errors, 10, nil, SQLOptions{})
	if err != nil {
		t.Fatal(err)
	}
	// One failed app span on each of the fixture's four days.
	if got := fmt.Sprint(res.Rows); got != "[[4]]" {
		t.Errorf("failed spans = %s, want [[4]]", got)
	}
	// s.SQL left the model's views in place.
	noAttributes("sql count", errors, nil)
	noAttributes("sql error rate", "SELECT \"service.name\", count(*) FILTER (WHERE status = 'error') / count(*) FROM spans GROUP BY ALL", nil)
	if _, err := plantest.Check(e.DB(), errors, nil, "status", duckstoretest.PushdownScans); err != nil {
		t.Error(err)
	}
	// The check sees a read of attributes: status_message has no column.
	reading, _, err := plantest.Reading(e.DB(), "SELECT count(*) FROM spans WHERE status_message = 'x'", nil, "attributes")
	if err != nil {
		t.Fatal(err)
	}
	if reading != duckstoretest.PushdownScans {
		t.Errorf("a filter on a JSON field reads attributes in %+v scans, want %+v", reading, duckstoretest.PushdownScans)
	}
}

// TestDedupQueryPrunesArchives: the SQL a stored GitHub import checks which
// jobs are stored with (StoredSpansSQL, test mode) reads every records scan
// with a filter on _ts, so its time bound skips archives outside the run's
// window, and it finds the test spans whose IDs it names.
func TestDedupQueryPrunesArchives(t *testing.T) {
	e := duckstoretest.OpenPushdown(t, t.TempDir())
	defer e.Close()
	s := wrap(e, ModeHistorical)
	// Strictly inside every part's times (the plantest statistics trap).
	q := StoredSpansSQL([]string{"0000000000000007", "00000000000000ff"}, duckstoretest.PushdownFrom, duckstoretest.PushdownTo)
	res, err := s.SQL(context.Background(), q, 100000, nil, SQLOptions{Tests: true})
	if err != nil {
		t.Fatal(err)
	}
	// The fixture's test span (span_id 7) at each of its four days' middles.
	if len(res.Rows) != 4 {
		t.Errorf("got %d rows %v, want the 4 test spans in the window", len(res.Rows), res.Rows)
	}
	// s.SQL left the test-mode model's views in place.
	plantest.TimeFilters(t, e.DB(), q, nil, "_ts", duckstoretest.PushdownScans)
}

// TestStoredSpansIgnoreArtifacts: a span that holds an artifact's ID on its
// resource never counts as a job's, whatever span ID it claims, nor does one
// from a job's log (it holds a loghorn.run.id), and those keys
// are read only from the rows whose span ID matched.
func TestStoredSpansIgnoreArtifacts(t *testing.T) {
	s := New(ModeHistorical)
	defer s.Close()
	base := focusBase()
	var recs []record.Record
	for i, artifact := range []any{nil, "21", "absent"} {
		r := modeSpan(t, "shop", fmt.Sprintf("a%d", i), fmt.Sprint(i+1), "", base, true)
		r.Fields["span_id"] = fmt.Sprintf("a00000000000000%d", i+1)
		if artifact != "absent" {
			r.Fields["otel.resource.gh.artifact_id"] = artifact
		}
		recs = append(recs, r)
	}
	// A job's log line in a span's shape can claim any span ID. serve gives
	// each line its run's ID, unless it has one: of any type, an object's
	// members being fields of their own.
	for i, run := range []struct {
		key string
		v   any
	}{{"loghorn.run.id", "r"}, {"loghorn.run.id", nil}, {"loghorn.run.id.x", "r"}} {
		r := modeSpan(t, "shop", fmt.Sprintf("b%d", i), fmt.Sprint(i+4), "", base, true)
		r.Fields["span_id"], r.Fields[run.key] = fmt.Sprintf("a00000000000000%d", i+4), run.v
		recs = append(recs, r)
	}
	addAll(s, recs)
	q := StoredSpansSQL([]string{"a000000000000001", "a000000000000002", "a000000000000003", "a000000000000004", "a000000000000005", "a000000000000006"}, base.Add(-time.Hour), base.Add(time.Hour))
	res, err := s.SQL(context.Background(), q, 100000, nil, SQLOptions{Tests: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(res.Columns, res.Rows); got != "[span_id] [[a000000000000003]]" {
		t.Errorf("got %s, want the job's span alone", got)
	}
	rows, err := s.e.DB().Query("EXPLAIN " + q)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	plan := ""
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			t.Fatal(err)
		}
		plan += v
	}
	json, id := strings.LastIndex(plan, "json_exists"), strings.Index(plan, "a000000000000001")
	if json < 0 || id < 0 || json > id {
		t.Errorf("the key is not read above the span_id filter:\n%s", plan)
	}
}
