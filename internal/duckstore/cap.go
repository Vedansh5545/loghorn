package duckstore

import (
	"fmt"

	"github.com/jimbeveridge/loghorn/internal/config"
)

// Usage is the archive's size against its limits: what /api/storage
// reports and loghorn status prints.
type Usage struct {
	Bytes, Cap int64
	KeepDays   int
	Producers  []ProducerUsage // current producer files only, most bytes first
}

// ProducerUsage is one producer's files (an app and service with a file of
// its own for some days).
type ProducerUsage struct {
	App, Service string
	Bytes        int64
	Oldest       int  // day number of its oldest file
	Capped       bool // a file of it was evicted by the cap since serve started
}

// ArchiveUsage reports the archive's bytes (superseded files too, which
// the cap evicts first), its cap and keep days; Producers is always empty
// now that no file is a producer's. A memory engine's is zero (KeepDays
// 0). Reader side: it reads the listing under schemaMu.
func (e *Engine) ArchiveUsage() Usage {
	if e.files == nil {
		return Usage{}
	}
	e.schemaMu.RLock()
	defer e.schemaMu.RUnlock()
	u := Usage{Cap: e.files.ArchiveCap, KeepDays: e.keepDays(), Producers: []ProducerUsage{}}
	for _, f := range e.arch.files {
		u.Bytes += f.bytes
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
// Superseded files go first, oldest first; then the oldest file, keeping
// the newest. files is oldest first.
func capVictim(files []archiveFile) (archiveFile, bool) {
	for _, f := range files {
		if f.superseded {
			return f, true
		}
	}
	for _, f := range files {
		if !newest(f, files) {
			return f, true
		}
	}
	return archiveFile{}, false
}

// enforceCap evicts whole archive files, one commit each, until the
// archive's bytes are within FileOptions.ArchiveCap (capVictim picks them).
// When nothing more may go and the archive is still over, it warns once.
// Writer side, wmu held, schemaMu not held.
func (e *Engine) enforceCap() error {
	limit := e.files.ArchiveCap
	if limit <= 0 {
		return nil
	}
	var total int64
	for _, f := range e.arch.files {
		total += f.bytes
	}
	for total > limit {
		f, ok := capVictim(e.arch.files)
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
		e.warnKeyed(fmt.Sprintf("archive-cap %d", f.first),
			"loghorn: archive over its cap: dropped the archive of "+dayRange(f.first, f.last))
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
