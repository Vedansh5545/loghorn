package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jimbeveridge/loghorn/internal/export"
	"github.com/jimbeveridge/loghorn/internal/store"
)

// DefaultSQLLimit is how many rows a SQL answer has when the request names
// no limit.
const DefaultSQLLimit = 1000

// MaxSQLLimit is the most rows a SQL answer may ask for: serve holds every
// row, and the encoded answer, in memory outside DuckDB's memory limit.
const MaxSQLLimit = 100000

// DefaultSQLMaxCell is how many bytes of one value a SQL answer has when
// the request names no max_cell: a record's raw line or attributes is often
// over a kilobyte, and an agent that selects them by accident should not
// fill its context.
const DefaultSQLMaxCell = 500

// DefaultSQLMaxBytes is about how many bytes a SQL answer has when the
// request names no max_bytes: rows past it are left out.
const DefaultSQLMaxBytes = 64 << 10

type sqlRequest struct {
	SQL    string `json:"sql"`
	Format string `json:"format"`
	Limit  int    `json:"limit"`
	// MaxCell and MaxBytes cap the answer's text: absent is the default
	// (DefaultSQLMaxCell, DefaultSQLMaxBytes), 0 is no cap.
	MaxCell  *int `json:"max_cell"`
	MaxBytes *int `json:"max_bytes"`
	// TimeoutMS bounds the query: 0 is store.SQLTimeout, at most
	// store.MaxSQLTimeout.
	TimeoutMS int64 `json:"timeout_ms"`
	// Tests is the mode: logs, spans and loghorn.instances hold test
	// records and processes when set, app ones otherwise.
	Tests bool `json:"tests"`
	// BaseBranch is the repo's base branch ("" for main).
	BaseBranch string `json:"base_branch"`
}

// sql answers POST /api/sql: one read-only query over the table model (see
// 'loghorn help query sql'), its rows in format (default tsv), at most limit of them
// (default DefaultSQLLimit) with X-Loghorn-Note saying so when more matched.
// Each text value is cut to max_cell bytes and rows past about max_bytes of
// answer are left out (capCells, capBytes), with a note for each.
// The tables hold the request's mode (tests) only; a query with no rows
// gets a note when its mode has no records and the other has (modeHint).
// It is served on serve's unix socket only: the page's SQL goes to
// /api/sql/view, whose limits a request can't raise.
func (s *server) sql(w http.ResponseWriter, r *http.Request) {
	if !onUnixSocket(r) {
		writeError(w, http.StatusForbidden, "SQL is answered only on serve's socket; use 'loghorn query -sql'")
		return
	}
	var req sqlRequest
	if err := decode(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	if strings.TrimSpace(req.SQL) == "" {
		writeError(w, http.StatusBadRequest, "sql is required")
		return
	}
	f := export.TSV
	if req.Format != "" {
		var err error
		if f, err = export.ParseFormat(req.Format); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	switch {
	case req.Limit < 0:
		writeError(w, http.StatusBadRequest, "limit must be at least 1")
		return
	case req.Limit > MaxSQLLimit:
		writeError(w, http.StatusBadRequest, fmt.Sprintf("limit must be at most %d", MaxSQLLimit))
		return
	case req.Limit == 0:
		req.Limit = DefaultSQLLimit
	}
	maxCell, maxBytes := DefaultSQLMaxCell, DefaultSQLMaxBytes
	if req.MaxCell != nil {
		maxCell = *req.MaxCell
	}
	if req.MaxBytes != nil {
		maxBytes = *req.MaxBytes
	}
	if maxCell < 0 || maxBytes < 0 {
		writeError(w, http.StatusBadRequest, "max_cell and max_bytes must be at least 0 (0: no cap)")
		return
	}
	timeout := time.Duration(req.TimeoutMS) * time.Millisecond
	switch {
	case req.TimeoutMS < 0 || timeout > store.MaxSQLTimeout:
		writeError(w, http.StatusBadRequest, fmt.Sprintf("timeout must be between 0 and %v (0: %v)", store.MaxSQLTimeout, store.SQLTimeout))
		return
	case timeout == 0:
		timeout = store.SQLTimeout
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	favs, favNote := s.sqlFavorites(req.Tests)
	res, err := s.o.Store.SQL(ctx, req.SQL, req.Limit, favs, store.SQLOptions{Tests: req.Tests, BaseBranch: req.BaseBranch})
	if err != nil {
		if errors.Is(err, store.ErrSQLBusy) && ctx.Err() == context.DeadlineExceeded {
			// App and test data are two models, and a saved field setting or
			// favorite makes another.
			err = fmt.Errorf("the query didn't start: it waited %v for another one to end, on test data or on tables that changed since. "+
				"Run it again, or pass -timeout (at most %v)", timeout, store.MaxSQLTimeout)
		} else if errors.Is(err, context.DeadlineExceeded) || ctx.Err() == context.DeadlineExceeded {
			// Both bound what is read: seq is _id itself, and time is the
			// stored _ts column, so a scan prunes by either.
			err = fmt.Errorf("the query ran longer than %v and was stopped. Narrow it: name only the columns you need, and bound seq "+
				"by arrival day (WHERE seq >= ((SELECT max(seq) FROM spans) >> 32) << 32 reads only today's records) or time (WHERE time >= now() - INTERVAL 1 HOUR). "+
				"Or pass -timeout (at most %v)", timeout, store.MaxSQLTimeout)
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	cuts := capCells(res.Rows, maxCell) // before capBytes, which measures the cut text
	kept, err := capBytes(f, res.Columns, res.Rows, maxBytes)
	byteCut := err == nil && len(kept) < len(res.Rows)
	if byteCut {
		res.Rows, res.Truncated = kept, false // the byte note says it
	}
	cut := 0
	for _, n := range cuts[:len(res.Rows)] {
		cut += n
	}
	var b bytes.Buffer
	if err == nil {
		err = export.WriteRows(&b, f, res.Columns, res.Rows)
	}
	if err != nil {
		code := http.StatusInternalServerError
		if errors.Is(err, export.ErrUnsupported) {
			code = http.StatusBadRequest
		}
		writeError(w, code, err.Error())
		return
	}
	w.Header().Set("Content-Type", f.ContentType())
	w.Header().Set("Cache-Control", "no-store")
	var notes []string
	if res.Truncated {
		notes = append(notes, fmt.Sprintf("showing the first %d rows; add a LIMIT or pass -limit for more", len(res.Rows)))
	}
	if byteCut {
		notes = append(notes, fmt.Sprintf("showing the first %d rows, about %d bytes; select fewer or narrower columns, or pass -max-bytes 0 for all", len(res.Rows), maxBytes))
	}
	if cut > 0 {
		notes = append(notes, fmt.Sprintf("%d values cut to %d bytes; pass -max-cell 0 to see them whole", cut, maxCell))
	}
	if favNote != "" {
		notes = append(notes, favNote)
	}
	if len(res.Rows) == 0 {
		if h := s.modeHint(r.Context(), req.Tests, "drop -tests", "add -tests"); h != "" {
			notes = append(notes, h)
		}
	}
	if len(notes) > 0 {
		w.Header().Set("X-Loghorn-Note", strings.Join(notes, "; "))
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(b.Bytes())
}

// modeHint is the note for an answer with no rows in mode tests when that
// mode holds no records at all and the other mode does ("" otherwise): app
// and test records are kept apart, so a query in the empty mode finds
// nothing. A mode that has records gets no hint: its empty answer is the
// query's own (a filter that matched nothing), not the wrong mode. toApp and
// toTests are how the caller switches mode: -sql by its flag, a page query by
// its link.
func (s *server) modeHint(ctx context.Context, tests bool, toApp, toTests string) string {
	if s.o.Store.HasMode(ctx, tests) || !s.o.Store.HasMode(ctx, !tests) {
		return ""
	}
	if tests {
		return "there are no test records; app records are separate: " + toApp
	}
	return "there are no app records; test records are separate: " + toTests
}

// capCells cuts every text value of rows (a string, or JSON text) longer
// than max bytes to its first max bytes, at a UTF-8 boundary, followed by
// "…[+N bytes]" for the bytes left out, and reports how many it cut in each
// row. A cut JSON value becomes a string: its text no longer parses. max 0
// cuts none.
func capCells(rows [][]any, max int) []int {
	n := make([]int, len(rows))
	if max == 0 {
		return n
	}
	for r, row := range rows {
		for i, v := range row {
			var s string
			switch x := v.(type) {
			case string:
				s = x
			case json.RawMessage:
				s = string(x)
			default:
				continue
			}
			if len(s) <= max {
				continue
			}
			end := max
			for end > 0 && !utf8.RuneStart(s[end]) {
				end--
			}
			row[i] = fmt.Sprintf("%s…[+%d bytes]", s[:end], len(s)-end)
			n[r]++
		}
	}
	return n
}

// capBytes is the leading rows of rows whose answer in format f stays within
// about max bytes (each row measured as f writes it alone, less the header),
// and always the first row. max 0 keeps every row.
func capBytes(f export.Format, cols []string, rows [][]any, max int) ([][]any, error) {
	if max == 0 || len(rows) == 0 {
		return rows, nil
	}
	var b bytes.Buffer
	if err := export.WriteRows(&b, f, cols, nil); err != nil {
		return nil, err
	}
	header := b.Len()
	total := header
	for i := range rows {
		b.Reset()
		if err := export.WriteRows(&b, f, cols, rows[i:i+1]); err != nil {
			return nil, err
		}
		total += b.Len() - header
		if total > max && i > 0 {
			return rows[:i], nil
		}
	}
	return rows, nil
}
