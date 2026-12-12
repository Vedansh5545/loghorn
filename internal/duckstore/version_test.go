package duckstore

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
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
// leaves it as it was: an older one is Migrate's to change.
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
	if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), fmt.Sprintf("schema %d", SchemaVersion-1)) || !strings.Contains(err.Error(), fmt.Sprintf("schema %d", SchemaVersion)) {
		t.Fatalf("older archive: err = %v", err)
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
