package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/query"
	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/schema"
)

var t0 = time.Date(2026, 11, 17, 17, 0, 0, 0, time.UTC)

// rec is a log record at t.
func rec(t time.Time) record.Record {
	return record.Record{Time: t, Fields: map[string]any{}}
}

func TestAddAssignsSeq(t *testing.T) {
	s := New(ModeHistorical)
	for i := 0; i < 3; i++ {
		s.Add(rec(t0), time.Time{})
	}
	recs := s.Records()
	if len(recs) != 3 {
		t.Fatalf("len=%d", len(recs))
	}
	for i, r := range recs {
		if r.Seq != i+1 {
			t.Errorf("recs[%d].Seq=%d", i, r.Seq)
		}
	}
}

func TestInheritFromPrevious(t *testing.T) {
	s := New(ModeHistorical)
	s.Add(rec(t0), time.Time{})
	s.Add(rec(time.Time{}), time.Time{})
	recs := s.Records()
	if !recs[1].Time.Equal(t0) || !recs[1].TimeInherited || recs[0].TimeInherited {
		t.Fatalf("got %+v", recs)
	}
}

func TestInheritFromReceived(t *testing.T) {
	s := New(ModeLive)
	rcv := t0.Add(5 * time.Second)
	s.Add(rec(time.Time{}), rcv)
	recs := s.Records()
	if !recs[0].Time.Equal(rcv) || !recs[0].TimeInherited {
		t.Fatalf("got %+v", recs[0])
	}
}

func TestBackfillLeading(t *testing.T) {
	s := New(ModeHistorical)
	s.Add(rec(time.Time{}), time.Time{})
	s.Add(rec(time.Time{}), time.Time{})
	if in := mustInfo(t, s); !in.Earliest.IsZero() || !in.Latest.IsZero() {
		t.Fatalf("bounds with no real time: %+v", in)
	}
	s.Add(rec(t0), time.Time{})
	recs := s.Records()
	for i, r := range recs {
		if !r.Time.Equal(t0) {
			t.Errorf("recs[%d].Time=%v", i, r.Time)
		}
	}
	if !recs[0].TimeInherited || !recs[1].TimeInherited || recs[2].TimeInherited {
		t.Fatalf("inherited flags wrong: %+v", recs)
	}
}

func TestInfoBounds(t *testing.T) {
	s := New(ModeLive)
	s.Add(rec(t0.Add(2*time.Second)), time.Time{})
	s.Add(rec(time.Time{}), time.Time{})
	s.Add(rec(t0.Add(time.Second)), time.Time{})
	s.Add(rec(t0.Add(9*time.Second)), time.Time{})
	in := mustInfo(t, s)
	if in.Mode != ModeLive || in.Count != 4 ||
		!in.Earliest.Equal(t0.Add(time.Second)) || !in.Latest.Equal(t0.Add(9*time.Second)) {
		t.Fatalf("%+v", in)
	}
}

func TestPreloadReadsFixtures(t *testing.T) {
	s := New(ModeHistorical)
	if err := Preload(s, []string{"../../testdata/web/pino.log"}, config.Input{}); err != nil {
		t.Fatal(err)
	}
	// pino.log: 3 db, 2 api, 2 server records (one server line untimed); the
	// npm banner line is a plain-text record.
	if n := mustInfo(t, s).Count; n != 8 {
		t.Fatalf("%d records, want 8", n)
	}
	recs := s.Records()
	last := recs[len(recs)-1]
	if !last.TimeInherited || last.Time.IsZero() {
		t.Fatalf("untimed line should inherit previous time: %+v", last)
	}
}

func TestConcurrentAddAndRead(t *testing.T) {
	s := New(ModeLive)
	done := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-done:
					return
				default:
				}
				s.Records()
				s.Apps(record.SourceLog, false, time.Time{}, time.Time{})
				s.Info()
			}
		}()
	}
	for i := 0; i < 10000; i++ {
		var tm time.Time
		if i%3 != 0 && i > 5 {
			tm = t0.Add(time.Duration(i) * time.Millisecond)
		}
		s.Add(rec(tm), time.Time{})
	}
	close(done)
	wg.Wait()
	s.Flush()
	if mustInfo(t, s).Count != 10000 {
		t.Fatal("lost records")
	}
}

// svcRec is a span record of app service at t.
func svcRec(service string, t time.Time) record.Record {
	return record.Record{Source: record.SourceOtel, AppKey: service, Time: t, Fields: map[string]any{"k": "v"}}
}

func TestAppsRangeEdges(t *testing.T) {
	s := New(ModeHistorical)
	t10 := time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)
	s.Add(svcRec("a", t10), time.Time{})
	s.Add(svcRec("a", t10.Add(5*time.Minute)), time.Time{})
	s.Add(svcRec("b", t10.Add(10*time.Minute)), time.Time{})
	a, _ := s.Apps("otel", false, t10, t10.Add(10*time.Minute))
	if !reflect.DeepEqual(a, []Count{{"a", 2}}) {
		t.Fatalf("bounded: %v", a)
	}
	a, _ = s.Apps("otel", false, time.Time{}, time.Time{})
	if !reflect.DeepEqual(a, []Count{{"a", 2}, {"b", 1}}) {
		t.Fatalf("unbounded: %v", a)
	}
}

func TestAppsZeroTime(t *testing.T) {
	s := New(ModeHistorical)
	s.Add(svcRec("a", time.Time{}), time.Time{})
	if a, _ := s.Apps("otel", false, time.Time{}, time.Time{}); len(a) != 1 {
		t.Fatalf("zero from should count: %v", a)
	}
	if a, _ := s.Apps("otel", false, t0, time.Time{}); len(a) != 0 {
		t.Fatalf("bounded from should skip: %v", a)
	}
}

// TestAppsCountEveryKind: an app's count is its records of every kind.
func TestAppsCountEveryKind(t *testing.T) {
	s := New(ModeHistorical)
	s.Add(svcRec("a", t0), time.Time{})
	s.Add(svcRec("a", t0), time.Time{})
	s.Add(svcRec("a", t0), time.Time{})
	s.Add(svcRec("b", t0), time.Time{})
	if a, _ := s.Apps("otel", false, time.Time{}, time.Time{}); !reflect.DeepEqual(a, []Count{{"a", 3}, {"b", 1}}) {
		t.Fatalf("apps: %v", a)
	}
	if a, _ := s.Apps("", false, time.Time{}, time.Time{}); a == nil || len(a) != 0 {
		t.Fatalf("log source should be empty: %#v", a)
	}
}

func TestAppsEmpty(t *testing.T) {
	s := New(ModeHistorical)
	if a, _ := s.Apps("otel", false, time.Time{}, time.Time{}); a == nil || len(a) != 0 {
		t.Fatalf("empty store: %#v", a)
	}
	s.Add(svcRec("a", t0), time.Time{})
	if a, _ := s.Apps("bogus", false, time.Time{}, time.Time{}); a == nil || len(a) != 0 {
		t.Fatalf("bogus source: %#v", a)
	}
}

func TestAppsBudget(t *testing.T) {
	if raceEnabled {
		t.Skip("wall-clock budget is not checked under the race detector")
	}
	// GitHub's Intel Macs are too slow for the time to say anything.
	if runtime.GOOS == "darwin" && runtime.GOARCH == "amd64" {
		t.Skip("speed is not checked on Intel Macs")
	}
	s := New(ModeHistorical)
	const n = 200000
	for i := 0; i < n; i++ {
		r := record.Record{
			Source: []string{record.SourceLog, record.SourceOtel}[i%2],
			AppKey: fmt.Sprintf("svc%d", i%3),
			Time:   t0.Add(time.Duration(i) * time.Millisecond),
			Fields: map[string]any{"a": "b", "c": "d"},
		}
		s.Add(r, time.Time{})
	}
	s.Flush() // the budget is for the query, not for the writer catching up
	from, to := t0.Add(n*time.Millisecond/10), t0.Add(n*time.Millisecond*9/10)
	best := time.Hour
	for i := 0; i < 5; i++ {
		start := time.Now()
		s.Apps("otel", false, from, to)
		if d := time.Since(start); d < best {
			best = d
		}
	}
	if best > 50*time.Millisecond {
		t.Fatalf("Apps over %d records took %v, budget 50ms", n, best)
	}
}

func TestAppsConcurrentAdd(t *testing.T) {
	s := New(ModeLive)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 10000; i++ {
			s.Add(svcRec("a", t0.Add(time.Duration(i)*time.Millisecond)), time.Time{})
		}
	}()
	for {
		s.Apps("otel", false, time.Time{}, time.Time{})
		select {
		case <-done:
			// A read waits only briefly for the writer (catchUp), so the
			// final count must flush first or it may see a partial table.
			s.Flush()
			if a, _ := s.Apps("otel", false, time.Time{}, time.Time{}); a[0].Count != 10000 {
				t.Fatalf("final count %v", a)
			}
			return
		default:
		}
	}
}

// TestReplayNeverSkips: replays and text loads wait for the writer instead
// of skipping records when the queue is full.
func TestReplayNeverSkips(t *testing.T) {
	s := New(ModeHistorical)
	defer s.Close()
	s.e.SetMaxQueue(10)
	for i := 0; i < 2000; i++ {
		s.Add(rec(t0.Add(time.Duration(i)*time.Millisecond)), time.Time{})
	}
	if n := mustInfo(t, s).Count; n != 2000 {
		t.Fatalf("stored %d of 2000", n)
	}
}

// A request makes two reads (schema then query, span then trace). When the
// writer is behind, only the first may wait: the second would time out too.
func TestReadsWaitOnceWhileWriterIsBehind(t *testing.T) {
	defer func(d time.Duration) { readWait = d }(readWait)
	readWait = 250 * time.Millisecond
	s := New(ModeLive)
	defer s.Close()
	waits := 0
	s.waitFor = func(d time.Duration) bool { waits++; time.Sleep(d); return false }
	start := time.Now()
	s.Apps(record.SourceLog, false, time.Time{}, time.Time{})
	s.Info()
	if waits != 1 {
		t.Errorf("waited %d times for a writer that is behind, want 1", waits)
	}
	if el := time.Since(start); el > readWait+readWait/2 {
		t.Errorf("two reads took %v", el)
	}
}

// A test that adds records and reads them back must not lose the race with
// the writer: a busy CI Mac took longer than readWait, and the read was empty.
func init() { readWait = 30 * time.Second }

func mustInfo(t testing.TB, s *Store) Info {
	t.Helper()
	in, err := s.Info()
	if err != nil {
		t.Fatal(err)
	}
	return in
}

// afterFirst runs fn once, after the first statement a query sends.
type afterFirst struct {
	query.Backend
	fn   func()
	done bool
}

func (a *afterFirst) QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	rows, err := a.Backend.QueryContext(ctx, q, args...)
	if !a.done {
		a.done = true
		a.fn() // DuckDB has built this answer already
	}
	return rows, err
}

// TestQueryIsOneSnapshot: a query's statements (counts, then the page) see
// the same records, even when records are written between them: the count
// and the rows shown agree (review §4).
func TestQueryIsOneSnapshot(t *testing.T) {
	s := New(ModeLive)
	defer s.Close()
	for i := 0; i < 3; i++ {
		s.Add(logRecord(t, logLine(i, dayNow)), dayNow)
	}
	s.e.Sync(5 * time.Second)
	queryBackend = func(b query.Backend) query.Backend {
		return &afterFirst{Backend: b, fn: func() {
			for i := 3; i < 8; i++ {
				s.e.Add(withDay(logRecord(t, logLine(i, dayNow)), i))
			}
			s.e.Sync(5 * time.Second)
		}}
	}
	defer func() { queryBackend = func(b query.Backend) query.Backend { return b } }()
	tl, _ := s.e.Tallies("log", "*")
	res, err := s.Query(context.Background(), schema.FromTallies("log", tl), query.Query{Source: "log", Limit: 100}, dayNow)
	if err != nil {
		t.Fatal(err)
	}
	if res.Matched != len(res.Rows) {
		t.Errorf("matched %d, but %d rows shown", res.Matched, len(res.Rows))
	}
}

func withDay(r record.Record, n int) record.Record {
	r.Seq = DayNumber(dayNow)<<32 + 100 + n
	return r
}

// TestSeqSurvivesMaxSeqError: while the stored ids of a day can't be read,
// a record takes the next id after the highest one given out this session,
// and the day asks again; once the read works, ids continue after both.
func TestSeqSurvivesMaxSeqError(t *testing.T) {
	s := New(ModeHistorical)
	defer s.Close()
	var warns []string
	s.warn = func(m string) { warns = append(warns, m) }
	fail, asked := true, 0
	s.maxSeq = func(day int) (int, error) {
		asked++
		if fail {
			return 0, fmt.Errorf("read failed (test)")
		}
		return 0, nil // the records added so far aren't written yet
	}
	s.Add(rec(t0), time.Time{})
	s.Add(rec(t0), time.Time{})
	fail = false
	s.Add(rec(t0), time.Time{})
	s.Add(rec(t0), time.Time{})
	if asked != 3 {
		t.Errorf("MaxSeq asked %d times, want 3 (again after each failure, then not)", asked)
	}
	if len(warns) != 1 {
		t.Errorf("warnings %q, want one", warns)
	}
	seen := map[int]bool{}
	for _, r := range s.Records() {
		if seen[r.Seq] {
			t.Errorf("id %d given twice", r.Seq)
		}
		seen[r.Seq] = true
	}
	if len(seen) != 4 {
		t.Errorf("%d distinct ids, want 4", len(seen))
	}
	// The day's ids couldn't be read and none were given out yet, so they
	// start above any an earlier run numbering from 1 reached.
	for id := range seen {
		if id&(1<<32-1) <= seqUnread {
			t.Errorf("id %d: day part %d, want above %d", id, id&(1<<32-1), seqUnread)
		}
	}
}

// TestInfoAnswersWhileReadsWait: while the read lock can't be had (a -sql
// query holds it and an archive waits for it), Info still answers in time
// for sock.Probe's 2 s, with the mode and an error.
func TestInfoAnswersWhileReadsWait(t *testing.T) {
	s := New(ModeLive)
	defer s.Close()
	s.tryRead = func() (func(), bool) { return nil, false }
	began := time.Now()
	in, err := s.Info()
	if took := time.Since(began); took > 1500*time.Millisecond {
		t.Errorf("Info took %v while the lock was taken", took)
	}
	if !errors.Is(err, errBusy) || in.Mode != ModeLive {
		t.Errorf("Info = %+v, %v; want the mode and errBusy", in, err)
	}
}

// TestUntimedAfterOutOfRangeKeepsValidTime: a time _time can't hold is
// stored as NULL, so it isn't passed on: the untimed record after it takes
// the last valid time.
func TestUntimedAfterOutOfRangeKeepsValidTime(t *testing.T) {
	s := New(ModeHistorical)
	defer s.Close()
	s.Add(rec(t0), time.Time{})
	s.Add(rec(time.Date(3000, 1, 1, 0, 0, 0, 0, time.UTC)), time.Time{})
	s.Add(rec(time.Time{}), time.Time{})
	s.Flush()
	var got *time.Time
	if err := s.e.DB().QueryRow("SELECT _time FROM all_records WHERE _id = 3").Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got == nil || !got.Equal(t0) {
		t.Errorf("untimed record's _time = %v, want %v", got, t0)
	}
}

// TestCountsFavoriteSpecs: Store.Counts answers each spec over the stored
// records, a spec that does not fit the schema with its reason.
func TestCountsFavoriteSpecs(t *testing.T) {
	s := New(ModeHistorical)
	defer s.Close()
	s.Add(svcRec("a", t0), time.Time{})
	s.Add(svcRec("a", t0), time.Time{})
	s.Add(svcRec("b", t0), time.Time{})
	sch, err := s.Schema("*", "otel")
	if err != nil {
		t.Fatal(err)
	}
	specs := []query.CountSpec{
		{},
		{App: "a"},
		{App: "b", Filters: []query.Filter{{Field: "k", Op: "=", Values: []string{"v"}}}},
		{Filters: []query.Filter{{Field: "k", Op: "regex", Values: []string{"("}}}},
	}
	got, err := s.Counts(context.Background(), sch, "otel", specs, time.Time{}, time.Time{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []int{3, 2, 1} {
		if got[i].N != want || got[i].Err != "" {
			t.Errorf("spec %d = %+v, want %d", i, got[i], want)
		}
	}
	if got[3].Err == "" {
		t.Errorf("bad regex counted: %+v", got[3])
	}
}

// TestAddWaitNeverSkips: a live store's AddWait (adopting a spooled run)
// waits for the writer instead of skipping records when the queue is full.
func TestAddWaitNeverSkips(t *testing.T) {
	s := New(ModeLive)
	defer s.Close()
	s.e.SetMaxQueue(1)
	// With a queue of 1, each record waits for a write: 200 is plenty.
	for i := 0; i < 200; i++ {
		s.AddWait(rec(t0.Add(time.Duration(i)*time.Millisecond)), time.Time{})
	}
	if n := mustInfo(t, s).Count; n != 200 {
		t.Fatalf("stored %d of 200", n)
	}
}
