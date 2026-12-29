package duckstore

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/record"
)

// The tests migrate a folder written at SchemaVersion to SchemaVersion+1
// through a test step, so they hold for every SchemaVersion.
const (
	fromV = SchemaVersion
	toV   = SchemaVersion + 1
)

// writeFolder fills dir as the store leaves it at SchemaVersion: three
// archived days and today's rows in the DuckDB file, three records each, and
// extra. It returns the archives' paths, in listing order (oldest first).
func writeFolder(t *testing.T, dir string, extra ...record.Record) []string {
	t.Helper()
	// No merge: one file per archived day.
	e, err := OpenFiles(config.Input{}, nil, FileOptions{Dir: dir, KeepDays: 3, NoMerge: true})
	if err != nil {
		t.Fatal(err)
	}
	var recs []record.Record
	for d := archDay - 3; d <= archDay; d++ {
		for k := 1; k <= 3; k++ {
			recs = append(recs, withSeq(logRec(t, "shop-api", "api", fmt.Sprintf(`,"n":%d`, k)), d<<32+k))
		}
	}
	recs = append(recs, extra...)
	addSync(t, e, recs...)
	if err := e.Archive(archDay); err != nil {
		t.Fatal(err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	// Every archive, in listing order (a day with test rows has two).
	files, _, err := listArchives(filepath.Join(dir, ArchiveDir))
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, f := range files {
		paths = append(paths, f.path)
	}
	return paths
}

// identityStep takes fromV to toV: every row is written back as it is read.
// each, when set, runs before each batch's put; it may change the records or
// fail the batch.
func identityStep(each func(batch int, recs []record.Record) error) step {
	return step{from: fromV, apply: func(e *Engine, oldRows string, put func([]record.Record, []bool) error) error {
		n := 0
		return e.recordBatches(oldRows, func(recs []record.Record, test []bool) error {
			n++
			if each != nil {
				if err := each(n, recs); err != nil {
					return err
				}
			}
			return put(recs, test)
		})
	}}
}

func testMigrator(each func(batch int, recs []record.Record) error) migrator {
	return migrator{target: toV, steps: []step{identityStep(each)}}
}

func migrateOpts(dir string, out *bytes.Buffer) MigrateOptions {
	o := MigrateOptions{Dir: dir}
	if out != nil {
		o.Progress = out
	}
	return o
}

// versions is every stored file's version, by base name.
func versions(t *testing.T, dir string) map[string]int {
	t.Helper()
	files, err := rawEngine(t).storedFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]int{}
	for _, f := range files {
		out[filepath.Base(f.path)] = f.version
	}
	return out
}

// setFileVersion stamps dir's DuckDB file with v.
func setFileVersion(t *testing.T, dir string, v int) {
	t.Helper()
	e := rawEngine(t)
	if err := e.exec("ATTACH " + lit(filepath.Join(dir, FileName)) + " AS s"); err != nil {
		t.Fatal(err)
	}
	if err := e.stampFile("s", v); err != nil {
		t.Fatal(err)
	}
	if err := e.exec("DETACH s"); err != nil {
		t.Fatal(err)
	}
}

// setArchiveVersion rewrites an archive with stamp v.
func setArchiveVersion(t *testing.T, path string, v int) {
	t.Helper()
	e := rawEngine(t)
	if err := e.exec("COPY (SELECT * FROM read_parquet(" + lit(path) + ")) TO " + lit(path+".x") + " (FORMAT parquet" + kvMetadata(v) + ")"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".x", path); err != nil {
		t.Fatal(err)
	}
}

// snapshot is every file in dir (recursively) with its mtime and bytes.
func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		fi, _ := d.Info()
		b, _ := os.ReadFile(p)
		out[p] = fi.ModTime().String() + fmt.Sprintf(" %x", b)
		return nil
	})
	return out
}

func mtime(t *testing.T, path string) time.Time {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.ModTime()
}

// rowsOf is a query's (id, message) rows, by id.
func rowsOf(t *testing.T, e *Engine, src string) map[int64]string {
	t.Helper()
	rows, err := e.wc.QueryContext(bg, "SELECT _id, message FROM ("+src+")")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[int64]string{}
	for rows.Next() {
		var id int64
		var m string
		if err := rows.Scan(&id, &m); err != nil {
			t.Fatal(err)
		}
		out[id] = m
	}
	return out
}

func storedRows(t *testing.T, dir string, archives []string) map[string]map[int64]string {
	t.Helper()
	e := rawEngine(t)
	out := map[string]map[int64]string{}
	for _, a := range archives {
		out[filepath.Base(a)] = rowsOf(t, e, "SELECT * FROM read_parquet("+lit(a)+")")
	}
	attachRO(t, e, dir, "f")
	out[FileName] = rowsOf(t, e, "SELECT * FROM f.main.records")
	detach(t, e, "f")
	return out
}

func noTmp(t *testing.T, dir string) {
	t.Helper()
	m, _ := filepath.Glob(filepath.Join(dir, ArchiveDir, "*.tmp"))
	if len(m) > 0 {
		t.Errorf("temporary files left: %v", m)
	}
	if _, err := os.Stat(filepath.Join(dir, MigratingFile)); err == nil {
		t.Errorf("%s left", MigratingFile)
	}
}

func TestMigrateNothingToDo(t *testing.T) {
	dir := t.TempDir()
	writeFolder(t, dir)
	before := snapshot(t, dir)
	var out bytes.Buffer
	if err := Migrate(config.Input{}, nil, migrateOpts(dir, &out)); err != nil {
		t.Fatal(err)
	}
	if out.Len() > 0 {
		t.Errorf("printed %q", out.String())
	}
	if after := snapshot(t, dir); !reflect.DeepEqual(after, before) {
		t.Error("files changed")
	}
	noTmp(t, dir)
	// A fresh install: no folder at all.
	empty := filepath.Join(t.TempDir(), "none")
	if err := Migrate(config.Input{}, nil, migrateOpts(empty, &out)); err != nil || out.Len() > 0 {
		t.Errorf("empty folder: %v, %q", err, out.String())
	}
	if _, err := os.Stat(empty); !errors.Is(err, os.ErrNotExist) {
		t.Error("created the folder")
	}
}

func TestMigrateUpgradesEveryFile(t *testing.T) {
	dir := t.TempDir()
	archives := writeFolder(t, dir)
	before := storedRows(t, dir, archives)
	// What the step changes is what is stored.
	upper := func(_ int, recs []record.Record) error {
		for _, r := range recs {
			if m, ok := r.Fields["message"].(string); ok {
				r.Fields["message"] = strings.ToUpper(m)
			}
		}
		return nil
	}
	if err := testMigrator(upper).run(config.Input{}, nil, migrateOpts(dir, nil)); err != nil {
		t.Fatal(err)
	}
	for name, v := range versions(t, dir) {
		if v != toV {
			t.Errorf("%s at version %d, want %d", name, v, toV)
		}
	}
	after := storedRows(t, dir, archives)
	for name, rows := range before {
		got := after[name]
		if len(got) != len(rows) || len(rows) != 3 {
			t.Errorf("%s: %d rows, want %d (3)", name, len(got), len(rows))
		}
		for id, m := range rows {
			if got[id] != strings.ToUpper(m) || got[id] == m {
				t.Errorf("%s row %d: message %q, want %q", name, id, got[id], strings.ToUpper(m))
			}
		}
	}
	// The tallies cover every retained day, each record once.
	e := rawEngine(t)
	attachRO(t, e, dir, "f")
	rows, err := e.wc.QueryContext(bg, "SELECT day, n FROM f.main._fields WHERE path = 'message' ORDER BY day")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var d, n int
		rows.Scan(&d, &n)
		got = append(got, fmt.Sprintf("%d:%d", d, n))
	}
	want := []string{}
	for d := archDay - 3; d <= archDay; d++ {
		want = append(want, fmt.Sprintf("%d:3", d))
	}
	if !slices.Equal(got, want) {
		t.Errorf("message tallies %v, want %v", got, want)
	}
	noTmp(t, dir)
}

func TestMigrateRefusesNewer(t *testing.T) {
	dir := t.TempDir()
	archives := writeFolder(t, dir)
	setArchiveVersion(t, archives[1], toV+1)
	before := snapshot(t, dir)
	var out bytes.Buffer
	err := testMigrator(nil).run(config.Input{}, nil, migrateOpts(dir, &out))
	var ne *NewerSchemaError
	if !errors.As(err, &ne) {
		t.Fatalf("error %v, want a NewerSchemaError", err)
	}
	if want := (NewerSchemaError{File: archives[1], Found: toV + 1, Current: toV}); *ne != want {
		t.Errorf("error %+v, want %+v", *ne, want)
	}
	wantMsg := fmt.Sprintf("%s was written by a newer loghorn (schema %d; this loghorn reads schema %d); upgrade loghorn to open it", archives[1], toV+1, toV)
	if err.Error() != wantMsg {
		t.Errorf("message %q, want %q", err, wantMsg)
	}
	if after := snapshot(t, dir); !reflect.DeepEqual(after, before) {
		t.Error("files changed")
	}
	if out.Len() > 0 {
		t.Errorf("printed %q", out.String())
	}
	// A newer DuckDB file is refused too.
	setArchiveVersion(t, archives[1], fromV)
	setFileVersion(t, dir, toV+1)
	if err := testMigrator(nil).run(config.Input{}, nil, migrateOpts(dir, nil)); !errors.As(err, &ne) || ne.File != filepath.Join(dir, FileName) {
		t.Errorf("newer DuckDB file: %v", err)
	}
}

func TestMigrateResumesAfterFailure(t *testing.T) {
	dir := t.TempDir()
	archives := writeFolder(t, dir)
	before := storedRows(t, dir, archives)
	m := testMigrator(nil)
	m.failAfterFiles = 1
	err := m.run(config.Input{}, nil, migrateOpts(dir, nil))
	var me *MigrationError
	if !errors.As(err, &me) || me.File != archives[1] {
		t.Fatalf("error %v, want a MigrationError for %s", err, archives[1])
	}
	if !strings.HasPrefix(err.Error(), fmt.Sprintf("upgrading %s to schema %d: ", archives[1], toV)) {
		t.Errorf("message %q", err)
	}
	want := map[string]int{filepath.Base(archives[0]): toV, filepath.Base(archives[1]): fromV, filepath.Base(archives[2]): fromV, FileName: fromV}
	if got := versions(t, dir); !reflect.DeepEqual(got, want) {
		t.Errorf("versions %v, want %v", got, want)
	}
	noTmp(t, dir)
	done := mtime(t, archives[0])
	time.Sleep(10 * time.Millisecond)
	var out bytes.Buffer
	if err := testMigrator(nil).run(config.Input{}, nil, migrateOpts(dir, &out)); err != nil {
		t.Fatal(err)
	}
	for name, v := range versions(t, dir) {
		if v != toV {
			t.Errorf("%s at version %d after resuming", name, v)
		}
	}
	if !mtime(t, archives[0]).Equal(done) {
		t.Error("the migrated archive was rewritten")
	}
	if strings.Contains(out.String(), filepath.Base(archives[0])) || !strings.Contains(out.String(), " 1/3 ") {
		t.Errorf("resumed run's progress:\n%s", out.String())
	}
	if after := storedRows(t, dir, archives); !reflect.DeepEqual(after, before) {
		t.Errorf("rows %v, want %v", after, before)
	}
}

func TestMigrateFailureLeavesFileIntact(t *testing.T) {
	old := migrateBatch
	migrateBatch = 2
	t.Cleanup(func() { migrateBatch = old })
	for _, which := range []string{"archive", "file"} {
		t.Run(which, func(t *testing.T) {
			dir := t.TempDir()
			archives := writeFolder(t, dir)
			failing := archives[0]
			if which == "file" {
				// Only the DuckDB file left to migrate.
				for _, a := range archives {
					setArchiveVersion(t, a, toV)
				}
				failing = filepath.Join(dir, FileName)
			}
			before := snapshot(t, dir)
			disk := errors.New("no space left on device")
			m := testMigrator(func(batch int, _ []record.Record) error {
				if batch == 2 {
					return disk
				}
				return nil
			})
			err := m.run(config.Input{}, nil, migrateOpts(dir, nil))
			var me *MigrationError
			if !errors.As(err, &me) || me.File != failing || !errors.Is(err, disk) {
				t.Fatalf("error %v, want a MigrationError for %s wrapping %v", err, failing, disk)
			}
			after := snapshot(t, dir)
			if after[failing] != before[failing] {
				t.Errorf("%s changed", failing)
			}
			if !reflect.DeepEqual(after, before) {
				t.Error("files changed")
			}
			noTmp(t, dir)
		})
	}
}

func TestMigrateProgress(t *testing.T) {
	dir := t.TempDir()
	archives := writeFolder(t, dir)
	var out bytes.Buffer
	if err := testMigrator(nil).run(config.Input{}, nil, migrateOpts(dir, &out)); err != nil {
		t.Fatal(err)
	}
	d := `done in \S+`
	want := []string{
		fmt.Sprintf(`loghorn: upgrading stored records to schema %d \(one time\)`, toV),
		`loghorn:   1/4 ` + regexp.QuoteMeta(filepath.Base(archives[0])) + `… ` + d,
		`loghorn:   2/4 ` + regexp.QuoteMeta(filepath.Base(archives[1])) + `… ` + d,
		`loghorn:   3/4 ` + regexp.QuoteMeta(filepath.Base(archives[2])) + `… ` + d,
		// The count is DuckDB's estimate (it still counts the archived
		// days' deleted rows), not a count of the rows.
		`loghorn:   4/4 loghorn\.duckdb \(\d[\d,]* records\)… ` + d,
		`loghorn: upgrade done in \S+`,
	}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(lines) != len(want) {
		t.Fatalf("output:\n%s", out.String())
	}
	for i, w := range want {
		if !regexp.MustCompile("^" + w + "$").MatchString(lines[i]) {
			t.Errorf("line %d %q, want %s", i+1, lines[i], w)
		}
	}

	// On a terminal the line counts records, redrawn in place.
	oldBatch, oldEvery := migrateBatch, liveEvery
	migrateBatch, liveEvery = 2, 2
	t.Cleanup(func() { migrateBatch, liveEvery = oldBatch, oldEvery })
	dir = t.TempDir()
	archives = writeFolder(t, dir)
	out.Reset()
	o := migrateOpts(dir, &out)
	o.Live = true
	if err := testMigrator(nil).run(config.Input{}, nil, o); err != nil {
		t.Fatal(err)
	}
	s := out.String()
	head := "loghorn:   1/4 " + filepath.Base(archives[0]) + "…"
	for _, w := range []string{head + "\r" + head + " 2 records\x1b[K\r" + head + " done in ", " records)… 2 records\x1b[K\rloghorn:   4/4 loghorn.duckdb ("} {
		if !strings.Contains(s, w) {
			t.Errorf("live output lacks %q:\n%q", w, s)
		}
	}
	// 3 records with a redraw every 2: one redraw per file, not per record.
	if n := strings.Count(s, " records\x1b[K"); n != 4 {
		t.Errorf("%d redraws, want 4:\n%q", n, s)
	}
}

func TestReadMigrating(t *testing.T) {
	dir := t.TempDir()
	archives := writeFolder(t, dir)
	var seen []MigrationStatus
	m := testMigrator(func(int, []record.Record) error {
		st, ok := ReadMigrating(dir, time.Now())
		if !ok {
			return errors.New("no status during the migration")
		}
		seen = append(seen, st)
		return nil
	})
	if err := m.run(config.Input{}, nil, migrateOpts(dir, nil)); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 4 {
		t.Fatalf("seen %v", seen)
	}
	first := seen[0]
	if first.Done != 0 || first.Total != 4 || first.File != filepath.Base(archives[0]) || first.PID != os.Getpid() {
		t.Errorf("first status %+v", first)
	}
	if last := seen[3]; last.Done != 3 || last.File != FileName {
		t.Errorf("last status %+v", last)
	}
	if _, ok := ReadMigrating(dir, time.Now()); ok {
		t.Error("status left after the migration")
	}
	// A crashed migration's leftover is stale after two minutes.
	b := fmt.Appendf(nil, `{"pid":1,"done":1,"total":4,"file":"x","updated":%q}`, time.Now().Add(-3*time.Minute).Format(time.RFC3339Nano))
	if err := os.WriteFile(filepath.Join(dir, MigratingFile), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := ReadMigrating(dir, time.Now()); ok {
		t.Error("a 3-minute-old status counts")
	}
	if st, ok := ReadMigrating(dir, time.Now().Add(-2*time.Minute)); !ok || st.Done != 1 {
		t.Errorf("a fresh status: %+v %v", st, ok)
	}
	os.WriteFile(filepath.Join(dir, MigratingFile), []byte("{"), 0o600)
	if _, ok := ReadMigrating(dir, time.Now()); ok {
		t.Error("an unreadable status counts")
	}
}

// A crash while the store created its DuckDB file leaves a file without
// tables. It holds nothing, so it is never migrated, and the next open
// creates its tables and stamps it.
func TestMigrateSkipsFileWithoutTables(t *testing.T) {
	dir := t.TempDir()
	e := rawEngine(t)
	if err := e.exec("ATTACH " + lit(filepath.Join(dir, FileName)) + " AS c"); err != nil {
		t.Fatal(err)
	}
	if err := e.exec("DETACH c"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, FileName)); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := testMigrator(nil).run(config.Input{}, nil, migrateOpts(dir, &out)); err != nil || out.Len() > 0 {
		t.Fatalf("migrate: %v, %q", err, out.String())
	}
	openFiles(t, dir, nil).Close()
	if v := versions(t, dir)[FileName]; v != SchemaVersion {
		t.Errorf("version %d after open, want %d", v, SchemaVersion)
	}
}

// A crash leaves the DuckDB file with a write-ahead log: the read-only
// version check and the migration replay it.
func TestMigrateReadsFileWithLog(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the test copies an open database file, which Windows refuses")
	}
	src, dir := t.TempDir(), t.TempDir()
	e := openFiles(t, src, nil)
	defer e.Close()
	addSync(t, e, withSeq(logRec(t, "shop-api", "api", ""), archDay<<32+1))
	for _, name := range []string{FileName, FileName + ".wal"} {
		b, err := os.ReadFile(filepath.Join(src, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if v := versions(t, dir)[FileName]; v != fromV {
		t.Fatalf("version %d, want %d", v, fromV)
	}
	if err := testMigrator(nil).run(config.Input{}, nil, migrateOpts(dir, nil)); err != nil {
		t.Fatal(err)
	}
	if rows := storedRows(t, dir, nil)[FileName]; len(rows) != 1 || rows[archDay<<32+1] != "m" {
		t.Errorf("rows %v", rows)
	}
}

// The migration has a step from the version before its target only: a store
// with a file at an older one is refused with every file as it was, also when
// other files could be migrated.
func TestMigrateRefusesTooOld(t *testing.T) {
	dir := t.TempDir()
	archives := writeFolder(t, dir)
	setArchiveVersion(t, archives[1], fromV-1)
	before := snapshot(t, dir)
	for name, m := range map[string]migrator{
		"no step for one file": testMigrator(nil),
		"no steps":             {target: SchemaVersion},
	} {
		var out bytes.Buffer
		err := m.run(config.Input{}, nil, migrateOpts(dir, &out))
		var me *MigrationError
		if !errors.As(err, &me) || me.File != archives[1] || !strings.Contains(err.Error(), fmt.Sprintf("no migration from schema %d", fromV-1)) {
			t.Errorf("%s: error %v, want a MigrationError for %s", name, err, archives[1])
		}
		if out.Len() > 0 {
			t.Errorf("%s: printed %q", name, out.String())
		}
		if after := snapshot(t, dir); !reflect.DeepEqual(after, before) {
			t.Errorf("%s: files changed", name)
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
	archives, _, err := listArchives(filepath.Join(dir, ArchiveDir))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{FileName: "SELECT * FROM f.main.records"}
	for _, a := range archives {
		out[filepath.Base(a.path)] = "SELECT * FROM read_parquet(" + lit(a.path) + ")"
	}
	return out
}

// flagsOf is each stored row's _test, by file and _id.
func flagsOf(t *testing.T, dir string) map[string]map[int64]bool {
	t.Helper()
	e := rawEngineAttached(t, dir)
	defer detach(t, e, "f")
	out := map[string]map[int64]bool{}
	for name, src := range storedSrcs(t, dir) {
		rows, err := e.wc.QueryContext(bg, "SELECT _id, _test FROM ("+src+")")
		if err != nil {
			t.Fatal(err)
		}
		out[name] = map[int64]bool{}
		for rows.Next() {
			var id int64
			var test bool
			if err := rows.Scan(&id, &test); err != nil {
				t.Fatal(err)
			}
			out[name][id] = test
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

// TestMigrateCarriesTestFlag: a row of a test process that has no test mark
// of its own is stored with _test true, which its line can't give back; the
// migration keeps it, in an archive and in the DuckDB file.
func TestMigrateCarriesTestFlag(t *testing.T) {
	old := migrateBatch
	migrateBatch = 2
	t.Cleanup(func() { migrateBatch = old })
	dir := t.TempDir()
	var recs []record.Record
	var children []int64
	for _, day := range []int{archDay - 2, archDay} {
		const inst = `,"otel.resource.service.instance.id":"T"`
		marked := withSeq(logRec(t, "shop-api", "api", inst+`,"test.case.name":"TestCart"`), day<<32+100)
		child := withSeq(logRec(t, "shop-api", "api", inst), day<<32+101)
		if !isTestMark(marked) || isTestMark(child) {
			t.Fatal("want a test mark on the first record only")
		}
		recs = append(recs, marked, child)
		children = append(children, int64(child.Seq))
	}
	writeFolder(t, dir, recs...)
	before := flagsOf(t, dir)
	for _, id := range children {
		found := false
		for _, rows := range before {
			found = found || rows[id]
		}
		if !found {
			t.Fatalf("row %d isn't stored as test: %v", id, before)
		}
	}
	if err := testMigrator(nil).run(config.Input{}, nil, migrateOpts(dir, nil)); err != nil {
		t.Fatal(err)
	}
	if after := flagsOf(t, dir); !reflect.DeepEqual(after, before) {
		t.Errorf("_test after the migration %v, want %v", after, before)
	}
	for name, v := range versions(t, dir) {
		if v != toV {
			t.Errorf("%s at version %d, want %d", name, v, toV)
		}
	}
}

// A step that gives no _test flags fails, rather than having each record's
// own mark stored.
func TestMigrateNeedsTestFlags(t *testing.T) {
	dir := t.TempDir()
	archives := writeFolder(t, dir)
	m := migrator{target: toV, steps: []step{{from: fromV, apply: func(e *Engine, oldRows string, put func([]record.Record, []bool) error) error {
		return e.recordBatches(oldRows, func(recs []record.Record, _ []bool) error { return put(recs, nil) })
	}}}}
	err := m.run(config.Input{}, nil, migrateOpts(dir, nil))
	var me *MigrationError
	if !errors.As(err, &me) || me.File != archives[0] || !strings.Contains(err.Error(), "test flags") {
		t.Errorf("error %v, want a MigrationError about the test flags", err)
	}
}

// TestMigrateKeepsArchiveNames: a merged archive and a superseded one keep
// their names (which the journal and superseded marking read) and their
// commits.
func TestMigrateKeepsArchiveNames(t *testing.T) {
	dir := t.TempDir()
	var r warnRig
	e := r.open(t, FileOptions{Dir: dir, KeepDays: 60})
	_, name, data := mergedWithCopy(t, e)
	e.Close()
	if err := os.WriteFile(filepath.Join(dir, ArchiveDir, name), data, 0o600); err != nil {
		t.Fatal(err)
	}
	state := func() map[string]string {
		archives, _, err := listArchives(filepath.Join(dir, ArchiveDir))
		if err != nil {
			t.Fatal(err)
		}
		re := rawEngine(t)
		out := map[string]string{}
		for _, a := range archives {
			kv, err := re.archiveKV(a.path, kvCommitKey)
			if err != nil {
				t.Fatal(err)
			}
			out[filepath.Base(a.path)] = fmt.Sprint(a.superseded, kv, rowsOf(t, re, "SELECT * FROM read_parquet("+lit(a.path)+")"))
		}
		return out
	}
	before := state()
	if len(before) != 2 || !strings.HasPrefix(before[name], "true [") {
		t.Fatalf("archives %v, want the merged file and %s, superseded", before, name)
	}
	if err := testMigrator(nil).run(config.Input{}, nil, migrateOpts(dir, nil)); err != nil {
		t.Fatal(err)
	}
	if after := state(); !reflect.DeepEqual(after, before) {
		t.Errorf("after the migration:\n%v\nwant\n%v", after, before)
	}
}

// A day both archived and still in the DuckDB file (a crash between
// publishing its archive and deleting its rows): both copies migrate, and
// the tallies count each record once.
func TestMigrateDayInBothTableAndArchive(t *testing.T) {
	dir := t.TempDir()
	archives := writeFolder(t, dir)
	e := rawEngine(t)
	for _, q := range []string{
		"ATTACH " + lit(filepath.Join(dir, FileName)) + " AS s",
		"INSERT INTO s.main.records SELECT " + columnList() + " FROM read_parquet(" + lit(archives[2]) + ")",
		"DETACH s",
	} {
		if err := e.exec(q); err != nil {
			t.Fatal(err)
		}
	}
	before := storedRows(t, dir, archives)
	if n := len(before[FileName]); n != 6 {
		t.Fatalf("%d rows in the DuckDB file, want 6", n)
	}
	if err := testMigrator(nil).run(config.Input{}, nil, migrateOpts(dir, nil)); err != nil {
		t.Fatal(err)
	}
	if after := storedRows(t, dir, archives); !reflect.DeepEqual(after, before) {
		t.Errorf("rows %v, want %v", after, before)
	}
	e = rawEngineAttached(t, dir)
	var n int
	if err := e.wc.QueryRowContext(bg, "SELECT CAST(sum(n) AS BIGINT) FROM f.main._fields WHERE path = 'message'").Scan(&n); err != nil || n != 12 {
		t.Errorf("message tallied %d times (%v), want 12", n, err)
	}
}

// A row whose _raw doesn't normalize, or normalizes as another source, is
// kept, with its carried values and empty attributes.
func TestMigrateKeepsUnparseableRow(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2025, 11, 20, 3, 0, 0, 0, time.UTC)
	bad := []record.Record{
		{Seq: archDay<<32 + 100, AppKey: "shop-api", Time: at, TimeInherited: true, Source: record.SourceOtel, Raw: []byte("not json at all")},
		{Seq: archDay<<32 + 101, AppKey: "mail-worker", Time: at, Source: record.SourceLog, Raw: []byte(`{"span_id":"s","start":"2025-11-23T03:00:00Z"}`)},
	}
	writeFolder(t, dir, bad...)
	if err := testMigrator(nil).run(config.Input{}, nil, migrateOpts(dir, nil)); err != nil {
		t.Fatal(err)
	}
	e := rawEngineAttached(t, dir)
	for _, w := range bad {
		var tm time.Time
		var inherited bool
		var source, app, attrs, raw string
		if err := e.wc.QueryRowContext(bg, "SELECT _time, _time_inherited, _source, _app_key, CAST(attributes AS VARCHAR), decode(_raw) FROM f.main.records WHERE _id = ?", w.Seq).
			Scan(&tm, &inherited, &source, &app, &attrs, &raw); err != nil {
			t.Fatal(err)
		}
		if !tm.Equal(w.Time) || inherited != w.TimeInherited || source != w.SourceOrLog() || app != w.AppKey || attrs != "{}" || raw != string(w.Raw) {
			t.Errorf("row %d: %v %v %s %s %s %q", w.Seq, tm, inherited, source, app, attrs, raw)
		}
	}
}
