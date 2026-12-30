package duckstore

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
)

// markSuperseded marks the archives whose rows a later commit already holds,
// from their names alone (gens; legacy is gen 0). Every commit leaves the
// archive with none, so one is left only by a lost commit journal or a file
// put back by hand. A file is superseded when:
//
//  1. it covers one day D and another single-day file of D that is not an
//     import file, of any tag, has a higher gen: every export of D replaces
//     all of D's single-day files (archiveDay). An import file supersedes
//     nothing: a day's import files coexist. So while a day can hold
//     several files, only archiveDay (all tags) may write a .g file of it;
//  2. it is a single-day file of D and a merged file of its tag covering D
//     has a higher gen: the merge consumed it (late rows exported after the
//     merge have a higher gen than the merged file, and are current);
//  3. it is a merged file and an overlapping merged file of its tag has a
//     higher gen;
//  4. it is mixed (untagged) and a tagged file of a higher gen contains its
//     whole range: an earlier version's split replaced it with app and
//     test files.
//
// Rules 2 and 3 hold because a merge consumes every current file of its tag
// whose days overlap its range (mergeGroups). An earlier version's producer
// files were never merged, so rules 2 and 3 don't apply to them.
func markSuperseded(files []archiveFile) {
	top := map[int]int{} // the highest gen among each day's exported single-day files
	for _, f := range files {
		if f.first == f.last && !f.imported {
			if g, ok := top[f.first]; !ok || f.gen > g {
				top[f.first] = f.gen
			}
		}
	}
	for i := range files {
		f := &files[i]
		f.superseded = false
		if f.first == f.last && f.gen < top[f.first] {
			f.superseded = true
			continue
		}
		for _, m := range files {
			if m.gen <= f.gen {
				continue
			}
			// Rules 2 and 3: a merged file of f's tag overlapping f.
			if !f.legacyProducer && !m.legacyProducer && m.tag == f.tag && m.first < m.last && m.first <= f.last && f.first <= m.last {
				f.superseded = true
				break
			}
			// Rule 4: a tagged file containing the mixed file's range.
			if f.tag == "" && m.tag != "" && m.first <= f.first && f.last <= m.last {
				f.superseded = true
				break
			}
		}
	}
}

// supersededKey, in the database file's MetaTable, lists the superseded
// archives the run index was last rebuilt without (names, one per line).
const supersededKey = "superseded_archives"

// noteSuperseded handles the superseded archives found at open: one warning,
// and when any wasn't superseded at the last open, the run index loses its
// stamp, so EnsureInstances rebuilds it from the files that are read.
// Writer side, at open (files attached, before the views).
func (e *Engine) noteSuperseded() error {
	var names []string
	for _, f := range e.arch.files {
		if f.superseded {
			names = append(names, filepath.Base(f.path))
		}
	}
	if len(names) > 0 {
		noun := "files"
		if len(names) == 1 {
			noun = "file"
		}
		e.warn(fmt.Sprintf("loghorn: archive: ignoring %d superseded %s (a lost commit journal or a hand edit), e.g. %s; they are deleted when they expire or the archive is over its cap",
			len(names), noun, names[0]))
	}
	p := e.dest
	if p == nil || !p.file {
		return nil
	}
	if err := e.exec(metaDDL(p.alias)); err != nil {
		return err
	}
	var had string
	err := e.wc.QueryRowContext(bg, "SELECT value FROM "+ident(p.alias)+".main."+MetaTable+" WHERE key = ?", supersededKey).Scan(&had)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	want := strings.Join(names, "\n")
	if want == had {
		return nil
	}
	known := strings.Split(had, "\n")
	rebuild := slices.ContainsFunc(names, func(n string) bool { return !slices.Contains(known, n) })
	if err := e.exec("BEGIN TRANSACTION"); err != nil {
		return err
	}
	if rebuild {
		err = e.unstampInstances(p.alias)
	}
	if err == nil {
		err = e.exec("INSERT INTO "+ident(p.alias)+".main."+MetaTable+" VALUES (?, ?) ON CONFLICT DO UPDATE SET value = excluded.value", supersededKey, want)
	}
	if err == nil {
		err = e.exec("COMMIT")
	}
	if err != nil {
		e.exec("ROLLBACK")
	}
	return err
}
