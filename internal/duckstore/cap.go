package duckstore

import (
	"fmt"
	"slices"

	"github.com/jimbeveridge/loghorn/internal/config"
)

// Usage is the archive's size against its limits: what /api/storage
// reports and loghorn status prints.
type Usage struct {
	Bytes, Cap int64
	KeepDays   int
	Tags       []TagUsage // current files only: app, test, mixed; a tag with none is left out
}

// TagUsage is the files of one tag.
type TagUsage struct {
	Tag    string // app, test or mixed (a file of both, from an earlier version)
	Bytes  int64
	Oldest int  // day number of its oldest file
	Capped bool // a file of it was evicted by the cap since serve started
}

// tagName is a file's tag as usage and warnings name it.
func tagName(tag string) string {
	if tag == "" {
		return "mixed"
	}
	return tag
}

// ArchiveUsage reports the archive's bytes (superseded files too, which
// the cap evicts first), its cap and keep days, and the current files' per
// tag. A memory engine's is zero (KeepDays 0). Reader side: it reads the
// listing under schemaMu.
func (e *Engine) ArchiveUsage() Usage {
	if e.files == nil {
		return Usage{}
	}
	e.schemaMu.RLock()
	defer e.schemaMu.RUnlock()
	u := Usage{Cap: e.files.ArchiveCap, KeepDays: e.keepDays(), Tags: []TagUsage{}}
	by := map[string]TagUsage{}
	for _, f := range e.arch.files {
		u.Bytes += f.bytes
		if f.superseded {
			continue
		}
		name := tagName(f.tag)
		t, ok := by[name]
		if !ok {
			t = TagUsage{Tag: name, Oldest: f.first, Capped: e.arch.capped[name]}
		}
		t.Bytes += f.bytes
		t.Oldest = min(t.Oldest, f.first)
		by[name] = t
	}
	for _, name := range []string{tagApp, tagTest, tagName("")} {
		if t, ok := by[name]; ok {
			u.Tags = append(u.Tags, t)
		}
	}
	return u
}

// newest reports whether f is the newest of files: the largest last day,
// ties by the larger gen.
func newest(f archiveFile, files []archiveFile) bool {
	for _, g := range files {
		if g.last > f.last || (g.last == f.last && g.gen > f.gen) {
			return false
		}
	}
	return true
}

// capVictim is the next file the cap evicts, or false when none may go.
// Superseded files go first; then test files, keeping the newest one; then
// app and mixed files, keeping the newest of those. Each oldest first:
// files is oldest first. A file holding today or later is never picked (an
// import is still adding to today), though it counts as a newer one.
func capVictim(files []archiveFile, today int) (archiveFile, bool) {
	var tests, others []archiveFile
	for _, f := range files {
		switch {
		case f.superseded:
			if f.last < today {
				return f, true
			}
		case f.tag == tagTest:
			tests = append(tests, f)
		default:
			others = append(others, f)
		}
	}
	for _, class := range [][]archiveFile{tests, others} {
		for _, f := range class {
			if f.last < today && !newest(f, class) {
				return f, true
			}
		}
	}
	return archiveFile{}, false
}

// enforceCap evicts whole archive files, one commit each, until the
// archive's bytes are within FileOptions.ArchiveCap (capVictim picks them).
// An evicted file's _instances rows go with it (dropInstances), for the days
// no other file still holds its rows of (uncoveredDays). When nothing more
// may go and the archive is still over, it warns once. Writer side, wmu
// held, schemaMu not held.
func (e *Engine) enforceCap(today int) error {
	limit := e.files.ArchiveCap
	if limit <= 0 {
		return nil
	}
	var total int64
	for _, f := range e.arch.files {
		total += f.bytes
	}
	for total > limit {
		f, ok := capVictim(e.arch.files, today)
		if !ok {
			e.warnKeyed("archive-cap", fmt.Sprintf("loghorn: archive is %s over its cap; raise [serve] archive-cap",
				config.FormatSize(total-limit)))
			return nil
		}
		if err := e.commit(nil, []archiveFile{f}, 0, 0); err != nil {
			return err
		}
		total -= f.bytes
		if f.superseded {
			continue // its rows weren't read
		}
		name := tagName(f.tag)
		e.schemaMu.Lock()
		if e.arch.capped == nil {
			e.arch.capped = map[string]bool{}
		}
		e.arch.capped[name] = true
		e.schemaMu.Unlock()
		for _, r := range uncoveredDays(f, e.arch.files) {
			if err := e.dropInstances(f.tag, r[0], r[1]); err != nil {
				e.warnOnce("loghorn: DuckDB: " + firstLine(err))
			}
		}
		e.warnKeyed("archive-cap "+f.path,
			"loghorn: archive over its cap: dropped the "+name+" archive of "+dayRange(f.first, f.last))
	}
	return nil
}

// uncoveredDays are the runs {first, last} of gone's days that no current
// file of left may hold rows of gone's tag for: a file of the same tag, or
// either one mixed. A late day's file beside a merged one keeps that day.
func uncoveredDays(gone archiveFile, left []archiveFile) [][2]int {
	var runs [][2]int
	for d := gone.first; d <= gone.last; d++ {
		if slices.ContainsFunc(left, func(f archiveFile) bool {
			return !f.superseded && f.first <= d && d <= f.last &&
				(f.tag == gone.tag || f.tag == "" || gone.tag == "")
		}) {
			continue
		}
		if n := len(runs); n > 0 && runs[n-1][1] == d-1 {
			runs[n-1][1] = d
		} else {
			runs = append(runs, [2]int{d, d})
		}
	}
	return runs
}

// dropInstances deletes the _instances rows of tag ("" for both) whose
// records all arrived on days first..last. A row reaching another day stays:
// its records there may be in a file the cap kept. Writer side; takes
// schemaMu as expireTallies' caller does, since the views read the table.
func (e *Engine) dropInstances(tag string, first, last int) error {
	q := " WHERE first_id >= ? AND last_id < ?"
	switch tag {
	case tagTest:
		q += " AND test"
	case tagApp:
		q += " AND NOT test"
	}
	e.schemaMu.Lock()
	defer e.schemaMu.Unlock()
	for _, p := range e.parts {
		if p.file && p.writable {
			if err := e.exec("DELETE FROM "+p.instancesRef()+q, int64(first)<<32, int64(last+1)<<32); err != nil {
				return err
			}
		}
	}
	return nil
}

// dayRange is "first" or "first..last" as dates.
func dayRange(first, last int) string {
	if first == last {
		return dayName(first)
	}
	return dayName(first) + ".." + dayName(last)
}
