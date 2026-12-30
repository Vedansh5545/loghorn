package query

import (
	"strings"
	"testing"

	"github.com/jimbeveridge/loghorn/internal/record"
)

// A message's cell carries its record's stack trace; no other cell does.
func TestSamplesMessageStack(t *testing.T) {
	long := strings.Repeat("\tat a.B.é(B.java:1)\n", 1000)
	recs := []record.Record{
		rec(1, t0, "x", "message", "boom", "exception.stacktrace", "E: boom\n\tat a.B.c(B.java:1)"),
		rec(2, t0, "x", "message", "plain"),
		rec(3, t0, "x", "message", "long", "exception.stacktrace", long),
		rec(4, t0, "x", "message", "whole: E\n\tat f", "exception.stacktrace", "E\n\tat f"),
	}
	res := run(t, recs, inferred(t, recs, record.SourceLog), Query{Range: allTime, Columns: []string{"message", "exception.stacktrace"}})
	got := map[int]string{}
	for _, r := range res.Rows {
		got[r.Seq] = r.Cells[0].Stack
		if r.Cells[1].Stack != "" {
			t.Errorf("record %d: the stack's own cell carries it again", r.Seq)
		}
	}
	if got[1] != "E: boom\n\tat a.B.c(B.java:1)" || got[2] != "" || got[4] != "" {
		t.Errorf("stacks %v", got)
	}
	if cut, ok := strings.CutSuffix(got[3], ":1)\n…"); !ok || len(got[3]) > maxTooltipStack+4 || !strings.HasPrefix(long, cut) {
		t.Errorf("long stack ends %q, %d bytes", got[3][max(0, len(got[3])-30):], len(got[3]))
	}
}
