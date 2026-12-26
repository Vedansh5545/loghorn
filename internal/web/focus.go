package web

import (
	"context"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/jimbeveridge/loghorn/internal/query"
	"github.com/jimbeveridge/loghorn/internal/store"
)

// focusFor is the focus a request applies: under All apps only the mode it
// sent (Focus.ForApp); with no focus for a single app, that app's app-mode
// default (store.DefaultFocus: its default environment, every branch of it;
// nil when the app has no records);
// otherwise f, whose mode holds even with no constraints (All environments
// of that mode). A single app with no focus gets the app-mode default:
// modeFocus covers test mode. An app of "" is the default app.
// So under All apps a focus narrows nothing beyond its mode: a test of a
// focus needs a concrete app.
func (s *server) focusFor(ctx context.Context, app string, f *query.Focus) (*query.Focus, error) {
	app = orDefault(app)
	if app == allApps {
		return f.ForApp(app), nil
	}
	if f != nil {
		return f, nil
	}
	return s.o.Store.DefaultFocus(ctx, app, false)
}

// modeFocus is focusFor in the mode tests names: with no focus in test
// mode, the app's default test environment (under All apps, the mode alone),
// and a focus sent is read in that mode.
func (s *server) modeFocus(ctx context.Context, app string, f *query.Focus, tests bool) (*query.Focus, error) {
	if !tests {
		return s.focusFor(ctx, app, f)
	}
	if f != nil {
		in := *f
		in.Tests = true
		return s.focusFor(ctx, app, &in)
	}
	if orDefault(app) == allApps {
		return &query.Focus{App: allApps, Tests: true}, nil
	}
	return s.o.Store.DefaultFocus(ctx, orDefault(app), true)
}

// focusApp is the single app a focus endpoint reads (?app=, "" the default
// app). All apps has no focus: it writes a 400 and returns false.
func focusApp(w http.ResponseWriter, r *http.Request) (string, bool) {
	app := appParam(r)
	if app == allApps {
		writeError(w, http.StatusBadRequest, "Choose an app: All apps has no focus")
		return "", false
	}
	return app, true
}

// facetList reads a comma-separated list of facet names from parameter
// name. A legacy focus key (query.LegacyFocusKeys: host, service, commit)
// is skipped for one release; any other name that is not a facet writes a
// 400 and returns false.
//
// A list that named only legacy names is a non-nil empty list, so callers
// answer nothing rather than the default facets or a 400.
func facetList(w http.ResponseWriter, r *http.Request, name string) ([]query.Facet, bool) {
	var out []query.Facet
	legacy := false
	for _, p := range strings.Split(r.URL.Query().Get(name), ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		fc := query.Facet(p)
		known := false
		for _, k := range query.Facets {
			known = known || k == fc
		}
		if !known && slices.Contains(query.LegacyFocusKeys, p) {
			legacy = true
			continue
		}
		if !known {
			writeError(w, http.StatusBadRequest, "unknown facet "+strconv.Quote(p))
			return nil, false
		}
		out = append(out, fc)
	}
	if out == nil && legacy {
		out = []query.Facet{}
	}
	return out, true
}

// focusFacets answers GET /api/focus/facets?app=&focus=&facets=a,b (or
// pairs=a,b): the values of each listed facet (by default every facet the
// focus leaves unconstrained) among the index rows of the app the focus
// matches, or with pairs= the combinations of those facets' values.
func (s *server) focusFacets(w http.ResponseWriter, r *http.Request) {
	app, ok := focusApp(w, r)
	if !ok {
		return
	}
	fp, ok := focusParam(w, r, app)
	if !ok {
		return
	}
	f := query.Focus{App: app}
	if fp != nil {
		f = *fp
	}
	if r.URL.Query().Has("pairs") {
		pairs, ok := facetList(w, r, "pairs")
		if !ok {
			return
		}
		if pairs != nil && len(pairs) == 0 {
			writeJSON(w, http.StatusOK, map[string]any{"pairs": []store.FacetPair{}})
			return
		}
		if len(pairs) == 0 {
			writeError(w, http.StatusBadRequest, "pairs: name at least one facet")
			return
		}
		out, err := s.o.Store.FacetPairs(r.Context(), f, pairs)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"pairs": out})
		return
	}
	facets, ok := facetList(w, r, "facets")
	if !ok {
		return
	}
	if facets == nil {
		for _, fc := range query.Facets {
			if _, set := f.Constraints[fc]; !set {
				facets = append(facets, fc)
			}
		}
	}
	out := map[query.Facet][]store.FacetValue{}
	if len(facets) > 0 {
		var err error
		if out, err = s.o.Store.FacetValues(r.Context(), f, facets); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"facets": out})
}

// maxLocateParam caps each /api/focus/locate parameter.
const maxLocateParam = 4096

// locatedJSON is /api/focus/locate's answer: the match and the page URL
// (host-less) that opens it.
type locatedJSON struct {
	store.LocateResult
	URL string `json:"url"`
}

// focusLocate answers GET /api/focus/locate?repo=&branch=&commit=&host=&app=&tests=:
// where a checkout's records are (store.Locate). host defaults to serve's
// own; app is the one to open when nothing matches; tests=1 (or true)
// locates among test processes' records instead of app ones.
func (s *server) focusLocate(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	for _, k := range []string{"repo", "branch", "commit", "host", "app"} {
		if len(q.Get(k)) > maxLocateParam {
			writeError(w, http.StatusBadRequest, k+" too long")
			return
		}
	}
	req := store.LocateRequest{Repo: q.Get("repo"), Branch: q.Get("branch"), Commit: q.Get("commit"), Host: q.Get("host"), App: q.Get("app")}
	if t := q.Get("tests"); t != "" {
		on, err := strconv.ParseBool(t)
		if err != nil {
			writeError(w, http.StatusBadRequest, "tests: want 1 or 0")
			return
		}
		req.Tests = on
	}
	if !q.Has("host") {
		req.Host = s.o.Host
	}
	if req.App == allApps {
		writeError(w, http.StatusBadRequest, "app: name one app, not All apps")
		return
	}
	res, err := s.o.Store.Locate(r.Context(), req)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if s.o.Temp && res.Step == store.StepNone {
		// An import holds no records of this checkout: keep the app and
		// environment, not a repo and branch that match nothing in it.
		res.Focus = query.WorktreeFocus(res.App, res.Focus.Constraints[query.FacetEnv], nil, nil)
		res.Focus.Tests = req.Tests
	}
	if res.Candidates == nil {
		res.Candidates = []store.Candidate{}
	}
	writeJSON(w, http.StatusOK, locatedJSON{LocateResult: res, URL: focusURL(res.App, pageFocus(res.Step, res.Focus))})
}

// pageFocus is the focus of a locate match (step) as the page's URL carries
// it: never the repo, and the branch only when the step matched one.
func pageFocus(step string, f query.Focus) query.Focus {
	c := maps.Clone(f.Constraints)
	delete(c, query.FacetRepo)
	if b, ok := c[query.FacetBranch]; ok && (b == nil || step == store.StepNone || step == store.StepNoBranch) {
		delete(c, query.FacetBranch)
	}
	f.Constraints = c
	return f
}

// focusURL is the page's host-less URL for app and f: app, then f's facets
// in query.Facets order (NULL empty), then mode=tests in test mode.
func focusURL(app string, f query.Focus) string {
	v := f.Values()
	var b strings.Builder
	b.WriteString("/?app=" + url.QueryEscape(app))
	for _, fc := range query.Facets {
		if k := string(fc); v.Has(k) {
			b.WriteString("&" + k + "=" + url.QueryEscape(v.Get(k)))
		}
	}
	if f.Tests {
		b.WriteString("&mode=tests")
	}
	return b.String()
}
