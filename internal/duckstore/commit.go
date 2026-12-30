package duckstore

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Archive names (see the archive-retention design):
//
//	records-<first>.parquet                               legacy: mixed, one day, gen 0
//	records-<first>[_<last>].<tag>.g<gen>.parquet         tag app or test
//	records-<first>[_<last>][.<producer>].g<gen>.parquet  legacy: mixed
//
// <first> and <last> are YYYY-MM-DD (_<last> only for a file spanning
// days), <tag> says which rows the file holds (app: _test false, test:
// _test true) and <gen> the commit that published the file: one more than
// any gen in the folder then, so a name is never reused. Every file a
// commit writes is tagged; an untagged file (no tag, or an earlier
// version's 12 hex digit producer key) holds both kinds of rows: a mixed
// file, which only the v5 split replaces.

// Archive tags: which rows a file holds.
const (
	tagApp  = "app"
	tagTest = "test"
)

// tagOf is the tag of a file holding rows with _test = test.
func tagOf(test bool) string {
	if test {
		return tagTest
	}
	return tagApp
}

// archiveName is the name of an archive of days first..last with tag (""
// gives the untagged, mixed form: test fixtures only).
func archiveName(first, last int, tag string, gen int) string {
	n := archivePrefix + dayName(first)
	if gen == 0 && tag == "" && first == last {
		return n + ".parquet"
	}
	if last != first {
		n += "_" + dayName(last)
	}
	if tag != "" {
		n += "." + tag
	}
	return n + ".g" + strconv.Itoa(gen) + ".parquet"
}

// importArchiveName is the name of an import file: rows of one day, of one
// tag (app or test), written by an import's publish. A day may hold several,
// which coexist until archiveDay replaces them.
func importArchiveName(day int, tag string, gen int) string {
	return archivePrefix + dayName(day) + "." + tag + ".i" + strconv.Itoa(gen) + ".parquet"
}

// parseArchiveName reads an archive's name; ok is false for anything else.
// tag is app or test, or "" for a mixed file: untagged, legacy (gen 0) or
// an earlier version's producer file (legacyProducer). imported is set for
// an import file (importArchiveName), which is tagged and of one day.
func parseArchiveName(name string) (first, last int, tag string, legacyProducer bool, gen int, imported, ok bool) {
	rest, ok1 := strings.CutPrefix(name, archivePrefix)
	rest, ok2 := strings.CutSuffix(rest, ".parquet")
	if !ok1 || !ok2 {
		return 0, 0, "", false, 0, false, false
	}
	parts := strings.Split(rest, ".")
	switch len(parts) {
	case 1: // legacy
	case 2, 3:
		g, found := strings.CutPrefix(parts[len(parts)-1], "g")
		if !found && len(parts) == 3 && (parts[1] == tagApp || parts[1] == tagTest) {
			g, found = strings.CutPrefix(parts[2], "i")
			imported = found
		}
		n, err := strconv.Atoi(g)
		if !found || err != nil || n < 1 || g != strconv.Itoa(n) {
			return 0, 0, "", false, 0, false, false
		}
		gen = n
		if len(parts) == 3 {
			switch p := parts[1]; {
			case p == tagApp || p == tagTest:
				tag = p
			case isProducerKey(p):
				legacyProducer = true
			default:
				return 0, 0, "", false, 0, false, false
			}
		}
	default:
		return 0, 0, "", false, 0, false, false
	}
	days := strings.Split(parts[0], "_")
	if len(days) > 2 || (len(days) == 2 && (gen == 0 || imported)) {
		return 0, 0, "", false, 0, false, false
	}
	var ds []int
	for _, s := range days {
		d, err := time.Parse("2006-01-02", s)
		if err != nil {
			return 0, 0, "", false, 0, false, false
		}
		ds = append(ds, int(d.Unix()/86400))
	}
	first, last = ds[0], ds[len(ds)-1]
	if last <= first && len(ds) == 2 {
		return 0, 0, "", false, 0, false, false
	}
	return first, last, tag, legacyProducer, gen, imported, true
}

// isProducerKey reports whether s is an earlier version's producer key: 12
// lowercase hex digits.
func isProducerKey(s string) bool {
	if len(s) != 12 {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// kvCommitKey is the Parquet key-value metadata key of an archive's commit,
// beside kvVersionKey.
const kvCommitKey = "loghorn.commit"

// commitMeta is a commit: the files it published and the ones they
// replace, by name. Each published file carries it (kvCommitKey), and so
// does the commit's journal while the commit is under way.
type commitMeta struct {
	Gen      int      `json:"gen"`
	Files    []string `json:"files"`
	Replaces []string `json:"replaces"`
	// Published is set in the journal once every file is renamed and the
	// folder synced: from then on the files may be replaced by later
	// commits, so recovery finishes the commit without looking for them.
	Published bool `json:"published,omitempty"`
	// Import is the scratch file (import-<n>.duckdb) an import's publish
	// moves to its files (publishImport).
	Import string `json:"import,omitempty"`
}

// newFile is one file a commit publishes: its name and the SELECT of the
// rows it holds (any duplicate _id is kept once).
type newFile struct {
	name, src string
}

// errStopped is what a commit stopped by the stopCommitAfter test hook
// returns, leaving the archive as a crash at that point would.
var errStopped = errors.New("commit stopped (test)")

// journalName is a commit's journal: the commitMeta, present from before
// its first file is published until its replaced files are gone. Only a
// commit with a journal can be half done, so recovery looks at no other
// (a published file can later be replaced or evicted, which would make
// its commit look incomplete by its files alone).
func journalName(gen int) string { return "commit-" + strconv.Itoa(gen) + ".json" }

// nextGen is one more than any gen in the archive folder (published,
// temporary or journaled) and any gen this engine gave out.
func (e *Engine) nextGen() int {
	g := e.arch.gen
	entries, _ := os.ReadDir(e.archiveDir())
	for _, en := range entries {
		name := strings.TrimSuffix(en.Name(), ".tmp")
		if _, _, _, _, n, _, ok := parseArchiveName(name); ok {
			g = max(g, n)
		} else if s, ok := strings.CutPrefix(name, "commit-"); ok {
			if n, err := strconv.Atoi(strings.TrimSuffix(s, ".json")); err == nil {
				g = max(g, n)
			}
		}
	}
	e.arch.gen = g + 1
	return e.arch.gen
}

// dedup selects src's rows with one row per _id (rows with one _id are one
// record, so any copy will do).
func dedup(src string) string {
	return "SELECT * FROM (" + src + ") QUALIFY row_number() OVER (PARTITION BY _id ORDER BY _id) = 1"
}

// commit publishes the files out and replaces the archives replaces with
// them, and deletes the hot rows with lo <= _id < hi (none when lo == hi).
// Writer side, wmu held, schemaMu not held. Steps:
//
//  1. Writes each file as <name>.tmp, checks the files together hold
//     exactly the rows of their sources (deduplicated by _id, each _id
//     once), and syncs them; then writes the journal.
//  2. Renames each to its name and syncs the folder.
//  3. Under schemaMu: replaces the archives in the listing, deletes the hot
//     rows and rebuilds the views. Readers see either the old files (and
//     hot rows) or the new ones, never both.
//  4. Deletes the replaced files, then the journal.
//
// A failure before step 3 publishes nothing; a crash anywhere is undone or
// finished by recoverCommits at the next open. A commit with no files only
// deletes (expiry, eviction): it needs no journal.
func (e *Engine) commit(out []newFile, replaces []archiveFile, hotLo, hotHi int64) error {
	if len(out) == 0 && hotLo < hotHi {
		return errors.New("archive commit: hot rows deleted with no file to hold them")
	}
	dir := e.archiveDir()
	meta := commitMeta{Files: []string{}, Replaces: []string{}}
	for _, f := range replaces {
		meta.Replaces = append(meta.Replaces, filepath.Base(f.path))
	}
	var added []archiveFile
	if len(out) > 0 {
		var err error
		if added, err = e.writeCommit(out, &meta); err != nil {
			return err
		}
		renamed := 0
		for _, f := range out {
			p := filepath.Join(dir, f.name)
			if err = os.Rename(p+".tmp", p); err != nil {
				break
			}
			renamed++
			if e.stopCommitAfter == 1 {
				return errStopped
			}
		}
		if err == nil {
			err = syncFile(dir)
		}
		if err != nil {
			e.unpublish(out, meta.Gen)
			return err
		}
		if e.stopCommitAfter == 2 {
			return errStopped
		}
		// Mark the journal published before anything can replace a file
		// of the commit (step 3 on).
		meta.Published = true
		data, err := json.Marshal(meta)
		if err == nil {
			err = writeJournal(dir, meta.Gen, data)
		}
		if err != nil {
			e.unpublish(out, meta.Gen)
			return err
		}
	}
	e.schemaMu.Lock()
	gone := map[string]bool{}
	for _, f := range replaces {
		gone[f.path] = true
	}
	files := slices.DeleteFunc(e.arch.files, func(f archiveFile) bool { return gone[f.path] })
	e.arch.files = sortArchives(append(files, added...))
	var errs []error
	if hotLo < hotHi {
		if err := e.exec("DELETE FROM "+e.dest.ref()+" WHERE _id >= ? AND _id < ?", hotLo, hotHi); err != nil {
			errs = append(errs, err)
		}
	}
	verr := e.rebuildViews()
	e.version.Add(1)
	e.schemaMu.Unlock()
	if verr != nil {
		// The views may still read the replaced files: keep them (and the
		// journal, so the next open finishes the commit).
		return errors.Join(append(errs, verr)...)
	}
	if e.stopCommitAfter == 3 {
		return errStopped
	}
	removed := true
	for _, f := range replaces {
		if err := os.Remove(f.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs, removed = append(errs, err), false
		}
	}
	if len(replaces) > 0 {
		err := syncFile(dir)
		if e.failReplaceSync {
			err = errors.New("sync failed (test)")
		}
		if err != nil {
			errs, removed = append(errs, err), false
		}
	}
	if len(out) > 0 && removed {
		// A replaced file that couldn't be removed, or whose removal may not
		// have reached the disk, keeps the journal, so the next open removes
		// it: without the journal a replaced file that came back would be
		// read next to its replacement.
		os.Remove(filepath.Join(dir, journalName(meta.Gen)))
	}
	return errors.Join(errs...)
}

// writeCommit is commit's step 1: the files of out as .tmp, checked and on
// disk, and the journal. It sets meta's gen and files, and returns the
// listing entries of the files once published.
//
// The files are checked only against their own sources (never checkStored),
// and commit then deletes the whole hot range: a row that no source selects
// is lost. The sources must put every row in exactly one file (a NULL-safe
// condition such as IS NOT TRUE, not = false).
func (e *Engine) writeCommit(out []newFile, meta *commitMeta) ([]archiveFile, error) {
	dir := e.archiveDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	for _, f := range out {
		// Every new file is tagged: an untagged one would hold both kinds
		// of rows. An import file is written by a publish only.
		_, _, tag, _, g, imported, ok := parseArchiveName(f.name)
		ok = ok && tag != "" && !imported
		if !ok || g == 0 || (meta.Gen != 0 && g != meta.Gen) {
			return nil, fmt.Errorf("archive commit: bad file name %q", f.name)
		}
		meta.Gen = g
		meta.Files = append(meta.Files, f.name)
	}
	commitJSON, err := json.Marshal(meta)
	if err != nil {
		return nil, err
	}
	added, err := e.writeFiles(e.wc, dir, out, commitJSON)
	if err != nil {
		return nil, err
	}
	for i, f := range out {
		added[i].first, added[i].last, added[i].tag, _, added[i].gen, _, _ = parseArchiveName(f.name)
	}
	if err := writeJournal(dir, meta.Gen, commitJSON); err != nil {
		removeTmps(dir, out)
		return nil, err
	}
	return added, nil
}

// writeFiles writes each file of out to dir as <name>.tmp on c, carrying
// commitJSON, checks that together they hold their sources' rows, one per
// _id, and syncs them. It returns their entries with path (the published
// name) and bytes; it does not parse the names. On failure it removes the
// temporaries.
func (e *Engine) writeFiles(c *sql.Conn, dir string, out []newFile, commitJSON []byte) ([]archiveFile, error) {
	var srcs, tmps []string
	var added []archiveFile
	for _, f := range out {
		tmp := filepath.Join(dir, f.name+".tmp")
		os.Remove(tmp)
		if err := e.exportParquet(c, f.src, tmp, kvMetadata(SchemaVersion, kvCommitKey, string(commitJSON))); err != nil {
			removeTmps(dir, out)
			return nil, err
		}
		srcs = append(srcs, "("+f.src+")")
		tmps = append(tmps, tmp)
		added = append(added, archiveFile{path: filepath.Join(dir, f.name)})
	}
	// The files together hold the sources' rows, each _id once.
	got := archiveSelect(tmps)
	err := e.compareRows(c, strings.Join(srcs, " UNION ALL "), got, true, true)
	if err == nil {
		var n, distinct int64
		if err = c.QueryRowContext(bg, "SELECT count(*), count(DISTINCT _id) FROM ("+got+")").Scan(&n, &distinct); err == nil && n != distinct {
			err = fmt.Errorf("archive commit: %d rows for %d ids", n, distinct)
		}
	}
	for i := 0; err == nil && i < len(tmps); i++ {
		if err = syncFile(tmps[i]); err == nil {
			os.Chmod(tmps[i], 0o600)
			var fi os.FileInfo
			if fi, err = os.Stat(tmps[i]); err == nil {
				added[i].bytes = fi.Size()
			}
		}
	}
	if err != nil {
		removeTmps(dir, out)
		return nil, err
	}
	return added, nil
}

// removeTmps removes the temporaries writeFiles made for out in dir.
func removeTmps(dir string, out []newFile) {
	for _, f := range out {
		os.Remove(filepath.Join(dir, f.name+".tmp"))
	}
}

// writeJournal writes a commit's journal whole (through a temporary file)
// and syncs it and the folder, before any of the commit's files is
// published.
func writeJournal(dir string, gen int, data []byte) error {
	p := filepath.Join(dir, journalName(gen))
	if err := os.WriteFile(p+".tmp", data, 0o600); err != nil {
		return err
	}
	err := syncFile(p + ".tmp")
	if err == nil {
		err = os.Rename(p+".tmp", p)
	}
	if err == nil {
		err = syncFile(dir)
	}
	if err != nil {
		os.Remove(p + ".tmp")
	}
	return err
}

// unpublish undoes a commit whose step 2 failed: its published files and
// temporaries, then its journal. If a file can't be removed the journal
// stays, and the next open's recovery finishes the job.
func (e *Engine) unpublish(out []newFile, gen int) {
	dir := e.archiveDir()
	ok := true
	for _, f := range out {
		p := filepath.Join(dir, f.name)
		os.Remove(p + ".tmp")
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			ok = false
		}
	}
	syncFile(dir)
	if ok {
		os.Remove(filepath.Join(dir, journalName(gen)))
	}
}

// recoverCommits finishes or undoes the commits a crash interrupted, given
// the archives listed in dir, and returns the archives left. Each journal
// in dir is a commit under way: if all its files are published it is
// finished (the files it replaces are deleted), as is one marked
// published (whose files later commits may have replaced); otherwise it is undone
// (its published files are deleted; what it replaces is still whole,
// since a replaced file is deleted only after every file of the commit is
// published). A file without a journal is complete, legacy ones included.
//
// An import publish's journal (Import set) is left alone and returned: its
// side tables go to the database file and its rows sit in a scratch part,
// so only the engine can finish or undo it (recoverImports).
func recoverCommits(dir string, files []archiveFile) ([]archiveFile, []commitMeta, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, err
	}
	var imports []commitMeta
	present := map[string]bool{}
	for _, f := range files {
		present[filepath.Base(f.path)] = true
	}
	var drop []string
	var errs []error
	removed := false
	for _, en := range entries {
		name := en.Name()
		if !strings.HasPrefix(name, "commit-") {
			continue
		}
		p := filepath.Join(dir, name)
		if strings.HasSuffix(name, ".json.tmp") {
			os.Remove(p) // never renamed: nothing was published
			continue
		}
		if !strings.HasSuffix(name, ".json") {
			continue
		}
		var m commitMeta
		data, err := os.ReadFile(p)
		if err == nil {
			err = json.Unmarshal(data, &m)
		}
		if err != nil {
			// Written whole before any file was published, so unreadable
			// means damaged: report it, and keep it for a look.
			errs = append(errs, fmt.Errorf("%s: %w", p, err))
			continue
		}
		if m.Import != "" {
			imports = append(imports, m)
			continue
		}
		del := m.Replaces // complete: finish it
		for _, f := range m.Files {
			if m.Published {
				break // its files may since have been replaced
			}
			if !present[f] {
				del = m.Files // incomplete: undo it
				break
			}
		}
		ok := true
		for _, f := range del {
			if err := os.Remove(filepath.Join(dir, f)); err != nil && !errors.Is(err, os.ErrNotExist) {
				errs, ok = append(errs, err), false
			}
			drop = append(drop, f)
		}
		removed = true
		if ok {
			syncFile(dir)
			os.Remove(p)
		}
	}
	if removed {
		syncFile(dir)
	}
	if len(errs) > 0 {
		return nil, nil, fmt.Errorf("archive recovery: %w", errors.Join(errs...))
	}
	return slices.DeleteFunc(files, func(f archiveFile) bool { return slices.Contains(drop, filepath.Base(f.path)) }), imports, nil
}
