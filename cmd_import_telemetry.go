package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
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
	// at is, for each run ID in local, the first and last seq of the imports
	// that stored it.
	at map[string][][2]int64
}

// storedCaptures is what a serve holds of earlier imports. An import record is
// in the mode the import was given, but serve decides the mode of each record:
// a capture whose records mark a test is test data without -tests, or part of
// it is. So neither mode's import records alone say what a mode holds.
type storedCaptures struct {
	path      string
	app, test importIndex
}

// readCaptures reads the import records of the serve at path, in both modes.
func readCaptures(path string) (c storedCaptures, err error) {
	c.path = path
	if c.test, err = storedImports(path, true); err == nil {
		c.app, err = storedImports(path, false)
	}
	return c, err
}

// addSelfMarked adds to c.test the captures that an app-mode import stored
// and that test data holds records of.
func (c *storedCaptures) addSelfMarked() error {
	held, err := c.held(true, slices.Collect(maps.Keys(c.app.at)))
	for id := range held {
		c.test.runs[id] = true
	}
	return err
}

// addAllTests adds to c.test the captures that an app-mode import stored and
// that test data alone holds. An artifact skips no others: one that app data
// holds a part of would keep that part of the run out of test data.
func (c *storedCaptures) addAllTests() error {
	held, err := c.held(true, slices.Collect(maps.Keys(c.app.at)))
	if err != nil {
		return err
	}
	inApp, err := c.held(false, slices.Collect(maps.Keys(held)))
	for id := range held {
		if !inApp[id] {
			c.test.runs[id], c.test.local[id] = true, true
		}
	}
	return err
}

// held is which of the captures ids the app-mode imports stored records of in
// a mode.
func (c *storedCaptures) held(tests bool, ids []string) (map[string]bool, error) {
	var at [][2]int64
	want := map[string]bool{}
	for _, id := range ids {
		want[id] = true
		at = append(at, c.app.at[id]...)
	}
	slices.SortFunc(at, func(a, b [2]int64) int { return cmp.Compare(a[0], b[0]) })
	at = slices.Compact(at) // one import may hold many captures
	out := map[string]bool{}
	for chunk := range slices.Chunk(at, heldChunk) {
		err := importSQL(c.path, store.HeldRunsSQL(chunk), tests, func(d *json.Decoder) error {
			var row struct{ ID string }
			if err := d.Decode(&row); err != nil {
				return err
			}
			if want[row.ID] {
				out[row.ID] = true
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// heldChunk is how many earlier imports one query looks into.
const heldChunk = 200

// modes says which modes hold records of any of the captures ids, all stored,
// and how many of them neither holds any more.
func (c *storedCaptures) modes(ids []string) (app, tests bool, gone int, err error) {
	inApp, err := c.held(false, ids)
	if err != nil {
		return false, false, 0, err
	}
	inTests, err := c.held(true, ids)
	if err != nil {
		return false, false, 0, err
	}
	for _, id := range ids {
		a, t := inApp[id], inTests[id] || c.test.runs[id]
		app, tests = app || a, tests || t
		if !a && !t {
			gone++
		}
	}
	return app, tests, gone, nil
}

// storedImports reads the import records of the serve at path in one mode.
func storedImports(path string, tests bool) (importIndex, error) {
	x := importIndex{finished: map[string]bool{}, started: map[string]bool{}, empty: map[string]bool{}, runs: map[string]bool{}, local: map[string]bool{}, at: map[string][][2]int64{}}
	err := importSQL(path, store.StoredImportsSQL, tests, func(d *json.Decoder) error {
		var row struct {
			Kind, ID    string
			First, Last int64
		}
		if err := d.Decode(&row); err != nil {
			return err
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
			x.at[row.ID] = append(x.at[row.ID], [2]int64{row.First, row.Last})
		}
		return nil
	})
	return x, err
}

// importSQL runs sql over one mode of the serve at path, and calls row to
// decode each row of the answer, until it returns io.EOF. An answer that could
// be cut is an error: a missing ID would be stored twice.
func importSQL(path, sql string, tests bool, row func(*json.Decoder) error) error {
	zero := 0
	body, err := json.Marshal(struct {
		SQL      string `json:"sql"`
		Format   string `json:"format"`
		Limit    int    `json:"limit"`
		MaxCell  *int   `json:"max_cell"`
		MaxBytes *int   `json:"max_bytes"`
		Timeout  int64  `json:"timeout_ms"`
		Tests    bool   `json:"tests"`
	}{sql, "jsonl", web.MaxSQLLimit, &zero, &zero, store.MaxSQLTimeout.Milliseconds(), tests})
	if err != nil {
		return err
	}
	client := sock.ClientWait(path, store.MaxSQLTimeout+15*time.Second) // serve answers only once the query ends
	resp, err := client.Post("http://loghorn/api/sql", "application/json", strings.NewReader(string(body)))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return sqlRefusal(resp)
	}
	d := json.NewDecoder(resp.Body)
	for n := 0; ; n++ {
		if err := row(d); err == io.EOF {
			return nil
		} else if err != nil {
			return err
		}
		if n+1 >= web.MaxSQLLimit {
			return fmt.Errorf("serve holds the records of more than %d imports", n)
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
	FirstID    int64          // 0 when nothing was sent
	Refused    int            // records serve could not store
	App, Tests sock.ModeCount // what serve holds of it in each mode, import records included
	Uncounted  bool           // App and Tests are not known
	Incomplete string         // which of the captures stored are not whole, and why; "" for none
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
	out.App, out.Tests, out.Uncounted = res.App, res.Tests, res.Uncounted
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
// at path, but for the captures serve has. With -tests those are the ones test
// data holds, even in part. Without it they are the ones either mode holds:
// serve would store a second copy of a test process's records as test data.
func storeTelemetry(src *capture.Source, o importOpts, path string, sess sock.Session, cfg config.Config, env cliEnv) int {
	have, err := readCaptures(path)
	if err == nil && o.tests {
		err = have.addSelfMarked()
	}
	if err != nil {
		fmt.Fprintf(env.stderr, "loghorn: can't check which captures are stored (%v); not importing, so as not to store them twice\n", err)
		return 1
	}
	t := localTelemetry(src, o)
	t.skip = maps.Clone(have.test.runs)
	if !o.tests {
		maps.Copy(t.skip, have.app.runs)
	}
	s, err := sendTelemetry(path, t, cfg)
	if err != nil {
		fmt.Fprintln(env.stderr, "loghorn:", ghjob.CleanText(err.Error()))
		if s.Logs+s.Spans > 0 || errors.Is(err, shipper.ErrRefused) {
			fmt.Fprintln(env.stderr, "loghorn: what serve already stored is kept; importing again stores it again")
		}
		return 1
	}
	if s.Logs+s.Spans == 0 {
		mode, see := "", ""
		if len(s.RunsSkipped) > 0 {
			// Where they are is a help, so failing to learn it is no error.
			if app, tests, gone, err := have.modes(s.RunsSkipped); err == nil {
				mode, see = heldIn(app, tests, sess.WebURL())
				if gone > 0 {
					// The archive's size limit deletes test data first.
					lost := "; the records of " + count(gone, "capture") + " have since been deleted"
					if !app { // else -tests would also store the app data a second time
						lost += ", and 'loghorn import -tests' stores them again"
					}
					see = lost + see
				}
			}
		}
		return nothingStored(t.label, mode, see, s.Stats, env.stderr)
	}
	if !o.tests {
		s.App.Records = max(s.App.Records-2, 0) // the import records
	}
	fmt.Fprint(env.stderr, storedLines(count(s.Logs, "log")+" and "+count(s.Spans, "span")+" from "+t.label, t.app,
		"(import "+attrValue(t.fill, otlp.AttrRunID)+")"+leftOut(s.Stats, noMetrics), "log", s.App, s.Tests, o.tests, sess.WebURL()))
	if s.Uncounted && !o.tests {
		fmt.Fprint(env.stderr, uncounted)
	}
	if s.Incomplete != "" {
		fmt.Fprintln(env.stderr, "loghorn: warning:", s.Incomplete)
	}
	if s.Refused > 0 {
		fmt.Fprintf(env.stderr, "loghorn: warning: serve could not store %s\n", count(s.Refused, "record"))
	}
	return 0
}

// nothingStored says why a folder or file of telemetry gave no record. mode
// and see are heldIn's, or "". It is an error unless there was nothing left to
// store.
func nothingStored(label, mode, see string, s capture.Stats, stderr io.Writer) int {
	switch n := len(s.RunsSkipped); {
	case n > 0:
		s.RunsSkipped = nil
		fmt.Fprintf(stderr, "loghorn: %s is already stored%s (%s)%s%s\n", label, mode, count(n, "capture"), leftOut(s, noMetrics), see)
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
