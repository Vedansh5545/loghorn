package favorites

import (
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jimbeveridge/loghorn/internal/adapter"
	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/query"
	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/schema"
)

func TestBuiltinsValidate(t *testing.T) {
	safe := regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	seen := map[string]bool{}
	for _, bi := range Builtins() {
		if !safe.MatchString(bi.ID) {
			t.Errorf("built-in id %q is not SQL-safe", bi.ID)
		}
		if seen[bi.ID] {
			t.Errorf("built-in id %q repeats", bi.ID)
		}
		seen[bi.ID] = true
		if bi.Name == "" || bi.Query.Source == "" {
			t.Errorf("built-in %s: name %q source %q", bi.ID, bi.Name, bi.Query.Source)
		}
		if err := bi.Query.Validate(builtinSchema(bi.Query.Source)); err != nil {
			t.Errorf("built-in %s: %v", bi.ID, err)
		}
	}
	if len(seen) != 19 {
		t.Errorf("%d built-ins; want 19", len(seen))
	}
	// Callers get their own copy.
	Builtins()[2].Query.Filters[0].Values[0] = "changed"
	if Builtins()[2].Query.Filters[0].Values[0] == "changed" {
		t.Error("Builtins shares its filters with callers")
	}

	re := regexp.MustCompile(StackHeader)
	for _, s := range []string{
		"starting worker\npanic: boom",
		"ERROR:root:failed\nTraceback (most recent call last):",
		"x\n\tat com.Foo.bar(Foo.java:1)",
		"Error: x\n    at f (a.js:1:1)",
		"goroutine 7 [running]:",
		"Exception in thread \"main\" java.lang.Error",
	} {
		if !re.MatchString(s) {
			t.Errorf("StackHeader misses %q", s)
		}
	}
	for _, s := range []string{"the panic button pressed", "what a panic", "panic button pressed"} {
		if re.MatchString(s) {
			t.Errorf("StackHeader matches %q", s)
		}
	}
}

// TestBuiltinsRangeAll: every built-in reads from all to now (this-run is
// retired).
func TestBuiltinsRangeAll(t *testing.T) {
	for _, bi := range Builtins() {
		if bi.Query.Range.From != "all" || bi.Query.Range.To != "now" {
			t.Errorf("built-in %s: range %+v; want all to now", bi.ID, bi.Query.Range)
		}
	}
}

func TestBuiltinsDefaultsFirst(t *testing.T) {
	bs := Builtins()
	for i, want := range []struct {
		id, source string
		cols       []string
	}{
		{"all_spans", record.SourceOtel, []string{"timestamp", "name", "duration_ms", "service.name"}},
		{"all_logs", record.SourceLog, []string{"timestamp", "severity_text", "message"}},
	} {
		b := bs[i]
		if b.ID != want.id || b.Query.Source != want.source || len(b.Query.Filters) != 0 || !b.ShowEmpty {
			t.Errorf("Builtins()[%d] = %s %s filters=%d showEmpty=%v", i, b.ID, b.Query.Source, len(b.Query.Filters), b.ShowEmpty)
		}
		if !reflect.DeepEqual(b.Query.Columns, want.cols) {
			t.Errorf("%s columns = %v, want %v", b.ID, b.Query.Columns, want.cols)
		}
	}
}

func TestBuiltinColumns(t *testing.T) {
	httpServer := []string{"timestamp", "http.request.method", "http.method", "http.route", "http.response.status_code", "http.status_code", "duration_ms"}
	httpClient := []string{"timestamp", "http.request.method", "http.method", "server.address", "url.full", "http.url", "http.response.status_code", "http.status_code", "duration_ms"}
	db := []string{"timestamp", "db.system.name", "db.system", "db.query.text", "db.statement", "duration_ms"}
	spanErr := []string{"timestamp", "name", "service.name", "exception.type", "status_message"}
	errCols := []string{"timestamp", "name", "service.name", "error.type", "exception.type", "status_message"}
	logCols := []string{"timestamp", "severity_text", "message"}
	want := map[string][]string{
		"server_http": httpServer, "client_http": httpClient, "client_db": db,
		"span_errors": errCols, "span_stack_dumps": spanErr,
		"log_errors": logCols, "log_stack_dumps": logCols,
		"all_spans": {"timestamp", "name", "duration_ms", "service.name"}, "all_logs": logCols,
		"test_failures": {"timestamp", "test.case.name", "name", "test.suite.name", "status_message", "exception.message", "duration_ms"},
	}
	for _, b := range Builtins() {
		w := want[b.ID] // nil for the fully adaptive ones
		if len(b.Query.Columns) != len(w) || (len(w) > 0 && !reflect.DeepEqual(b.Query.Columns, w)) {
			t.Errorf("%s columns = %v, want %v", b.ID, b.Query.Columns, w)
		}
		if b.Query.Fill == nil || !*b.Query.Fill {
			t.Errorf("%s fill = %v, want true", b.ID, b.Query.Fill)
		}
	}
}

// fixturePaths holds the field paths of a span with every attribute family a
// built-in pins, old and new names both, and of an error log.
func fixturePaths(t *testing.T) (spans, logs map[string]bool) {
	t.Helper()
	// A record holds one name of a renamed pair (db.system and
	// db.system.name even collide as paths), so the paths of a span with the
	// old names and of one with the new names are joined.
	spanLine := func(attrs string) string {
		return `{"trace_id":"0af7651916cd43dd8448eb211c80319c","span_id":"a000000000000001","name":"GET /x","kind":"server",` +
			`"start":"2026-11-17T17:01:08.000Z","end":"2026-11-17T17:01:08.200Z","duration_ms":200,"status":"error","status_message":"boom",` +
			`"service.name":"svc","attributes":{` + attrs + `,"http.route":"/x","server.address":"h","exception.type":"E","error.type":"E","exception.message":"boom","test.case.name":"TestX","test.suite.name":"pkg"},"events":[]}`
	}
	spans = map[string]bool{}
	for _, attrs := range []string{
		`"http.request.method":"GET","http.response.status_code":500,"url.full":"http://h/x","db.system.name":"pg","db.query.text":"select 1"`,
		`"http.method":"GET","http.status_code":500,"http.url":"http://h/x","db.system":"pg","db.statement":"select 1"`,
	} {
		r, ok := record.NormalizeSpan([]byte(spanLine(attrs)))
		if !ok {
			t.Fatal("span fixture is not a span")
		}
		for k := range r.Fields {
			spans[k] = true
		}
	}
	in := config.Default().Input
	lr, ok := record.Normalize(adapter.New(in).ParseLine([]byte(`{"timestamp":"2026-11-17T17:01:08Z","severity":"ERROR","message":"boom"}`)), in)
	if !ok {
		t.Fatal("log fixture does not normalize")
	}
	logs = map[string]bool{}
	for k := range lr.Fields {
		logs[k] = true
	}
	return spans, logs
}

func TestBuiltinPinsAreRealPaths(t *testing.T) {
	spans, logs := fixturePaths(t)
	for _, b := range Builtins() {
		paths := spans
		if b.Query.Source == record.SourceLog {
			paths = logs
		}
		for _, c := range b.Query.Columns {
			if !paths[c] {
				t.Errorf("%s pins %q, which is not a %s field path", b.ID, c, b.Query.Source)
			}
		}
	}
}

func TestBuiltinShownPinsWithinLimit(t *testing.T) {
	// Of each renamed pair a record holds one name, so count one of them.
	alternates := []string{"http.method", "http.status_code", "http.url", "db.system", "db.statement"}
	for _, b := range Builtins() {
		n := 0
		for _, c := range b.Query.Columns {
			alt := false
			for _, a := range alternates {
				alt = alt || c == a
			}
			if !alt {
				n++
			}
		}
		if n > schema.MaxColumns {
			t.Errorf("%s shows %d pinned columns, limit %d: %s", b.ID, n, schema.MaxColumns, strings.Join(b.Query.Columns, ", "))
		}
	}
}

// TestBuiltinPinsDropWhenAbsent: a built-in's pin that not every record holds
// must be left out when absent, or both names of a renamed attribute show.
func TestBuiltinPinsDropWhenAbsent(t *testing.T) {
	basic := map[string]bool{"timestamp": true, "name": true, "duration_ms": true, "severity_text": true, "message": true}
	for _, b := range Builtins() {
		for _, c := range b.Query.Columns {
			if !basic[c] && !query.DroppedWhenAbsent(c) {
				t.Errorf("%s pins %s: add it to query's droppedWhenAbsent", b.ID, c)
			}
		}
	}
}

// TestBuiltinModes: test mode lists only the built-ins that make sense for
// test data; an override of a built-in applies in every mode.
func TestBuiltinModes(t *testing.T) {
	b := newBook(t)
	builtins := func(mode string) map[string]Listed {
		t.Helper()
		ls, err := b.List("shop", mode)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]Listed{}
		for _, l := range ls {
			if l.Builtin {
				out[l.ID] = l
			}
		}
		return out
	}
	want := []string{"all_logs", "all_spans", "log_errors", "log_stack_dumps", "span_errors", "span_stack_dumps", "test_failures", "test_slowest"}
	var got []string
	for id := range builtins(ModeTest) {
		got = append(got, id)
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("test mode built-ins = %v, want %v", got, want)
	}
	if n := len(builtins(ModeApp)); n != len(Builtins())-2 {
		t.Errorf("app mode lists %d built-ins, want %d", n, len(Builtins())-2)
	}

	// An edited built-in keeps its modes, and hiding it hides it in both.
	if _, err := b.Update("shop", ScopeGlobal, "span_errors", ScopeGlobal, fav("My errors")); err != nil {
		t.Fatal(err)
	}
	hidden := true
	if _, err := b.Mark("shop", ScopeGlobal, "span_errors", nil, &hidden); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{ModeApp, ModeTest} {
		l, ok := builtins(mode)["span_errors"]
		if !ok || !l.Hidden || l.Name != "My errors" {
			t.Errorf("%s mode: span_errors = %+v (listed %v)", mode, l, ok)
		}
	}
}

// TestTestBuiltins: the test built-ins validate, are listed in test mode
// only, and say what the spec asks of them.
func TestTestBuiltins(t *testing.T) {
	for _, id := range []string{"test_failures", "test_slowest"} {
		b, ok := builtinByID(id)
		if !ok {
			t.Fatalf("no built-in %s", id)
		}
		if err := b.Query.Validate(builtinSchema(b.Query.Source)); err != nil {
			t.Errorf("%s: %v", id, err)
		}
		if !slices.Equal(b.Modes, []string{ModeTest}) || !b.ShowEmpty || b.Query.Source != record.SourceOtel {
			t.Errorf("%s: modes %v showEmpty %v source %s", id, b.Modes, b.ShowEmpty, b.Query.Source)
		}
	}
	f, _ := builtinByID("test_failures")
	if fl := f.Query.Filters; len(fl) != 1 || fl[0].Field != "test.case.result.status" || fl[0].Op != "=" ||
		len(fl[0].Or) != 1 || fl[0].Or[0].Field != "status" {
		t.Errorf("test_failures filters = %+v", fl)
	}
	s, _ := builtinByID("test_slowest")
	q := s.Query
	if q.View != "table" || !slices.Equal(q.GroupBy, []string{"name"}) || len(q.Aggregates) != 2 ||
		q.Order == nil || q.Order.Op != "p95" || q.Order.Field != "duration_ms" || q.Order.Asc {
		t.Errorf("test_slowest query = %+v", q)
	}
	b := newBook(t)
	ls, err := b.List("shop", ModeApp)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range ls {
		if strings.HasPrefix(l.ID, "test_") {
			t.Errorf("app mode lists %s", l.ID)
		}
	}
}

// builtinSchema is the schema a built-in validates against: duration_ms is
// a number on every span store (the spans model's fixed column).
func builtinSchema(source string) schema.Schema {
	return schema.Schema{Source: source, Fields: []schema.Field{{Path: "duration_ms", Type: schema.TFloat}}}
}
