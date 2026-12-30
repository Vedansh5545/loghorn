package store

// The one-time upgrade from the text logs serve used to keep beside the
// store. Delete this file one release after serve stopped writing them: by
// then every data folder has been upgraded.

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/jimbeveridge/loghorn/internal/adapter"
	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/duckstore"
	"github.com/jimbeveridge/loghorn/internal/ingest"
	"github.com/jimbeveridge/loghorn/internal/logfile"
	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/textformat"
)

// importedMark, beside the database file, is how the earlier serve marked
// stored files holding every record of the retained days' text: it wrote
// it at a clean Close and removed it at open.
const importedMark = duckstore.FileName + ".imported"

// upgradeText retires the text logs (loghorn.log, loghorn-*.log,
// loghorn.traces.jsonl, loghorn-*.traces.jsonl) left in o.Dir by an earlier
// serve. If the stored files are marked imported they already hold the
// text's records; otherwise (a crash, a session kept in memory) the earlier
// open's path runs one last time (importText): what the store holds of the
// text's days is removed and the text imported again, then marked.
// Either way the text files are then deleted, and the mark last, so a crash
// part way resumes as marked. A failed or partial import returns an error
// and leaves the text and no mark, so the next open imports again.
func upgradeText(o Options, today int) error {
	text, err := textLogs(o.Dir)
	if err != nil {
		return fmt.Errorf("listing the old text logs: %w", err)
	}
	mark := filepath.Join(o.Dir, importedMark)
	if len(text) == 0 {
		os.Remove(mark) // a stray mark vouches for nothing
		return nil
	}
	if _, err := os.Stat(mark); err != nil {
		if err := importText(o, today); err != nil {
			return err
		}
		if err := os.WriteFile(mark, nil, 0o600); err != nil {
			return fmt.Errorf("marking the text logs imported: %w", err)
		}
	}
	var errs []error
	for _, p := range text {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	if err := errors.Join(errs...); err != nil {
		// The mark stays, so the next open deletes what's left.
		o.Warn("loghorn: deleting the old text logs: " + firstLine(err))
		return nil
	}
	os.Remove(mark)
	return nil
}

// textLogs lists the text log and span files in dir.
func textLogs(dir string) ([]string, error) {
	logs, err := logfile.HistoricalFiles(dir)
	if err != nil {
		return nil, err
	}
	spans, err := logfile.HistoricalSpanFiles(dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, p := range append(logs, spans...) {
		if fi, err := os.Lstat(p); err == nil && fi.Mode().IsRegular() {
			out = append(out, p)
		}
	}
	return out, nil
}

// importText fills the store again from the retained days' text, each day
// with its own ids, then closes it. The stored files are first brought to
// the current schema (a *duckstore.NewerSchemaError or a failed migration
// returns, removing nothing) and closed days are archived; then the
// database file and the archive files of the days the text has are removed,
// since they came from that text. Archived days the text no longer has stay.
func importText(o Options, today int) error {
	if err := duckstore.Migrate(o.Input, o.Warn, duckstore.MigrateOptions{
		Dir: o.Dir, Progress: o.Progress, Live: o.ProgressLive, Now: o.Now}); err != nil {
		return err
	}
	// No merge: a text day folded into a merged file would outlive
	// clearFiles, and its rows would be read twice after the import.
	fo := fileOptions(o)
	fo.NoMerge = true
	if e, err := duckstore.OpenFiles(o.Input, o.Warn, fo); err == nil {
		e.Archive(today) // the database file then holds only today
		e.Close()
	}
	var days []int
	for d := today - o.keepDays(); d <= today; d++ {
		if textBytes(dayText(o.Dir, d)) > 0 {
			days = append(days, d)
		}
	}
	clearFiles(o.Dir, days)
	e, err := duckstore.OpenFiles(o.Input, o.Warn, fileOptions(o))
	if err != nil {
		return err
	}
	s := newStore(e, o)
	n := 0
	for _, d := range days {
		if err = s.load(dayText(o.Dir, d), d, o.Input); err != nil {
			break
		}
	}
	if err == nil {
		n, err = e.Count()
	}
	if err == nil && e.Failed() {
		err = errors.New("DuckDB failed while importing")
	}
	err = errors.Join(err, s.Close())
	if err != nil {
		return fmt.Errorf("importing the old text logs (they are kept, and the next start imports them again): %w", err)
	}
	if n > 0 {
		o.Warn(fmt.Sprintf("loghorn: imported %d records from the old text logs into DuckDB; the text logs are deleted", n))
	}
	return nil
}

// clearFiles removes the database file and the single-day archive files
// of days: records-<day>.parquet and records-<day>.[<tag>.]g<gen>.parquet.
func clearFiles(dir string, days []int) {
	for _, sfx := range []string{"", ".wal"} {
		os.Remove(filepath.Join(dir, duckstore.FileName+sfx))
	}
	for _, d := range days {
		m, _ := filepath.Glob(filepath.Join(dir, duckstore.ArchiveDir, "records-"+dayName(d)+".*parquet"))
		for _, p := range m {
			os.Remove(p)
		}
	}
}

// load reads text files of day into s, ids carrying that day. A day is
// read on its own, so its untimed records take times from that day only:
// leading ones the day's first time, and with none they stay untimed. A time
// a line prints only in part is completed from its file's modification time.
func (s *Store) load(paths []string, day int, in config.Input) error {
	s.mu.Lock()
	s.last, s.pending = time.Time{}, nil
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.last, s.pending = time.Time{}, nil
		s.mu.Unlock()
	}()
	p := adapter.New(in)
	for _, path := range paths {
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		fi, err := f.Stat()
		if err != nil {
			f.Close()
			return err
		}
		ref := textformat.Reference{Time: fi.ModTime()}
		err = ingest.Stored(f, func(rec []byte) {
			l := bytes.Clone(rec)
			if r, ok := record.NormalizeSpan(l); ok {
				s.add(r, time.Time{}, day, true)
			} else if r, ok := record.Normalize(p.ParseLineAt(l, ref), in); ok {
				s.add(r, time.Time{}, day, true)
			}
		})
		f.Close()
		if err != nil {
			return err
		}
	}
	s.Flush()
	return nil
}

// dayText lists a day's text files: logs, then spans; each the archive
// loghorn-YYYY-MM-DD<suffix>, then the current file when it was last
// written that day.
func dayText(dir string, day int) []string {
	var out []string
	name := dayName(day)
	for _, f := range []struct{ base, suffix string }{{logfile.LogBase, logfile.LogSuffix}, {logfile.SpansBase, logfile.SpansSuffix}} {
		arch := filepath.Join(dir, f.base+"-"+name+f.suffix)
		if fi, err := os.Stat(arch); err == nil && fi.Mode().IsRegular() {
			out = append(out, arch)
		}
		cur := filepath.Join(dir, f.base+f.suffix)
		if fi, err := os.Stat(cur); err == nil && fi.Mode().IsRegular() && DayNumber(fi.ModTime()) == day {
			out = append(out, cur)
		}
	}
	return out
}

func textBytes(paths []string) int64 {
	var n int64
	for _, p := range paths {
		if fi, err := os.Stat(p); err == nil {
			n += fi.Size()
		}
	}
	return n
}

// dayName is a day number's date, YYYY-MM-DD, as the text archives name it.
func dayName(day int) string { return time.Unix(int64(day)*86400, 0).UTC().Format("2006-01-02") }
