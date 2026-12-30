package shipper

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"

	"github.com/jimbeveridge/loghorn/internal/sock"
)

// maxErrText bounds the serve error text an import error carries.
const maxErrText = 512

// Stream is one stored import in flight: an NDJSON body written through a
// pipe into a POST to serve's socket. Unlike the run shipper it blocks: Line
// and Span wait while serve isn't reading, so nothing is dropped, and a
// broken connection or a refusal comes back as the next call's error.
type Stream struct {
	mu   sync.Mutex // serializes writers
	pw   *io.PipeWriter
	done chan struct{}
	res  sock.ImportResult
	err  error // set before done closes
}

// Import starts the request on the socket at sockPath and sends the header.
func Import(sockPath string, h sock.ImportHeader) (*Stream, error) {
	head, err := json.Marshal(h)
	if err != nil {
		return nil, err
	}
	pr, pw := io.Pipe()
	body := io.MultiReader(bytes.NewReader(append(head, '\n')), pr)
	req, err := http.NewRequest(http.MethodPost, "http://loghorn"+sock.ImportPath, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-ndjson")
	s := &Stream{pw: pw, done: make(chan struct{})}
	go func() {
		defer close(s.done)
		s.res, s.err = doImport(sock.ClientWait(sockPath, 0), req)
		// Whatever ended the request, a writer still blocked gets the error.
		if s.err != nil {
			pr.CloseWithError(s.err)
		} else {
			pr.CloseWithError(errors.New("import already answered"))
		}
	}()
	return s, nil
}

// ErrRefused is in the error of an import serve answered with an error
// status (a refusal), as opposed to one whose connection broke.
var ErrRefused = errors.New("serve answered")

func doImport(c *http.Client, req *http.Request) (sock.ImportResult, error) {
	var res sock.ImportResult
	err := answer(c, req, "import", &res)
	return res, err
}

// Replace asks the serve on sockPath to delete the earlier copies q names,
// and returns how many records it deleted. It waits as long as that takes:
// serve rewrites the archives that hold them.
func Replace(sockPath string, q sock.ReplaceRequest) (int64, error) {
	b, err := json.Marshal(q)
	if err != nil {
		return 0, err
	}
	req, err := http.NewRequest(http.MethodPost, "http://loghorn"+sock.ReplacePath, bytes.NewReader(b))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	var res sock.ReplaceResult
	err = answer(sock.ClientWait(sockPath, 0), req, "replace", &res)
	return res.Removed, err
}

// answer does req and decodes serve's 200 into res; another status is
// ErrRefused with serve's text. what starts every error.
func answer(c *http.Client, req *http.Request, what string, res any) error {
	resp, err := c.Do(req)
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	if resp.StatusCode != http.StatusOK {
		t := strings.TrimSpace(string(b))
		if len(t) > maxErrText {
			t = t[:maxErrText]
		}
		return fmt.Errorf("%s: %w %d: %s", what, ErrRefused, resp.StatusCode, t)
	}
	if err := json.Unmarshal(b, res); err != nil {
		return fmt.Errorf("%s: bad answer: %w", what, err)
	}
	return nil
}

// Line sends one log line (a plain or JSON line, without its newline). It
// blocks while serve isn't reading.
func (s *Stream) Line(rec []byte) error {
	b, err := json.Marshal(struct {
		Line string `json:"line"`
	}{string(rec)})
	if err != nil {
		return err
	}
	return s.write(b)
}

// Span sends one span line (a JSON object, as the OTLP receiver writes them).
func (s *Stream) Span(line []byte) error {
	b, err := json.Marshal(struct {
		Span json.RawMessage `json:"span"`
	}{line})
	if err != nil {
		return err
	}
	return s.write(b)
}

func (s *Stream) write(b []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.pw.Write(append(b, '\n'))
	return s.failure(err)
}

// failure returns the request's own error in place of the pipe's, when the
// request has ended with one.
func (s *Stream) failure(err error) error {
	if err == nil {
		return nil
	}
	// The pipe only fails once the request has ended (its reader is closed
	// after s.err is set), so this wait is short.
	<-s.done
	if s.err != nil {
		return s.err
	}
	return err
}

// Close ends the body and waits for serve's answer.
func (s *Stream) Close() (sock.ImportResult, error) {
	s.mu.Lock()
	s.pw.Close()
	s.mu.Unlock()
	<-s.done
	return s.res, s.err
}
