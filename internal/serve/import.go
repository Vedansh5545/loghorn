package serve

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/jimbeveridge/loghorn/internal/duckstore"
	"github.com/jimbeveridge/loghorn/internal/ingest"
	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/recorder"
	"github.com/jimbeveridge/loghorn/internal/sock"
	"github.com/jimbeveridge/loghorn/internal/store"
)

// importLine is one body line after the header: a log line or a span.
type importLine struct {
	Line *string         `json:"line"`
	Span json.RawMessage `json:"span"`
}

// handleImport stores an import's lines and spans through one import request
// (store.ImportRequest: the engine's import sink, never the live writer's
// queue, so nothing is skipped and live records don't wait). The answer
// follows the sink's commit (ImportRequest.Flush), so a client that asks again
// right after the 200 sees what was stored; records the sink refused for
// their own data count as skipped. Only the socket mounts it.
func (s *Server) handleImport(w http.ResponseWriter, r *http.Request) {
	if s.memory {
		http.Error(w, "serve's store is in memory only ("+s.memoryWhy+"); not importing, as the records would be lost when it stops", http.StatusServiceUnavailable)
		return
	}
	br := bufio.NewReader(r.Body)
	first, err := readBodyLine(br)
	if err != nil && len(first) == 0 {
		http.Error(w, "import: no header line", http.StatusBadRequest)
		return
	}
	var h sock.ImportHeader
	if err := json.Unmarshal(first, &h); err != nil {
		http.Error(w, "import: bad header line: "+err.Error(), http.StatusBadRequest)
		return
	}
	// Decode over serve's own settings, as a run's input is (router.recorderFor).
	in := s.o.Config.Input
	if len(h.Input) > 0 {
		try := in
		if json.Unmarshal(h.Input, &try) == nil {
			in = try
		}
	}
	req, err := s.st.BeginImport()
	if err != nil {
		http.Error(w, "import: "+err.Error(), http.StatusServiceUnavailable)
		return
	}
	defer req.End()
	rec := recorder.New(recorder.Options{
		Import: req, Input: in, Live: true, Now: s.o.Now,
		App: h.App, RunID: h.RunID, Attrs: h.Attrs, Ref: h.RefTime,
	})
	var res sock.ImportResult
	for {
		raw, rerr := readBodyLine(br)
		if len(bytes.TrimSpace(raw)) > 0 {
			s.importOne(rec, req, h, raw, &res)
		}
		if rerr != nil {
			if !errors.Is(rerr, io.EOF) {
				// The client went away or the body broke: what was read is
				// kept, and there is nobody to answer.
				if _, err := req.Flush(); err != nil {
					s.logf("import of run %s: storing failed: %s", h.RunID, firstLine(err))
				}
				s.logf("import of run %s ended early: %v", h.RunID, rerr)
				return
			}
			break
		}
	}
	refused, err := req.Flush()
	if err != nil {
		http.Error(w, "import: storing failed: "+firstLine(err), http.StatusInternalServerError)
		return
	}
	res.Skipped += refused
	res.FirstID = req.FirstID()
	app, tests, err := req.Modes()
	if err != nil {
		// Everything is stored, so the answer is still a 200.
		s.logf("import of run %s: counting its test data failed: %s", h.RunID, firstLine(err))
		res.Uncounted = true
	}
	res.App = sock.ModeCount{Records: app.Logs, Spans: app.Spans}
	res.Tests = sock.ModeCount{Records: tests.Logs, Spans: tests.Spans}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(res)
}

// handleReplace deletes the earlier copies of GitHub jobs and artifacts an
// import stored again. Only the socket mounts it.
func (s *Server) handleReplace(w http.ResponseWriter, r *http.Request) {
	if s.memory {
		http.Error(w, "serve's store is in memory only ("+s.memoryWhy+"); it holds no earlier import", http.StatusServiceUnavailable)
		return
	}
	var q sock.ReplaceRequest
	if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
		http.Error(w, "replace: "+err.Error(), http.StatusBadRequest)
		return
	}
	n, err := s.st.RemoveReplaced(duckstore.Replaced{JobIDs: q.JobIDs, JobSpans: q.JobSpans, Roots: q.Roots, ArtifactIDs: q.ArtifactIDs, Before: q.Before})
	if err != nil {
		s.logf("removing replaced records failed: %s", firstLine(err))
		http.Error(w, "replace: "+firstLine(err), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(sock.ReplaceResult{Removed: n})
}

// importOne stores one body line.
func (s *Server) importOne(rec *recorder.Recorder, req *store.ImportRequest, h sock.ImportHeader, raw []byte, res *sock.ImportResult) {
	var l importLine
	if err := json.Unmarshal(raw, &l); err != nil {
		res.Skipped++
		return
	}
	switch {
	case len(l.Span) > 0:
		sp, ok := record.NormalizeSpan(l.Span)
		if !ok {
			res.Skipped++
			return
		}
		req.Add(sp, s.o.Now())
		res.Spans++
	case l.Line != nil:
		if strings.TrimSpace(*l.Line) == "" {
			res.Skipped++
			return
		}
		rec.Line(ingest.TagRecord([]byte(*l.Line), "", h.RunID, h.Attrs))
		res.Records++
	default:
		res.Skipped++
	}
}

// readBodyLine reads one line of any length, without its newline. The error
// is io.EOF with the last line (which may have no newline) or the read's own.
func readBodyLine(br *bufio.Reader) ([]byte, error) {
	line, err := br.ReadBytes('\n')
	return bytes.TrimRight(line, "\r\n"), err
}

// firstLine is the first line of err's text.
func firstLine(err error) string {
	m, _, _ := strings.Cut(err.Error(), "\n")
	return m
}
