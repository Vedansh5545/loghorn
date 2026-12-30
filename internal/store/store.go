// Package store is the session store behind the web query view: a façade
// over DuckDB (internal/duckstore). Add numbers records and fills in their
// service and time as before; reads go to SQL.
package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jimbeveridge/loghorn/internal/adapter"
	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/duckstore"
	"github.com/jimbeveridge/loghorn/internal/ingest"
	"github.com/jimbeveridge/loghorn/internal/query"
	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/schema"
	"github.com/jimbeveridge/loghorn/internal/textformat"
)

// Mode says where the session's records come from.
type Mode string

const (
	ModeLive       Mode = "live"
	ModeHistorical Mode = "historical"
	ModeGHJob      Mode = "gh-job"
	ModeGHRun      Mode = "gh-run" // a whole run: -gh-all-jobs or -gh-trace
)

// readWait is how long a read waits for records added before it to be
// written (D-015). Tests, which add and then read, set it longer.
var readWait = 250 * time.Millisecond

// Info summarises the session.
type Info struct {
	Mode             Mode
	Earliest, Latest time.Time
	Count            int
}

// Store holds the session's records.
type Store struct {
	e       *duckstore.Engine
	mode    Mode
	now     func() time.Time         // the arrival clock for live ids
	waitFor func(time.Duration) bool // the engine's Sync; tests replace it
	maxSeq  func(int) (int, error)   // the engine's MaxSeq; tests replace it
	warn    func(string)             // the engine's Warn; tests replace it
	tryRead func() (func(), bool)    // the engine's TryReadLock; tests replace it

	mu        sync.Mutex
	seq       map[int]int     // per day number: the last sequence used
	seqRead   map[int]bool    // days whose stored sequences were read
	seqWarn   bool            // a failed read of stored sequences was warned about
	last      time.Time       // the previous record's time
	pending   []record.Record // leading records written with no time yet
	fallback  string          // service of records that name none
	liveDay   int             // the latest arrival day given out
	timedOut  time.Time       // when a read's wait last timed out
	favWarned map[string]bool // keys of favorite warnings already given (warnOnce)

	cacheMu sync.Mutex
	cache   map[[2]string]cached
}

type cached struct {
	version uint64
	s       schema.Schema
}

// New returns an empty in-memory store.
// It panics if DuckDB cannot start, which only a broken build causes.
func New(mode Mode) *Store {
	return NewWithInput(mode, config.Input{})
}

// NewWithInput is New for records parsed with the input config in, which
// rebuilding a stored line needs.
func NewWithInput(mode Mode, in config.Input) *Store {
	e, err := duckstore.OpenMemory(in, func(msg string) { fmt.Fprintln(os.Stderr, msg) })
	if err != nil {
		panic(err)
	}
	return wrap(e, mode)
}

func wrap(e *duckstore.Engine, mode Mode) *Store {
	return &Store{e: e, mode: mode, now: time.Now, waitFor: e.Sync, maxSeq: e.MaxSeq, warn: e.Warn, tryRead: e.TryReadLock,
		seq: map[int]int{}, seqRead: map[int]bool{},
		fallback: record.DefaultApp, cache: map[[2]string]cached{}}
}

// SetRunAttrs sets, per app, the attribute that names its runs, for the
// records indexed from now on (duckstore.Engine.SetRunAttrs).
func (s *Store) SetRunAttrs(m map[string]string) { s.e.SetRunAttrs(m) }

// SetFallbackApp sets the app key given to records added from now on that
// name none. Safe on a nil store.
func (s *Store) SetFallbackApp(key string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.fallback = key
	s.mu.Unlock()
}

// DayNumber is the local date of t as days since 1970-01-01.
func DayNumber(t time.Time) int { return duckstore.DayNumber(t) }

// Add numbers r and gives it its effective time. A zero r.Time takes
// received when non-zero, else the previous record's Time; with neither it
// is written with no time and given the next real time when one arrives
// (D-023). A live record's id carries its arrival day (D-011); a replay's
// day is 0.
func (s *Store) Add(r record.Record, received time.Time) {
	if s.mode == ModeLive {
		s.add(r, received, liveDay, false)
		return
	}
	s.add(r, received, 0, true)
}

// AddWait is Add, but it waits for room in the writer's queue rather than
// skip the record: for input that must not be lost, such as a spooled run
// whose folder is deleted once adopted.
func (s *Store) AddWait(r record.Record, received time.Time) {
	day := 0
	if s.mode == ModeLive {
		day = liveDay
	}
	s.add(r, received, day, true)
}

// liveDay asks add for the arrival day, read under s.mu so days reach the
// writer in order: a day it has already closed would send the record to
// memory only.
const liveDay = -1

// add is Add with the id's day given; wait makes it wait for room in the
// writer's queue rather than skip (input that must not be lost: replays, the
// text upgrade). The wait is a reservation taken before s.mu: waiting under
// s.mu would hold up every live Add (D-058). Ids and SetTime fills still
// reach the writer in order, because both are queued under s.mu.
func (s *Store) add(r record.Record, received time.Time, day int, wait bool) {
	put := s.e.Add
	if wait {
		s.e.Reserve()
		used := false
		defer func() {
			if !used {
				s.e.Unreserve()
			}
		}()
		put = func(r record.Record) {
			used = true
			s.e.AddReserved(r)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if day == liveDay {
		day = max(DayNumber(s.now()), s.liveDay) // never back: the clock can step
		s.liveDay = day
	}
	if !s.seqRead[day] {
		s.readSeq(day)
	}
	s.seq[day]++
	r.Seq = day<<32 + s.seq[day]
	if r.AppKey == "" {
		r.AppKey = s.fallback
	}
	if r.Time.IsZero() {
		r.TimeInherited = true
		switch {
		case !received.IsZero():
			r.Time = received
		default:
			r.Time = s.last
		}
	}
	if r.Time.IsZero() {
		s.pending = append(s.pending, r)
		put(r)
		return
	}
	if !duckstore.TimeFits(r.Time) {
		// Stored with no time (_raw keeps it): it times neither the
		// records waiting for one nor the untimed ones after it.
		put(r)
		return
	}
	if len(s.pending) > 0 {
		s.e.SetTime(s.pending, r.Time)
		s.pending = nil
	}
	s.last = r.Time
	put(r)
}

// seqUnread is where a day's ids start when the ones stored for it can't
// be read and this session has given out none: above any a run numbering
// from 1 reaches, so they don't repeat an earlier run's. (Two runs that
// both fail to read the same day still start here alike.)
const seqUnread = 1 << 31

// importIDBlock is how many ids an import request takes at a time
// (TakeIDs): its records number within the block, so a request never takes
// s.mu per record, and ids still follow arrival across requests and live
// records.
const importIDBlock = 4096

// TakeIDs gives out the next importIDBlock ids of the arrival day: the
// caller numbers records day<<32 + first .. first+n-1. Live records and later
// blocks number after them.
func (s *Store) TakeIDs() (day, first, n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	day = max(DayNumber(s.now()), s.liveDay) // never back: the clock can step
	s.liveDay = day
	if !s.seqRead[day] {
		s.readSeq(day)
	}
	first = s.seq[day] + 1
	s.seq[day] += importIDBlock
	return day, first, importIDBlock
}

// readSeq continues day's ids after the ones stored for it: a day first
// seen here may hold ids from an earlier run (a clock that was ahead). When
// they can't be read, the day's ids continue after the highest given out
// this session (from seqUnread if none), and the next record asks again.
// Caller holds s.mu.
func (s *Store) readSeq(day int) {
	m, err := s.maxSeq(day)
	if err != nil {
		if !s.seqWarn {
			s.seqWarn = true
			s.warn("loghorn: DuckDB: reading the stored record ids failed (" + firstLine(err) + "); numbering after this run's")
		}
		if s.seq[day] == 0 {
			s.seq[day] = seqUnread
		}
		return
	}
	s.seq[day] = max(s.seq[day], m)
	s.seqRead[day] = true
}

// Flush waits until everything added is written.
func (s *Store) Flush() { s.e.Sync(time.Hour) }

// Synced reports whether everything added is written, without waiting.
func (s *Store) Synced() bool { return s.e.Sync(0) }

// SetMaxQueue changes the writer's queue bound (for tests and tuning).
func (s *Store) SetMaxQueue(n int) { s.e.SetMaxQueue(n) }

// SetImportIdle changes how long imports wait, once none is under way,
// before they are published (duckstore.Engine.SetImportIdle; for tests).
func (s *Store) SetImportIdle(d time.Duration) { s.e.SetImportIdle(d) }

// SetRejectRow makes the writers refuse the rows reject matches as bad data
// (duckstore.Engine.SetRejectRow; for tests).
func (s *Store) SetRejectRow(reject func(record.Record) bool) { s.e.SetRejectRow(reject) }

// HasMode reports whether the store holds a record of a process in the mode
// (tests: a test process; else an app one), by the instance index. An error
// reads as false: it only decides whether to hint at the other mode.
func (s *Store) HasMode(ctx context.Context, tests bool) bool {
	defer s.read()()
	rows, err := s.e.QueryContext(ctx, `SELECT EXISTS (SELECT 1 FROM `+sessionInstances+` WHERE test = ?)`, tests)
	if err != nil {
		return false
	}
	defer rows.Close()
	var ok bool
	if !rows.Next() || rows.Scan(&ok) != nil {
		return false
	}
	return ok
}

// Close flushes and closes the store.
func (s *Store) Close() error {
	s.Flush()
	return s.e.Close()
}

// read waits briefly for records added before it, then keeps the writer
// from changing the views (archiving a day) until unlock.
func (s *Store) read() (unlock func()) {
	s.catchUp()
	return s.e.ReadLock()
}

// catchUp waits briefly for records added before a read. Within readWait
// of a wait that timed out the writer is still behind, so reads don't wait
// again: a request making two reads waits once.
func (s *Store) catchUp() {
	s.mu.Lock()
	behind := time.Since(s.timedOut) < readWait
	s.mu.Unlock()
	if !behind && !s.waitFor(readWait) {
		s.mu.Lock()
		s.timedOut = time.Now()
		s.mu.Unlock()
	}
}

// infoWait bounds how long Info waits for the read lock: sock.Probe gives
// /api/session 2 s, and a -sql query can hold the lock for MaxSQLTimeout
// while an archive waits to take it (and new readers queue behind that).
const infoWait = time.Second

// errBusy is Info's answer when the read lock stays taken past infoWait.
var errBusy = errors.New("the store is busy (a day is being archived); counts are left out")

// Records returns every record written so far, oldest first (for tests and
// tools); it waits for records already added to be written. It rebuilds each
// record from its raw line, so a value the writer set only on the stored row
// (a recorder's Attrs or RunID on a plain-text line) is missing here: a test
// of such a value reads it with SQL after Flush.
func (s *Store) Records() []record.Record {
	s.e.Sync(time.Hour)
	defer s.e.ReadLock()()
	recs, err := s.e.Records(context.Background(), "true")
	if err != nil {
		return nil
	}
	return recs
}

// Info returns the session summary. Earliest/Latest ignore zero times.
// Mode is set even with an error, and Info returns within
// about readWait+infoWait plus the count, so serve stays findable.
func (s *Store) Info() (Info, error) {
	in := Info{Mode: s.mode}
	s.catchUp()
	deadline := time.Now().Add(infoWait)
	unlock, ok := s.tryRead()
	for !ok {
		if time.Now().After(deadline) {
			return in, errBusy
		}
		time.Sleep(10 * time.Millisecond)
		unlock, ok = s.tryRead()
	}
	defer unlock()
	var n int64
	var lo, hi *time.Time
	if err := s.e.DB().QueryRow("SELECT count(*), min(_time), max(_time) FROM all_records").Scan(&n, &lo, &hi); err != nil {
		return in, err
	}
	in.Count = int(n)
	if lo != nil {
		in.Earliest, in.Latest = *lo, *hi
	}
	return in, nil
}

// Preload reads stored log or span files into s, in order, with no received
// time, and waits until they are written. A time a line prints only in part
// is completed from its file's modification time.
func Preload(s *Store, paths []string, in config.Input) error {
	p := adapter.New(in)
	defer s.Flush()
	for _, path := range paths {
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		fi, err := f.Stat()
		if err != nil {
			f.Close()
			return err
		}
		ref := textformat.Reference{Time: fi.ModTime()}
		err = ingest.Stored(f, func(rec []byte) {
			e := p.ParseLineAt(bytes.Clone(rec), ref)
			if r, ok := record.Normalize(e, in); ok {
				s.Add(r, time.Time{})
			}
		})
		f.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

// LiveState says how far the live writer has got (duckstore.Engine).
type LiveState struct {
	Written, Base int64 // the highest _id finished with, now and at open
	Skipped       int   // records skipped this run
}

// LiveState reads it without the read lock and without waiting for the
// writer, so a page's event stream never holds up, or waits for, either.
func (s *Store) LiveState() LiveState {
	return LiveState{Written: s.e.Written(), Base: s.e.BaseID(), Skipped: s.e.Skipped()}
}

// Live answers r over the records q selects (query.Live), in one read-only
// transaction. It asks for a reset when r's ids may name other records than
// the page saw: ids past what was stored at open, taken from an earlier
// serve, or a cursor past everything written.
func (s *Store) Live(ctx context.Context, sch schema.Schema, q query.Query, r query.LiveRequest) (res query.LiveResult, err error) {
	// Read before the transaction opens, so it holds every row up to
	// Written. The lock is taken without catchUp: records still queued are
	// past Written, and the page's next request finds them.
	st := s.LiveState()
	if r.Restarted && (r.After > st.Base || r.Upto > st.Base) || r.After > st.Written {
		return query.LiveResult{Columns: []query.Column{}, Rows: []query.LiveRow{},
			Written: st.Written, Skipped: st.Skipped, Reset: true}, nil
	}
	defer s.e.ReadLock()()
	err = s.e.ReadOnly(ctx, func(conn *sql.Conn) error {
		res, err = query.Live(ctx, queryBackend(onConn{s.e, conn}), sch, q, r, st.Written)
		return err
	})
	res.Skipped = st.Skipped
	return res, err
}

// Count is a name and how many records carry it.
type Count struct {
	Name  string
	Count int
}

// Apps counts the records of source ("" is log) of one mode (tests: the
// test records; else the app records) per app whose time is in [from, to).
// A zero bound is unbounded; a record with no time counts only
// when from is zero. The counts sort by count descending, then name, and
// are never nil.
func (s *Store) Apps(source string, tests bool, from, to time.Time) ([]Count, error) {
	src, ok := record.ParseSource(source)
	if !ok {
		return []Count{}, nil
	}
	defer s.read()()
	cond := "_source = ? AND _test = ?"
	args := []any{src, tests}
	if !from.IsZero() {
		cond += " AND _time >= make_timestamp_ns(CAST(? AS BIGINT))"
		args = append(args, from.UnixNano())
	}
	if !to.IsZero() {
		cond += " AND (_time IS NULL OR _time < make_timestamp_ns(CAST(? AS BIGINT)))"
		args = append(args, to.UnixNano())
	}
	rows, err := s.e.DB().Query("SELECT _app_key, count(*) FROM "+duckstore.RecordsView(tests)+" WHERE "+cond+" GROUP BY 1", args...)
	if err != nil {
		return []Count{}, err
	}
	defer rows.Close()
	counts := map[string]int{}
	for rows.Next() {
		var app string
		var n int
		if err := rows.Scan(&app, &n); err != nil {
			return []Count{}, err
		}
		counts[app] += n
	}
	if err := rows.Err(); err != nil {
		return []Count{}, err
	}
	return sortedCounts(counts), nil
}

func sortedCounts(m map[string]int) []Count {
	out := make([]Count, 0, len(m))
	for n, c := range m {
		out = append(out, Count{Name: n, Count: c})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// Schema is the inferred schema of source's records (every kind) within
// app ("" or "*": every app), exactly as FromTallies gives it for DuckDB's
// tallies, cached until the data changes.
func (s *Store) Schema(app, source string) (schema.Schema, error) {
	defer s.read()()
	k := [2]string{app, source}
	v := s.e.Version()
	s.cacheMu.Lock()
	c, ok := s.cache[k]
	s.cacheMu.Unlock()
	if ok && c.version == v {
		return c.s, nil
	}
	src, ok := record.ParseSource(source)
	if !ok {
		src = source
	}
	tl, err := s.e.Tallies(src, app)
	if err != nil {
		return schema.Schema{}, err
	}
	sch := schema.FromTallies(src, tl)
	s.cacheMu.Lock()
	s.cache[k] = cached{v, sch}
	s.cacheMu.Unlock()
	return sch, nil
}

// Query answers q over the store with the effective schema sch.
// Its statements (counts, then the page or groups) run in one read-only
// transaction, so records written meanwhile don't make them disagree.
// q.Focus narrows them (Focus.ForApp: its facets when q.App is a single
// app, its mode always; nil is app mode): its column conditions
// (Focus.Bound) go in the relation.
func (s *Store) Query(ctx context.Context, sch schema.Schema, q query.Query, now time.Time) (res query.Result, err error) {
	return s.run(ctx, q, func(b query.Backend, q query.Query) (query.Result, error) {
		return query.RunSQL(ctx, b, sch, q, now)
	})
}

// Edges is Query for the SQL export: query.Edges, which resolves only the
// range and the graph's or heatmap's edges and reads none of the rows. It
// takes the same read lock, read-only transaction and focus as Query.
func (s *Store) Edges(ctx context.Context, sch schema.Schema, q query.Query, now time.Time) (query.Result, error) {
	return s.run(ctx, q, func(b query.Backend, q query.Query) (query.Result, error) {
		return query.Edges(ctx, b, sch, q, now)
	})
}

// run is Query's and Edges' shared frame: the read lock, a read-only
// transaction and q's focus as Store.Query documents it.
func (s *Store) run(ctx context.Context, q query.Query, fn func(query.Backend, query.Query) (query.Result, error)) (res query.Result, err error) {
	defer s.read()()
	err = s.e.ReadOnly(ctx, func(conn *sql.Conn) error {
		q.Focus = q.Focus.ForApp(q.App)
		res, err = fn(queryBackend(onConn{s.e, conn}), q)
		return err
	})
	return res, err
}

// Counts answers query.Counts over the store with the effective schema sch:
// one statement, in a read-only transaction like Query's. f, when its App
// is a single app, narrows every spec to its focus; its mode (nil: app mode)
// narrows them under All apps too.
func (s *Store) Counts(ctx context.Context, sch schema.Schema, source string, specs []query.CountSpec, from, to time.Time, f *query.Focus) (res []query.CountResult, err error) {
	defer s.read()()
	err = s.e.ReadOnly(ctx, func(conn *sql.Conn) error {
		res, err = query.Counts(ctx, queryBackend(onConn{s.e, conn}), sch, source, specs, from, to, f)
		return err
	})
	return res, err
}

// onConn is the engine with its queries sent on conn.
type onConn struct {
	*duckstore.Engine
	conn *sql.Conn
}

func (b onConn) QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	return b.conn.QueryContext(ctx, q, args...)
}

// queryBackend lets tests see the statements a query sends.
var queryBackend = func(b query.Backend) query.Backend { return b }

// Record returns the record with id seq; found is false when there is none.
func (s *Store) Record(seq int) (r record.Record, found bool, err error) {
	defer s.read()()
	recs, err := s.e.Records(context.Background(), "_id = "+strconv.Itoa(seq))
	if err != nil || len(recs) == 0 {
		return record.Record{}, false, err
	}
	return recs[0], true, nil
}

// ContextResult is the log records around one record: those of its run
// (Scope "run") or, when it has no run id, of its app (Scope "service").
type ContextResult struct {
	Scope                 string
	Anchor                record.Record
	Before, After         []record.Record // oldest first
	MoreBefore, MoreAfter bool
}

// Context returns up to nBefore and nAfter log records around the record
// with id seq. found is false for an unknown seq; isSpan is true, with
// nothing else returned, when seq is a span.
func (s *Store) Context(seq, nBefore, nAfter int) (c ContextResult, found, isSpan bool, err error) {
	defer s.read()()
	ctx := context.Background()
	recs, err := s.e.Records(ctx, "_id = ?", int64(seq))
	if err != nil || len(recs) == 0 {
		return ContextResult{}, false, false, err
	}
	a := recs[0]
	if a.SourceOrLog() != record.SourceLog {
		return ContextResult{}, true, true, nil
	}
	runID, _ := a.Fields[record.RunIDField].(string)
	c.Anchor = a
	c.Scope = "service"
	if runID != "" {
		c.Scope = "run"
	}
	c.Before, c.After, c.MoreBefore, c.MoreAfter, err = s.e.Context(ctx, seq, runID, a.AppKey, nBefore, nAfter)
	if err != nil {
		return ContextResult{}, true, false, err
	}
	return c, true, false, nil
}

// SpanRecords returns the records whose span id is spanID (normalized).
func (s *Store) SpanRecords(spanID string) ([]record.Record, error) {
	id := record.NormalizeSpanID(spanID)
	if id == "" {
		return nil, nil
	}
	defer s.read()()
	return s.e.Records(context.Background(), "span_id = ?", id)
}

// TraceRecords returns the records of one trace (normalized trace id).
func (s *Store) TraceRecords(traceID string) ([]record.Record, error) {
	id := record.NormalizeTraceID(traceID)
	if id == "" {
		return nil, nil
	}
	defer s.read()()
	return s.e.Records(context.Background(), "trace_id = ?", id)
}

// TracesRecords returns the records of every trace ids names (normalized;
// empty and duplicate IDs dropped), of both modes and every app, as
// TraceRecords does for one: the export of a set of traces chosen by ID.
func (s *Store) TracesRecords(ctx context.Context, ids []string) ([]record.Record, error) {
	var args []any
	seen := map[string]bool{}
	for _, id := range ids {
		if n := record.NormalizeTraceID(id); n != "" && !seen[n] {
			seen[n] = true
			args = append(args, n)
		}
	}
	if len(args) == 0 {
		return nil, nil
	}
	defer s.read()()
	return s.e.Records(ctx, inList("trace_id", len(args)), args...)
}

// inList is "col IN (?, …)" for n arguments (n > 0).
func inList(col string, n int) string {
	return col + " IN (?" + strings.Repeat(",?", n-1) + ")"
}

// AggregateSet is what trace.Aggregate merges for a query (AggregateRecords).
type AggregateSet struct {
	// Records are every span of the traces in TraceIDs, of every app but
	// only of the focus's mode.
	Records []record.Record
	// TraceIDs are the traces the query's spans belong to, most recent
	// first (query.TraceSetResult.IDs).
	TraceIDs []string
	// Capped is true when more traces than the limit matched.
	Capped bool
	// From and To are the query's resolved range; To is zero when open.
	From, To time.Time
}

// AggregateRecords returns the spans trace.Aggregate merges for q (its
// source forced to spans): the most recent limit traces that hold a span q
// matches (query.TraceSet: range, search, filters and focus, the focus's
// facets for a single app and its mode always; nil is app mode), each read
// whole, every app's spans of it, but only of the focus's mode. A trace's
// spans are read from the range widened by the longest stored span on each
// side (outerBound), with its untimed spans always. sch is the effective
// schema q is checked against.
func (s *Store) AggregateRecords(ctx context.Context, sch schema.Schema, q query.Query, now time.Time, limit int) (out AggregateSet, err error) {
	q.Source = record.SourceOtel
	defer s.read()()
	q.Focus = q.Focus.ForApp(q.App)
	var set query.TraceSetResult
	err = s.e.ReadOnly(ctx, func(conn *sql.Conn) error {
		set, err = query.TraceSet(ctx, queryBackend(onConn{s.e, conn}), sch, q, now, limit)
		return err
	})
	if err != nil {
		return AggregateSet{}, err
	}
	out = AggregateSet{TraceIDs: set.IDs, Capped: set.Capped, From: set.From, To: set.To}
	if len(set.IDs) == 0 {
		return out, nil
	}
	// The traces are read whole, after the transaction: the engine's own
	// connections, as TraceRecords reads one trace.
	where := "_source = 'otel' AND trace_id IN (?" + strings.Repeat(",?", len(set.IDs)-1) + ")"
	args := make([]any, 0, len(set.IDs)+2)
	for _, id := range set.IDs {
		args = append(args, id)
	}
	bound, boundArgs := s.outerBound(ctx, set.From, set.To)
	where += bound
	args = append(args, boundArgs...)
	out.Records, err = s.e.ModeRecords(ctx, q.Focus.Mode(), where, args...)
	return out, err
}

// MatchTracePrefixes returns, for each prefix (lower-case hex), the sorted
// IDs of the stored traces that start with it, at most 4 (enough to tell
// "several" apart and name three), from every mode and app. It reads the
// trace_id column only, once for all prefixes. The join also keys on the
// first 6 digits (every prefix has at least that many, trace.MinPrefix), so
// DuckDB hashes instead of testing every trace against every prefix.
func (s *Store) MatchTracePrefixes(ctx context.Context, prefixes []string) (map[string][]string, error) {
	out := map[string][]string{}
	if len(prefixes) == 0 {
		return out, nil
	}
	args := make([]any, len(prefixes))
	for i, p := range prefixes {
		args[i] = p
	}
	defer s.read()()
	q := "WITH t AS (SELECT DISTINCT trace_id FROM all_records WHERE trace_id IS NOT NULL)," +
		" p(prefix) AS (VALUES (CAST(? AS VARCHAR))" + strings.Repeat(",(CAST(? AS VARCHAR))", len(prefixes)-1) + ")" +
		" SELECT prefix, trace_id FROM (SELECT p.prefix, t.trace_id," +
		" row_number() OVER (PARTITION BY p.prefix ORDER BY t.trace_id) AS n" +
		" FROM t JOIN p ON left(t.trace_id, 6) = left(p.prefix, 6) AND starts_with(t.trace_id, p.prefix)) WHERE n <= 4 ORDER BY prefix, trace_id"
	rows, err := s.e.DB().QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var p, id string
		if err := rows.Scan(&p, &id); err != nil {
			return nil, err
		}
		out[p] = append(out[p], id)
	}
	return out, rows.Err()
}

// outerBound is the time bound of AggregateRecords' read of whole traces
// (" AND …", or "" for none) and its arguments; the caller holds s.read().
//
// It bounds the scan so it skips archives outside the range: a trace's
// spans start within its root's span, so every span of a trace with a
// matching span in [from, to] starts in [from − D, to + D], D the longest
// stored span, plus spanSlack for clock skew and rounding. A span outside
// that (an async span starting after its root ended) is left out. Untimed
// spans always come with their trace (_time IS NULL OR …, on every side). With
// no range, or when D can't be told, there is no bound.
func (s *Store) outerBound(ctx context.Context, from, to time.Time) (string, []any) {
	if from.IsZero() && to.IsZero() {
		return "", nil
	}
	d, ok := s.e.MaxSpanDuration(ctx)
	if !ok {
		return "", nil
	}
	if d < 1<<62 {
		d += spanSlack
	}
	lo, loOK := padNanos(from, -d)
	hi, hiOK := padNanos(to, d)
	switch {
	case from.IsZero():
		if hiOK {
			return " AND (_time IS NULL OR _time <= make_timestamp_ns(CAST(? AS BIGINT)))", []any{hi}
		}
	case loOK:
		bound, args := "_time >= make_timestamp_ns(CAST(? AS BIGINT))", []any{lo}
		if !to.IsZero() && hiOK {
			bound += " AND _time <= make_timestamp_ns(CAST(? AS BIGINT))"
			args = append(args, hi)
		}
		return " AND (_time IS NULL OR " + bound + ")", args
	}
	return "", nil
}

// spanSlack widens outerBound past the longest span, for a child whose
// clock runs a little off its root's, or a duration_ms rounded as a float.
const spanSlack = time.Second

// padNanos is t moved by d, in Unix nanoseconds; ok is false when that
// leaves the range an int64 holds (no bound on that side).
func padNanos(t time.Time, d time.Duration) (ns int64, ok bool) {
	const limit = 1 << 62 // well inside int64 nanoseconds (about 146 years from 1970)
	base := t.UnixNano()
	if base > limit || base < -limit || d > limit || d < -limit {
		return 0, false
	}
	return base + int64(d), true
}
