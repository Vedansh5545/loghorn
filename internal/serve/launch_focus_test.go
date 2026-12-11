package serve

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/query"
	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/schema"
	"github.com/jimbeveridge/loghorn/internal/store"
)

// TestRunLinesJoinedFocus: a launch's captured lines before and after they
// join the child's app are indexed per app and service, so each app's focus
// selects its own lines, and the joined launch row sits in the child's lane.
func TestRunLinesJoinedFocus(t *testing.T) {
	s := start(t, testOpts(t))
	ship(s, "shop-npm", "R", "line 1")
	runLineApps(t, s, 1)
	postOTLPLogFrom(t, s, "R", "shop-api", "shop", "child log")
	ship(s, "shop-npm", "R", "line 2")
	runLineApps(t, s, 2, true)

	ctx := context.Background()
	seqOf := map[string]int{}
	res, err := s.st.SQL(ctx, `SELECT message, seq FROM logs WHERE message LIKE 'line %'`, 10, nil, store.SQLOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range res.Rows {
		var n int
		fmt.Sscan(fmt.Sprint(r[1]), &n)
		seqOf[fmt.Sprint(r[0])] = n
	}
	for app, line := range map[string]string{"shop": "line 2", "shop-npm": "line 1"} {
		sch, err := s.st.Schema(app, record.SourceLog)
		if err != nil {
			t.Fatal(err)
		}
		q := query.Query{Source: record.SourceLog, App: app, Range: query.Range{From: "all"}, Limit: query.MaxLimit,
			Focus: &query.Focus{App: app}}
		r, err := s.st.Query(ctx, schema.Effective(sch, nil), q, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		var seqs []int
		for _, row := range r.Rows {
			seqs = append(seqs, row.Seq)
		}
		if !slices.Contains(seqs, seqOf[line]) {
			t.Errorf("app %s: focus selects %v, not %s (seq %d)", app, seqs, line, seqOf[line])
		}
		for other, seq := range seqOf {
			if other != line && slices.Contains(seqs, seq) {
				t.Errorf("app %s: focus selects %s (seq %d)", app, other, seq)
			}
		}
	}

	res, err = s.st.SQL(ctx, `SELECT app_key, coalesce(service, '-'), n FROM loghorn.instances
		WHERE kind = 'launch' AND app_key = 'shop'`, 10, nil, store.SQLOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Rows) != 1 || fmt.Sprint(res.Rows[0][1]) != "shop-api" {
		t.Fatalf("shop's launch rows = %v, want one in service shop-api", res.Rows)
	}
}
