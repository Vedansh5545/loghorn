package duckstore

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/jimbeveridge/loghorn/internal/config"
)

// FileOptions opens the database file in a directory. The engine is the
// file's one owner (loghorn serve, holding the data folder's lock): it
// creates, writes and archives the file, and keeps it open.
type FileOptions struct {
	Dir string
	// KeepDays is how many days before today archives are kept (0:
	// DefaultKeepDays).
	KeepDays int
	// ArchiveCap bounds the archive's bytes (0: no cap).
	ArchiveCap int64
	// MergeBytes bounds a merged file (0: the default). Tests set it small.
	MergeBytes int64
	// NoMerge turns merging off (mergeArchives): the text upgrade's archive
	// pass, whose days' single-day files it then removes, sets it.
	NoMerge bool
	// RunAttrs maps an app to the attribute that names its runs (see
	// Engine.SetRunAttrs).
	RunAttrs map[string]string
	// Now is the clock that says which day today is at open (nil: time.Now).
	Now func() time.Time
}

// FileName is the database file: the records table (logs and spans), the
// field tallies and the marks.
const FileName = "loghorn.duckdb"

const fileAlias = "loghorn_db"

// OpenFiles opens an engine over loghorn.duckdb in o.Dir (and the Parquet
// archives beside it), creating a missing file. It refuses files at any
// version but SchemaVersion (a *NewerSchemaError for a newer one; an older
// one is Migrate's), so no query or write ever sees two versions.
func OpenFiles(in config.Input, warn func(string), o FileOptions) (*Engine, error) {
	e, err := openFileEngine(in, warn, o)
	if err != nil {
		return nil, err
	}
	if err := e.harden(); err != nil {
		e.closeDB()
		return nil, err
	}
	if err := e.loadWritten(); err != nil {
		e.closeDB()
		return nil, fmt.Errorf("duckdb: reading the highest stored record id: %w", err)
	}
	e.start()
	return e, nil
}

// loadWritten starts Written and BaseID at the highest stored _id of a day up
// to today. Ids carry the local arrival day, so after the clock or time zone
// steps back a later day's id would stay above every new one.
func (e *Engine) loadWritten() error {
	now := time.Now
	if e.files.Now != nil {
		now = e.files.Now
	}
	var id int64
	err := e.db.QueryRow("SELECT coalesce(max(_id), 0) FROM "+sessionSchema+"all_records WHERE _id < ?",
		int64(DayNumber(now())+1)<<32).Scan(&id)
	if err != nil {
		return err
	}
	e.baseID = id
	e.written.Store(id)
	return nil
}

// openFileEngine is OpenFiles without harden and start: the files attached,
// the archives listed and the views built, the configuration not locked and
// no writer running. The v5 finish (finishSplit) works on such an engine,
// calling the writer's methods itself; Close closes it.
func openFileEngine(in config.Input, warn func(string), o FileOptions) (*Engine, error) {
	e, err := open(in, warn)
	if err != nil {
		return nil, err
	}
	if err := e.checkVersions(o.Dir); err != nil {
		e.closeDB()
		return nil, err
	}
	e.files = &o
	e.ix.runAttrs = o.RunAttrs
	if err := e.attachFiles(); err != nil {
		e.closeDB()
		return nil, err
	}
	if err := e.attachImports(); err != nil {
		e.closeDB()
		return nil, err
	}
	if err := e.loadArchives(); err != nil {
		e.closeDB()
		return nil, err
	}
	if err := e.pendImports(); err != nil {
		e.closeDB()
		return nil, err
	}
	if err := e.rebuildViews(); err != nil {
		e.closeDB()
		return nil, err
	}
	return e, nil
}

// checkVersions fails unless every stored file in dir is at SchemaVersion.
func (e *Engine) checkVersions(dir string) error {
	files, err := e.storedFiles(dir)
	if err != nil {
		return err
	}
	if err := newer(files, SchemaVersion); err != nil {
		return err
	}
	for _, f := range files {
		if f.version != SchemaVersion {
			return fmt.Errorf("%s is at schema %d; this loghorn reads schema %d and must upgrade it first", f.path, f.version, SchemaVersion)
		}
	}
	return nil
}

func (e *Engine) attachFiles() error {
	o := e.files
	if err := os.MkdirAll(o.Dir, 0o700); err != nil {
		return err
	}
	path := filepath.Join(o.Dir, FileName)
	if err := e.exec("ATTACH " + lit(path) + " AS " + ident(fileAlias)); err != nil {
		return fmt.Errorf("%s: %w", FileName, errors.New(firstLine(err)))
	}
	p := &part{alias: fileAlias, writable: true, file: true}
	os.Chmod(path, 0o600)
	if err := e.createTables(p); err != nil {
		return err
	}
	e.dest = p
	e.parts = append(e.parts, p)
	return nil
}

// createTables creates a new file's tables and stamps it with the current
// version, in one transaction, so a crash leaves either a file without a
// records table (new again at the next open, and never migrated; see
// storedFiles) or a complete, stamped one. A file that has a records table
// keeps its stamp: one at another version is Migrate's to change. A new
// file's _instances is stamped as built with the current run attributes;
// an existing file that had no _instances loses its _instances stamp, so
// EnsureInstances rebuilds it. An _instances from before env_key
// (no env_key column, a PRIMARY KEY of (kind, key)): it is dropped and counts as
// missing, so EnsureInstances rebuilds it.
func (e *Engine) createTables(p *part) error {
	created, err := e.missingTable(p.alias, recordsTable)
	if err != nil {
		return err
	}
	noIndex, err := e.missingTable(p.alias, "_instances")
	if err != nil {
		return err
	}
	dropOld := false
	if !noIndex {
		old, err := e.oldInstances(p.alias)
		if err != nil {
			return err
		}
		if old {
			noIndex, dropOld = true, true
		}
	}
	if err := e.exec("BEGIN TRANSACTION"); err != nil {
		return err
	}
	if dropOld {
		err = e.exec("DROP TABLE " + p.instancesRef())
	}
	for _, ddl := range []string{tableDDL(p.ref()), fieldsDDL(p.fieldsRef()), instancesDDL(p.instancesRef())} {
		if err != nil {
			break
		}
		if err = e.exec(ddl); err != nil {
			break
		}
	}
	if err == nil && created {
		err = e.stampFile(p.alias, SchemaVersion)
	}
	if err == nil && created {
		err = e.stampInstances(p.alias) // new: indexed as it is written
	} else if err == nil && noIndex {
		err = e.unstampInstances(p.alias) // from an older loghorn: EnsureInstances builds it
	}
	if err == nil {
		if err = e.exec("COMMIT"); err == nil {
			return nil
		}
	}
	e.exec("ROLLBACK")
	return err
}

// oldInstances reports whether catalog's _instances predates env_key.
func (e *Engine) oldInstances(catalog string) (bool, error) {
	var n int
	err := e.wc.QueryRowContext(bg, `SELECT count(*) FROM duckdb_columns() WHERE database_name = ? AND table_name = '_instances' AND column_name = 'env_key'`, catalog).Scan(&n)
	return n == 0, err
}

// closeFiles checkpoints the database file and the import parts at Close, so the next open
// needn't replay its write-ahead log, and reports the records this run
// skipped (a full queue, DuckDB failing): they are lost.
func (e *Engine) closeFiles() error {
	if e.files == nil {
		return nil
	}
	var errs []error
	e.mu.Lock()
	skipped := e.skipped
	e.mu.Unlock()
	if skipped > 0 {
		e.warn(fmt.Sprintf("loghorn: DuckDB skipped %d records this run; they are lost", skipped))
	}
	for _, p := range e.parts {
		if p.file || p.imported {
			errs = append(errs, e.exec("CHECKPOINT "+ident(p.alias)))
		}
	}
	return errors.Join(errs...)
}

// ownerOnly makes the file's write-ahead log 0600 like the file. DuckDB
// creates a WAL at the first write after a checkpoint, with the process
// umask, so this runs after every batch.
func (e *Engine) ownerOnly() {
	if e.files == nil {
		return
	}
	wal := filepath.Join(e.files.Dir, FileName+".wal")
	if fi, err := os.Stat(wal); err == nil && fi.Mode().Perm() != 0o600 {
		os.Chmod(wal, 0o600)
	}
}
