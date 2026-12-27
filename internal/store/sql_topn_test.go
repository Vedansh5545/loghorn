package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/duckstore"
	"github.com/jimbeveridge/loghorn/internal/duckstore/duckstoretest"
	"github.com/jimbeveridge/loghorn/internal/query"
	"github.com/jimbeveridge/loghorn/internal/record"
)

// TestStoreSQLTopN: a query read in two steps (duckstore.TopN) gives what it
// gives as written: the same query as a subquery, which has no such shape.
// The rows are in the hot table and in archives.
func TestStoreSQLTopN(t *testing.T) {
	e := duckstoretest.OpenPushdown(t, t.TempDir())
	defer e.Close()
	s := wrap(e, ModeHistorical)
	failed := map[string]error{}
	topNFailed = func(q string, err error) { failed[q] = err }
	t.Cleanup(func() { topNFailed = func(string, error) {} })

	for _, c := range []struct {
		q     string
		max   int
		empty bool
	}{
		{"SELECT * FROM spans ORDER BY time DESC, seq LIMIT 5", 100, false},
		{"SELECT * FROM logs ORDER BY time, seq", 3, false}, // the row cap is the limit
		{"FROM logs ORDER BY seq DESC LIMIT 4 OFFSET 2", 100, false},
		{"FROM logs ORDER BY seq DESC LIMIT 9 OFFSET 2", 3, false},
		{"SELECT l.time, raw, seq % 7 AS m FROM main.logs AS l WHERE m > 1 ORDER BY m DESC, 1, l.seq LIMIT 6", 100, false},
		// An alias that hides a column, in the list and in ORDER BY.
		{"SELECT message AS seq, -logs.seq AS time FROM logs ORDER BY time LIMIT 3", 100, false},
		{"SELECT * EXCLUDE (seq, raw) FROM spans \"my é\" ORDER BY \"my é\".seq LIMIT 3 -- why", 100, false},
		{"SELECT name FROM spans WHERE time <= now() + INTERVAL 100 YEAR ORDER BY seq LIMIT 3", 100, false},
		{"SELECT * FROM spans WHERE name = 'no such name' ORDER BY time LIMIT 3", 100, true},
		{"SELECT * FROM spans ORDER BY time LIMIT 0", 100, true},
	} {
		got := sqlRows(t, s, c.q, c.max)
		if err := failed[c.q]; err != nil {
			t.Errorf("%s: ran as written: %v", c.q, err)
		}
		want := sqlRows(t, s, "SELECT * FROM (\n"+c.q+"\n)", c.max)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s:\n got %v\nwant %v", c.q, got, want)
		}
		if (len(got.Rows) == 0) != c.empty {
			t.Errorf("%s: %d rows", c.q, len(got.Rows))
		}
	}
}

// TestStoreSQLTopNFallsBack: a query that has the shape but can't be split
// runs as written, and its errors are about its own text.
func TestStoreSQLTopNFallsBack(t *testing.T) {
	s := sqlStore(t, 6)
	if got := fmt.Sprint(sqlRows(t, s, `SELECT count(*) AS n FROM logs ORDER BY n LIMIT 5`, 10).Rows); got != "[[6]]" {
		t.Errorf("aggregate: %s", got)
	}
	if got := sqlErrText(t, s, "SELECT code,\n  nope FROM logs ORDER BY time LIMIT 5"); !strings.Contains(got, "LINE 2:   nope") || strings.Contains(got, "loghorn_top_") {
		t.Errorf("error: %s", got)
	}
	if got := sqlErrText(t, s, "SELECT * FROM logs ORDER BY service.name LIMIT 5"); !strings.Contains(got, `"service.name" is a column`) {
		t.Errorf("dotted name: %s", got)
	}
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	if _, err := s.SQL(ctx, `SELECT * FROM logs ORDER BY time LIMIT 5`, 10, nil, SQLOptions{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("past its deadline: %v", err)
	}
}

func TestMemoryHint(t *testing.T) {
	in := errors.New("Out of Memory Error: failed to allocate data of size 16.0 MiB (4.0 GiB/4.0 GiB used)\n\nPossible solutions:\n* Reducing the number of threads (SET threads=X)")
	err := memoryHint(in, "SELECT name FROM spans", 1)
	if got := err.Error(); !strings.Contains(got, "4.0 GiB used") || !strings.Contains(got, "WHERE seq IN (SELECT seq FROM spans") || strings.Contains(got, "SET threads") {
		t.Errorf("hint: %s", got)
	}
	if !errors.Is(err, in) {
		t.Error("the cause is lost")
	}
	if other := errors.New("Binder Error: x"); memoryHint(other, "", 300) != other || memoryHint(nil, "", 300) != nil {
		t.Error("another error changed")
	}
}

// TestMemoryHintWide: a wide result is told its column count and how to list
// the columns, with SQL that runs.
func TestMemoryHintWide(t *testing.T) {
	in := errors.New("Out of Memory Error: failed to allocate\n\nPossible solutions:\n* x")
	s := sqlStore(t, 3)
	for _, c := range []struct{ q, source string }{
		{"SELECT * FROM logs", "logs"},
		{"SELECT * FROM spans", "spans"},
		{"SELECT s.* FROM spans s JOIN logs l USING (trace_id)", "spans"},
	} {
		got := memoryHint(in, c.q, 237).Error()
		if !strings.Contains(got, "returns 237 columns") || !strings.Contains(got, "DESCRIBE <this query>") || !strings.Contains(got, "source = '"+c.source+"'") {
			t.Errorf("%s: %s", c.q, got)
		}
		for _, line := range strings.Split(got, "\n") {
			if line = strings.TrimSpace(line); strings.HasPrefix(line, "SELECT * FROM loghorn.columns") {
				res := sqlRows(t, s, line, 100)
				if c.source == "logs" && len(res.Rows) == 0 {
					t.Errorf("no columns: %s", line)
				}
			}
		}
	}
}

// TestCountColumns: the count is of the query's own result, whatever its
// shape, and 0 for one that can't be described.
func TestCountColumns(t *testing.T) {
	s := sqlStore(t, 3)
	all := len(sqlRows(t, s, "SELECT * FROM logs", 1).Columns) // makes the model too
	if all < wideResult/2 {
		t.Fatalf("logs has %d columns", all)
	}
	for q, want := range map[string]int{
		"SELECT * FROM logs ORDER BY time -- all":                    all,
		"WITH l AS (SELECT * FROM logs) SELECT l.*, 1 AS one FROM l": all + 1,
		"SELECT seq, time FROM (SELECT * FROM logs)":                 2,
		"SELECT nope FROM logs":                                      0,
	} {
		if got := s.countColumns(context.Background(), q); got != want {
			t.Errorf("%s: %d columns, want %d", q, got, want)
		}
	}
}

// TestLogIDFieldSQL: a page query on a log's own span_id or trace_id field,
// exported as SQL, is still read in two steps, and a favorite on that field
// selects by it, not by the table's column, the log's span or trace ID.
func TestLogIDFieldSQL(t *testing.T) {
	t.Run("span_id", func(t *testing.T) { checkLogIDFieldSQL(t, "span_id", "spanId") })
	t.Run("trace_id", func(t *testing.T) { checkLogIDFieldSQL(t, "trace_id", "trace") })
}

func checkLogIDFieldSQL(t *testing.T, path, key string) {
	failed := map[string]error{}
	topNFailed = func(q string, err error) { failed[q] = err }
	t.Cleanup(func() { topNFailed = func(string, error) {} })
	s := New(ModeLive)
	s.Add(logRecord(t, sqlLine(1, "api", `,"`+key+`":"00000000000000ab"`)), time.Time{})
	s.Add(logRecord(t, sqlLine(2, "api", `,"jsonPayload":{"`+path+`":"00000000000000CD"}`)), time.Time{})
	s.Flush()

	q := query.Query{Range: query.Range{From: "all"}, Columns: []string{"message", path}, Sort: query.Sort{Field: path},
		Filters: []query.Filter{{Field: path, Op: "not-empty"}}, Limit: 5}
	sch, err := s.Schema("*", record.SourceLog)
	if err != nil {
		t.Fatal(err)
	}
	text, err := query.ToSQL(q, sch, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := duckstore.FindTopN(context.Background(), s.e.DB(), trimSQL(text), 10); !ok {
		t.Errorf("not split:\n%s", text)
	}
	if got := fmt.Sprint(sqlRows(t, s, text, 10).Rows); got != "[[m2 00000000000000CD]]" {
		t.Errorf("rows %s\n%s", got, text)
	}
	if len(failed) != 0 {
		t.Errorf("ran as written: %v", failed)
	}

	favs := []SQLFavorite{{ID: "f", Name: "f", Scope: "global", Query: query.Query{Columns: []string{"message"}, Filters: q.Filters}}}
	if got := fmt.Sprint(favSQL(t, s, `SELECT message FROM favorites.f`, favs).Rows); got != "[[m2]]" {
		t.Errorf("favorite view: %s", got)
	}
	if got := sqlIDs(t, s, `SELECT seq FROM logs WHERE `+whereOf(t, s, favs, "f"), favs); len(got) != 1 {
		t.Errorf("where_sql selects %v", got)
	}
}
