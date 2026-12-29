// Package sock is loghorn serve's unix socket: where serve listens and how
// every other command finds it. One fixed path per machine user
// (/tmp/loghorn.sock unless $LOGHORN_SOCKET says otherwise) means no client
// needs to know the data folder or the ports; /api/session on the socket
// reports them.
package sock

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// EnvVar points every command at another serve's socket.
const EnvVar = "LOGHORN_SOCKET"

// MaxPath is the longest unix socket path that fits sun_path on macOS (104
// bytes including the terminating NUL); Linux allows 108.
const MaxPath = 103

// ErrNotRunning is wrapped by Probe's error when nothing answers on the
// socket: no file, or a file nobody listens on.
var ErrNotRunning = errors.New("loghorn serve isn't running")

// LiveError is Listen's refusal to take over a socket another process is
// serving.
type LiveError struct{ Path string }

func (e *LiveError) Error() string { return "another loghorn serve is answering on " + e.Path }

// DefaultPath is $LOGHORN_SOCKET, else /tmp/loghorn.sock (on Windows,
// %LOCALAPPDATA%\loghorn\loghorn.sock).
func DefaultPath() string {
	if p := os.Getenv(EnvVar); p != "" {
		return p
	}
	if runtime.GOOS == "windows" {
		return filepath.Join(os.Getenv("LOCALAPPDATA"), "loghorn", "loghorn.sock")
	}
	return "/tmp/loghorn.sock"
}

// dialTimeout bounds a connect; probeTimeout bounds a whole /api/session
// exchange, so a wedged serve can't hang a client.
const (
	dialTimeout  = 500 * time.Millisecond
	probeTimeout = 2 * time.Second
)

// Listen listens on path, mode 0600. A socket file something answers on is a
// live serve: Listen returns *LiveError and leaves it alone. One that refuses
// connections was left by a crash and is removed first. Anything at path that
// isn't a socket is left alone and refused.
func Listen(path string) (net.Listener, error) {
	if len(path) > MaxPath {
		return nil, fmt.Errorf("socket path %s is %d bytes; the limit is %d", path, len(path), MaxPath)
	}
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("%s exists and is not a socket; refusing to replace it", path)
		}
		if c, err := net.DialTimeout("unix", path, dialTimeout); err == nil {
			c.Close()
			return nil, &LiveError{Path: path}
		}
		if err := os.Remove(path); err != nil {
			return nil, fmt.Errorf("removing stale socket %s: %w", path, err)
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}

// ResponseTimeout bounds the wait for a response's headers through Client, so
// a wedged serve can't hang the CLI. The server writes its headers only once
// the answer is built, so this bounds compute time and never cuts off a long
// body. A var so tests can shorten it.
var ResponseTimeout = 60 * time.Second

// Client is an HTTP client whose every request goes to the unix socket at
// path, whatever the URL's host. It uses no proxy.
func Client(path string) *http.Client { return ClientWait(path, ResponseTimeout) }

// ClientWait is Client waiting up to wait for a response's headers: for a
// request whose answer may take longer to build than ResponseTimeout.
func ClientWait(path string, wait time.Duration) *http.Client {
	return &http.Client{Transport: &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			d := net.Dialer{Timeout: dialTimeout}
			return d.DialContext(ctx, "unix", path)
		},
		DisableKeepAlives:     true,
		ResponseHeaderTimeout: wait,
	}}
}

// Session is what serve's /api/session reports about itself.
type Session struct {
	PID      int       `json:"pid"`
	Started  time.Time `json:"started"`
	Version  string    `json:"version"`
	DataDir  string    `json:"dataDir"`
	Socket   string    `json:"socket"`
	Port     int       `json:"port"`
	OTLPPort int       `json:"otlpPort"`
	// OTLPGRPCPort is zero from a serve older than OTLP/gRPC.
	OTLPGRPCPort int `json:"otlpGrpcPort,omitempty"`
	// OneShot is a serve started inside 'loghorn run -serve': it stops when
	// that run ends.
	OneShot bool `json:"oneShot,omitempty"`
	// Host is serve's own host.name; "" from a serve older than the focus.
	Host string `json:"host,omitempty"`
	// Temp is the store of 'loghorn import -temp': it takes no records.
	Temp bool `json:"temp,omitempty"`
	// Source is what a non-live view opened (a file, "stdin", a GitHub job).
	Source string `json:"source,omitempty"`
}

// WebURL is the web page's address.
func (s Session) WebURL() string { return "http://127.0.0.1:" + strconv.Itoa(s.Port) + "/" }

// OTLPEndpoint is the OTLP/HTTP base URL, as OTEL_EXPORTER_OTLP_ENDPOINT takes
// it.
func (s Session) OTLPEndpoint() string { return "http://127.0.0.1:" + strconv.Itoa(s.OTLPPort) }

// OTLPGRPCEndpoint is the OTLP/gRPC address, as OTEL_EXPORTER_OTLP_ENDPOINT
// takes it with OTEL_EXPORTER_OTLP_PROTOCOL=grpc.
func (s Session) OTLPGRPCEndpoint() string {
	return "http://127.0.0.1:" + strconv.Itoa(s.OTLPGRPCPort)
}

// StopPath is serve's stop request, taken on the socket only (POST).
const StopPath = "/api/stop"

// ImportPath is serve's stored import, taken on the socket only (POST). The
// body is application/x-ndjson: line 1 an ImportHeader, then one
// {"line":"…"} or {"span":{…}} per input line. The answer is 200 with an
// ImportResult, sent once everything is written.
const ImportPath = "/api/import"

// ImportHeader is the first line of an import body. RunID, Attrs and RefTime
// go to its log lines only: a span is stored as sent.
type ImportHeader struct {
	App   string            `json:"app"`
	RunID string            `json:"run_id"`
	Input json.RawMessage   `json:"input,omitempty"` // config.Input as JSON
	Attrs map[string]string `json:"attrs,omitempty"`
	// RefTime is the time that completes one a line prints only in part
	// (recorder.Options.Ref): the imported file's modification time, or one
	// from its glog header. None means the arrival time.
	RefTime time.Time `json:"ref_time,omitzero"`
}

// ImportResult is serve's answer to an import: lines stored (plain or JSON),
// spans stored, and body lines it could not use.
type ImportResult struct {
	Records int `json:"records"`
	Spans   int `json:"spans"`
	Skipped int `json:"skipped"`
	// FirstID is the first record's id (0: none stored). Records stored
	// before this import have lower ones.
	FirstID int64 `json:"first_id"`
	// App and Tests are what is stored as app and as test data. serve decides
	// that by record: one that marks a test is test data, with its process.
	App   ModeCount `json:"app"`
	Tests ModeCount `json:"tests"`
	// Uncounted: everything is stored, but serve could not count App and Tests.
	Uncounted bool `json:"uncounted,omitempty"`
}

// ModeCount is how many log records and spans of an import one mode holds.
type ModeCount struct {
	Records int `json:"records"`
	Spans   int `json:"spans"`
}

// ReplacePath deletes the earlier copies of GitHub jobs and artifacts an
// import stored again (import -replace, or an artifact cut off), taken on the
// socket only (POST): the body is a ReplaceRequest, the answer a ReplaceResult
// once they are gone.
const ReplacePath = "/api/import/replace"

// ReplaceRequest names the jobs and artifacts whose earlier copies go: a
// job's log records by job ID, its spans and steps by the job's span ID, run
// root spans, and an artifact's logs and spans by artifact ID.
// Only records with an id below Before go, which is the newer import's
// first (ImportResult.FirstID).
type ReplaceRequest struct {
	JobIDs      []string `json:"job_ids,omitempty"`
	JobSpans    []string `json:"job_spans,omitempty"`
	Roots       []string `json:"roots,omitempty"`
	ArtifactIDs []string `json:"artifact_ids,omitempty"`
	Before      int64    `json:"before"`
}

// ReplaceResult is how many records a ReplaceRequest deleted.
type ReplaceResult struct {
	Removed int64 `json:"removed"`
}

// ErrStopUnsupported is RequestStop's answer from a serve older than the
// stop request: the caller can only end its process.
var ErrStopUnsupported = errors.New("this serve predates the stop request")

// RequestStop asks the serve answering on path to stop, and returns once it
// has taken the request: serve then closes as on Ctrl-C. A serve inside
// 'loghorn run -serve' refuses, with an error naming why.
func RequestStop(path string) error {
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://loghorn"+StopPath, nil)
	if err != nil {
		return err
	}
	resp, err := Client(path).Do(req)
	if err != nil {
		var op *net.OpError
		if errors.As(err, &op) && op.Op == "dial" {
			return fmt.Errorf("%w (no answer on %s)", ErrNotRunning, path)
		}
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed {
		return fmt.Errorf("%s: %w", path, ErrStopUnsupported)
	}
	if resp.StatusCode != http.StatusAccepted {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("%s: serve refused to stop: %s", path, strings.TrimSpace(string(msg)))
	}
	return nil
}

// Probe asks the serve on path for its session. Nothing answering is
// ErrNotRunning (errors.Is); a serve that answers badly is another error.
func Probe(path string) (Session, error) {
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://loghorn/api/session", nil)
	if err != nil {
		return Session{}, err
	}
	resp, err := Client(path).Do(req)
	if err != nil {
		var op *net.OpError
		if errors.As(err, &op) && op.Op == "dial" {
			return Session{}, fmt.Errorf("%w (no answer on %s)", ErrNotRunning, path)
		}
		return Session{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Session{}, fmt.Errorf("%s: /api/session answered %s", path, resp.Status)
	}
	var s Session
	if err := json.NewDecoder(resp.Body).Decode(&s); err != nil {
		return Session{}, fmt.Errorf("%s: /api/session: %w", path, err)
	}
	return s, nil
}
