package duckstore

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"

	"github.com/jimbeveridge/loghorn/internal/config"
)

// rawEngine is a bare engine for looking at stored files from outside the
// store: not hardened, no writer.
func rawEngine(t *testing.T) *Engine {
	t.Helper()
	e, err := open(config.Input{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.closeDB() })
	return e
}

// detach lets go of an attached file before another engine opens it: Linux
// and macOS allow a second attach in one process, Windows does not.
func detach(t *testing.T, e *Engine, alias string) {
	t.Helper()
	if err := e.exec("DETACH " + ident(alias)); err != nil {
		t.Fatal(err)
	}
}

// attachRO attaches dir's DuckDB file read-only as alias until the test ends.
func attachRO(t *testing.T, e *Engine, dir, alias string) {
	t.Helper()
	if err := e.exec("ATTACH " + lit(filepath.Join(dir, FileName)) + " AS " + ident(alias) + " (READ_ONLY)"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.exec("DETACH " + ident(alias)) })
}

// versions is every stored file's version, by base name.
func versions(t *testing.T, dir string) map[string]int {
	t.Helper()
	archives, err := readArchives(dir)
	if err != nil {
		t.Fatal(err)
	}
	files, err := rawEngine(t).fileVersions(dir, archives)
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

func TestNewFileIsStamped(t *testing.T) {
	dir := t.TempDir()
	openFiles(t, dir, nil).Close()
	e := rawEngine(t)
	attachRO(t, e, dir, "f")
	v, err := e.fileVersion("f")
	if err != nil {
		t.Fatal(err)
	}
	if v != SchemaVersion {
		t.Errorf("version %d, want %d", v, SchemaVersion)
	}
	var n int
	if err := e.wc.QueryRowContext(bg, "SELECT count(*) FROM f.main."+MetaTable+" WHERE key = 'schema_version'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	want := 1
	if SchemaVersion == 1 {
		want = 0 // version 1 is no stamp
	}
	if n != want {
		t.Errorf("%d schema_version rows, want %d", n, want)
	}
}

// OpenFiles refuses a DuckDB file or an archive at another version and
// leaves it as it was.
func TestOpenFilesRefusesOtherVersions(t *testing.T) {
	dir := t.TempDir()
	openFiles(t, dir, nil).Close()
	setFileVersion(t, dir, SchemaVersion+1)
	_, err := OpenFiles(config.Default().Input, nil, FileOptions{Dir: dir})
	var ne *NewerSchemaError
	if !errors.As(err, &ne) || ne.Found != SchemaVersion+1 {
		t.Fatalf("newer file: err = %v", err)
	}
	if v := versions(t, dir)[FileName]; v != SchemaVersion+1 {
		t.Errorf("refused file at version %d, want its own %d", v, SchemaVersion+1)
	}

	dir = t.TempDir()
	e := openFiles(t, dir, nil)
	twoDays(t, e)
	if err := e.Archive(archDay); err != nil {
		t.Fatal(err)
	}
	e.Close()
	path := archivePath(dir, archDay-1)
	setArchiveVersion(t, path, SchemaVersion-1)
	_, err = OpenFiles(config.Default().Input, nil, FileOptions{Dir: dir})
	var oe *OlderSchemaError
	if want := (OlderSchemaError{Dir: dir, Found: SchemaVersion - 1, Current: SchemaVersion}); !errors.As(err, &oe) || *oe != want {
		t.Fatalf("older archive: err = %v, want %+v", err, want)
	}
	if v := versions(t, dir)[filepath.Base(path)]; v != SchemaVersion-1 {
		t.Errorf("refused archive at version %d, want its own %d", v, SchemaVersion-1)
	}
}

// CheckVersions refuses a folder with any file at another version, a newer one
// first, and changes no file, not even what an interrupted commit left.
func TestCheckVersions(t *testing.T) {
	for _, c := range []struct {
		name          string
		file, archive int
		newer         string // the file a *NewerSchemaError names
		older         int    // the version an *OlderSchemaError gives
	}{
		{name: "current", file: SchemaVersion, archive: SchemaVersion},
		{name: "older", file: SchemaVersion - 1, archive: SchemaVersion - 1, older: SchemaVersion - 1},
		{name: "older file", file: SchemaVersion - 1, archive: SchemaVersion, older: SchemaVersion - 1},
		{name: "older archive", file: SchemaVersion, archive: SchemaVersion - 1, older: SchemaVersion - 1},
		{name: "newer file", file: SchemaVersion + 1, archive: SchemaVersion, newer: FileName},
		{name: "older and newer", file: SchemaVersion + 1, archive: SchemaVersion - 1, newer: FileName},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			e := openFiles(t, dir, nil)
			twoDays(t, e)
			if err := e.Archive(archDay); err != nil {
				t.Fatal(err)
			}
			e.Close()
			path := archivePath(dir, archDay-1)
			setArchiveVersion(t, path, c.archive)
			setFileVersion(t, dir, c.file)
			if err := os.WriteFile(path+".tmp", []byte("half"), 0o600); err != nil {
				t.Fatal(err)
			}
			before := snapshot(t, dir)
			err := CheckVersions(config.Input{}, nil, dir)
			var ne *NewerSchemaError
			var oe *OlderSchemaError
			switch {
			case c.newer != "":
				if !errors.As(err, &ne) || filepath.Base(ne.File) != c.newer || ne.Found != SchemaVersion+1 {
					t.Errorf("err = %v, want a NewerSchemaError for %s", err, c.newer)
				}
			case c.older != 0:
				if want := (OlderSchemaError{Dir: dir, Found: c.older, Current: SchemaVersion}); !errors.As(err, &oe) || *oe != want {
					t.Errorf("err = %v, want %+v", err, want)
				}
			case err != nil:
				t.Error(err)
			}
			if after := snapshot(t, dir); !reflect.DeepEqual(after, before) {
				t.Error("files changed")
			}
		})
	}
}

// A folder with no stored files, and a DuckDB file without tables (a crash
// while the store created it), pass, and stay as they are.
func TestCheckVersionsNothingStored(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "data")
	if err := CheckVersions(config.Input{}, nil, missing); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(missing); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the missing folder: %v", err)
	}
	dir := t.TempDir()
	e := rawEngine(t)
	if err := e.exec("ATTACH " + lit(filepath.Join(dir, FileName)) + " AS c"); err != nil {
		t.Fatal(err)
	}
	detach(t, e, "c")
	before := snapshot(t, dir)
	if len(before) != 1 {
		t.Fatalf("files %d, want the DuckDB file", len(before))
	}
	if err := CheckVersions(config.Input{}, nil, dir); err != nil {
		t.Error(err)
	}
	if !reflect.DeepEqual(snapshot(t, dir), before) {
		t.Error("files changed")
	}
	openFiles(t, dir, nil).Close()
	if v := versions(t, dir)[FileName]; v != SchemaVersion {
		t.Errorf("version %d after open, want %d", v, SchemaVersion)
	}
}

// A crash leaves the DuckDB file with a write-ahead log: the check reads the
// version through it, and leaves both files as they were.
func TestCheckVersionsReadsLog(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the test copies an open database file, which Windows refuses")
	}
	src, dir := t.TempDir(), t.TempDir()
	openFiles(t, src, nil).Close()
	e := rawEngine(t)
	if err := e.exec("ATTACH " + lit(filepath.Join(src, FileName)) + " AS s"); err != nil {
		t.Fatal(err)
	}
	if err := e.stampFile("s", SchemaVersion-1); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{FileName, FileName + ".wal"} {
		b, err := os.ReadFile(filepath.Join(src, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	before := snapshot(t, dir)
	var oe *OlderSchemaError
	if err := CheckVersions(config.Input{}, nil, dir); !errors.As(err, &oe) || oe.Found != SchemaVersion-1 {
		t.Errorf("err = %v, want an OlderSchemaError", err)
	}
	if !reflect.DeepEqual(snapshot(t, dir), before) {
		t.Error("files changed")
	}
}

func TestArchiveIsStamped(t *testing.T) {
	dir := t.TempDir()
	e := openFiles(t, dir, nil)
	twoDays(t, e)
	if err := e.Archive(archDay); err != nil {
		t.Fatal(err)
	}
	e.Close()
	path := archivePath(dir, archDay-1)
	r := rawEngine(t)
	v, err := r.archiveVersion(path)
	if err != nil {
		t.Fatal(err)
	}
	if v != SchemaVersion {
		t.Errorf("version %d, want %d", v, SchemaVersion)
	}
	var n int
	if err := r.wc.QueryRowContext(bg, "SELECT count(*) FROM parquet_kv_metadata("+lit(path)+") WHERE key = CAST("+lit(kvVersionKey)+" AS BLOB)").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if want := map[bool]int{true: 0, false: 1}[SchemaVersion == 1]; n != want {
		t.Errorf("%d %s keys, want %d", n, kvVersionKey, want)
	}
}
