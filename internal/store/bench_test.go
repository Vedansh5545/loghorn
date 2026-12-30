package store

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/adapter"
	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/duckstore"
	"github.com/jimbeveridge/loghorn/internal/query"
	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/schema"
	"github.com/jimbeveridge/loghorn/internal/trace"
)

// TestSpeedAtScale times the web view's requests over a spike-2 sized day
// (about 770k records: 8 log streams in 3 services, and spans of 3 types)
// against the ~500 ms target (v2 spec): first in loghorn.duckdb,
// then after the next day's open has archived the day to
// Parquet. It also reports restart and archive times, disk sizes and peak
// memory. It is slow, so it runs only with LOGHORN_SPEED=1, and reports
// rather than fails.
func TestSpeedAtScale(t *testing.T) {
	if os.Getenv("LOGHORN_SPEED") == "" {
		t.Skip("set LOGHORN_SPEED=1 to time requests at scale")
	}
	n := 770_000
	if v, err := strconv.Atoi(os.Getenv("LOGHORN_SPEED_N")); err == nil {
		n = v
	}
	dir := t.TempDir()
	start := time.Date(2026, 11, 23, 0, 0, 0, 0, time.Local)
	s, err := Open(Options{Mode: ModeLive, Dir: dir, Input: config.Input{}, Now: func() time.Time { return start.Add(20 * time.Hour) }, Warn: func(m string) { t.Log(m) }})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	sevs := []string{"INFO", "INFO", "INFO", "WARNING", "ERROR", "DEBUG"}
	routes := []string{"/api/users", "/api/orders", "/api/cart", "/health", "/api/search"}
	t0 := time.Now()
	for i := 0; i < n; i++ {
		ts := start.Add(time.Duration(i) * 90 * time.Millisecond)
		var line string
		if i%5 == 4 { // spans: 20%
			typ := []string{`"kind":"client","attributes":{"db.system":"postgresql","db.statement":"select 1"}`, `"kind":"server","attributes":{"http.request.method":"GET","http.route":"/x"}`, `"kind":"internal","attributes":{"job":"j"}`}[i%3]
			line = fmt.Sprintf(`{"trace_id":"%032x","span_id":"%016x","parent_span_id":"%016x","name":"op%d","start":%q,"end":%q,"duration_ms":%v,"status":"ok",%s,"service.name":"svc%d"}`,
				i/20+1, i+1, (i/20)*20+1, i%7, ts.UTC().Format(time.RFC3339Nano), ts.Add(time.Millisecond).UTC().Format(time.RFC3339Nano), float64(i%997)*0.37+0.1, typ, i%3)
		} else {
			line = fmt.Sprintf(`{"timestamp":%q,"severity":%q,"message":"request %d handled for user %d","labels":{"schema":"stream%d"},"service":{"name":"svc%d"},"httpRequest":{"requestMethod":"GET","requestUrl":%q,"status":%d,"latency":"%0.3fs"},"userId":%d,"bytes":%d,"region":"r%d","cache":%v,"retries":%d,"tags":["a","b"]}`,
				ts.UTC().Format(time.RFC3339Nano), sevs[i%len(sevs)], i, i%5000, i%8, i%3, routes[i%len(routes)], []int{200, 200, 201, 404, 500}[i%5], float64(i%1000)/997, i%5000, i*13%65536, i%4, i%2 == 0, i%3)
		}
		var r record.Record
		var ok bool
		if strings.HasPrefix(line, `{"trace_id"`) {
			r, ok = record.NormalizeSpan([]byte(line))
		} else {
			r, ok = logRecordOK(line)
		}
		if !ok {
			t.Fatalf("bad line %s", line)
		}
		s.Add(r, ts)
		if i%50_000 == 0 {
			s.Flush() // a burst past MaxQueue would be skipped, by design
		}
	}
	s.Flush()
	t.Logf("wrote %d records in %v", n, time.Since(t0))
	if got := mustInfo(t, s).Count; got != n {
		t.Fatalf("stored %d, want %d", got, n)
	}
	now := start.Add(24 * time.Hour)
	t.Logf("machine: %s/%s, %d CPUs", runtime.GOOS, runtime.GOARCH, runtime.NumCPU())

	measure := func(name string, f func() error) {
		var ds []time.Duration
		for i := 0; i < 5; i++ {
			st := time.Now()
			if err := f(); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			ds = append(ds, time.Since(st))
		}
		sort.Slice(ds, func(i, j int) bool { return ds[i] < ds[j] })
		t.Logf("%-40s median %v", name, ds[len(ds)/2].Round(100*time.Microsecond))
	}
	queries := func(s *Store, label string) {
		run := func(name string, q query.Query) {
			src, _ := record.ParseSource(q.Source)
			sch, err := s.Schema(q.App, src)
			if err != nil {
				t.Fatal(err)
			}
			sch = schema.Effective(sch, nil)
			measure(label+" "+name, func() error { _, err := s.Query(context.Background(), sch, q, now); return err })
		}
		run("samples", query.Query{App: "*"})
		run("samples filter+sort", query.Query{App: "*", Filters: []query.Filter{{Field: "httpRequest.status", Op: ">=", Values: []string{"400"}}}, Sort: query.Sort{Field: "bytes", Desc: true}})
		run("search", query.Query{App: "*", Search: "user 4242"})
		run("table p95 by status", query.Query{App: "*", View: "table", GroupBy: []string{"httpRequest.status"}, Aggregates: []query.Aggregate{{Op: "p95", Field: "httpRequest.latency"}, {Op: "error_rate"}}})
		run("graph auto by severity", query.Query{App: "*", View: "graph", GroupBy: []string{"severity_text"}})
		run("heatmap spans", query.Query{Source: "otel", App: "*", View: "heatmap"})
		measure(label+" apps", func() error { s.Apps("log", false, time.Time{}, time.Time{}); return nil })
		measure(label+" schema (cache cold)", func() error { s.cache = map[[2]string]cached{}; _, err := s.Schema("*", "log"); return err })
		measure(label+" trace", func() error { s.TraceRecords(fmt.Sprintf("%032x", 1000)); return nil })
		agg := func(name, service string, from, to time.Time) {
			sch, err := s.Schema(service, record.SourceOtel)
			if err != nil {
				t.Fatal(err)
			}
			sch = schema.Effective(sch, nil)
			q := query.Query{App: service, Range: rng(from, to), Filters: named("op0")}
			measure(label+" "+name, func() error {
				set, err := s.AggregateRecords(context.Background(), sch, q, now, trace.AggCap)
				if err != nil {
					return err
				}
				if _, ok := trace.Aggregate(set.Records, trace.AggOptions{TraceIDs: set.TraceIDs, Capped: set.Capped, From: from, To: to}); !ok {
					return fmt.Errorf("no op0 roots")
				}
				return nil
			})
		}
		agg("aggregate all services, all time", "*", time.Time{}, time.Time{})
		agg("aggregate svc0, last hour", "svc0", start.Add(19*time.Hour), start.Add(20*time.Hour))
	}
	queries(s, "duckdb")
	sizes := func(when string) {
		var parts []string
		for _, pat := range []string{"*.duckdb", "*.duckdb.wal", duckstore.ArchiveDir + "/*.parquet"} {
			m, _ := filepath.Glob(filepath.Join(dir, pat))
			for _, f := range m {
				if fi, err := os.Stat(f); err == nil {
					parts = append(parts, fmt.Sprintf("%s %.1f MB", filepath.Base(f), float64(fi.Size())/(1<<20)))
				}
			}
		}
		t.Logf("disk %s: %s", when, strings.Join(parts, ", "))
	}
	sizes("after writing")

	s.Close()
	reopen := func(at time.Time) (*Store, time.Duration) {
		st := time.Now()
		s, err := Open(Options{Mode: ModeLive, Dir: dir, Input: config.Input{}, Now: func() time.Time { return at }, Warn: func(m string) { t.Log(m) }})
		if err != nil {
			t.Fatal(err)
		}
		return s, time.Since(st)
	}
	s, d := reopen(start.Add(20 * time.Hour))
	t.Logf("restart with %d records stored: %v", n, d.Round(time.Millisecond))
	s.Close()
	s, d = reopen(start.Add(30 * time.Hour)) // the next day: archives this one
	defer s.Close()
	t.Logf("next day's open, archiving the day to Parquet: %v", d.Round(time.Millisecond))
	sizes("after archiving")
	if got := mustInfo(t, s).Count; got != n {
		t.Fatalf("after archiving: %d records, want %d", got, n)
	}
	queries(s, "parquet")
	logPeakRSS(t)
}

func logRecordOK(line string) (record.Record, bool) {
	return record.Normalize(parser.ParseLine([]byte(line)), config.Input{})
}

var parser = adapter.New(config.Input{})

// benchN is how many records openBench stores.
const benchN = 1_000_000

// openBench is a store of benchN log records of app shop, of 40 instances in
// 4 worktrees (10 restarts each), half of them archived to Parquet, and their
// schema.
func openBench(b *testing.B) (*Store, schema.Schema) {
	const n = benchN
	dir := b.TempDir()
	start := time.Date(2026, 11, 23, 0, 0, 0, 0, time.Local)
	open := func(now time.Time) *Store {
		s, err := Open(Options{Mode: ModeLive, Dir: dir, Input: config.Input{}, Now: func() time.Time { return now }, Warn: func(m string) { b.Log(m) }})
		if err != nil {
			b.Fatal(err)
		}
		return s
	}
	write := func(s *Store, from, to int, day0 time.Time) {
		for i := from; i < to; i++ {
			w, k := i%4, i*10/n
			at := day0.Add(time.Duration(i-from) * 100 * time.Millisecond)
			s.Add(identRec(at, "request "+strconv.Itoa(i),
				ws("b"+strconv.Itoa(w), "service.name", "shop-api", "service.instance.id", fmt.Sprintf("w%d-i%d", w, k))...), at)
			if i%50_000 == 0 {
				s.Flush()
			}
		}
		s.Flush()
	}
	s := open(start.Add(20 * time.Hour))
	write(s, 0, n/2, start)
	s.Close()
	s = open(start.Add(30 * time.Hour)) // the next day: archives the first half
	b.Cleanup(func() { s.Close() })
	write(s, n/2, n, start.Add(24*time.Hour))
	if m, _ := filepath.Glob(filepath.Join(dir, duckstore.ArchiveDir, "*.parquet")); len(m) == 0 {
		b.Fatal("the first day was not archived")
	}
	if got := mustInfo(b, s).Count; got != n {
		b.Fatalf("stored %d, want %d", got, n)
	}
	sch, err := s.Schema("shop", record.SourceLog)
	if err != nil {
		b.Fatal(err)
	}
	return s, schema.Effective(sch, nil)
}

// BenchmarkQueryFocus times a samples query with a worktree focus (env,
// repo and branch as column conditions) over 1,000,000 log records of 40
// instances in 4 worktrees (10 restarts each), half of them archived to
// Parquet. The target is under 500 ms per query.
func BenchmarkQueryFocus(b *testing.B) {
	const n = benchN
	s, sch := openBench(b)
	start := time.Date(2026, 11, 23, 0, 0, 0, 0, time.Local)
	f := query.WorktreeFocus("shop", sp(record.EnvDefault), sp("git@github.com:me/shop.git"), sp("b2"))
	q := query.Query{Source: record.SourceLog, App: "shop", Range: query.Range{From: "all"}, Focus: &f}
	now := start.Add(47 * time.Hour)
	for b.Loop() {
		r, err := s.Query(context.Background(), sch, q, now)
		if err != nil {
			b.Fatal(err)
		}
		if r.Matched != n/4 {
			b.Fatalf("matched %d; want %d", r.Matched, n/4)
		}
	}
}

// BenchmarkLive times Live's requests over openBench's records: opening,
// following, older lines from the archives, and a filter that matches one
// record in a million. The target is under 500 ms each.
func BenchmarkLive(b *testing.B) {
	s, sch := openBench(b)
	q := query.Query{Source: record.SourceLog, App: "shop", Columns: []string{"message", "severity_text", "service.instance.id", "otel.resource.vcs.ref.head.name"}}
	rare := q
	rare.Filters = []query.Filter{{Field: "message", Op: "=", Values: []string{"request 7"}}}
	written := s.LiveState().Written
	old := int64(DayNumber(time.Date(2026, 11, 23, 0, 0, 0, 0, time.Local)))<<32 + benchN/4
	for _, c := range []struct {
		name string
		q    query.Query
		r    query.LiveRequest
		rows int
	}{
		{"open", q, query.LiveRequest{}, 1000},
		{"follow", q, query.LiveRequest{After: written - 100}, 100},
		{"behind", q, query.LiveRequest{After: old, Limit: 10000}, 10000},
		{"older", q, query.LiveRequest{Before: old, Limit: 10000}, 10000},
		{"count", q, query.LiveRequest{After: old, Count: true}, 0},
		{"rare", rare, query.LiveRequest{}, 1},
	} {
		b.Run(c.name, func(b *testing.B) {
			for b.Loop() {
				r, err := s.Live(context.Background(), sch, c.q, c.r)
				if err != nil {
					b.Fatal(err)
				}
				if len(r.Rows) != c.rows {
					b.Fatalf("%d rows; want %d", len(r.Rows), c.rows)
				}
			}
		})
	}
}
