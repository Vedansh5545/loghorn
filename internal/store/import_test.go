package store

import (
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/duckstore"
	"github.com/jimbeveridge/loghorn/internal/record"
)

// clock is a test clock safe to move while the writer reads it.
type clock struct{ ns atomic.Int64 }

func newClock(t time.Time) *clock { c := &clock{}; c.set(t); return c }
func (c *clock) set(t time.Time)  { c.ns.Store(t.UnixNano()) }
func (c *clock) now() time.Time   { return time.Unix(0, c.ns.Load()).In(time.Local) }

// openLive opens a live file store in dir on clock c.
func openLive(t *testing.T, dir string, c *clock) *Store {
	t.Helper()
	s, err := Open(Options{Mode: ModeLive, Dir: dir, Now: c.now, Warn: func(m string) { t.Log(m) }})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// msgRec is a log record of app shop with message msg at at (zero: none).
func msgRec(msg string, at time.Time) record.Record {
	return record.Record{Source: record.SourceLog, AppKey: "shop", Time: at,
		Fields: map[string]any{"message": msg}, Raw: []byte(msg)}
}

// begin begins an import request, ending it at cleanup.
func begin(t *testing.T, s *Store) *ImportRequest {
	t.Helper()
	q, err := s.BeginImport()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(q.End)
	return q
}

func flushImport(t *testing.T, q *ImportRequest) {
	t.Helper()
	if refused, err := q.Flush(); err != nil || refused != 0 {
		t.Fatalf("Flush: %d refused, %v", refused, err)
	}
}

// byMsg is the stored records by their raw line.
func byMsg(t *testing.T, s *Store) map[string]record.Record {
	t.Helper()
	m := map[string]record.Record{}
	for _, r := range s.Records() {
		m[string(r.Raw)] = r
	}
	return m
}

// seqN is the per-day number of an id.
func seqN(seq int) int { return seq & (1<<32 - 1) }

// TestImportBlocksFollowArrival: an import's ids come from a block taken
// when it arrives, after the live ids before it; the next live id is past
// the block, and a later request's block is above every earlier id.
func TestImportBlocksFollowArrival(t *testing.T) {
	c := newClock(dayNow)
	s := openLive(t, t.TempDir(), c)
	defer s.Close()
	for i := 1; i <= 3; i++ {
		s.Add(msgRec(fmt.Sprintf("live %d", i), dayNow), time.Time{})
	}
	s.Flush()
	q := begin(t, s)
	for i := 1; i <= 10; i++ {
		q.Add(msgRec(fmt.Sprintf("imp %d", i), dayNow), time.Time{})
	}
	flushImport(t, q)
	s.Add(msgRec("live 4", dayNow), time.Time{})
	s.Flush()
	q2 := begin(t, s)
	q2.Add(msgRec("imp2 1", dayNow), time.Time{})
	flushImport(t, q2)

	m := byMsg(t, s)
	day := DayNumber(dayNow)
	want := map[string]int{"live 1": 1, "live 2": 2, "live 3": 3, "live 4": 4 + importIDBlock}
	for i := 1; i <= 10; i++ {
		want[fmt.Sprintf("imp %d", i)] = 3 + i
	}
	for msg, n := range want {
		r, ok := m[msg]
		if !ok {
			t.Fatalf("%q not stored", msg)
		}
		if r.Seq != day<<32+n {
			t.Errorf("%q id %d/%d, want %d/%d", msg, r.Seq>>32, seqN(r.Seq), day, n)
		}
	}
	if r := m["imp2 1"]; r.Seq>>32 != day || seqN(r.Seq) <= 4+importIDBlock {
		t.Errorf("second request's id %d/%d, want above %d", r.Seq>>32, seqN(r.Seq), 4+importIDBlock)
	}
}

// TestConcurrentRequestsOwnBlocks: two requests adding in turn number from
// blocks of their own: no id repeats, and each id lies in a block of its
// request alone.
func TestConcurrentRequestsOwnBlocks(t *testing.T) {
	c := newClock(dayNow)
	s := openLive(t, t.TempDir(), c)
	defer s.Close()
	qs := []*ImportRequest{begin(t, s), begin(t, s)}
	blocks := make([][][2]int, 2) // per request: its blocks' first and last
	const n = importIDBlock + 100 // two blocks each
	for i := range n {
		for j, q := range qs {
			end := q.end
			q.Add(msgRec(fmt.Sprintf("r%d %d", j, i), dayNow), time.Time{})
			if q.end != end {
				blocks[j] = append(blocks[j], [2]int{q.end - importIDBlock + 1, q.end})
			}
		}
	}
	for _, q := range qs {
		flushImport(t, q)
	}
	recs := s.Records()
	if len(recs) != 2*n {
		t.Fatalf("stored %d records, want %d", len(recs), 2*n)
	}
	seen := map[int]bool{}
	for _, r := range recs {
		if seen[r.Seq] {
			t.Fatalf("id %d given twice", r.Seq)
		}
		seen[r.Seq] = true
		j := 0
		if strings.HasPrefix(string(r.Raw), "r1 ") {
			j = 1
		}
		in := func(bs [][2]int) bool {
			return slices.ContainsFunc(bs, func(b [2]int) bool { return seqN(r.Seq) >= b[0] && seqN(r.Seq) <= b[1] })
		}
		if !in(blocks[j]) || in(blocks[1-j]) {
			t.Fatalf("%q id %d not in its own blocks (%v; other %v)", r.Raw, seqN(r.Seq), blocks[j], blocks[1-j])
		}
	}
	if len(blocks[0]) != 2 || len(blocks[1]) != 2 {
		t.Errorf("blocks %v, want two each", blocks)
	}
}

// TestImportBlockAcrossMidnight: a request whose clock passes midnight drops
// its block: the later records carry the new day, and the next live record
// of that day numbers above them.
func TestImportBlockAcrossMidnight(t *testing.T) {
	d := time.Date(2026, 11, 23, 23, 59, 0, 0, time.Local)
	c := newClock(d)
	dir := t.TempDir()
	s := openLive(t, dir, c)
	q, err := s.BeginImport()
	if err != nil {
		t.Fatal(err)
	}
	q.Add(msgRec("before", d), time.Time{})
	d1 := d.Add(2 * time.Minute)
	c.set(d1)
	q.Add(msgRec("after 1", d1), time.Time{})
	q.Add(msgRec("after 2", d1), time.Time{})
	flushImport(t, q)
	q.End()
	s.Add(msgRec("live", d1), time.Time{})
	s.Flush()
	// Close publishes the import; after a reopen every record is read once
	// and the message field tallied once per record, over both days.
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openLive(t, dir, c)
	defer s.Close()
	m := byMsg(t, s)
	if n := len(s.Records()); n != 4 {
		t.Errorf("%d records after reopen, want 4", n)
	}
	if n := messageTally(t, s); n != 4 {
		t.Errorf("message tallied %d times, want 4", n)
	}
	day := DayNumber(d)
	if r := m["before"]; r.Seq>>32 != day {
		t.Errorf("before midnight: day %d, want %d", r.Seq>>32, day)
	}
	for _, msg := range []string{"after 1", "after 2"} {
		if r := m[msg]; r.Seq>>32 != day+1 {
			t.Errorf("%q: day %d, want %d", msg, r.Seq>>32, day+1)
		}
	}
	if l, a := m["live"], m["after 2"]; l.Seq <= a.Seq || l.Seq>>32 != day+1 {
		t.Errorf("live id %d/%d, want above %d/%d", l.Seq>>32, seqN(l.Seq), a.Seq>>32, seqN(a.Seq))
	}
}

// TestImportTimeStateIsItsOwn: an import's old times fill only its own
// untimed records; a live untimed record after it takes its received time or
// the previous live time, never the import's.
func TestImportTimeStateIsItsOwn(t *testing.T) {
	c := newClock(dayNow)
	s := openLive(t, t.TempDir(), c)
	defer s.Close()
	old := time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)
	liveAt := dayNow.Add(-time.Minute)
	s.Add(msgRec("live first", liveAt), time.Time{})
	q := begin(t, s)
	q.Add(msgRec("imp timed", old), time.Time{})
	q.Add(msgRec("imp untimed", time.Time{}), time.Time{})
	flushImport(t, q)
	s.Add(msgRec("live after import", time.Time{}), time.Time{})
	now := c.now()
	s.Add(msgRec("live received", time.Time{}), now)
	s.Add(msgRec("live untimed", time.Time{}), time.Time{})
	s.Flush()
	m := byMsg(t, s)
	if got := m["imp untimed"].Time; !got.Equal(old) {
		t.Errorf("import's untimed record at %v, want %v", got, old)
	}
	if got := m["live after import"].Time; !got.Equal(liveAt) {
		t.Errorf("live untimed record after the import at %v, want the previous live time %v", got, liveAt)
	}
	if got := m["live received"].Time; !got.Equal(now) {
		t.Errorf("live record with received at %v, want %v", got, now)
	}
	if got := m["live untimed"].Time; !got.Equal(now) {
		t.Errorf("live untimed record at %v, want the previous live time %v", got, now)
	}
}

// TestImportIdsAboveAfterRestart: after an import is published at Close,
// the reopened store numbers live records and import blocks above it.
func TestImportIdsAboveAfterRestart(t *testing.T) {
	dir := t.TempDir()
	c := newClock(dayNow)
	s := openLive(t, dir, c)
	q, err := s.BeginImport()
	if err != nil {
		t.Fatal(err)
	}
	for i := range 20 {
		q.Add(msgRec(fmt.Sprintf("imp %d", i), dayNow), time.Time{})
	}
	flushImport(t, q)
	q.End()
	top := 0
	for _, r := range s.Records() {
		top = max(top, r.Seq)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openLive(t, dir, c)
	defer s.Close()
	s.Add(msgRec("live", dayNow), time.Time{})
	s.Flush()
	m := byMsg(t, s)
	if len(m) != 21 {
		t.Fatalf("stored %d records after reopen, want 21", len(m))
	}
	if r := m["live"]; r.Seq <= top {
		t.Errorf("live id %d, want above the import's %d", seqN(r.Seq), seqN(top))
	}
	day, first, _ := s.TakeIDs()
	if day<<32+first <= top {
		t.Errorf("next block at %d, want above the import's %d", first, seqN(top))
	}
}

// messageTally is the stored tally (all_fields) of the message field over every
// day and app.
func messageTally(t *testing.T, s *Store) int {
	t.Helper()
	defer s.read()()
	var n sql.NullInt64
	if err := s.e.DB().QueryRow(`SELECT sum(n) FROM all_fields WHERE path = 'message'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return int(n.Int64)
}

// TestImportModes: Modes counts by the final marks: a test mark in a
// request's last record makes its whole process a test, records in earlier
// batches included. It leaves an earlier request's rows of that process
// alone, as it would once they were published.
func TestImportModes(t *testing.T) {
	c := newClock(dayNow)
	s := openLive(t, t.TempDir(), c)
	defer s.Close()
	rec := func(msg, proc string, test bool) record.Record {
		r := msgRec(msg, dayNow)
		r.Fields["service.instance.id"] = proc
		if test {
			r.Fields["test.case.name"] = "x"
		}
		return r
	}
	modes := func(q *ImportRequest) string {
		t.Helper()
		app, tests, err := q.Modes()
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("app %v tests %v", app, tests)
	}
	first := begin(t, s)
	first.Add(rec("first", "p1", false), time.Time{})
	flushImport(t, first)

	const n = duckstore.MaxBatch + 10
	q := begin(t, s)
	for i := range n {
		q.Add(rec(fmt.Sprintf("a%d", i), "p1", false), time.Time{})
		if i%2 == 0 {
			s.Add(msgRec(fmt.Sprintf("live %d", i), dayNow), time.Time{})
		}
	}
	q.Add(rec("other", "p2", false), time.Time{})
	q.Add(rec("marked", "p1", true), time.Time{})
	flushImport(t, q)
	if got, want := modes(q), fmt.Sprintf("app {1 0} tests {%d 0}", n+1); got != want {
		t.Errorf("%s; want %s", got, want)
	}
	if got := modes(first); got != "app {1 0} tests {0 0}" {
		t.Errorf("the earlier request: %s; want its record still app data", got)
	}
}
