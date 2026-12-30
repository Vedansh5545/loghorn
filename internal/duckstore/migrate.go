package duckstore

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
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

// step takes stored rows from version from to from+1, in one of two forms.
//
// The record form, apply: oldRows is a SELECT over one file's rows in
// version from's layout; apply writes every one of them, changed, through
// put (in batches, see recordBatches). A step that re-normalizes _raw must
// carry over the values _raw can't reproduce: _id, _time, _time_inherited,
// _source, the app key and the run id (runIDSQL), as Rebuild does. put
// takes records and stores them with row(), the current layout, so it
// already holds the columns of every later column step.
//
// The column form, rows, add and set: the new layout computed from the old
// columns, no record rebuilt. rows is the new layout as a SELECT over
// oldRows (an archive is copied through it); add (the new columns, "name
// TYPE") and set (an UPDATE's SET list over the old columns) take the
// DuckDB file's records table there in place (alterFile).
//
// When every step a file needs is a column step, the file is copied (an
// archive) or altered (the DuckDB file). Otherwise its rows go through the
// record steps (chain): a column step before a record step feeds it its
// rows, one after the last record step is skipped, and a chain of more than
// one record step must give each earlier step its own layout.
type step struct {
	from  int
	apply func(e *Engine, oldRows string, put func([]record.Record) error) error // record form
	rows  func(oldRows string) string                                            // column form
	add   []string                                                               // column form
	set   string                                                                 // column form
}

// steps are the migrations Migrate runs, one per version below
// SchemaVersion.
var steps = []step{{from: 1, apply: renormalizeV1}, {from: 2, rows: addTsRows, add: addTsCols, set: addTsSet}, {from: 3, rows: addEnvRows, add: addEnvCols, set: addEnvSet},
	{from: 4, rows: addTestRows, add: addTestCols, set: addTestSet}}

// migrator migrates the stored files to version target.
type migrator struct {
	target int
	steps  []step
	// failAfterFiles, when set, fails the file after this many files have
	// been migrated (tests), once it has been written and before it replaces
	// the old one.
	failAfterFiles int
	// failAfterGroups, when set, fails the v5 finish before its group of
	// this index (0-based), after the earlier groups are split (tests).
	failAfterGroups int
	// stopCommitAfter is the finish engine's stopCommitAfter (tests).
	stopCommitAfter int
}

// migrateBatch is how many rows recordBatches reads at a time.
var migrateBatch = 20_000

// Migrate brings the stored files in o.Dir (the DuckDB file and the Parquet
// archives) to SchemaVersion. It reads every file's version first, and when
// any is newer returns a *NewerSchemaError having changed nothing. It then
// migrates each file below SchemaVersion on its own: the archives, oldest
// first, then the DuckDB file, whose field tallies cover the archived days.
// A file replaces its old self only once it is complete and validated, so a
// failure (a *MigrationError) leaves every file at the old version or the
// new, and the next call migrates only what's left.
//
// Then, once every file is at version 5, the v5 finish (finishSplit) runs
// while one is pending (splitPending: a file crossed from version 4, or a
// mixed archive is current): it applies the test-process rule to the stored
// rows and splits every mixed archive into app and test files, a group of
// overlapping files per commit, so a failure or a crash leaves the store
// readable and the next call finishes the rest. With nothing to migrate or
// finish it prints and changes nothing. The caller holds the data folder's
// lock.
func Migrate(in config.Input, warn func(string), o MigrateOptions) error {
	return migrator{target: SchemaVersion, steps: steps}.run(in, warn, o)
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
	files, err := e.storedFiles(o.Dir)
	if err != nil {
		return err
	}
	if err := newer(files, m.target); err != nil {
		return err
	}
	var todo []storedFile
	for _, f := range files {
		if f.version < m.target {
			todo = append(todo, f)
		}
	}
	// The finish belongs to version 5: a test migrator to another target
	// leaves it alone.
	finish := m.target == SchemaVersion
	if len(todo) == 0 {
		pending := false
		if finish {
			if pending, err = e.splitPending(o.Dir); err != nil {
				return err
			}
		}
		if !pending {
			return nil
		}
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
	if finish {
		pending, err := e.splitPending(o.Dir)
		if err == nil && pending {
			err = m.finishSplit(in, warn, o, p)
		}
		if err != nil {
			if p.live {
				p.printf("\n")
			}
			return &MigrationError{File: filepath.Join(o.Dir, ArchiveDir), Err: err, to: m.target}
		}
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

// stepFrom is the step from version v.
func (m migrator) stepFrom(v int) (*step, error) {
	for i := range m.steps {
		if m.steps[i].from == v {
			return &m.steps[i], nil
		}
	}
	return nil, fmt.Errorf("no migration from schema %d", v)
}

// columnOnly reports whether every step from version from to m.target is a
// column step.
func (m migrator) columnOnly(from int) (bool, error) {
	only := true
	for v := from; v < m.target; v++ {
		s, err := m.stepFrom(v)
		if err != nil {
			return false, err
		}
		if s.rows == nil {
			only = false
		}
	}
	return only, nil
}

// chain runs the record steps from version from to m.target over oldRows,
// each step reading the previous one's output (an in-memory table), the
// last writing through put. A column step before a record step rewrites
// the SELECT that step reads; column steps after the last record step are
// skipped, as put writes their columns already.
func (m migrator) chain(e *Engine, from int, oldRows string, put func([]record.Record) error) error {
	last := 0 // the last record step's version
	for v := from; v < m.target; v++ {
		s, err := m.stepFrom(v)
		if err != nil {
			return err
		}
		if s.apply != nil {
			last = v
		}
	}
	src := oldRows
	for v := from; v <= last; v++ {
		s, _ := m.stepFrom(v)
		if s.apply == nil {
			src = s.rows(src)
			continue
		}
		out := put
		var next string
		if v < last {
			name := "mig_v" + itoa(v+1)
			next = "memory.main." + name
			if err := e.exec("DROP TABLE IF EXISTS " + next); err != nil {
				return err
			}
			if err := e.exec(tableDDL(next)); err != nil {
				return err
			}
			defer e.exec("DROP TABLE IF EXISTS " + next)
			out = func(recs []record.Record) error { return e.appendTo(e.wc, "memory", name, recs, nil) }
		}
		if err := s.apply(e, src, out); err != nil {
			return err
		}
		src = "SELECT * FROM " + next
	}
	return nil
}

// migrateArchive rewrites one archive to a temporary file beside it with
// the new stamp, keeping its commit; once that holds the same
// rows (validateRows, without attributes) and is on disk, it replaces the
// archive under the same name. Column steps only: a copy through their
// rows. Otherwise the rows go through the steps into an in-memory table
// first.
func (m migrator) migrateArchive(e *Engine, f storedFile, p *progress, i int) error {
	only, err := m.columnOnly(f.version)
	if err != nil {
		return err
	}
	tmp := f.path + ".tmp"
	os.Remove(tmp)
	old := "SELECT * FROM read_parquet(" + lit(f.path) + ")"
	// The rewrite keeps the file's name and its commit.
	kv, err := e.archiveKV(f.path, kvCommitKey)
	if err == nil {
		if only {
			err = m.copyArchive(e, f, old, tmp, kv, i)
		} else {
			err = m.rebuildArchive(e, f, old, tmp, kv, p, i)
		}
	}
	if err == nil {
		err = e.validateRows(old, tmp, false)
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

// copyArchive writes the archive's rows through the column steps to tmp.
// Every step but the last writes its rows to a scratch file the next step
// reads (stepFile): one export through two steps' JSON reads (version 3 to
// 5) ran a wide archive out of memory where each step alone fits.
func (m migrator) copyArchive(e *Engine, f storedFile, old, tmp string, kv []string, i int) error {
	src := old
	var scratch []string
	defer func() {
		for _, p := range scratch {
			os.Remove(p)
		}
	}()
	for v := f.version; v < m.target; v++ {
		s, err := m.stepFrom(v)
		if err != nil {
			return err
		}
		if v+1 == m.target {
			src = s.rows(src)
			break
		}
		// The name ends in .parquet.tmp, so an open after a crash removes
		// it (listArchives).
		out := f.path + ".v" + strconv.Itoa(v+1) + ".parquet.tmp"
		scratch = append(scratch, out)
		if err := e.stepFile(s.rows(src), out); err != nil {
			return err
		}
		src = "SELECT * FROM read_parquet(" + lit(out) + ")"
	}
	if err := e.exportParquet(e.wc, "SELECT "+columnList()+" FROM ("+src+")", tmp, kvMetadata(m.target, kv...)); err != nil {
		return err
	}
	return m.failHere(i)
}

// stepFile writes the rows of query src, in no order, to the scratch Parquet
// file path, in small row groups: it is never an archive (exportParquet
// writes those), only one column step's output for the next to read. With
// no sort, the copy streams.
func (e *Engine) stepFile(src, path string) error {
	os.Remove(path)
	if err := e.exec("COPY (" + src + ") TO " + lit(path) + " (FORMAT parquet, ROW_GROUP_SIZE 1024)"); err != nil {
		return fmt.Errorf("writing a step's rows: %w", err)
	}
	return nil
}

// rebuildArchive writes the archive's rows through the steps (chain) to an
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
	put := func(recs []record.Record) error {
		if err := e.appendTo(e.wc, "memory", name, recs, nil); err != nil {
			return err
		}
		p.add(len(recs))
		return nil
	}
	if err := m.chain(e, f.version, old, put); err != nil {
		return err
	}
	if err := m.failHere(i); err != nil {
		return err
	}
	return e.exportParquet(e.wc, "SELECT "+columnList()+" FROM "+ref, tmp, kvMetadata(m.target, kv...))
}

// migAlias is the catalog the migration attaches the DuckDB file as.
const migAlias = "loghorn_migrate"

// migrateFile rewrites the DuckDB file's tables in one transaction: a new
// records table filled through the steps and validated against the old one
// replaces it, the field tallies are rebuilt from the new rows and the
// (already migrated) archives, and the stamp is set. A failure rolls it all
// back. Column steps only alter the records table in place, in bounded
// transactions of their own (alterFile).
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
	only, err := m.columnOnly(f.version)
	if err != nil {
		return err
	}
	if only {
		err = m.alterFile(e, f, p, i)
	} else {
		err = e.inTx(func() error { return m.fillFile(e, f, p, i) })
	}
	if err != nil {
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

// fillFile is migrateFile's transaction for a chain with a record step.
func (m migrator) fillFile(e *Engine, f storedFile, p *progress, i int) error {
	pt := &part{alias: migAlias, writable: true, file: true}
	const newName = "records_new"
	newRef := ident(migAlias) + ".main." + newName
	if err := e.exec(tableDDL(newRef)); err != nil {
		return err
	}
	tl := tallies{}
	put := func(recs []record.Record) error {
		if err := e.appendTo(e.wc, migAlias, newName, recs, nil); err != nil {
			return err
		}
		tl.add(recs)
		p.add(len(recs))
		return nil
	}
	old := "SELECT * FROM " + pt.ref()
	if err := m.chain(e, f.version, old, put); err != nil {
		return err
	}
	if err := m.failHere(i); err != nil {
		return err
	}
	if err := e.compareRows(e.wc, old, "SELECT * FROM "+newRef, false, false); err != nil {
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
		if err := e.recordBatches(src, func(recs []record.Record) error { tl.add(recs); return nil }); err != nil {
			return err
		}
	}
	if err := e.insertTallies(e.wc, pt, tl); err != nil {
		return err
	}
	return m.stamp(e, f)
}

// stamp sets the DuckDB file's version to m.target in the open transaction,
// and when the file crosses from version 4 (or below) to 5 or above, notes
// the v5 finish as pending (testSplitKey) with it.
func (m migrator) stamp(e *Engine, f storedFile) error {
	if err := e.stampFile(migAlias, m.target); err != nil {
		return err
	}
	if f.version > 4 || m.target < 5 {
		return nil
	}
	return e.exec("INSERT INTO "+ident(migAlias)+".main."+MetaTable+" VALUES (?, ?) ON CONFLICT DO UPDATE SET value = excluded.value", testSplitKey, "pending")
}

// alterFile is migrateFile for column steps only: it alters the records
// table in place. No row is rebuilt, so the tallies and _instances stay as
// they are. The columns are added in one transaction, then filled by one
// UPDATE per step and range of jsonBatch rows (idBounds), each committed on its
// own: one UPDATE over the whole table holds every changed row until it
// commits, and ran out of memory on a file of a few days. The stamp is set
// only once checkStored passes, so a run that fails anywhere leaves the old
// stamp, and the next one adds no column twice (IF NOT EXISTS) and fills
// every row again.
func (m migrator) alterFile(e *Engine, f storedFile, p *progress, i int) error {
	ref := (&part{alias: migAlias, writable: true, file: true}).ref()
	var adds, updates []string
	for v := f.version; v < m.target; v++ {
		s, err := m.stepFrom(v)
		if err != nil {
			return err
		}
		for _, c := range s.add {
			adds = append(adds, "ALTER TABLE "+ref+" ADD COLUMN IF NOT EXISTS "+c)
		}
		// One UPDATE per step: a later step may set a column an earlier one
		// set (version 5 resets _env), and it reads the earlier one's values.
		updates = append(updates, "UPDATE "+ref+" SET "+s.set+" WHERE ")
	}
	if err := e.inTx(func() error {
		for _, q := range adds {
			if err := e.exec(q); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	n, err := e.jsonBatch("SELECT attributes FROM " + ref)
	if err != nil {
		return err
	}
	bounds, err := e.idBounds("SELECT _id FROM "+ref, n)
	if err != nil {
		return err
	}
	for _, in := range idRanges(bounds) {
		for k, update := range updates {
			if err := e.inTx(func() error {
				res, err := e.wc.ExecContext(bg, update+in)
				if err != nil {
					return err
				}
				if n, err := res.RowsAffected(); err == nil && k == len(updates)-1 {
					p.add(int(n))
				}
				return nil
			}); err != nil {
				return err
			}
		}
	}
	if err := m.failHere(i); err != nil {
		return err
	}
	if err := e.checkStored("SELECT * FROM " + ref); err != nil {
		return err
	}
	return e.inTx(func() error { return m.stamp(e, f) })
}

// jsonBatch is how many rows of query src a statement that parses
// attributes as JSON (attrIdentitySQL, envSQL) takes at a time: a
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
// _time_inherited, _app_key, _source, _raw and attributes columns) in batches of
// migrateBatch, by _id, rebuilds their records (Rebuild) and calls f with
// each batch. It reads on the writer's connection, so it sees the writer's
// open transaction, and closes each batch's rows before f runs.
func (e *Engine) recordBatches(oldRows string, f func([]record.Record) error) error {
	return e.rowBatches(oldRows, "_app_key", f)
}

// rowBatches is recordBatches with the app key read from column app (a
// layout before version 2 calls it _service).
func (e *Engine) rowBatches(oldRows, app string, f func([]record.Record) error) error {
	bounds, err := e.idBounds(oldRows, migrateBatch)
	if err != nil {
		return err
	}
	// Ranges (lo, hi]; the last one has no upper bound. Rows sharing an _id
	// land in one batch.
	q := "SELECT _id, _time, _time_inherited, " + app + ", _source, _raw, " + runIDSQL + " FROM (" + oldRows + ") WHERE _id > ? AND _id <= ? ORDER BY _id"
	last := "SELECT _id, _time, _time_inherited, " + app + ", _source, _raw, " + runIDSQL + " FROM (" + oldRows + ") WHERE _id > ? ORDER BY _id"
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
		recs, err := e.scanRecords(rows)
		if err != nil {
			return err
		}
		if i < len(bounds) {
			lo = bounds[i]
		}
		if len(recs) == 0 {
			continue
		}
		if err := f(recs); err != nil {
			return err
		}
	}
	return nil
}
