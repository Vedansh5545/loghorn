package duckstore

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/config"
)

// v2ColumnNames are the version 2 records columns as a query reports them,
// written out: never derived from columns, which moves on with each version.
const v2ColumnNames = `_id, _time, _time_inherited, _source, _app_key, service.name, service.namespace, service.instance.id, deployment.environment.name, process.pid, otel.scope.name, trace_id, span_id, parent_span_id, span.kind, severity, message, duration_ms, attributes, _raw`

// downgradeV2 takes every stored file of dir (superseded archives too) to
// version 2 as a version 2 loghorn wrote it: no _ts, stamped 2, each
// archive keeping its name, commit and producer.
func downgradeV2(t *testing.T, dir string) {
	t.Helper()
	e := rawEngine(t)
	archives, err := listArchives(filepath.Join(dir, ArchiveDir))
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range archives {
		p := a.path
		kv, err := e.archiveKV(p, kvCommitKey, kvProducerKey)
		if err != nil {
			t.Fatal(err)
		}
		// Small row groups, as exportParquet writes wide rows under a low
		// memory limit: with the default ones a read of wide rows runs out of
		// memory.
		if err := e.exec("COPY (SELECT * EXCLUDE (_ts, \"vcs.repository.url.full\", \"vcs.ref.head.name\", _env, _test) FROM read_parquet(" + lit(p) + ")) TO " + lit(p+".x") + " (FORMAT parquet, ROW_GROUP_SIZE 1024" + kvMetadata(2, kv...) + ")"); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(p+".x", p); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.exec("ATTACH " + lit(filepath.Join(dir, FileName)) + " AS d"); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"ALTER TABLE d.main.records DROP COLUMN _ts", "ALTER TABLE d.main.records DROP COLUMN \"vcs.repository.url.full\"", "ALTER TABLE d.main.records DROP COLUMN \"vcs.ref.head.name\"", "ALTER TABLE d.main.records DROP COLUMN _env", "ALTER TABLE d.main.records DROP COLUMN _test", "CHECKPOINT d"} {
		if err := e.exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.stampFile("d", 2); err != nil {
		t.Fatal(err)
	}
	if err := e.exec("DETACH d"); err != nil {
		t.Fatal(err)
	}
	for name, v := range versions(t, dir) {
		if v != 2 {
			t.Fatalf("downgraded %s at version %d", name, v)
		}
	}
	re := rawEngineAttached(t, dir)
	for _, src := range storedSrcs(t, dir) {
		if got := strings.Join(columnsOf(t, re, src), ", "); got != v2ColumnNames {
			t.Fatalf("downgraded %s: columns %s", src, got)
		}
	}
}

// rawEngineAttached is a raw engine with dir's DuckDB file attached
// read-only as f.
func rawEngineAttached(t *testing.T, dir string) *Engine {
	t.Helper()
	e := rawEngine(t)
	attachRO(t, e, dir, "f")
	return e
}

// storedSrcs reads each stored file of dir: every archive (superseded ones
// too), then the DuckDB file's records as f.main.records.
func storedSrcs(t *testing.T, dir string) map[string]string {
	t.Helper()
	archives, err := listArchives(filepath.Join(dir, ArchiveDir))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{FileName: "SELECT * FROM f.main.records"}
	for _, a := range archives {
		out[filepath.Base(a.path)] = "SELECT * FROM read_parquet(" + lit(a.path) + ")"
	}
	return out
}

// writeV2Folder is writeV1Folder's folder with an untimed record in an
// archived day and one in today's, downgraded to version 2. It returns the
// archives' paths, oldest first.
func writeV2Folder(t *testing.T, dir string) []string {
	t.Helper()
	paths := writeFolder(t, dir, wideRec(t, (archDay-2)<<32+9, time.Time{}, 10), wideRec(t, archDay<<32+9, time.Time{}, 10))
	downgradeV2(t, dir)
	return paths
}

// v3State is what a migration to version 3 must keep, by file: each row's
// id with hashes of _raw and attributes, each archive's commit and
// producer, and the field tallies.
func v3State(t *testing.T, dir string) map[string]string {
	t.Helper()
	e := rawEngineAttached(t, dir)
	out := map[string]string{}
	for name, src := range storedSrcs(t, dir) {
		var rows string
		if err := e.wc.QueryRowContext(bg, "SELECT string_agg(_id || ':' || hash(_raw) || ':' || hash(CAST(attributes AS VARCHAR)), ',' ORDER BY _id) FROM ("+src+")").Scan(&rows); err != nil {
			t.Fatal(err)
		}
		out[name] = rows
		if name != FileName {
			kv, err := e.archiveKV(filepath.Join(dir, ArchiveDir, name), kvCommitKey, kvProducerKey)
			if err != nil {
				t.Fatal(err)
			}
			out[name+" kv"] = fmt.Sprint(kv)
		}
	}
	var fields string
	if err := e.wc.QueryRowContext(bg, "SELECT string_agg(concat_ws(':', day, app_key, source, path, n, kinds), ',' ORDER BY day, app_key, source, path) FROM f.main._fields").Scan(&fields); err != nil {
		t.Fatal(err)
	}
	out["_fields"] = fields
	return out
}

// checkV3 checks dir after a migration to version 3: every file at
// SchemaVersion with today's columns, _ts the cast of _time on every row
// (NULL for the untimed ones), and the rest as before.
func checkV3(t *testing.T, dir string, before map[string]string) {
	t.Helper()
	vs := versions(t, dir)
	if len(vs) != 4 {
		t.Errorf("files %v", vs)
	}
	for name, v := range vs {
		if v != SchemaVersion {
			t.Errorf("%s at version %d, want %d", name, v, SchemaVersion)
		}
	}
	e := rawEngineAttached(t, dir)
	untimed := 0
	for name, src := range storedSrcs(t, dir) {
		if got := strings.Join(columnsOf(t, e, src), ", "); got != strings.ReplaceAll(columnList(), `"`, "") {
			t.Errorf("%s: columns %s", name, got)
		}
		var bad, ts, tm, n int
		if err := e.wc.QueryRowContext(bg, "SELECT count(*) FILTER (WHERE _ts IS DISTINCT FROM "+tsExpr+"), count(_ts), count(_time), count(*) FROM ("+src+")").Scan(&bad, &ts, &tm, &n); err != nil {
			t.Fatal(err)
		}
		if bad != 0 || ts != tm || n == 0 {
			t.Errorf("%s: %d rows with _ts not the cast of _time; count(_ts) %d, count(_time) %d, %d rows", name, bad, ts, tm, n)
		}
		untimed += n - tm
	}
	if untimed != 2 {
		t.Errorf("%d untimed rows, want 2", untimed)
	}
	if after := v3State(t, dir); !reflect.DeepEqual(after, before) {
		t.Errorf("after the migration:\n%v\nwant\n%v", after, before)
	}
	noTmp(t, dir)
}

func TestMigrateV3(t *testing.T) {
	dir := t.TempDir()
	archives := writeV2Folder(t, dir)
	before := v3State(t, dir)
	if len(before) != 1+2*len(archives)+1 {
		t.Fatalf("state %v", before)
	}
	if err := Migrate(config.Input{}, nil, MigrateOptions{Dir: dir}); err != nil {
		t.Fatal(err)
	}
	checkV3(t, dir, before)
	for _, a := range archives {
		if _, err := os.Stat(a); err != nil {
			t.Error(err)
		}
	}
}

func TestMigrateV3ResumesAfterFailure(t *testing.T) {
	dir := t.TempDir()
	archives := writeV2Folder(t, dir)
	before := v3State(t, dir)
	files := snapshot(t, dir)
	err := migrator{target: SchemaVersion, steps: steps, failAfterFiles: 1}.run(config.Input{}, nil, MigrateOptions{Dir: dir})
	var me *MigrationError
	if !errors.As(err, &me) || me.File != archives[1] {
		t.Fatalf("error %v, want a MigrationError for %s", err, archives[1])
	}
	want := map[string]int{filepath.Base(archives[0]): SchemaVersion, filepath.Base(archives[1]): 2, filepath.Base(archives[2]): 2, FileName: 2}
	if got := versions(t, dir); !reflect.DeepEqual(got, want) {
		t.Errorf("versions %v, want %v", got, want)
	}
	after := snapshot(t, dir)
	for _, p := range append(archives[1:], filepath.Join(dir, FileName)) {
		if after[p] != files[p] {
			t.Errorf("%s changed", p)
		}
	}
	noTmp(t, dir)
	if err := Migrate(config.Input{}, nil, MigrateOptions{Dir: dir}); err != nil {
		t.Fatal(err)
	}
	checkV3(t, dir, before)
}

// archiveNames are the names in dir's archive directory.
func archiveNames(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(filepath.Join(dir, ArchiveDir))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, d := range ents {
		out = append(out, d.Name())
	}
	return out
}

// TestMigrateV3KeepsArchiveNames: a merged archive and a superseded one
// keep their names (which the journal and superseded marking read) and
// metadata, and the store reads the same rows after the migration.
func TestMigrateV3KeepsArchiveNames(t *testing.T) {
	dir := t.TempDir()
	var r warnRig
	o := FileOptions{Dir: dir, KeepDays: 60}
	e := r.open(t, o)
	_, name, data := mergedWithCopy(t, e)
	e.Close()
	if err := os.WriteFile(filepath.Join(dir, ArchiveDir, name), data, 0o600); err != nil {
		t.Fatal(err)
	}
	e = r.open(t, o)
	want := rowSums(t, e)
	e.Close()
	if n := len(r.superseded()); n != 1 {
		t.Fatalf("%d superseded warnings, want 1", n)
	}
	names := archiveNames(t, dir)
	if len(names) != 2 || !slices.Contains(names, name) {
		t.Fatalf("archives %v, want the merged file and %s", names, name)
	}
	downgradeV2(t, dir)
	before := v3State(t, dir)
	if err := Migrate(config.Input{}, nil, MigrateOptions{Dir: dir}); err != nil {
		t.Fatal(err)
	}
	if got := archiveNames(t, dir); !slices.Equal(got, names) {
		t.Errorf("archives %v after the migration, want %v", got, names)
	}
	if after := v3State(t, dir); !reflect.DeepEqual(after, before) {
		t.Errorf("after the migration:\n%v\nwant\n%v", after, before)
	}
	e = r.open(t, o)
	defer e.Close()
	if got := rowSums(t, e); got != want {
		t.Errorf("after the migration: %s, want %s", got, want)
	}
	if n := len(r.superseded()); n != 2 {
		t.Errorf("%d superseded warnings, want 2 (one per open)", n)
	}
	checkDistinct(t, e)
}

// TestMigrateV3WideArchiveLowMemory: the column step rewrites an archive of
// wide rows several times the memory limit.
func TestMigrateV3WideArchiveLowMemory(t *testing.T) {
	lowMemory(t, 256<<20)
	dir := t.TempDir()
	e := openFiles(t, dir, nil)
	base := time.Date(2025, 11, 22, 0, 0, 0, 0, time.UTC)
	const n = 90_000 // ~300 MB
	recs := wideDay(t, n, (archDay-1)<<32+1, base.Add(500), 1500)
	addSync(t, e, recs...)
	if err := e.Archive(archDay); err != nil {
		t.Fatal(err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	downgradeV2(t, dir)
	if err := Migrate(config.Input{}, nil, MigrateOptions{Dir: dir}); err != nil {
		t.Fatal(err)
	}
	path := archivePath(dir, archDay-1)
	var got, bad int
	if err := rawEngine(t).wc.QueryRowContext(bg, "SELECT count(DISTINCT _id), count(*) FILTER (WHERE _ts IS DISTINCT FROM "+tsExpr+") FROM read_parquet("+lit(path)+")").Scan(&got, &bad); err != nil {
		t.Fatal(err)
	}
	if got != n || bad != 0 {
		t.Errorf("%d rows (want %d), %d with a wrong _ts", got, n, bad)
	}
	if v := versions(t, dir)[filepath.Base(path)]; v != SchemaVersion {
		t.Errorf("version %d", v)
	}
}
