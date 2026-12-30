package record

import (
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
)

// NestedPrefix is put before the path of a value that lost a key collision to
// a literal dotted key: {"http":{"route":"a"},"http.route":"b"} keeps b at
// http.route and a at _nested.http.route.
const NestedPrefix = "_nested."

// PromotedColumns are the OTel attributes the store keeps as columns of their
// own, named exactly as the attribute.
var PromotedColumns = []string{
	"service.name", "service.namespace", "service.instance.id",
	"deployment.environment.name", "process.pid", "otel.scope.name", "span.kind",
	AttrRepo, AttrBranch,
}

// Promoted holds a record's values for PromotedColumns. A string is empty when
// the record has none; ProcessPID is nil.
type Promoted struct {
	ServiceName               string
	ServiceNamespace          string
	ServiceInstanceID         string
	DeploymentEnvironmentName string
	OtelScopeName             string
	SpanKind                  string
	ProcessPID                *int64
	// VCSRepositoryURLFull and VCSRefHeadName are Identity's value: resource
	// first, strings only, "" when missing.
	VCSRepositoryURLFull string
	VCSRefHeadName       string
}

// PromotedOf extracts r's promoted values. For each OTel key the resource
// attribute (otel.resource.<key>) wins over a record field of the same name.
// SpanKind is the lower-cased kind of an otel-source record only: a log's own
// "kind" field is not a span kind. ProcessPID is set only from an integer
// json.Number. The vcs.repository.url.full and vcs.ref.head.name columns hold
// Identity's value (resource first, strings only). Only these are columns of
// records: host.name, the other vcs.* and loghorn.run.id live in the
// attributes JSON alone, so SQL that needs them reads JSON (resource first),
// as the index rebuild does.
func PromotedOf(r Record) Promoted {
	str := func(k string) string {
		for _, p := range []string{"otel.resource." + k, k} {
			if s, _ := r.Fields[p].(string); s != "" {
				return s
			}
		}
		return ""
	}
	p := Promoted{
		ServiceName:               str("service.name"),
		ServiceNamespace:          str("service.namespace"),
		ServiceInstanceID:         str("service.instance.id"),
		DeploymentEnvironmentName: str("deployment.environment.name"),
		VCSRepositoryURLFull:      str(AttrRepo),
		VCSRefHeadName:            str(AttrBranch),
	}
	p.OtelScopeName, _ = r.Fields["otel.scope.name"].(string)
	if r.SourceOrLog() == SourceOtel {
		if k, _ := r.Fields["kind"].(string); k != "" {
			p.SpanKind = strings.ToLower(k)
		}
	}
	for _, k := range []string{"otel.resource.process.pid", "process.pid"} {
		if n, ok := r.Fields[k].(json.Number); ok {
			if v, err := strconv.ParseInt(string(n), 10, 64); err == nil {
				p.ProcessPID = &v
				break
			}
		}
	}
	return p
}

// pathWriter writes flattened paths into fields. literal marks the paths whose
// value came through a key spelled with dots. A literal dotted key beats a
// nested expansion of the same path, whatever order they arrive in; the loser
// moves to NestedPrefix+path, and equal values keep one copy. protected paths
// (set by promotion) never lose their value: a newcomer goes to _nested.
type pathWriter struct {
	fields    map[string]any
	literal   map[string]bool
	protected map[string]bool
	parents   map[string]bool // when not nil, gets the ancestors of every path (addParents)
	prefixes  *prefixBudget
	losers    map[string]int // the next number freeNested tries for a path
}

func newPathWriter(fields map[string]any, b *prefixBudget) *pathWriter {
	return &pathWriter{fields: fields, literal: map[string]bool{}, prefixes: b}
}

// flatten writes v at path, recursing into maps; arrays stay whole and an empty
// map is kept as a nil leaf, and one the budget can't afford whole. lit says the
// path so far went through a dotted key.
func (w *pathWriter) flatten(path string, v any, lit bool) {
	m, ok := v.(map[string]any)
	if !ok {
		w.put(path, v, lit)
		return
	}
	if len(m) == 0 {
		w.put(path, nil, lit)
		return
	}
	if !w.prefixes.afford(path, len(m)) {
		w.put(path, v, lit)
		return
	}
	for _, k := range sortedKeys(m) {
		w.flatten(path+"."+k, m[k], lit || strings.Contains(k, "."))
	}
}

func (w *pathWriter) put(path string, v any, lit bool) {
	old, exists := w.fields[path]
	if !exists {
		w.add(path, v)
		w.literal[path] = lit
		return
	}
	if reflect.DeepEqual(old, v) {
		w.literal[path] = w.literal[path] || lit
		return
	}
	if lit && !w.literal[path] && !w.protected[path] {
		w.add(w.freeNested(path), old)
		w.fields[path], w.literal[path] = v, true
		return
	}
	w.add(w.freeNested(path), v)
}

// add writes a path that is not a field yet.
func (w *pathWriter) add(path string, v any) {
	w.fields[path] = v
	if w.parents != nil {
		addParents(w.parents, path)
	}
}

// freeNested returns a free name for a value that lost path, so no value is
// ever dropped: NestedPrefix+path, or that with the prefix twice or three
// times, then _nested.4.path and on. Not the prefix alone: a path of n
// segments can be written in 2^(n-1) ways, and its losers' names would grow
// with their number.
func (w *pathWriter) freeNested(path string) string {
	np := path
	for range 3 {
		np = NestedPrefix + np
		if _, taken := w.fields[np]; !taken {
			return np
		}
	}
	if w.losers == nil {
		w.losers = map[string]int{}
	}
	for n := max(w.losers[path], 4); ; n++ {
		np = NestedPrefix + strconv.Itoa(n) + "." + path
		if _, taken := w.fields[np]; !taken {
			w.losers[path] = n + 1
			return np
		}
	}
}
