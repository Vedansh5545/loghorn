package duckstore

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jimbeveridge/loghorn/internal/record"
)

// instancesConfigKey is the _meta key holding the instancesConfig the
// file's _instances was built with.
const instancesConfigKey = "instances_config"

// instancesConfig names what the index's rows mean: "instances 6", then a
// line "<app>=<attr>" per app with a run attribute, sorted. The 6 is bumped
// whenever the index's meaning changes, so every file is rebuilt once.
func instancesConfig(runAttrs map[string]string) string {
	var lines []string
	for app, attr := range runAttrs {
		if attr != "" {
			lines = append(lines, app+"="+attr)
		}
	}
	sort.Strings(lines)
	s := "instances 6"
	for _, l := range lines {
		s += "\n" + l
	}
	return s
}

// stampInstances records, in the open transaction, that catalog's
// _instances was built with the current run attributes.
func (e *Engine) stampInstances(catalog string) error {
	if err := e.exec(metaDDL(catalog)); err != nil {
		return err
	}
	return e.exec("INSERT INTO "+ident(catalog)+".main."+MetaTable+" VALUES (?, ?) ON CONFLICT DO UPDATE SET value = excluded.value",
		instancesConfigKey, instancesConfig(e.ix.runAttrs))
}

// unstampInstances forgets what catalog's _instances was built with, so
// EnsureInstances rebuilds it: for a file whose _instances is missing.
func (e *Engine) unstampInstances(catalog string) error {
	if err := e.exec(metaDDL(catalog)); err != nil {
		return err
	}
	return e.exec("DELETE FROM "+ident(catalog)+".main."+MetaTable+" WHERE key = ?", instancesConfigKey)
}

// instancesStamp is catalog's stamp ("" when it has none).
func (e *Engine) instancesStamp(catalog string) (string, error) {
	var v string
	err := e.wc.QueryRowContext(bg, "SELECT value FROM "+ident(catalog)+".main."+MetaTable+" WHERE key = ?", instancesConfigKey).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

// EnsureInstances rebuilds the database file's _instances from its records
// (and the archives') when it was missing at open (a file from an older
// loghorn) or was built with other run attributes: in one transaction, it
// deletes the rows, inserts the rebuilt ones and stamps the file. It reports
// on progress (nil: silent). A failure leaves the file unstamped, so the
// next open tries again. A memory engine, or one whose file writes failed,
// has nothing to rebuild.
func (e *Engine) EnsureInstances(progress io.Writer) error {
	e.wmu.Lock()
	defer e.wmu.Unlock()
	p := e.dest
	if e.files == nil || e.failed || !p.file {
		return nil
	}
	have, err := e.instancesStamp(p.alias)
	if err != nil {
		return err
	}
	if have == instancesConfig(e.ix.runAttrs) {
		return nil
	}
	src := e.rebuildSource(p)
	var n int64
	if err := e.wc.QueryRowContext(bg, "SELECT count(*) FROM ("+src+")").Scan(&n); err != nil {
		return err
	}
	if progress != nil {
		fmt.Fprintf(progress, "loghorn: indexing runs in %d records…\n", n)
	}
	start := time.Now()
	if err := e.exec("BEGIN TRANSACTION"); err != nil {
		return err
	}
	err = e.exec("DELETE FROM " + p.instancesRef())
	if err == nil {
		err = e.exec("INSERT INTO " + p.instancesRef() + " (" + instanceColumns + ") " + e.rebuildSQL(src))
	}
	if err == nil {
		err = e.stampInstances(p.alias)
	}
	if err == nil {
		err = e.exec("COMMIT")
	}
	if err != nil {
		e.exec("ROLLBACK") // fails harmlessly when DuckDB already aborted it
		return err
	}
	// The rebuild rewrote the pid sessions' keys (and their marks): reload
	// both on demand.
	e.ix.sessions = map[pidKey]pidSession{}
	e.ix.tests = map[procKey]bool{}
	if progress != nil {
		fmt.Fprintf(progress, "loghorn: indexed runs in %v\n", time.Since(start).Round(time.Millisecond))
	}
	return nil
}

// rebuildSource selects the records the file's _instances indexes: its
// records table and the archives (not the memory table, which has its own).
func (e *Engine) rebuildSource(p *part) string {
	return strings.Join(append([]string{"SELECT " + columnList() + " FROM " + p.ref()}, e.archiveSelects("")...), " UNION ALL ")
}

// groupKeySQL is GroupKey in SQL, over expressions for its arguments: app
// is a VARCHAR that is never NULL, day an INTEGER.
func groupKeySQL(app, host, repo, branch, env, service, commit, day string) string {
	nul := func(c string) string { return "coalesce(" + c + ", chr(0))" }
	return "'group:' || md5(concat_ws(chr(31), " + app + ", " + nul(host) + ", " + nul(repo) + ", " + nul(branch) + ", " +
		nul(env) + ", " + nul(service) + ", " + nul(commit) + ", " + nul("CAST("+day+" AS VARCHAR)") + "))"
}

// rebuildSQL selects the _instances rows of the records src selects, the
// same rows the indexer gives when it writes them in _id order (see
// indexer.assign): an aggregate over keyedSQL by (kind, key, env_key). test
// is any of the key's records' stored _test, and test_run testRunOf (NULL
// for a group).
func (e *Engine) rebuildSQL(src string) string {
	first := func(c string) string {
		return "min_by(" + c + ", _id) FILTER (WHERE " + c + " IS NOT NULL)"
	}
	return `SELECT kind, key, ` + first("nullif(app, '')") + `, env_key, ` + first("host") + `, ` + first("repo") + `, ` + first("branch") + `,
	` + first("env") + `, ` + first("service") + `, ` + first(`"commit"`) + `, ` + first("pid") + `, ` + first("run_value") + `,
	` + first("day") + `, min(_time), max(_time), min(_id), max(_id), count(*), bool_or(test), ` + first("test_run") + `
FROM (` + e.keyedSQL(src) + `) GROUP BY kind, key, env_key`
}

// keyedSQL selects one row per record of src with the _instances row it
// belongs to (kind, key) and the facets rebuildSQL aggregates: _id, _time,
// env_key, app, host, repo, branch, env, service, "commit", test (the
// stored _test), pid, run_value, day and test_run. It is keyedOver over
// factsSQL.
func (e *Engine) keyedSQL(src string) string {
	return keyedOver(e.factsSQL(src))
}

// factsSQL selects, for each record of src, the facts keyedOver keys it by,
// one row each and no row beside it: _id, _time, env_key, app, inst, pid,
// service, env, test (the stored _test), host, repo, branch, "commit",
// run_id, run_value and test_run. The promoted columns are
// record.PromotedOf's values, and the other facets are read resource first,
// strings only, as record.Identity reads them. It parses attributes: over
// many wide rows, run it on bounded _id ranges (see idBounds and
// idRanges).
func (e *Engine) factsSQL(src string) string {
	var paths []string
	idx := map[string]int{} // attr -> 1-based index of its resource path in j
	str := func(i int) string {
		j := "j[" + strconv.Itoa(i) + "]"
		return "CASE WHEN json_type(" + j + ") = 'VARCHAR' THEN nullif(" + j + " ->> '$', '') END"
	}
	identity := func(attr string) string {
		i, ok := idx[attr]
		if !ok {
			paths = append(paths, lit(jsonPointer("otel.resource."+attr)), lit(jsonPointer(attr)))
			i = len(paths) - 1
			idx[attr] = i
		}
		return "coalesce(" + str(i) + ", " + str(i+1) + ")"
	}
	host, repo, branch, commit := identity(record.AttrHost), identity(record.AttrRepo), identity(record.AttrBranch), identity(record.AttrCommit)
	runID := identity(record.RunIDField)
	testRuns := make([]string, len(testRunAttrs))
	for i, a := range testRunAttrs {
		testRuns[i] = identity(a)
	}
	testRun := "coalesce(" + strings.Join(testRuns, ", ") + ")"
	apps := make([]string, 0, len(e.ix.runAttrs))
	for app, attr := range e.ix.runAttrs {
		if attr != "" {
			apps = append(apps, app)
		}
	}
	sort.Strings(apps)
	runValue := "CAST(NULL AS VARCHAR)"
	if len(apps) > 0 {
		var b strings.Builder
		b.WriteString("CASE app")
		for _, app := range apps {
			b.WriteString(" WHEN " + lit(app) + " THEN " + identity(e.ix.runAttrs[app]))
		}
		b.WriteString(" END")
		runValue = b.String()
	}
	return `WITH r AS (
	SELECT _id, _time, _env AS env_key, coalesce(_app_key, '') AS app, "service.instance.id" AS inst, "process.pid" AS pid,
		"service.name" AS service, "deployment.environment.name" AS env,
		json_extract(attributes, [` + strings.Join(paths, ", ") + `]) AS j,
		_test AS test
	FROM (` + src + `)
)
SELECT _id, _time, env_key, app, inst, pid, service, env, test, ` + host + ` AS host, ` + repo + ` AS repo, ` + branch + ` AS branch,
	` + commit + ` AS "commit", ` + runID + ` AS run_id, ` + runValue + ` AS run_value, ` + testRun + ` AS test_run
FROM r`
}

// keyedOver is keyedSQL over facts, factsSQL's rows. One limit: a pid's
// records are ordered by _time (untimed last), where the live indexer takes
// them in arrival order, so untimed or out-of-order pid records can split
// into sessions differently.
func keyedOver(facts string) string {
	groupKey := groupKeySQL("app", "host", "repo", "branch", "env", "service", `"commit"`, "day")
	pidWin := "PARTITION BY app, host, service, pid"
	facets := "_id, _time, env_key, app, host, repo, branch, env, service, \"commit\", test"
	return `WITH f AS (
	` + facts + `
), k AS (
	SELECT *, CASE WHEN inst IS NOT NULL THEN '` + record.IndexInstance + `' WHEN pid IS NOT NULL THEN '` + record.IndexPid + `'
		WHEN run_id IS NOT NULL THEN '` + record.IndexLaunch + `' ELSE '` + record.IndexGroup + `' END AS kind
	FROM f
), g AS (
	SELECT *, CASE WHEN kind = '` + record.IndexGroup + `' AND _time IS NOT NULL
		THEN CAST(CAST(_time AS DATE) - DATE '1970-01-01' AS INTEGER) END AS day
	FROM k WHERE kind <> '` + record.IndexPid + `'
), starts AS (
	SELECT *, CASE WHEN lag(_id) OVER w IS NULL
		OR epoch_ns(_time) - epoch_ns(lag(_time) OVER w) > ` + strconv.FormatInt(PidGap.Nanoseconds(), 10) + ` THEN 1 ELSE 0 END AS start
	FROM k WHERE kind = '` + record.IndexPid + `'
	WINDOW w AS (` + pidWin + ` ORDER BY _time ASC NULLS LAST, _id)
), sessions AS (
	SELECT *, sum(start) OVER (` + pidWin + ` ORDER BY _time ASC NULLS LAST, _id ROWS UNBOUNDED PRECEDING) AS sess
	FROM starts
), keyed AS (
	SELECT kind, CASE kind WHEN '` + record.IndexInstance + `' THEN inst WHEN '` + record.IndexLaunch + `' THEN 'launch:' || run_id || chr(31) || app || chr(31) || coalesce(service, '')
		ELSE ` + groupKey + ` END AS key,
		` + facets + `, CAST(NULL AS BIGINT) AS pid,
		CASE WHEN kind <> '` + record.IndexGroup + `' THEN run_value END AS run_value, day,
		CASE WHEN kind <> '` + record.IndexGroup + `' THEN test_run END AS test_run
	FROM g
	UNION ALL
	SELECT kind, 'pid:' || coalesce(host, '') || ':' || coalesce(service, '') || ':' || CAST(pid AS VARCHAR) || ':'
		|| CAST(min(_id) OVER (` + pidWin + `, sess) AS VARCHAR) AS key,
		` + facets + `, pid, run_value, CAST(NULL AS INTEGER) AS day, test_run
	FROM sessions
)
SELECT * FROM keyed`
}
