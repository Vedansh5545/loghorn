package favorites

import (
	"strconv"
	"strings"

	"github.com/jimbeveridge/loghorn/internal/query"
	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/severity"
)

// StackHeader matches the first line of a stack trace from Go, Python, Java
// or Node. It is matched on any line of the message, not only the first,
// because a joined trace starts with the log line before the exception (the
// multi-line joining design), so the header is often the second line. Until
// joining lands, a plain-text trace matches on its header line only, and its
// frames are the neighbouring records.
const StackHeader = "(?m)^(panic: |goroutine \\d+ \\[|Traceback \\(most recent call last\\)|Exception in thread |\\tat |    at )"

// Builtin is a favorite that lives in code. A global favorite with the same
// id overrides it until Reset.
type Builtin struct {
	Favorite
	// ShowEmpty lists the built-in even when its count is 0; the others
	// are listed only when they match something in the range.
	ShowEmpty bool
}

// Filter helpers for the table below.
func eq(field, v string) query.Filter {
	return query.Filter{Field: field, Op: "=", Values: []string{v}}
}
func empty(field string) query.Filter { return query.Filter{Field: field, Op: "empty"} }

// present matches when any of the fields is present (not-empty).
func present(fields ...string) query.Filter {
	f := query.Filter{Field: fields[0], Op: "not-empty"}
	for _, a := range fields[1:] {
		f.Or = append(f.Or, query.Filter{Field: a, Op: "not-empty"})
	}
	return f
}

// severe is a log at ERROR or above; failed is a span whose status says so.
func severe() query.Filter {
	return query.Filter{Field: "severity_number", Op: ">=", Values: []string{strconv.Itoa(severity.Error)}}
}
func failed() query.Filter { return eq("status", "error") }

// httpFilters are the HTTP built-ins' filters after span.kind: an HTTP
// method is present, and no gen_ai key is (a gen_ai call over HTTP is Gen AI).
func httpFilters() []query.Filter {
	return []query.Filter{
		present("http.request.method", "http.method"),
		empty("gen_ai.operation.name"),
		empty("gen_ai.system"),
		empty("gen_ai.provider.name"),
	}
}

// pins sets a built-in's pinned columns and turns fill on, so the columns
// after the pinned ones follow the data. With no paths it is fully adaptive.
func (b Builtin) pins(paths ...string) Builtin {
	b.Query.Columns = append([]string(nil), paths...)
	fill := true
	b.Query.Fill = &fill
	return b
}

func builtin(id, name, desc, source string, showEmpty bool, filters ...query.Filter) Builtin {
	return Builtin{
		Favorite: Favorite{
			ID:          id,
			Name:        name,
			Description: desc,
			Query: query.Query{
				Source:  source,
				Range:   query.Range{From: "all", To: "now"},
				Filters: filters,
			},
		},
		ShowEmpty: showEmpty,
	}
}

// everyMode lists a built-in in test mode too; the others are app mode's.
func (b Builtin) everyMode() Builtin {
	b.Modes = []string{ModeApp, ModeTest}
	return b
}

// testOnly lists a built-in in test mode only. A new one changes what
// TestBuiltinModes expects of each mode.
func (b Builtin) testOnly() Builtin {
	b.Modes = []string{ModeTest}
	return b
}

// Builtins returns the built-in favorites in list order. Each call builds a
// fresh copy, so callers may change what they get.
func Builtins() []Builtin {
	otel, log := record.SourceOtel, record.SourceLog
	// Where OTel renamed an attribute both names are pinned: a pinned path
	// no matched record holds is dropped, so the one the data uses shows.
	httpServer := []string{"timestamp", "http.request.method", "http.method", "http.route", "http.response.status_code", "http.status_code", "duration_ms"}
	httpClient := []string{"timestamp", "http.request.method", "http.method", "server.address", "url.full", "http.url", "http.response.status_code", "http.status_code", "duration_ms"}
	dbCols := []string{"timestamp", "db.system.name", "db.system", "db.query.text", "db.statement", "duration_ms"}
	spanErr := []string{"timestamp", "name", "service.name", "exception.type", "status_message"}
	// error.type is OTel's short failure class.
	errCols := []string{"timestamp", "name", "service.name", "error.type", "exception.type", "status_message"}
	logCols := []string{"timestamp", "severity_text", "message"}
	out := []Builtin{
		builtin("all_spans", "All spans", "Every span.", otel, true).
			pins("timestamp", "name", "duration_ms", "service.name").everyMode(),
		builtin("all_logs", "All logs", "Every log record.", log, true).
			pins(logCols...).everyMode(),
	}
	for _, k := range []string{"server", "client", "internal", "producer", "consumer"} {
		up := strings.ToUpper(k)
		out = append(out, builtin("kind_"+k, up, "Spans of kind "+up+".", otel, true, eq("span.kind", k)).pins())
	}
	out = append(out,
		builtin("server_http", "Server · HTTP", "Server spans of HTTP requests.", otel, true,
			append([]query.Filter{eq("span.kind", "server")}, httpFilters()...)...).
			pins(httpServer...),
		builtin("client_db", "Client · DB", "Client spans of database calls.", otel, true,
			eq("span.kind", "client"), present("db.system.name", "db.system")).
			pins(dbCols...),
		builtin("client_http", "Client · HTTP", "Client spans of outgoing HTTP requests.", otel, false,
			append([]query.Filter{eq("span.kind", "client")}, httpFilters()...)...).
			pins(httpClient...),
		builtin("rpc", "RPC", "Spans of RPC calls.", otel, false,
			present("rpc.system.name", "rpc.system")).
			pins(),
		builtin("messaging", "Messaging", "Spans of messaging systems.", otel, false,
			present("messaging.system.name", "messaging.system")).
			pins(),
		// The waterfall colours a span Gen AI when it has any gen_ai.* key.
		// A filter can't say "any key with this prefix", so these three
		// keys stand in for the prefix.
		builtin("gen_ai", "Gen AI", "Spans of generative AI calls.", otel, false,
			present("gen_ai.operation.name", "gen_ai.system", "gen_ai.provider.name")).
			pins(),
		builtin("span_errors", "Errors", "Spans with status error.", otel, true,
			failed()).
			pins(errCols...).everyMode(),
		// Exporters put exception.stacktrace on an exception event (the
		// OTel convention) or straight on the span's attributes.
		builtin("span_stack_dumps", "Stack dumps", "Spans carrying a stack trace, as an attribute or on an exception event.", otel, true,
			func() query.Filter {
				f := present("exception.stacktrace")
				f.Or = append(f.Or, query.Filter{Field: "events", Op: "contains", Values: []string{"exception.stacktrace"}})
				return f
			}()).
			pins(spanErr...).everyMode(),
		builtin("log_errors", "Errors", "Logs at ERROR (severity_number 17) or above.", log, true,
			severe()).
			pins(logCols...).everyMode(),
		builtin("log_stack_dumps", "Stack dumps", "Logs carrying a stack trace.", log, true,
			func() query.Filter {
				f := present("exception.stacktrace", "stack", "stacktrace", "stack_trace", "err.stack", "error.stack")
				f.Or = append(f.Or, query.Filter{Field: "message", Op: "regex", Values: []string{StackHeader}})
				return f
			}()).
			pins(logCols...).everyMode(),
		// The test built-ins read test.case.* where the test framework sets
		// it, and fall back to the span's own name and status, so a test
		// traced without the test semantic conventions still shows.
		builtin("test_failures", "Test failures", "Test spans that failed: a fail result, or status error.", otel, true,
			func() query.Filter {
				f := eq("test.case.result.status", "fail")
				f.Or = append(f.Or, failed())
				return f
			}()).
			pins("timestamp", "test.case.name", "name", "test.suite.name", "status_message", "exception.message", "duration_ms").testOnly(),
		func() Builtin {
			b := builtin("test_slowest", "Slowest tests", "Test spans by name, slowest p95 duration first.", otel, true).pins().testOnly()
			b.Query.View = "table"
			b.Query.GroupBy = []string{"name"}
			b.Query.Aggregates = []query.Aggregate{{Op: "max", Field: "duration_ms"}, {Op: "p95", Field: "duration_ms"}}
			b.Query.Order = &query.Order{Op: "p95", Field: "duration_ms"}
			return b
		}(),
	)
	return out
}

// builtinByID returns the built-in with the given id.
func builtinByID(id string) (Builtin, bool) {
	for _, b := range Builtins() {
		if b.ID == id {
			return b, true
		}
	}
	return Builtin{}, false
}
