package duckstore

import (
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	duckdb "github.com/duckdb/duckdb-go/v2"

	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/schema"
	"github.com/jimbeveridge/loghorn/internal/textformat"
)

// write stores one batch, logs and spans alike, with its tallies in one
// transaction. When the batch fails, memory tells the cause apart: if memory
// takes it, the file is at fault and the rest of the session goes to memory;
// if memory refuses it too, the batch is stored row by row and only the
// refused records are skipped (and lost). writeRows tells the causes apart the
// same way for each record, and gives up if DuckDB itself is failing.
func (e *Engine) write(batch []record.Record) {
	defer e.archiveAtMidnight(batch)
	p := e.dest
	if err := e.writeTx(e.wc, e.ix, p, batch, 0); err != nil {
		if p.file {
			if e.writeTx(e.wc, e.ix, e.mem, batch, 0) == nil {
				e.fileFailed(err)
				err = nil
			}
		}
		if err != nil {
			e.writeRows(p, batch)
		}
	}
	e.ownerOnly()
	e.version.Add(1)
	// Stored after the commits, so a reader of Written finds the rows.
	high := e.written.Load()
	for _, r := range batch {
		high = max(high, int64(r.Seq))
	}
	e.written.Store(high)
}

// writeRows stores batch one record at a time, skipping the records p
// refuses. A record the file refuses is tried in memory: if memory takes it,
// the file is at fault, and the rest of the batch and the session go to
// memory. A record memory refuses is followed by a probe, as the error alone
// can't tell a bad record from a failing DuckDB: a bad record refuses its
// whole batch with its own error, and several may share one text. If memory
// or p takes the probe, the fault is in the record; if neither does, DuckDB
// itself is failing and the rest isn't tried. Those records are counted as
// skipped for closeFiles' tally; a record refused for its own data is not
// (its own warning says it is lost). Each distinct error is warned about
// once, and the warning says later skips for it go unreported.
func (e *Engine) writeRows(p *part, batch []record.Record) {
	refused := 0
	var first error
	for i := range batch {
		rec := batch[i : i+1]
		err := e.writeTx(e.wc, e.ix, p, rec, 0)
		if err != nil && p.file {
			fileErr := err
			if err = e.writeTx(e.wc, e.ix, e.mem, rec, 0); err == nil {
				e.fileFailed(fileErr)
				p = e.mem
			}
		}
		if err == nil {
			continue
		}
		perr := e.probe(e.wc, e.mem)
		if perr != nil && p.file {
			perr = e.probe(e.wc, p)
		}
		if perr != nil {
			n := len(batch) - i
			e.mu.Lock()
			e.skipped += n
			e.mu.Unlock()
			e.warnKeyed("skip:"+firstLine(perr), fmt.Sprintf("loghorn: DuckDB skipped %d record(s): it could not store them (%v); they are lost, and later records it fails this way are skipped without another warning", n, firstLine(perr)))
			break
		}
		refused++
		if first == nil {
			first = err
		}
	}
	if refused > 0 {
		e.warnKeyed("skip:"+firstLine(first), fmt.Sprintf("loghorn: DuckDB skipped %d record(s) it could not store (%v); they are lost, and later records refused this way are skipped without another warning", refused, firstLine(first)))
	}
}

// probe reports whether p takes a write that no data can spoil: an empty
// record, appended and rolled back.
func (e *Engine) probe(c *sql.Conn, p *part) error {
	if p.file && e.failWrites {
		return errors.New("write refused (test)")
	}
	if p.imported && e.failImport {
		return errors.New("import write refused (test)")
	}
	if err := execOn(c, "BEGIN TRANSACTION"); err != nil {
		return err
	}
	err := e.appendRows(c, p, []record.Record{{}}, []bool{false})
	if rerr := execOn(c, "ROLLBACK"); err == nil {
		err = rerr
	}
	return err
}

// writeTx appends recs to p, on c, and adds their tallies and _instances rows, and
// relabels the earlier rows of the processes the batch made a test, all or
// nothing. ix's pid sessions and marks move only once the batch
// commits.
func (e *Engine) writeTx(c *sql.Conn, ix *indexer, p *part, recs []record.Record, from int64) error {
	b, commit := ix.assign(recs)
	if p.file && e.failWrites {
		return errors.New("write refused (test)")
	}
	if p.imported && e.failImport {
		return errors.New("import write refused (test)")
	}
	if e.rejectRow != nil {
		for _, r := range recs {
			if e.rejectRow(r) {
				return errors.New("row refused (test)")
			}
		}
	}
	if err := execOn(c, "BEGIN TRANSACTION"); err != nil {
		return err
	}
	err := e.appendRows(c, p, recs, b.test)
	if err == nil {
		err = e.saveTallies(c, p, recs)
	}
	if err == nil {
		err = e.saveInstances(c, p, b.rows)
	}
	if err == nil {
		err = e.relabel(c, p, b.marked, from)
	}
	if err == nil {
		if err = execOn(c, "COMMIT"); err == nil {
			commit()
			return nil
		}
	}
	execOn(c, "ROLLBACK") // fails harmlessly when DuckDB already aborted it
	return err
}

// fileFailed handles a failed file write: warn once, and send this and
// every later record to memory, where they are lost when serve stops.
func (e *Engine) fileFailed(err error) {
	if !e.failed {
		e.failed = true
		e.warn(fmt.Sprintf("loghorn: DuckDB write failed (%v); keeping this run's later records in memory, and they are lost when serve stops", firstLine(err)))
	}
	e.dest = e.mem
}

func (e *Engine) warnOnce(msg string) {
	key := firstLine(fmt.Errorf("%s", msg))
	if len(key) > 60 {
		key = key[:60]
	}
	e.warnKeyed(key, msg)
}

// warnKeyed warns msg unless a warning with key was already given.
func (e *Engine) warnKeyed(key, msg string) {
	if e.warned[key] {
		return
	}
	e.warned[key] = true
	e.warn(msg)
}

func firstLine(err error) string {
	s := err.Error()
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return s
}

// rebuild turns a stored _raw back into its record's fields, the same way
// the record was first built. ref is the record's own time, exact, or none.
func (e *Engine) rebuild(source string, raw []byte, ref textformat.Reference) (record.Record, bool) {
	if source == record.SourceOtel {
		return record.NormalizeSpan(raw)
	}
	return record.Normalize(e.parser.ParseLineAt(raw, ref), e.in)
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// minTime and maxTime bound what _time (TIMESTAMP_NS) can hold. A time
// outside them is stored as NULL, as a missing time is; _raw keeps it.
// DuckDB reads math.MaxInt64 ns as infinity, whose cast is an infinite _ts
// that no finite tsMicros matches, so it does not count as a time.
var (
	minTime = time.Date(1678, 1, 1, 0, 0, 0, 0, time.UTC) // the driver refuses an earlier time, and the whole record with it
	maxTime = time.Unix(0, math.MaxInt64-1).UTC()
)

// tsMicros is Unix time ns in microseconds as DuckDB casts TIMESTAMP_NS to
// TIMESTAMPTZ: rounded half away from zero (-500 ns is -1 µs).
func tsMicros(ns int64) int64 {
	us, r := ns/1000, ns%1000
	if r >= 500 {
		us++
	} else if r <= -500 {
		us--
	}
	return us
}

// TimeFits reports whether t is a real time _time can hold. A record whose
// time doesn't fit is stored with a NULL _time.
func TimeFits(t time.Time) bool {
	return !t.IsZero() && !t.Before(minTime) && !t.After(maxTime)
}

// row is a record's values in column order; test is its _test.
func row(r record.Record, test bool) []driver.Value {
	var tm, ts any
	if TimeFits(r.Time) {
		tm = r.Time.UTC()
		ts = time.UnixMicro(tsMicros(r.Time.UnixNano())).UTC()
	}
	src := r.SourceOrLog()
	pr := record.PromotedOf(r)
	var pid any
	if pr.ProcessPID != nil {
		pid = *pr.ProcessPID
	}
	tid, sid := record.TraceRef(r.Fields)
	var parent, sevText, sevNumber, status, msg, dur any
	if src == record.SourceOtel {
		tid, sid = record.SpanIDs(r.Fields)
		p, _ := r.Fields["parent_span_id"].(string)
		parent = nullStr(record.NormalizeSpanID(p))
		n, _ := r.Fields["name"].(string)
		msg = nullStr(n)
		st, _ := r.Fields["status"].(string)
		status = nullStr(st)
		// The field as a float, as schema.Convert reads it, so relation can
		// read the column in its place (durationField). A hex float, which
		// Go reads and DuckDB's cast doesn't, stays out of the column.
		d := r.Fields["duration_ms"]
		if s, ok := d.(string); ok && strings.ContainsAny(s, "xX") {
			d = nil
		}
		if v := schema.Convert(d, durationField); !v.Bad && !v.Empty {
			dur = v.Num
		}
	} else {
		m, _ := r.Fields["message"].(string)
		msg = nullStr(m)
		s, _ := r.Fields["severity_text"].(string)
		sevText = nullStr(s)
		if num, ok := r.Fields["severity_number"].(json.Number); ok {
			if n, err := strconv.ParseInt(num.String(), 10, 32); err == nil {
				sevNumber = int32(n)
			}
		}
	}
	raw := r.Raw
	if raw == nil {
		raw = []byte{}
	}
	return []driver.Value{int64(r.Seq), tm, r.TimeInherited, src, r.AppKey,
		nullStr(pr.ServiceName), nullStr(pr.ServiceNamespace), nullStr(pr.ServiceInstanceID),
		nullStr(pr.DeploymentEnvironmentName), pid, nullStr(pr.OtelScopeName),
		nullStr(tid), nullStr(sid), parent, nullStr(pr.SpanKind),
		sevText, sevNumber, status, msg, dur, json.RawMessage(attributes(r.Fields)), raw, ts,
		nullStr(pr.VCSRepositoryURLFull), nullStr(pr.VCSRefHeadName), envOf(r), test}
}

func (e *Engine) appendRows(c *sql.Conn, p *part, recs []record.Record, test []bool) error {
	return e.appendTo(c, p.alias, recordsTable, recs, test)
}

// appendTo appends recs to table (with the records columns) in catalog, on
// c, so inside its open transaction. test[i] is
// recs[i]'s _test; with test nil, each record's own mark (isTestMark).
func (e *Engine) appendTo(c *sql.Conn, catalog, table string, recs []record.Record, test []bool) error {
	return c.Raw(func(dc any) error {
		a, err := duckdb.NewAppender(dc.(driver.Conn), catalog, "main", table)
		if err != nil {
			return err
		}
		for i, r := range recs {
			t := isTestMark(r)
			if test != nil {
				t = test[i]
			}
			if err := a.AppendRow(row(r, t)...); err != nil {
				a.Close()
				return fmt.Errorf("append to %s: %w", ident(catalog)+".main."+ident(table), err)
			}
		}
		return a.Close()
	})
}

type tallyKey struct {
	day               int
	app, source, path string
}

type tallies map[tallyKey]*schema.Tally

// saveTallies adds recs' field paths to p's catalog's tallies.
func (e *Engine) saveTallies(c *sql.Conn, p *part, recs []record.Record) error {
	tl := tallies{}
	tl.add(recs)
	return e.insertTallies(c, p, tl)
}

// add counts recs' field paths.
func (tl tallies) add(recs []record.Record) {
	for _, r := range recs {
		for path, v := range r.Fields {
			k := tallyKey{dayOf(r.Seq), r.AppKey, r.SourceOrLog(), path}
			t := tl[k]
			if t == nil {
				t = &schema.Tally{}
				tl[k] = t
			}
			t.Count++
			t.Kinds |= schema.Classify(v)
		}
	}
}

// fieldsUpsert ends an insert into _fields: a path already counted adds up.
const fieldsUpsert = " ON CONFLICT DO UPDATE SET n = n + excluded.n, kinds = kinds | excluded.kinds"

// insertTallies adds tl to p's catalog's tallies.
func (e *Engine) insertTallies(c *sql.Conn, p *part, tl tallies) error {
	keys := make([]tallyKey, 0, len(tl))
	for k := range tl {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].path < keys[j].path })
	for len(keys) > 0 {
		n := min(len(keys), 500)
		var sb strings.Builder
		args := make([]any, 0, n*6)
		sb.WriteString("INSERT INTO " + p.fieldsRef() + " VALUES ")
		for i, k := range keys[:n] {
			if i > 0 {
				sb.WriteString(", ")
			}
			sb.WriteString("(?, ?, ?, ?, ?, ?)")
			t := tl[k]
			args = append(args, k.day, k.app, k.source, k.path, int64(t.Count), int32(t.Kinds))
		}
		sb.WriteString(fieldsUpsert)
		if err := execOn(c, sb.String(), args...); err != nil {
			return err
		}
		keys = keys[n:]
	}
	return nil
}

// applyFill sets the time of records written without one. It leaves
// _instances alone: the rows of those records keep NULL times and day (an
// untimed group stays outside every focus) until a rebuild.
func (e *Engine) applyFill(f *fill) {
	if len(f.recs) == 0 {
		return
	}
	ids := make([]string, len(f.recs))
	for i, r := range f.recs {
		ids[i] = strconv.Itoa(r.Seq)
	}
	in := strings.Join(ids, ",")
	ns := f.t.UnixNano()
	for _, p := range e.parts {
		if !p.writable {
			continue
		}
		// _ts from the new time, not the column: SET reads the old _time.
		if err := e.exec("UPDATE "+p.ref()+" SET _time = make_timestamp_ns(CAST(? AS BIGINT)), _ts = CAST(timezone('UTC', make_timestamp_ns(CAST(? AS BIGINT))) AS TIMESTAMPTZ) WHERE _id IN ("+in+")", ns, ns); err != nil {
			e.warnOnce("loghorn: DuckDB: " + err.Error())
		}
	}
	e.version.Add(1)
}

// exec runs q on the writer's connection.
func (e *Engine) exec(q string, args ...any) error { return execOn(e.wc, q, args...) }

// execOn runs q on c; an error carries the statement.
func execOn(c *sql.Conn, q string, args ...any) error {
	_, err := c.ExecContext(bg, q, args...)
	if err != nil {
		return fmt.Errorf("%w\n%s", err, q)
	}
	return nil
}
