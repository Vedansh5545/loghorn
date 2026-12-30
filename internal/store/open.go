package store

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/duckstore"
)

// Options opens the store over a data folder.
type Options struct {
	Mode  Mode
	Input config.Input
	// Dir is the data folder: loghorn.duckdb and its Parquet archive. The
	// store owns the database file: it is opened by the one process
	// holding the folder's lock (loghorn serve).
	Dir  string
	Now  func() time.Time // nil: time.Now
	Warn func(string)     // nil: print to stderr
	// Progress receives the lines of a rebuild of the run index (nil:
	// silent).
	Progress io.Writer
	// RunAttrs maps an app to the attribute that names its runs
	// (svcconf.RunAttributes); the run index is rebuilt when it changes.
	RunAttrs map[string]string
	// KeepDays is how many days before today are kept (0:
	// duckstore.DefaultKeepDays); ArchiveCap bounds the Parquet archive's
	// bytes (0: no cap). See config.ServeConfig.Retention.
	KeepDays   int
	ArchiveCap int64
}

// keepDays is o.KeepDays with the default applied.
func (o Options) keepDays() int {
	if o.KeepDays > 0 {
		return o.KeepDays
	}
	return duckstore.DefaultKeepDays
}

// Open opens the database file in o.Dir for writing, creating it if
// missing, over the retained days (today and o.KeepDays before). Closed days
// then move to Parquet archives, and expired ones go. Text logs an earlier
// serve left there are retired first (upgradeText).
func Open(o Options) (*Store, error) {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Warn == nil {
		o.Warn = func(m string) { fmt.Fprintln(os.Stderr, m) }
	}
	return openWriter(o, DayNumber(o.Now()))
}

func fileOptions(o Options) duckstore.FileOptions {
	return duckstore.FileOptions{Dir: o.Dir, KeepDays: o.keepDays(), ArchiveCap: o.ArchiveCap, RunAttrs: o.RunAttrs, Now: o.Now}
}

func newStore(e *duckstore.Engine, o Options) *Store {
	s := wrap(e, o.Mode)
	s.now = o.Now
	return s
}

// openWriter opens the files for writing: it checks that they are at the
// current schema (duckstore.CheckVersions), retires old text logs
// (upgradeText), opens the files, archives closed days, and brings the run
// index up to date. Files of a newer or an older loghorn (SchemaFailure) fail
// the open before anything in o.Dir changes.
func openWriter(o Options, today int) (*Store, error) {
	if err := duckstore.CheckVersions(o.Input, o.Warn, o.Dir); err != nil {
		return nil, err
	}
	if err := upgradeText(o, today); err != nil {
		return nil, err
	}
	e, err := duckstore.OpenFiles(o.Input, o.Warn, fileOptions(o))
	if err != nil {
		return nil, err
	}
	e.Archive(today) // failures are warned about and retried next time
	ensureInstances(e, o)
	return newStore(e, o).ready(today)
}

// ensureInstances brings the run index up to date (duckstore.EnsureInstances).
// A failure is warned about and leaves the open as it is: the file stays
// unstamped, so the next open tries again.
func ensureInstances(e *duckstore.Engine, o Options) {
	if err := e.EnsureInstances(o.Progress); err != nil {
		o.Warn("loghorn: indexing runs failed (" + firstLine(err) + "); focus filters may miss records until the next start retries")
	}
}

// SchemaFailure reports whether err from Open is stored files of a newer or
// an older loghorn: serve must not start on them, nor keep records in memory
// in their place, but stop.
func SchemaFailure(err error) bool {
	var newer *duckstore.NewerSchemaError
	var older *duckstore.OlderSchemaError
	return errors.As(err, &newer) || errors.As(err, &older)
}

// ready continues today's ids after the stored ones. A failed read fails
// the open (closing the store): ids are never given out on top of a day it
// couldn't read.
func (s *Store) ready(today int) (*Store, error) {
	m, err := s.e.MaxSeq(today)
	if err != nil {
		s.Close()
		return nil, fmt.Errorf("reading the stored record ids: %w", err)
	}
	s.mu.Lock()
	s.seq[today] = max(s.seq[today], m)
	s.seqRead[today] = true
	s.mu.Unlock()
	return s, nil
}

func firstLine(err error) string {
	m := err.Error()
	if i := strings.IndexByte(m, '\n'); i >= 0 {
		m = m[:i]
	}
	return m
}
