package duckstore

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jimbeveridge/loghorn/internal/record"
)

// Replaced names the earlier copies of GitHub jobs and artifacts that a newer
// import stored again (import -replace, or an artifact found cut off), for
// RemoveReplaced.
type Replaced struct {
	JobIDs      []string // the jobs' IDs (gh.job_id), for their log records
	JobSpans    []string // the jobs' span IDs, for those spans and their steps
	Roots       []string // run root span IDs; their other jobs' spans stay
	ArtifactIDs []string // the artifacts' IDs (ArtifactResourceKey), for their logs and spans
	Before      int64    // the newer copies' first _id: only rows below it go
}

// ArtifactIDKey is a GitHub artifact's ID. The importer sets it on the
// resource, over what the file says, so only ArtifactResourceKey, its stored
// name there, can be trusted.
const (
	ArtifactIDKey       = "gh.artifact_id"
	ArtifactResourceKey = "otel.resource." + ArtifactIDKey
)

// The importer's own log records around each source's: their scope
// (capture.ImportScope) and event.name, and the attribute of a finish record
// that lists the loghorn.run.ids it stored.
const (
	ImportScope    = "loghorn.import"
	ImportStarted  = "loghorn.import.started"
	ImportFinished = "loghorn.import.finished"
	ImportRunIDs   = "loghorn.import.run_ids"
)

// HoldsJobSQL is whether a row's attributes hold a job's ID, whatever its
// value: an object's members are stored as keys of their own (gh.job_id.x).
// Such a row is a job's log line, so it is never an import record.
const HoldsJobSQL = `coalesce(len(list_filter(json_keys(attributes), lambda k: k IN ('gh.job_id', 'otel.resource.gh.job_id') OR starts_with(k, 'gh.job_id.') OR starts_with(k, 'otel.resource.gh.job_id.'))) > 0, false)`

// HoldsRunSQL is whether a row's attributes hold a loghorn.run.id, whatever
// its value, as HoldsJobSQL reads a job's ID. Every line of an import does:
// serve adds the import's own where a line has none. The spans an importer
// makes of a GitHub run don't.
const HoldsRunSQL = `coalesce(len(list_filter(json_keys(attributes), lambda k: k = '` + record.RunIDField + `' OR starts_with(k, '` + record.RunIDField + `.'))) > 0, false)`

// The writer connection's temporary tables of one removal: the ids to
// remove, the import records of the artifacts to remove, and what the removed
// rows added to _fields and _instances.
const (
	goneIDs    = "temp.main.gone_ids"
	goneMarks  = "temp.main.gone_marks"
	goneFields = "temp.main.gone_fields"
	goneInst   = "temp.main.gone_instances"
)

// RemoveReplaced deletes the stored test records r names and returns how
// many. The newer copy is stored first, so a crash or a failure anywhere
// leaves a record stored twice, never not at all; calling it again finishes
// (but what a crash leaves of a cut-off artifact copy that crossed midnight,
// once its start record is gone, stays until its day expires).
//
//  1. Publishes the import sink's parts, so that every import row is in an
//     archive (again when another import wrote meanwhile).
//  2. Under wmu: finds the rows, and what they added to the tallies and the
//     instance index. The index loses its stamp until step 4, so a crash
//     before then has the next open rebuild it.
//  3. Replaces each archive holding such rows with one that doesn't
//     (rewriteWithout), and deletes the ones still in a table.
//  4. Subtracts what the rows had added, and stamps the index again. An
//     index row that other records share keeps its time bounds. The index
//     stays unstamped, for the next open to rebuild, when it wasn't
//     current before (an earlier removal failed after step 2 and its rows were
//     never subtracted, or a rebuild for a new config failed) or a pid's rows
//     don't tell which session they were in.
//
// _fields has no rebuild: after a crash or failure in step 3 its counts (the
// field picker's) stay too high until the days expire.
//
// It holds the writer while it rewrites, as a merge does.
func (e *Engine) RemoveReplaced(r Replaced) (int64, error) {
	if e.files == nil {
		return 0, errors.New("duckdb: replacing needs the database file")
	}
	if r.Before <= 0 || len(r.JobIDs)+len(r.JobSpans)+len(r.Roots)+len(r.ArtifactIDs) == 0 {
		return 0, nil
	}
	if err := e.lockPublished(); err != nil {
		return 0, err
	}
	defer e.wmu.Unlock()
	if e.failed || !e.dest.file {
		return 0, errors.New("duckdb: the database file failed this run; not replacing")
	}
	defer func() {
		for _, t := range []string{goneIDs, goneMarks, goneFields, goneInst} {
			e.exec("DROP TABLE IF EXISTS " + t)
		}
	}()
	n, err := e.findReplaced(r)
	if err != nil || n == 0 {
		return 0, err
	}
	stamp, err := e.instancesStamp(e.dest.alias)
	if err != nil {
		return 0, err
	}
	if err := e.unstampInstances(e.dest.alias); err != nil {
		return 0, err
	}
	if err := e.rewriteWithout(); err != nil {
		return 0, err
	}
	return n, e.forgetGone(stamp == instancesConfig(e.ix.runAttrs))
}

// lockPublished publishes the import parts and takes wmu with none attached:
// a part's rows are in the views but in no archive, so a removal would count
// them gone and leave them. A part is attached only under wmu, so none
// appears while the caller holds it. An import that keeps writing gives up
// after a few tries.
func (e *Engine) lockPublished() error {
	for range 10 {
		if err := e.publishPending(); err != nil {
			return err
		}
		e.wmu.Lock()
		if !slices.ContainsFunc(e.parts, func(p *part) bool { return p.imported }) {
			return nil
		}
		e.wmu.Unlock()
	}
	return errors.New("another import is running")
}

// publishPending publishes every import part written so far, and waits for
// it. It takes the sink's mutex, so call it holding no engine lock.
func (e *Engine) publishPending() error {
	e.impMu.Lock()
	k := e.imp
	e.impMu.Unlock()
	if k == nil {
		return nil
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.rotate()
	k.kick()
	for {
		switch {
		case k.closed:
			return errStopping
		case len(k.pending) == 0 && !k.publishing:
			return nil
		case !k.publishing:
			return errors.New("duckdb: an import could not be published; not replacing")
		}
		k.mu.Unlock()
		time.Sleep(10 * time.Millisecond)
		k.mu.Lock()
	}
}

// findReplaced fills the temporary tables for r and returns how many rows
// they name. The spans are found by their IDs. The log records are found by
// their job's ID, which only attributes holds: that read is kept to the days
// the spans arrived on and their neighbours (a request can cross midnight),
// and the newer copy's day (an import cut off before its spans), in bounded
// _id ranges. Lines of an import cut off on any other day stay: finding them
// would parse every day's attributes. A row that holds an artifact's ID is
// never a job's, though it names the job's ID or span: the artifact may not
// be stored again. (A job's line that forges the key stays, stored twice.)
// The artifacts' own rows are findArtifacts'. With wmu held.
func (e *Engine) findReplaced(r Replaced) (int64, error) {
	tests := recordsView(true)
	before := " AND _id < " + strconv.FormatInt(r.Before, 10)
	for _, q := range []string{
		"CREATE OR REPLACE TEMP TABLE gone_ids (_id BIGINT)",
		"CREATE OR REPLACE TEMP TABLE gone_fields (day INTEGER, app_key VARCHAR, source VARCHAR, path VARCHAR, n BIGINT)",
		"CREATE OR REPLACE TEMP TABLE gone_instances (kind VARCHAR, key VARCHAR, env_key VARCHAR, app VARCHAR, host VARCHAR, service VARCHAR, pid BIGINT, first_id BIGINT, last_id BIGINT, n BIGINT)",
		"INSERT INTO " + goneIDs + " SELECT DISTINCT _id FROM " + tests + " WHERE _source = 'otel'" + before +
			" AND (span_id IN " + litList(slices.Concat(r.JobSpans, r.Roots)) + " OR parent_span_id IN " + litList(r.JobSpans) + ")",
	} {
		if err := e.exec(q); err != nil {
			return 0, err
		}
	}
	rows, n, err := e.goneRows()
	if err != nil {
		return 0, err
	}
	if n > 0 {
		if err := e.eachRange(rows, func(src string) error {
			return e.exec("DELETE FROM " + goneIDs + " WHERE _id IN (SELECT _id FROM (" + src + ") WHERE " + hasKey(ArtifactResourceKey) + ")")
		}); err != nil {
			return 0, err
		}
	}
	days, err := e.goneDays()
	if err != nil {
		return 0, err
	}
	near := map[int]bool{dayOf(int(r.Before)): true}
	for _, d := range days {
		near[d-1], near[d], near[d+1] = true, true, true
	}
	var ranges []string
	for d := range near {
		ranges = append(ranges, fmt.Sprintf("(_id >= %d AND _id < %d)", int64(d)<<32, int64(d+1)<<32))
	}
	logs := "SELECT * FROM " + tests + " WHERE _source = 'log'" + before + " AND (" + strings.Join(ranges, " OR ") + ")"
	if len(r.JobIDs) > 0 {
		if err := e.eachRange(logs, func(src string) error {
			return e.exec("INSERT INTO " + goneIDs + " SELECT DISTINCT _id FROM (" + src + ") WHERE attributes ->> " + lit(jsonPointer("gh.job_id")) + " IN " + litList(r.JobIDs) + " AND NOT " + hasKey(ArtifactResourceKey))
		}); err != nil {
			return 0, err
		}
	}
	if err := e.findArtifacts(r); err != nil {
		return 0, err
	}
	if rows, n, err = e.goneRows(); err != nil || n == 0 {
		return 0, err
	}
	return n, e.eachRange(rows, func(src string) error {
		if err := e.exec("INSERT INTO " + goneFields + " SELECT day, app_key, source, path, count(*) FROM (SELECT _id >> 32 AS day, coalesce(_app_key, '') AS app_key, _source AS source, unnest(json_keys(attributes)) AS path FROM (" +
			src + ")) GROUP BY ALL"); err != nil {
			return err
		}
		return e.exec("INSERT INTO " + goneInst + " SELECT kind, key, env_key, app, host, service, pid, min(_id), max(_id), count(*) FROM (" + e.keyedSQL(src) + ") GROUP BY ALL")
	})
}

// litList is ids as the right side of an IN; no ids match nothing.
func litList(ids []string) string {
	q := make([]string, len(ids))
	for i, id := range ids {
		q[i] = lit(id)
	}
	return "(" + strings.Join(append(q, "NULL"), ", ") + ")"
}

// hasKey is whether a row's attributes hold key, whatever its value.
func hasKey(key string) string {
	return "json_exists(attributes, " + lit(jsonPointer(key)) + ")"
}

// goneRows is the query of the test rows goneIDs names, and how many ids it
// holds.
func (e *Engine) goneRows() (string, int64, error) {
	var n, lo, hi int64
	if err := e.wc.QueryRowContext(bg, "SELECT count(*), coalesce(min(_id), 0), coalesce(max(_id), 0) FROM "+goneIDs).Scan(&n, &lo, &hi); err != nil {
		return "", 0, err
	}
	return fmt.Sprintf("SELECT %s FROM %s WHERE _id BETWEEN %d AND %d AND _id IN (SELECT _id FROM %s)", columnList(), recordsView(true), lo, hi, goneIDs), n, nil
}

// findArtifacts adds the logs and spans of r's artifacts to goneIDs. Only
// attributes holds an artifact's ID, so that read is kept to the _id ranges
// of its copies, which the importer's own records tell (artifactRanges). A
// job's log line in such a range that claims the artifact's ID goes too: it can
// name no record but itself.
func (e *Engine) findArtifacts(r Replaced) error {
	if len(r.ArtifactIDs) == 0 {
		return nil
	}
	ranges, err := e.artifactRanges(r)
	if err != nil {
		return err
	}
	for _, x := range ranges {
		rows := fmt.Sprintf("SELECT _id, attributes FROM %s WHERE _id >= %d AND _id <= %d", recordsView(true), x[0], min(x[1], r.Before-1))
		if err := e.eachRange(rows, func(src string) error {
			return e.exec("INSERT INTO " + goneIDs + " SELECT _id FROM (" + src + ") WHERE attributes ->> " + lit(jsonPointer(ArtifactResourceKey)) +
				" IN " + litList(r.ArtifactIDs) + " AND _id NOT IN (SELECT _id FROM " + goneIDs + ")")
		}); err != nil {
			return err
		}
	}
	return nil
}

// artifactRanges are the _id ranges (both ends included, in order, none
// overlapping) of the stored copies of r's artifacts below Before. A copy
// runs from its start record to its finish record, when that is the
// artifact's next import record; a copy cut off runs to the end of the day
// after its start (a request can cross midnight). A finish record without a
// start is what a removal that crashed left of a copy: it runs from the start
// of the day before. A record that holds a job's ID, whatever its value, is a
// job's log line, not the importer's, and counts for nothing.
func (e *Engine) artifactRanges(r Replaced) ([][2]int64, error) {
	if err := e.exec("CREATE OR REPLACE TEMP TABLE gone_marks (_id BIGINT, artifact VARCHAR, event VARCHAR)"); err != nil {
		return nil, err
	}
	marks := "SELECT _id, attributes FROM " + recordsView(true) + ` WHERE _source = 'log' AND "otel.scope.name" = ` + lit(ImportScope) +
		" AND _id < " + strconv.FormatInt(r.Before, 10)
	if err := e.eachRange(marks, func(src string) error {
		return e.exec("INSERT INTO " + goneMarks + " SELECT * FROM (SELECT _id, attributes ->> " + lit(jsonPointer(ArtifactResourceKey)) +
			" AS artifact, attributes ->> " + lit(jsonPointer("event.name")) + " AS event FROM (" + src + ") WHERE NOT " + HoldsJobSQL + ") WHERE artifact IN " + litList(r.ArtifactIDs) +
			" AND event IN " + litList([]string{ImportStarted, ImportFinished}))
	}); err != nil {
		return nil, err
	}
	const day = "4294967296" // _id is day<<32 + n
	rows, err := e.wc.QueryContext(bg, "SELECT CASE WHEN start THEN _id ELSE ((_id >> 32) - 1) * "+day+" END AS lo,"+
		" CASE WHEN NOT start THEN _id WHEN NOT next_start THEN next_id ELSE ((_id >> 32) + 2) * "+day+" - 1 END AS hi"+
		" FROM (SELECT _id, start, lag(start) OVER w AS prev_start, lead(start) OVER w AS next_start, lead(_id) OVER w AS next_id"+
		" FROM (SELECT _id, artifact, event = "+lit(ImportStarted)+" AS start FROM "+goneMarks+") WINDOW w AS (PARTITION BY artifact ORDER BY _id))"+
		" WHERE start OR prev_start IS NOT TRUE ORDER BY lo, hi")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out [][2]int64
	for rows.Next() {
		var x [2]int64
		if err := rows.Scan(&x[0], &x[1]); err != nil {
			return nil, err
		}
		if n := len(out); n > 0 && x[0] <= out[n-1][1] {
			out[n-1][1] = max(out[n-1][1], x[1])
			continue
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// eachRange runs f over src in _id ranges small enough to parse attributes
// in (jsonBatch rows).
func (e *Engine) eachRange(src string, f func(src string) error) error {
	n, err := e.jsonBatch(src)
	if err != nil {
		return err
	}
	bounds, err := e.idBounds(src, n)
	if err != nil {
		return err
	}
	for _, in := range idRanges(bounds) {
		if err := f("SELECT * FROM (" + src + ") WHERE " + in); err != nil {
			return err
		}
	}
	return nil
}

// goneDays are the arrival days of the rows to remove, in order.
func (e *Engine) goneDays() ([]int, error) {
	rows, err := e.wc.QueryContext(bg, "SELECT DISTINCT _id >> 32 AS d FROM "+goneIDs+" ORDER BY d")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var days []int
	for rows.Next() {
		var d int
		if err := rows.Scan(&d); err != nil {
			return nil, err
		}
		days = append(days, d)
	}
	return days, rows.Err()
}

// rewriteWithout replaces the archives that hold rows of goneIDs with ones
// that don't, one commit per group, and deletes the rows still in a table.
// markSuperseded tells replaced files from names alone, so a group is what
// the new names supersede: for a merged file, every current file of its tag
// overlapping it (as mergeGroups has it); for a single-day file, all the
// day's single-day files, app and test (as archiveDay has it). Hot rows of
// the day stay hot. With wmu held, schemaMu not held.
func (e *Engine) rewriteWithout() error {
	days, err := e.goneDays()
	if err != nil {
		return err
	}
	var hits []archiveFile
	for _, f := range e.arch.files {
		if f.superseded || f.tag == tagApp || !slices.ContainsFunc(days, func(d int) bool { return f.first <= d && d <= f.last }) {
			continue
		}
		var n int64
		if err := e.wc.QueryRowContext(bg, "SELECT count(*) FROM read_parquet("+lit(f.path)+") WHERE _id IN (SELECT _id FROM "+goneIDs+")").Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			hits = append(hits, f)
		}
	}
	// Merged files first: a group may take in a single-day file.
	slices.SortStableFunc(hits, func(a, b archiveFile) int { return (b.last - b.first) - (a.last - a.first) })
	for _, h := range hits {
		if !slices.ContainsFunc(e.arch.files, func(f archiveFile) bool { return f.path == h.path }) {
			continue // replaced with an earlier hit
		}
		first, last, merged := h.first, h.last, h.first < h.last
		if merged && h.tag == "" {
			return fmt.Errorf("duckdb: %s holds app and test records; not replacing", h.path)
		}
		var group []archiveFile
		for grown := true; grown; {
			grown, group = false, nil
			for _, f := range e.arch.files {
				if f.superseded || (merged && (f.tag != h.tag || f.last < first || last < f.first)) || (!merged && (f.first != first || f.last != first)) {
					continue
				}
				group = append(group, f)
				if f.first < first || f.last > last {
					first, last, grown = min(first, f.first), max(last, f.last), true
				}
			}
		}
		paths := make([]string, len(group))
		for i, f := range group {
			paths[i] = f.path
		}
		src := archiveSelect(paths) + " WHERE _id NOT IN (SELECT _id FROM " + goneIDs + ")"
		gen := e.nextGen()
		var out []newFile
		for _, test := range []bool{false, true} {
			cond := appRowCond
			if test {
				cond = testRowCond
			}
			var n int64
			if err := e.wc.QueryRowContext(bg, "SELECT count(*) FROM ("+src+") WHERE "+cond).Scan(&n); err != nil {
				return err
			}
			if n > 0 {
				out = append(out, newFile{name: archiveName(first, last, tagOf(test), gen), src: "SELECT * FROM (" + src + ") WHERE " + cond})
			}
		}
		if err := e.commit(out, append(group, e.wouldReturn(group, out)...), 0, 0); err != nil {
			return err
		}
	}
	e.schemaMu.Lock()
	defer e.schemaMu.Unlock()
	for _, p := range e.parts {
		if !p.imported {
			if err := e.exec("DELETE FROM " + p.ref() + " WHERE _id IN (SELECT _id FROM " + goneIDs + ")"); err != nil {
				return err
			}
		}
	}
	e.version.Add(1)
	return e.rebuildViews()
}

// wouldReturn are the superseded archives that would be read again once group
// is replaced with out: when nothing is left of a group, no new name
// supersedes them.
func (e *Engine) wouldReturn(group []archiveFile, out []newFile) []archiveFile {
	after := slices.DeleteFunc(slices.Clone(e.arch.files), func(f archiveFile) bool { return slices.Contains(group, f) })
	was := map[string]bool{}
	for _, f := range after {
		was[f.path] = f.superseded
	}
	for _, o := range out {
		var f archiveFile
		f.first, f.last, f.tag, _, f.gen, _, _ = parseArchiveName(o.name)
		after = append(after, f)
	}
	markSuperseded(after)
	return slices.DeleteFunc(after, func(f archiveFile) bool { return f.superseded || !was[f.path] })
}

// forgetGone subtracts what the removed rows had added to the database
// file's _fields and _instances, in one transaction with the index's stamp.
// A pid session's key holds its first record's id, which the removed rows
// alone don't tell: it is found by its process and id range. When not
// exactly one session fits (a rebuild splits sessions by time, so their id
// ranges can overlap), it is left as it is and the index gets no stamp, nor
// without stamp. With wmu held.
func (e *Engine) forgetGone(stamp bool) error {
	e.schemaMu.Lock()
	defer e.schemaMu.Unlock()
	fields, inst := e.dest.fieldsRef(), e.dest.instancesRef()
	fits := "SELECT x.kind, x.key, x.env_key, p.n, count(x.key) OVER (PARTITION BY p.id) AS fit FROM (SELECT *, row_number() OVER () AS id FROM " + goneInst +
		" WHERE kind = 'pid') p LEFT JOIN " + inst + " x ON x.kind = 'pid' AND x.pid = p.pid AND x.env_key = p.env_key AND coalesce(x.app_key, '') = p.app" +
		" AND x.host IS NOT DISTINCT FROM p.host AND x.service IS NOT DISTINCT FROM p.service AND x.first_id <= p.first_id AND p.last_id <= x.last_id"
	var unclear int64
	if err := e.wc.QueryRowContext(bg, "SELECT count(*) FROM ("+fits+") WHERE fit <> 1").Scan(&unclear); err != nil {
		return err
	}
	if err := e.exec("BEGIN TRANSACTION"); err != nil {
		return err
	}
	var err error
	for _, q := range []string{
		"UPDATE " + fields + " AS f SET n = f.n - g.n FROM (SELECT day, app_key, source, path, sum(n) AS n FROM " + goneFields +
			" GROUP BY ALL) g WHERE f.day = g.day AND f.app_key = g.app_key AND f.source = g.source AND f.path = g.path",
		"DELETE FROM " + fields + " WHERE n <= 0",
		"UPDATE " + inst + " AS i SET n = i.n - g.n FROM (SELECT kind, key, env_key, sum(n) AS n FROM " + goneInst +
			" WHERE kind <> 'pid' GROUP BY ALL) g WHERE i.kind = g.kind AND i.key = g.key AND i.env_key = g.env_key",
		"UPDATE " + inst + " AS i SET n = i.n - g.n FROM (SELECT kind, key, env_key, sum(n) AS n FROM (" + fits + ") WHERE fit = 1" +
			" GROUP BY ALL) g WHERE i.kind = g.kind AND i.key = g.key AND i.env_key = g.env_key",
		"DELETE FROM " + inst + " WHERE n <= 0",
	} {
		if err = e.exec(q); err != nil {
			break
		}
	}
	if err == nil && stamp && unclear == 0 {
		err = e.stampInstances(e.dest.alias)
	}
	if err == nil {
		err = e.exec("COMMIT")
	}
	if err != nil {
		e.exec("ROLLBACK")
		return err
	}
	// The writer's caches may name a removed session: read them again.
	e.ix.sessions = map[pidKey]pidSession{}
	e.ix.tests = map[procKey]bool{}
	e.version.Add(1)
	return nil
}
