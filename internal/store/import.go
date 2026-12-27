package store

import (
	"math"
	"time"

	"github.com/jimbeveridge/loghorn/internal/duckstore"
	"github.com/jimbeveridge/loghorn/internal/record"
)

// ImportRequest stores one import's records through the engine's import sink
// (duckstore.ImportSink), not the live writer's queue: they are readable once
// Flush returns, and never wait for, nor hold up, live records. Its ids come
// in blocks (TakeIDs), so they follow arrival like live ids without taking
// s.mu per record. Its time state (the previous record's time) is its own:
// an import's old times never time a live record, nor live times its records.
// One goroutine uses a request at a time.
type ImportRequest struct {
	s         *Store
	sink      *duckstore.ImportSink
	day       int        // the block's day
	next, end int        // the next id of the block, and its last
	first     int64      // the first record's id; 0 before one
	ids       [][2]int64 // the records' ids, as ranges: first and last
	last      time.Time
	fallback  string
	buf       []record.Record
	refused   int
	err       error
}

// BeginImport begins an import request; the caller calls End when it ends.
// It fails for a store without the database file, and once serve is stopping.
func (s *Store) BeginImport() (*ImportRequest, error) {
	k, err := s.e.Import()
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	fb := s.fallback
	s.mu.Unlock()
	return &ImportRequest{s: s, sink: k, next: 1, end: 0, fallback: fb}, nil
}

// Add numbers r and gives it its effective time, as Store.Add does, from the
// request's own block and time state: a zero r.Time takes received when
// non-zero, else the request's previous time, else it is stored with no
// time (no later record fills it). It is buffered and written MaxBatch at a
// time; after a write fails, later records are dropped (Flush reports it).
func (q *ImportRequest) Add(r record.Record, received time.Time) {
	if q.err != nil {
		return
	}
	// A request across midnight drops its block: the new day's ids start
	// above the live ones given out so far.
	if q.next > q.end || DayNumber(q.s.now()) > q.day {
		day, first, n := q.s.TakeIDs()
		q.day, q.next, q.end = day, first, first+n-1
	}
	r.Seq = q.day<<32 + q.next
	q.next++
	if q.first == 0 {
		q.first = int64(r.Seq)
	}
	if n := len(q.ids); n > 0 && q.ids[n-1][1]+1 == int64(r.Seq) {
		q.ids[n-1][1]++
	} else {
		q.ids = append(q.ids, [2]int64{int64(r.Seq), int64(r.Seq)})
	}
	if r.AppKey == "" {
		r.AppKey = q.fallback
	}
	if r.Time.IsZero() {
		r.TimeInherited = true
		if !received.IsZero() {
			r.Time = received
		} else {
			r.Time = q.last
		}
	}
	if !r.Time.IsZero() && duckstore.TimeFits(r.Time) {
		q.last = r.Time
	}
	q.buf = append(q.buf, r)
	if len(q.buf) == duckstore.MaxBatch {
		q.write()
	}
}

// write writes the buffer to the sink, adding to refused and keeping the
// first error.
func (q *ImportRequest) write() {
	buf := q.buf
	q.buf = nil // a new buffer: Write's caller gives up recs
	if len(buf) == 0 || q.err != nil {
		return
	}
	n, err := q.sink.Write(buf, q.first)
	q.refused += n
	q.err = err
}

// Flush writes the records still buffered and returns how many of the
// request's records were refused for their own data so far, and the first
// failed write's error (records added after it were dropped).
func (q *ImportRequest) Flush() (refused int, err error) {
	q.write()
	return q.refused, q.err
}

// FirstID is the id of the request's first record, 0 when it has none.
func (q *ImportRequest) FirstID() int64 { return q.first }

// Modes is how many of the request's records are stored as app and as test
// data, after Flush. Only then is that settled: a later record can make its
// whole process a test. After that only another import under way at the same
// time, of the same process, can change it (ImportSink.Write).
func (q *ImportRequest) Modes() (app, tests duckstore.ModeCount, err error) {
	defer q.s.e.ReadLock()()
	return q.s.e.CountModes(q.ids)
}

// CountModes is how many records the store holds as app and as test data.
func (s *Store) CountModes() (app, tests duckstore.ModeCount, err error) {
	defer s.read()()
	return s.e.CountModes([][2]int64{{math.MinInt64, math.MaxInt64}})
}

// RemoveReplaced deletes the earlier copies of GitHub jobs and artifacts an
// import stored again, and returns how many records went
// (duckstore.Engine.RemoveReplaced).
func (s *Store) RemoveReplaced(r duckstore.Replaced) (int64, error) { return s.e.RemoveReplaced(r) }

// End ends the request (its block is dropped with it). Records not Flushed
// are dropped.
func (q *ImportRequest) End() {
	q.buf = nil
	q.sink.Done()
}
