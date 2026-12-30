package query

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/schema"
)

var rd = time.Date(2026, 11, 17, 0, 0, 0, 0, time.UTC)

// hm is 2026-11-17 at h:m UTC.
func hm(h, m int) time.Time { return rd.Add(time.Duration(h)*time.Hour + time.Duration(m)*time.Minute) }

// condRec is a record of app shop at h:m (a negative h: no time) with fields
// as key, value pairs.
func condRec(seq, h, m int, kv ...any) record.Record {
	f := map[string]any{"message": "m"}
	for i := 0; i < len(kv); i += 2 {
		v := kv[i+1]
		if n, ok := v.(int); ok {
			v = json.Number(strconv.Itoa(n))
		}
		f[kv[i].(string)] = v
	}
	var at time.Time
	if h >= 0 {
		at = hm(h, m)
	}
	return record.Record{Seq: seq, Time: at, AppKey: "shop", Fields: f, Raw: []byte("m")}
}

const (
	wtRepo  = "https://x/shop.git"
	wtOther = "https://x/other.git"
	resAttr = "otel.resource."
)

// worktreeFixture is app shop's records over two branches, no branch, the
// awkward branches a'b"c and x\ny, another repo, envs local/dev and
// local/staging (deployment.environment.name), an untimed record, a top-level (not resource) branch,
// records with an instance id and a pid, one record of another app, and
// test records (no process: each marks itself, with a test.* key or env name
// test) on main, feature, no worktree and in local/test.
func worktreeFixture() []record.Record {
	wt := func(repo, branch string, kv ...any) []any {
		out := []any{resAttr + "host.name", "laptop"}
		if repo != "" {
			out = append(out, resAttr+record.AttrRepo, repo)
		}
		if branch != "" {
			out = append(out, resAttr+record.AttrBranch, branch)
		}
		return append(out, kv...)
	}
	recs := []record.Record{
		condRec(1, 10, 0, wt(wtRepo, "main")...),
		condRec(2, 10, 1, wt(wtRepo, "feature")...),
		condRec(3, 10, 2, wt("", "")...),
		condRec(4, 10, 3, wt(wtRepo, `a'b"c`)...),
		condRec(5, 10, 4, wt(wtRepo, "x\ny")...),
		condRec(6, 10, 5, wt(wtRepo, "main", resAttr+"deployment.environment.name", "staging")...),
		condRec(7, 10, 6, wt(wtRepo, "", resAttr+"deployment.environment.name", "staging")...),
		condRec(8, 10, 7, wt(wtOther, "main")...),
		condRec(9, -1, 0, wt(wtRepo, "main")...), // untimed
		condRec(10, 10, 8, resAttr+record.AttrRepo, wtRepo, record.AttrBranch, "main"),
		condRec(11, 10, 9, wt(wtRepo, "feature", resAttr+"service.instance.id", "I1")...),
		condRec(12, 10, 10, wt(wtRepo, "feature", resAttr+"process.pid", 42, resAttr+"service.name", "shop-api")...),
	}
	other := condRec(13, 10, 11, wt(wtRepo, "main")...)
	other.AppKey = "other"
	return append(recs, other,
		condRec(14, 10, 12, wt(wtRepo, "main", "test.case.name", "t1")...),
		condRec(15, 10, 13, wt(wtRepo, "feature", resAttr+"test.suite.name", "s")...),
		condRec(16, 10, 14, wt("", "", "test.case.name", "t3")...),
		condRec(17, 10, 15, wt(wtRepo, "main", resAttr+"deployment.environment.name", "test")...),
	)
}

// focusCase is a focus over worktreeFixture and the seqs it selects.
type focusCase struct {
	name string
	f    Focus
	want []int
}

func worktreeFocuses() []focusCase {
	c := func(kv ...any) Focus {
		f := Focus{App: "shop", Constraints: map[Facet]*string{}}
		for i := 0; i < len(kv); i += 2 {
			f.Constraints[kv[i].(Facet)], _ = kv[i+1].(*string)
		}
		return f
	}
	t := func(kv ...any) Focus {
		f := c(kv...)
		f.Tests = true
		return f
	}
	return []focusCase{
		{"main", c(FacetBranch, sp("main")), []int{1, 6, 8, 9, 10}},
		{"feature", c(FacetBranch, sp("feature")), []int{2, 11, 12}},
		{"quotes", c(FacetBranch, sp(`a'b"c`)), []int{4}},
		{"newline", c(FacetBranch, sp("x\ny")), []int{5}},
		{"no branch", c(FacetBranch, nil), []int{3, 7}},
		{"env only", c(FacetEnv, sp("local/staging")), []int{6, 7}},
		{"repo and branch", c(FacetEnv, sp(record.EnvDefault), FacetRepo, sp(wtRepo), FacetBranch, sp("main")), []int{1, 9, 10}},
		{"no worktree", c(FacetEnv, sp(record.EnvDefault), FacetRepo, nil, FacetBranch, nil), []int{3}},
		{"tests", t(), []int{14, 15, 16, 17}},
		{"tests main", t(FacetBranch, sp("main")), []int{14, 17}},
		{"tests feature", t(FacetBranch, sp("feature")), []int{15}},
		{"tests no worktree", t(FacetRepo, nil, FacetBranch, nil), []int{16}},
		{"tests env", t(FacetEnv, sp("local/test")), []int{17}},
		{"tests repo and branch", t(FacetEnv, sp(record.EnvDefault), FacetRepo, sp(wtRepo), FacetBranch, sp("main")), []int{14}},
	}
}

// TestToSQLFocus: a focus adds its comment line and its column conditions;
// no focus gives the SQL as before.
func TestToSQLFocus(t *testing.T) {
	q := Query{App: "shop", Range: Range{From: "all"}}
	plain, err := ToSQL(q, duckLogSchema, &Result{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(plain, "-- focus:") {
		t.Fatalf("no focus, but:\n%s", plain)
	}
	// A focus with no constraints narrows nothing: no note, the same SQL.
	q.Focus = &Focus{App: "shop"}
	if empty, err := ToSQL(q, duckLogSchema, &Result{}); err != nil || empty != plain {
		t.Errorf("empty focus: %v\n%s", err, empty)
	}
	q.Focus = &Focus{App: "shop", Constraints: map[Facet]*string{
		FacetEnv: sp(record.EnvDefault), FacetRepo: sp(wtRepo), FacetBranch: sp("it's")}}
	got, err := ToSQL(q, duckLogSchema, &Result{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"app_key = 'shop'",
		`env_key = 'local/dev' AND "vcs.repository.url.full" = 'https://x/shop.git' AND "vcs.ref.head.name" = 'it''s'`,
		"-- focus: app=shop env=local/dev repo=https://x/shop.git branch=it's\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in:\n%s", want, got)
		}
	}
	stmt := got[strings.Index(got, "-- focus:"):]
	for _, not := range []string{"IN (", "service.instance.id", "attributes", "_raw"} {
		if strings.Contains(stmt, not) {
			t.Errorf("%q in the statement:\n%s", not, stmt)
		}
	}
	// Under All apps the focus selects only its mode.
	q.App = "*"
	if all, err := ToSQL(q, duckLogSchema, &Result{}); err != nil || strings.Contains(all, "-- focus:") || strings.Contains(all, "env_key =") || !strings.Contains(all, "test = false") {
		t.Errorf("All apps: %v\n%s", err, all)
	}
	q.Focus.Tests = true
	if all, err := ToSQL(q, duckLogSchema, &Result{}); err != nil || !strings.Contains(all, "-- focus: app=* (tests)\n") || strings.Contains(all, "env_key =") || !strings.Contains(all, "test = true") {
		t.Errorf("All apps, tests: %v\n%s", err, all)
	}
}

// TestToSQLFocusQuoting: focus values reach the SQL only as quoted literals,
// and the comment line cannot be ended by a value.
func TestToSQLFocusQuoting(t *testing.T) {
	evil := "x'); DROP TABLE logs; --\nSELECT 1; --"
	// A chosen sort, so the focus comment is the only one.
	q := Query{App: "shop", Range: Range{From: "all"}, Sort: Sort{Field: "timestamp", Desc: true},
		Focus: &Focus{Constraints: map[Facet]*string{FacetBranch: sp(evil)}}}
	got, err := ToSQL(q, duckLogSchema, &Result{})
	if err != nil {
		t.Fatal(err)
	}
	var comment []string
	for _, line := range strings.Split(got, "\n") {
		if strings.HasPrefix(line, "-- focus:") {
			comment = append(comment, line)
		}
	}
	if len(comment) != 1 || strings.Count(got, "\n-- ") > strings.Count(SQLHeader, "\n-- ")+1 {
		t.Fatalf("the focus comment is not one line: %q\n%s", comment, got)
	}
	if i := strings.Index(got, "\n-- focus:"); strings.HasPrefix(got[i+1:][strings.Index(got[i+1:], "\n")+1:], "SELECT 1") {
		t.Fatalf("a focus value ran on past its comment:\n%s", got)
	}
	if !strings.Contains(got, `"vcs.ref.head.name" = 'x''); DROP TABLE logs; --`) {
		t.Fatalf("the branch is not a quoted literal:\n%s", got)
	}
	q.Focus.Constraints[FacetBranch] = sp("a\x00b")
	if _, err := ToSQL(q, duckLogSchema, &Result{}); err == nil {
		t.Fatal("a NUL byte in a focus value was accepted")
	}
}

// TestToSQLRefusesIdentityPathFields: a field named like a non-promoted
// identity column would read the resource-first column, not its own value.
func TestToSQLRefusesIdentityPathFields(t *testing.T) {
	s := duckLogSchema
	s.Fields = append(s.Fields, schemaField("host.name"), schemaField("service.name"))
	_, err := ToSQL(Query{Range: Range{From: "all"}, Filters: []Filter{{Field: "host.name", Op: "=", Values: []string{"a"}}}}, s, &Result{})
	if err == nil || !strings.Contains(err.Error(), "identity column") {
		t.Fatalf("host.name filter: %v", err)
	}
	if _, err := ToSQL(Query{Range: Range{From: "all"}, Filters: []Filter{{Field: "service.name", Op: "=", Values: []string{"a"}}}}, s, &Result{}); err != nil {
		t.Fatalf("promoted service.name refused: %v", err)
	}
}

func schemaField(p string) schema.Field { return schema.Field{Path: p, Type: schema.TString} }

// TestFocusCondParity: for every focus case, the records RunSQL selects
// (Focus.Bound over all_records) are the records the generated SQL selects
// (Focus.ModelCond literals), run by the duckdb CLI over a hand-loaded
// model: NULL as IS NULL, quotes and newlines alike.
func TestFocusCondParity(t *testing.T) {
	duck, err := exec.LookPath("duckdb")
	if err != nil {
		t.Skip("duckdb not on PATH")
	}
	recs := worktreeFixture()
	load := duckFocusLoad(t, recs)
	b := openKeptBackend(t, recs)
	defer b.Close()
	for _, c := range worktreeFocuses() {
		t.Run(c.name, func(t *testing.T) {
			f := c.f
			q := Query{App: "shop", Range: Range{From: "all"}, Limit: 100, Focus: &f}
			res, err := RunSQL(context.Background(), b, schema.Schema{}, q, hm(40, 0))
			if err != nil {
				t.Fatal(err)
			}
			sql, err := ToSQL(q, schema.Schema{}, &res)
			if err != nil {
				t.Fatal(err)
			}
			var want, got []string
			for _, r := range res.Rows {
				want = append(want, strconv.Itoa(r.Seq))
			}
			for _, r := range duckRun(t, duck, load, sql) {
				got = append(got, fmt.Sprint(r["seq"]))
			}
			if strings.Join(got, ",") != strings.Join(want, ",") {
				t.Fatalf("seqs\n got %v\nwant %v\nSQL:\n%s", got, want, sql)
			}
			if !sameInts(want, c.want) {
				t.Fatalf("RunSQL selects %v; want %v", want, c.want)
			}
		})
	}
}

// sameInts reports whether the decimal strings got are the ints want, in
// any order.
func sameInts(got []string, want []int) bool {
	if len(got) != len(want) {
		return false
	}
	seen := map[string]int{}
	for _, g := range got {
		seen[g]++
	}
	for _, w := range want {
		k := strconv.Itoa(w)
		if seen[k] == 0 {
			return false
		}
		seen[k]--
	}
	return true
}
