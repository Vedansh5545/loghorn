package incoming

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/logfile"
)

func meta(id, svc string, started time.Time) Meta {
	return Meta{RunID: id, App: svc, Input: config.Default().Input, Started: started}
}

func TestCreateListAdopt(t *testing.T) {
	data := t.TempDir()
	t0 := time.Date(2026, 11, 23, 8, 12, 0, 0, time.UTC)
	logs, spans, err := Create(data, meta("r1", "api", t0))
	if err != nil {
		t.Fatal(err)
	}
	logs.Write([]byte("one"))
	logs.Write([]byte(`{"a":1}`))
	spans.Write([]byte(`{"span_id":"s1"}`))

	list, err := List(data)
	if err != nil || len(list) != 1 {
		t.Fatalf("List = %+v, %v", list, err)
	}
	p := list[0]
	if !p.Locked || p.Meta.RunID != "r1" || p.Meta.App != "api" || !p.Meta.Started.Equal(t0) {
		t.Fatalf("pending = %+v", p)
	}
	var locked *logfile.LockedError
	if err := Adopt(p, func([]byte, time.Time) {}, func([]byte) {}); !errors.As(err, &locked) {
		t.Fatalf("Adopt while held = %v; want *logfile.LockedError", err)
	}

	spans.Close()
	logs.Close()
	list, _ = List(data)
	if len(list) != 1 || list[0].Locked {
		t.Fatalf("after Close: %+v", list)
	}
	var lines, spanLines []string
	if err := Adopt(list[0], func(b []byte, _ time.Time) { lines = append(lines, string(b)) }, func(b []byte) { spanLines = append(spanLines, string(b)) }); err != nil {
		t.Fatal(err)
	}
	if len(lines) != 2 || lines[0] != "one" || lines[1] != `{"a":1}` {
		t.Fatalf("lines = %q", lines)
	}
	if len(spanLines) != 1 || spanLines[0] != `{"span_id":"s1"}` {
		t.Fatalf("spans = %q", spanLines)
	}
	if _, err := os.Stat(p.Dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("folder not removed: %v", err)
	}
	if list, _ := List(data); len(list) != 0 {
		t.Fatalf("List after Adopt = %+v", list)
	}
}

func TestListOldestFirst(t *testing.T) {
	data := t.TempDir()
	t0 := time.Date(2026, 11, 23, 8, 0, 0, 0, time.UTC)
	for _, m := range []Meta{meta("b", "x", t0.Add(time.Hour)), meta("a", "x", t0)} {
		l, s, err := Create(data, m)
		if err != nil {
			t.Fatal(err)
		}
		s.Close()
		l.Close()
	}
	list, _ := List(data)
	if len(list) != 2 || list[0].Meta.RunID != "a" || list[1].Meta.RunID != "b" {
		t.Fatalf("order = %+v", list)
	}
}

func TestAdoptMissingMeta(t *testing.T) {
	data := t.TempDir()
	dir := filepath.Join(data, "incoming", "orphan")
	w, err := logfile.Open(dir, time.Now, time.Local)
	if err != nil {
		t.Fatal(err)
	}
	w.Write([]byte("lost"))
	w.Close()
	// A folder without run.json may be a run that is still starting; only an
	// old one is an orphan.
	if list, _ := List(data); len(list) != 0 {
		t.Fatalf("a young folder without run.json was listed: %+v", list)
	}
	old := time.Now().Add(-2 * time.Minute)
	if err := os.Chtimes(dir, old, old); err != nil {
		t.Fatal(err)
	}
	list, err := List(data)
	if err != nil || len(list) != 1 || list[0].Meta.RunID != "orphan" || list[0].Meta.App != "" {
		t.Fatalf("List = %+v, %v", list, err)
	}
	var got []string
	if err := Adopt(list[0], func(b []byte, _ time.Time) { got = append(got, string(b)) }, func([]byte) {}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != "lost" {
		t.Fatalf("lines = %q", got)
	}
}

func TestListNoIncoming(t *testing.T) {
	list, err := List(t.TempDir())
	if err != nil || len(list) != 0 {
		t.Fatalf("List = %+v, %v", list, err)
	}
}

func TestCreateWaitsForABriefLock(t *testing.T) {
	data := t.TempDir()
	dir := filepath.Join(data, "incoming", "r1")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	release, err := logfile.TryLock(dir) // as status or serve checking it
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(100 * time.Millisecond)
		release()
	}()
	logs, spans, err := Create(data, meta("r1", "api", time.Now()))
	if err != nil {
		t.Fatalf("Create while briefly locked: %v", err)
	}
	spans.Close()
	logs.Close()
}

func TestAdoptMovesFolderFirst(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows cannot move a folder with open files: Adopt reads it in place")
	}
	data := t.TempDir()
	l, sp, err := Create(data, meta("r1", "api", time.Now()))
	if err != nil {
		t.Fatal(err)
	}
	l.Write([]byte("one"))
	sp.Close()
	l.Close()
	list, _ := List(data)
	var during []string
	err = Adopt(list[0], func([]byte, time.Time) {
		ents, _ := os.ReadDir(filepath.Join(data, "incoming"))
		for _, e := range ents {
			during = append(during, e.Name())
		}
	}, func([]byte) {})
	if err != nil {
		t.Fatal(err)
	}
	// While it is read, the run's own name is free: a run starting with it
	// can't have its files deleted by the adoption.
	for _, n := range during {
		if n == "r1" {
			t.Fatalf("incoming/r1 still present during adoption: %v", during)
		}
	}
}

func TestMetaReadsOldFile(t *testing.T) {
	data := t.TempDir()
	dir := filepath.Join(data, Dir, "old")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	old := `{"runId":"old","service":"shop-api","input":{},"started":"2026-11-23T08:12:00Z"}`
	if err := os.WriteFile(filepath.Join(dir, metaName), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	list, err := List(data)
	if err != nil || len(list) != 1 || list[0].Meta.App != "shop-api" {
		t.Fatalf("List = %+v, %v; want App shop-api", list, err)
	}

	logs, spans, err := Create(data, meta("new", "mail-worker", time.Now()))
	if err != nil {
		t.Fatal(err)
	}
	logs.Close()
	spans.Close()
	b, err := os.ReadFile(filepath.Join(data, Dir, "new", metaName))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"service":"mail-worker"`) || strings.Contains(string(b), `"app"`) {
		t.Fatalf("run.json = %s; want the app under \"service\"", b)
	}
}

// TestAdoptKeepsAttrsMeta: run.json keeps the run's identity attrs, and an
// older run.json without them still lists.
func TestAdoptKeepsAttrsMeta(t *testing.T) {
	data := t.TempDir()
	t0 := time.Now().Add(-time.Hour)
	m := meta("r1", "api", t0)
	m.Attrs = map[string]string{"host.name": "laptop", "vcs.ref.head.name": "fix-bids"}
	for _, mm := range []Meta{m, meta("r2", "api", t0)} {
		logs, spans, err := Create(data, mm)
		if err != nil {
			t.Fatal(err)
		}
		spans.Close()
		logs.Close()
	}
	list, err := List(data)
	if err != nil || len(list) != 2 {
		t.Fatalf("List = %+v, %v", list, err)
	}
	got := map[string]map[string]string{}
	for _, p := range list {
		got[p.Meta.RunID] = p.Meta.Attrs
	}
	if got["r1"]["host.name"] != "laptop" || got["r1"]["vcs.ref.head.name"] != "fix-bids" || got["r2"] != nil {
		t.Fatalf("attrs = %v", got)
	}
	b, err := os.ReadFile(filepath.Join(data, Dir, "r2", metaName))
	if err != nil || strings.Contains(string(b), "attrs") {
		t.Fatalf("run.json without attrs = %s, %v", b, err)
	}
}

// Each line comes with its file's modification time.
func TestAdoptModTime(t *testing.T) {
	data := t.TempDir()
	logs, spans, err := Create(data, meta("r1", "api", time.Now()))
	if err != nil {
		t.Fatal(err)
	}
	logs.Write([]byte("one"))
	logs.Write([]byte("two"))
	spans.Close()
	logs.Close()
	mod := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	if err := os.Chtimes(filepath.Join(data, Dir, "r1", "loghorn.log"), mod, mod); err != nil {
		t.Fatal(err)
	}
	list, err := List(data)
	if err != nil || len(list) != 1 {
		t.Fatalf("List = %+v, %v", list, err)
	}
	n := 0
	err = Adopt(list[0], func(b []byte, got time.Time) {
		n++
		if !got.Equal(mod) {
			t.Errorf("line %q came with %v, want %v", b, got, mod)
		}
	}, func([]byte) {})
	if err != nil || n != 2 {
		t.Fatalf("Adopt = %v, %d lines, want 2", err, n)
	}
}
