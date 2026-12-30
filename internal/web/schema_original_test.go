package web

import (
	"net/http"
	"slices"
	"testing"

	"github.com/jimbeveridge/loghorn/internal/schema"
)

func TestSchemaOriginal(t *testing.T) {
	type resp struct{ Schema schema.Schema }
	get := func(t *testing.T, f *fixture, query string) (schema.Schema, *schema.Field) {
		t.Helper()
		var got resp
		f.getJSON(t, "/api/schema?"+query, &got)
		if !slices.IsSortedFunc(got.Schema.Fields, func(a, b schema.Field) int {
			if a.Path < b.Path {
				return -1
			}
			return 1
		}) {
			t.Errorf("%s: fields not sorted by path", query)
		}
		if slices.Contains(got.Schema.Columns, schema.OriginalPath) {
			t.Errorf("%s: an automatic column: %v", query, got.Schema.Columns)
		}
		for i, fl := range got.Schema.Fields {
			if fl.Path == schema.OriginalPath {
				return got.Schema, &got.Schema.Fields[i]
			}
		}
		return got.Schema, nil
	}
	want := func(t *testing.T, f *fixture, query, label string) {
		t.Helper()
		_, fl := get(t, f, query)
		if fl == nil || fl.Label != label || fl.Type != schema.TString || fl.Unit != "" {
			t.Errorf("%s: field = %+v, want label %q type string", query, fl, label)
		}
	}
	put := func(t *testing.T, f *fixture, body string) {
		t.Helper()
		code, b := f.do(t, http.MethodPut, "/api/schema?source=log&app=default", body, "")
		if code != 200 {
			t.Fatalf("PUT = %d %s", code, b)
		}
	}

	f := newFixture(t, pino)
	want(t, f, "source=log", schema.OriginalLabel)
	if _, fl := get(t, f, "source=log"); fl == nil || fl.Visualizer != schema.DefaultVisualizer("message", schema.TString) {
		t.Errorf("visualizer = %+v, want message's", fl)
	}
	want(t, f, "source=log&app=*", schema.OriginalLabel)
	want(t, newFixture(t), "source=log", schema.OriginalLabel)
	if _, fl := get(t, f, "source=otel"); fl != nil {
		t.Errorf("spans list %+v", fl)
	}

	put(t, f, `{"fields":[{"path":"log.record.original","width":200}]}`)
	want(t, f, "source=log&app=default", schema.OriginalLabel)
	put(t, f, `{"fields":[{"path":"log.record.original","type":"duration","unit":"ms"}]}`)
	want(t, f, "source=log&app=default", schema.OriginalLabel)
	put(t, f, `{"fields":[{"path":"log.record.original","type":"int"}]}`)
	want(t, f, "source=log&app=default", schema.OriginalLabel)
	put(t, f, `{"fields":[{"path":"log.record.original","label":"line"}]}`)
	want(t, f, "source=log&app=default", "line")
}
