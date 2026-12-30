package serve

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/proto"

	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/crash"
	"github.com/jimbeveridge/loghorn/internal/duckstore"
	"github.com/jimbeveridge/loghorn/internal/duckstore/duckstoretest"
	"github.com/jimbeveridge/loghorn/internal/incoming"
	"github.com/jimbeveridge/loghorn/internal/logfile"
	"github.com/jimbeveridge/loghorn/internal/otlp"
	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/shipper"
	"github.com/jimbeveridge/loghorn/internal/sock"
	"github.com/jimbeveridge/loghorn/internal/sock/socktest"
	"github.com/jimbeveridge/loghorn/internal/store"
	"github.com/jimbeveridge/loghorn/internal/testenv"
)

// syncBuf is a goroutine-safe log writer for Options.Log.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// testOpts returns options with a temp HOME, data folder and a short socket
// path, ephemeral ports and fast timers.
func testOpts(t *testing.T) Options {
	t.Helper()
	testenv.SetHome(t, t.TempDir())
	sdir := socktest.Dir(t, "lh")
	return Options{
		DataDir:          t.TempDir(),
		Socket:           filepath.Join(sdir, "s.sock"),
		Config:           config.Default(),
		ConfigBase:       t.TempDir(),
		Version:          "test",
		Log:              &syncBuf{},
		AdoptEvery:       50 * time.Millisecond,
		SocketCheckEvery: 50 * time.Millisecond,
	}
}

func start(t *testing.T, o Options) *Server {
	t.Helper()
	s, err := Start(o)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// waitFor polls cond for up to 3 s.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func records(s *Server) []record.Record {
	recs := s.st.Records()
	return recs
}

// stored is the stored records' lines, one per line, in order.
func stored(s *Server) string {
	var b strings.Builder
	for _, r := range records(s) {
		b.Write(r.Raw)
		b.WriteByte('\n')
	}
	return b.String()
}

func ship(s *Server, svc, run string, lines ...string) {
	sh := shipper.New(s.Session().OTLPEndpoint(), shipper.Resource{Service: svc, RunID: run, Input: config.Default().Input}, nil)
	for _, l := range lines {
		sh.Line([]byte(l))
	}
	sh.Close(3 * time.Second)
}

func TestStartServesSessionAndWeb(t *testing.T) {
	o := testOpts(t)
	s := start(t, o)
	sess, err := sock.Probe(o.Socket)
	if err != nil {
		t.Fatal(err)
	}
	if sess.DataDir != o.DataDir || sess.Socket != o.Socket || sess.Port == 0 || sess.OTLPPort == 0 || sess.Version != "test" {
		t.Fatalf("session = %+v", sess)
	}
	// Started crosses JSON, which drops the monotonic reading and the
	// Local location, so compare it with Equal and the rest with ==.
	want := s.Session()
	if !sess.Started.Equal(want.Started) {
		t.Fatalf("Probe started %v != Session started %v", sess.Started, want.Started)
	}
	sess.Started = want.Started
	if sess != want {
		t.Fatalf("Probe %+v != Session %+v", sess, want)
	}
	resp, err := http.Get(sess.WebURL() + "api/apps")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("GET /api/apps = %d", resp.StatusCode)
	}
}

func TestRunLinesUseRunInputAndService(t *testing.T) {
	o := testOpts(t)
	s := start(t, o)
	ship(s, "api", "r1", `{"labels":{"schema":"web"},"message":"a1"}`, "plain a2")
	ship(s, "web", "r2", `{"labels":{"schema":"web"},"message":"b1"}`, "plain b2")
	waitFor(t, "4 records", func() bool { return len(records(s)) == 4 })
	got := map[string]string{}
	for _, r := range records(s) {
		got[fmt.Sprint(r.Fields["message"])] = r.AppKey
	}
	if got["a1"] != "api" || got["b1"] != "web" {
		t.Fatalf("services = %v", got)
	}
	log := stored(s)
	for _, l := range []string{"plain a2", "plain b2", `"a1"`, `"b1"`} {
		if !strings.Contains(log, l) {
			t.Fatalf("the stored lines lack %q:\n%s", l, log)
		}
	}
}

func postOTLPLog(t *testing.T, s *Server, runID, body string) {
	t.Helper()
	b, _ := proto.Marshal(otlpLogReq(runID, body))
	resp, err := http.Post(s.Session().OTLPEndpoint()+"/v1/logs", "application/x-protobuf", bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
}

// otlpLogReq is one log record of service api, run runID.
func otlpLogReq(runID, body string) *collogspb.ExportLogsServiceRequest {
	return &collogspb.ExportLogsServiceRequest{ResourceLogs: []*logspb.ResourceLogs{{
		Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{
			{Key: "service.name", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "api"}}},
			{Key: "loghorn.run.id", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: runID}}},
		}},
		ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{{
			TimeUnixNano: uint64(time.Now().UnixNano()),
			Body:         &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: body}},
		}}}},
	}}}
}

// grpcExport sends one log record over OTLP/gRPC to port.
func grpcExport(port int, runID, body string) error {
	cc, err := grpc.NewClient(net.JoinHostPort("127.0.0.1", strconv.Itoa(port)),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return err
	}
	defer cc.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err = collogspb.NewLogsServiceClient(cc).Export(ctx, otlpLogReq(runID, body))
	return err
}

func TestServeBindsGRPCPort(t *testing.T) {
	o1 := testOpts(t)
	o2 := o1
	o2.DataDir, o2.ConfigBase = t.TempDir(), t.TempDir()
	o2.Socket = filepath.Join(filepath.Dir(o1.Socket), "s2.sock")
	o2.Log = &syncBuf{}
	s1, s2 := start(t, o1), start(t, o2)
	p1, p2 := s1.Session().OTLPGRPCPort, s2.Session().OTLPGRPCPort
	if p1 == 0 || p2 == 0 || p1 == p2 {
		t.Fatalf("gRPC ports %d, %d", p1, p2)
	}
	if err := grpcExport(p1, "", "over grpc"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the gRPC record", func() bool { return strings.Contains(stored(s1), "over grpc") })
}

func TestGRPCPortInUse(t *testing.T) {
	o := testOpts(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	o.OTLPGRPCPort = ln.Addr().(*net.TCPAddr).Port
	_, err = Start(o)
	ln.Close()
	var pe *PortError
	if !errors.As(err, &pe) || pe.Which != "otlp-grpc" {
		t.Fatalf("Start = %v; want *PortError for otlp-grpc", err)
	}
	if _, err := os.Lstat(o.Socket); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket left behind: %v", err)
	}
	// Nothing is left locked or bound: the same data folder, socket and
	// gRPC port start.
	o.OTLPGRPCPort = 0
	start(t, o)
}

// skipNoIPv6 skips the test when this machine cannot listen on [::1].
func skipNoIPv6(t *testing.T) {
	t.Helper()
	ln, err := net.Listen("tcp", "[::1]:0")
	if err != nil {
		t.Skipf("no IPv6 loopback: %v", err)
	}
	ln.Close()
}

func postV6(port int) (int, error) {
	b, err := proto.Marshal(otlpLogReq("", "over ipv6"))
	if err != nil {
		return 0, err
	}
	u := "http://" + net.JoinHostPort("::1", strconv.Itoa(port)) + "/v1/logs"
	resp, err := http.Post(u, "application/x-protobuf", bytes.NewReader(b))
	if err != nil {
		return 0, err
	}
	resp.Body.Close()
	return resp.StatusCode, nil
}

func TestServeListensOnIPv6Loopback(t *testing.T) {
	skipNoIPv6(t)
	s := start(t, testOpts(t))
	sess := s.Session()
	if code, err := postV6(sess.OTLPPort); err != nil || code != 200 {
		t.Fatalf("POST to [::1]: %d, %v", code, err)
	}
	waitFor(t, "the IPv6 record", func() bool { return strings.Contains(stored(s), "over ipv6") })
	cc, err := grpc.NewClient(net.JoinHostPort("::1", strconv.Itoa(sess.OTLPGRPCPort)),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer cc.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := collogspb.NewLogsServiceClient(cc).Export(ctx, otlpLogReq("", "grpc over ipv6")); err != nil {
		t.Fatalf("gRPC to [::1]: %v", err)
	}
	waitFor(t, "the IPv6 gRPC record", func() bool { return strings.Contains(stored(s), "grpc over ipv6") })
	if sess.OTLPEndpoint() != fmt.Sprintf("http://127.0.0.1:%d", sess.OTLPPort) {
		t.Fatalf("advertised endpoint = %s", sess.OTLPEndpoint())
	}
	// Close frees the ::1 ports too.
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	for _, p := range []int{sess.OTLPPort, sess.OTLPGRPCPort} {
		ln, err := net.Listen("tcp", net.JoinHostPort("::1", strconv.Itoa(p)))
		if err != nil {
			t.Fatalf("[::1]:%d still bound after Close: %v", p, err)
		}
		ln.Close()
	}
}

func TestServeStartsWhenIPv6PortTaken(t *testing.T) {
	skipNoIPv6(t)
	var s *Server
	var o Options
	var blockers []net.Listener
	t.Cleanup(func() {
		for _, b := range blockers {
			b.Close()
		}
	})
	// Take a port on ::1 only; retry in the unlikely case 127.0.0.1 has it.
	for i := 0; i < 20 && s == nil; i++ {
		b, err := net.Listen("tcp", "[::1]:0")
		if err != nil {
			t.Fatal(err)
		}
		blockers = append(blockers, b)
		o = testOpts(t)
		o.OTLPPort = b.Addr().(*net.TCPAddr).Port
		s, err = Start(o)
		var pe *PortError
		if errors.As(err, &pe) {
			s = nil
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if s == nil {
		t.Skip("could not find a port free on 127.0.0.1 and taken on ::1")
	}
	t.Cleanup(func() { s.Close() })
	if err := grpcExport(s.Session().OTLPGRPCPort, "", "v4 still works"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the IPv4 record", func() bool { return strings.Contains(stored(s), "v4 still works") })
	log := o.Log.(*syncBuf).String()
	want := fmt.Sprintf("not listening on [::1]:%d for otlp-http", o.OTLPPort)
	if !strings.Contains(log, want) {
		t.Fatalf("log = %q; want it to contain %q", log, want)
	}
	if n := strings.Count(log, "not listening on"); n != 1 {
		t.Fatalf("%d 'not listening' lines, want 1: %q", n, log)
	}
}

func TestServeLogsWrongTransport(t *testing.T) {
	o := testOpts(t)
	s := start(t, o)
	sess := s.Session()
	_ = grpcExport(sess.OTLPPort, "", "wrong port") // fails: HTTP port
	want := fmt.Sprintf("sent OTLP/gRPC to the OTLP/HTTP port %d; send gRPC to %d", sess.OTLPPort, sess.OTLPGRPCPort)
	waitFor(t, "the wrong-transport hint", func() bool { return strings.Contains(o.Log.(*syncBuf).String(), want) })
}

func TestOTLPDedupePerRun(t *testing.T) {
	o := testOpts(t)
	s := start(t, o)
	postOTLPLog(t, s, "r1", "from otlp")
	ship(s, "api", "r1", `{"labels":{"schema":"web"},"message":"dup"}`)
	ship(s, "web", "r2", `{"labels":{"schema":"web"},"message":"kept"}`)
	waitFor(t, "two records", func() bool { return len(records(s)) >= 2 })
	time.Sleep(100 * time.Millisecond)
	log := stored(s)
	if strings.Contains(log, `"dup"`) {
		t.Fatalf("run r1's JSON line was stored after its OTLP:\n%s", log)
	}
	if !strings.Contains(log, `"kept"`) || !strings.Contains(log, "from otlp") {
		t.Fatalf("stored = %s", log)
	}
}

// TestServeLockStillRefusesSecondServe: with no log file open, serve still
// holds the data folder's lock (logfile.LockDir): a second Start on it fails.
func TestServeLockStillRefusesSecondServe(t *testing.T) {
	o := testOpts(t)
	start(t, o)
	o2 := o
	o2.Socket = filepath.Join(socktest.Dir(t, "lh"), "s.sock")
	_, err := Start(o2)
	var locked *logfile.LockedError
	if !errors.As(err, &locked) {
		t.Fatalf("second Start = %v; want *logfile.LockedError", err)
	}
	if _, err := sock.Probe(o.Socket); err != nil {
		t.Fatalf("first serve stopped answering: %v", err)
	}
}

func TestSecondServeFailsOnLiveSocket(t *testing.T) {
	o := testOpts(t)
	start(t, o)
	o2 := o
	o2.DataDir = t.TempDir()
	_, err := Start(o2)
	var live *sock.LiveError
	if !errors.As(err, &live) {
		t.Fatalf("second Start = %v; want *sock.LiveError", err)
	}
	release, err := logfile.TryLock(o2.DataDir)
	if err != nil {
		t.Fatalf("failed Start kept the lock: %v", err)
	}
	release() // Windows can't remove the folder of an open file
	if _, err := sock.Probe(o.Socket); err != nil {
		t.Fatalf("first serve stopped answering: %v", err)
	}
}

func TestPortInUse(t *testing.T) {
	o := testOpts(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	o.OTLPPort = ln.Addr().(*net.TCPAddr).Port
	_, err = Start(o)
	var pe *PortError
	if !errors.As(err, &pe) || pe.Which != "otlp-http" {
		t.Fatalf("Start = %v; want *PortError for otlp-http", err)
	}
	if _, err := os.Lstat(o.Socket); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket left behind: %v", err)
	}
	release, err := logfile.TryLock(o.DataDir)
	if err != nil {
		t.Fatalf("lock still held: %v", err)
	}
	release()
}

func TestCloseRemovesSocketAndFlushes(t *testing.T) {
	o := testOpts(t)
	s, err := Start(o)
	if err != nil {
		t.Fatal(err)
	}
	ship(s, "api", "r1", "one", "two")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if _, err := os.Lstat(o.Socket); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket not removed: %v", err)
	}
	release, err := logfile.TryLock(o.DataDir)
	if err != nil {
		t.Fatalf("lock not released: %v", err)
	}
	release()
	if log := stored(start(t, o)); !strings.Contains(log, "one\ntwo\n") {
		t.Fatalf("stored after a restart = %q", log)
	}
}

func TestSocketRecreated(t *testing.T) {
	o := testOpts(t)
	start(t, o)
	if err := os.Remove(o.Socket); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the socket to answer again", func() bool {
		_, err := sock.Probe(o.Socket)
		return err == nil
	})
}

func TestStartFromRoot(t *testing.T) {
	o := testOpts(t)
	wd, _ := os.Getwd()
	if err := os.Chdir("/"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chdir(wd) })
	s := start(t, o)
	ship(s, "api", "r1", "x")
	waitFor(t, "the record", func() bool { return strings.Contains(stored(s), "x\n") })
	if _, err := os.Stat("/.loghorn"); err == nil {
		t.Fatal("serve wrote /.loghorn")
	}
}

func TestServeAdoptsIncoming(t *testing.T) {
	o := testOpts(t)
	t0 := time.Now().Add(-time.Hour)
	for _, m := range []incoming.Meta{
		{RunID: "ra", App: "a", Input: config.Default().Input, Started: t0},
		{RunID: "rb", App: "b", Input: config.Default().Input, Started: t0},
	} {
		l, sp, err := incoming.Create(o.DataDir, m)
		if err != nil {
			t.Fatal(err)
		}
		l.Write([]byte(`{"labels":{"schema":"app"},"message":"from ` + m.RunID + `"}`))
		sp.Close()
		l.Close()
	}
	held, heldSpans, err := incoming.Create(o.DataDir, incoming.Meta{RunID: "rc", App: "c", Started: t0})
	if err != nil {
		t.Fatal(err)
	}
	held.Write([]byte(`{"labels":{"schema":"app"},"message":"from rc"}`))

	s := start(t, o)
	services := func() map[string]string {
		got := map[string]string{}
		for _, r := range records(s) {
			got[fmt.Sprint(r.Fields["message"])] = r.AppKey
		}
		return got
	}
	got := services()
	if got["from ra"] != "a" || got["from rb"] != "b" {
		t.Fatalf("after Start: %v", got)
	}
	if _, ok := got["from rc"]; ok {
		t.Fatal("a run still held was adopted")
	}
	log := stored(s)
	if !strings.Contains(log, "from ra") || !strings.Contains(log, "from rb") {
		t.Fatalf("stored = %s", log)
	}
	if !strings.Contains(o.Log.(*syncBuf).String(), "adopted run ra (a, 1 records)") {
		t.Fatalf("serve log = %s", o.Log.(*syncBuf).String())
	}

	heldSpans.Close()
	held.Close()
	waitFor(t, "rc to be adopted", func() bool {
		return services()["from rc"] == "c"
	})
	if list, _ := incoming.List(o.DataDir); len(list) != 0 {
		t.Fatalf("incoming left: %+v", list)
	}
}

// An adopted line that prints its time only in part is dated from its file's
// modification time, not from the adoption.
func TestAdoptDatesFromModTime(t *testing.T) {
	o := testOpts(t)
	l, sp, err := incoming.Create(o.DataDir, incoming.Meta{RunID: "ra", App: "a", Input: config.Default().Input, Started: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	l.Write([]byte("11:00:00.000 [main] INFO  com.example.App - started"))
	sp.Close()
	l.Close()
	y, m, d := time.Now().AddDate(0, 0, -2).Date()
	mod := time.Date(y, m, d, 12, 0, 0, 0, time.Local)
	if err := os.Chtimes(filepath.Join(o.DataDir, incoming.Dir, "ra", "loghorn.log"), mod, mod); err != nil {
		t.Fatal(err)
	}
	recs := records(start(t, o))
	if len(recs) != 1 {
		t.Fatalf("stored %d records, want 1", len(recs))
	}
	if want := time.Date(y, m, d, 11, 0, 0, 0, time.Local); !recs[0].Time.Equal(want) {
		t.Errorf("time %v, want %v", recs[0].Time, want)
	}
}

func TestRunServiceSurvivesRestart(t *testing.T) {
	o := testOpts(t)
	s, err := Start(o)
	if err != nil {
		t.Fatal(err)
	}
	ship(s, "api", "r1", `{"labels":{"schema":"app"},"message":"live"}`, `{"labels":{"schema":"app"},"service.name":"own","message":"named"}`)
	l, sp, err := incoming.Create(o.DataDir, incoming.Meta{RunID: "r2", App: "web", Started: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	l.Write([]byte(`{"labels":{"schema":"app"},"message":"adopted"}`))
	sp.Close()
	l.Close()
	waitFor(t, "the adoption", func() bool { return strings.Contains(stored(s), "adopted") })
	s.Close()

	s2 := start(t, o)
	got := map[string]string{}
	for _, r := range records(s2) {
		var m map[string]any
		json.Unmarshal(r.Raw, &m)
		got[m["message"].(string)] = r.AppKey + "/" + fmt.Sprint(m["loghorn.run.id"])
	}
	if got["live"] != "api/r1" || got["adopted"] != "web/r2" || got["named"] != "own/r1" {
		t.Fatalf("after restart: %v", got)
	}
}

// TestServeKeepsRecordsInDuckDB: serve writes the DuckDB files in the data
// folder, and a restart reads the records from them.
func TestServeKeepsRecordsInDuckDB(t *testing.T) {
	o := testOpts(t)
	s, err := Start(o)
	if err != nil {
		t.Fatal(err)
	}
	ship(s, "api", "r1", `{"labels":{"schema":"app"},"message":"kept"}`)
	waitFor(t, "the record", func() bool { return strings.Contains(stored(s), "kept") })
	s.Close()
	if _, err := os.Stat(filepath.Join(o.DataDir, "loghorn.duckdb")); err != nil {
		t.Fatalf("no database file: %v", err)
	}
	s2 := start(t, o)
	recs := records(s2)
	if len(recs) != 1 || recs[0].Fields["message"] != "kept" || recs[0].AppKey != "api" {
		t.Fatalf("after restart: %+v", recs)
	}
}

// TestServeWritesNoTextLogs: a log and a span over OTLP/HTTP go to the
// store only: no text log or span file appears in the data folder, and a
// restarted serve reads both back.
func TestServeWritesNoTextLogs(t *testing.T) {
	o := testOpts(t)
	s, err := Start(o)
	if err != nil {
		t.Fatal(err)
	}
	postOTLPLog(t, s, "", "a log")
	postOTLPSpanFrom(t, s, "", "api", "")
	waitFor(t, "both records", func() bool { return len(records(s)) == 2 })
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(o.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if n := e.Name(); strings.HasSuffix(n, ".log") || strings.HasSuffix(n, ".jsonl") {
			t.Errorf("serve wrote %s", n)
		}
	}
	log, span := false, false
	for _, r := range records(start(t, o)) {
		log = log || strings.Contains(string(r.Raw), "a log")
		span = span || r.Fields["name"] == "GET /"
	}
	if !log || !span {
		t.Errorf("after a restart: log %v, span %v; want both", log, span)
	}
}

func TestServeSQL(t *testing.T) {
	o := testOpts(t)
	s := start(t, o)
	ship(s, "api", "r1", `{"labels":{"schema":"app"},"message":"one"}`, `{"labels":{"schema":"app"},"message":"two"}`)
	waitFor(t, "two records", func() bool { return len(records(s)) == 2 })
	body := strings.NewReader(`{"sql":"SELECT app_key, count(*) AS n FROM logs GROUP BY ALL"}`)
	resp, err := sock.Client(o.Socket).Post("http://loghorn/api/sql", "application/json", body)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(b) != "app_key\tn\napi\t2\n" {
		t.Fatalf("%d %q", resp.StatusCode, b)
	}
}

type orderCloser struct {
	name  string
	order *[]string
}

func (c orderCloser) Close() error { *c.order = append(*c.order, c.name); return nil }

// TestStoreClosesBeforeTheFolderLock: the store drains and checkpoints
// while the data folder is still locked, so a serve restarted meanwhile
// can't take the folder and find loghorn.duckdb still open (review §1.2).
func TestStoreClosesBeforeTheFolderLock(t *testing.T) {
	var order []string
	closeOwned(orderCloser{"store", &order}, orderCloser{"lock", &order}.Close)
	if strings.Join(order, ",") != "store,lock" {
		t.Fatalf("close order %v, want the store first", order)
	}
}

// TestFallbackStoreUsesTheInputConfig: when loghorn.duckdb can't be
// opened, serve keeps records in memory, and that store rebuilds lines with
// the configured input, as they were normalized, so a shown record matches
// its stored fields (review §5.3).
func TestFallbackStoreUsesTheInputConfig(t *testing.T) {
	o := testOpts(t)
	o.Config.Input.Severity = config.SeverityNumeric
	if err := os.WriteFile(filepath.Join(o.DataDir, "loghorn.duckdb"), []byte("not a database"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := start(t, o)
	ship(s, "api", "r1", `{"labels":{"schema":"web"},"severity":"ERROR","message":"m"}`)
	waitFor(t, "the record", func() bool { return len(records(s)) == 1 })
	if text, n := record.Level(records(s)[0].Fields); text != "ERROR" || n != 0 {
		t.Errorf("level %q, %d; with severity = numeric the text ERROR has no number", text, n)
	}
}

// TestNothingBoundWhileTheStoreOpens: opening the store can take a while.
// Meanwhile the socket and ports are not bound, so a probe finds serve not
// running at once instead of hanging on a bound socket nobody serves (review
// §4, silent ports).
func TestNothingBoundWhileTheStoreOpens(t *testing.T) {
	o := testOpts(t)
	var probeErr error
	var webErr error
	o.storeOpened = func() {
		_, probeErr = sock.Probe(o.Socket)
		if o.WebPort != 0 {
			_, webErr = net.DialTimeout("tcp", addr(o.WebPort), time.Second)
		}
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	o.WebPort = ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	start(t, o)
	if !errors.Is(probeErr, sock.ErrNotRunning) {
		t.Errorf("probe while the store opened: %v, want ErrNotRunning", probeErr)
	}
	if webErr == nil {
		t.Error("the web port accepted connections while the store opened")
	}
}

// TestFailedStartClosesTheStore: a port that can't be bound undoes the
// store and the folder's lock too, so the next serve starts on the folder.
func TestFailedStartClosesTheStore(t *testing.T) {
	o := testOpts(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	o.OTLPPort = ln.Addr().(*net.TCPAddr).Port
	if _, err := Start(o); err == nil {
		t.Fatal("Start bound a port in use")
	}
	o.OTLPPort = 0
	start(t, o)
}

// TestStartFailsOnNewerSchema: a stored file from a newer loghorn fails the
// start (no memory fallback), after releasing the folder's lock and binding
// nothing, so a supervisor's restart (once loghorn is upgraded) can take it.
func TestStartFailsOnNewerSchema(t *testing.T) {
	o := testOpts(t)
	arch, err := duckstoretest.WriteStore(o.DataDir, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := duckstoretest.StampArchive(arch, duckstore.SchemaVersion+1); err != nil {
		t.Fatal(err)
	}
	_, err = Start(o)
	var newer *duckstore.NewerSchemaError
	if !errors.As(err, &newer) {
		t.Fatalf("Start = %v, want a *NewerSchemaError", err)
	}
	if _, err := os.Stat(o.Socket); !os.IsNotExist(err) {
		t.Errorf("socket after the failed start: %v, want none", err)
	}
	if _, err := os.Stat(arch); err != nil {
		t.Errorf("the newer archive: %v", err)
	}
	// The lock is free: with the newer file gone, serve starts.
	os.Remove(arch)
	start(t, o)
}

// TestOlderStoreIsRefused: stored files of an earlier loghorn fail the start
// (no memory fallback) with a message naming the folder, and every file keeps
// its bytes.
func TestOlderStoreIsRefused(t *testing.T) {
	const v = duckstore.SchemaVersion - 1
	o := testOpts(t)
	arch, err := duckstoretest.WriteStore(o.DataDir, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(duckstoretest.StampArchive(arch, v), duckstoretest.StampFile(o.DataDir, v)); err != nil {
		t.Fatal(err)
	}
	read := func() map[string]string {
		files := map[string]string{}
		if err := filepath.WalkDir(o.DataDir, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			b, err := os.ReadFile(p)
			files[p] = string(b)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return files
	}
	before := read()
	s, err := Start(o)
	if err == nil {
		s.Close()
		t.Fatal("serve started on an older store")
	}
	want := fmt.Sprintf("%s holds records in an older format (schema %d; this loghorn reads schema %d). Delete the folder, then import your logs again.", o.DataDir, v, duckstore.SchemaVersion)
	if err.Error() != want {
		t.Errorf("Start = %q, want %q", err, want)
	}
	after := read()
	maps.DeleteFunc(after, func(p, _ string) bool { // the lock's own files
		_, was := before[p]
		return !was && filepath.Dir(p) == o.DataDir && !strings.HasPrefix(filepath.Base(p), duckstore.FileName)
	})
	if !maps.Equal(after, before) {
		t.Error("the refused files changed")
	}
	if _, err := os.Stat(o.Socket); !os.IsNotExist(err) {
		t.Errorf("socket after the failed start: %v, want none", err)
	}
	// The lock is free, and with the folder deleted, as the message says,
	// serve starts.
	if err := os.RemoveAll(o.DataDir); err != nil {
		t.Fatal(err)
	}
	start(t, o)
}

// TestAdoptKeepsAttrs: a run recorded while serve was down keeps its identity
// attrs on adoption, on JSON and plain-text lines; an old run.json without
// attrs still adopts.
func TestAdoptKeepsAttrs(t *testing.T) {
	o := testOpts(t)
	t0 := time.Now().Add(-time.Hour)
	for _, m := range []incoming.Meta{
		{RunID: "ra", App: "a", Input: config.Default().Input, Started: t0,
			Attrs: map[string]string{"host.name": "laptop", "vcs.ref.head.name": "fix-bids"}},
		{RunID: "rb", App: "b", Input: config.Default().Input, Started: t0},
	} {
		l, sp, err := incoming.Create(o.DataDir, m)
		if err != nil {
			t.Fatal(err)
		}
		l.Write([]byte(`{"labels":{"schema":"app"},"message":"json ` + m.RunID + `"}`))
		l.Write([]byte("plain " + m.RunID))
		sp.Close()
		l.Close()
	}
	s := start(t, o)
	// The stored rows, not records(s): a record rebuilt from its raw line
	// has only what the line says, and a plain-text line's attrs are on
	// the row.
	s.st.Flush()
	res, err := s.st.SQL(context.Background(), `SELECT message, "host.name", "vcs.ref.head.name" FROM logs`, 10, nil, store.SQLOptions{})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, r := range res.Rows {
		got[fmt.Sprint(r[0])] = fmt.Sprint(r[1], "|", r[2])
	}
	want := map[string]string{
		"json ra": "laptop|fix-bids", "plain ra": "laptop|fix-bids",
		"json rb": "<nil>|<nil>", "plain rb": "<nil>|<nil>",
	}
	if !maps.Equal(got, want) {
		t.Fatalf("adopted = %v, want %v", got, want)
	}
	if log := stored(s); !strings.Contains(log, `"host.name":"laptop"`) {
		t.Fatalf("the stored lines lack the attrs: %s", log)
	}
}

// otlpResource is the resource of the child of run runID: service.name svc,
// and service.namespace ns when it isn't empty.
func otlpResource(runID, svc, ns string) []*commonpb.KeyValue {
	str := func(k, v string) *commonpb.KeyValue {
		return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}}}
	}
	kv := []*commonpb.KeyValue{str("service.name", svc), str("loghorn.run.id", runID)}
	if ns != "" {
		kv = append(kv, str("service.namespace", ns))
	}
	return kv
}

func postOTLPLogFrom(t *testing.T, s *Server, runID, svc, ns, body string) {
	t.Helper()
	req := otlpLogReq(runID, body)
	req.ResourceLogs[0].Resource.Attributes = otlpResource(runID, svc, ns)
	b, _ := proto.Marshal(req)
	resp, err := http.Post(s.Session().OTLPEndpoint()+"/v1/logs", "application/x-protobuf", bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
}

func postOTLPSpanFrom(t *testing.T, s *Server, runID, svc, ns string) {
	t.Helper()
	now := uint64(time.Now().UnixNano())
	req := &coltracepb.ExportTraceServiceRequest{ResourceSpans: []*tracepb.ResourceSpans{{
		Resource: &resourcepb.Resource{Attributes: otlpResource(runID, svc, ns)},
		ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{{
			TraceId: bytes.Repeat([]byte{1}, 16), SpanId: bytes.Repeat([]byte{2}, 8),
			Name: "GET /", StartTimeUnixNano: now, EndTimeUnixNano: now + 1e6,
		}}}},
	}}}
	b, _ := proto.Marshal(req)
	resp, err := http.Post(s.Session().OTLPEndpoint()+"/v1/traces", "application/x-protobuf", bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
}

// runLineApps is message -> app of the n stored lines; with svc it is
// "app|service.name", for a store that has the column.
func runLineApps(t *testing.T, s *Server, n int, svc ...bool) map[string]string {
	t.Helper()
	cols := "app_key"
	if len(svc) > 0 {
		cols = `app_key || '|' || coalesce("service.name", '-')`
	}
	var got map[string]string
	waitFor(t, fmt.Sprintf("%d stored lines", n), func() bool {
		s.st.Flush()
		res, err := s.st.SQL(context.Background(), `SELECT message, `+cols+` FROM logs WHERE message LIKE 'line %'`, 50, nil, store.SQLOptions{})
		if err != nil {
			t.Fatal(err)
		}
		got = map[string]string{}
		for _, r := range res.Rows {
			got[fmt.Sprint(r[0])] = fmt.Sprint(r[1])
		}
		return len(got) == n
	})
	return got
}

func TestRunLinesJoinChildApp(t *testing.T) {
	s := start(t, testOpts(t))
	ship(s, "shop-npm", "R", "line 1")
	runLineApps(t, s, 1)
	postOTLPLogFrom(t, s, "R", "shop-api", "shop", "child log")
	// Once OTLP logs have arrived a run's JSON lines are deduped, so only the
	// plain line is stored; the span test covers a JSON line.
	ship(s, "shop-npm", "R", "line 2")
	got := runLineApps(t, s, 2, true)
	want := map[string]string{"line 1": "shop-npm|-", "line 2": "shop|shop-api"}
	if !maps.Equal(got, want) {
		t.Fatalf("lines = %v, want %v", got, want)
	}
}

func TestRunLinesJoinChildAppFromSpan(t *testing.T) {
	s := start(t, testOpts(t))
	ship(s, "shop-npm", "R", "line 1")
	runLineApps(t, s, 1)
	postOTLPSpanFrom(t, s, "R", "shop-api", "shop")
	ship(s, "shop-npm", "R", "line 2", `{"labels":{"schema":"app"},"message":"line 3"}`)
	got := runLineApps(t, s, 3, true)
	want := map[string]string{"line 1": "shop-npm|-", "line 2": "shop|shop-api", "line 3": "shop|shop-api"}
	if !maps.Equal(got, want) {
		t.Fatalf("lines = %v, want %v", got, want)
	}
}

func TestRunLinesJoinBeforeFirstLine(t *testing.T) {
	s := start(t, testOpts(t))
	postOTLPLogFrom(t, s, "R", "shop-api", "shop", "child log")
	ship(s, "shop-npm", "R", "line 1")
	got := runLineApps(t, s, 1, true)
	if want := "shop|shop-api"; got["line 1"] != want {
		t.Fatalf("line 1 = %q, want %q", got["line 1"], want)
	}
}

func TestRunLinesKeepOwnName(t *testing.T) {
	s := start(t, testOpts(t))
	ship(s, "shop-npm", "R", "line 1")
	ship(s, "shop-npm", "R", "line 2")
	got := runLineApps(t, s, 2)
	for k, v := range got {
		if v != "shop-npm" {
			t.Fatalf("%s = %q", k, v)
		}
	}
}

// TestRunLinesJoinKeepsIdentityAndFirstWins: joining the child's service merges
// into the run's identity (host.name stays), and a later OTLP naming another
// namespace changes nothing.
func TestRunLinesJoinKeepsIdentityAndFirstWins(t *testing.T) {
	s := start(t, testOpts(t))
	sh := shipper.New(s.Session().OTLPEndpoint(), shipper.Resource{
		Service: "shop-npm", RunID: "R", Input: config.Default().Input,
		Attrs: []otlp.ResourceAttr{{Key: "host.name", Value: "laptop"}},
	}, nil)
	line := func(l string) { sh.Line([]byte(l)); sh.Close(3 * time.Second) }
	postOTLPSpanFrom(t, s, "R", "shop-api", "shop")
	line("line 1")
	postOTLPSpanFrom(t, s, "R", "other-api", "other")
	sh = shipper.New(s.Session().OTLPEndpoint(), shipper.Resource{
		Service: "shop-npm", RunID: "R", Input: config.Default().Input,
		Attrs: []otlp.ResourceAttr{{Key: "host.name", Value: "laptop"}},
	}, nil)
	line("line 2")
	runLineApps(t, s, 2)
	res, err := s.st.SQL(context.Background(), `SELECT message, app_key, "service.name", "host.name" FROM logs WHERE message LIKE 'line %' ORDER BY message`, 10, nil, store.SQLOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := fmt.Sprint(res.Rows), "[[line 1 shop shop-api laptop] [line 2 shop shop-api laptop]]"; got != want {
		t.Fatalf("rows = %s, want %s", got, want)
	}
}

// TestServeReadsRunsToml: an app's runs.toml under the config base names
// its run attribute, so its launches carry run values in the index.
func TestServeReadsRunsToml(t *testing.T) {
	o := testOpts(t)
	dir := filepath.Join(o.ConfigBase, "services", "shop")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "runs.toml"), []byte(`run_attribute = "acme.run.id"`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := start(t, o)
	req := otlpLogReq("r1", "hello")
	req.ResourceLogs[0].Resource.Attributes = append(otlpResource("r1", "shop-api", "shop"),
		&commonpb.KeyValue{Key: "acme.run.id", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "fix-bids"}}})
	b, _ := proto.Marshal(req)
	resp, err := http.Post(s.Session().OTLPEndpoint()+"/v1/logs", "application/x-protobuf", bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	waitFor(t, "the record", func() bool { return len(records(s)) == 1 })
	s.Close()
	db, err := sql.Open("duckdb", filepath.Join(o.DataDir, "loghorn.duckdb"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var kind, run string
	if err := db.QueryRow("SELECT kind, run_value FROM _instances WHERE app_key = 'shop'").Scan(&kind, &run); err != nil {
		t.Fatal(err)
	}
	if kind != "launch" || run != "fix-bids" {
		t.Errorf("kind %q run_value %q", kind, run)
	}
}

// TestMemoryStoreLeavesIncoming: when DuckDB can't open and records are
// kept in memory, serve adopts no spooled run: its folder stays for the
// next serve, as the memory store is lost at exit.
func TestMemoryStoreLeavesIncoming(t *testing.T) {
	o := testOpts(t)
	// A folder where the database file goes: DuckDB can't open it.
	if err := os.Mkdir(filepath.Join(o.DataDir, duckstore.FileName), 0o700); err != nil {
		t.Fatal(err)
	}
	l, sp, err := incoming.Create(o.DataDir, incoming.Meta{RunID: "ra", App: "a", Input: config.Default().Input, Started: time.Now().Add(-time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	l.Write([]byte(`{"labels":{"schema":"app"},"message":"spooled"}`))
	sp.Close()
	l.Close()

	s := start(t, o)
	if !s.memory {
		t.Fatalf("store not in memory; serve log = %s", o.Log.(*syncBuf).String())
	}
	time.Sleep(3 * o.AdoptEvery)
	if strings.Contains(stored(s), "spooled") {
		t.Error("a spooled run was adopted into the memory store")
	}
	if list, _ := incoming.List(o.DataDir); len(list) != 1 {
		t.Errorf("incoming = %+v, want the run left in place", list)
	}
}

func TestStopRequestOverTheSocket(t *testing.T) {
	o := testOpts(t)
	s := start(t, o)
	sess := s.Session()
	// The web port doesn't take a stop: only the user's own socket does.
	resp, err := http.Post(sess.WebURL()+strings.TrimPrefix(sock.StopPath, "/"), "", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode == http.StatusAccepted {
		t.Fatal("the web port took a stop request")
	}
	select {
	case <-s.StopRequested():
		t.Fatal("stop requested before any request on the socket")
	default:
	}
	if err := sock.RequestStop(o.Socket); err != nil {
		t.Fatal(err)
	}
	select {
	case <-s.StopRequested():
	case <-time.After(3 * time.Second):
		t.Fatal("StopRequested not closed")
	}
	if err := sock.RequestStop(o.Socket); err != nil {
		t.Fatalf("second request: %v", err)
	}
}

func TestOneShotRefusesAStop(t *testing.T) {
	o := testOpts(t)
	o.OneShot = true
	s := start(t, o)
	err := sock.RequestStop(o.Socket)
	if err == nil || !strings.Contains(err.Error(), "run -serve") {
		t.Fatalf("err = %v", err)
	}
	select {
	case <-s.StopRequested():
		t.Fatal("a one-shot serve took a stop")
	default:
	}
}

func TestStartKeepsAnEarlierCrash(t *testing.T) {
	o := testOpts(t)
	dir := filepath.Join(o.DataDir, crash.Dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	raw := "panic: x\n\ngoroutine 1 [running]:\nmain.main()\n\t/x/main.go:1 +0x1\n"
	if err := os.WriteFile(filepath.Join(dir, "running-1.out"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	s := start(t, o)
	if log := o.Log.(*syncBuf).String(); !strings.Contains(log, "serve crashed at") || !strings.Contains(log, "'loghorn bug'") {
		t.Errorf("log doesn't report the crash:\n%s", log)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(dir)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if len(names) != 1 || !strings.HasPrefix(names[0], "crash-") {
		t.Errorf("crash folder after a clean stop: %v, want one kept report", names)
	}
}
