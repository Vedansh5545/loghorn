package duckstore

import (
	"crypto/md5"
	"database/sql"
	"encoding/hex"
	"errors"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jimbeveridge/loghorn/internal/record"
)

// PidGap is how long a process.pid may be silent and still be the same
// process: a record of the pid more than PidGap after the session's last
// record starts a new session (the pid was reused).
const PidGap = 30 * time.Minute

// instancesDDL is the instance index: one row per service.instance.id, pid
// session, launch (loghorn.run.id) and per-day group of records with no
// identity, with its bounds, count and identity facets, and test: whether
// the process is a test (any of its records' _test; isTestMark), and test_run: its
// test run's id (testRunOf; NULL for a group). "commit" is a SQL keyword,
// so it is always quoted.
//
// env_key (the records' _env; envOf) is part of the key: a process
// whose records split between environments has one row per environment, each
// with its own bounds and count.
//
// A new column goes in five places that must agree: this DDL,
// instanceColumns (the tests' ixRows scans it), allInstancesView's merge,
// saveInstances' upsert and placeholders, and rebuildSQL's final SELECT.
// Then bump instancesConfig, so existing files rebuild their index.
func instancesDDL(ref string) string {
	return "CREATE TABLE IF NOT EXISTS " + ref + ` (kind VARCHAR, key VARCHAR, app_key VARCHAR, env_key VARCHAR NOT NULL, host VARCHAR, repo VARCHAR, branch VARCHAR, env VARCHAR, service VARCHAR, "commit" VARCHAR, pid BIGINT, run_value VARCHAR, day INTEGER, first_time TIMESTAMP_NS, last_time TIMESTAMP_NS, first_id BIGINT, last_id BIGINT, n BIGINT, test BOOLEAN DEFAULT false, test_run VARCHAR, PRIMARY KEY (kind, key, env_key))`
}

// testRunAttrs are the attributes that name a test run, in precedence
// order: a CI pipeline run, OTel's test.run.id, the test.run_id spelling,
// then a loghorn run's launch id.
var testRunAttrs = []string{"cicd.pipeline.run.id", "test.run.id", "test.run_id", record.RunIDField}

// testRunOf is the first of testRunAttrs a record's fields give (each read
// resource first, strings only, as record.Identity reads them); "" for
// none. rebuildSQL's test_run is the same rule.
func testRunOf(fields map[string]any) string {
	for _, a := range testRunAttrs {
		if v := record.Identity(fields, a); v != "" {
			return v
		}
	}
	return ""
}

// instanceColumns are _instances' columns in table order.
const instanceColumns = `kind, key, app_key, env_key, host, repo, branch, env, service, "commit", pid, run_value, day, first_time, last_time, first_id, last_id, n, test, test_run`

// allInstancesView merges the parts' rows of one (kind, key, env_key): bounds are
// min and max, n a sum, test an OR, and every other column (test_run
// last) the first non-NULL value in first_id order.
func allInstancesView(refs []string) string {
	sel := make([]string, len(refs))
	for i, r := range refs {
		sel[i] = "SELECT " + instanceColumns + " FROM " + r
	}
	first := func(c string) string {
		return "min_by(" + c + ", first_id) FILTER (WHERE " + c + " IS NOT NULL) AS " + c
	}
	cols := []string{"kind", "key", "env_key"}
	for _, c := range []string{"app_key", "host", "repo", "branch", "env", "service", `"commit"`, "pid", "run_value", "day"} {
		cols = append(cols, first(c))
	}
	cols = append(cols, "min(first_time) AS first_time", "max(last_time) AS last_time",
		"min(first_id) AS first_id", "max(last_id) AS last_id", "sum(n)::BIGINT AS n", "bool_or(test) AS test", first("test_run"))
	return "CREATE OR REPLACE VIEW " + sessionSchema + "all_instances AS SELECT " + strings.Join(cols, ", ") +
		" FROM (" + strings.Join(sel, " UNION ALL ") + ") GROUP BY kind, key, env_key"
}

// GroupKey is the key of the group of records with no identity that have
// these facets on this UTC day: "group:" and the lower-hex md5 of the
// fields joined by "\x1f", a NULL written as "\x00" and day in decimal.
func GroupKey(app string, host, repo, branch, env, service, commit *string, day *int) string {
	parts := []string{app}
	for _, s := range []*string{host, repo, branch, env, service, commit} {
		if s == nil {
			parts = append(parts, "\x00")
		} else {
			parts = append(parts, *s)
		}
	}
	if day == nil {
		parts = append(parts, "\x00")
	} else {
		parts = append(parts, strconv.Itoa(*day))
	}
	sum := md5.Sum([]byte(strings.Join(parts, "\x1f")))
	return "group:" + hex.EncodeToString(sum[:])
}

// instRow is one _instances row, or a batch's part of one. An empty string
// is NULL, as is a zero time.
type instRow struct {
	kind, key, app, envKey                   string
	host, repo, branch, env, service, commit string
	pid                                      *int64
	runValue, testRun                        string
	day                                      *int
	firstTime, lastTime                      time.Time
	firstID, lastID, n                       int64
	test                                     bool
}

// merge adds o, a later record's row of the same key, to x: bounds widen, n
// adds, test ORs, and each facet keeps its first non-NULL value. envKey is
// part of the key, so o has x's.
func (x *instRow) merge(o *instRow) {
	x.n += o.n
	x.test = x.test || o.test
	x.firstID, x.lastID = min(x.firstID, o.firstID), max(x.lastID, o.lastID)
	if !o.firstTime.IsZero() && (x.firstTime.IsZero() || o.firstTime.Before(x.firstTime)) {
		x.firstTime = o.firstTime
	}
	if o.lastTime.After(x.lastTime) {
		x.lastTime = o.lastTime
	}
	for _, f := range []struct {
		dst *string
		src string
	}{
		{&x.app, o.app}, {&x.host, o.host}, {&x.repo, o.repo}, {&x.branch, o.branch},
		{&x.env, o.env}, {&x.service, o.service}, {&x.commit, o.commit}, {&x.runValue, o.runValue},
		{&x.testRun, o.testRun},
	} {
		if *f.dst == "" {
			*f.dst = f.src
		}
	}
	if x.pid == nil {
		x.pid = o.pid
	}
	if x.day == nil {
		x.day = o.day
	}
}

// pidKey names a pid session: a process.pid of one service on one host,
// in one app.
type pidKey struct {
	app, host, service string
	pid                int64
}

// pidSession is a pid's open session: its row's key and its latest time
// (zero when it has none).
type pidSession struct {
	key  string
	last time.Time
}

// indexer assigns records to _instances rows. It is writer state, touched
// only under wmu. sessions holds each pid's open session as committed: it
// changes only after the batch that moved it commits, so a rolled-back
// batch leaves it as it was.
type indexer struct {
	sessions map[pidKey]pidSession
	// runAttrs maps an app to the attribute that names its runs.
	runAttrs map[string]string
	// load finds a pid's latest stored session when the cache has none
	// (after a restart); ok is false when there is none.
	load func(pidKey) (s pidSession, ok bool)
}

func newIndexer(load func(pidKey) (pidSession, bool)) *indexer {
	return &indexer{sessions: map[pidKey]pidSession{}, load: load}
}

// assign aggregates recs, in order, to one row per (kind, key, env_key), without
// changing the session cache. commit applies the batch's pid sessions to
// the cache; call it only once the rows are committed.
func (x *indexer) assign(recs []record.Record) (rows []instRow, commit func()) {
	byKey := map[[3]string]*instRow{}
	var order [][3]string
	open := map[pidKey]pidSession{} // this batch's sessions
	for _, r := range recs {
		row := x.row(r, open)
		k := [3]string{row.kind, row.key, row.envKey}
		if have := byKey[k]; have != nil {
			have.merge(&row)
			continue
		}
		byKey[k] = &row
		order = append(order, k)
	}
	rows = make([]instRow, len(order))
	for i, k := range order {
		rows[i] = *byKey[k]
	}
	return rows, func() {
		for k, s := range open {
			x.sessions[k] = s
		}
	}
}

// row is r's own row: its kind and key, first match wins, and its facets.
func (x *indexer) row(r record.Record, open map[pidKey]pidSession) instRow {
	pr := record.PromotedOf(r)
	row := instRow{
		app:     r.AppKey,
		envKey:  envOf(r),
		host:    record.Identity(r.Fields, record.AttrHost),
		repo:    record.Identity(r.Fields, record.AttrRepo),
		branch:  record.Identity(r.Fields, record.AttrBranch),
		commit:  record.Identity(r.Fields, record.AttrCommit),
		env:     pr.DeploymentEnvironmentName,
		service: pr.ServiceName,
		firstID: int64(r.Seq), lastID: int64(r.Seq), n: 1,
		test:    isTestMark(r),
		testRun: testRunOf(r.Fields),
	}
	timed := TimeFits(r.Time)
	if timed {
		row.firstTime, row.lastTime = r.Time.UTC(), r.Time.UTC()
	}
	if attr := x.runAttrs[r.AppKey]; attr != "" {
		row.runValue = record.Identity(r.Fields, attr)
	}
	switch {
	case pr.ServiceInstanceID != "":
		row.kind, row.key = record.IndexInstance, pr.ServiceInstanceID
	case pr.ProcessPID != nil:
		row.kind, row.pid = record.IndexPid, pr.ProcessPID
		row.key = x.session(pidKey{r.AppKey, row.host, row.service, *pr.ProcessPID}, row.lastTime, r.Seq, open)
	default:
		if id := record.Identity(r.Fields, record.RunIDField); id != "" {
			row.kind, row.key = record.IndexLaunch, record.LaunchKey(id, r.AppKey, pr.ServiceName)
			break
		}
		row.kind, row.runValue, row.testRun = record.IndexGroup, "", ""
		if timed {
			d := floorDay(r.Time)
			row.day = &d
		}
		row.key = GroupKey(row.app, strp(row.host), strp(row.repo), strp(row.branch),
			strp(row.env), strp(row.service), strp(row.commit), row.day)
	}
	return row
}

// session is the key of the pid session a record at t (zero: no time) with
// id seq joins, recording it in open. It joins the open session unless t is
// more than PidGap after the session's last time; otherwise a new one
// starts, keyed by its first record's id.
func (x *indexer) session(k pidKey, t time.Time, seq int, open map[pidKey]pidSession) string {
	s, ok := open[k]
	if !ok {
		if s, ok = x.sessions[k]; !ok && x.load != nil {
			s, ok = x.load(k)
		}
	}
	if !ok || (!t.IsZero() && !s.last.IsZero() && t.Sub(s.last) > PidGap) {
		s = pidSession{key: "pid:" + k.host + ":" + k.service + ":" + strconv.FormatInt(k.pid, 10) + ":" + strconv.Itoa(seq)}
	}
	if t.After(s.last) {
		s.last = t
	}
	open[k] = s
	return s.key
}

// isTestRecord reports whether a record's flat fields hold a key in OTel's
// test.* namespace (test.suite.name, test.case.name, …), as a record or a
// resource attribute. An app's own keys (<app>.test.file) don't count.
// rebuildSQL's test column is the same rule.
func isTestRecord(fields map[string]any) bool {
	for k := range fields {
		if strings.HasPrefix(k, "test.") || strings.HasPrefix(k, "otel.resource.test.") {
			return true
		}
	}
	return false
}

// isTestMark reports whether a record marks a test: a test.* key
// (isTestRecord), or its deployment.environment.name is test. markSQL is the
// same rule over the stored columns.
func isTestMark(r record.Record) bool {
	return isTestRecord(r.Fields) || record.PromotedOf(r).DeploymentEnvironmentName == "test"
}

// envOf is a record's _env: "<cloud.provider>/<deployment.environment.name>",
// each read resource first, strings only, as received; local and dev when
// absent or empty. envSQL is the same rule over the stored columns.
func envOf(r record.Record) string {
	where := record.Identity(r.Fields, record.AttrCloudProvider)
	if where == "" {
		where = "local"
	}
	what := record.PromotedOf(r).DeploymentEnvironmentName
	if what == "" {
		what = "dev"
	}
	return where + "/" + what
}

// floorDay is t's UTC day number (unix seconds / 86400, rounded down).
func floorDay(t time.Time) int {
	s := t.Unix()
	d := s / 86400
	if s%86400 < 0 {
		d--
	}
	return int(d)
}

func strp(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// loadSession reads a pid's latest session from all_instances, on the
// writer's connection. A failed read counts as none, with a warning: the
// pid then starts a new session rather than losing the batch.
func (e *Engine) loadSession(k pidKey) (pidSession, bool) {
	var key string
	var last sql.NullTime
	err := e.wc.QueryRowContext(bg, `SELECT key, last_time FROM `+sessionSchema+`all_instances
		WHERE kind = ? AND app_key IS NOT DISTINCT FROM ? AND host IS NOT DISTINCT FROM ?
			AND service IS NOT DISTINCT FROM ? AND pid = ?
		ORDER BY last_time DESC NULLS LAST, last_id DESC LIMIT 1`,
		record.IndexPid, nullStr(k.app), nullStr(k.host), nullStr(k.service), k.pid).Scan(&key, &last)
	if errors.Is(err, sql.ErrNoRows) {
		return pidSession{}, false
	}
	if err != nil {
		e.warnOnce("loghorn: DuckDB: reading pid sessions: " + firstLine(err))
		return pidSession{}, false
	}
	s := pidSession{key: key}
	if last.Valid {
		s.last = last.Time.UTC()
	}
	return s, true
}

// SetRunAttrs sets, per app, the attribute that names its runs; records
// indexed from then on carry its value as run_value.
func (e *Engine) SetRunAttrs(m map[string]string) {
	e.wmu.Lock()
	defer e.wmu.Unlock()
	e.ix.runAttrs = m
}

// saveInstances upserts rows into p's _instances, in the writer's open
// transaction: bounds widen, n adds, test ORs, and a stored facet wins
// over the batch's.
func (e *Engine) saveInstances(p *part, rows []instRow) error {
	sort.Slice(rows, func(i, j int) bool { return rows[i].firstID < rows[j].firstID })
	for len(rows) > 0 {
		n := min(len(rows), 500)
		var sb strings.Builder
		args := make([]any, 0, n*20)
		sb.WriteString("INSERT INTO " + p.instancesRef() + " (" + instanceColumns + ") VALUES ")
		for i, r := range rows[:n] {
			if i > 0 {
				sb.WriteString(", ")
			}
			sb.WriteString("(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)")
			var pid, day, ft, lt any
			if r.pid != nil {
				pid = *r.pid
			}
			if r.day != nil {
				day = int32(*r.day)
			}
			if !r.firstTime.IsZero() {
				ft, lt = r.firstTime, r.lastTime
			}
			args = append(args, r.kind, r.key, nullStr(r.app), r.envKey, nullStr(r.host), nullStr(r.repo),
				nullStr(r.branch), nullStr(r.env), nullStr(r.service), nullStr(r.commit), pid,
				nullStr(r.runValue), day, ft, lt, r.firstID, r.lastID, r.n, r.test, nullStr(r.testRun))
		}
		sb.WriteString(` ON CONFLICT (kind, key, env_key) DO UPDATE SET
			first_time = least(first_time, excluded.first_time), last_time = greatest(last_time, excluded.last_time),
			first_id = least(first_id, excluded.first_id), last_id = greatest(last_id, excluded.last_id),
			n = n + excluded.n, test = test OR excluded.test`)
		for _, c := range []string{"app_key", "host", "repo", "branch", "env", "service", `"commit"`, "pid", "run_value", "day", "test_run"} {
			sb.WriteString(", " + c + " = coalesce(" + c + ", excluded." + c + ")")
		}
		if err := e.exec(sb.String(), args...); err != nil {
			return err
		}
		rows = rows[n:]
	}
	return nil
}
