package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jimbeveridge/loghorn/internal/export"
	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/store"
	"github.com/jimbeveridge/loghorn/internal/trace"
)

// viewRequest is the body of POST /api/view.
type viewRequest struct {
	View       string   `json:"view"`                  // "trace" | "aggregate"
	Format     string   `json:"format"`                // "" = tsv
	IDs        []string `json:"ids,omitempty"`         // IDs or prefixes
	SQL        string   `json:"sql,omitempty"`         // socket only: picks traces
	Tests      bool     `json:"tests,omitempty"`       // -sql's tables only
	BaseBranch string   `json:"base_branch,omitempty"` // as /api/sql
	TimeoutMS  int64    `json:"timeout_ms,omitempty"`  // 0 = store.SQLTimeout
	// Query is an Aggregate URL's query, exactly as the page posts it to
	// /api/aggregate; it is kept as sent, so both parse the same bytes (a
	// named field: query.Query's UnmarshalJSON would swallow the others).
	Query json.RawMessage `json:"query,omitempty"`
}

// viewFormats are the formats the views export.
var viewFormats = []export.Format{export.TSV, export.CSV, export.MD, export.JSON, export.JSONL}

// view answers POST /api/view: the Trace or Aggregate view of a set of
// traces, exported in a format. The traces come from exactly one source:
// ids (IDs or unique prefixes, resolved as /api/traces/resolve does), sql (a
// query over -sql's tables, in tests' mode, returning a trace_id column; on
// the socket only), or, for the aggregate only, query (an Aggregate URL's:
// the traces /api/aggregate merges for it, in its focus's mode). Traces
// named by ids or sql are read whole, in both modes and every app. Every
// export merges or lists its traces in trace ID order, so a page query and
// the IDs it picked export the same text.
//
// 200: the body, with what it leaves out or how the set was found in
// X-Loghorn-Note. 400 with "usage":true for the caller's mistakes (view,
// format, source, prefix, trace_id column, a set over trace.AggCap); a
// query's refusals as /api/aggregate answers them; 403 for sql off the
// socket; 404 when nothing matched; 400 on the deadline.
func (s *server) view(w http.ResponseWriter, r *http.Request) {
	var req viewRequest
	if err := decode(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	hasSQL := strings.TrimSpace(req.SQL) != ""
	hasQuery := len(req.Query) > 0 && string(req.Query) != "null"
	if hasSQL && !onUnixSocket(r) {
		writeError(w, http.StatusForbidden, "SQL is answered only on serve's socket; use 'loghorn query -sql'")
		return
	}
	if req.View != "trace" && req.View != "aggregate" {
		writeUsage(w, fmt.Sprintf("-view is trace or aggregate, not %q", req.View))
		return
	}
	f := export.TSV
	if req.Format != "" {
		f = export.Format(req.Format)
		if !slices.Contains(viewFormats, f) {
			writeUsage(w, "-view prints tsv, csv, md, json or jsonl, not "+req.Format)
			return
		}
	}
	const missing = "give the traces: trace IDs or a -sql query"
	sources := 0
	for _, has := range []bool{hasSQL, len(req.IDs) > 0, hasQuery} {
		if has {
			sources++
		}
	}
	switch {
	case sources > 1:
		writeUsage(w, "give the traces one way: trace IDs, a -sql query or an Aggregate URL's query, not more than one")
		return
	case hasQuery && req.View != "aggregate":
		writeUsage(w, "a query picks the traces of the aggregate view only; the trace view takes trace IDs")
		return
	case sources == 0:
		writeUsage(w, missing)
		return
	}
	timeout := time.Duration(req.TimeoutMS) * time.Millisecond
	switch {
	case req.TimeoutMS < 0 || timeout > store.MaxSQLTimeout:
		writeUsage(w, fmt.Sprintf("timeout must be between 0 and %v (0: %v)", store.MaxSQLTimeout, store.SQLTimeout))
		return
	case timeout == 0:
		timeout = store.SQLTimeout
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	// fail writes err, as the deadline's text when the export ran out of
	// time (whatever the error the stopped read returned).
	fail := func(err error) {
		if errors.Is(err, context.DeadlineExceeded) || ctx.Err() == context.DeadlineExceeded {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("the export ran longer than %v and was stopped; pass -timeout (at most %v)", timeout, store.MaxSQLTimeout))
			return
		}
		writeResolveError(w, err)
	}

	var notes []string
	var ids []string // sorted
	switch {
	case hasQuery:
		q, sch, ok := s.parseQuery(w, r, req.Query, aggregatePre)
		if !ok {
			return
		}
		op, ok, err := s.aggregateOp(ctx, sch, q, true)
		if err == nil && ctx.Err() != nil {
			err = ctx.Err() // a read cut short by the deadline is no answer
		}
		switch {
		case err != nil:
			fail(err)
		case !ok:
			writeError(w, http.StatusNotFound, "no traces match")
		default:
			writeOperation(w, f, op, nil)
		}
		return
	case hasSQL:
		favs, favNote := s.sqlFavorites(req.Tests)
		picked, matched, err := s.o.Store.SQLTraceIDs(ctx, req.SQL, favs, store.SQLOptions{Tests: req.Tests, BaseBranch: req.BaseBranch}, trace.AggCap)
		switch {
		case errors.Is(err, store.ErrNoTraceID):
			writeUsage(w, err.Error())
			return
		case err != nil && ctx.Err() == nil && !errors.Is(err, context.DeadlineExceeded):
			writeError(w, http.StatusBadRequest, err.Error()) // the query's own error, as /api/sql
			return
		case err != nil:
			fail(err)
			return
		case len(picked) == 0:
			writeError(w, http.StatusNotFound, "the query picked no traces")
			return
		case matched > trace.AggCap || len(picked) > trace.AggCap:
			fail(tooManyTraces(matched))
			return
		}
		ids = picked
		slices.Sort(ids)
		notes = append(notes, "-sql picked "+count(len(ids), "trace", "traces"))
		if favNote != "" {
			notes = append(notes, favNote)
		}
	default:
		prefixes, err := trace.ParsePrefixes(req.IDs)
		if err != nil {
			fail(err)
			return
		}
		if len(prefixes) == 0 {
			writeUsage(w, missing)
			return
		}
		if ids, err = s.resolvePrefixes(ctx, prefixes); err != nil {
			fail(err)
			return
		}
		if note := resolutionNote(prefixes, ids); note != "" {
			notes = append(notes, note)
		}
	}

	if req.View == "aggregate" {
		recs, err := s.o.Store.TracesRecords(ctx, ids)
		if err == nil && ctx.Err() != nil {
			err = ctx.Err()
		}
		if err != nil {
			fail(err)
			return
		}
		op, ok := trace.Aggregate(recs, trace.AggOptions{TraceIDs: ids})
		if !ok {
			writeError(w, http.StatusNotFound, "none of those traces has a span to merge")
			return
		}
		writeOperation(w, f, op, notes)
		return
	}
	ts, empty, err := s.viewTraces(ctx, ids)
	var b bytes.Buffer
	if err == nil {
		notes = append(notes, export.TraceNotes(ts)...)
		for _, id := range empty {
			notes = append(notes, "no records for "+id)
		}
		err = export.WriteTraces(&b, f, ts)
	}
	if err == nil && ctx.Err() != nil {
		err = ctx.Err() // a read cut short by the deadline is no answer
	}
	if err != nil {
		fail(err)
		return
	}
	writeView(w, f, b.Bytes(), notes)
}

// writeOperation answers op exported in f, its notes after notes.
func writeOperation(w http.ResponseWriter, f export.Format, op trace.Operation, notes []string) {
	var b bytes.Buffer
	if err := export.WriteOperation(&b, f, op); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeView(w, f, b.Bytes(), append(notes, export.OperationNotes(op)...))
}

// writeView answers 200 with body in f, notes in X-Loghorn-Note.
func writeView(w http.ResponseWriter, f export.Format, body []byte, notes []string) {
	w.Header().Set("Content-Type", f.ContentType())
	w.Header().Set("Cache-Control", "no-store")
	if len(notes) > 0 {
		w.Header().Set("X-Loghorn-Note", strings.Join(notes, "; "))
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

// writeUsage answers 400 with "usage":true: the caller's mistake.
func writeUsage(w http.ResponseWriter, msg string) {
	writeJSON(w, http.StatusBadRequest, map[string]any{"error": msg, "usage": true})
}

// viewTraces reads the traces ids names in one read and builds each, ordered
// by start, then trace ID; empty is the IDs with no records.
func (s *server) viewTraces(ctx context.Context, ids []string) (ts []trace.Trace, empty []string, err error) {
	recs, err := s.o.Store.TracesRecords(ctx, ids)
	if err != nil {
		return nil, nil, err
	}
	groups := map[string][]record.Record{}
	for _, r := range recs {
		tid, _ := record.TraceRef(r.Fields)
		groups[tid] = append(groups[tid], r)
	}
	ts = []trace.Trace{}
	for _, id := range ids {
		t, ok := trace.Build(groups[id], id, trace.Limit)
		delete(groups, id)
		if !ok {
			empty = append(empty, id)
			continue
		}
		ts = append(ts, t)
	}
	slices.SortStableFunc(ts, func(a, b trace.Trace) int {
		if c := a.Start.Compare(b.Start); c != 0 {
			return c
		}
		return strings.Compare(a.TraceID, b.TraceID)
	})
	return ts, empty, nil
}

// resolutionNote is "<n> prefixes → <m> traces" when some prefix was
// shorter than the ID it matched, else "".
func resolutionNote(prefixes, ids []string) string {
	full := map[string]bool{}
	for _, id := range ids {
		full[id] = true
	}
	for _, p := range prefixes {
		if !full[p] {
			return count(len(prefixes), "prefix", "prefixes") + " → " + count(len(ids), "trace", "traces")
		}
	}
	return ""
}

// count is n and the noun for it.
func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}
