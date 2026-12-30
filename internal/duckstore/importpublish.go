package duckstore

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/jimbeveridge/loghorn/internal/record"
)

// importAppliedKey starts the MetaTable key, import-applied:<gen>, of the
// marker that a publish's side tables are in the database file: written in
// the transaction that adds them, deleted once the publish is finished.
const importAppliedKey = "import-applied:"

// defaultImportIdle is how long the sink waits, once no request is under
// way, before it publishes the open part; copied into Engine.importIdle at
// open (tests lower it).
var defaultImportIdle = 30 * time.Second

// publishImport publishes the closed part ip: its rows go to import files
// (one per day and tag, sharing one gen), its _fields and _instances rows to
// the database file's, once, and the scratch file goes. Steps (each crash
// point is finished or undone at the next open):
//
//  0. While the database file has failed this run, nothing is published:
//     the part stays attached and pending.
//  1. On a connection of its own, holding no engine lock (the sink keeps
//     writing, the writer keeps archiving), writes the files as .tmp.
//  2. Under wmu: takes the gen (after the export, so a file the writer
//     published meanwhile has a lower one and never supersedes these),
//     writes the journal, renames the files and marks the journal
//     published.
//  3. Under schemaMu too: adds the side tables with the marker in one
//     transaction, and swaps the part for the files in the views.
//  4. Detaches and deletes the scratch file, the journal, then the marker.
//
// A failure before step 3's commit leaves the part pending, to be tried
// again; from then on ip.published is set and it is never published again.
func (e *Engine) publishImport(ip *importPart) error {
	name := filepath.Base(ip.path)
	notNow := func() {
		e.warnOnce("loghorn: DuckDB: not publishing import " + name + ": the database file failed this run; it stays in " + ImportDir + "/ and is published at the next start")
	}
	e.wmu.Lock()
	failed := e.failed
	if failed {
		notNow()
	}
	e.wmu.Unlock()
	if failed {
		return nil
	}
	dir := e.archiveDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}

	// Step 1.
	type dayTag struct {
		day  int
		test bool
	}
	c, err := e.db.Conn(bg)
	if err != nil {
		return fmt.Errorf("duckdb: %w", err)
	}
	var keys []dayTag
	rows, err := c.QueryContext(bg, "SELECT DISTINCT _id >> 32 AS d, _test IS TRUE AS t FROM "+ip.p.ref()+" ORDER BY d, t")
	if err == nil {
		for rows.Next() {
			var k dayTag
			if err = rows.Scan(&k.day, &k.test); err != nil {
				break
			}
			keys = append(keys, k)
		}
		if err == nil {
			err = rows.Err()
		}
		rows.Close()
	}
	var out []newFile
	for _, k := range keys {
		cond := appRowCond
		if k.test {
			cond = testRowCond
		}
		out = append(out, newFile{
			name: "import-" + strconv.Itoa(ip.n) + "." + dayName(k.day) + "." + tagOf(k.test) + ".parquet",
			src: fmt.Sprintf("SELECT %s FROM %s WHERE _id >= %d AND _id < %d AND %s",
				columnList(), ip.p.ref(), int64(k.day)<<32, int64(k.day+1)<<32, cond),
		})
	}
	var written []archiveFile
	if err == nil && len(out) > 0 {
		var meta []byte
		if meta, err = json.Marshal(commitMeta{Import: name, Files: []string{}, Replaces: []string{}}); err == nil {
			written, err = e.writeFiles(c, dir, out, meta)
		}
	}
	c.Close()
	if err != nil {
		return fmt.Errorf("duckdb: publishing import %s: %w", name, err)
	}
	if e.afterImportExport != nil {
		if err := e.afterImportExport(); err != nil {
			return err
		}
	}

	// Step 2.
	e.wmu.Lock()
	defer e.wmu.Unlock()
	if e.failed {
		removeTmps(dir, out)
		notNow()
		return nil
	}
	gen := e.nextGen()
	final := make([]newFile, len(out))
	added := make([]archiveFile, len(out))
	jm := commitMeta{Gen: gen, Files: []string{}, Replaces: []string{}, Import: name}
	for i, k := range keys {
		final[i].name = importArchiveName(k.day, tagOf(k.test), gen)
		added[i] = archiveFile{first: k.day, last: k.day, tag: tagOf(k.test), gen: gen, imported: true,
			path: filepath.Join(dir, final[i].name), bytes: written[i].bytes}
		jm.Files = append(jm.Files, final[i].name)
	}
	journal := func() error {
		data, err := json.Marshal(jm)
		if err == nil {
			err = writeJournal(dir, gen, data)
		}
		return err
	}
	if err := journal(); err != nil {
		removeTmps(dir, out)
		return err
	}
	if e.stopImportAfter == 1 {
		return errStopped
	}
	for i := range out {
		if err = os.Rename(filepath.Join(dir, out[i].name+".tmp"), added[i].path); err != nil {
			break
		}
	}
	if err == nil {
		err = syncFile(dir)
	}
	if err != nil {
		removeTmps(dir, out)
		e.unpublish(final, gen)
		return err
	}
	if e.stopImportAfter == 2 {
		return errStopped
	}
	jm.Published = true
	if err := journal(); err != nil {
		e.unpublish(final, gen)
		return err
	}
	if e.stopImportAfter == 3 {
		return errStopped
	}

	// Step 3.
	e.schemaMu.Lock()
	if err := e.applyImport(ip.p, gen); err != nil {
		e.schemaMu.Unlock()
		// Nothing can have replaced the files: they were never listed.
		e.unpublish(final, gen)
		return err
	}
	ip.published = true
	if e.stopImportAfter == 4 {
		e.schemaMu.Unlock()
		return errStopped
	}
	e.parts = slices.DeleteFunc(e.parts, func(p *part) bool { return p == ip.p })
	e.arch.files = sortArchives(append(e.arch.files, added...))
	verr := e.rebuildViews()
	e.version.Add(1)
	e.schemaMu.Unlock()
	e.refreshIndexer(ip.p)
	if verr != nil {
		// The views may still read the part: keep it, its scratch file and
		// the marker, so the next open finishes the publish.
		return verr
	}

	// Step 4.
	return e.finishImport(gen, ip.path)
}

// applyImport adds part p's _fields and _instances rows to the database
// file's, with the import-applied:<gen> marker, in one transaction on the
// writer's connection. With wmu and schemaMu held. The COMMIT comes before
// rebuildViews drops p, so a test reading tallies while a publish may run
// holds e.ReadLock(); an unlocked read can count both.
func (e *Engine) applyImport(p *part, gen int) error {
	db := ident(fileAlias) + ".main."
	if err := e.exec(metaDDL(fileAlias)); err != nil {
		return err
	}
	if err := e.exec("BEGIN TRANSACTION"); err != nil {
		return err
	}
	err := e.exec("INSERT INTO " + db + "_fields SELECT * FROM " + p.fieldsRef() + fieldsUpsert)
	if err == nil {
		err = e.exec("INSERT INTO " + db + "_instances (" + instanceColumns + ") SELECT " + instanceColumns +
			" FROM " + p.instancesRef() + instancesUpsert)
	}
	if err == nil {
		err = e.exec("INSERT INTO "+db+MetaTable+" VALUES (?, '')", importAppliedKey+strconv.Itoa(gen))
	}
	if err == nil {
		err = e.exec("COMMIT")
	}
	if err != nil {
		e.exec("ROLLBACK")
	}
	return err
}

// refreshIndexer brings the writer's indexer up to date with a published
// part's _instances: its test processes are tests, and its pid sessions are
// read again from the views when next needed. With wmu held.
func (e *Engine) refreshIndexer(p *part) {
	err := func() error {
		rows, err := e.wc.QueryContext(bg, "SELECT kind, key FROM "+p.instancesRef()+" WHERE test")
		if err != nil {
			return err
		}
		for rows.Next() {
			var k procKey
			if err := rows.Scan(&k.kind, &k.key); err != nil {
				rows.Close()
				return err
			}
			e.ix.tests[k] = true
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		rows, err = e.wc.QueryContext(bg, "SELECT coalesce(app_key, ''), coalesce(host, ''), coalesce(service, ''), pid FROM "+
			p.instancesRef()+" WHERE kind = ? AND pid IS NOT NULL", record.IndexPid)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var k pidKey
			if err := rows.Scan(&k.app, &k.host, &k.service, &k.pid); err != nil {
				return err
			}
			delete(e.ix.sessions, k)
		}
		return rows.Err()
	}()
	if err != nil {
		// The caches may be stale: start them again from the views.
		e.ix.tests = map[procKey]bool{}
		e.ix.sessions = map[pidKey]pidSession{}
	}
}

// finishImport is a publish's step 4 for gen: it detaches the scratch file
// (its catalog import_<n>, if attached) and deletes it, then the journal,
// then the marker. A scratch file or journal already gone is no error.
// With wmu held.
func (e *Engine) finishImport(gen int, scratch string) error {
	if n, ok := importN(filepath.Base(scratch)); ok {
		if err := e.exec("DETACH DATABASE IF EXISTS " + ident("import_"+strconv.Itoa(n))); err != nil {
			return err
		}
	}
	for _, p := range []string{scratch, scratch + ".wal"} {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if err := syncFile(filepath.Dir(scratch)); err != nil {
		return err
	}
	if e.stopImportAfter == 5 {
		return errStopped
	}
	dir := e.archiveDir()
	if err := os.Remove(filepath.Join(dir, journalName(gen))); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := syncFile(dir); err != nil {
		return err
	}
	if e.stopImportAfter == 6 {
		return errStopped
	}
	return e.exec("DELETE FROM "+ident(fileAlias)+".main."+MetaTable+" WHERE key = ?", importAppliedKey+strconv.Itoa(gen))
}

// recoverImports finishes or undoes, at open, the import publishes a crash
// interrupted, given their journals (listArchives) and the scratch parts
// attachImports re-attached. It runs after the archives are listed and
// before the superseded ones are noted, so before EnsureInstances rebuilds
// _instances from the records: a publish's tallies are in the database file
// before any rebuild reads its files. Nothing else runs yet, so it takes no
// lock. For each journal:
//
//   - Every file present, or the journal marked published: the batch is
//     published. Without its import-applied marker the side tables are added
//     from the scratch part (which must be attached), then the publish is
//     finished (step 4); with the marker, it is only finished (the scratch
//     file may be gone).
//   - Otherwise it is undone: its files are removed and the journal goes. The
//     scratch part stays attached and is published again later.
//
// Then a marker left with no journal (step 4 stopped before deleting it) is
// deleted.
func (e *Engine) recoverImports(js []commitMeta) error {
	meta := ident(fileAlias) + ".main." + MetaTable
	if err := e.exec(metaDDL(fileAlias)); err != nil {
		return err
	}
	dir := e.archiveDir()
	for _, j := range js {
		jpath := filepath.Join(dir, journalName(j.Gen))
		published := j.Published
		if !published {
			present := map[string]bool{}
			for _, f := range e.arch.files {
				present[filepath.Base(f.path)] = true
			}
			published = true
			for _, f := range j.Files {
				published = published && present[f]
			}
		}
		if !published {
			gone := map[string]bool{}
			for _, f := range j.Files {
				p := filepath.Join(dir, f)
				if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
					return fmt.Errorf("import recovery: %w", err)
				}
				gone[p] = true
			}
			e.arch.files = slices.DeleteFunc(e.arch.files, func(f archiveFile) bool { return gone[f.path] })
			if err := syncFile(dir); err != nil {
				return err
			}
			if err := os.Remove(jpath); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			if err := syncFile(dir); err != nil {
				return err
			}
			continue
		}
		var applied int
		if err := e.wc.QueryRowContext(bg, "SELECT count(*) FROM "+meta+" WHERE key = ?", importAppliedKey+strconv.Itoa(j.Gen)).Scan(&applied); err != nil {
			return err
		}
		alias := ""
		if n, ok := importN(j.Import); ok {
			alias = "import_" + strconv.Itoa(n)
		}
		i := slices.IndexFunc(e.parts, func(p *part) bool { return p.imported && p.alias == alias })
		if applied == 0 {
			if i < 0 {
				return fmt.Errorf("import recovery: %s: published import %s has no scratch file to add its tallies from", jpath, j.Import)
			}
			if err := e.applyImport(e.parts[i], j.Gen); err != nil {
				return fmt.Errorf("import recovery: %s: %w", j.Import, err)
			}
		}
		if i >= 0 {
			e.parts = slices.Delete(e.parts, i, i+1)
		}
		if err := e.finishImport(j.Gen, filepath.Join(e.files.Dir, ImportDir, j.Import)); err != nil {
			return fmt.Errorf("import recovery: %s: %w", j.Import, err)
		}
	}
	// No import journal is left: a marker still there lost its journal.
	if err := e.exec("DELETE FROM " + meta + " WHERE starts_with(key, '" + importAppliedKey + "')"); err != nil {
		return err
	}
	markSuperseded(e.arch.files)
	return nil
}

// closeImports publishes the import parts at Close, before the writer
// stops: the sink takes no more requests, the background publisher
// finishes, and the open part and every pending one are published. A part
// that fails stays in duckdb-import/, checkpointed by closeFiles, and is
// published at the next start.
func (e *Engine) closeImports() {
	e.mu.Lock()
	closing := e.closing
	e.mu.Unlock()
	e.impMu.Lock()
	k := e.imp
	e.impMu.Unlock()
	if closing || k == nil {
		return
	}
	k.mu.Lock()
	if k.closed {
		k.mu.Unlock()
		return
	}
	k.closed = true
	if k.idle != nil {
		k.idle.Stop()
	}
	k.mu.Unlock()
	k.pubWG.Wait()
	k.mu.Lock()
	k.rotate() // starts no publisher: the sink is closed
	k.mu.Unlock()
	k.drain()
}
