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

// v3ColumnNames are the version 3 records columns as a query reports them,
// written out: never derived from columns, which moves on with each version.
const v3ColumnNames = v2ColumnNames + `, _ts`

// downgradeV3 takes every stored file of dir to version 3 as a version 3
// loghorn wrote it: without "vcs.repository.url.full", "vcs.ref.head.name"
// and _env, stamped 3, each archive keeping its name and commit.
func downgradeV3(t *testing.T, dir string) {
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
		if err := e.exec("COPY (SELECT * EXCLUDE (\"vcs.repository.url.full\", \"vcs.ref.head.name\", _env, _test) FROM read_parquet(" + lit(p) + ")) TO " + lit(p+".x") + " (FORMAT parquet, ROW_GROUP_SIZE 1024" + kvMetadata(3, kv...) + ")"); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(p+".x", p); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.exec("ATTACH " + lit(filepath.Join(dir, FileName)) + " AS d"); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`ALTER TABLE d.main.records DROP COLUMN "vcs.repository.url.full"`, `ALTER TABLE d.main.records DROP COLUMN "vcs.ref.head.name"`, "ALTER TABLE d.main.records DROP COLUMN _env", "ALTER TABLE d.main.records DROP COLUMN _test", "CHECKPOINT d"} {
		if err := e.exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.stampFile("d", 3); err != nil {
		t.Fatal(err)
	}
	if err := e.exec("DETACH d"); err != nil {
		t.Fatal(err)
	}
	for name, v := range versions(t, dir) {
		if v != 3 {
			t.Fatalf("downgraded %s at version %d", name, v)
		}
	}
	re := rawEngineAttached(t, dir)
	for _, src := range storedSrcs(t, dir) {
		if got := strings.Join(columnsOf(t, re, src), ", "); got != v3ColumnNames {
			t.Fatalf("downgraded %s: columns %s", src, got)
		}
	}
	detach(t, re, "f")
}

// envCase is a record's attributes and what the current version stores for
// it: version 4's columns, _env by version 5's rule (none names an
// environment).
type envCase struct {
	name         string
	fields       map[string]any
	env          string
	repo, branch any // string, or nil for NULL
}

// envCases are the shapes the stored columns must agree on.
func envCases() []envCase {
	return []envCase{
		{"r1", map[string]any{"test.case.name": "TestX"}, record.EnvDefault, nil, nil},
		{"r2", map[string]any{"otel.resource.test.suite.name": "s"}, record.EnvDefault, nil, nil},
		{"r3", map[string]any{"shop.test.file": "x"}, record.EnvDefault, nil, nil},
		{"r4", map[string]any{"otel.resource.vcs.ref.head.name": "main", "vcs.ref.head.name": "other"}, record.EnvDefault, nil, "main"},
		{"r5", map[string]any{"vcs.ref.head.name": "feat"}, record.EnvDefault, nil, "feat"},
		{"r6", map[string]any{"vcs.ref.head.name": json.Number("7")}, record.EnvDefault, nil, nil},
		{"r6b", map[string]any{"vcs.ref.head.name": ""}, record.EnvDefault, nil, nil},
		{"r7", map[string]any{"otel.resource.vcs.repository.url.full": "https://example.com/shop"}, record.EnvDefault, "https://example.com/shop", nil},
	}
}

// envRecs are the cases as records of app shop, from seq base+1, timed.
func envRecs(base int) []record.Record {
	var out []record.Record
	for i, c := range envCases() {
		out = append(out, record.Record{
			Seq: base + i + 1, AppKey: "shop", Time: time.Date(2025, 11, 20, 10, 0, i, 0, time.UTC),
			Fields: c.fields, Raw: []byte(fmt.Sprintf("line %s", c.name)),
		})
	}
	return out
}

// writeV3Folder is writeFolder's folder with the env cases in an archived day
// and in today's, downgraded to version 3. It returns the archives' paths.
func writeV3Folder(t *testing.T, dir string) []string {
	t.Helper()
	paths := writeFolder(t, dir, append(envRecs((archDay-2)<<32+100), envRecs(archDay<<32+100)...)...)
	downgradeV3(t, dir)
	return paths
}

// checkEnvColumns checks the three version 4 columns of every env case row in
// every stored file of dir.
func checkEnvColumns(t *testing.T, dir string) {
	t.Helper()
	e := rawEngineAttached(t, dir)
	byLine := map[string]envCase{}
	for _, c := range envCases() {
		byLine["line "+c.name] = c
	}
	seen := 0
	for name, src := range storedSrcs(t, dir) {
		rows, err := e.wc.QueryContext(bg, `SELECT decode(_raw), _env, "vcs.repository.url.full", "vcs.ref.head.name" FROM (`+src+`) WHERE _app_key = 'shop' AND decode(_raw) LIKE 'line %'`)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var raw, env string
			var repo, branch *string
			if err := rows.Scan(&raw, &env, &repo, &branch); err != nil {
				t.Fatal(err)
			}
			c := byLine[raw]
			seen++
			str := func(p *string) any {
				if p == nil {
					return nil
				}
				return *p
			}
			if env != c.env || str(repo) != c.repo || str(branch) != c.branch {
				t.Errorf("%s %s: env %q repo %v branch %v, want %q %v %v", name, c.name, env, str(repo), str(branch), c.env, c.repo, c.branch)
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
		if err := e.checkStored(src); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if seen != 2*len(envCases()) {
		t.Errorf("%d env case rows, want %d", seen, 2*len(envCases()))
	}
}

// checkV4 checks dir after a migration to version 4: every file at
// SchemaVersion with today's columns, the new columns right, the rest as
// before (v3State's hashes).
func checkV4(t *testing.T, dir string, before map[string]string) {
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
	checkEnvColumns(t, dir)
	if after := v3State(t, dir); !reflect.DeepEqual(after, before) {
		t.Errorf("after the migration:\n%v\nwant\n%v", after, before)
	}
	noTmp(t, dir)
}

func TestMigrateV4(t *testing.T) {
	dir := t.TempDir()
	archives := writeV3Folder(t, dir)
	before := v3State(t, dir)
	if len(before) != 1+2*len(archives)+1 {
		t.Fatalf("state %v", before)
	}
	if err := Migrate(config.Input{}, nil, MigrateOptions{Dir: dir}); err != nil {
		t.Fatal(err)
	}
	checkV4(t, dir, before)
}

func TestMigrateV2ToV4(t *testing.T) {
	dir := t.TempDir()
	writeV2Folder(t, dir)
	if err := Migrate(config.Input{}, nil, MigrateOptions{Dir: dir}); err != nil {
		t.Fatal(err)
	}
	for name, v := range versions(t, dir) {
		if v != SchemaVersion {
			t.Errorf("%s at version %d", name, v)
		}
	}
	e := rawEngineAttached(t, dir)
	for name, src := range storedSrcs(t, dir) {
		var n, bad, ts int
		if err := e.wc.QueryRowContext(bg, `SELECT count(*), count(*) FILTER (WHERE _env IS NULL), count(_ts) FROM (`+src+`)`).Scan(&n, &bad, &ts); err != nil {
			t.Fatal(err)
		}
		if n == 0 || bad != 0 || ts == 0 {
			t.Errorf("%s: %d rows, %d with _env NULL, %d with _ts", name, n, bad, ts)
		}
		if err := e.checkStored(src); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	noTmp(t, dir)
}

func TestMigrateV4ResumesAfterFailure(t *testing.T) {
	dir := t.TempDir()
	archives := writeV3Folder(t, dir)
	before := v3State(t, dir)
	files := snapshot(t, dir)
	err := migrator{target: SchemaVersion, steps: steps, failAfterFiles: 1}.run(config.Input{}, nil, MigrateOptions{Dir: dir})
	var me *MigrationError
	if !errors.As(err, &me) || me.File != archives[1] {
		t.Fatalf("error %v, want a MigrationError for %s", err, archives[1])
	}
	want := map[string]int{filepath.Base(archives[0]): SchemaVersion, FileName: 3}
	for _, a := range archives[1:] {
		want[filepath.Base(a)] = 3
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
	checkV4(t, dir, before)
}

// TestMigrateFileResumesAfterFailure: a column migration of the DuckDB file
// that fails after its columns are added and filled (committed range by
// range) leaves the old stamp, and the next run adds no column twice and
// finishes it, from version 3 and from version 2.
func TestMigrateFileResumesAfterFailure(t *testing.T) {
	for _, from := range []int{2, 3} {
		t.Run(fmt.Sprint(from), func(t *testing.T) {
			old := migrateBatch
			migrateBatch = 4 // several ranges
			t.Cleanup(func() { migrateBatch = old })
			dir := t.TempDir()
			var archives []string
			if from == 3 {
				archives = writeV3Folder(t, dir)
			} else {
				archives = writeV2Folder(t, dir)
			}
			before := v3State(t, dir)
			err := migrator{target: SchemaVersion, steps: steps, failAfterFiles: len(archives)}.run(config.Input{}, nil, MigrateOptions{Dir: dir})
			var me *MigrationError
			if !errors.As(err, &me) || me.File != filepath.Join(dir, FileName) {
				t.Fatalf("error %v, want a MigrationError for the DuckDB file", err)
			}
			if v := versions(t, dir)[FileName]; v != from {
				t.Fatalf("DuckDB file at version %d after the failure, want %d", v, from)
			}
			if err := Migrate(config.Input{}, nil, MigrateOptions{Dir: dir}); err != nil {
				t.Fatal(err)
			}
			if from == 3 {
				checkV4(t, dir, before)
				return
			}
			e := rawEngineAttached(t, dir)
			for name, src := range storedSrcs(t, dir) {
				if got := strings.Join(columnsOf(t, e, src), ", "); got != strings.ReplaceAll(columnList(), `"`, "") {
					t.Errorf("%s: columns %s", name, got)
				}
				if err := e.checkStored(src); err != nil {
					t.Errorf("%s: %v", name, err)
				}
			}
			for name, v := range versions(t, dir) {
				if v != SchemaVersion {
					t.Errorf("%s at version %d", name, v)
				}
			}
		})
	}
}

// TestMigrateV4WideFileLowMemory: the DuckDB file holding two days of wide
// rows, unarchived, several times the memory limit, is altered in place.
// One UPDATE over the table, and checkStored's even _id ranges (a whole day
// each), ran out of memory.
func TestMigrateV4WideFileLowMemory(t *testing.T) {
	if testing.Short() {
		t.Skip("slow")
	}
	dir := t.TempDir()
	e := openFiles(t, dir, nil)
	base := time.Date(2025, 11, 22, 0, 0, 0, 0, time.UTC)
	const n = 150_000 // per day, ~450 MB in all
	for d := -1; d <= 0; d++ {
		addSync(t, e, wideDay(t, n, (archDay+d)<<32+1, base.Add(time.Duration(d)*24*time.Hour), 1500)...)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	downgradeV3(t, dir)
	lowMemory(t, 256<<20)
	if err := Migrate(config.Input{}, nil, MigrateOptions{Dir: dir}); err != nil {
		t.Fatal(firstLine(err))
	}
	var got, bad int
	if err := rawEngineAttached(t, dir).wc.QueryRowContext(bg, "SELECT count(*), count(*) FILTER (WHERE _env IS DISTINCT FROM 'local/dev') FROM ("+storedSrcs(t, dir)[FileName]+")").Scan(&got, &bad); err != nil {
		t.Fatal(err)
	}
	if got != 2*n || bad != 0 {
		t.Errorf("%d rows (want %d), %d with a wrong _env", got, 2*n, bad)
	}
	if v := versions(t, dir)[FileName]; v != SchemaVersion {
		t.Errorf("version %d", v)
	}
}

// TestMigrateV4WideArchiveLowMemory: the column step rewrites an archive of
// wide rows several times the memory limit.
func TestMigrateV4WideArchiveLowMemory(t *testing.T) {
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
	downgradeV3(t, dir)
	if err := Migrate(config.Input{}, nil, MigrateOptions{Dir: dir}); err != nil {
		t.Fatal(err)
	}
	path := archivePath(dir, archDay-1)
	var got, bad int
	if err := rawEngine(t).wc.QueryRowContext(bg, "SELECT count(DISTINCT _id), count(*) FILTER (WHERE _env IS DISTINCT FROM 'local/dev') FROM read_parquet("+lit(path)+")").Scan(&got, &bad); err != nil {
		t.Fatal(err)
	}
	if got != n || bad != 0 {
		t.Errorf("%d rows (want %d), %d with a wrong _env", got, n, bad)
	}
	if v := versions(t, dir)[filepath.Base(path)]; v != SchemaVersion {
		t.Errorf("version %d", v)
	}
}
