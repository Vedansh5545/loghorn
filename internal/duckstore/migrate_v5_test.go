package duckstore

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/record"
)

// v4ColumnNames are the version 4 records columns as a query reports them,
// written out: never derived from columns, which moves on with each version.
const v4ColumnNames = v3ColumnNames + `, vcs.repository.url.full, vcs.ref.head.name, _env`

// downgradeV4 takes every stored file of dir to version 4 as a version 4
// loghorn wrote it: without _test, _env by version 4's rule (envV4SQL),
// stamped 4, each archive keeping its name and commit.
func downgradeV4(t *testing.T, dir string) {
	t.Helper()
	e := rawEngine(t)
	archives, _, err := listArchives(filepath.Join(dir, ArchiveDir))
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range archives {
		p := a.path
		kv, err := e.archiveKV(p, kvCommitKey)
		if err != nil {
			t.Fatal(err)
		}
		if err := e.exec("COPY (SELECT * EXCLUDE (_test) REPLACE (" + envV4SQL + " AS _env) FROM read_parquet(" + lit(p) + ")) TO " + lit(p+".x") + " (FORMAT parquet, ROW_GROUP_SIZE 1024" + kvMetadata(4, kv...) + ")"); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(p+".x", p); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.exec("ATTACH " + lit(filepath.Join(dir, FileName)) + " AS d"); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"ALTER TABLE d.main.records DROP COLUMN _test", "UPDATE d.main.records SET _env = " + envV4SQL, "CHECKPOINT d"} {
		if err := e.exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.stampFile("d", 4); err != nil {
		t.Fatal(err)
	}
	if err := e.exec("DETACH d"); err != nil {
		t.Fatal(err)
	}
	for name, v := range versions(t, dir) {
		if v != 4 {
			t.Fatalf("downgraded %s at version %d", name, v)
		}
	}
	re := rawEngineAttached(t, dir)
	for _, src := range storedSrcs(t, dir) {
		if got := strings.Join(columnsOf(t, re, src), ", "); got != v4ColumnNames {
			t.Fatalf("downgraded %s: columns %s", src, got)
		}
	}
	detach(t, re, "f")
}

// markCase is a record's attributes and the _env and _test version 5 stores
// for it.
type markCase struct {
	name   string
	fields map[string]any
	env    string
	test   bool
}

// markCases are the shapes envOf/envSQL and isTestMark/markSQL must agree
// on: a test key, the environment named test, a resource provider and
// environment, a record-level provider, empty values, a name holding '/',
// the sender's own "local", an app's own test key, and the GitHub import's keys
// (presence marks a test, not a value; the run ID alone does not).
func markCases() []markCase {
	return []markCase{
		{"r1", map[string]any{"test.case.name": "T"}, "local/dev", true},
		{"r2", map[string]any{"otel.resource.deployment.environment.name": "test"}, "local/test", true},
		{"r3", map[string]any{"otel.resource.cloud.provider": "gcp", "otel.resource.deployment.environment.name": "staging"}, "gcp/staging", false},
		{"r4", map[string]any{"cloud.provider": "aws"}, "aws/dev", false},
		{"r5", map[string]any{"otel.resource.cloud.provider": "", "deployment.environment.name": ""}, "local/dev", false},
		{"r6", map[string]any{"otel.resource.deployment.environment.name": "a/b"}, "local/a/b", false},
		{"r7", map[string]any{"otel.resource.deployment.environment.name": "local"}, "local/local", false},
		{"r8", map[string]any{"shop.test.file": "x"}, "local/dev", false},
		{"r9", map[string]any{"gh.job_id": "11"}, "local/dev", true},
		{"r10", map[string]any{"otel.resource.gh.run_attempt": "2"}, "local/dev", true},
		{"r11", map[string]any{"loghorn.test": "false"}, "local/dev", true},
		{"r12", map[string]any{"cicd.pipeline.run.id": "900"}, "local/dev", false},
		{"r13", map[string]any{"gh.artifact_id": "7"}, "local/dev", true},
		{"r14", map[string]any{"otel.resource.gh.artifact_id": nil}, "local/dev", true},
		{"r15", map[string]any{"otel.resource.gh.artifact_name": "x"}, "local/dev", false},
	}
}

// markRecs are the cases as records of app shop, from seq base+1, timed.
func markRecs(base int) []record.Record {
	var out []record.Record
	for i, c := range markCases() {
		out = append(out, record.Record{
			Seq: base + i + 1, AppKey: "shop", Time: time.Date(2025, 11, 20, 10, 0, i, 0, time.UTC),
			Fields: c.fields, Raw: []byte(fmt.Sprintf("mark %s", c.name)),
		})
	}
	return out
}

// writeV4Folder is writeFolder's folder with the mark cases in an archived
// day and in today's, downgraded to version 4. It returns the archives'
// paths.
func writeV4Folder(t *testing.T, dir string) []string {
	t.Helper()
	paths := writeFolder(t, dir, append(markRecs((archDay-2)<<32+100), markRecs(archDay<<32+100)...)...)
	downgradeV4(t, dir)
	return paths
}

// checkMarkColumns checks _env and _test of every mark case row in every
// stored file of dir, and checkStored on each file.
func checkMarkColumns(t *testing.T, dir string) {
	t.Helper()
	e := rawEngineAttached(t, dir)
	byLine := map[string]markCase{}
	for _, c := range markCases() {
		byLine["mark "+c.name] = c
	}
	seen := 0
	for name, src := range storedSrcs(t, dir) {
		rows, err := e.wc.QueryContext(bg, `SELECT decode(_raw), _env, _test FROM (`+src+`) WHERE _app_key = 'shop' AND decode(_raw) LIKE 'mark %'`)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var raw, env string
			var test bool
			if err := rows.Scan(&raw, &env, &test); err != nil {
				t.Fatal(err)
			}
			c := byLine[raw]
			seen++
			if env != c.env || test != c.test {
				t.Errorf("%s %s: _env %q _test %v, want %q %v", name, c.name, env, test, c.env, c.test)
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
		var other int
		if err := e.wc.QueryRowContext(bg, `SELECT count(*) FROM (`+src+`) WHERE decode(_raw) NOT LIKE 'mark %' AND (_env <> 'local/dev' OR _test)`).Scan(&other); err != nil {
			t.Fatal(err)
		}
		if other != 0 {
			t.Errorf("%s: %d other rows not local/dev and untested", name, other)
		}
		if err := e.checkStored(src); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if seen != 2*len(markCases()) {
		t.Errorf("%d mark case rows, want %d", seen, 2*len(markCases()))
	}
}

// checkV5 checks dir after a migration to version 5: every file at
// SchemaVersion with today's columns, _env and _test right, the rest as
// before (v3State's hashes).
func checkV5(t *testing.T, dir string, before map[string]string) {
	t.Helper()
	for name, v := range versions(t, dir) {
		if v != SchemaVersion {
			t.Errorf("%s at version %d, want %d", name, v, SchemaVersion)
		}
	}
	e := rawEngineAttached(t, dir)
	for name, src := range storedSrcs(t, dir) {
		if got := strings.Join(columnsOf(t, e, src), ", "); got != strings.ReplaceAll(columnList(), `"`, "") {
			t.Errorf("%s: columns %s", name, got)
		}
	}
	checkMarkColumns(t, dir)
	if after := v3State(t, dir); !reflect.DeepEqual(after, before) {
		t.Errorf("after the migration:\n%v\nwant\n%v", after, before)
	}
	noTmp(t, dir)
}

func TestMigrateV5Columns(t *testing.T) {
	dir := t.TempDir()
	archives := writeV4Folder(t, dir)
	before := v3State(t, dir)
	if len(before) != 1+2*len(archives)+1 {
		t.Fatalf("state %v", before)
	}
	if err := Migrate(config.Input{}, nil, MigrateOptions{Dir: dir}); err != nil {
		t.Fatal(err)
	}
	checkV5(t, dir, before)
}

func TestMigrateV2ToV5(t *testing.T) {
	dir := t.TempDir()
	writeV2Folder(t, dir)
	if err := Migrate(config.Input{}, nil, MigrateOptions{Dir: dir}); err != nil {
		t.Fatal(err)
	}
	for name, v := range versions(t, dir) {
		if v != 5 {
			t.Errorf("%s at version %d", name, v)
		}
	}
	e := rawEngineAttached(t, dir)
	for name, src := range storedSrcs(t, dir) {
		var n, bad, ts int
		if err := e.wc.QueryRowContext(bg, `SELECT count(*), count(*) FILTER (WHERE _env IS DISTINCT FROM 'local/dev' OR _test IS DISTINCT FROM false), count(_ts) FROM (`+src+`)`).Scan(&n, &bad, &ts); err != nil {
			t.Fatal(err)
		}
		if n == 0 || bad != 0 || ts == 0 {
			t.Errorf("%s: %d rows, %d with _env/_test not local/dev/false, %d with _ts", name, n, bad, ts)
		}
		if err := e.checkStored(src); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	noTmp(t, dir)
}

func TestMigrateV5ResumesAfterFailure(t *testing.T) {
	dir := t.TempDir()
	archives := writeV4Folder(t, dir)
	before := v3State(t, dir)
	files := snapshot(t, dir)
	err := migrator{target: SchemaVersion, steps: steps, failAfterFiles: 1}.run(config.Input{}, nil, MigrateOptions{Dir: dir})
	var me *MigrationError
	if !errors.As(err, &me) || me.File != archives[1] {
		t.Fatalf("error %v, want a MigrationError for %s", err, archives[1])
	}
	want := map[string]int{filepath.Base(archives[0]): SchemaVersion, FileName: 4}
	for _, a := range archives[1:] {
		want[filepath.Base(a)] = 4
	}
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
	checkV5(t, dir, before)
}

// TestMigrateV5WideArchiveLowMemory: the column step rewrites an archive of
// wide rows several times the memory limit, from version 4.
func TestMigrateV5WideArchiveLowMemory(t *testing.T) {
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
	downgradeV4(t, dir)
	if err := Migrate(config.Input{}, nil, MigrateOptions{Dir: dir}); err != nil {
		t.Fatal(err)
	}
	path := archivePath(dir, archDay-1)
	var got, bad int
	if err := rawEngine(t).wc.QueryRowContext(bg, "SELECT count(DISTINCT _id), count(*) FILTER (WHERE _env IS DISTINCT FROM 'local/dev' OR _test IS DISTINCT FROM false) FROM read_parquet("+lit(path)+")").Scan(&got, &bad); err != nil {
		t.Fatal(err)
	}
	if got != n || bad != 0 {
		t.Errorf("%d rows (want %d), %d with a wrong _env or _test", got, n, bad)
	}
	if v := versions(t, dir)[filepath.Base(path)]; v != SchemaVersion {
		t.Errorf("version %d", v)
	}
}

// TestEnvOfMatchesSQL: for each mark case, and a provider that is a number,
// envOf and isTestMark equal envSQL and markSQL over the row row() writes
// for the record.
func TestEnvOfMatchesSQL(t *testing.T) {
	e := rawEngine(t)
	cases := append(markCases(), markCase{"num", map[string]any{"otel.resource.cloud.provider": json.Number("7")}, "local/dev", false})
	for i, c := range cases {
		tbl := fmt.Sprintf("envcase%d", i)
		if err := e.exec(tableDDL("memory.main." + tbl)); err != nil {
			t.Fatal(err)
		}
		rec := record.Record{Seq: i + 1, AppKey: "shop", Time: time.Date(2025, 11, 20, 10, 0, 0, 0, time.UTC), Fields: c.fields, Raw: []byte("x")}
		if err := e.appendTo(e.wc, "memory", tbl, []record.Record{rec}, []bool{false}); err != nil {
			t.Fatal(err)
		}
		var env string
		var mark bool
		if err := e.wc.QueryRowContext(bg, "SELECT "+envSQL+", "+markSQL+" FROM memory.main."+tbl).Scan(&env, &mark); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got := envOf(rec); got != env || got != c.env {
			t.Errorf("%s: SQL %q, envOf %q, want %q", c.name, env, got, c.env)
		}
		if got := isTestMark(rec); got != mark || got != c.test {
			t.Errorf("%s: markSQL %v, isTestMark %v, want %v", c.name, mark, got, c.test)
		}
	}
}

// TestCheckStoredTest: checkStored fails on a row whose _test is NULL.
func TestCheckStoredTest(t *testing.T) {
	e, err := OpenMemory(config.Input{}, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	addSync(t, e, markRecs(archDay<<32)...)
	if err := e.checkStored("SELECT * FROM all_records"); err != nil {
		t.Fatalf("checkStored on the written rows: %v", err)
	}
	if _, err := e.DB().Exec("UPDATE " + e.mem.ref() + " SET _test = NULL WHERE _id = (SELECT min(_id) FROM " + e.mem.ref() + ")"); err != nil {
		t.Fatal(err)
	}
	err = e.checkStored("SELECT * FROM all_records")
	if err == nil || !strings.Contains(err.Error(), "rows with _test NULL") {
		t.Errorf("checkStored after _test NULL: %v", err)
	}
}
