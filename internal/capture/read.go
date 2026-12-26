package capture

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jimbeveridge/loghorn/internal/otlp"
	"github.com/jimbeveridge/loghorn/internal/record"
	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	colmetricspb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	respb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// ImportScope names the scope of the records an import writes about itself.
// Read drops any that a source holds.
const ImportScope = "loghorn.import"

const maxRuns = 1000 // run IDs listed in Stats

// Resources and scopes may be repeated in the records of one source up to
// copyBase bytes, plus copyRatio for each byte of its lines.
const copyRatio = 16

var copyBase int64 = 256 << 20

// maxLine is the longest line read, without its newline.
var maxLine = 128 << 20

// A decoded line takes memory for each value in it, however short: an empty
// log record is 3 bytes of a line and about 400 once decoded. So a line may
// hold maxObjects objects, and maxValues lists and further values in them,
// which bounds it near 2.5 GB, measured with records of a few short fields
// each. All are counted by their punctuation, also where a string holds it,
// and are far more than the receiver's 16 MiB requests need. Lists count by
// themselves: nested ones need no comma.
const (
	maxObjects = 2_000_000
	maxValues  = 8_000_000
)

// tooMany says whether a line holds more than maxObjects or maxValues.
func tooMany(b []byte) bool {
	return bytes.Count(b, []byte("{")) > maxObjects || bytes.Count(b, []byte(","))+bytes.Count(b, []byte("[")) > maxValues
}

// Options says what Read changes and leaves out.
type Options struct {
	Clean    func(string) string // applied to each line of every text and key; nil leaves them alone
	Set      []otlp.ResourceAttr // resource attributes that replace what the file says
	Fill     []otlp.ResourceAttr // resource attributes added where absent
	SkipRuns map[string]bool     // the loghorn.run.ids to leave out
	Now      func() time.Time    // the time of a record that has none; nil is time.Now
}

// Sink takes each record as a line, as otlp.MapLogs and otlp.MapSpans make it.
type Sink struct{ Log, Span func(line []byte) error }

// Stats is what Read found.
type Stats struct {
	Logs, Spans  int      // given to the sink
	Metrics      int      // data points, which are not stored
	LinesSkipped int      // lines too long, not decodable, holding or unpacking to too much, and forged import records
	RunIDs       []string // of the records given to the sink; sorted, at most 1,000
	RunsSkipped  []string // those in SkipRuns; sorted, at most 1,000
}

// Read gives every log record and span of the source to the sink. What is
// wrong with a file's content is counted, not an error: an error is the
// sink's or the disk's, and the Stats then say what was read before it.
func (s *Source) Read(o Options, k Sink) (Stats, error) {
	if o.Now == nil {
		o.Now = time.Now
	}
	r := reader{Options: o, sink: k, copyLeft: copyBase, runs: map[string]bool{}, skipped: map[string]bool{}}
	var err error
	for _, f := range s.files {
		if err = r.file(f); err != nil {
			break
		}
	}
	r.stats.RunIDs = slices.Sorted(maps.Keys(r.runs))
	r.stats.RunsSkipped = slices.Sorted(maps.Keys(r.skipped))
	return r.stats, err
}

type reader struct {
	Options
	sink          Sink
	stats         Stats
	copyLeft      int64 // see copyBase
	runs, skipped map[string]bool
}

// file reads one file, up to its stated size. A last line without a newline
// was cut off when its writer was killed, and is ignored.
func (r *reader) file(f file) error {
	rc, err := f.open()
	if err != nil {
		return r.badFile(f, err)
	}
	defer rc.Close()
	stated := &io.LimitedReader{R: rc, N: f.size}
	in := bufio.NewReaderSize(stated, 64<<10)
	var line []byte
	long := false // the line is over maxLine: counted, and not kept
	for {
		part, err := in.ReadSlice('\n')
		text := bytes.TrimSuffix(part, []byte("\n"))
		if !long && len(line)+len(text) > maxLine {
			long, line = true, nil
			r.stats.LinesSkipped++
		}
		if !long {
			line = append(line, text...)
		}
		switch {
		case err == nil:
			if !long {
				if err := r.line(line); err != nil {
					return err
				}
			}
			long, line = false, line[:0]
			continue
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case err == io.EOF && stated.N == 0:
			// Is that all? A zip entry's checksum is compared here too.
			if _, err = io.ReadFull(rc, make([]byte, 1)); err == nil {
				err = errors.New("holds more than it states")
			}
		}
		if err == io.EOF || long && !isDisk(err) {
			return nil
		}
		return r.badFile(f, err)
	}
}

// badFile takes an error that ends a file: the disk's is returned, and one in
// the file's content counts as a skipped line.
func (r *reader) badFile(f file, err error) error {
	if isDisk(err) {
		return fmt.Errorf("%q: %w", f.name, err)
	}
	r.stats.LinesSkipped++
	return nil
}

func isDisk(err error) bool {
	var disk *fs.PathError
	return errors.As(err, &disk)
}

// line reads one export request. The order matters: a name is compared only
// after it was cleaned, and what the importer sets goes on last.
func (r *reader) line(b []byte) error {
	if b = bytes.TrimSpace(b); len(b) == 0 {
		return nil
	}
	r.copyLeft += copyRatio * int64(len(b))
	var req proto.Message
	switch requestKey(b) {
	case "resourceLogs":
		req = &collogspb.ExportLogsServiceRequest{}
	case "resourceSpans":
		req = &coltracepb.ExportTraceServiceRequest{}
	case "resourceMetrics":
		req = &colmetricspb.ExportMetricsServiceRequest{}
	}
	// UnmarshalJSON ignores what follows the request; Valid doesn't.
	if req == nil || tooMany(b) || !json.Valid(b) || otlp.UnmarshalJSON(b, req) != nil {
		r.stats.LinesSkipped++
		return nil
	}
	if r.Clean != nil {
		cleanStrings(req.ProtoReflect(), r.Clean)
	}
	switch q := req.(type) {
	case *collogspb.ExportLogsServiceRequest:
		return r.logs(q)
	case *coltracepb.ExportTraceServiceRequest:
		return r.spans(q)
	case *colmetricspb.ExportMetricsServiceRequest:
		q.ResourceMetrics = slices.DeleteFunc(q.ResourceMetrics, func(rm *metricspb.ResourceMetrics) bool {
			return r.skipRun(rm.Resource)
		})
		r.stats.Metrics += otlp.CountRecords(q)
	}
	return nil
}

func (r *reader) logs(q *collogspb.ExportLogsServiceRequest) error {
	q.ResourceLogs = slices.DeleteFunc(q.ResourceLogs, func(rl *logspb.ResourceLogs) bool {
		rl.ScopeLogs = slices.DeleteFunc(rl.ScopeLogs, func(sl *logspb.ScopeLogs) bool {
			return r.forgedScope(sl.Scope, len(sl.LogRecords))
		})
		return r.skipRun(rl.Resource)
	})
	for _, rl := range q.ResourceLogs {
		rl.Resource = setAttrs(rl.Resource, r.Set)
	}
	otlp.FillResource(q, r.Fill)
	copied := int64(0)
	for _, rl := range q.ResourceLogs {
		for _, sl := range rl.ScopeLogs {
			copied += copies(rl.Resource, sl.Scope, len(sl.LogRecords))
		}
	}
	if !r.afford(copied) {
		return nil
	}
	now := r.Now()
	for _, rl := range q.ResourceLogs {
		id := runID(rl.Resource)
		for _, sl := range rl.ScopeLogs {
			for i := range sl.LogRecords {
				one := &collogspb.ExportLogsServiceRequest{ResourceLogs: []*logspb.ResourceLogs{{Resource: rl.Resource,
					ScopeLogs: []*logspb.ScopeLogs{{Scope: sl.Scope, LogRecords: sl.LogRecords[i : i+1]}}}}}
				if err := r.send(otlp.MapLogs(one, now), r.sink.Log, &r.stats.Logs, id); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (r *reader) spans(q *coltracepb.ExportTraceServiceRequest) error {
	q.ResourceSpans = slices.DeleteFunc(q.ResourceSpans, func(rs *tracepb.ResourceSpans) bool {
		rs.ScopeSpans = slices.DeleteFunc(rs.ScopeSpans, func(ss *tracepb.ScopeSpans) bool {
			return r.forgedScope(ss.Scope, len(ss.Spans))
		})
		return r.skipRun(rs.Resource)
	})
	for _, rs := range q.ResourceSpans {
		rs.Resource = setAttrs(rs.Resource, r.Set)
	}
	otlp.FillResource(q, r.Fill)
	copied := int64(0)
	for _, rs := range q.ResourceSpans {
		for _, ss := range rs.ScopeSpans {
			copied += copies(rs.Resource, ss.Scope, len(ss.Spans))
		}
	}
	if !r.afford(copied) {
		return nil
	}
	for _, rs := range q.ResourceSpans {
		id := runID(rs.Resource)
		for _, ss := range rs.ScopeSpans {
			for i := range ss.Spans {
				one := &coltracepb.ExportTraceServiceRequest{ResourceSpans: []*tracepb.ResourceSpans{{Resource: rs.Resource,
					ScopeSpans: []*tracepb.ScopeSpans{{Scope: ss.Scope, Spans: ss.Spans[i : i+1]}}}}}
				if err := r.send(otlp.MapSpans(one), r.sink.Span, &r.stats.Spans, id); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// copies is the size of what n records of one scope repeat: each is stored
// with its resource and scope.
func copies(res *respb.Resource, scope *commonpb.InstrumentationScope, n int) int64 {
	return int64(n) * int64(proto.Size(res)+proto.Size(scope))
}

// afford takes a request's copies out of what the source may still use, or
// counts the request as skipped. Without a limit, a file of 1 MB could hold
// one large resource and 100,000 empty records: 100 GB when stored.
func (r *reader) afford(copied int64) bool {
	if copied > r.copyLeft {
		r.stats.LinesSkipped++
		return false
	}
	r.copyLeft -= copied
	return true
}

// send gives one record's line to one of the sink's functions, and notes its
// run. Records go one at a time, because a request's lines together can be
// far larger than the request.
func (r *reader) send(lines [][]byte, sink func([]byte) error, n *int, run string) error {
	for _, l := range lines {
		if forgedLine(l) {
			r.stats.LinesSkipped++
			continue
		}
		if err := sink(l); err != nil {
			return err
		}
		*n++
		note(r.runs, run)
	}
	return nil
}

// forgedScope says whether a scope of n records claims to be an import's own,
// and counts them.
func (r *reader) forgedScope(scope *commonpb.InstrumentationScope, n int) bool {
	if scope.GetName() != ImportScope {
		return false
	}
	r.stats.LinesSkipped += n
	return true
}

// forgedLine says whether a line would be stored with ImportScope though its
// scope has no name: a span's attribute may be called otel.scope.name, and a
// log record of a span's shape is stored as a span. Other log records can't
// set that field (isReserved in package otlp).
func forgedLine(line []byte) bool {
	if !bytes.Contains(line, []byte(`"`+ImportScope+`"`)) {
		return false
	}
	rec, ok := record.NormalizeSpan(line)
	return ok && rec.Fields["otel.scope.name"] == ImportScope
}

func (r *reader) skipRun(res *respb.Resource) bool {
	id := runID(res)
	if !r.SkipRuns[id] {
		return false
	}
	note(r.skipped, id)
	return true
}

// runID is a resource's loghorn.run.id. Of two, the last is the one stored.
func runID(res *respb.Resource) string {
	id := ""
	for _, kv := range res.GetAttributes() {
		if kv.GetKey() == otlp.AttrRunID {
			id = kv.GetValue().GetStringValue()
		}
	}
	return id
}

// note adds a run ID to a set that is kept in memory, so both are bounded.
func note(ids map[string]bool, id string) {
	if id != "" && len(id) <= maxRunID && len(ids) < maxRuns {
		ids[id] = true
	}
}

// setAttrs replaces attributes of a resource, creating a missing one. It also
// removes a key that is a dotted parent of a new one: a map there would be
// stored under the same name.
func setAttrs(res *respb.Resource, attrs []otlp.ResourceAttr) *respb.Resource {
	if len(attrs) == 0 {
		return res
	}
	if res == nil {
		res = &respb.Resource{}
	}
	for _, a := range attrs {
		res.Attributes = slices.DeleteFunc(res.Attributes, func(kv *commonpb.KeyValue) bool {
			return kv.GetKey() == a.Key || strings.HasPrefix(a.Key, kv.GetKey()+".")
		})
		res.Attributes = append(res.Attributes, &commonpb.KeyValue{Key: a.Key,
			Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: a.Value}}})
	}
	return res
}

// cleanStrings applies clean to every string in m, line by line, so that a
// stack trace keeps its line breaks. Bytes are left alone.
func cleanStrings(m protoreflect.Message, clean func(string) string) {
	text := func(v protoreflect.Value) protoreflect.Value {
		lines := strings.Split(v.String(), "\n")
		for i, l := range lines {
			lines[i] = clean(l)
		}
		return protoreflect.ValueOfString(strings.Join(lines, "\n"))
	}
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		isString, isMessage := fd.Kind() == protoreflect.StringKind, fd.Message() != nil
		switch {
		case fd.IsList():
			for i, l := 0, v.List(); i < l.Len(); i++ {
				if isString {
					l.Set(i, text(l.Get(i)))
				} else if isMessage {
					cleanStrings(l.Get(i).Message(), clean)
				}
			}
		case isString:
			m.Set(fd, text(v))
		case isMessage: // OTLP has no map fields
			cleanStrings(v.Message(), clean)
		}
		return true
	})
}
