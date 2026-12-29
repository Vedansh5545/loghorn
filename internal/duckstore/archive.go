package duckstore

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jimbeveridge/loghorn/internal/record"
)

// ArchiveDir is the directory beside the database file holding the
// Parquet archives of closed days, logs and spans alike (names: see
// archiveName).
const ArchiveDir = "duckdb-archive"

// archivePrefix starts every archive's name.
const archivePrefix = "records-"

// archiveFile is one published archive: days first..last, its tag (app,
// test, or "" for a mixed file; legacyProducer for an earlier version's
// producer file, mixed too), the commit's gen (0 for a legacy name) and the
// file's size; imported for an import file. A superseded file (markSuperseded) is
// listed but never read: only expiry and the cap delete it.
type archiveFile struct {
	first, last    int
	tag            string
	legacyProducer bool
	gen            int
	imported       bool
	path           string
	bytes          int64
	superseded     bool
}

type archiveState struct {
	files   []archiveFile
	lastDay int             // the latest day written (writer); 0 until Archive runs
	cutoff  int             // the first day kept (today − KeepDays); 0 until Archive runs
	gen     int             // the last gen nextGen gave out
	capped  map[string]bool // tags (tagName) the cap evicted a file of; under schemaMu
}

// DefaultKeepDays is how many days before today archives are kept when
// FileOptions.KeepDays is 0.
const DefaultKeepDays = 60

// dayOf is the day number in an _id.
func dayOf(id int) int { return id >> 32 }

// DayNumber is the local date of t as days since 1970-01-01.
func DayNumber(t time.Time) int {
	y, m, d := t.Date()
	return int(time.Date(y, m, d, 0, 0, 0, 0, time.UTC).Unix() / 86400)
}

// dayName is a day number's date, YYYY-MM-DD.
func dayName(day int) string { return time.Unix(int64(day)*86400, 0).UTC().Format("2006-01-02") }

func (e *Engine) archiveDir() string { return filepath.Join(e.files.Dir, ArchiveDir) }

func (e *Engine) keepDays() int {
	if e.files.KeepDays > 0 {
		return e.files.KeepDays
	}
	return DefaultKeepDays
}

// loadArchives lists the archives in the files' directory, finishing or
// undoing any commit a crash interrupted (import publishes too, after
// attachImports: recoverImports), and notes the superseded ones
// (noteSuperseded).
func (e *Engine) loadArchives() error {
	files, imports, err := listArchives(e.archiveDir())
	if err != nil {
		return err
	}
	e.arch.files = files
	if err := e.recoverImports(imports); err != nil {
		return err
	}
	if err := e.noteSuperseded(); err != nil {
		e.warnOnce("loghorn: DuckDB: " + firstLine(err))
	}
	return nil
}

// listArchives lists the archives in dir, oldest first. Writer side: it
// removes exports a crash left unfinished and finishes or undoes
// interrupted commits (recoverCommits), then marks the superseded archives
// (markSuperseded). It returns the journals of interrupted import publishes,
// which it leaves alone: their files, if present, are listed. A missing dir
// has none.
func listArchives(dir string) ([]archiveFile, []commitMeta, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	for _, en := range entries {
		if strings.HasSuffix(en.Name(), ".parquet.tmp") {
			os.Remove(filepath.Join(dir, en.Name()))
		}
	}
	files, imports, err := recoverCommits(dir, archivesIn(dir, entries))
	if err != nil {
		return nil, nil, err
	}
	files = sortArchives(files)
	markSuperseded(files)
	return files, imports, nil
}

// archivesIn are the archives among dir's entries, by name.
func archivesIn(dir string, entries []os.DirEntry) []archiveFile {
	var files []archiveFile
	for _, en := range entries {
		name := en.Name()
		first, last, tag, legacyProducer, gen, imported, ok := parseArchiveName(name)
		if !ok {
			continue
		}
		f := archiveFile{first: first, last: last, tag: tag, legacyProducer: legacyProducer, gen: gen, imported: imported, path: filepath.Join(dir, name)}
		if fi, err := en.Info(); err == nil {
			f.bytes = fi.Size()
		}
		files = append(files, f)
	}
	return files
}

// sortArchives orders archives oldest first: by first day, last day, gen.
func sortArchives(files []archiveFile) []archiveFile {
	sort.Slice(files, func(i, j int) bool {
		a, b := files[i], files[j]
		if a.first != b.first {
			return a.first < b.first
		}
		if a.last != b.last {
			return a.last < b.last
		}
		if a.gen != b.gen {
			return a.gen < b.gen
		}
		return a.path < b.path
	})
	return files
}

// archiveSelect reads Parquet archives with the tables' columns.
func archiveSelect(paths []string) string {
	q := make([]string, len(paths))
	for i, p := range paths {
		q[i] = lit(p)
	}
	cols := strings.Replace(columnList(), "attributes", "CAST(attributes AS JSON) AS attributes", 1)
	return "SELECT " + cols + " FROM read_parquet([" + strings.Join(q, ", ") + "], union_by_name = true)"
}

// archiveSelects reads the archives for the view of one mode: with tagApp or
// tagTest, that tag's files and the mixed files' rows of that mode; with "",
// every row of every file. An archive with a day
// that still has rows in a hot table (a crash between publishing it and
// deleting them, or late rows) leaves out the rows it shares with them, so
// nothing is read twice; and one that starts before the expiry cutoff (a
// merged file straddling it) leaves out the expired days. Superseded archives are
// left out.
func (e *Engine) archiveSelects(tag string) []string {
	type group struct{ mixed, overlap, expired bool }
	paths := map[group][]string{}
	hot, known := e.hotDays()
	for _, f := range e.arch.files {
		if f.superseded || (tag != "" && f.tag != "" && f.tag != tag) {
			continue
		}
		g := group{mixed: tag != "" && f.tag == "", overlap: !known, expired: e.arch.cutoff > 0 && f.first < e.arch.cutoff} // unknown: any archive may overlap
		for d := f.first; d <= f.last && !g.overlap; d++ {
			g.overlap = hot[d]
		}
		paths[g] = append(paths[g], f.path)
	}
	var out []string
	var groups []group
	for _, mixed := range []bool{false, true} {
		for _, overlap := range []bool{false, true} {
			groups = append(groups, group{mixed, overlap, false}, group{mixed, overlap, true})
		}
	}
	for _, g := range groups {
		if len(paths[g]) == 0 {
			continue
		}
		var where []string
		if g.mixed {
			if tag == tagTest {
				where = append(where, testRowCond)
			} else {
				where = append(where, appRowCond)
			}
		}
		if g.expired {
			where = append(where, fmt.Sprintf("_id >= %d", int64(e.arch.cutoff)<<32))
		}
		if g.overlap && !e.noHotFilter {
			where = append(where, "_id NOT IN ("+e.hotIDs()+")")
		}
		q := archiveSelect(paths[g])
		if len(where) > 0 {
			q += " WHERE " + strings.Join(where, " AND ")
		}
		out = append(out, q)
	}
	return out
}

// hotIDs selects the ids in the tables (file and memory). An import part's
// ids are not hot: no archive holds them until the part is published.
func (e *Engine) hotIDs() string {
	var q []string
	for _, p := range e.parts {
		if !p.imported {
			q = append(q, "SELECT _id FROM "+p.ref())
		}
	}
	return strings.Join(q, " UNION ALL ")
}

// hotDays are the days with rows in a table; ok is false when they can't be
// read.
func (e *Engine) hotDays() (days map[int]bool, ok bool) {
	out := map[int]bool{}
	if e.failHotDays {
		return out, false
	}
	rows, err := e.wc.QueryContext(bg, "SELECT DISTINCT _id >> 32 FROM ("+e.hotIDs()+")")
	if err != nil {
		return out, false
	}
	defer rows.Close()
	for rows.Next() {
		var d int
		if rows.Scan(&d) != nil {
			return out, false
		}
		out[d] = true
	}
	return out, rows.Err() == nil
}

// Archive moves every closed day (before today) from the database file to
// Parquet, deletes archives older than today − KeepDays, merges small
// archives of one tag (mergeArchives) and evicts files over ArchiveCap
// (enforceCap) (writer only).
// A day whose export fails or doesn't validate stays in the files, with a
// warning, and is tried again next time.
func (e *Engine) Archive(today int) error {
	if e.files == nil {
		return nil
	}
	e.wmu.Lock()
	defer e.wmu.Unlock()
	return e.archive(today)
}

// archiveAtMidnight archives the closed days when batch reaches a later day
// than any written before. Writer side, after the batch is written.
func (e *Engine) archiveAtMidnight(batch []record.Record) {
	if e.files == nil || e.arch.lastDay == 0 {
		return
	}
	d := 0
	for _, r := range batch {
		d = max(d, dayOf(r.Seq))
	}
	if d > e.arch.lastDay {
		e.archive(d)
	}
}

func (e *Engine) archive(today int) error {
	e.arch.lastDay = max(e.arch.lastDay, today)
	if e.failed {
		return nil // the files aren't being written: leave them be
	}
	if err := os.MkdirAll(e.archiveDir(), 0o700); err != nil {
		e.warnOnce("loghorn: DuckDB archive: " + err.Error())
		return err
	}
	cutoff := today - e.keepDays()
	e.schemaMu.Lock()
	e.arch.cutoff = max(e.arch.cutoff, cutoff)
	e.schemaMu.Unlock()
	var errs []error
	if p := e.dest; p.file {
		done := map[int]bool{} // the days exported above the collapse
		for _, d := range e.closedDays(p, today) {
			done[d] = true
			if err := e.archiveDay(p, d); err != nil {
				e.warnOnce(fmt.Sprintf("loghorn: DuckDB archive of %s failed (%s); its records stay in %s", dayName(d), firstLine(err), FileName))
				errs = append(errs, err)
			}
		}
		for _, d := range e.collapseDays(cutoff, today, done) {
			if err := e.archiveDay(p, d); err != nil {
				e.warnOnce(fmt.Sprintf("loghorn: DuckDB archive of %s failed (%s); its files stay as they are", dayName(d), firstLine(err)))
				errs = append(errs, err)
			}
		}
	}
	if err := e.expireArchives(cutoff); err != nil {
		e.warnOnce("loghorn: DuckDB archive expiry failed: " + firstLine(err))
		errs = append(errs, err)
	}
	if err := e.mergeArchives(today); err != nil {
		e.warnOnce("loghorn: DuckDB archive merge failed (the files stay as they are, and the merge is tried again later): " + firstLine(err))
		errs = append(errs, err)
	}
	if err := e.enforceCap(today); err != nil {
		e.warnOnce("loghorn: DuckDB archive cap failed (tried again at the next archive): " + firstLine(err))
		errs = append(errs, err)
	}
	e.schemaMu.Lock()
	defer e.schemaMu.Unlock()
	e.expireTallies(cutoff)
	if err := e.rebuildViews(); err != nil {
		errs = append(errs, err)
	}
	// Rows moved and tallies expired: a schema cached since the last write
	// is out of date.
	e.version.Add(1)
	return errors.Join(errs...)
}

func (e *Engine) closedDays(p *part, today int) []int {
	rows, err := e.wc.QueryContext(bg, "SELECT DISTINCT _id >> 32 AS d FROM "+p.ref()+" WHERE _id < ? ORDER BY d", int64(today)<<32)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []int
	for rows.Next() {
		var d int
		if rows.Scan(&d) == nil {
			out = append(out, d)
		}
	}
	return out
}

// collapseDays are the closed days (before today, from cutoff on) not in done
// that hold more than one current single-day file of one tag, as a day
// written by imports alone does: archiveDay makes them one file per tag. A
// day before cutoff is left to expireArchives, which deletes it next.
func (e *Engine) collapseDays(cutoff, today int, done map[int]bool) []int {
	type key struct {
		day int
		tag string
	}
	n := map[key]int{}
	var days []int
	for _, f := range e.arch.files {
		if f.superseded || f.first != f.last || f.first < cutoff || f.first >= today || done[f.first] {
			continue
		}
		k := key{f.first, f.tag}
		if n[k]++; n[k] == 2 && !slices.Contains(days, f.first) {
			days = append(days, f.first)
		}
	}
	return days
}

// archiveDay exports one day of p in one commit: the day's hot rows, with
// the rows of the day's earlier single-day archives of any tag (superseded
// ones aside) that aren't hot, go to new files that replace those
// archives, and the day's rows leave p. The app rows (_test false) go to
// an .app. file and the test rows to a .test. file, each only when there
// are any. Merged archives are never replaced: their days' late rows go to
// the new single-day files.
func (e *Engine) archiveDay(p *part, day int) error {
	lo, hi := int64(day)<<32, int64(day+1)<<32
	src := fmt.Sprintf("SELECT %s FROM %s WHERE _id >= %d AND _id < %d", columnList(), p.ref(), lo, hi)
	var replaces []archiveFile
	var paths []string
	for _, f := range e.arch.files {
		if f.first == day && f.last == day && !f.superseded {
			replaces = append(replaces, f)
			paths = append(paths, f.path)
		}
	}
	if len(paths) > 0 {
		src += " UNION ALL " + archiveSelect(paths) + " WHERE _id NOT IN (SELECT _id FROM " + p.ref() + ")"
	}
	// A row with _test NULL (none should be) goes with the app rows:
	// filtered out of both files, it would leave with the hot rows
	// unarchived (commit compares each file with its own source only).
	cond := [2]string{"_test IS NOT TRUE", "_test"} // app, test
	var n [2]int64
	if err := e.wc.QueryRowContext(bg, "SELECT count(*) FILTER (WHERE "+cond[0]+"), count(*) FILTER (WHERE "+cond[1]+") FROM ("+
		dedup("SELECT _id, _test FROM ("+src+")")+")").Scan(&n[0], &n[1]); err != nil {
		return fmt.Errorf("counting test rows: %w", err)
	}
	gen := e.nextGen()
	var out []newFile
	for i, test := range []bool{false, true} {
		if n[i] > 0 {
			out = append(out, newFile{name: archiveName(day, day, tagOf(test), gen),
				src: "SELECT * FROM (" + src + ") WHERE " + cond[i]})
		}
	}
	return e.commit(out, replaces, lo, hi)
}

// validateRows compares the rows of query src, one per _id as
// exportParquet writes them, with the Parquet file: the count, the ids, and
// hashes of every _raw, and of every attributes when attrs is set (a
// migration may change attributes, so it doesn't compare them), and that
// the file's _ts, _env, _test and vcs columns are what the writer stores (checkStored).
func (e *Engine) validateRows(src, file string, attrs bool) error {
	dst := archiveSelect([]string{file})
	if err := e.compareRows(e.wc, src, dst, attrs, true); err != nil {
		return err
	}
	return e.checkStored(dst)
}

// checkStored fails unless every row of query src holds what the writer
// stores: _ts equal to tsExpr (NULL where _time is), _env and _test set, and the vcs
// columns equal to the attributes' value (attrIdentitySQL). The vcs check
// reads attributes as JSON, so it runs in ranges of jsonBatch rows
// (idBounds), and so does naming the wrong column: one pass over a day of
// wide rows ran out of memory.
func (e *Engine) checkStored(src string) error {
	count := func(what, where string) (int64, error) {
		var n int64
		if err := e.wc.QueryRowContext(bg, "SELECT count(*) FROM ("+src+") WHERE "+where).Scan(&n); err != nil {
			return 0, fmt.Errorf("validating %s: %w", what, err)
		}
		return n, nil
	}
	if n, err := count("_ts", "_ts IS DISTINCT FROM "+tsExpr); err != nil || n > 0 {
		return orRows(err, "%d rows with _ts not their _time", n)
	}
	if n, err := count("_env", "_env IS NULL"); err != nil || n > 0 {
		return orRows(err, "%d rows with _env NULL", n)
	}
	if n, err := count("_test", "_test IS NULL"); err != nil || n > 0 {
		return orRows(err, "%d rows with _test NULL", n)
	}
	n, err := e.jsonBatch(src)
	if err != nil {
		return fmt.Errorf("validating, sizing: %w", err)
	}
	bounds, err := e.idBounds(src, n)
	if err != nil {
		return fmt.Errorf("validating, reading _id bounds: %w", err)
	}
	bad := func(a string) string { return ident(a) + " IS DISTINCT FROM " + attrIdentitySQL(a) }
	both := "(" + bad(record.AttrRepo) + " OR " + bad(record.AttrBranch) + ")"
	for _, in := range idRanges(bounds) {
		in += " AND "
		n, err := count("vcs columns", in+both)
		if err != nil {
			return err
		}
		if n == 0 {
			continue
		}
		// Name the first column that is wrong, in this range only.
		for _, a := range []string{record.AttrRepo, record.AttrBranch} {
			if n, err := count(a, in+bad(a)); err != nil || n > 0 {
				return orRows(err, "%d rows with "+a+" not its attribute", n)
			}
		}
		return fmt.Errorf("%d rows with vcs columns not their attributes", n)
	}
	return nil
}

// orRows is err, or the formatted count when err is nil.
func orRows(err error, format string, n int64) error {
	if err != nil {
		return err
	}
	return fmt.Errorf(format, n)
}

// compareRows compares the rows of queries src and dst as validateRows does;
// with once, src's rows count once per _id (dedup). Each row is reduced to
// its _id and hashes before any dedup, so the dedup sorts narrow rows: over
// whole rows it spilled, and took ~10 s for a day of 1M wide rows under 1 GB.
func (e *Engine) compareRows(c *sql.Conn, src, dst string, attrs, once bool) error {
	if e.failArchive {
		return errors.New("validation refused (test)")
	}
	hashed := func(q string) string {
		return "SELECT _id, hash(_raw) AS hr, hash(CAST(attributes AS VARCHAR)) AS ha FROM (" + q + ")"
	}
	from := hashed(src)
	if once {
		from = dedup(from)
	}
	agg := "SELECT count(*), min(_id), max(_id), sum(_id), bit_xor(hr)"
	if attrs {
		agg += ", bit_xor(ha)"
	} else {
		agg += ", NULL"
	}
	agg += " FROM "
	var a, b [6]any
	if err := c.QueryRowContext(bg, agg+"("+from+")").Scan(&a[0], &a[1], &a[2], &a[3], &a[4], &a[5]); err != nil {
		return fmt.Errorf("validating, reading the source: %w", err)
	}
	if err := c.QueryRowContext(bg, agg+"("+hashed(dst)+")").Scan(&b[0], &b[1], &b[2], &b[3], &b[4], &b[5]); err != nil {
		return fmt.Errorf("validating, reading the copy: %w", err)
	}
	if fmt.Sprint(a) != fmt.Sprint(b) {
		return fmt.Errorf("rows don't match their source: %v, want %v", b, a)
	}
	return nil
}

// expireArchives deletes the archives whose days all fall before cutoff,
// in one commit with no files. A merged file straddling the cutoff stays;
// archiveSelects hides its expired days. Writer side, schemaMu not held.
func (e *Engine) expireArchives(cutoff int) error {
	var gone []archiveFile
	for _, f := range e.arch.files {
		if f.last < cutoff {
			gone = append(gone, f)
		}
	}
	if len(gone) == 0 {
		return nil
	}
	return e.commit(nil, gone, 0, 0)
}

// expireTallies deletes the tallies and _instances rows of days before
// cutoff. Called with schemaMu held: the view is rebuilt next.
func (e *Engine) expireTallies(cutoff int) {
	for _, p := range e.parts {
		if p.file && p.writable {
			if err := e.exec("DELETE FROM "+p.fieldsRef()+" WHERE day < ?", cutoff); err != nil {
				e.warnOnce("loghorn: DuckDB: " + firstLine(err))
			}
			// A record id carries its arrival day in its high 32 bits.
			if err := e.exec("DELETE FROM "+p.instancesRef()+" WHERE last_id < ?", int64(cutoff)<<32); err != nil {
				e.warnOnce("loghorn: DuckDB: " + firstLine(err))
			}
		}
	}
}
