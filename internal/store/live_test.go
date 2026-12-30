package store

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/query"
	"github.com/jimbeveridge/loghorn/internal/schema"
)

func liveMsgs(t *testing.T, s *Store, r query.LiveRequest) (query.LiveResult, []string) {
	t.Helper()
	res, err := s.Live(context.Background(), schema.Schema{Source: "log"}, query.Query{Source: "log", App: "shop", Columns: []string{"message"}}, r)
	if err != nil {
		t.Fatal(err)
	}
	msgs := []string{}
	for _, row := range res.Rows {
		msgs = append(msgs, fmt.Sprint(row.Cells[0]))
	}
	return res, msgs
}

// TestLiveSkipsNoQueuedRecord: a live record still queued below an import's
// visible ids holds the cursor back until it is written.
func TestLiveSkipsNoQueuedRecord(t *testing.T) {
	s := openLive(t, t.TempDir(), newClock(dayNow))
	defer s.Close()
	// The first import makes the sink, which needs the writer's lock.
	warm := begin(t, s)
	warm.Add(msgRec("earlier import", dayNow), time.Time{})
	flushImport(t, warm)
	s.Add(msgRec("one", dayNow), time.Time{})
	s.Flush()
	first := s.LiveState().Written

	resume := s.e.PauseWriter()
	defer func() { resume() }()
	s.Add(msgRec("queued", dayNow), time.Time{})
	imp := begin(t, s)
	imp.Add(msgRec("imported", dayNow), time.Time{})
	flushImport(t, imp)
	if imp.FirstID() <= first+1 {
		t.Fatalf("the import's id %d is not above the queued record's", imp.FirstID())
	}

	start := time.Now()
	res, msgs := liveMsgs(t, s, query.LiveRequest{After: first})
	if len(msgs) != 0 || res.Cursor != first || res.Written != first {
		t.Errorf("while queued: %v, cursor %d, written %d; want nothing and %d", msgs, res.Cursor, res.Written, first)
	}
	// readWait is 30 s in tests, so a read that waited would show.
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("took %v: it waited for the writer", d)
	}
	resume()
	resume = func() {}
	s.Flush()
	res, msgs = liveMsgs(t, s, query.LiveRequest{After: res.Cursor})
	if len(msgs) != 1 || msgs[0] != "queued" || res.Rows[0].ID != first+1 {
		t.Errorf("after: %v, want the queued record", msgs)
	}
}

func TestLiveReset(t *testing.T) {
	dir, c := t.TempDir(), newClock(dayNow)
	s := openLive(t, dir, c)
	for i := range 5 {
		s.Add(msgRec(fmt.Sprint("a", i), dayNow), time.Time{})
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openLive(t, dir, c)
	defer s.Close()
	base := s.LiveState().Base
	for i := range 5 {
		s.Add(msgRec(fmt.Sprint("b", i), dayNow), time.Time{})
	}
	s.Flush()
	written := s.LiveState().Written
	if base == 0 || written != base+5 {
		t.Fatalf("base %d, written %d", base, written)
	}
	for _, r := range []struct {
		name  string
		req   query.LiveRequest
		reset bool
	}{
		{"another serve's id, reused", query.LiveRequest{After: base + 1, Restarted: true}, true},
		{"counting from it", query.LiveRequest{After: base + 1, Restarted: true, Count: true}, true},
		{"a fill over reused ids", query.LiveRequest{After: base - 2, Upto: base + 1, Restarted: true}, true},
		{"past everything written", query.LiveRequest{After: written + 1}, true},
		{"another serve's id, stored at open", query.LiveRequest{After: base, Restarted: true}, false},
		{"a fill of ids stored at open", query.LiveRequest{After: base - 2, Upto: base, Restarted: true}, false},
		{"this serve's id", query.LiveRequest{After: base + 1}, false},
		{"caught up", query.LiveRequest{After: written}, false},
		{"opening", query.LiveRequest{Restarted: true}, false},
	} {
		res, msgs := liveMsgs(t, s, r.req)
		if res.Reset != r.reset || res.Written != written {
			t.Errorf("%s: reset %v, written %d; want %v, %d", r.name, res.Reset, res.Written, r.reset, written)
		}
		if res.Reset && (len(msgs) != 0 || res.Rows == nil || res.Columns == nil) {
			t.Errorf("%s: a reset with rows, or null lists: %+v", r.name, res)
		}
	}
}
