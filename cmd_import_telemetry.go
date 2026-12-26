package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jimbeveridge/loghorn/internal/capture"
	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/duckstore"
	"github.com/jimbeveridge/loghorn/internal/ghjob"
	"github.com/jimbeveridge/loghorn/internal/otlp"
	"github.com/jimbeveridge/loghorn/internal/shipper"
	"github.com/jimbeveridge/loghorn/internal/sock"
	"github.com/jimbeveridge/loghorn/internal/store"
	"github.com/jimbeveridge/loghorn/internal/web"
	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	respb "go.opentelemetry.io/proto/otlp/resource/v1"
)

// importIndex is what the import records of a serve say it holds.
type importIndex struct {
	finished, started map[string]bool // artifact IDs
	empty             map[string]bool // those in finished that held no telemetry
	runs              map[string]bool // the loghorn.run.ids in finish records
	local             map[string]bool // those in runs that a folder or file import stored
}

// storedImports reads the import records of the serve at path, in the mode an
// import writes to. An answer that could be cut is an error: a missing ID
// would be stored twice.
func storedImports(path string, tests bool) (importIndex, error) {
	x := importIndex{finished: map[string]bool{}, started: map[string]bool{}, empty: map[string]bool{}, runs: map[string]bool{}, local: map[string]bool{}}
	zero := 0
	body, err := json.Marshal(struct {
		SQL      string `json:"sql"`
		Format   string `json:"format"`
		Limit    int    `json:"limit"`
		MaxCell  *int   `json:"max_cell"`
		MaxBytes *int   `json:"max_bytes"`
		Timeout  int64  `json:"timeout_ms"`
		Tests    bool   `json:"tests"`
	}{store.StoredImportsSQL, "jsonl", web.MaxSQLLimit, &zero, &zero, store.MaxSQLTimeout.Milliseconds(), tests})
	if err != nil {
		return x, err
	}
	client := sock.ClientWait(path, store.MaxSQLTimeout+15*time.Second) // serve answers only once the query ends
	resp, err := client.Post("http://loghorn/api/sql", "application/json", strings.NewReader(string(body)))
	if err != nil {
		return x, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return x, sqlRefusal(resp)
	}
	d := json.NewDecoder(resp.Body)
	for n := 0; ; n++ {
		var row struct{ Kind, ID string }
		if err := d.Decode(&row); err == io.EOF {
			return x, nil
		} else if err != nil {
			return x, err
		}
		if n+1 >= web.MaxSQLLimit {
			return x, fmt.Errorf("serve holds the records of more than %d imports", n)
		}
		switch row.Kind {
		case "finished":
			x.finished[row.ID] = true
		case "empty":
			x.finished[row.ID], x.empty[row.ID] = true, true
		case "started":
			x.started[row.ID] = true
		case "run":
			x.runs[row.ID] = true
		case "local":
			x.runs[row.ID], x.local[row.ID] = true, true
		}
	}
}

// telemetry is one source of telemetry to store.
type telemetry struct {
	src       *capture.Source // nil: nothing was found
	label     string          // "artifact NAME" or the path, cleaned
	app       string
	set, fill []otlp.ResourceAttr // on every resource: replacing what it says, or where absent
	clean     func(string) string
	skip      map[string]bool   // run IDs of captures already stored
	onLog     func(line []byte) // nil, or told each log line sent
	lazy      bool              // send nothing, not even import records, when no record is read
}

// telemetryStored is what sendTelemetry read and stored.
type telemetryStored struct {
	capture.Stats
	FirstID    int64  // 0 when nothing was sent
	Refused    int    // records serve could not store
	Incomplete string // which of the captures stored are not whole, and why; "" for none
}

// sendTelemetry stores one source in the serve at path as one request: a
// start record, its logs and spans, and a finish record, sent last so that it
// means all of it was stored. On an error the counts say what was sent before it.
func sendTelemetry(path string, t telemetry, cfg config.Config) (telemetryStored, error) {
	var out telemetryStored
	var stream *shipper.Stream
	begin := func() error {
		if stream != nil {
			return nil
		}
		var err error
		if stream, err = shipper.Import(path, importHeader(t.app, attrValue(t.fill, otlp.AttrRunID), cfg.Input, nil)); err != nil {
			return err
		}
		return stream.Line(t.importRecord(duckstore.ImportStarted, "importing "+t.label, logspb.SeverityNumber_SEVERITY_NUMBER_INFO))
	}
	if !t.lazy {
		if err := begin(); err != nil {
			return out, err
		}
	}
	if t.src != nil {
		var err error
		out.Stats, err = t.src.Read(capture.Options{Clean: t.clean, Set: t.set, Fill: t.fill, SkipRuns: t.skip}, capture.Sink{
			Log: func(line []byte) error {
				if err := begin(); err != nil {
					return err
				}
				if err := stream.Line(line); err != nil {
					return err
				}
				if t.onLog != nil {
					t.onLog(line)
				}
				return nil
			},
			Span: func(line []byte) error {
				if err := begin(); err != nil {
					return err
				}
				return stream.Span(line)
			},
		})
		if err != nil {
			// No Close: it would report what was sent as a finished import.
			return out, err
		}
	}
	if stream == nil {
		return out, nil
	}
	out.Incomplete = t.incomplete(out.RunIDs)
	if err := stream.Line(t.finishRecord(out)); err != nil {
		return out, err
	}
	res, err := stream.Close()
	out.FirstID, out.Refused = res.FirstID, res.Skipped
	return out, err
}

// finishRecord is the import record that says what of t was stored.
func (t telemetry) finishRecord(s telemetryStored) []byte {
	msg, sev := "imported "+telemetryCounts(t.label, 0, s.Stats, ""), logspb.SeverityNumber_SEVERITY_NUMBER_INFO
	switch {
	case t.src == nil || t.src.Empty():
		msg, sev = "no telemetry in "+t.label, logspb.SeverityNumber_SEVERITY_NUMBER_DEBUG
	case s.Incomplete != "":
		msg, sev = msg+"; "+s.Incomplete, logspb.SeverityNumber_SEVERITY_NUMBER_WARN
	}
	ids := &commonpb.ArrayValue{}
	for _, id := range s.RunIDs {
		ids.Values = append(ids.Values, stringValue(id))
	}
	number := func(key string, n int) *commonpb.KeyValue {
		return &commonpb.KeyValue{Key: key, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: int64(n)}}}
	}
	return t.importRecord(duckstore.ImportFinished, msg, sev,
		&commonpb.KeyValue{Key: duckstore.ImportRunIDs, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_ArrayValue{ArrayValue: ids}}},
		number("loghorn.import.logs", s.Logs),
		number("loghorn.import.spans", s.Spans),
		number("loghorn.import.metrics_skipped", s.Metrics),
		number("loghorn.import.lines_skipped", s.LinesSkipped))
}

// importRecord is one of the importer's own log records, as the receiver
// would map it, with the resource attributes t's records get. It has a
// service.instance.id of its own: a record of t marked as a test makes its
// whole process one, which would hide the import records from storedImports.
func (t telemetry) importRecord(event, msg string, sev logspb.SeverityNumber, attrs ...*commonpb.KeyValue) []byte {
	now := time.Now()
	res := &respb.Resource{}
	for _, a := range t.set {
		res.Attributes = append(res.Attributes, &commonpb.KeyValue{Key: a.Key, Value: stringValue(a.Value)})
	}
	res.Attributes = append(res.Attributes, &commonpb.KeyValue{Key: "service.instance.id",
		Value: stringValue(capture.ImportScope + "/" + attrValue(t.fill, otlp.AttrRunID))})
	req := &collogspb.ExportLogsServiceRequest{ResourceLogs: []*logspb.ResourceLogs{{Resource: res,
		ScopeLogs: []*logspb.ScopeLogs{{Scope: &commonpb.InstrumentationScope{Name: capture.ImportScope},
			LogRecords: []*logspb.LogRecord{{TimeUnixNano: uint64(now.UnixNano()), SeverityNumber: sev, EventName: event,
				Body: stringValue(msg), Attributes: attrs}}}}}}}
	otlp.FillResource(req, t.fill)
	return otlp.MapLogs(req, now)[0]
}

func stringValue(s string) *commonpb.AnyValue {
	return &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: s}}
}

// attrValue is the value of key in attrs, "" when absent.
func attrValue(attrs []otlp.ResourceAttr, key string) string {
	for _, a := range attrs {
		if a.Key == key {
			return a.Value
		}
	}
	return ""
}

// maxIncomplete is how many captures incomplete names.
const maxIncomplete = 3

// incomplete says which of the captures stored are not whole, by their
// summaries. A capture without a summary counts as whole.
func (t telemetry) incomplete(stored []string) string {
	if t.src == nil {
		return ""
	}
	why := map[string]string{}
	for id, m := range t.src.Summaries() {
		if t.clean != nil {
			id = t.clean(id) // as the stored IDs are
		}
		if w := m.Incomplete(); w != "" {
			why[id] = w
		}
	}
	var parts []string
	more := 0
	for _, id := range stored {
		switch {
		case why[id] == "":
		case len(parts) == maxIncomplete:
			more++
		default:
			parts = append(parts, fmt.Sprintf("capture %s is incomplete: %s", ghjob.CleanText(id), why[id]))
		}
	}
	if more > 0 {
		parts = append(parts, fmt.Sprintf("and %d more", more))
	}
	return strings.Join(parts, "; ")
}

// noMetrics is why metric points are skipped.
const noMetrics = " (loghorn stores no metrics)"

// telemetryLine says what of a source was stored; bytes is its unzipped size.
func telemetryLine(label string, bytes int64, s capture.Stats) string {
	return telemetryCounts(label, bytes, s, noMetrics)
}

func telemetryCounts(label string, bytes int64, s capture.Stats, whyMetrics string) string {
	line := label + ": " + count(s.Logs, "log") + ", " + count(s.Spans, "span")
	if bytes > 0 {
		line += " (" + byteSize64(bytes) + ")"
	}
	return line + leftOut(s, whyMetrics)
}

// leftOut is the clauses for what was not stored, each starting with "; ".
func leftOut(s capture.Stats, whyMetrics string) string {
	var b strings.Builder
	if s.Metrics > 0 {
		b.WriteString("; " + count(s.Metrics, "metric point") + " skipped" + whyMetrics)
	}
	if s.LinesSkipped > 0 {
		b.WriteString("; " + count(s.LinesSkipped, "unreadable line") + " skipped")
	}
	if n := len(s.RunsSkipped); n > 0 {
		b.WriteString("; " + count(n, "capture") + " already stored")
	}
	return b.String()
}

// storeDir stores the telemetry in a folder in the serve at path.
func storeDir(o importOpts, path string, sess sock.Session, cfg config.Config, env cliEnv) int {
	src, err := capture.OpenDir(o.src.value)
	if err != nil {
		fmt.Fprintln(env.stderr, "loghorn:", ghjob.CleanText(err.Error()))
		return 1
	}
	defer src.Close()
	if src.Empty() {
		return noTelemetry(o.src.value, env.stderr)
	}
	return storeTelemetry(src, o, path, sess, cfg, env)
}

// noTelemetry says a folder holds no telemetry, which is an error.
func noTelemetry(path string, stderr io.Writer) int {
	fmt.Fprintf(stderr, "loghorn: no telemetry in %s: import looks for OTLP/JSON files, one export request per line, as 'loghorn collect' writes them\n",
		ghjob.CleanText(path))
	return 1
}

// localTelemetry is the telemetry src found in the folder or file o names, for
// a store or a temporary one. Its text and names are cleaned as an artifact's
// are: a folder may be an unpacked artifact.
func localTelemetry(src *capture.Source, o importOpts) telemetry {
	app := importApp(o.app, o.src, "")
	t := telemetry{src: src, label: ghjob.CleanText(o.src.value), app: app, clean: ghjob.CleanText, lazy: true,
		fill: []otlp.ResourceAttr{{Key: otlp.AttrRunID, Value: otlp.NewRunID(time.Now())}, {Key: "service.name", Value: app}}}
	if o.tests {
		t.set = []otlp.ResourceAttr{{Key: "loghorn.test", Value: "true"}}
	}
	return t
}

// storeTelemetry stores the telemetry found in a folder or file in the serve
// at path, but for the captures serve has.
func storeTelemetry(src *capture.Source, o importOpts, path string, sess sock.Session, cfg config.Config, env cliEnv) int {
	index, err := storedImports(path, o.tests)
	if err != nil {
		fmt.Fprintf(env.stderr, "loghorn: can't check which captures are stored (%v); not importing, so as not to store them twice\n", err)
		return 1
	}
	t := localTelemetry(src, o)
	t.skip = index.runs
	s, err := sendTelemetry(path, t, cfg)
	if err != nil {
		fmt.Fprintln(env.stderr, "loghorn:", ghjob.CleanText(err.Error()))
		if s.Logs+s.Spans > 0 || errors.Is(err, shipper.ErrRefused) {
			fmt.Fprintln(env.stderr, "loghorn: what serve already stored is kept; importing again stores it again")
		}
		return 1
	}
	if s.Logs+s.Spans == 0 {
		return nothingStored(t.label, s.Stats, env.stderr)
	}
	mode, url := "as app "+t.app, sess.WebURL()
	if o.tests {
		mode, url = "as test data in app "+t.app, url+"?mode=tests"
	}
	fmt.Fprintf(env.stderr, "loghorn: stored %s and %s from %s %s (import %s)%s; web view at %s\n",
		count(s.Logs, "log"), count(s.Spans, "span"), t.label, mode, attrValue(t.fill, otlp.AttrRunID), leftOut(s.Stats, noMetrics), url)
	if s.Incomplete != "" {
		fmt.Fprintln(env.stderr, "loghorn: warning:", s.Incomplete)
	}
	if s.Refused > 0 {
		fmt.Fprintf(env.stderr, "loghorn: warning: serve could not store %s\n", count(s.Refused, "record"))
	}
	return 0
}

// nothingStored says why a folder or file of telemetry gave no record. It is
// an error unless there was nothing left to store.
func nothingStored(label string, s capture.Stats, stderr io.Writer) int {
	switch n := len(s.RunsSkipped); {
	case n > 0:
		s.RunsSkipped = nil
		fmt.Fprintf(stderr, "loghorn: %s is already stored (%s)%s\n", label, count(n, "capture"), leftOut(s, noMetrics))
		return 0
	case s.Metrics > 0 && s.LinesSkipped == 0:
		fmt.Fprintf(stderr, "loghorn: no logs or spans in %s%s\n", label, leftOut(s, noMetrics))
		return 0
	}
	fmt.Fprintf(stderr, "loghorn: no logs or spans could be read from %s%s. import reads one export request per line, each ending in a newline\n",
		label, leftOut(s, noMetrics))
	return 1
}

// dirApp is a folder's base name, for the app of records that name none; "."
// is the folder it stands for.
func dirApp(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		return ""
	}
	if b := filepath.Base(abs); !slices.Contains([]string{".", string(filepath.Separator)}, b) {
		return b
	}
	return ""
}
