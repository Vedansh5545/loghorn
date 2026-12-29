package duckstore

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"time"

	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/record"
)

// MigrateOptions says where the stored files are and how to report.
type MigrateOptions struct {
	Dir string
	// Progress receives the progress lines; nil is silent.
	Progress io.Writer
	// Live: Progress is a terminal, so the current file's line also counts
	// records, redrawn in place.
	Live bool
	// Now is the clock (nil: time.Now).
	Now func() time.Time
}

// step takes stored rows from version from to from+1: oldRows is a SELECT
// over one file's rows in version from's layout, and apply writes every one
// of them, changed, through put (in batches, see recordBatches), test[i]
// being recs[i]'s _test. A step that re-normalizes _raw must carry over the
// values _raw can't reproduce: _id, _time, _time_inherited, _source, the app
// key and the run id (runIDSQL), as Rebuild does, and _test, which a row can
// have from its process alone. put stores the records with row(), the current
// layout.
type step struct {
	from  int
	apply func(e *Engine, oldRows string, put func(recs []record.Record, test []bool) error) error
}

// steps are the migrations Migrate runs. There is at most one, from the
// version before SchemaVersion: a file at any older version fails the
// migration.
var steps = []step{{from: 5, apply: renormalizeV5}}

// migrator migrates the stored files to version target.
type migrator struct {
	target int
	steps  []step
	// failAfterFiles, when set, fails the file after this many files have
	// been migrated (tests), once it has been written and before it replaces
	// the old one.
	failAfterFiles int
	// precheck, when set, looks at the folder before anything in it changes,
	// an interrupted commit's files included, and stops the migration with
	// its error.
	precheck func(e *Engine, dir string) error
}

// migrateBatch is the most rows recordBatches reads at a time.
var migrateBatch = 20_000

// Migrate brings the stored files in o.Dir (the DuckDB file and the Parquet
// archives) to SchemaVersion. It reads every file's version first, and when
// any is newer returns a *NewerSchemaError, or when no step takes one to
// SchemaVersion a *MigrationError, having changed nothing. It then
// migrates each file below SchemaVersion on its own: the archives, oldest
// first, then the DuckDB file, whose field tallies cover the archived days.
// A file replaces its old self only once it is complete and validated, so a
// failure (a *MigrationError) leaves every file at the old version or the
// new, and the next call migrates only what's left. With nothing to migrate
// it prints and changes nothing. The caller holds the data folder's lock.
func Migrate(in config.Input, warn func(string), o MigrateOptions) error {
	return migrator{target: SchemaVersion, steps: steps, precheck: blockedV5}.run(in, warn, o)
}

func (m migrator) run(in config.Input, warn func(string), o MigrateOptions) error {
	// Its own engine, never hardened: the configuration isn't locked, and
	// the engine reads and writes only o.Dir's files.
	e, err := open(in, warn)
	if err != nil {
		return err
	}
	defer e.closeDB()
	if o.Now == nil {
		o.Now = time.Now
	}
	if m.precheck != nil {
		if err := m.precheck(e, o.Dir); err != nil {
			return err
		}
	}
	files, err := e.storedFiles(o.Dir)
	if err != nil {
		return err
	}
	if err := newer(files, m.target); err != nil {
		return err
	}
	var todo []storedFile
	for _, f := range files {
		if f.version >= m.target {
			continue
		}
		if _, err := m.stepFrom(f.version); err != nil {
			return &MigrationError{File: f.path, Err: err, to: m.target}
		}
		todo = append(todo, f)
	}
	if len(todo) == 0 {
		return nil
	}
	// Spill beside the files, as the store's engine does, not into the
	// working directory.
	if err := e.exec("SET temp_directory = " + lit(filepath.Join(o.Dir, ".duckdb-tmp"))); err != nil {
		return err
	}
	p := &progress{w: o.Progress, live: o.Live, dir: o.Dir, now: o.Now, total: len(todo)}
	defer p.clear()
	start := o.Now()
	p.header(m.target)
	for i, f := range todo {
		var err error
		if f.archive {
			p.begin(i+1, f.path, -1)
			err = m.migrateArchive(e, f, p, i)
		} else {
			err = m.migrateFile(e, f, p, i)
		}
		if err != nil {
			if p.live {
				p.printf("\n")
			}
			return &MigrationError{File: f.path, Err: err, to: m.target}
		}
		p.end()
	}
	p.printf("loghorn: upgrade done in %s\n", fmtDuration(o.Now().Sub(start)))
	return nil
}

// failHere is the failAfterFiles test hook for file i (0-based).
func (m migrator) failHere(i int) error {
	if m.failAfterFiles > 0 && i == m.failAfterFiles {
		return errors.New("migration refused (test)")
	}
	return nil
}

// stepFrom is the step that takes version v to m.target.
func (m migrator) stepFrom(v int) (*step, error) {
	if v+1 == m.target {
		for i := range m.steps {
			if m.steps[i].from == v {
				return &m.steps[i], nil
			}
		}
	}
	return nil, fmt.Errorf("no migration from schema %d", v)
}

// migrateArchive rewrites one archive to a temporary file beside it with
// the new stamp, keeping its commit; once that holds the same
// rows (validateRows, without attributes) and is on disk, it replaces the
// archive under the same name.
func (m migrator) migrateArchive(e *Engine, f storedFile, p *progress, i int) error {
	tmp := f.path + ".tmp"
	os.Remove(tmp)
	old := "SELECT * FROM read_parquet(" + lit(f.path) + ")"
	// The rewrite keeps the file's name and its commit.
	kv, err := e.archiveKV(f.path, kvCommitKey)
	if err == nil {
		err = m.rebuildArchive(e, f, old, tmp, kv, p, i)
	}
	if err == nil {
		err = e.validateRows(old, tmp, false)
	}
	if err == nil {
		err = e.compareCarried(old, archiveSelect([]string{tmp}))
	}
	if err == nil {
		err = syncFile(tmp)
	}
	if err == nil {
		err = os.Chmod(tmp, 0o600)
	}
	if err == nil {
		err = os.Rename(tmp, f.path)
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	return syncFile(filepath.Dir(f.path))
}

// rebuildArchive writes the archive's rows through its step to an
// in-memory table, then to tmp.
func (m migrator) rebuildArchive(e *Engine, f storedFile, old, tmp string, kv []string, p *progress, i int) error {
	const name = "mig_out"
	ref := "memory.main." + name
	if err := e.exec("DROP TABLE IF EXISTS " + ref); err != nil {
		return err
	}
	if err := e.exec(tableDDL(ref)); err != nil {
		return err
	}
	defer e.exec("DROP TABLE IF EXISTS " + ref)
	put := func(recs []record.Record, test []bool) error {
		if err := e.putRows("memory", name, recs, test); err != nil {
			return err
		}
		p.add(len(recs))
		return nil
	}
	s, err := m.stepFrom(f.version)
	if err != nil {
		return err
	}
	if err := s.apply(e, old, put); err != nil {
		return err
	}
	if err := m.failHere(i); err != nil {
		return err
	}
	return e.exportParquet(e.wc, "SELECT "+columnList()+" FROM "+ref, tmp, kvMetadata(m.target, kv...))
}

// putRows is a step's put: it appends recs to table in catalog with the
// _test of each. It refuses a missing flag, which appendTo would take from
// the record's own mark.
func (e *Engine) putRows(catalog, table string, recs []record.Record, test []bool) error {
	if len(test) != len(recs) {
		return fmt.Errorf("a migration step gave %d test flags for %d records", len(test), len(recs))
	}
	return e.appendTo(e.wc, catalog, table, recs, test)
}

// migAlias is the catalog the migration attaches the DuckDB file as.
const migAlias = "loghorn_migrate"

// migrateFile rewrites the DuckDB file's tables in one transaction: a new
// records table filled through the step and validated against the old one
// replaces it, the field tallies are rebuilt from the new rows and the
// (already migrated) archives, and the stamp is set. A failure rolls it all
// back.
func (m migrator) migrateFile(e *Engine, f storedFile, p *progress, i int) (err error) {
	if err := e.exec("ATTACH " + lit(f.path) + " AS " + ident(migAlias)); err != nil {
		return errors.New(firstLine(err))
	}
	defer func() {
		if derr := e.exec("DETACH " + ident(migAlias)); err == nil && derr != nil {
			err = derr
		}
	}()
	// estimated_size is only the progress total: it still counts rows that
	// archiving deleted until DuckDB compacts the table, so it can exceed the
	// rows copied. Tests must not assert exact progress counts.
	var n int64
	if err := e.wc.QueryRowContext(bg, "SELECT coalesce(sum(estimated_size), 0) FROM duckdb_tables() WHERE database_name = ? AND schema_name = 'main' AND table_name = ?", migAlias, recordsTable).Scan(&n); err != nil {
		return err
	}
	p.begin(i+1, f.path, n)
	if err := e.inTx(func() error { return m.fillFile(e, f, p, i) }); err != nil {
		return err
	}
	// Committed is migrated (the write-ahead log holds it), so a failed
	// checkpoint only leaves the log for the next open to replay.
	e.exec("CHECKPOINT " + ident(migAlias))
	return nil
}

// inTx runs f in a transaction on the writer's connection, committed when f
// succeeds and rolled back when it fails.
func (e *Engine) inTx(f func() error) error {
	if err := e.exec("BEGIN TRANSACTION"); err != nil {
		return err
	}
	if err := f(); err != nil {
		e.exec("ROLLBACK") // fails harmlessly when DuckDB already aborted it
		return err
	}
	if err := e.exec("COMMIT"); err != nil {
		e.exec("ROLLBACK")
		return err
	}
	return nil
}

// fillFile is migrateFile's transaction.
func (m migrator) fillFile(e *Engine, f storedFile, p *progress, i int) error {
	pt := &part{alias: migAlias, writable: true, file: true}
	const newName = "records_new"
	newRef := ident(migAlias) + ".main." + newName
	if err := e.exec(tableDDL(newRef)); err != nil {
		return err
	}
	tl := tallies{}
	put := func(recs []record.Record, test []bool) error {
		if err := e.putRows(migAlias, newName, recs, test); err != nil {
			return err
		}
		tl.add(recs)
		p.add(len(recs))
		return nil
	}
	old := "SELECT * FROM " + pt.ref()
	s, err := m.stepFrom(f.version)
	if err != nil {
		return err
	}
	if err := s.apply(e, old, put); err != nil {
		return err
	}
	if err := m.failHere(i); err != nil {
		return err
	}
	if err := e.compareRows(e.wc, old, "SELECT * FROM "+newRef, false, false); err != nil {
		return err
	}
	if err := e.compareCarried(old, "SELECT * FROM "+newRef); err != nil {
		return err
	}
	if err := e.checkStored("SELECT * FROM " + newRef); err != nil {
		return err
	}
	for _, q := range []string{
		"DROP TABLE " + pt.ref(),
		"ALTER TABLE " + newRef + " RENAME TO " + recordsTable,
		"DROP TABLE IF EXISTS " + pt.fieldsRef(),
		fieldsDDL(pt.fieldsRef()),
	} {
		if err := e.exec(q); err != nil {
			return err
		}
	}
	// The archives are migrated before this file, so they are current, and
	// their tallies come from their rows rebuilt as stored (Rebuild), not
	// from a step's output as the table's do; for a re-normalize step the
	// two are the same. A day still in the table as well (a crash between
	// publishing its archive and deleting its rows) is counted once, as
	// archiveSelects reads it.
	archives, _, err := listArchives(filepath.Join(filepath.Dir(f.path), ArchiveDir))
	if err != nil {
		return err
	}
	var paths []string
	for _, a := range archives {
		if !a.superseded { // never read (markSuperseded)
			paths = append(paths, a.path)
		}
	}
	if len(paths) > 0 {
		src := archiveSelect(paths) + " WHERE _id NOT IN (SELECT _id FROM " + pt.ref() + ")"
		if err := e.recordBatches(src, func(recs []record.Record, _ []bool) error { tl.add(recs); return nil }); err != nil {
			return err
		}
	}
	if err := e.insertTallies(e.wc, pt, tl); err != nil {
		return err
	}
	// The next open rebuilds the run index (EnsureInstances).
	if err := e.unstampInstances(migAlias); err != nil {
		return err
	}
	return e.stampFile(migAlias, m.target)
}

// compareCarried fails unless the rows of queries old and new hold the same
// values in the columns a step carries over and compareRows doesn't read.
// DISTINCT, because a rewritten archive holds each _id once.
func (e *Engine) compareCarried(old, new string) error {
	sum := func(src string) (n, sum any, err error) {
		err = e.wc.QueryRowContext(bg, "SELECT count(*), bit_xor(h) FROM (SELECT DISTINCT _id, hash(_id, epoch_ns(_time), coalesce(_time_inherited, false), _source, _app_key, coalesce(_test, false)) AS h FROM ("+src+"))").Scan(&n, &sum)
		return n, sum, err
	}
	n, a, err := sum(old)
	if err != nil {
		return fmt.Errorf("validating, reading the source: %w", err)
	}
	m, b, err := sum(new)
	if err != nil {
		return fmt.Errorf("validating, reading the copy: %w", err)
	}
	if fmt.Sprint(n, a) != fmt.Sprint(m, b) {
		return errors.New("the rows' _time, _time_inherited, _source, _app_key or _test differ from their source's")
	}
	return nil
}

// jsonBatch is how many rows of query src a statement that parses
// attributes as JSON (attrIdentitySQL) takes at a time: a
// 1/jsonBatchShare of memoryLimit by the rows' average attributes, at most
// migrateBatch. Such a statement held about 15 times the attributes it
// read: under 256 MB, 5,000 rows of 1.7 KB passed and 10,000 ran out.
func (e *Engine) jsonBatch(src string) (int, error) {
	var width float64
	if err := e.wc.QueryRowContext(bg, "SELECT coalesce(avg(strlen(CAST(attributes AS VARCHAR))), 0) FROM ("+src+")").Scan(&width); err != nil {
		return 0, err
	}
	n := clampRows(memoryLimit / jsonBatchShare / (int64(width) + exportRowOverhead))
	return int(min(n, int64(migrateBatch))), nil
}

// jsonBatchShare: jsonBatch's rows hold 1/jsonBatchShare of memoryLimit in
// attributes.
const jsonBatchShare = 64

// idBounds are the upper bounds of the _id ranges that split the rows of
// query src into batches of n rows, read from _id alone. A batch
// read as "_id > last ORDER BY _id LIMIT n" instead runs out of memory on a
// large table: every thread keeps its own top n rows, _raw and all, and a
// 1 GB limit holds no more than a few of them. Even ranges between min(_id)
// and max(_id) don't bound a batch either: _id is day<<32 + seq, so a source
// that spans days puts each whole day in one range.
func (e *Engine) idBounds(src string, n int) ([]int64, error) {
	bq := "SELECT _id FROM (SELECT _id, row_number() OVER (ORDER BY _id) AS n FROM (" + src + ") WHERE _id IS NOT NULL) WHERE n % " + itoa(n) + " = 0 ORDER BY _id"
	rows, err := e.wc.QueryContext(bg, bq)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var bounds []int64
	for rows.Next() {
		var b int64
		if err := rows.Scan(&b); err != nil {
			return nil, err
		}
		bounds = append(bounds, b)
	}
	return bounds, rows.Err()
}

// idRanges are the conditions that split src's rows at idBounds' bounds:
// (lo, hi], the last range open above, then the rows with no _id, so the
// ranges cover every row once. Each is a plain comparison, which a Parquet
// scan prunes by; an OR (_id IS NULL in the last range) stopped that, and
// the range read the whole file.
func idRanges(bounds []int64) []string {
	var out []string
	lo := int64(math.MinInt64)
	for _, hi := range bounds {
		out = append(out, fmt.Sprintf("_id > %d AND _id <= %d", lo, hi))
		lo = hi
	}
	return append(out, fmt.Sprintf("_id > %d", lo), "_id IS NULL")
}

// recordBatches reads the rows of oldRows (with today's _id, _time,
// _time_inherited, _app_key, _source, _raw, attributes and _test columns) in
// batches of jsonBatch rows, by _id, rebuilds their records (Rebuild) and calls
// f with each batch, test[i] being recs[i]'s stored _test (NULL is false, as
// the app view reads it). It reads on the writer's connection, so it sees the
// writer's open transaction, and closes each batch's rows before f runs.
func (e *Engine) recordBatches(oldRows string, f func(recs []record.Record, test []bool) error) error {
	n, err := e.jsonBatch(oldRows)
	if err != nil {
		return err
	}
	bounds, err := e.idBounds(oldRows, n)
	if err != nil {
		return err
	}
	// Ranges (lo, hi]; the last one has no upper bound. Rows sharing an _id
	// land in one batch.
	q := "SELECT " + carried + ", coalesce(_test, false) FROM (" + oldRows + ") WHERE _id > ? AND _id <= ? ORDER BY _id"
	last := "SELECT " + carried + ", coalesce(_test, false) FROM (" + oldRows + ") WHERE _id > ? ORDER BY _id"
	lo := int64(math.MinInt64)
	for i := 0; i <= len(bounds); i++ {
		var rows *sql.Rows
		var err error
		if i < len(bounds) {
			rows, err = e.wc.QueryContext(bg, q, lo, bounds[i])
		} else {
			rows, err = e.wc.QueryContext(bg, last, lo)
		}
		if err != nil {
			return err
		}
		var test []bool
		recs, err := e.scanRecords(rows, &test)
		if err != nil {
			return err
		}
		if i < len(bounds) {
			lo = bounds[i]
		}
		if len(recs) == 0 {
			continue
		}
		if err := f(recs, test); err != nil {
			return err
		}
	}
	return nil
}
