package pageurl

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/jimbeveridge/loghorn/internal/favorites"
	"github.com/jimbeveridge/loghorn/internal/query"
	"github.com/jimbeveridge/loghorn/internal/record"
)

// urlCase is one entry of testdata/cases.json, which the page's tests
// (internal/web/jstest/pageurl.test.mjs) run too.
type urlCase struct {
	Name string `json:"name"`
	URL  string `json:"url"`
	// Page lists what differs from the defaults; null is no page.
	Page map[string]any `json:"page"`
	// Canonical is the form written; "" when that is URL.
	Canonical *string `json:"canonical"`
	// Error is the name of the part that can't be read.
	Error string `json:"error"`
}

type caseFile struct {
	Defaults map[string]map[string]any `json:"defaults"`
	Cases    []urlCase                 `json:"cases"`
	// Writes are pages no reader gives, and the URL written for them.
	Writes []struct {
		Name string          `json:"name"`
		Page json.RawMessage `json:"page"`
		URL  string          `json:"url"`
	} `json:"writes"`
}

func readCases(t *testing.T) caseFile {
	t.Helper()
	b, err := os.ReadFile("testdata/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var f caseFile
	if err := json.Unmarshal(bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n")), &f); err != nil {
		t.Fatal(err)
	}
	if len(f.Cases) == 0 || len(f.Writes) == 0 {
		t.Fatal("no cases")
	}
	return f
}

// wantPage is a case's page with its defaults filled in.
func (f caseFile) wantPage(page map[string]any) map[string]any {
	if page["last"] == true {
		return map[string]any{"last": true}
	}
	out := map[string]any{"tests": false, "app": "", "span": "", "focus": "", "bare": false}
	for k, v := range page {
		out[k] = v
	}
	diff, _ := page["query"].(map[string]any)
	source, _ := diff["source"].(string)
	if source == "" {
		source = record.SourceOtel
	}
	q := map[string]any{}
	for k, v := range f.Defaults[source] {
		q[k] = v
	}
	for k, v := range diff {
		q[k] = v
	}
	out["query"] = q
	return out
}

// pageMap is p in the shape of a case's page.
func pageMap(t *testing.T, p Page) map[string]any {
	t.Helper()
	if p.Last {
		if !reflect.DeepEqual(p, Page{Last: true}) {
			t.Errorf("the last place sets more: %+v", p)
		}
		return map[string]any{"last": true}
	}
	out := map[string]any{"tests": p.Tests, "app": p.App, "span": p.Span, "focus": p.SpanFocus, "bare": p.Bare}
	if p.Env != nil {
		out["env"] = *p.Env
	}
	if p.HasBranch {
		out["branch"] = nil
		if p.Branch != nil {
			out["branch"] = *p.Branch
		}
	}
	if p.Fav != nil {
		out["fav"] = *p.Fav
	}
	out["query"] = queryMap(t, p.Query)
	if p.Query.View == "trace" {
		out["query"].(map[string]any)["trace"] = jsonMap(t, p.Trace)
	}
	if p.Query.View == "sql" {
		out["query"].(map[string]any)["sql"] = nil
		if p.SQL.Text != "" {
			out["query"].(map[string]any)["sql"] = jsonMap(t, sqlJSON(p.SQL))
		}
	}
	return out
}

func queryMap(t *testing.T, q query.Query) map[string]any {
	t.Helper()
	m := jsonMap(t, q)
	for _, k := range []string{"hide", "groupBy", "aggregates"} { // omitempty
		if m[k] == nil {
			m[k] = []any{}
		}
	}
	return m
}

func jsonMap(t *testing.T, v any) map[string]any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func samePage(t *testing.T, what string, got, want map[string]any) {
	t.Helper()
	if reflect.DeepEqual(got, want) {
		return
	}
	g, _ := json.Marshal(got)
	w, _ := json.Marshal(want)
	t.Errorf("%s:\n got %s\nwant %s", what, g, w)
}

func TestCases(t *testing.T) {
	f := readCases(t)
	for _, c := range f.Cases {
		t.Run(c.Name, func(t *testing.T) {
			u, err := url.Parse(c.URL)
			if err != nil {
				if c.Page != nil {
					t.Fatal(err)
				}
				return // net/url refuses a bad escape in the path itself
			}
			p, err := Parse(u)
			if errors.Is(err, ErrNotPage) != (c.Page == nil) {
				t.Fatalf("error %v", err)
			}
			if c.Error == "" && err != nil {
				t.Fatal(err)
			}
			if c.Error != "" && (err == nil || !regexp.MustCompile(`\b`+c.Error+`\b`).MatchString(err.Error())) {
				t.Errorf("error %v doesn't name %s", err, c.Error)
			}
			if c.Page == nil {
				return
			}
			want := f.wantPage(c.Page)
			samePage(t, "read", pageMap(t, p), want)
			canonical := c.URL
			if c.Canonical != nil {
				canonical = *c.Canonical
			}
			if got := p.String(); got != canonical {
				t.Errorf("written:\n got %s\nwant %s", got, canonical)
			}
			u, err = url.Parse(canonical)
			if err != nil {
				t.Fatal(err)
			}
			again, err := Parse(u)
			if err != nil {
				t.Fatal(err)
			}
			if again.String() != canonical {
				t.Errorf("written again: %s", again.String())
			}
			if !p.Last {
				want["bare"] = !strings.Contains(canonical, "?")
				moveNameFirst(want)
			}
			samePage(t, "read again", pageMap(t, again), want)
		})
	}
}

// moveNameFirst puts the one row the path takes first in page's filters,
// where reading the path puts it.
func moveNameFirst(page map[string]any) {
	q := page["query"].(map[string]any)
	fs := q["filters"].([]any)
	if q["source"] != record.SourceOtel || page["app"] == "" {
		return
	}
	at := -1
	for i, f := range fs {
		m := f.(map[string]any)
		if m["field"] == "name" && m["op"] == "=" && len(m["values"].([]any)) == 1 && m["or"] == nil {
			if at >= 0 {
				return
			}
			at = i
		}
	}
	if at > 0 {
		out := []any{fs[at]}
		out = append(out, fs[:at]...)
		q["filters"] = append(out, fs[at+1:]...)
	}
}

func TestWrites(t *testing.T) {
	for _, c := range readCases(t).Writes {
		t.Run(c.Name, func(t *testing.T) {
			var w struct {
				Tests, Bare bool
				App         string
				Env, Fav    *string
				Branch      json.RawMessage
				Query       *query.Query
			}
			if err := json.Unmarshal(c.Page, &w); err != nil {
				t.Fatal(err)
			}
			p := New(w.App, w.Tests)
			p.Bare, p.Env, p.Fav = w.Bare, w.Env, w.Fav
			if w.Branch != nil {
				p.HasBranch = true
				if err := json.Unmarshal(w.Branch, &p.Branch); err != nil {
					t.Fatal(err)
				}
			}
			if w.Query != nil {
				p.Query = *w.Query
				var q struct{ Query struct{ Trace Trace } }
				if err := json.Unmarshal(c.Page, &q); err != nil {
					t.Fatal(err)
				}
				p.Trace = q.Query.Trace
			}
			if got := p.String(); got != c.URL {
				t.Errorf("\n got %s\nwant %s", got, c.URL)
			}
		})
	}
}

// TestDefaultsMatchBuiltins ties the defaults both languages leave out of a
// URL to the default built-ins, completed as the page completes a favorite
// it opens (normalizeFav in columns.js, then applyQuery in app.js).
func TestDefaultsMatchBuiltins(t *testing.T) {
	f := readCases(t)
	ids := map[string]string{record.SourceOtel: "all_spans", record.SourceLog: "all_logs"}
	for source, id := range ids {
		found := false
		for _, b := range favorites.Builtins() {
			if b.ID != id {
				continue
			}
			found = true
			q := b.Query
			if len(q.Filters) != 0 || q.Sort != (query.Sort{}) || q.View != "" || q.Plot != nil || q.Order != nil || q.Bucket != "" || q.Chart != "" || q.Top != 0 {
				t.Fatalf("%s sets more than this test completes: %+v", id, q)
			}
			fill := q.FillOn()
			q.Filters, q.View, q.Sort, q.Fill = []query.Filter{}, "samples", query.Sort{Desc: true}, &fill
			q.Plot, q.Order = &query.Aggregate{Op: "count"}, &query.Order{Op: "count"}
			q.Bucket, q.Chart, q.Top = "auto", "line", query.DefaultTop
			samePage(t, id, queryMap(t, q), f.Defaults[source])
		}
		if !found {
			t.Errorf("no built-in %s", id)
		}
		samePage(t, "defaults of "+source, queryMap(t, defaultQuery(source)), f.Defaults[source])
	}
}

func TestNew(t *testing.T) {
	for app, want := range map[string]string{"": "/tests", "shop": "/tests/shop", "*": "/tests/*", ".": "/tests?app=."} {
		p := New(app, true)
		if got := p.String(); got != want {
			t.Errorf("New(%q) is %s, want %s", app, got, want)
		}
		u, _ := url.Parse(want)
		back, err := Parse(u)
		if err != nil || !reflect.DeepEqual(back, p) {
			t.Errorf("%s reads as %+v (%v), want %+v", want, back, err, p)
		}
	}
}

func TestParseHost(t *testing.T) {
	want := New("shop", false)
	for raw, ok := range map[string]bool{
		"http://127.0.0.1:4380/app/shop#x": true,
		"localhost:4380/app/shop":          false, // net/url takes the host as a scheme
	} {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		p, err := Parse(u)
		if ok && (err != nil || !reflect.DeepEqual(p, want)) || !ok && !errors.Is(err, ErrNotPage) {
			t.Errorf("%s reads as %+v (%v)", raw, p, err)
		}
	}
}

func TestStringKeepsItsPage(t *testing.T) {
	p := New("shop", false)
	p.Query.Filters = []query.Filter{
		{Field: "status", Op: "=", Values: []string{"500"}},
		{Field: "name", Op: "=", Values: []string{"pay\xff"}},
	}
	if got, want := p.String(), `/app/shop/pay%EF%BF%BD?q=%7B%22filters%22:%5B%7B%22field%22:%22status%22,%22op%22:%22%3D%22,%22values%22:%5B%22500%22%5D%7D%5D%7D`; got != want {
		t.Errorf("\n got %s\nwant %s", got, want)
	}
	if p.Query.Filters[0].Field != "status" || len(p.Query.Filters) != 2 {
		t.Errorf("String changed the page: %+v", p.Query.Filters)
	}
}

func TestFocus(t *testing.T) {
	s := func(v string) *string { return &v }
	for raw, want := range map[string]*query.Focus{
		"/app/shop":                         nil,
		"/tests/shop?from=1h":               nil,
		"/tests/shop?env=local/dev":         {App: "shop", Tests: true, Constraints: map[query.Facet]*string{query.FacetEnv: s("local/dev")}},
		"/app/shop?env=*":                   {App: "shop"},
		"/app/shop?branch=":                 {App: "shop", Constraints: map[query.Facet]*string{query.FacetBranch: nil}},
		"/app/shop?env=ci&branch=feature-x": {App: "shop", Constraints: map[query.Facet]*string{query.FacetEnv: s("ci"), query.FacetBranch: s("feature-x")}},
	} {
		u, _ := url.Parse(raw)
		p, err := Parse(u)
		if err != nil {
			t.Fatal(err)
		}
		if got := p.Focus(); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: focus %v, want %v", raw, got, want)
		}
	}
}
