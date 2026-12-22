package duckstore

import (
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
)

// write stores one batch, logs and spans alike, with its tallies in one
// transaction. When the batch fails, memory tells the cause apart: if memory
// takes it, the file is at fault and the rest of the session goes to memory;
// if memory refuses it too, the batch is stored row by row and only the
// refused records are skipped (and lost), unless writeRows
// finds DuckDB itself failing.
func (e *Engine) write(batch []record.Record) {
	defer e.archiveAtMidnight(batch)
	p := e.dest
	if err := e.writeTx(p, batch); err != nil {
		if p.file {
			if e.writeTx(e.mem, batch) == nil {
				e.fileFailed(err)
				err = nil
			}
		}
		if err != nil {
			e.writeRows(p, batch, err)
		}
	}
	e.ownerOnly()
	e.version.Add(1)
}

// writeRows stores batch one record at a time, skipping the records p
// refuses. batchErr is why the whole batch failed. A bad record refuses the
// batch with its own error, so one record failing that way proves nothing;
// when the first two records (or the only one) each fail with batchErr, the
// fault isn't in the data (DuckDB itself is failing), so the rest isn't
// tried. Those records are counted as skipped for closeFiles' tally; a
// record refused for its own data is not (its own warning says it is lost).
// Each distinct error is warned about once, and the warning says later
// skips for it go unreported.
func (e *Engine) writeRows(p *part, batch []record.Record, batchErr error) {
	skipped := 0
	var first error
	headSame := false // the first record failed with batchErr
	for i, r := range batch {
		err := e.writeTx(p, []record.Record{r})
		if err == nil {
			continue
		}
		same := err.Error() == batchErr.Error()
		if i == 0 {
			headSame = same
		}
		if headSame && same && (i == 1 || len(batch) == 1) {
			e.mu.Lock()
			e.skipped += len(batch)
			e.mu.Unlock()
			e.warnKeyed("skip:"+firstLine(err), fmt.Sprintf("loghorn: DuckDB skipped %d record(s): it could not store them (%v); they are lost, and later records it fails this way are skipped without another warning", len(batch), firstLine(err)))
			return
		}
		skipped++
		if first == nil {
			first = err
		}
	}
	if skipped > 0 {
		e.warnKeyed("skip:"+firstLine(first), fmt.Sprintf("loghorn: DuckDB skipped %d record(s) it could not store (%v); they are lost, and later records refused this way are skipped without another warning", skipped, firstLine(first)))
	}
}

// writeTx appends recs to p and adds their tallies and _instances rows, and
// relabels the earlier rows of the processes the batch made a test, all or
// nothing. The indexer's pid sessions and marks move only once the batch
// commits.
func (e *Engine) writeTx(p *part, recs []record.Record) error {
	b, commit := e.ix.assign(recs)
	if p.file && e.failWrites {
		return errors.New("write refused (test)")
	}
	if e.rejectRow != nil {
		for _, r := range recs {
			if e.rejectRow(r) {
				return errors.New("row refused (test)")
			}
		}
	}
	if err := e.exec("BEGIN TRANSACTION"); err != nil {
		return err
	}
	err := e.appendRows(p, recs, b.test)
	if err == nil {
		err = e.saveTallies(p, recs)
	}
	if err == nil {
		err = e.saveInstances(p, b.rows)
	}
	if err == nil {
		err = e.relabel(p, b.marked)
	}
	if err == nil {
		if err = e.exec("COMMIT"); err == nil {
			commit()
			return nil
		}
	}
	e.exec("ROLLBACK") // fails harmlessly when DuckDB already aborted it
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
// the record was first built.
func (e *Engine) rebuild(source string, raw []byte) (record.Record, bool) {
	if source == record.SourceOtel {
		return record.NormalizeSpan(raw)
	}
	return record.Normalize(e.parser.ParseLine(raw), e.in)
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// minTime and maxTime bound what _time (TIMESTAMP_NS) can hold. A time
// outside them is stored as NULL, as a missing time is; _raw keeps it.
// DuckDB reads ±math.MaxInt64 ns as ±infinity, whose cast is an infinite
// _ts that no finite tsMicros matches, so neither counts as a time.
var (
	minTime = time.Unix(0, math.MinInt64+2).UTC()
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
	sev, _ := r.Fields["severity"].(string)
	var parent, msg, dur any
	if src == record.SourceOtel {
		tid, sid = record.SpanIDs(r.Fields)
		p, _ := r.Fields["parent_span_id"].(string)
		parent = nullStr(record.NormalizeSpanID(p))
		n, _ := r.Fields["name"].(string)
		msg = nullStr(n)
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
	}
	raw := r.Raw
	if raw == nil {
		raw = []byte{}
	}
	return []driver.Value{int64(r.Seq), tm, r.TimeInherited, src, r.AppKey,
		nullStr(pr.ServiceName), nullStr(pr.ServiceNamespace), nullStr(pr.ServiceInstanceID),
		nullStr(pr.DeploymentEnvironmentName), pid, nullStr(pr.OtelScopeName),
		nullStr(tid), nullStr(sid), parent, nullStr(pr.SpanKind),
		nullStr(sev), msg, dur, json.RawMessage(attributes(r.Fields)), raw, ts,
		nullStr(pr.VCSRepositoryURLFull), nullStr(pr.VCSRefHeadName), envOf(r), test}
}

func (e *Engine) appendRows(p *part, recs []record.Record, test []bool) error {
	return e.appendTo(p.alias, recordsTable, recs, test)
}

// appendTo appends recs to table (with the records columns) in catalog, on
// the writer's connection, so inside its open transaction. test[i] is
// recs[i]'s _test; with test nil, each record's own mark (isTestMark).
func (e *Engine) appendTo(catalog, table string, recs []record.Record, test []bool) error {
	return e.wc.Raw(func(dc any) error {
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
func (e *Engine) saveTallies(p *part, recs []record.Record) error {
	tl := tallies{}
	tl.add(recs)
	return e.insertTallies(p, tl)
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

// insertTallies adds tl to p's catalog's tallies.
func (e *Engine) insertTallies(p *part, tl tallies) error {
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
		sb.WriteString(" ON CONFLICT DO UPDATE SET n = n + excluded.n, kinds = kinds | excluded.kinds")
		if err := e.exec(sb.String(), args...); err != nil {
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

func (e *Engine) exec(q string, args ...any) error {
	_, err := e.wc.ExecContext(bg, q, args...)
	if err != nil {
		return fmt.Errorf("%w\n%s", err, q)
	}
	return nil
}
