package query

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/schema"
)

// countingBackend counts the statements sent to the engine.
type countingBackend struct {
	Backend
	queries int
}

func (c *countingBackend) QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	c.queries++
	return c.Backend.QueryContext(ctx, q, args...)
}

func countRecs() ([]record.Record, schema.Schema) {
	s := sch(
		schema.Field{Path: "severity_text", Type: schema.TString},
		schema.Field{Path: "code", Type: schema.TInt},
		schema.Field{Path: "a", Type: schema.TString},
		schema.Field{Path: "b", Type: schema.TString},
	)
	mk := func(seq int, app string, kv ...any) record.Record {
		r := rec(seq, t0, "", kv...)
		r.AppKey = app
		return r
	}
	return []record.Record{
		mk(1, "shop-api", "severity_text", "ERROR", "code", json.Number("500"), "a", "x"),
		mk(2, "shop-api", "severity_text", "INFO", "code", json.Number("200"), "b", "y"),
		mk(3, "mail-worker", "severity_text", "ERROR", "code", json.Number("502")),
		mk(4, "mail-worker", "severity_text", "INFO", "code", json.Number("200")),
		mk(5, "mail-worker", "severity_text", "INFO", "code", json.Number("200"), "a", "z"),
	}, s
}

func TestCounts(t *testing.T) {
	recs, s := countRecs()
	cb := &countingBackend{Backend: newBackend(t, recs)}
	specs := []CountSpec{
		{Filters: []Filter{{Field: "severity_text", Op: "in", Values: []string{"ERROR"}}}},
		{App: "shop-api"},
		{Filters: []Filter{{Field: "a", Op: "not-empty", Or: []Filter{{Field: "b", Op: "not-empty"}}}}},
		{App: "mail-worker", Search: "nothing like this"},
	}
	got, err := Counts(context.Background(), cb, s, "log", specs, time.Time{}, time.Time{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []int{2, 2, 3, 0}
	for i, w := range want {
		if got[i].N != w || got[i].Err != "" {
			t.Errorf("spec %d = %+v, want N %d", i, got[i], w)
		}
	}
	if cb.queries != 1 {
		t.Errorf("%d statements, want 1", cb.queries)
	}
	// The range is in the WHERE: nothing is at or after an hour from t0.
	got, err = Counts(context.Background(), cb, s, "log", specs[:2], t0.Add(time.Hour), time.Time{}, nil)
	if err != nil || got[0].N != 0 || got[1].N != 0 {
		t.Errorf("after the records: %+v, %v", got, err)
	}
}

func TestCountsBadSpec(t *testing.T) {
	recs, s := countRecs()
	cb := &countingBackend{Backend: newBackend(t, recs)}
	specs := []CountSpec{
		{Filters: []Filter{{Field: "code", Op: "=", Values: []string{"abc"}}}},
		{App: "shop-api"},
		{Filters: []Filter{{Field: "a", Op: "regex", Values: []string{"("}}}},
	}
	got, err := Counts(context.Background(), cb, s, "log", specs, time.Time{}, time.Time{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got[0].Err == "" || got[0].N != 0 || !strings.Contains(got[0].Err, "code") {
		t.Errorf("bad int value = %+v, want Err naming code", got[0])
	}
	if got[1].Err != "" || got[1].N != 2 {
		t.Errorf("good spec = %+v, want N 2", got[1])
	}
	if got[2].Err == "" || got[2].N != 0 {
		t.Errorf("bad regex = %+v, want Err", got[2])
	}
	// Every spec bad: nothing to ask.
	cb.queries = 0
	got, err = Counts(context.Background(), cb, s, "log", specs[:1], time.Time{}, time.Time{}, nil)
	if err != nil || got[0].Err == "" || cb.queries != 0 {
		t.Errorf("all bad: %+v, %v, %d statements", got, err, cb.queries)
	}
}

func TestCountsEmpty(t *testing.T) {
	recs, s := countRecs()
	cb := &countingBackend{Backend: newBackend(t, recs)}
	got, err := Counts(context.Background(), cb, s, "log", nil, time.Time{}, time.Time{}, nil)
	if err != nil || got == nil || len(got) != 0 || cb.queries != 0 {
		t.Errorf("got %#v, %v, %d statements; want [] and no query", got, err, cb.queries)
	}
}
