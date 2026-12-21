package duckstore

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/duckstore/plantest"
	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/schema"
)

// openStoredFixture is a file engine of spans over three days, two of them
// archived, whose durations and service names vary within every part, so
// DuckDB's statistics decide no filter on them.
func openStoredFixture(t *testing.T) *Engine {
	t.Helper()
	const today = 20415
	e, err := OpenFiles(config.Input{}, nil, FileOptions{Dir: t.TempDir(), KeepDays: 3650, NoMerge: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close() })
	for day := today - 2; day <= today; day++ {
		for n := 1; n <= 8; n++ {
			line := fmt.Sprintf(`{"trace_id":"%032x","span_id":"%016x","name":"GET /x","start":"2025-11-2%dT12:00:00Z","duration_ms":%d,"service.name":"svc-%d"}`,
				day*100+n, n, day-today+3, n, n%3)
			r, ok := record.NormalizeSpan([]byte(line))
			if !ok {
				t.Fatal(line)
			}
			r.Seq, r.AppKey = day<<32+n, "shop"
			e.Add(r)
		}
		if !e.Sync(time.Minute) {
			t.Fatal("sync timed out")
		}
	}
	if err := e.Archive(today); err != nil {
		t.Fatal(err)
	}
	return e
}

// TestStoredReadPushdown: a filter on a field read from its column reaches
// every records scan, the archives' included, through Relation and through
// the spans view; read from JSON, as before, it reaches none.
func TestStoredReadPushdown(t *testing.T) {
	e := openStoredFixture(t)
	min := plantest.Scans{Tables: 1, Parquet: 1}
	fs := []schema.Field{{Path: "duration_ms", Type: schema.TFloat}, {Path: "service.name", Type: schema.TString}, {Path: "span_id", Type: schema.TString}}
	rel, args := e.Relation(record.SourceOtel, "*", false, fs, "", nil)
	for _, c := range []struct {
		name, q, col string
		args         []any
		want         int
	}{
		{"relation duration", "SELECT _id FROM (" + rel + ") WHERE v0 > ?", "duration_ms", append(args[:len(args):len(args)], 5.5), 9},
		{"relation service", "SELECT _id FROM (" + rel + ") WHERE v1 = ?", "service.name", append(args[:len(args):len(args)], "svc-1"), 9},
		{"relation span_id", "SELECT _id FROM (" + rel + ") WHERE v2 = ?", "span_id", append(args[:len(args):len(args)], "0000000000000003"), 3},
	} {
		got := countRows(t, e, c.q, c.args)
		if got != c.want {
			t.Errorf("%s: %d rows, want %d", c.name, got, c.want)
		}
		if _, err := plantest.Check(e.DB(), c.q, c.args, c.col, min); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	// As before: read from JSON, no scan has the filter.
	readOf = func(source string, f schema.Field) (string, int) {
		if promoted(source, f.Path) {
			return f.Path, readPromotedJSON
		}
		return "", readJSON
	}
	defer func() { readOf = storedRead }()
	old, oargs := e.Relation(record.SourceOtel, "*", false, fs, "", nil)
	for _, c := range []struct {
		cond, col string
		arg       any
	}{{"v0 > ?", "duration_ms", 5.5}, {"v1 = ?", "service.name", "svc-1"}, {"v2 = ?", "span_id", "0000000000000003"}} {
		if _, err := plantest.Check(e.DB(), "SELECT _id FROM ("+old+") WHERE "+c.cond, append(oargs[:len(oargs):len(oargs)], c.arg), c.col, min); err == nil {
			t.Errorf("the JSON read of %s reached the scans: the check proves nothing", c.col)
		}
	}
	readOf = storedRead

	core, views := ModelDDL(Model{Tables: []ModelTable{{Source: record.SourceOtel, Fields: fs}}})
	err := e.WithModel(context.Background(), core, views, func() error {
		for _, c := range []struct {
			q, col string
			want   int
		}{
			{"SELECT seq FROM spans WHERE duration_ms > 5.5", "duration_ms", 9},
			// A lookup by ID that also reads the wide columns (issue #37).
			// span_id, not trace_id: every part holds span IDs 1-8, while a
			// trace ID lies in one part's range, so the statistics would
			// drop the other scans and the check would fail.
			{"SELECT * FROM spans WHERE span_id = '0000000000000003'", "span_id", 3},
		} {
			if got := countRows(t, e, c.q, nil); got != c.want {
				t.Errorf("%s: %d rows, want %d", c.q, got, c.want)
			}
			if _, err := plantest.Check(e.DB(), c.q, nil, c.col, min); err != nil {
				return fmt.Errorf("%s: %w", c.q, err)
			}
		}
		return nil
	})
	if err != nil {
		t.Error(err)
	}
}

func countRows(t *testing.T, e *Engine, q string, args []any) int {
	t.Helper()
	var n int
	if err := e.DB().QueryRow("SELECT count(*) FROM ("+q+")", args...).Scan(&n); err != nil {
		t.Fatalf("%v\n%s", err, q)
	}
	return n
}
