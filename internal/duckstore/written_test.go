package duckstore

import (
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/record"
)

func wantWritten(t *testing.T, e *Engine, want int64) {
	t.Helper()
	if got := e.Written(); got != want {
		t.Errorf("Written() = %d, want %d", got, want)
	}
}

func TestWrittenFollowsTheLiveWriter(t *testing.T) {
	g := newRig(t)
	e := g.e
	wantWritten(t, e, 0)
	rec := func(seq int) record.Record { return withSeq(logRec(t, "s", "api", ""), seq) }
	addSync(t, e, rec(10), rec(11))
	wantWritten(t, e, 11)

	resume := e.PauseWriter()
	e.Add(rec(12))
	waitFor(t, 5*time.Second, "the writer parked", func() bool { return e.Queued() == 0 })
	wantWritten(t, e, 11)
	resume()
	if !e.Sync(time.Minute) {
		t.Fatal("sync timed out")
	}
	wantWritten(t, e, 12)

	// A row refused as bad data is finished with too.
	e.SetRejectRow(func(r record.Record) bool { return r.Seq == 13 })
	addSync(t, e, rec(13))
	wantWritten(t, e, 13)
	if n := e.Skipped(); n != 0 {
		t.Errorf("Skipped() = %d for a refused row, want 0", n)
	}
	// It never falls.
	addSync(t, e, rec(5))
	wantWritten(t, e, 13)
	if b := e.BaseID(); b != 0 {
		t.Errorf("BaseID() = %d, want 0", b)
	}
}

func TestWrittenIgnoresImports(t *testing.T) {
	e := openFiles(t, t.TempDir(), nil)
	defer e.Close()
	addSync(t, e, withSeq(logRec(t, "s", "api", ""), 10))
	mustImport(t, e, tagRows(t, archDay, 1, 10, true))
	wantWritten(t, e, 10)
	publish(t, e, takeOpen(t, e))
	wantWritten(t, e, 10)
}

// TestBaseIDAtOpen: an open starts at the highest stored id, leaving out ids
// of days after today, which a clock or time zone step back can leave.
func TestBaseIDAtOpen(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 11, 23, 12, 0, 0, 0, time.Local)
	today := DayNumber(now)
	open := func() *Engine {
		t.Helper()
		e, err := OpenFiles(config.Input{}, nil, FileOptions{Dir: dir, KeepDays: 100, Now: func() time.Time { return now }})
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	check := func(e *Engine, want int64) {
		t.Helper()
		if b, w := e.BaseID(), e.Written(); b != want || w != want {
			t.Errorf("BaseID(), Written() = %d, %d, want %d", b, w, want)
		}
	}
	e := open()
	check(e, 0)
	last := (today-1)<<32 + 7
	addSync(t, e, withSeq(logRec(t, "s", "api", ""), (today-2)<<32+9), withSeq(logRec(t, "s", "api", ""), last))
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	e = open()
	check(e, int64(last))
	addSync(t, e, withSeq(logRec(t, "s", "api", ""), (today+2)<<32+1))
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	e = open()
	defer e.Close()
	check(e, int64(last))
}
