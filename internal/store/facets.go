package store

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jimbeveridge/loghorn/internal/query"
	"github.com/jimbeveridge/loghorn/internal/record"
)

// FacetValue is one value of a facet among a focus's index rows: nil is
// NULL. Active is set when its records reach within query.ActiveWithin of
// now. Seq is the latest arrival (store order, _id) of its records: lists
// rank by it, never by Last, because a record's own time can lie (a test
// on a fake clock writes times weeks ahead).
type FacetValue struct {
	Value  *string   `json:"value"`
	N      int64     `json:"n"`
	First  time.Time `json:"first"`
	Last   time.Time `json:"last"`
	Seq    int64     `json:"seq"`
	Active bool      `json:"active"`
}

// FacetPair is one combination of several facets' values (nil is NULL).
// Seq ranks it, as FacetValue's does.
type FacetPair struct {
	Values map[query.Facet]*string `json:"values"`
	N      int64                   `json:"n"`
	First  time.Time               `json:"first"`
	Last   time.Time               `json:"last"`
	Seq    int64                   `json:"seq"`
	Active bool                    `json:"active"`
}

// checkFacets refuses an empty list and any name that is not a facet: the
// names become column names.
func checkFacets(facets []query.Facet) error {
	if len(facets) == 0 {
		return fmt.Errorf("no facets")
	}
	for _, fc := range facets {
		if !isFacet(fc) {
			return fmt.Errorf("unknown facet %q", fc)
		}
	}
	return nil
}

func isFacet(fc query.Facet) bool {
	for _, k := range query.Facets {
		if k == fc {
			return true
		}
	}
	return false
}

// active reports whether last is within query.ActiveWithin of now.
func active(last, now time.Time) bool {
	return !last.IsZero() && !last.Before(now.Add(-query.ActiveWithin))
}

// FacetValues lists, for each of facets, its values among the index rows
// of f's app that match f's constraints, latest activity first.
// One GROUP BY GROUPING SETS statement.
func (s *Store) FacetValues(ctx context.Context, f query.Focus, facets []query.Facet) (map[query.Facet][]FacetValue, error) {
	if err := checkFacets(facets); err != nil {
		return nil, err
	}
	now := s.now()
	where, args := focusWhere(f)
	cols := make([]string, len(facets))
	sets := make([]string, len(facets))
	grp := make([]string, len(facets))
	for i, fc := range facets {
		cols[i] = fc.Column()
		sets[i] = "(" + fc.Column() + ")"
		grp[i] = "GROUPING(" + fc.Column() + ")"
	}
	q := `SELECT ` + strings.Join(cols, ", ") + `, ` + strings.Join(grp, ", ") +
		`, sum(n), min(first_time), max(last_time), max(last_id) FROM ` + sessionInstances + ` WHERE ` + where +
		` GROUP BY GROUPING SETS (` + strings.Join(sets, ", ") + `)`
	defer s.read()()
	rows, err := s.e.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[query.Facet][]FacetValue, len(facets))
	for _, fc := range facets {
		out[fc] = []FacetValue{}
	}
	for rows.Next() {
		vals := make([]sql.NullString, len(facets))
		grouping := make([]int64, len(facets))
		dest := make([]any, 0, 2*len(facets)+4)
		for i := range vals {
			dest = append(dest, &vals[i])
		}
		for i := range grouping {
			dest = append(dest, &grouping[i])
		}
		var n, seq sql.NullInt64
		var first, last sql.NullTime
		dest = append(dest, &n, &first, &last, &seq)
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		for i, fc := range facets {
			if grouping[i] != 0 { // not this row's grouping set
				continue
			}
			v := FacetValue{Value: nullStr(vals[i]), N: n.Int64, First: nullTime(first), Last: nullTime(last), Seq: seq.Int64}
			v.Active = active(v.Last, now)
			out[fc] = append(out[fc], v)
			break
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, vs := range out {
		sort.SliceStable(vs, func(i, j int) bool {
			return laterFirst(vs[i].Seq, vs[j].Seq, []*string{vs[i].Value}, []*string{vs[j].Value})
		})
	}
	return out, nil
}

// laterFirst orders by arrival (seq: store order, _id) descending, then by
// the values' text (NULL first), so equal arrivals list in a stable order.
func laterFirst(a, b int64, av, bv []*string) bool {
	if a != b {
		return a > b
	}
	for i := range av {
		x, y := av[i], bv[i]
		switch {
		case x == nil && y == nil:
			continue
		case x == nil:
			return true
		case y == nil:
			return false
		case *x != *y:
			return *x < *y
		}
	}
	return false
}

// FacetPairs lists the combinations of facets' values among the index rows
// of f's app that match f's constraints, latest activity first:
// one GROUP BY.
func (s *Store) FacetPairs(ctx context.Context, f query.Focus, facets []query.Facet) ([]FacetPair, error) {
	if err := checkFacets(facets); err != nil {
		return nil, err
	}
	now := s.now()
	where, args := focusWhere(f)
	cols := make([]string, len(facets))
	for i, fc := range facets {
		cols[i] = fc.Column()
	}
	list := strings.Join(cols, ", ")
	q := `SELECT ` + list + `, sum(n), min(first_time), max(last_time), max(last_id) FROM ` + sessionInstances +
		` WHERE ` + where + ` GROUP BY ` + list
	defer s.read()()
	rows, err := s.e.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []FacetPair{}
	var keys [][]*string
	for rows.Next() {
		vals := make([]sql.NullString, len(facets))
		dest := make([]any, 0, len(facets)+4)
		for i := range vals {
			dest = append(dest, &vals[i])
		}
		var n, seq sql.NullInt64
		var first, last sql.NullTime
		dest = append(dest, &n, &first, &last, &seq)
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		p := FacetPair{Values: make(map[query.Facet]*string, len(facets)), N: n.Int64, First: nullTime(first), Last: nullTime(last), Seq: seq.Int64}
		key := make([]*string, len(facets))
		for i, fc := range facets {
			key[i] = nullStr(vals[i])
			p.Values[fc] = key[i]
		}
		p.Active = active(p.Last, now)
		out = append(out, p)
		keys = append(keys, key)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	idx := make([]int, len(out))
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(i, j int) bool {
		a, b := idx[i], idx[j]
		return laterFirst(out[a].Seq, out[b].Seq, keys[a], keys[b])
	})
	sorted := make([]FacetPair, len(out))
	for i, k := range idx {
		sorted[i] = out[k]
	}
	return sorted, nil
}

// DefaultFocus is the focus of a request for app in a mode (tests) that
// names none: among app's index rows in that mode, the default environment
// (defaultEnvOf) and the worktree (WorktreeFocus) of that environment's
// latest row. It is nil in app mode when app has no rows; in test mode it
// is then the bare test-mode focus, so the mode still holds.
func (s *Store) DefaultFocus(ctx context.Context, app string, tests bool) (*query.Focus, error) {
	defer s.read()()
	rows, err := s.e.QueryContext(ctx, `SELECT env_key, max(last_id) FROM `+sessionInstances+
		` WHERE app_key = ? AND test = ? GROUP BY env_key`, app, tests)
	if err != nil {
		return nil, err
	}
	var envs []envRow
	for rows.Next() {
		var env sql.NullString
		var seq sql.NullInt64
		if err := rows.Scan(&env, &seq); err != nil {
			rows.Close()
			return nil, err
		}
		envs = append(envs, envRow{env: env.String, seq: seq.Int64})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(envs) == 0 {
		if tests {
			return &query.Focus{App: app, Tests: true}, nil
		}
		return nil, nil
	}
	e := defaultEnvOf(envs)
	wt, err := s.e.QueryContext(ctx, `SELECT repo, branch FROM `+sessionInstances+
		` WHERE app_key = ? AND test = ? AND env_key IS NOT DISTINCT FROM ? ORDER BY last_id DESC LIMIT 1`,
		app, tests, e)
	if err != nil {
		return nil, err
	}
	defer wt.Close()
	var repo, branch sql.NullString
	if wt.Next() {
		if err := wt.Scan(&repo, &branch); err != nil {
			return nil, err
		}
	}
	if err := wt.Err(); err != nil {
		return nil, err
	}
	var ep *string
	if e != "" {
		ep = &e
	}
	f := query.WorktreeFocus(app, ep, nullStr(repo), nullStr(branch))
	f.Tests = tests
	return &f, nil
}

// envRow is an environment and its latest arrival (max last_id).
type envRow struct {
	env string
	seq int64
}

// defaultEnvOf is the environment a focus opens on among rows: the latest
// to arrive starting "local/" (a developer's own machine), else the latest;
// "" with none. Arrival, not record time: a test on a fake clock stamps
// records weeks ahead, and its retired environment would win for weeks.
// Equal arrivals pick by text, so the choice is stable.
func defaultEnvOf(rows []envRow) string {
	var local, newest *envRow
	for i := range rows {
		r := &rows[i]
		later := func(b *envRow) bool {
			return b == nil || laterFirst(r.seq, b.seq, []*string{&r.env}, []*string{&b.env})
		}
		if strings.HasPrefix(r.env, "local/") && later(local) {
			local = r
		}
		if later(newest) {
			newest = r
		}
	}
	switch {
	case local != nil:
		return local.env
	case newest != nil:
		return newest.env
	}
	return ""
}

// LocateRequest is a checkout to find in the index: its origin repo ("" when
// it has none), branch ("" when detached, then Commit is HEAD), the
// preferred host, and the app to fall back on when nothing matches.
type LocateRequest struct {
	Repo, Branch, Commit, Host, App string
	// Tests is the mode: Locate reads only the index rows of test
	// processes when set, of app processes otherwise.
	Tests bool
}

// Steps of Locate, in the order they are tried.
const (
	StepRepoBranch = "repo+branch"
	StepBranch     = "branch"
	StepRepoCommit = "repo+commit"
	StepCommit     = "commit"
	StepNoBranch   = "no-branch"
	StepNone       = "none"
)

// LocateResult is what Locate matched: the step, the app and the focus to
// open, and the other worktrees a picker could offer.
type LocateResult struct {
	Step       string      `json:"step"`
	App        string      `json:"app"`
	Focus      query.Focus `json:"focus"`
	Candidates []Candidate `json:"candidates"`
}

// Candidate is one worktree (app, repo, branch; nil is NULL) and its
// latest activity on any host.
type Candidate struct {
	App    string    `json:"app"`
	Repo   *string   `json:"repo"`
	Branch *string   `json:"branch"`
	Last   time.Time `json:"last"`
	Active bool      `json:"active"`
}

// maxCandidates caps LocateResult.Candidates.
const maxCandidates = 10

// locRow is one (app, env, host, repo, branch, commit) of the index, its
// latest record time (last, shown) and its latest arrival (seq, ranked).
type locRow struct {
	app, env                   string
	host, repo, branch, commit *string
	test                       bool
	last                       time.Time
	seq                        int64
}

func eq(p *string, s string) bool { return p != nil && *p == s }

// Locate finds the checkout r in the index. With a branch it tries, in
// order: the same repo and branch; the same branch with a NULL repo (any
// repo when r has none); a NULL-branch workspace on r.Host. Detached (no
// branch) it tries the same repo and commit, then the commit with a NULL
// repo (any repo when r has none), then the NULL-branch step. The
// NULL-branch step takes only an app that sends no branch on r.Host and
// belongs to the checkout (relatedApp): an unrelated identity-less app on
// the machine is not this checkout's. Within a step it prefers r.Host,
// then the latest activity. Every step focuses on the matched row's
// worktree (WorktreeFocus: its repo and branch). With no match the step is
// "none": the app the checkout's records will most likely reach (noneApp)
// and r's own worktree (an empty repo or branch is NULL; both empty, none). Every step's
// focus takes an environment (locEnv): the matched worktree's (for none,
// the app's), none when the app has no rows. Every step reads only the rows
// of r's mode (r.Tests), and the focus carries that mode.
func (s *Store) Locate(ctx context.Context, r LocateRequest) (LocateResult, error) {
	now := s.now()
	rows, err := s.locRows(ctx)
	if err != nil {
		return LocateResult{}, err
	}
	var all []locRow
	for _, l := range rows {
		if l.test == r.Tests {
			all = append(all, l)
		}
	}
	type step struct {
		name  string
		ok    bool
		match func(l locRow) bool
	}
	repoOK := func(l locRow) bool { return r.Repo == "" || l.repo == nil }
	var steps []step
	if r.Branch != "" {
		steps = []step{
			{StepRepoBranch, r.Repo != "", func(l locRow) bool { return eq(l.repo, r.Repo) && eq(l.branch, r.Branch) }},
			{StepBranch, true, func(l locRow) bool { return eq(l.branch, r.Branch) && repoOK(l) }},
		}
	} else {
		steps = []step{
			{StepRepoCommit, r.Repo != "" && r.Commit != "", func(l locRow) bool { return eq(l.repo, r.Repo) && eq(l.commit, r.Commit) }},
			{StepCommit, r.Commit != "", func(l locRow) bool { return eq(l.commit, r.Commit) && repoOK(l) }},
		}
	}
	branchy := map[string]bool{} // apps that send a branch on r.Host
	for _, l := range all {
		if l.branch != nil && eq(l.host, r.Host) {
			branchy[l.app] = true
		}
	}
	steps = append(steps, step{StepNoBranch, r.Host != "", func(l locRow) bool {
		return l.branch == nil && eq(l.host, r.Host) && !branchy[l.app] && relatedApp(l, r)
	}})
	for _, st := range steps {
		if !st.ok {
			continue
		}
		var best *locRow
		for i := range all {
			l := &all[i]
			if !st.match(*l) {
				continue
			}
			if best == nil || better(*l, *best, r.Host) {
				best = l
			}
		}
		if best == nil {
			continue
		}
		res := LocateResult{Step: st.name, App: best.app}
		b := *best
		var env *string
		e := locEnv(all, func(l locRow) bool {
			return l.app == b.app && eqp(l.repo, b.repo) && eqp(l.branch, b.branch)
		})
		if e != "" {
			env = &e
		}
		res.Focus = query.WorktreeFocus(best.app, env, best.repo, best.branch)
		res.Focus.Tests = r.Tests
		res.Candidates = candidates(all, best.app, e, best, now)
		return res, nil
	}
	app := noneApp(all, r)
	res := LocateResult{Step: StepNone, App: app}
	nonEmpty := func(s string) *string {
		if s == "" {
			return nil
		}
		return &s
	}
	var env *string
	if e := locEnv(all, func(l locRow) bool { return l.app == app }); e != "" {
		env = &e
	}
	res.Focus = query.WorktreeFocus(app, env, nonEmpty(r.Repo), nonEmpty(r.Branch))
	res.Focus.Tests = r.Tests
	res.Candidates = candidates(all, "", "", nil, now)
	return res, nil
}

// eqp reports whether a and b are equal, NULL equal to NULL.
func eqp(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// locEnv is the default environment (defaultEnvOf) of the index rows match
// keeps; "" when it keeps none.
func locEnv(all []locRow, match func(l locRow) bool) string {
	latest := map[string]int64{}
	for _, l := range all {
		if !match(l) {
			continue
		}
		if s, ok := latest[l.env]; !ok || l.seq > s {
			latest[l.env] = l.seq
		}
	}
	envs := make([]envRow, 0, len(latest))
	for e, s := range latest {
		envs = append(envs, envRow{env: e, seq: s})
	}
	return defaultEnvOf(envs)
}

// relatedApp reports whether l's app belongs to r's checkout: named r.App
// (the checkout's directory name), prefixed by it as run's "<dir>-<cmd>"
// names are, or sending r's repo.
func relatedApp(l locRow, r LocateRequest) bool {
	if r.App != "" && (l.app == r.App || strings.HasPrefix(l.app, r.App+"-")) {
		return true
	}
	return r.Repo != "" && eq(l.repo, r.Repo)
}

// noneApp is the app step none opens, the one the checkout's first records
// will most likely reach: r.App when the index has it; else the app that
// last sent r's repo (preferring r.Host); else the latest app named like
// run's "<r.App>-<cmd>"; else r.App, or the default app with none. A new
// worktree's first run makes a new app ("<dir>-<cmd>"), which no step can
// foresee: its page opens on records only when ui runs again.
func noneApp(all []locRow, r LocateRequest) string {
	pick := func(match func(l locRow) bool) string {
		var best *locRow
		for i := range all {
			if match(all[i]) && (best == nil || better(all[i], *best, r.Host)) {
				best = &all[i]
			}
		}
		if best == nil {
			return ""
		}
		return best.app
	}
	if r.App != "" {
		if a := pick(func(l locRow) bool { return l.app == r.App }); a != "" {
			return a
		}
	}
	if r.Repo != "" {
		if a := pick(func(l locRow) bool { return eq(l.repo, r.Repo) }); a != "" {
			return a
		}
	}
	if r.App != "" {
		if a := pick(func(l locRow) bool { return strings.HasPrefix(l.app, r.App+"-") }); a != "" {
			return a
		}
		return r.App
	}
	return record.DefaultApp
}

// better reports whether a beats b within a step: on the preferred host,
// then the later arrival, then by text for a stable choice.
func better(a, b locRow, host string) bool {
	if ah, bh := eq(a.host, host), eq(b.host, host); ah != bh {
		return ah
	}
	return laterFirst(a.seq, b.seq, []*string{&a.app, a.host, a.repo, a.branch, a.commit}, []*string{&b.app, b.host, b.repo, b.branch, b.commit})
}

// candidates is the worktrees of app (every app's for "") in env (every
// env's for "") other than skip's, on any host, latest arrival first, at most
// maxCandidates. A row naming neither repo nor branch is no worktree, as on
// the page (isWorktree), and is left out.
func candidates(all []locRow, app, env string, skip *locRow, now time.Time) []Candidate {
	type wsKey struct{ app, repo, branch string }
	k := func(l locRow) wsKey {
		str := func(p *string) string {
			if p == nil {
				return "\x00"
			}
			return "\x01" + *p
		}
		return wsKey{l.app, str(l.repo), str(l.branch)}
	}
	byWS := map[wsKey]*locRow{}
	var order []wsKey
	for i := range all {
		l := all[i]
		if app != "" && l.app != app || env != "" && l.env != env || l.repo == nil && l.branch == nil {
			continue
		}
		key := k(l)
		if skip != nil && key == k(*skip) {
			continue
		}
		if cur, ok := byWS[key]; ok {
			if l.last.After(cur.last) {
				cur.last = l.last
			}
			if l.seq > cur.seq {
				cur.seq = l.seq
			}
			continue
		}
		l.host, l.commit = nil, nil
		byWS[key] = &l
		order = append(order, key)
	}
	ws := make([]locRow, 0, len(order))
	for _, key := range order {
		ws = append(ws, *byWS[key])
	}
	sort.SliceStable(ws, func(i, j int) bool {
		a, b := ws[i], ws[j]
		return laterFirst(a.seq, b.seq, []*string{&a.app, a.repo, a.branch}, []*string{&b.app, b.repo, b.branch})
	})
	if len(ws) > maxCandidates {
		ws = ws[:maxCandidates]
	}
	out := make([]Candidate, len(ws))
	for i, l := range ws {
		out[i] = Candidate{App: l.app, Repo: l.repo, Branch: l.branch, Last: l.last, Active: active(l.last, now)}
	}
	return out
}

// locRows is every (app, env, host, repo, branch, commit, test) of the
// index with its latest record time and arrival.
func (s *Store) locRows(ctx context.Context) ([]locRow, error) {
	defer s.read()()
	rows, err := s.e.QueryContext(ctx, `SELECT app_key, env_key, host, repo, branch, "commit", test, max(last_time), max(last_id) FROM `+sessionInstances+
		` GROUP BY app_key, env_key, host, repo, branch, "commit", test`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []locRow
	for rows.Next() {
		var app, env, host, repo, branch, commit sql.NullString
		var test sql.NullBool
		var last sql.NullTime
		var seq sql.NullInt64
		if err := rows.Scan(&app, &env, &host, &repo, &branch, &commit, &test, &last, &seq); err != nil {
			return nil, err
		}
		out = append(out, locRow{app: app.String, env: env.String, host: nullStr(host), repo: nullStr(repo), branch: nullStr(branch),
			commit: nullStr(commit), test: test.Bool, last: nullTime(last), seq: seq.Int64})
	}
	return out, rows.Err()
}
