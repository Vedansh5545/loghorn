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

// writeV1Folder fills dir as the store leaves it at SchemaVersion: three
// archived days and today's rows in the DuckDB file, three records each.
// It returns the archives' paths, in listing order (oldest first).
func writeV1Folder(t *testing.T, dir string) []string {
	t.Helper()
	return writeFolder(t, dir)
}

// writeFolder is writeV1Folder with extra records added too.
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

// upperStep takes fromV to toV: every message upper case, all else kept.
// before, when set, runs before each batch's put and may fail it.
func upperStep(before func(batch int) error) step {
	return step{from: fromV, apply: func(e *Engine, oldRows string, put func([]record.Record) error) error {
		n := 0
		return e.recordBatches(oldRows, func(recs []record.Record) error {
			n++
			if before != nil {
				if err := before(n); err != nil {
					return err
				}
			}
			for _, r := range recs {
				if m, ok := r.Fields["message"].(string); ok {
					r.Fields["message"] = strings.ToUpper(m)
				}
			}
			return put(recs)
		})
	}}
}

func testMigrator(before func(int) error) migrator {
	return migrator{target: toV, steps: []step{upperStep(before)}}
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
	writeV1Folder(t, dir)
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
	archives := writeV1Folder(t, dir)
	before := storedRows(t, dir, archives)
	if err := testMigrator(nil).run(config.Input{}, nil, migrateOpts(dir, nil)); err != nil {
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
	archives := writeV1Folder(t, dir)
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
	archives := writeV1Folder(t, dir)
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
	for name, rows := range storedRows(t, dir, archives) {
		for id, m := range rows {
			if m != strings.ToUpper(m) || len(rows) != 3 {
				t.Errorf("%s row %d: %q (%d rows)", name, id, m, len(rows))
			}
		}
	}
}

func TestMigrateFailureLeavesFileIntact(t *testing.T) {
	old := migrateBatch
	migrateBatch = 2
	t.Cleanup(func() { migrateBatch = old })
	for _, which := range []string{"archive", "file"} {
		t.Run(which, func(t *testing.T) {
			dir := t.TempDir()
			archives := writeV1Folder(t, dir)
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
			m := testMigrator(func(batch int) error {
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
	archives := writeV1Folder(t, dir)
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
	archives = writeV1Folder(t, dir)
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
	archives := writeV1Folder(t, dir)
	var seen []MigrationStatus
	m := testMigrator(func(batch int) error {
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
	if rows := storedRows(t, dir, nil)[FileName]; len(rows) != 1 || rows[archDay<<32+1] != "M" {
		t.Errorf("rows %v", rows)
	}
}
