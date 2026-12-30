package duckstore

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/record"
)

// The v5 finish. Version 5's column step gives every stored row its own test
// mark (_test), but a version 4 store holds rows a test process wrote
// without one (a test's child spans, a process marked by another record) and
// archives that hold app and test rows together (mixed files: untagged, or
// an earlier version's producer files). The finish, run by Migrate once
// every file is at version 5, gives those rows the process rule and replaces
// every mixed file with app and test files.

// testSplitKey, in the DuckDB file's MetaTable, says the v5 finish is under
// way: written with the version 5 stamp when the file crosses from version
// 4, deleted when the finish is done.
const testSplitKey = "test_split"

// Memory tables of the finish: the ids of the rows the process rule marks
// test (stored _test false), and a group's duplicate rows to drop.
const (
	migTestIDs = "memory.main.mig_test_ids"
	migLosers  = "memory.main.mig_losers"
)

// splitPending reports whether the v5 finish is pending in dir: the DuckDB
// file holds testSplitKey, or a mixed archive is current (not superseded).
// It changes nothing but what listArchives does (crash recovery).
func (e *Engine) splitPending(dir string) (bool, error) {
	files, _, err := listArchives(filepath.Join(dir, ArchiveDir))
	if err != nil {
		return false, err
	}
	for _, f := range files {
		if f.tag == "" && !f.superseded {
			return true, nil
		}
	}
	path := filepath.Join(dir, FileName)
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err := e.exec("ATTACH " + lit(path) + " AS " + ident(checkAlias) + " (READ_ONLY)"); err != nil {
		return false, fmt.Errorf("%s: %w", path, errors.New(firstLine(err)))
	}
	noMeta, err := e.missingTable(checkAlias, MetaTable)
	var n int
	if err == nil && !noMeta {
		err = e.wc.QueryRowContext(bg, "SELECT count(*) FROM "+ident(checkAlias)+".main."+MetaTable+" WHERE key = ?", testSplitKey).Scan(&n)
	}
	if derr := e.exec("DETACH " + ident(checkAlias)); err == nil {
		err = derr
	}
	if err != nil {
		return false, fmt.Errorf("%s: %w", path, errors.New(firstLine(err)))
	}
	return n > 0, nil
}

// finishSplit is the v5 finish, on an engine of its own over o.Dir's files
// (openFileEngine; the migrator's engine has nothing attached by now):
//
//  1. The ids of the rows of a test process (an instance, pid session or
//     launch with any row _test) whose own _test is false, over the DuckDB
//     file's rows and every current archive (mig_test_ids).
//  2. Those hot rows get _test true, a bounded _id range per transaction.
//  3. Each group of overlapping current files holding a mixed one
//     (splitGroups) is replaced by app and test files, one commit per group
//     (splitGroup), the rows of mig_test_ids marked test.
//  4. testSplitKey is deleted, and the run index loses its stamp (its test
//     column reads _test), so EnsureInstances rebuilds it.
//
// Every step can run again: a failure or a crash anywhere leaves a store the
// next call finishes (step 1 finds the same processes in the rows, marked or
// not; a split group's files are tagged, so it is no longer a group), and
// meanwhile the mixed files left are read through the mode views' _test
// filter.
func (m migrator) finishSplit(in config.Input, warn func(string), o MigrateOptions, p *progress) (err error) {
	e, err := openFileEngine(in, warn, FileOptions{Dir: o.Dir, NoMerge: true})
	if err != nil {
		return err
	}
	defer func() {
		if cerr := e.Close(); err == nil {
			err = cerr
		}
	}()
	e.stopCommitAfter = m.stopCommitAfter
	// Not hardened: spill beside the files, as the migrator does.
	if err := e.exec("SET temp_directory = " + lit(filepath.Join(o.Dir, ".duckdb-tmp"))); err != nil {
		return err
	}
	p.printf("loghorn:   marking the rows of test processes…\n")
	p.name = "test processes"
	p.status()
	if err := e.testProcessIDs(); err != nil {
		return fmt.Errorf("finding test processes: %w", err)
	}
	if err := e.relabelHot(); err != nil {
		return fmt.Errorf("marking test rows in %s: %w", FileName, err)
	}
	groups := splitGroups(e.arch.files)
	p.total = len(groups)
	for i, g := range groups {
		if m.failAfterGroups > 0 && i == m.failAfterGroups {
			return errors.New("split refused (test)")
		}
		first, last := g[0].first, g[0].last
		for _, f := range g {
			first, last = min(first, f.first), max(last, f.last)
		}
		name := "records-" + dayName(first)
		if last != first {
			name += "_" + dayName(last)
		}
		p.begin(i+1, name+" (split)", -1)
		if err := e.splitGroup(g); err != nil {
			return fmt.Errorf("splitting %s: %w", name, err)
		}
		p.end()
	}
	for _, t := range []string{migTestIDs, migLosers} {
		e.exec("DROP TABLE IF EXISTS " + t)
	}
	return e.inTx(func() error {
		if err := e.exec("DELETE FROM "+ident(fileAlias)+".main."+MetaTable+" WHERE key = ?", testSplitKey); err != nil {
			return err
		}
		return e.unstampInstances(fileAlias)
	})
}

// testProcessIDs fills mig_test_ids: the _id of every row (DuckDB file and
// current archives, rebuildSource) whose instance, pid session or launch
// (keyedSQL; a per-day group is no process) has a row with _test, and whose
// own _test is false. The facts of the rows that belong to a process
// (factsSQL, which parses attributes) are read first into a narrow table,
// in ranges of jsonBatch rows (idBounds): one pass over wide rows ran out of
// memory. Then two passes over keyedOver of that table: the processes,
// grouped, then their rows, a semi join.
func (e *Engine) testProcessIDs() error {
	const facts, procs = "memory.main.mig_facts", "memory.main.mig_test_procs"
	defer e.exec("DROP TABLE IF EXISTS " + facts)
	defer e.exec("DROP TABLE IF EXISTS " + procs)
	src := e.rebuildSource(e.dest)
	of := func(rows string) string {
		return "SELECT * FROM (" + e.factsSQL(rows) + ") WHERE inst IS NOT NULL OR pid IS NOT NULL OR run_id IS NOT NULL"
	}
	if err := e.exec("CREATE OR REPLACE TABLE " + facts + " AS " + of(src) + " LIMIT 0"); err != nil {
		return err
	}
	n, err := e.jsonBatch(src)
	if err != nil {
		return err
	}
	bounds, err := e.idBounds(src, n)
	if err != nil {
		return err
	}
	for _, in := range idRanges(bounds) {
		if err := e.exec("INSERT INTO " + facts + " " + of("SELECT * FROM ("+src+") WHERE "+in)); err != nil {
			return err
		}
	}
	keyed := keyedOver("SELECT * FROM " + facts)
	for _, q := range []string{
		"CREATE OR REPLACE TABLE " + procs + " AS SELECT kind, key FROM (" + keyed + ") WHERE kind <> '" + record.IndexGroup + "' GROUP BY kind, key HAVING bool_or(test)",
		"CREATE OR REPLACE TABLE " + migTestIDs + " AS SELECT DISTINCT k._id FROM (" + keyed + ") k SEMI JOIN " + procs + " p ON k.kind = p.kind AND k.key = p.key WHERE k._id IS NOT NULL AND NOT coalesce(k.test, false)",
	} {
		if err := e.exec(q); err != nil {
			return err
		}
	}
	return nil
}

// relabelHot sets _test on the DuckDB file's rows in mig_test_ids, one
// transaction per range of migrateBatch rows (idBounds).
func (e *Engine) relabelHot() error {
	ref := e.dest.ref()
	bounds, err := e.idBounds("SELECT _id FROM "+ref, migrateBatch)
	if err != nil {
		return err
	}
	for _, in := range idRanges(bounds) {
		if err := e.inTx(func() error {
			return e.exec("UPDATE " + ref + " SET _test = true WHERE NOT _test AND _id IN (SELECT _id FROM " + migTestIDs + ") AND " + in)
		}); err != nil {
			return err
		}
	}
	return nil
}

// splitGroups are the groups the finish replaces: the current files (sorted
// oldest first) in chains of overlapping days, as mergeGroups builds its
// sets, keeping the chains with a mixed file. A chain holds every current
// file its range overlaps, whatever the tag, so the split's outputs replace
// all of them and markSuperseded's rules never weigh an output against a
// file of its range the split left.
func splitGroups(files []archiveFile) [][]archiveFile {
	var cur []archiveFile
	for _, f := range files {
		if !f.superseded {
			cur = append(cur, f)
		}
	}
	cur = sortArchives(cur)
	var chains [][]archiveFile
	last := 0
	for _, f := range cur {
		if len(chains) > 0 && f.first <= last {
			chains[len(chains)-1] = append(chains[len(chains)-1], f)
			last = max(last, f.last)
			continue
		}
		chains = append(chains, []archiveFile{f})
		last = f.last
	}
	return slices.DeleteFunc(chains, func(c []archiveFile) bool {
		return !slices.ContainsFunc(c, func(f archiveFile) bool { return f.tag == "" })
	})
}

// splitGroup replaces the files of g in one commit with app and test files
// at one new gen: for each distinct range (first, last) in g, the rows of
// that range's files, _test set on the ids of mig_test_ids, split by
// _test. A row whose _id is in more than one file of g is kept only in the
// file of the highest gen (ties: the last name), so the outputs hold each
// _id once; the duplicates are found from _id and file name alone. Empty
// outputs are left out. Before the commit, the outputs' rows are counted
// against the group's distinct ids.
func (e *Engine) splitGroup(g []archiveFile) error {
	gen := e.nextGen()
	paths := make([]string, len(g))
	values := make([]string, len(g))
	for i, f := range g {
		paths[i] = f.path
		values[i] = fmt.Sprintf("(%s, %d)", lit(f.path), f.gen)
	}
	files := func(ps []string) string {
		q := make([]string, len(ps))
		for i, p := range ps {
			q[i] = lit(p)
		}
		return "read_parquet([" + strings.Join(q, ", ") + "], union_by_name = true, filename = true)"
	}
	ids := "SELECT _id, filename FROM " + files(paths)
	if err := e.exec("CREATE OR REPLACE TABLE " + migLosers + " AS SELECT _id, filename FROM (" +
		"SELECT f._id, f.filename, row_number() OVER (PARTITION BY f._id ORDER BY v.gen DESC, f.filename DESC) AS n " +
		"FROM (" + ids + ") f JOIN (VALUES " + strings.Join(values, ", ") + ") v(path, gen) ON f.filename = v.path " +
		"WHERE f._id IN (SELECT _id FROM (" + ids + ") GROUP BY _id HAVING count(*) > 1)) WHERE n > 1"); err != nil {
		return fmt.Errorf("finding duplicate rows: %w", err)
	}
	var want int64
	if err := e.wc.QueryRowContext(bg, "SELECT count(DISTINCT _id) FROM "+files(paths)).Scan(&want); err != nil {
		return err
	}
	type span struct{ first, last int }
	var spans []span
	byRange := map[span][]string{}
	for _, f := range g {
		s := span{f.first, f.last}
		if _, ok := byRange[s]; !ok {
			spans = append(spans, s)
		}
		byRange[s] = append(byRange[s], f.path)
	}
	test := "(coalesce(_test, false) OR coalesce(_id IN (SELECT _id FROM " + migTestIDs + "), false))"
	var out []newFile
	var got int64
	for _, s := range spans {
		src := "SELECT " + columnList() + " FROM (SELECT * EXCLUDE (filename) REPLACE (CAST(attributes AS JSON) AS attributes, " + test + " AS _test) FROM " +
			files(byRange[s]) + " r ANTI JOIN " + migLosers + " l ON r._id = l._id AND r.filename = l.filename)"
		var n [2]int64
		if err := e.wc.QueryRowContext(bg, "SELECT count(*) FILTER (WHERE NOT _test), count(*) FILTER (WHERE _test) FROM ("+src+")").Scan(&n[0], &n[1]); err != nil {
			return fmt.Errorf("counting rows: %w", err)
		}
		for i, t := range []bool{false, true} {
			if n[i] == 0 {
				continue
			}
			got += n[i]
			cond := "NOT _test"
			if t {
				cond = "_test"
			}
			out = append(out, newFile{name: archiveName(s.first, s.last, tagOf(t), gen), src: "SELECT * FROM (" + src + ") WHERE " + cond})
		}
	}
	if got != want {
		return fmt.Errorf("the split holds %d rows of %d ids", got, want)
	}
	return e.commit(out, g, 0, 0)
}
