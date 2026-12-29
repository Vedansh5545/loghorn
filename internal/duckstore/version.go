package duckstore

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// SchemaVersion is the layout of the stored records this loghorn writes and
// reads: the DuckDB file's tables and the Parquet archives. A file at an
// older version is migrated (Migrate) before the store opens; a file at a
// newer one stops loghorn (NewerSchemaError). A test that needs a newer
// schema uses SchemaVersion+1, never a literal, or the next bump breaks it.
const SchemaVersion = 6

// MetaTable, in the DuckDB file, holds the file's schema version under the
// key schema_version. A file without it, or without that key, is version 1:
// version 1 is never written as a stamp.
const MetaTable = "_meta"

// kvVersionKey is the Parquet key-value metadata key holding an archive's
// schema version. An archive without it is version 1.
const kvVersionKey = "loghorn.schema_version"

// NewerSchemaError says a stored file was written by a newer loghorn.
type NewerSchemaError struct {
	File           string
	Found, Current int
}

func (e *NewerSchemaError) Error() string {
	return fmt.Sprintf("%s was written by a newer loghorn (schema %d; this loghorn reads schema %d); upgrade loghorn to open it", e.File, e.Found, e.Current)
}

// MigrationError says a stored file could not be migrated. The file is left
// as it was, so the next start tries again.
type MigrationError struct {
	File string
	Err  error
	to   int // the version migrated to; 0: SchemaVersion
}

func (e *MigrationError) Error() string {
	to := e.to
	if to == 0 {
		to = SchemaVersion
	}
	return fmt.Sprintf("upgrading %s to schema %d: %v", e.File, to, e.Err)
}

func (e *MigrationError) Unwrap() error { return e.Err }

func metaDDL(catalog string) string {
	return "CREATE TABLE IF NOT EXISTS " + ident(catalog) + ".main." + MetaTable + " (key VARCHAR PRIMARY KEY, value VARCHAR)"
}

// stampFile sets the DuckDB file attached as catalog to version v, creating
// its _meta table. Version 1 writes no row.
func (e *Engine) stampFile(catalog string, v int) error {
	if err := e.exec(metaDDL(catalog)); err != nil {
		return err
	}
	if v <= 1 {
		return nil
	}
	return e.exec("INSERT INTO "+ident(catalog)+".main."+MetaTable+" VALUES ('schema_version', ?) ON CONFLICT DO UPDATE SET value = excluded.value", strconv.Itoa(v))
}

// missingTable reports whether catalog has no table named table.
func (e *Engine) missingTable(catalog, table string) (bool, error) {
	var n int
	err := e.wc.QueryRowContext(bg, "SELECT count(*) FROM duckdb_tables() WHERE database_name = ? AND schema_name = 'main' AND table_name = ?", catalog, table).Scan(&n)
	return n == 0, err
}

// fileVersion reads the schema version of the DuckDB file attached as
// catalog.
func (e *Engine) fileVersion(catalog string) (int, error) {
	missing, err := e.missingTable(catalog, MetaTable)
	if err != nil {
		return 0, err
	}
	if missing {
		return 1, nil
	}
	var v string
	err = e.wc.QueryRowContext(bg, "SELECT value FROM "+ident(catalog)+".main."+MetaTable+" WHERE key = 'schema_version'").Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return 1, nil
	}
	if err != nil {
		return 0, err
	}
	return parseVersion(v)
}

// archiveVersion reads a Parquet archive's schema version.
func (e *Engine) archiveVersion(path string) (int, error) {
	var v string
	err := e.wc.QueryRowContext(bg, "SELECT decode(value) FROM parquet_kv_metadata("+lit(path)+") WHERE key = CAST("+lit(kvVersionKey)+" AS BLOB)").Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return 1, nil
	}
	if err != nil {
		return 0, err
	}
	return parseVersion(v)
}

func parseVersion(s string) (int, error) {
	v, err := strconv.Atoi(s)
	if err != nil || v < 1 {
		return 0, fmt.Errorf("bad schema version %q", s)
	}
	return v, nil
}

// kvMetadata is the COPY option stamping a Parquet file with version v
// (none for version 1) and the key/value pairs in extra. A test that writes
// an archive by hand needs it too: open takes an unstamped file as version 1.
func kvMetadata(v int, extra ...string) string {
	var kv []string
	if v > 1 {
		kv = append(kv, lit(kvVersionKey)+": "+lit(strconv.Itoa(v)))
	}
	for i := 0; i+1 < len(extra); i += 2 {
		kv = append(kv, lit(extra[i])+": "+lit(extra[i+1]))
	}
	if len(kv) == 0 {
		return ""
	}
	return ", KV_METADATA {" + strings.Join(kv, ", ") + "}"
}

// archiveKV reads the values of keys in a Parquet archive's key-value
// metadata, as key/value pairs for kvMetadata; a missing key is left out.
func (e *Engine) archiveKV(path string, keys ...string) ([]string, error) {
	var out []string
	for _, k := range keys {
		var v string
		err := e.wc.QueryRowContext(bg, "SELECT decode(value) FROM parquet_kv_metadata("+lit(path)+") WHERE key = CAST("+lit(k)+" AS BLOB)").Scan(&v)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, k, v)
	}
	return out, nil
}

// storedFile is one stored file and its schema version.
type storedFile struct {
	path    string
	version int
	archive bool
}

// checkAlias is the catalog the version check attaches the DuckDB file as,
// read-only, so a check that finds nothing to do changes nothing.
const checkAlias = "loghorn_check"

// storedFiles lists dir's archives (oldest first, after recovering any
// interrupted commit: see listArchives) and then its DuckDB file, with
// their versions. Files that don't exist are left out, and so is a
// DuckDB file without a records table (a crash while it was being created:
// it holds nothing, and the next open creates and stamps its tables);
// nothing is created.
func (e *Engine) storedFiles(dir string) ([]storedFile, error) {
	archives, _, err := listArchives(filepath.Join(dir, ArchiveDir))
	if err != nil {
		return nil, err
	}
	files, _, err := e.fileVersions(dir, archives)
	return files, err
}

// readArchives lists dir's archives as listArchives does, but changes
// nothing: an interrupted commit's files are listed as they are.
func readArchives(dir string) ([]archiveFile, error) {
	dir = filepath.Join(dir, ArchiveDir)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	files := sortArchives(archivesIn(dir, entries))
	markSuperseded(files)
	return files, nil
}

// fileVersions reads the versions of archives and then of dir's DuckDB file,
// as storedFiles returns them, and the DuckDB file's MetaTable. It changes
// nothing.
func (e *Engine) fileVersions(dir string, archives []archiveFile) (out []storedFile, meta map[string]string, err error) {
	for _, a := range archives {
		v, err := e.archiveVersion(a.path)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", a.path, errors.New(firstLine(err)))
		}
		out = append(out, storedFile{a.path, v, true})
	}
	path := filepath.Join(dir, FileName)
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return out, nil, nil
	}
	if err := e.exec("ATTACH " + lit(path) + " AS " + ident(checkAlias) + " (READ_ONLY)"); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", path, errors.New(firstLine(err)))
	}
	empty, err := e.missingTable(checkAlias, recordsTable)
	v := 0
	if err == nil && !empty {
		if v, err = e.fileVersion(checkAlias); err == nil {
			meta, err = e.readMeta(checkAlias)
		}
	}
	if derr := e.exec("DETACH " + ident(checkAlias)); err == nil {
		err = derr
	}
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", path, errors.New(firstLine(err)))
	}
	if empty {
		return out, nil, nil
	}
	return append(out, storedFile{path, v, false}), meta, nil
}

// readMeta is catalog's MetaTable; nil when it has none.
func (e *Engine) readMeta(catalog string) (map[string]string, error) {
	if missing, err := e.missingTable(catalog, MetaTable); err != nil || missing {
		return nil, err
	}
	rows, err := e.wc.QueryContext(bg, "SELECT key, coalesce(value, '') FROM "+ident(catalog)+".main."+MetaTable)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	meta := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		meta[k] = v
	}
	return meta, rows.Err()
}

// newer returns a NewerSchemaError for the first file above target.
func newer(files []storedFile, target int) error {
	for _, f := range files {
		if f.version > target {
			return &NewerSchemaError{File: f.path, Found: f.version, Current: target}
		}
	}
	return nil
}
