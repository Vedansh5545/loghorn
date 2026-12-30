package collect

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/otlp"
	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"
)

func logReq(body string) *collogspb.ExportLogsServiceRequest {
	return &collogspb.ExportLogsServiceRequest{ResourceLogs: []*logspb.ResourceLogs{{
		ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{{
			Body: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: body}},
		}}}},
	}}}
}

func traceReq() *coltracepb.ExportTraceServiceRequest {
	return &coltracepb.ExportTraceServiceRequest{ResourceSpans: []*tracepb.ResourceSpans{{
		ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{{
			TraceId: []byte("0123456789abcdef"), SpanId: []byte("01234567"), Name: "work",
		}}}},
	}}}
}

// lines returns the lines of a file that must end with a newline.
func lines(t *testing.T, path string) []string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(b) == 0 {
		return nil
	}
	if b[len(b)-1] != '\n' {
		t.Fatalf("%s does not end with a newline", path)
	}
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

func assertLine(t *testing.T, line string, got, want proto.Message) {
	t.Helper()
	if err := otlp.UnmarshalJSON([]byte(line), got); err != nil {
		t.Fatalf("decode %q: %v", line, err)
	}
	if !proto.Equal(got, want) {
		t.Errorf("line %q decodes to %v, want %v", line, got, want)
	}
}

func TestCaptureWritesOneLinePerRequest(t *testing.T) {
	dir := t.TempDir()
	f := newFiles(dir, "run")
	one, two, trace := logReq("one"), logReq("two"), traceReq()
	for _, c := range []struct {
		sig otlp.Signal
		req proto.Message
	}{{otlp.Logs, one}, {otlp.Traces, trace}, {otlp.Logs, two}} {
		if err := f.capture(c.sig, c.req); err != nil {
			t.Fatal(err)
		}
	}
	if got, want := f.counts(), (counts{Logs: 2, Spans: 1}); got != want {
		t.Errorf("counts = %+v, want %+v", got, want)
	}
	if err := f.close(); err != nil {
		t.Fatal(err)
	}
	logs := lines(t, filepath.Join(dir, "run.logs.jsonl"))
	if len(logs) != 2 {
		t.Fatalf("log lines = %d, want 2", len(logs))
	}
	assertLine(t, logs[0], &collogspb.ExportLogsServiceRequest{}, one)
	assertLine(t, logs[1], &collogspb.ExportLogsServiceRequest{}, two)
	traces := lines(t, filepath.Join(dir, "run.traces.jsonl"))
	if len(traces) != 1 {
		t.Fatalf("trace lines = %d, want 1", len(traces))
	}
	assertLine(t, traces[0], &coltracepb.ExportTraceServiceRequest{}, trace)
	if _, err := os.Stat(filepath.Join(dir, "run.metrics.jsonl")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("metrics file: err = %v, want not exist", err)
	}
}

func TestCaptureSkipsEmpty(t *testing.T) {
	dir := t.TempDir()
	f := newFiles(dir, "run")
	empty := &collogspb.ExportLogsServiceRequest{ResourceLogs: []*logspb.ResourceLogs{{}}}
	if err := f.capture(otlp.Logs, empty); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("made %v for a request with no records", entries)
	}
}

func TestCaptureConcurrent(t *testing.T) {
	dir := t.TempDir()
	f := newFiles(dir, "run")
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			for range 20 {
				if err := f.capture(otlp.Logs, logReq(strings.Repeat("x", 500))); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	if got := f.counts().Logs; got != 1000 {
		t.Errorf("counted %d log records, want 1000", got)
	}
	if err := f.close(); err != nil {
		t.Fatal(err)
	}
	got := lines(t, filepath.Join(dir, "run.logs.jsonl"))
	if len(got) != 1000 {
		t.Fatalf("lines = %d, want 1000", len(got))
	}
	for _, line := range got {
		assertLine(t, line, &collogspb.ExportLogsServiceRequest{}, logReq(strings.Repeat("x", 500)))
	}
}

// halfSink stores half of one write and fails it.
type halfSink struct {
	sink
	fail, noTruncate bool
}

func (s *halfSink) Write(p []byte) (int, error) {
	if !s.fail {
		return s.sink.Write(p)
	}
	s.fail = false
	n, _ := s.sink.Write(p[:len(p)/2])
	return n, errors.New("disk full")
}

func (s *halfSink) Truncate(size int64) error {
	if s.noTruncate {
		return errors.New("no truncate")
	}
	return s.sink.Truncate(size)
}

// failing makes f open its files behind a halfSink, which it returns.
func failing(f *files) *halfSink {
	s := &halfSink{}
	open := f.open
	f.open = func(path string) (sink, error) {
		file, err := open(path)
		s.sink = file
		return s, err
	}
	return s
}

func TestCaptureFailedWrite(t *testing.T) {
	dir := t.TempDir()
	f := newFiles(dir, "run")
	s := failing(f)
	if err := f.capture(otlp.Logs, logReq("before")); err != nil {
		t.Fatal(err)
	}
	s.fail = true
	if err := f.capture(otlp.Logs, logReq(strings.Repeat("lost", 100))); err == nil {
		t.Fatal("capture with a failing write returned nil")
	}
	if err := f.capture(otlp.Logs, logReq("after")); err != nil {
		t.Fatal(err)
	}
	if got, want := f.counts(), (counts{Logs: 2, FailedWrites: 1}); got != want {
		t.Errorf("counts = %+v, want %+v", got, want)
	}
	if err := f.close(); err != nil {
		t.Fatal(err)
	}
	got := lines(t, filepath.Join(dir, "run.logs.jsonl"))
	if len(got) != 2 {
		t.Fatalf("lines = %q, want 2", got)
	}
	assertLine(t, got[0], &collogspb.ExportLogsServiceRequest{}, logReq("before"))
	assertLine(t, got[1], &collogspb.ExportLogsServiceRequest{}, logReq("after"))
}

// A span in a failed write never arrived, as far as its child knows.
func TestCaptureFailedWriteParent(t *testing.T) {
	f := newFiles(t.TempDir(), "run")
	s := failing(f)
	s.fail = true
	if err := f.capture(otlp.Traces, spansReq(spanOf(1, 1, 0, 0))); err == nil {
		t.Fatal("capture with a failing write returned nil")
	}
	s.fail = false
	if err := f.capture(otlp.Traces, spansReq(spanOf(1, 2, 1, 0))); err != nil {
		t.Fatal(err)
	}
	if got, want := f.counts(), (counts{Spans: 1, FailedWrites: 1, MissingParent: 1}); got != want {
		t.Errorf("counts = %+v, want %+v", got, want)
	}
	if err := f.close(); err != nil {
		t.Fatal(err)
	}
}

// A file that can't be cut back takes no more lines, so none is joined to the
// torn one. Other signals go on.
func TestCaptureBrokenFile(t *testing.T) {
	dir := t.TempDir()
	f := newFiles(dir, "run")
	s := failing(f)
	s.fail, s.noTruncate = true, true
	if err := f.capture(otlp.Logs, logReq("torn")); err == nil {
		t.Fatal("capture with a failing write returned nil")
	}
	torn, err := os.ReadFile(filepath.Join(dir, "run.logs.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.capture(otlp.Logs, logReq("later")); err == nil {
		t.Error("capture into a broken file returned nil")
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "run.logs.jsonl")); string(got) != string(torn) {
		t.Errorf("broken file grew from %q to %q", torn, got)
	}
	f.open = newFiles(dir, "run").open
	if err := f.capture(otlp.Traces, traceReq()); err != nil {
		t.Error(err)
	}
	if got, want := f.counts(), (counts{Spans: 1, FailedWrites: 2}); got != want {
		t.Errorf("counts = %+v, want %+v", got, want)
	}
	if err := f.close(); err != nil {
		t.Error(err)
	}
}

func TestCaptureExistingFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "run.logs.jsonl")
	if err := os.WriteFile(path, []byte("theirs\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := newFiles(dir, "run")
	if err := f.capture(otlp.Logs, logReq("ours")); !errors.Is(err, fs.ErrExist) {
		t.Errorf("err = %v, want file exists", err)
	}
	if got := lines(t, path); len(got) != 1 || got[0] != "theirs" {
		t.Errorf("file = %q, want it left alone", got)
	}
}

func TestCaptureAfterClose(t *testing.T) {
	dir := t.TempDir()
	f := newFiles(dir, "run")
	if err := f.close(); err != nil {
		t.Fatal(err)
	}
	if err := f.capture(otlp.Logs, logReq("late")); err == nil {
		t.Error("capture after close returned nil")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("capture after close made %v", entries)
	}
}

func TestNewID(t *testing.T) {
	at := time.Date(2026, 12, 21, 11, 45, 0, 0, time.FixedZone("", -8*3600))
	a, b := newID(at), newID(at)
	if !regexp.MustCompile(`^20261221T194500Z-[0-9a-f]{8}$`).MatchString(a) {
		t.Errorf("newID = %q", a)
	}
	if a == b {
		t.Errorf("two IDs are both %q", a)
	}
}

func TestStem(t *testing.T) {
	const id = "20261221T194500Z-4821a9f3"
	for _, c := range []struct{ job, want string }{
		{"build (a/b)", id + ".build--a-b-"},
		{"unit_2-x", id + ".unit_2-x"},
		{"é.", id + ".--"},
		{"", id},
	} {
		if got := stem(id, c.job); got != c.want {
			t.Errorf("stem(%q) = %q, want %q", c.job, got, c.want)
		}
	}
}
