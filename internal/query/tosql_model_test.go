package query

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/duckstore"
	"github.com/jimbeveridge/loghorn/internal/duckstore/duckstoretest"
	"github.com/jimbeveridge/loghorn/internal/duckstore/plantest"
	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/schema"
)

// TestToSQLOverModel runs the equivalence cases against the table model as
// serve builds it (duckstore views over the stored records) instead of
// tables loaded by hand: ToSQL's SQL must give RunSQL's answer there too.
func TestToSQLOverModel(t *testing.T) {
	recs := duckRecords()
	e, err := duckstore.OpenMemory(config.Input{}, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	for _, r := range recs {
		e.Add(r)
	}
	if !e.Sync(10 * time.Second) {
		t.Fatal("sync timed out")
	}
	ddl, views := duckstore.ModelDDL(duckstore.Model{Tables: []duckstore.ModelTable{
		{Source: record.SourceLog, Fields: duckstore.WithFixed(duckLogSchema).Fields},
		{Source: record.SourceOtel, Fields: duckstore.WithFixed(duckSpanSchema).Fields},
	}})
	for _, c := range append(duckCases(), duckCase{"samples by latency", Query{Range: Range{From: "all"},
		Filters: []Filter{{Field: "code", Op: ">=", Values: []string{"404"}}}, Sort: Sort{Field: "latency", Desc: true}, Limit: 20}}) {
		t.Run(c.name, func(t *testing.T) {
			s := duckLogSchema
			if c.q.Source == record.SourceOtel {
				s = duckSpanSchema
			}
			res, err := runSQL(t, recs, s, c.q, duckNow)
			if err != nil {
				t.Fatal(err)
			}
			sql, err := ToSQL(c.q, s, &res)
			if err != nil {
				t.Fatal(err)
			}
			run := sql
			if c.q.View == "" || c.q.View == "samples" {
				// Samples select only fields; seq is added to compare the order.
				run = strings.Replace(sql, "\nSELECT", "\nSELECT seq,", 1)
			}
			var rows []map[string]any
			err = e.WithModel(context.Background(), ddl, views, func() error {
				rows = modelRun(t, e, run)
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if c.q.View == "" || c.q.View == "samples" {
				var got, want []string
				for _, r := range rows {
					n, _ := r["seq"].(json.Number)
					if n == "" {
						t.Fatalf("no seq in %v\nSQL:\n%s", r, sql)
					}
					got = append(got, n.String())
				}
				for _, r := range res.Rows {
					want = append(want, strconv.Itoa(r.Seq))
				}
				if strings.Join(got, ",") != strings.Join(want, ",") {
					t.Fatalf("seqs\n got %v\nwant %v\nSQL:\n%s", got, want, sql)
				}
				return
			}
			duckCheck(t, c.q, res, rows, sql)
		})
	}
}

// modelRun runs sql on one connection, with now() fixed at duckNow, and
// gives its rows as DuckDB's JSON output would: numbers as json.Number,
// times as "2006-01-02 15:04:05-07" in UTC. The engine's configuration is
// locked, so the session keeps the machine's TimeZone: ToSQL names every
// zone it uses, so the answer is the same in any (checked under
// TZ=Asia/Kolkata and TZ=America/Los_Angeles).
func modelRun(t *testing.T, e *duckstore.Engine, sql string) []map[string]any {
	t.Helper()
	ctx := context.Background()
	conn, err := e.DB().Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	now, _ := timestampLit(duckNow)
	rs, err := conn.QueryContext(ctx, strings.ReplaceAll(sql, "now()", now))
	if err != nil {
		t.Fatalf("%v\nSQL:\n%s", err, sql)
	}
	defer rs.Close()
	cols, _ := rs.Columns()
	var out []map[string]any
	for rs.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rs.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		row := map[string]any{}
		for i, c := range cols {
			switch v := vals[i].(type) {
			case int64:
				row[c] = json.Number(strconv.FormatInt(v, 10))
			case int32:
				row[c] = json.Number(strconv.FormatInt(int64(v), 10))
			case float64:
				row[c] = json.Number(strconv.FormatFloat(v, 'g', -1, 64))
			case time.Time:
				row[c] = v.UTC().Format("2006-01-02 15:04:05-07")
			default:
				row[c] = v
			}
		}
		out = append(out, row)
	}
	if err := rs.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestToSQLSpanKindOverModel: a "span.kind" filter over the real model views
// selects the server span only.
func TestToSQLSpanKindOverModel(t *testing.T) {
	mk := func(id, kind string) record.Record {
		r, ok := record.NormalizeSpan([]byte(`{"trace_id":"0af7651916cd43dd8448eb211c80319c","span_id":"` + id + `","name":"x","kind":"` + kind + `","start":"2026-11-17T17:01:01.000Z","end":"2026-11-17T17:01:02.500Z","duration_ms":1500,"service.name":"svc"}`))
		if !ok {
			t.Fatal("not a span")
		}
		return r
	}
	recs := []record.Record{mk("a000000000000001", "CLIENT"), mk("a000000000000002", "SERVER")}
	recs[0].Seq, recs[1].Seq = 1, 2
	e, err := duckstore.OpenMemory(config.Input{}, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	for _, r := range recs {
		e.Add(r)
	}
	if !e.Sync(10 * time.Second) {
		t.Fatal("sync timed out")
	}
	s := duckstore.WithFixed(duckSpanSchema)
	q := Query{Source: record.SourceOtel, Range: Range{From: "all"}, Filters: []Filter{{Field: "span.kind", Op: "=", Values: []string{"server"}}}, Limit: 20}
	res, err := runSQL(t, recs, s, q, duckNow)
	if err != nil {
		t.Fatal(err)
	}
	sql, err := ToSQL(q, s, &res)
	if err != nil {
		t.Fatal(err)
	}
	run := strings.Replace(sql, "\nSELECT ", "\nSELECT seq, ", 1)
	ddl, views := duckstore.ModelDDL(duckstore.Model{Tables: []duckstore.ModelTable{{Source: record.SourceOtel, Fields: s.Fields}}})
	var rows []map[string]any
	if err := e.WithModel(context.Background(), ddl, views, func() error { rows = modelRun(t, e, run); return nil }); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || fmt.Sprint(rows[0]["seq"]) != "2" {
		t.Fatalf("rows %v\nSQL:\n%s", rows, sql)
	}
}

func TestToSQLRefusesAttributesField(t *testing.T) {
	q := Query{Range: Range{From: "all"}, Filters: []Filter{{Field: "attributes", Op: "=", Values: []string{"x"}}}}
	_, err := ToSQL(q, duckLogSchema, &Result{})
	if err == nil || !strings.Contains(err.Error(), "has no column") {
		t.Fatalf("err = %v", err)
	}
}

// TestToSQLFocusOverModel: the focus SQL over the real model views (identity
// columns read from the records, resource first) selects what RunSQL does,
// over the model of the focus's mode (query -sql's -tests).
func TestToSQLFocusOverModel(t *testing.T) {
	recs := worktreeFixture()
	b := openKeptBackend(t, recs)
	defer b.Close()
	for _, c := range worktreeFocuses() {
		t.Run(c.name, func(t *testing.T) {
			f := c.f
			ddl, views := duckstore.ModelDDL(duckstore.Model{Tables: []duckstore.ModelTable{{Source: record.SourceLog}}, Tests: f.Tests})
			q := Query{App: "shop", Range: Range{From: "all"}, Limit: 100, Focus: &f}
			res, err := RunSQL(context.Background(), b, schema.Schema{}, q, hm(40, 0))
			if err != nil {
				t.Fatal(err)
			}
			sql, err := ToSQL(q, schema.Schema{}, &res)
			if err != nil {
				t.Fatal(err)
			}
			var got, want []string
			err = b.WithModel(context.Background(), ddl, views, func() error {
				for _, r := range modelRun(t, b.Engine, sql) {
					got = append(got, fmt.Sprint(r["seq"]))
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range res.Rows {
				want = append(want, strconv.Itoa(r.Seq))
			}
			if len(want) == 0 || strings.Join(got, ",") != strings.Join(want, ",") {
				t.Fatalf("seqs\n got %v\nwant %v\nSQL:\n%s", got, want, sql)
			}
		})
	}
}

// TestToSQLPushesTimeDown: a log samples query with a time range, with and
// without a focus, reads every records scan with a filter on _ts
// once the model's "time" is the stored _ts column.
func TestToSQLPushesTimeDown(t *testing.T) {
	e := duckstoretest.OpenPushdown(t, t.TempDir())
	defer e.Close()
	b := backend{e}
	sch := duckstore.WithFixed(b.schema(t, "shop", record.SourceLog))
	spanSch := duckstore.WithFixed(b.schema(t, "shop", record.SourceOtel))
	ddl, views := duckstore.ModelDDL(duckstore.Model{Tables: []duckstore.ModelTable{
		{Source: record.SourceLog, Fields: sch.Fields},
		{Source: record.SourceOtel, Fields: spanSch.Fields},
	}})
	now := duckstoretest.PushdownTo.Add(time.Hour)
	// The query selects only message: the model has columns for the rest.
	qsch := schema.Schema{Source: record.SourceLog, Fields: []schema.Field{{Path: "message", Type: schema.TString}}}
	q := Query{App: "shop", Source: record.SourceLog, Limit: 50, Columns: []string{"message"}, Range: Range{
		From: duckstoretest.PushdownFrom.Format(time.RFC3339), To: duckstoretest.PushdownTo.Format(time.RFC3339)}}
	cases := []struct {
		name  string
		focus *Focus
	}{
		{"range", nil},
		{"branch focus", &Focus{App: "shop", Constraints: map[Facet]*string{FacetEnv: sp(record.EnvDefault), FacetBranch: sp("main")}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			q := q
			q.Focus = c.focus
			res, err := RunSQL(context.Background(), b, qsch, q, now)
			if err != nil {
				t.Fatal(err)
			}
			text, err := ToSQL(q, qsch, &res)
			if err != nil {
				t.Fatal(err)
			}
			err = e.WithModel(context.Background(), ddl, views, func() error {
				return e.ReadOnly(context.Background(), func(conn *sql.Conn) error {
					plantest.TimeFilters(t, conn, text, nil, "_ts", duckstoretest.PushdownScans)
					return nil
				})
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}
