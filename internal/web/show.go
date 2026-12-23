package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/jimbeveridge/loghorn/internal/query"
	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/schema"
	"github.com/jimbeveridge/loghorn/internal/store"
)

// The page's own views, which /api/query doesn't know.
const (
	viewTrace     = "trace"
	viewAggregate = "aggregate"
	viewSQL       = "sql"
)

// maxTraceIDs is the most traces the Trace view shows (MAX_IDS in
// viewstate.js).
const maxTraceIDs = 20

// showWait is how long show waits for the page to take a view. A var so
// tests can shorten it.
var showWait = 2 * time.Second

// holdFor is how long a held view waits for the page it was held for: a
// browser's start and the page's first load.
const holdFor = 60 * time.Second

// pageHub is the pages holding /api/events and the views offered to them. A
// view is offered to one page, by id, and the page takes it with
// POST /api/show/{id}. An offer is taken or withdrawn, never both, so a view
// the caller then opens in a new tab can't appear on a slow page too.
type pageHub struct {
	mu     sync.Mutex
	pages  []openPage // one per open stream, the last used last
	offers map[string]*offer
	held   map[string]heldView
}

// heldView is a view kept for a page that is about to load, by an id only
// that page is given. So a view reaches a page that isn't open yet without a
// long URL, and the page can tell it from a link, which must not run SQL.
type heldView struct {
	url   string
	until time.Time
}

type openPage struct {
	ids  chan string // the ids of the views offered to it
	used int64       // when the user last turned to it, by the page's clock; 0 never
}

type offer struct {
	url   string
	taken chan takeRequest // buffered: take never blocks
}

// takeRequest is the page's answer to an offer. Busy refuses it: the page
// holds edits that showing the view would lose. Hidden says the page is in a
// background tab or a covered window. Stale says that it was served by an
// earlier serve, so it will load the view's URL afresh.
type takeRequest struct {
	Busy   bool `json:"busy"`
	Hidden bool `json:"hidden"`
	Stale  bool `json:"stale"`
}

// join adds the stream of a page last used at used and returns the channel
// its offers' ids come on. Pages rank by use, not by when they connect: every
// stream reconnects in any order after serve restarts, and a tab that only
// became visible wasn't used.
func (h *pageHub) join(used int64) chan string {
	c := make(chan string, 8) // several clients may offer at once
	h.mu.Lock()
	defer h.mu.Unlock()
	i := len(h.pages)
	for i > 0 && h.pages[i-1].used > used {
		i--
	}
	h.pages = slices.Insert(h.pages, i, openPage{ids: c, used: used})
	return c
}

func (h *pageHub) leave(c chan string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pages = slices.DeleteFunc(h.pages, func(p openPage) bool { return p.ids == c })
}

// offer offers url to the last used page and waits up to wait for its
// answer. It is false when no page is open or none answered.
func (h *pageHub) offer(ctx context.Context, url string, wait time.Duration) (takeRequest, bool) {
	id, o := newInstance(), &offer{url: url, taken: make(chan takeRequest, 1)}
	h.mu.Lock()
	sent := false
	if n := len(h.pages); n > 0 {
		select {
		case h.pages[n-1].ids <- id:
			sent = true
		default: // its last offers are still unread: the stream is stuck
		}
	}
	if sent {
		if h.offers == nil {
			h.offers = map[string]*offer{}
		}
		h.offers[id] = o
	}
	h.mu.Unlock()
	if !sent {
		return takeRequest{}, false
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case t := <-o.taken:
		return t, true
	case <-timer.C:
	case <-ctx.Done():
	}
	h.mu.Lock()
	delete(h.offers, id)
	h.mu.Unlock()
	select {
	case t := <-o.taken: // taken just before it was withdrawn
		return t, true
	default:
		return takeRequest{}, false
	}
}

// take answers the offer id with t and returns the URL to show: "" for a page
// that is busy, a held view's for one that is stale. An id may also be a held
// view's, which is given once. It is false when there is no such view, or it
// was withdrawn or held too long.
func (h *pageHub) take(id string, t takeRequest, now time.Time) (string, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if v, ok := h.held[id]; ok {
		delete(h.held, id)
		return v.url, now.Before(v.until)
	}
	o, ok := h.offers[id]
	if !ok {
		return "", false
	}
	delete(h.offers, id)
	o.taken <- t
	switch {
	case t.Busy:
		return "", true
	case t.Stale:
		return h.holdLocked(o.url, now), true
	}
	return o.url, true
}

// hold keeps the view url for the page that opens the URL it returns, once
// and within holdFor.
func (h *pageHub) hold(url string, now time.Time) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.holdLocked(url, now)
}

func (h *pageHub) holdLocked(url string, now time.Time) string {
	maps.DeleteFunc(h.held, func(_ string, v heldView) bool { return !now.Before(v.until) })
	if h.held == nil {
		h.held = map[string]heldView{}
	}
	id := newInstance()
	h.held[id] = heldView{url: url, until: now.Add(holdFor)}
	return "/?show=" + id
}

// takeShow answers POST /api/show/{id}, the page taking (or, busy, refusing)
// a view offered on its stream, or one held for the /?show= URL it was opened
// with: the page URL to show, "" when it refused. A view no longer on offer
// is a 410, and the page then stays as it is.
func (s *server) takeShow(w http.ResponseWriter, r *http.Request) {
	var t takeRequest
	if err := decode(r, &t); err != nil {
		writeError(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	u, ok := s.pages.take(r.PathValue("id"), t, s.o.Now())
	if !ok {
		writeError(w, http.StatusGone, "this view is no longer on offer")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"url": u})
}

// traceRow is the Trace view's own row in the page's q.
type traceRow struct {
	IDs []string `json:"ids"`
	Op  string   `json:"op"`
}

// shownJSON is POST /api/show's answer: what the view selects and where it
// went, but none of its records.
type shownJSON struct {
	URL     string `json:"url"` // host-less: "/?q=…"
	App     string `json:"app"`
	Scope   string `json:"scope"` // the focus's facets as text, "" for none
	Tests   bool   `json:"tests"`
	Matched int    `json:"matched"` // records selected; the rows of a SQL view
	// Of a SQL view: whether its rows were cut, and its columns' names.
	Truncated bool     `json:"truncated,omitempty"`
	Columns   []string `json:"columns,omitempty"`
	// Shown: an open page took the view. Hidden: that page is in a background
	// tab or a covered window. Busy: the page refused it, to keep edits.
	Shown  bool     `json:"shown"`
	Hidden bool     `json:"hidden"`
	Busy   bool     `json:"busy"`
	Notes  []string `json:"notes"`
	// Open is what to open in the browser in place of URL when no page took a
	// SQL view: the page that URL opens would wait for Apply.
	Open string `json:"open,omitempty"`
}

// show answers POST /api/show: the body is the page's q (a query, whose view
// may also be trace, with "trace": {"ids": […]}, aggregate, or sql, see
// showSQL) with the request's focus. It validates the query, counts what it selects and shows
// the view on the last used open page. When no page takes it, the caller
// opens the URL: serve never starts a browser. It is served on the unix
// socket only, so a web page can't drive the view.
func (s *server) show(w http.ResponseWriter, r *http.Request) {
	if !onUnixSocket(r) {
		writeError(w, http.StatusForbidden, "views are shown only through serve's socket; use 'loghorn mcp'")
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad query: "+err.Error())
		return
	}
	var own struct {
		View  string   `json:"view"`
		Trace traceRow `json:"trace"`
		SQL   sqlView  `json:"sql"`
		Focus struct {
			Tests bool `json:"tests"`
		} `json:"focus"`
	}
	if err := json.Unmarshal(body, &own); err != nil {
		writeError(w, http.StatusBadRequest, "bad query: "+err.Error())
		return
	}
	if own.View == viewSQL {
		s.showSQL(w, r, own.SQL, own.Focus.Tests)
		return
	}
	view := ""
	q, sch, ok := s.parseQuery(w, r, body, func(q *query.Query) error {
		view = q.View
		if q.Limit < 0 || q.Limit > query.MaxLimit { // the page would fall back to its default
			return fmt.Errorf("limit %d: want 1 to %d", q.Limit, query.MaxLimit)
		}
		switch view {
		case viewTrace:
			own.Trace.IDs = traceIDs(own.Trace.IDs)
			if n := len(own.Trace.IDs); n == 0 || n > maxTraceIDs {
				return fmt.Errorf("view trace needs 1 to %d trace ids", maxTraceIDs)
			}
			q.View = ""
		case viewAggregate:
			if src, _ := record.ParseSource(q.Source); src != record.SourceOtel {
				return errors.New("view aggregate needs spans (source otel)")
			}
			if q.Search != "" {
				return errors.New("view aggregate doesn't search; use a filter")
			}
			q.View = ""
		}
		return nil
	})
	if !ok {
		return
	}
	if err := s.knownEnv(r.Context(), q.App, q.Focus); err != nil {
		code := http.StatusInternalServerError
		var ue *unknownEnvError
		if errors.As(err, &ue) {
			code = http.StatusBadRequest
		}
		writeError(w, code, err.Error())
		return
	}
	out := shownJSON{App: q.App, Tests: q.Focus.Mode(), Notes: []string{}}
	if q.Focus != nil && q.App != allApps {
		out.Scope = focusScope(*q.Focus)
	}
	var trace *traceRow
	if view == viewTrace {
		trace = &traceRow{IDs: own.Trace.IDs, Op: "="}
		if len(trace.IDs) > 1 {
			trace.Op = "in"
		}
		out.Matched, out.Notes, err = s.countTraces(trace.IDs)
		if err == nil && out.Matched == 0 {
			writeError(w, http.StatusNotFound, "no records with these trace ids")
			return
		}
	} else {
		out.Matched, err = s.countQuery(r.Context(), sch, q)
		out.Notes = append(out.Notes, s.showNotes(r.Context(), sch, q, out.Matched)...)
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	q.View = view
	if out.URL, err = pageURL(q, trace); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.offerView(r.Context(), &out)
	writeJSON(w, http.StatusOK, out)
}

// offerView offers out.URL to the last used page and notes in out what became
// of it.
func (s *server) offerView(ctx context.Context, out *shownJSON) {
	t, answered := s.pages.offer(ctx, out.URL, showWait)
	out.Shown, out.Busy = answered && !t.Busy, answered && t.Busy
	out.Hidden = out.Shown && t.Hidden
}

// showSQL is show for the view sql: "sql" is the query, and of the focus only
// the mode counts. It runs the query once, for the answer's count and
// columns; the page that takes the view runs it again. Its answers go to a
// model, so an error that could quote a record is only named.
func (s *server) showSQL(w http.ResponseWriter, r *http.Request, v sqlView, tests bool) {
	err := v.check()
	if err == nil && v.Chart.wanted() {
		err = v.Chart.check()
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	res, err := s.runSQLView(r.Context(), v, tests)
	if err != nil {
		msg := err.Error()
		if !store.SafeSQLError(err) {
			msg = "the query failed: " + store.SQLErrorClass(err) + ". Its message can hold recorded values, so it isn't given here: run the query with 'loghorn query -sql' to see it"
		}
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	// The page would show the table and the reason; the model can mend it.
	if res.ChartError != "" {
		writeError(w, http.StatusBadRequest, "the query works, but its chart doesn't fit: "+res.ChartError)
		return
	}
	out := shownJSON{App: allApps, Tests: tests, Matched: len(res.Rows), Truncated: res.Truncated, Notes: res.Notes}
	for _, c := range res.Columns {
		out.Columns = append(out.Columns, c.Name)
	}
	b, err := json.Marshal(map[string]any{"view": viewSQL, "sql": v})
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	p := query.Focus{Tests: tests}.Values()
	p.Set("q", string(b))
	out.URL = viewURL(p)
	if s.offerView(r.Context(), &out); !out.Shown {
		out.Open = s.pages.hold(out.URL, s.o.Now())
	}
	writeJSON(w, http.StatusOK, out)
}

// countQuery is how many records q's range, search, filters and focus select.
func (s *server) countQuery(ctx context.Context, sch schema.Schema, q query.Query) (int, error) {
	from, to, err := q.Range.Resolve(s.o.Now())
	if err != nil {
		return 0, err // unreachable: parseQuery validated the range
	}
	src, _ := record.ParseSource(q.Source)
	specs := []query.CountSpec{{App: q.App, Filters: q.Filters, Search: q.Search}}
	res, err := s.o.Store.Counts(ctx, sch, src, specs, from, to, q.Focus.ForApp(q.App))
	if err != nil {
		return 0, err
	}
	if res[0].Err != "" {
		return 0, errors.New(res[0].Err)
	}
	return res[0].N, nil
}

// traceIDs is ids as the page reads them (parseIds in viewstate.js): split at
// spaces and commas, each once, case ignored.
func traceIDs(ids []string) []string {
	var out []string
	for _, id := range strings.FieldsFunc(strings.Join(ids, " "), func(r rune) bool { return r == ',' || unicode.IsSpace(r) }) {
		if !slices.ContainsFunc(out, func(o string) bool { return strings.EqualFold(o, id) }) {
			out = append(out, id)
		}
	}
	return out
}

// countTraces is how many records the traces ids hold, with a note naming
// the ids that hold none.
func (s *server) countTraces(ids []string) (int, []string, error) {
	n, notes, missing := 0, []string{}, []string{}
	for _, id := range ids {
		recs, err := s.o.Store.TraceRecords(id)
		if err != nil {
			return 0, nil, err
		}
		if len(recs) == 0 {
			missing = append(missing, id)
		}
		n += len(recs)
	}
	if len(missing) > 0 {
		notes = append(notes, "no records with trace id "+strings.Join(missing, ", "))
	}
	return n, notes, nil
}

// showNotes says what may be wrong with a query that is valid: a field that
// no record has (Validate takes any name), an empty mode beside one with
// records, and an app without records of this source and mode.
func (s *server) showNotes(ctx context.Context, sch schema.Schema, q query.Query, matched int) []string {
	var notes []string
	if u := unknownFields(sch, q); len(u) > 0 {
		notes = append(notes, "no record has a field named "+strings.Join(u, ", "))
	}
	if matched == 0 && s.modeHint(ctx, q.Focus.Mode()) != "" {
		if q.Focus.Mode() {
			notes = append(notes, "there are no test records at all; app records are separate")
		} else {
			notes = append(notes, "there are no app records at all; test records are separate")
		}
	} else if matched == 0 && q.App != allApps && !s.hasApp(q) {
		notes = append(notes, fmt.Sprintf("app %q has no such records at any time; list_fields lists the apps that have", q.App))
	}
	return notes
}

// hasApp reports whether q's app has any record of its source and mode; true
// when that can't be told.
func (s *server) hasApp(q query.Query) bool {
	src, _ := record.ParseSource(q.Source)
	apps, err := s.o.Store.Apps(src, q.Focus.Mode(), time.Time{}, time.Time{})
	return err != nil || slices.ContainsFunc(apps, func(c store.Count) bool { return c.Name == q.App })
}

// unknownFields are the fields q names that sch lacks, each once.
func unknownFields(sch schema.Schema, q query.Query) []string {
	var out []string
	check := func(name string) {
		if name == "" || slices.Contains(out, name) {
			return
		}
		if _, ok := sch.Field(name); !ok {
			out = append(out, name)
		}
	}
	for _, f := range q.Filters {
		check(f.Field)
		for _, a := range f.Or {
			check(a.Field)
		}
	}
	for _, c := range q.Columns {
		check(c)
	}
	for _, g := range q.GroupBy {
		check(g)
	}
	check(q.Sort.Field)
	return out
}

// unknownEnvError is a focus on an environment the app has no records in.
type unknownEnvError struct {
	env, app string
	have     []string
}

func (e *unknownEnvError) Error() string {
	have := make([]string, len(e.have))
	for i, h := range e.have {
		have[i] = strconv.Quote(h) // a recorded name: it may hold escape sequences
	}
	return fmt.Sprintf("app %q has no environment %q; it has %s", e.app, e.env, strings.Join(have, ", "))
}

// knownEnv refuses a focus on an environment app lacks: the page would fall
// back to the app's default one and show other records than were counted. An
// app with no records yet takes any.
func (s *server) knownEnv(ctx context.Context, app string, f *query.Focus) error {
	if f == nil || app == allApps || f.Env() == "" {
		return nil
	}
	vals, err := s.o.Store.FacetValues(ctx, query.Focus{App: app, Tests: f.Tests}, []query.Facet{query.FacetEnv})
	if err != nil {
		return err
	}
	have := envNames(vals[query.FacetEnv])
	if len(have) == 0 || slices.Contains(have, f.Env()) {
		return nil
	}
	return &unknownEnvError{env: f.Env(), app: app, have: have}
}

func envNames(vs []store.FacetValue) []string {
	var out []string
	for _, v := range vs {
		if v.Value != nil && *v.Value != "" {
			out = append(out, *v.Value)
		}
	}
	return out
}

// focusScope is f's facets as text: "env local/dev, branch main".
func focusScope(f query.Focus) string {
	var parts []string
	for _, fc := range query.Facets {
		v, ok := f.Constraints[fc]
		switch {
		case !ok:
		case v == nil:
			parts = append(parts, "no "+string(fc))
		default:
			parts = append(parts, string(fc)+" "+*v)
		}
	}
	return strings.Join(parts, ", ")
}

// pageURL is the page's host-less URL of q, with trace as the Trace view's
// row: q as the page's stateQ writes it, then the focus as focusParams does.
// An environment left open is written as env=*, or the page would choose one.
// viewURL adds the mode.
func pageURL(q query.Query, trace *traceRow) (string, error) {
	f := q.Focus
	q.Focus, q.Format, q.Offset = nil, "", 0
	if q.Sort.Field == "" {
		q.Sort.Desc = true // the page's default order: newest first
	}
	b, err := json.Marshal(struct {
		query.Query
		Trace *traceRow `json:"trace,omitempty"`
	}{q, trace})
	if err != nil {
		return "", err
	}
	v := url.Values{"q": {string(b)}}
	if f != nil {
		for k, vs := range f.Values() {
			v[k] = vs
		}
		if q.App != allApps && f.Env() == "" {
			v.Set(string(query.FacetEnv), "*")
		}
	}
	return viewURL(v), nil
}

// viewURL is the page URL of the parameters p: q, and a focus or none. With
// none it names app mode, or a page that opens on it would take the mode its
// app was last seen in.
func viewURL(p url.Values) string {
	if len(p) == 1 {
		p.Set("mode", "app")
	}
	return "/?" + p.Encode()
}
