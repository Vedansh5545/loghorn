package duckstore_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/duckstore"
	"github.com/jimbeveridge/loghorn/internal/duckstore/duckstoretest"
)

const v5Day = 20415 // 2025-11-23

var v5Time = time.Date(2025, 11, 23, 10, 0, 0, 123456789, time.UTC)

// v5Case is a version 5 record and the level it has after the migration.
type v5Case struct {
	duckstoretest.V5Row
	text   string
	number int64
	own    bool // it keeps a severity of its line's own
}

// v5Cases are one record of each kind, stored on day, with _ids from first.
func v5Cases(day int64, first int64) []v5Case {
	const at = `"timestamp":"2025-11-23T10:00:00.123456789Z"`
	cases := []v5Case{
		{V5Row: duckstoretest.V5Row{Source: "log", Severity: "CRITICAL",
			Raw:        "F1123 10:00:00.123456       1 main.go:5] down",
			Attributes: `{"message":"down",` + at + `,"severity":"CRITICAL"}`}, text: "FATAL", number: 21},
		{V5Row: duckstoretest.V5Row{Source: "log", Severity: "DEBUG",
			Raw:        "10:00:00,123 [main] TRACE com.example.App - step",
			Attributes: `{"message":"step",` + at + `,"severity":"DEBUG"}`}, text: "TRACE", number: 1},
		{V5Row: duckstoretest.V5Row{Source: "log", Severity: "DEFAULT",
			Raw:        `{` + at + `,"severity":"WARN","message":"slow"}`,
			Attributes: `{"message":"slow","severity":"DEFAULT",` + at + `}`}, text: "WARN", number: 13},
		{V5Row: duckstoretest.V5Row{Source: "log", Severity: "WARNING",
			Raw:        `{"loghorn.source":"otlp","message":"slow","severity":"WARNING",` + at + `}`,
			Attributes: `{"loghorn.source":"otlp","message":"slow","severity":"WARNING",` + at + `}`}, text: "WARNING", number: 13},
		{V5Row: duckstoretest.V5Row{Source: "log", Severity: "INFO", Test: true,
			Raw:        `{` + at + `,"severity":"INFO","message":"ok","gh.job_id":"7","labels":{"schema":"github-actions"}}`,
			Attributes: `{"gh.job_id":"7","labels.schema":"github-actions","message":"ok","severity":"INFO",` + at + `}`}},
		{V5Row: duckstoretest.V5Row{Source: "log", Severity: "ERROR", Test: true,
			Raw:        `{` + at + `,"severity":"ERROR","message":"bad","gh.job_id":"7","labels":{"schema":"github-actions"}}`,
			Attributes: `{"gh.job_id":"7","labels.schema":"github-actions","message":"bad","severity":"ERROR",` + at + `}`}, text: "ERROR", number: 17},
		{V5Row: duckstoretest.V5Row{Source: "otel", Severity: "ERROR",
			Raw:        `{"trace_id":"0af7651916cd43dd8448eb211c80319c","span_id":"a000000000000001","name":"pay","start":"2025-11-23T10:00:00.123456789Z","duration_ms":5,"status":"error"}`,
			Attributes: `{"trace_id":"0af7651916cd43dd8448eb211c80319c","span_id":"a000000000000001","name":"pay","start":"2025-11-23T10:00:00.123456789Z","duration_ms":5,"status":"error","severity":"ERROR",` + at + `}`}},
		{V5Row: duckstoretest.V5Row{Source: "otel", Severity: "INFO",
			Raw:        `{"trace_id":"0af7651916cd43dd8448eb211c80319c","span_id":"a000000000000002","name":"scan","start":"2025-11-23T10:00:00.123456789Z","duration_ms":5,"attributes":{"severity":"high"}}`,
			Attributes: `{"trace_id":"0af7651916cd43dd8448eb211c80319c","span_id":"a000000000000002","name":"scan","start":"2025-11-23T10:00:00.123456789Z","duration_ms":5,"attributes.severity":"high","severity":"INFO",` + at + `}`}, own: true},
		// Marked test by its process alone, with an inherited time.
		{V5Row: duckstoretest.V5Row{Source: "log", Test: true, Inherited: true,
			Raw:        "plain words",
			Attributes: `{"loghorn.run.id":"r1","message":"plain words"}`}},
	}
	for i := range cases {
		c := &cases[i]
		c.ID, c.App, c.Time = day<<32+first+int64(i), "shop", v5Time
	}
	return cases
}

// writeV5 writes a version 5 store with v5Cases in the DuckDB file, in an
// app and a test archive of the day before, and in an archive those
// supersede. It returns every case that is read.
func writeV5(t *testing.T, dir string) []v5Case {
	t.Helper()
	split := func(cs []v5Case) (app, test []duckstoretest.V5Row) {
		for _, c := range cs {
			if c.Test {
				test = append(test, c.V5Row)
			} else {
				app = append(app, c.V5Row)
			}
		}
		return app, test
	}
	hot, archived := v5Cases(v5Day, 1), v5Cases(v5Day-1, 1)
	app, test := split(hot)
	aApp, aTest := split(archived)
	if err := duckstoretest.WriteV5(dir, append(app, test...), map[string][]duckstoretest.V5Row{
		"records-2025-11-22.app.g2.parquet":  aApp,
		"records-2025-11-22.test.g2.parquet": aTest,
		"records-2025-11-22.app.g1.parquet":  aApp[:2],
	}); err != nil {
		t.Fatal(err)
	}
	return append(hot, archived...)
}

func copyDir(t *testing.T, from string) string {
	t.Helper()
	to := filepath.Join(t.TempDir(), "copy")
	if err := os.CopyFS(to, os.DirFS(from)); err != nil {
		t.Fatal(err)
	}
	return to
}

// fileBytes is every file under dir.
func fileBytes(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	if err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		out[p] = string(b)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func migrateV5(t *testing.T, dir string) {
	t.Helper()
	if err := duckstore.Migrate(config.Input{}, nil, duckstore.MigrateOptions{Dir: dir}); err != nil {
		t.Fatal(err)
	}
}

func checkV6(t *testing.T, before, after string) (bool, string) {
	t.Helper()
	var out bytes.Buffer
	ok, err := duckstore.CheckV6(before, after, &out)
	if err != nil {
		t.Fatal(err)
	}
	return ok, out.String()
}

// execV6 runs q with dir's DuckDB file attached as f.
func execV6(t *testing.T, dir, q string) {
	t.Helper()
	db, err := sql.Open("duckdb", "")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("ATTACH '" + filepath.Join(dir, duckstore.FileName) + "' AS f; " + q + "; DETACH f"); err != nil {
		t.Fatal(err)
	}
}

func TestMigrateV5(t *testing.T) {
	dir := t.TempDir()
	cases := writeV5(t, dir)
	before := copyDir(t, dir)
	migrateV5(t, dir)

	e, err := duckstore.OpenFiles(config.Input{}, nil, duckstore.FileOptions{Dir: dir, NoMerge: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.EnsureInstances(nil); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		var text sql.NullString
		var number, ns sql.NullInt64
		var source, app, attrs, raw string
		var inherited, test bool
		if err := e.DB().QueryRow("SELECT severity_text, severity_number, epoch_ns(_time), _source, _app_key, CAST(attributes AS VARCHAR), decode(_raw), _time_inherited, _test FROM all_records WHERE _id = ?", c.ID).
			Scan(&text, &number, &ns, &source, &app, &attrs, &raw, &inherited, &test); err != nil {
			t.Fatalf("%s: %v", c.Raw, err)
		}
		if text.String != c.text || text.Valid != (c.text != "") || number.Int64 != c.number || number.Valid != (c.number != 0) {
			t.Errorf("%s: level %v %v, want %q %d", c.Raw, text, number, c.text, c.number)
		}
		if ns.Int64 != c.Time.UnixNano() || source != c.Source || app != c.App || raw != c.Raw || inherited != c.Inherited || test != c.Test {
			t.Errorf("%s: carried %v %s %s %q %v %v", c.Raw, ns, source, app, raw, inherited, test)
		}
		var f, was map[string]any
		if err := errors.Join(json.Unmarshal([]byte(attrs), &f), json.Unmarshal([]byte(c.Attributes), &was)); err != nil {
			t.Fatal(err)
		}
		if _, has := f["severity"]; has != c.own {
			t.Errorf("%s: severity in %s", c.Raw, attrs)
		}
		if f["loghorn.run.id"] != was["loghorn.run.id"] || f["message"] != was["message"] {
			t.Errorf("%s: attributes %s, want the run id and message of %s", c.Raw, attrs, c.Attributes)
		}
		// A read builds the record from its line again, with the same level.
		recs, err := e.Records(t.Context(), "_id = ?", c.ID)
		if err != nil || len(recs) != 1 {
			t.Fatalf("%s: %d records, %v", c.Raw, len(recs), err)
		}
		if got, _ := recs[0].Fields["severity_text"].(string); got != c.text {
			t.Errorf("%s: read back with severity_text %q, want %q", c.Raw, got, c.text)
		}
	}
	// The tallies are the records' (each day once), and so is the run index.
	want := map[string]int{"severity": 2, "severity_text": 10, "severity_number": 10, "message": 14}
	got := map[string]int{}
	for path := range want {
		var n int
		if err := e.DB().QueryRow("SELECT CAST(coalesce(sum(n), 0) AS BIGINT) FROM all_fields WHERE path = ?", path).Scan(&n); err != nil {
			t.Fatal(err)
		}
		got[path] = n
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("tallies %v, want %v", got, want)
	}
	var n int
	if err := e.DB().QueryRow("SELECT CAST(sum(n) AS BIGINT) FROM all_instances").Scan(&n); err != nil || n != len(cases) {
		t.Errorf("%d records in the run index (%v), want %d", n, err, len(cases))
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}

	was := fileBytes(t, before)
	ok, report := checkV6(t, before, dir)
	if !ok {
		t.Errorf("the check failed:\n%s", report)
	}
	for _, want := range []string{"Files compared: 4", "0 logs, 2 spans", "CRITICAL"} {
		if !strings.Contains(report, want) {
			t.Errorf("no %q in the report:\n%s", want, report)
		}
	}
	t.Log(report)
	if !reflect.DeepEqual(fileBytes(t, before), was) {
		t.Error("the check changed the folder before")
	}
}

func TestMigrateV5ResumesAfterFailure(t *testing.T) {
	for n := 1; n <= 3; n++ { // three archives, then the DuckDB file
		dir := t.TempDir()
		writeV5(t, dir)
		before := copyDir(t, dir)
		var me *duckstore.MigrationError
		if err := duckstore.MigrateFailingAfter(n, duckstore.MigrateOptions{Dir: dir}); !errors.As(err, &me) {
			t.Fatalf("after %d files: %v, want a MigrationError", n, err)
		}
		if ok, _ := checkV6(t, before, dir); ok {
			t.Errorf("after %d files: the check passes on a half migrated store", n)
		}
		migrateV5(t, dir)
		if ok, report := checkV6(t, before, dir); !ok {
			t.Errorf("after %d files and a second run, the check failed:\n%s", n, report)
		}
	}
}

// What the old serve has yet to finish stops the migration before it changes
// anything.
func TestMigrateV5Blocked(t *testing.T) {
	put := func(name string) func(t *testing.T, dir string) {
		return func(t *testing.T, dir string) {
			p := filepath.Join(dir, name)
			if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o700), os.WriteFile(p, []byte("{}"), 0o600)); err != nil {
				t.Fatal(err)
			}
		}
	}
	for name, c := range map[string]struct {
		setup func(t *testing.T, dir string)
		want  string
	}{
		"import part":        {put("duckdb-import/import-3.duckdb"), "import-3.duckdb"},
		"interrupted commit": {put("duckdb-archive/commit-9.json"), "commit-9.json"},
		"unfinished split": {func(t *testing.T, dir string) {
			execV6(t, dir, "INSERT INTO f.main._meta VALUES ('test_split', '1')")
		}, "not finished"},
		"mixed archive": {func(t *testing.T, dir string) {
			a := filepath.Join(dir, "duckdb-archive")
			if err := os.Rename(filepath.Join(a, "records-2025-11-22.app.g2.parquet"), filepath.Join(a, "records-2025-11-20.g2.parquet")); err != nil {
				t.Fatal(err)
			}
		}, "records-2025-11-20.g2.parquet"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeV5(t, dir)
			c.setup(t, dir)
			// Recovery would delete it.
			put("duckdb-archive/x.parquet.tmp")(t, dir)
			before := fileBytes(t, dir)
			err := duckstore.Migrate(config.Input{}, nil, duckstore.MigrateOptions{Dir: dir})
			var me *duckstore.MigrationError
			if !errors.As(err, &me) || !strings.Contains(err.Error(), c.want) {
				t.Errorf("error %v, want a MigrationError with %q", err, c.want)
			}
			if !reflect.DeepEqual(fileBytes(t, dir), before) {
				t.Error("files changed")
			}
		})
	}
}

// Each change to one migrated row, or file, fails the check.
func TestCheckV6Fails(t *testing.T) {
	src := t.TempDir()
	writeV5(t, src)
	before := copyDir(t, src)
	migrateV5(t, src)
	id := func(i int) string { return fmt.Sprint(int64(v5Day)<<32 + int64(i)) }
	set := func(q string) func(t *testing.T, dir string) {
		return func(t *testing.T, dir string) { execV6(t, dir, q) }
	}
	archive := func(dir, name string) string { return filepath.Join(dir, "duckdb-archive", name) }
	for name, c := range map[string]struct {
		change func(t *testing.T, dir string)
		want   string
	}{
		"_raw":            {set("UPDATE f.main.records SET _raw = encode('x') WHERE _id = " + id(1)), "another _raw"},
		"_time":           {set("UPDATE f.main.records SET _time = _time + INTERVAL 1 MICROSECOND WHERE _id = " + id(1)), "another _time"},
		"_time to NULL":   {set("UPDATE f.main.records SET _time = NULL WHERE _id = " + id(1)), "another _time"},
		"_time_inherited": {set("UPDATE f.main.records SET _time_inherited = NOT _time_inherited WHERE _id = " + id(1)), "another _time_inherited"},
		"_app_key":        {set("UPDATE f.main.records SET _app_key = 'x' WHERE _id = " + id(1)), "another _app_key"},
		"_source":         {set("UPDATE f.main.records SET _source = 'otel' WHERE _id = " + id(5)), "another _source"},
		"_test":           {set("UPDATE f.main.records SET _test = NOT _test WHERE _id = " + id(1)), "another _test"},
		"a row gone":      {set("DELETE FROM f.main.records WHERE _id = " + id(1)), "only in the folder before"},
		"a new row":       {set("INSERT INTO f.main.records SELECT * REPLACE (_id + 100 AS _id) FROM f.main.records WHERE _id = " + id(1)), "only in the folder after"},
		"a row twice":     {set("INSERT INTO f.main.records SELECT * FROM f.main.records WHERE _id = " + id(1)), "_id of another"},
		"a span's level":  {set("UPDATE f.main.records SET severity_number = 9 WHERE _id = " + id(7)), "spans with a level"},
		"a made severity": {set("UPDATE f.main.records SET attributes = json_merge_patch(attributes, '{\"severity\":\"INFO\"}') WHERE _id = " + id(7)), "severity their line doesn't have"},
		"a missing archive": {func(t *testing.T, dir string) {
			if err := os.Remove(archive(dir, "records-2025-11-22.test.g2.parquet")); err != nil {
				t.Fatal(err)
			}
		}, "test.g2.parquet is missing"},
		"a superseded archive": {func(t *testing.T, dir string) {
			b, err := os.ReadFile(archive(dir, "records-2025-11-22.app.g2.parquet"))
			if err := errors.Join(err, os.WriteFile(archive(dir, "records-2025-11-22.app.g3.parquet"), b, 0o600)); err != nil {
				t.Fatal(err)
			}
		}, "app.g2.parquet is superseded on one side only"},
		"an old archive": {func(t *testing.T, dir string) {
			b, err := os.ReadFile(archive(before, "records-2025-11-22.app.g2.parquet"))
			if err := errors.Join(err, os.WriteFile(archive(dir, "records-2025-11-22.app.g2.parquet"), b, 0o600)); err != nil {
				t.Fatal(err)
			}
		}, "at version 5, not 6"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := copyDir(t, src)
			c.change(t, dir)
			if ok, report := checkV6(t, before, dir); ok || !strings.Contains(report, c.want) {
				t.Errorf("passed: %v, want a failure with %q:\n%s", ok, c.want, report)
			}
		})
	}
	// The folders swapped.
	if ok, _ := checkV6(t, src, before); ok {
		t.Error("passed with the folders swapped")
	}
}

// Wide rows several times the memory limit, in an archive and in the DuckDB
// file.
func TestMigrateV5WideRowsUnderLowMemory(t *testing.T) {
	dir := t.TempDir()
	n := 20_000
	pad := strings.Repeat("x", 3000)
	wide := func(day int64) []duckstoretest.V5Row {
		rows := make([]duckstoretest.V5Row, n)
		for i := range rows {
			at := v5Time.Add(time.Duration(i) * time.Millisecond)
			line := fmt.Sprintf(`{"timestamp":%q,"severity":"WARN","message":"m%d","payload":"%s"}`, at.Format(time.RFC3339Nano), i, pad)
			rows[i] = duckstoretest.V5Row{ID: day<<32 + int64(i) + 1, Time: at, Source: "log", App: "shop", Severity: "DEFAULT", Raw: line,
				Attributes: strings.Replace(line, "WARN", "DEFAULT", 1)}
		}
		return rows
	}
	if err := duckstoretest.WriteV5(dir, wide(v5Day), map[string][]duckstoretest.V5Row{"records-2025-11-22.app.g1.parquet": wide(v5Day - 1)}); err != nil {
		t.Fatal(err)
	}
	before := copyDir(t, dir)
	duckstore.LowMemory(t, 256<<20)
	migrateV5(t, dir)
	if ok, report := checkV6(t, before, dir); !ok {
		t.Errorf("the check failed:\n%s", report)
	}
}
