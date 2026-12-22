package serve

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/jimbeveridge/loghorn/internal/ingest"
	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/recorder"
	"github.com/jimbeveridge/loghorn/internal/sock"
)

// importLine is one body line after the header: a log line or a span.
type importLine struct {
	Line *string         `json:"line"`
	Span json.RawMessage `json:"span"`
}

// handleImport stores an import's lines and spans. Everything goes through
// AddWait (the importer has no other copy to retry from, and a skipped record
// is lost), and the answer follows Store.Flush, so a client that asks again
// right after the 200 sees what was stored. Only the socket mounts it.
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
	rec := recorder.New(recorder.Options{
		Store: s.st, Input: in, Live: true, Now: s.o.Now,
		App: h.App, RunID: h.RunID, Attrs: h.Attrs, Wait: true,
	})
	var res sock.ImportResult
	for {
		raw, rerr := readBodyLine(br)
		if len(bytes.TrimSpace(raw)) > 0 {
			s.importOne(rec, h, raw, &res)
		}
		if rerr != nil {
			if !errors.Is(rerr, io.EOF) {
				// The client went away or the body broke: what was read is
				// kept, and there is nobody to answer.
				s.st.Flush()
				s.logf("import of run %s ended early: %v", h.RunID, rerr)
				return
			}
			break
		}
	}
	s.st.Flush()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(res)
}

// importOne stores one body line.
func (s *Server) importOne(rec *recorder.Recorder, h sock.ImportHeader, raw []byte, res *sock.ImportResult) {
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
		s.st.AddWait(sp, s.o.Now())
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
