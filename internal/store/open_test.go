package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/adapter"
	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/duckstore"
	"github.com/jimbeveridge/loghorn/internal/duckstore/duckstoretest"
	"github.com/jimbeveridge/loghorn/internal/record"
)

var dayNow = time.Date(2026, 11, 23, 12, 0, 0, 0, time.Local)

func logLine(i int, day time.Time) string {
	return fmt.Sprintf(`{"timestamp":%q,"severity":"INFO","message":"m%d","labels":{"schema":"api"},"n":%d}`, day.Add(time.Duration(i)*time.Minute).UTC().Format(time.RFC3339), i, i)
}

func writeText(t *testing.T, dir, name string, mtime time.Time, lines ...string) {
	t.Helper()
	p := filepath.Join(dir, name)
	f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(strings.Join(lines, "\n") + "\n")
	f.Close()
	if err := os.Chtimes(p, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

// textDir is a .loghorn with yesterday's archive and today's current logs
// and spans.
func textDir(t *testing.T) string {
	dir := t.TempDir()
	y := dayNow.AddDate(0, 0, -1)
	writeText(t, dir, "loghorn-2026-11-22.log", y, logLine(1, y), logLine(2, y))
	writeText(t, dir, "loghorn.log", dayNow.Add(-time.Hour), logLine(3, dayNow), logLine(4, dayNow), logLine(5, dayNow))
	writeText(t, dir, "loghorn.traces.jsonl", dayNow.Add(-time.Hour),
		`{"trace_id":"0000000000000000000000000000000a","span_id":"000000000000000b","name":"q","kind":"client","start":"2026-11-23T10:00:00Z","end":"2026-11-23T10:00:01Z","duration_ms":1,"attributes":{"db.system":"sqlite"},"service.name":"s"}`)
	return dir
}

type opened struct {
	s     *Store
	warns []string
}

func openStore(t *testing.T, dir string, mode Mode) *opened {
	t.Helper()
	o := &opened{}
	s, err := Open(Options{Mode: mode, Dir: dir, Input: config.Input{},
		Now: func() time.Time { return dayNow }, Warn: func(m string) { o.warns = append(o.warns, m) }})
	if err != nil {
		t.Fatal(err)
	}
	o.s = s
	return o
}

func total(s *Store) int {
	in, _ := s.Info()
	return in.Count
}

// TestFirstOpenImportsTextOnce: the first writer imports the retained
// days' text; later opens find the records in the files.
func TestFirstOpenImportsTextOnce(t *testing.T) {
	dir := textDir(t)
	w := openStore(t, dir, ModeLive)
	if n := total(w.s); n != 6 {
		t.Fatalf("first open: %d records, want 6", n)
	}
	ids := seqs(w.s)
	w.s.Close()
	noText(t, dir)
	again := openStore(t, dir, ModeLive)
	defer again.s.Close()
	if n := total(again.s); n != 6 {
		t.Errorf("second open: %d records, want 6 (nothing imported twice)", n)
	}
	if got := seqs(again.s); !reflect.DeepEqual(got, ids) {
		t.Errorf("ids changed: %v, want %v", got, ids)
	}
	again.s.Add(logRecord(t, logLine(9, dayNow)), dayNow)
	if got := seqs(again.s); got[len(got)-1] != DayNumber(dayNow)<<32+5 {
		t.Errorf("next id %d continues today's sequence? want %d", got[len(got)-1], DayNumber(dayNow)<<32+5)
	}
}

func seqs(s *Store) []int {
	var out []int
	for _, r := range s.Records() {
		out = append(out, r.Seq)
	}
	return out
}

// noText fails unless dir holds no text logs and no import mark.
func noText(t *testing.T, dir string) {
	t.Helper()
	for _, n := range []string{"loghorn.log", "loghorn-2026-11-22.log", "loghorn-2026-11-21.log", "loghorn.traces.jsonl", importedMark} {
		if _, err := os.Stat(filepath.Join(dir, n)); err == nil {
			t.Errorf("%s is still there", n)
		}
	}
}

// messages counts each record's message.
func messages(s *Store) map[string]int {
	m := map[string]int{}
	for _, r := range s.Records() {
		msg, ok := r.Fields["message"]
		if !ok {
			msg = r.Fields["name"] // a span
		}
		m[fmt.Sprint(msg)]++
	}
	return m
}

// TestUpgradeTextUnmarked: files without the imported mark hold a partial
// import, which is thrown away and done again from the text one last time;
// then the text goes.
func TestUpgradeTextUnmarked(t *testing.T) {
	dir := textDir(t)
	e, err := duckstore.OpenFiles(config.Input{}, nil, duckstore.FileOptions{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	e.Add(logRecord(t, logLine(1, dayNow)))
	// A stored record of a day the text holds: the upgrade's archive pass
	// exports it to a .g<N> file, which the import must replace.
	y := logRecord(t, logLine(2, dayNow.AddDate(0, 0, -1)))
	y.Seq = DayNumber(dayNow.AddDate(0, 0, -1))<<32 + 1
	e.Add(y)
	e.Close()
	w := openStore(t, dir, ModeLive)
	defer w.s.Close()
	want := map[string]int{"m1": 1, "m2": 1, "m3": 1, "m4": 1, "m5": 1, "q": 1}
	if got := messages(w.s); !reflect.DeepEqual(got, want) {
		t.Errorf("records = %v, want the text's, each once: %v", got, want)
	}
	noText(t, dir)
}

// TestUpgradeTextMarked: files marked imported already hold the text's
// records: the text is deleted, nothing is imported again, and the mark goes.
func TestUpgradeTextMarked(t *testing.T) {
	dir := textDir(t)
	openStore(t, dir, ModeLive).s.Close() // imports the text, deletes it
	copyText(t, dir)
	markImported(t, dir)
	w := openStore(t, dir, ModeLive)
	defer w.s.Close()
	want := map[string]int{"m1": 1, "m2": 1, "m3": 1, "m4": 1, "m5": 1, "q": 1}
	if got := messages(w.s); !reflect.DeepEqual(got, want) {
		t.Errorf("records = %v, want %v", got, want)
	}
	noText(t, dir)
}

// copyText writes textDir's files into dir.
func copyText(t *testing.T, dir string) {
	t.Helper()
	src := textDir(t)
	entries, _ := os.ReadDir(src)
	for _, en := range entries {
		b, err := os.ReadFile(filepath.Join(src, en.Name()))
		if err != nil {
			t.Fatal(err)
		}
		fi, _ := en.Info()
		writeText(t, dir, en.Name(), fi.ModTime(), strings.TrimSuffix(string(b), "\n"))
	}
}

// TestUpgradeTextKeepsOlderDays: the unmarked upgrade replaces only the
// days the text has; a stored day the text no longer has (pruned sooner
// than the archive) is kept.
func TestUpgradeTextKeepsOlderDays(t *testing.T) {
	dir := t.TempDir()
	d2 := dayNow.AddDate(0, 0, -2)
	s, err := Open(Options{Mode: ModeLive, Dir: dir, Now: func() time.Time { return d2 }, Warn: func(string) {}})
	if err != nil {
		t.Fatal(err)
	}
	s.Add(logRecord(t, logLine(7, d2)), d2)
	s.Close() // unclean in the old protocol's terms: no mark
	copyText(t, dir)
	w := openStore(t, dir, ModeLive)
	defer w.s.Close()
	want := map[string]int{"m1": 1, "m2": 1, "m3": 1, "m4": 1, "m5": 1, "m7": 1, "q": 1}
	if got := messages(w.s); !reflect.DeepEqual(got, want) {
		t.Errorf("records = %v, want %v", got, want)
	}
	noText(t, dir)
}

// TestOpenNoTextImport: with no text logs, an open leaves the stored
// records alone, though nothing marks them imported.
func TestOpenNoTextImport(t *testing.T) {
	dir := t.TempDir()
	e, err := duckstore.OpenFiles(config.Input{}, nil, duckstore.FileOptions{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	r := logRecord(t, logLine(1, dayNow))
	r.Seq = DayNumber(dayNow)<<32 + 1
	e.Add(r)
	e.Close()
	for range 2 {
		w := openStore(t, dir, ModeLive)
		if got := messages(w.s); !reflect.DeepEqual(got, map[string]int{"m1": 1}) {
			t.Errorf("records = %v, want the stored m1", got)
		}
		w.s.Close()
	}
}

// TestRecordsPersistWithoutText: the files, not the text, hold the records
// once imported.
func TestRecordsPersistWithoutText(t *testing.T) {
	dir := t.TempDir()
	w := openStore(t, dir, ModeLive)
	w.s.Add(logRecord(t, logLine(1, dayNow)), dayNow)
	w.s.Add(logRecord(t, logLine(2, dayNow)), dayNow)
	w.s.Close()
	again := openStore(t, dir, ModeLive)
	defer again.s.Close()
	if n := total(again.s); n != 2 {
		t.Errorf("records = %d, want 2", n)
	}
}

// An imported day's untimed records take times from that day only: leading
// ones get their own day's first time, and a day with no time at all keeps
// its records untimed rather than leaving them pending.
func TestImportedDayTimesComeFromThatDay(t *testing.T) {
	dir := t.TempDir()
	untimed := `{"severity":"INFO","message":"u","labels":{"schema":"api"}}`
	d2 := dayNow.AddDate(0, 0, -2)
	y := dayNow.AddDate(0, 0, -1)
	writeText(t, dir, "loghorn-2026-11-21.log", d2, untimed)
	writeText(t, dir, "loghorn-2026-11-22.log", y, logLine(1, y))
	writeText(t, dir, "loghorn.log", dayNow.Add(-time.Hour), untimed, logLine(4, dayNow))
	o := openStore(t, dir, ModeLive)
	defer o.s.Close()
	want := map[int]time.Time{
		DayNumber(d2):     {},
		DayNumber(y):      y.Add(time.Minute).UTC(),
		DayNumber(dayNow): dayNow.Add(4 * time.Minute).UTC(),
	}
	for _, r := range o.s.Records() {
		if r.Fields["message"] != "u" {
			continue
		}
		d := r.Seq >> 32
		if !r.Time.Equal(want[d]) {
			t.Errorf("untimed record of day %d has time %v, want %v", d, r.Time, want[d])
		}
	}
	o.s.mu.Lock()
	defer o.s.mu.Unlock()
	if len(o.s.pending) != 0 {
		t.Errorf("%d records still pending after the import", len(o.s.pending))
	}
}

func logRecord(t *testing.T, line string) record.Record {
	t.Helper()
	r, ok := record.Normalize(adapter.New(config.Input{}).ParseLine([]byte(line)), config.Input{})
	if !ok {
		t.Fatalf("not a record: %s", line)
	}
	return r
}

// TestWriterArchivesClosedDays: opening the files archives the days before
// today to Parquet; the records read the same.
func TestWriterArchivesClosedDays(t *testing.T) {
	dir := textDir(t)
	w := openStore(t, dir, ModeLive)
	defer w.s.Close()
	if m, _ := filepath.Glob(filepath.Join(dir, duckstore.ArchiveDir, "records-2026-11-22.app.g*.parquet")); len(m) != 1 {
		t.Errorf("yesterday's archive: %v", m)
	}
	if n := total(w.s); n != 6 {
		t.Errorf("records = %d, want 6", n)
	}
	if m, _ := filepath.Glob(filepath.Join(dir, duckstore.ArchiveDir, "records-2026-11-23*")); len(m) != 0 {
		t.Errorf("today was archived: %v", m)
	}
}

// TestPartialImportIsNotMarked: a day whose text can't be read fails the
// open and keeps the text, unmarked, so the next writer imports again
// (review: Important 3).
func TestPartialImportIsNotMarked(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("chmod can't make a file unreadable on Windows")
	}
	dir := textDir(t)
	y := filepath.Join(dir, "loghorn-2026-11-22.log")
	if err := os.Chmod(y, 0); err != nil {
		t.Fatal(err)
	}
	if s, err := Open(Options{Mode: ModeLive, Dir: dir, Now: func() time.Time { return dayNow }, Warn: func(string) {}}); err == nil {
		s.Close()
		t.Fatal("a partial import opened")
	}
	if _, err := os.Stat(filepath.Join(dir, importedMark)); err == nil {
		t.Error("a partial import was marked complete")
	}
	if _, err := os.Stat(filepath.Join(dir, "loghorn.log")); err != nil {
		t.Errorf("a partial import deleted the text: %v", err)
	}
	os.Chmod(y, 0o600)
	again := openStore(t, dir, ModeLive)
	defer again.s.Close()
	if n := total(again.s); n != 6 {
		t.Errorf("after the retry: %d records, want 6", n)
	}
	noText(t, dir)
}

// TestIDsAfterTheClockStepsBack: records stored for a later day while the
// clock was ahead keep their ids when the clock comes back and reaches that
// day again: the day's sequence continues from the stored ids (review §4).
func TestIDsAfterTheClockStepsBack(t *testing.T) {
	dir := t.TempDir()
	ahead := dayNow.AddDate(0, 0, 1)
	now := ahead
	open := func() *Store {
		s, err := Open(Options{Mode: ModeLive, Dir: dir, Now: func() time.Time { return now }, Warn: func(string) {}})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := open()
	s.Add(logRecord(t, logLine(1, ahead)), ahead)
	s.Close()
	now = dayNow // the clock was ahead and is set back
	s = open()
	defer s.Close()
	now = ahead
	s.Add(logRecord(t, logLine(2, ahead)), ahead)
	got := seqs(s)
	if len(got) != 2 || got[0] == got[1] {
		t.Fatalf("ids %v, want two distinct", got)
	}
}

// v1Folder writes dir's stored files as schema 1 left them: two of today's
// records in the DuckDB file and one of yesterday's in an archive.
func v1Folder(t *testing.T, dir string) {
	t.Helper()
	y := dayNow.AddDate(0, 0, -1)
	row := func(i int, day time.Time) duckstoretest.V1Row {
		return duckstoretest.V1Row{Time: day.Add(time.Duration(i) * time.Minute), Source: "log", Service: "default", Stream: "api", Raw: logLine(i, day)}
	}
	if err := duckstoretest.WriteV1(dir, []duckstoretest.V1Row{row(3, dayNow), row(4, dayNow)},
		map[time.Time][]duckstoretest.V1Row{y: {row(1, y)}}); err != nil {
		t.Fatal(err)
	}
}

func markImported(t *testing.T, dir string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, importedMark), nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestOpenMigratesStoredFiles: stored files are migrated, not thrown away,
// before they are opened; Progress gets the upgrade's lines.
func TestOpenMigratesStoredFiles(t *testing.T) {
	dir := t.TempDir()
	v1Folder(t, dir)
	var progress strings.Builder
	s, err := Open(Options{Mode: ModeLive, Dir: dir, Now: func() time.Time { return dayNow },
		Warn: func(string) {}, Progress: &progress})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if n := total(s); n != 3 {
		t.Errorf("records = %d, want the 3 stored (none from text)", n)
	}
	var msgs []string
	for _, r := range s.Records() {
		msgs = append(msgs, fmt.Sprint(r.Fields["message"]))
	}
	if want := []string{"m1", "m3", "m4"}; !reflect.DeepEqual(msgs, want) {
		t.Errorf("messages = %v, want %v", msgs, want)
	}
	if !strings.Contains(progress.String(), fmt.Sprintf("upgrading stored records to schema %d", duckstore.SchemaVersion)) || !strings.Contains(progress.String(), "upgrade done") {
		t.Errorf("progress = %q, want the header and the done line", progress.String())
	}
}

// TestOpenClearsStaleUnimported: stale files not marked imported are
// migrated, then the text's days in them are replaced from the text,
// plain-text lines included.
func TestOpenClearsStaleUnimported(t *testing.T) {
	dir := textDir(t)
	writeText(t, dir, "loghorn.log", dayNow.Add(-time.Hour), "plain text line")
	v1Folder(t, dir)
	var progress strings.Builder
	s, err := Open(Options{Mode: ModeLive, Dir: dir, Now: func() time.Time { return dayNow },
		Warn: func(string) {}, Progress: &progress})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if n := total(s); n != 7 {
		t.Errorf("records = %d, want the text's 7", n)
	}
	plain := false
	for _, r := range s.Records() {
		plain = plain || r.Fields["message"] == "plain text line"
	}
	if !plain {
		t.Error("the plain-text line wasn't imported")
	}
}

// TestOpenRefusesNewer: a file from a newer loghorn fails the open, with
// unimported text logs beside it or not, and nothing is removed.
func TestOpenRefusesNewer(t *testing.T) {
	for _, text := range []bool{true, false} {
		t.Run(fmt.Sprint("text=", text), func(t *testing.T) {
			dir := t.TempDir()
			if text {
				dir = textDir(t)
			}
			v1Folder(t, dir)
			arch := duckstoretest.ArchivePath(dir, dayNow.AddDate(0, 0, -1))
			if err := duckstoretest.StampArchive(arch, duckstore.SchemaVersion+1); err != nil {
				t.Fatal(err)
			}
			_, err := Open(Options{Mode: ModeLive, Dir: dir, Now: func() time.Time { return dayNow }, Warn: func(string) {}})
			var ne *duckstore.NewerSchemaError
			if !errors.As(err, &ne) {
				t.Fatalf("err = %v, want a *NewerSchemaError", err)
			}
			paths := []string{arch, filepath.Join(dir, duckstore.FileName)}
			if text {
				paths = append(paths, filepath.Join(dir, "loghorn.log"))
			}
			for _, p := range paths {
				if _, err := os.Stat(p); err != nil {
					t.Errorf("%s: %v", p, err)
				}
			}
		})
	}
}

// fileQuery runs q on the closed store's database file in dir and returns
// its rows as text, one line per row, columns joined by "|".
func fileQuery(t *testing.T, dir, q string) []string {
	t.Helper()
	db, err := sql.Open("duckdb", filepath.Join(dir, duckstore.FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query(q)
	if err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	defer rows.Close()
	cols, _ := rows.Columns()
	var out []string
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		parts := make([]string, len(vals))
		for i, v := range vals {
			parts[i] = fmt.Sprint(v)
		}
		out = append(out, strings.Join(parts, "|"))
	}
	return out
}

// openWith opens the store over dir with run attributes, returning what it
// printed as progress.
func openWith(t *testing.T, dir string, attrs map[string]string) string {
	t.Helper()
	var progress strings.Builder
	s, err := Open(Options{Mode: ModeLive, Dir: dir, Now: func() time.Time { return dayNow },
		Warn: func(m string) {
			if strings.Contains(m, "indexing") {
				t.Errorf("warning: %s", m)
			}
		}, Progress: &progress, RunAttrs: attrs})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	return progress.String()
}

// TestEnsureInstancesOnUpgrade: a file from an older loghorn, with no
// _instances, is indexed at the next open, once.
func TestEnsureInstancesOnUpgrade(t *testing.T) {
	dir := textDir(t)
	if p := openWith(t, dir, nil); p != "" {
		t.Errorf("first open printed %q", p)
	}
	fileQuery(t, dir, "DROP TABLE _instances")
	p := openWith(t, dir, nil)
	if !strings.Contains(p, "loghorn: indexing runs in 6 records…\n") || !strings.Contains(p, "loghorn: indexed runs in ") {
		t.Errorf("progress %q, want both lines", p)
	}
	if got := fileQuery(t, dir, "SELECT sum(n) FROM _instances"); !reflect.DeepEqual(got, []string{"6"}) {
		t.Errorf("indexed %v records, want 6", got)
	}
	if p := openWith(t, dir, nil); p != "" {
		t.Errorf("third open printed %q, want no rebuild", p)
	}
}

// TestEnsureInstancesOnConfigChange: a new run attribute rebuilds the index
// with run values; the same one again doesn't.
func TestEnsureInstancesOnConfigChange(t *testing.T) {
	dir := t.TempDir()
	writeText(t, dir, "loghorn.log", dayNow.Add(-time.Hour),
		`{"timestamp":"2026-11-23T10:00:00Z","message":"m","service.namespace":"shop","service.instance.id":"A","acme.run.id":"r1"}`)
	openWith(t, dir, nil)
	q := "SELECT app_key, key, run_value FROM _instances"
	if got := fileQuery(t, dir, q); !reflect.DeepEqual(got, []string{"shop|A|<nil>"}) {
		t.Fatalf("before: %v", got)
	}
	attrs := map[string]string{"shop": "acme.run.id"}
	if p := openWith(t, dir, attrs); !strings.Contains(p, "indexed runs") {
		t.Errorf("progress %q, want a rebuild", p)
	}
	if got := fileQuery(t, dir, q); !reflect.DeepEqual(got, []string{"shop|A|r1"}) {
		t.Errorf("after: %v", got)
	}
	if p := openWith(t, dir, map[string]string{"shop": "acme.run.id"}); p != "" {
		t.Errorf("same config printed %q, want no rebuild", p)
	}
}

// TestOldInstancesGainTestColumn: a file whose _instances predates env_key
// (older stamps, with or without the test and test_run columns) has it
// replaced at open, rebuilt from its records, and is stamped "instances 6".
func TestOldInstancesGainTestColumn(t *testing.T) {
	dir := t.TempDir()
	writeText(t, dir, "loghorn.log", dayNow.Add(-time.Hour),
		`{"timestamp":"2026-11-23T10:00:00Z","message":"m","service.namespace":"shop","service.instance.id":"A","test.case.name":"TestCart","test.run.id":"T1"}`,
		`{"timestamp":"2026-11-23T10:00:01Z","message":"m","service.namespace":"shop","service.instance.id":"B"}`)
	openWith(t, dir, nil)
	const base = `CREATE TABLE _instances (kind VARCHAR, key VARCHAR, app_key VARCHAR, host VARCHAR, repo VARCHAR, branch VARCHAR, env VARCHAR, service VARCHAR, "commit" VARCHAR, pid BIGINT, run_value VARCHAR, day INTEGER, first_time TIMESTAMP_NS, last_time TIMESTAMP_NS, first_id BIGINT, last_id BIGINT, n BIGINT`
	for _, old := range []struct{ stamp, ddl string }{
		{"instances 2", base + `, PRIMARY KEY (kind, key))`},
		{"instances 3", base + `, test BOOLEAN DEFAULT false, PRIMARY KEY (kind, key))`},
		{"instances 4", base + `, test BOOLEAN DEFAULT false, test_run VARCHAR, PRIMARY KEY (kind, key))`},
	} {
		fileQuery(t, dir, "DROP TABLE _instances")
		fileQuery(t, dir, old.ddl)
		fileQuery(t, dir, "UPDATE _meta SET value = '"+old.stamp+"' WHERE key = 'instances_config'")
		if p := openWith(t, dir, nil); !strings.Contains(p, "indexed runs") {
			t.Errorf("%s: progress %q, want a rebuild", old.stamp, p)
		}
		if got := fileQuery(t, dir, "SELECT key, test, coalesce(test_run, '-') FROM _instances ORDER BY key"); !reflect.DeepEqual(got, []string{"A|true|T1", "B|false|-"}) {
			t.Errorf("%s: test columns %v", old.stamp, got)
		}
		if got := fileQuery(t, dir, "SELECT value FROM _meta WHERE key = 'instances_config'"); !reflect.DeepEqual(got, []string{"instances 6"}) {
			t.Errorf("%s: stamp %v", old.stamp, got)
		}
		if p := openWith(t, dir, nil); p != "" {
			t.Errorf("%s: next open printed %q, want no rebuild", old.stamp, p)
		}
	}
}

// TestMigrateV4StoreToV5EndToEnd: a v4 folder (DuckDB file with today's hot
// rows and an _instances built by the v4 rules; archives: a shared+producer
// day, a merged week with a late day, a legacy day) -> store.Open -> no
// error; records in app mode + test mode == records before; the archive dir
// has no untagged name; EnsureInstances rebuilt the index (stamp "instances
// 6", test = bool_or(_test) over the process); a second Open migrates
// nothing.
func TestMigrateV4StoreToV5EndToEnd(t *testing.T) {
	dir := t.TempDir()
	today := DayNumber(dayNow)
	at := func(day int, m time.Duration) time.Time {
		return time.Unix(int64(day)*86400, 0).UTC().Add(m * time.Minute)
	}
	var recs []record.Record
	rec := func(day, n int, ts time.Time, kv ...any) {
		f := map[string]any{"message": "m"}
		for i := 0; i+1 < len(kv); i += 2 {
			f[kv[i].(string)] = kv[i+1]
		}
		recs = append(recs, record.Record{Seq: day<<32 + n, AppKey: "shop", Time: ts, Fields: f, Raw: []byte(fmt.Sprintf("r %d %d", day, n))})
	}
	ids := func(day int, ns ...int) string {
		var q []string
		for _, n := range ns {
			q = append(q, fmt.Sprint(int64(day)<<32+int64(n)))
		}
		return "_id IN (" + strings.Join(q, ", ") + ")"
	}
	name := func(first, last int, mid string) string {
		n := "records-" + time.Unix(int64(first)*86400, 0).UTC().Format("2006-01-02")
		if last != first {
			n += "_" + time.Unix(int64(last)*86400, 0).UTC().Format("2006-01-02")
		}
		return n + mid + ".parquet"
	}
	inst := func(id string) []any {
		return []any{"otel.resource.service.instance.id", id, "otel.resource.service.name", "shop-api"}
	}
	pid := []any{"otel.resource.process.pid", json.Number("42"), "otel.resource.host.name", "laptop", "otel.resource.service.name", "shop-worker"}
	// A merged week: an app instance A and a test instance T each day.
	w1, w7 := today-12, today-6
	var week []string
	for d := w1; d <= w7; d++ {
		rec(d, 1, at(d, 600), inst("A")...)
		rec(d, 2, at(d, 600), append(inst("T"), "test.case.name", "TestCart")...)
		week = append(week, "("+ids(d, 1, 2)+")")
	}
	// A late day of the week: a new row, and one the merged file holds too.
	w3 := w1 + 2
	rec(w3, 3, at(w3, 700), inst("A")...)
	// A shared and a producer file of one day: P's child there, its test
	// span hot today.
	p := today - 3
	rec(p, 1, at(p, 600), inst("A")...)
	rec(p, 2, at(p, 601), inst("A")...)
	rec(p, 3, at(p, 600), inst("P")...)
	// A legacy file of yesterday: a pid's test span before midnight, the
	// pid's next row hot after it.
	y := today - 1
	rec(y, 1, at(y, 24*60-10), append(slices.Clone(pid), "test.case.name", "TestCart")...)
	rec(today, 1, at(today, 10), pid...)
	rec(today, 2, at(today, 60), append(inst("P"), "test.case.name", "TestCart")...)
	rec(today, 3, at(today, 60), inst("A")...)
	e, err := duckstore.OpenFiles(config.Input{}, nil, duckstore.FileOptions{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recs {
		e.Add(r)
	}
	if !e.Sync(time.Minute) {
		t.Fatal("sync timed out")
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	if err := duckstoretest.WriteV4(dir, []duckstoretest.MixedFile{
		{Name: name(w1, w7, ".g5"), Cond: strings.Join(week, " OR ")},
		{Name: name(w3, w3, ".g8"), Cond: ids(w3, 2, 3)},
		{Name: name(p, p, ".g3"), Cond: ids(p, 1, 2)},
		{Name: name(p, p, ".0123456789ab.g3"), Cond: ids(p, 3)},
		{Name: name(y, y, ""), Cond: ids(y, 1)},
	}); err != nil {
		t.Fatal(err)
	}
	// Test rows: T's, P's (the child by the process rule) and the pid's.
	const total, wantTests = 7*2 + 1 + 3 + 1 + 3, 7 + 2 + 2
	var progress strings.Builder
	open := func() {
		t.Helper()
		s, err := Open(Options{Mode: ModeLive, Dir: dir, Now: func() time.Time { return dayNow }, Warn: func(string) {}, Progress: &progress})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
	open()
	for _, want := range []string{"upgrading stored records to schema 5", "(split)", "upgrade done", "indexed runs"} {
		if !strings.Contains(progress.String(), want) {
			t.Errorf("progress %q, want %q", progress.String(), want)
		}
	}
	names, err := filepath.Glob(filepath.Join(dir, duckstore.ArchiveDir, "records-*"))
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		if b := filepath.Base(n); !strings.Contains(b, ".app.") && !strings.Contains(b, ".test.") {
			t.Errorf("untagged %s left", b)
		}
	}
	if got := fileQuery(t, dir, "SELECT value FROM _meta WHERE key = 'instances_config'"); !reflect.DeepEqual(got, []string{"instances 6"}) {
		t.Errorf("stamp %v", got)
	}
	if got := fileQuery(t, dir, "SELECT key, bool_and(test), bool_or(test) FROM _instances WHERE kind = 'instance' GROUP BY key ORDER BY key"); !reflect.DeepEqual(got, []string{"A|false|false", "P|true|true", "T|true|true"}) {
		t.Errorf("instances %v", got)
	}
	if got := fileQuery(t, dir, "SELECT bool_and(test) FROM _instances WHERE kind = 'pid'"); !reflect.DeepEqual(got, []string{"true"}) {
		t.Errorf("pid sessions test %v", got)
	}
	r, err := duckstore.OpenFiles(config.Input{}, nil, duckstore.FileOptions{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	var n [2]int
	for i, test := range []bool{false, true} {
		if err := r.DB().QueryRow("SELECT count(*) FROM " + duckstore.RecordsView(test)).Scan(&n[i]); err != nil {
			t.Fatal(err)
		}
	}
	r.Close()
	if n[0]+n[1] != total || n[1] != wantTests {
		t.Errorf("app %d + test %d records, want %d with %d test", n[0], n[1], total, wantTests)
	}
	progress.Reset()
	open()
	if progress.Len() > 0 {
		t.Errorf("second open printed %q", progress.String())
	}
}

const timeOnlyLine = "11:00:00.000 [main] INFO  com.example.App - started"

// A stored line with no date is dated from its file's modification time, by
// Preload and by the upgrade from text logs.
func TestStoredFileModTime(t *testing.T) {
	y := dayNow.AddDate(0, 0, -1)
	want := time.Date(2026, 11, 22, 11, 0, 0, 0, time.Local)
	check := func(t *testing.T, s *Store) {
		t.Helper()
		recs := s.Records()
		if len(recs) != 1 || !recs[0].Time.Equal(want) {
			t.Errorf("stored %+v, want one record at %v", recs, want)
		}
	}
	t.Run("upgrade", func(t *testing.T) {
		dir := t.TempDir()
		writeText(t, dir, "loghorn-2026-11-22.log", y, timeOnlyLine)
		o := openStore(t, dir, ModeLive)
		defer o.s.Close()
		check(t, o.s)
	})
	t.Run("preload", func(t *testing.T) {
		dir := t.TempDir()
		writeText(t, dir, "app.log", y, timeOnlyLine)
		o := openStore(t, t.TempDir(), ModeLive)
		defer o.s.Close()
		if err := Preload(o.s, []string{filepath.Join(dir, "app.log")}, config.Input{}); err != nil {
			t.Fatal(err)
		}
		check(t, o.s)
	})
}
