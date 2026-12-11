package query

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jimbeveridge/loghorn/internal/record"
)

// Facet is an identity attribute a focus can constrain: the record's
// environment, then its worktree (repo and branch). FacetEnv is the record's
// environment (_env, env_key in the index and the model views), not
// deployment.environment.name.
type Facet string

const (
	FacetEnv    Facet = "env"
	FacetRepo   Facet = "repo"
	FacetBranch Facet = "branch"
)

// Facets are every facet, in the order a focus writes them: the
// environment, then the worktree.
var Facets = []Facet{FacetEnv, FacetRepo, FacetBranch}

// LegacyFocusKeys are keys an older focus carried. A focus's JSON and URL
// parameters still read them for one release and skip them; -focus refuses
// them.
var LegacyFocusKeys = []string{"run", "at", "host", "service", "commit"}

// legacyKey reports whether k is a legacy key that is no longer a facet.
func legacyKey(k string) bool {
	if _, ok := knownFacet(k); ok {
		return false
	}
	for _, l := range LegacyFocusKeys {
		if k == l {
			return true
		}
	}
	return false
}

// ActiveWithin is how recent a record must be for its workspace to count as
// active.
const ActiveWithin = 5 * time.Minute

// Attr is the record attribute the facet reads (resource first); "" for
// FacetEnv, which is derived (record.EnvOf), not read from an attribute.
func (f Facet) Attr() string {
	switch f {
	case FacetRepo:
		return record.AttrRepo
	case FacetBranch:
		return record.AttrBranch
	}
	return ""
}

// Column is the facet's all_instances column.
func (f Facet) Column() string {
	if f == FacetEnv {
		return "env_key"
	}
	return string(f)
}

// RecordColumn is the facet's column of the records relation (all_records):
// what Focus.Bound compares.
func (f Facet) RecordColumn() string {
	if f == FacetEnv {
		return "_env"
	}
	return `"` + f.Attr() + `"`
}

// ModelColumn is the facet's column of the model views (logs, spans): what
// Focus.ModelCond compares.
func (f Facet) ModelColumn() string {
	if f == FacetEnv {
		return "env_key"
	}
	return `"` + f.Attr() + `"`
}

func knownFacet(s string) (Facet, bool) {
	for _, f := range Facets {
		if string(f) == s {
			return f, true
		}
	}
	return "", false
}

// Focus is what a request looks at: the records of App whose facets equal
// every constraint. A nil value is a NULL constraint ("(no branch)"); a
// facet absent from Constraints is unconstrained. The env constraint is
// never NULL (Validate): no env constraint is All environments. App comes
// from the request, not the focus's JSON: a client sending a located focus
// must send its app with it, or the focus applies to the request's app.
//
// A new field must be threaded through MarshalJSON, UnmarshalJSON,
// Validate, FocusFromValues, Values, ParseFocusFlag, Key and String, the
// web's focusURL keys, and every setFocus call in focus.js (pickEnvBox,
// pickWorktree, adoptDefault), or it is silently dropped.
type Focus struct {
	App string
	// Tests is the mode: test records (those of a process marked a test,
	// _test) when set, app records otherwise. Unlike the facets it is never
	// dropped: All apps (ForApp) and a nil focus keep a mode, so no record
	// query mixes app and test records.
	Tests       bool
	Constraints map[Facet]*string
}

// Mode reports whether f is in test mode; a nil f is app mode.
func (f *Focus) Mode() bool { return f != nil && f.Tests }

// ForApp is f as it applies to a request for app: for a single app, f with
// App set to app; for All apps ("" or "*"), only f's mode, since a focus's
// facets belong to one app. A nil f stays nil (app mode). f itself is not
// changed: a focus is a request value.
func (f *Focus) ForApp(app string) *Focus {
	if f == nil {
		return nil
	}
	if app == "" || app == "*" {
		return &Focus{App: app, Tests: f.Tests}
	}
	out := *f
	out.App = app
	return &out
}

// Env is the focus's environment (an _env value such as record.EnvDefault),
// "" when unconstrained: All environments.
func (f Focus) Env() string {
	if v := f.Constraints[FacetEnv]; v != nil {
		return *v
	}
	return ""
}

// Bound is the condition selecting f's records from all_records (and any
// relation with its columns) and its arguments: f's constraints in Facets
// order, "col = ?" or "col IS NULL", then the mode, "_test = ?", joined by
// AND. A nil f is app mode: "_test = ?" bound to false, so it is never "".
// It reads only columns, never attributes or _raw, and has no app cut: the
// relation keeps f's app.
func (f *Focus) Bound() (string, []any) {
	var parts []string
	var args []any
	var cs map[Facet]*string
	if f != nil {
		cs = f.Constraints
	}
	for _, fc := range Facets {
		v, ok := cs[fc]
		if !ok {
			continue
		}
		if v == nil {
			parts = append(parts, fc.RecordColumn()+" IS NULL")
			continue
		}
		parts = append(parts, fc.RecordColumn()+" = ?")
		args = append(args, *v)
	}
	parts = append(parts, "_test = ?")
	args = append(args, f.Mode())
	return strings.Join(parts, " AND "), args
}

// ModelCond is Bound over the model views' columns (ModelColumn), its
// values literals, for generated SQL, ending with the mode ("test = true" or
// "test = false"; a nil f is app mode). It fails only on a value no DuckDB
// literal can hold.
func (f *Focus) ModelCond() (string, error) {
	var parts []string
	var cs map[Facet]*string
	if f != nil {
		cs = f.Constraints
	}
	for _, fc := range Facets {
		v, ok := cs[fc]
		if !ok {
			continue
		}
		if v == nil {
			parts = append(parts, fc.ModelColumn()+" IS NULL")
			continue
		}
		lit, err := quoteString(*v)
		if err != nil {
			return "", err
		}
		parts = append(parts, fc.ModelColumn()+" = "+lit)
	}
	parts = append(parts, "test = "+strconv.FormatBool(f.Mode()))
	return strings.Join(parts, " AND "), nil
}

// MarshalJSON writes the mode ("tests":true, only when set), then the
// constraints in Facets order.
func (f Focus) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	if f.Tests {
		b.WriteString(`"tests":true,`)
	}
	for _, fc := range Facets {
		v, ok := f.Constraints[fc]
		if !ok {
			continue
		}
		b.WriteString(strconv.Quote(string(fc)) + ":")
		if v == nil {
			b.WriteString("null")
		} else {
			s, err := json.Marshal(*v)
			if err != nil {
				return nil, err
			}
			b.Write(s)
		}
		b.WriteByte(',')
	}
	if b.Len() > 1 {
		b.Truncate(b.Len() - 1)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// UnmarshalJSON reads a focus; an unknown key fails, and a LegacyFocusKeys
// key that is not a facet is skipped. An env of "" or "*" is no constraint
// (All environments). "tests" is the mode, a bool; its old string form is
// read for one release ("only" is test mode, any other string app mode).
// So are the old modes as environments: env record.EnvDevTest is test mode
// and record.EnvDevApp app mode, each with no env constraint.
func (f *Focus) UnmarshalJSON(data []byte) error {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(data, &m); err != nil {
		return fmt.Errorf("focus: %w", err)
	}
	out := Focus{App: f.App}
	for k, raw := range m {
		if legacyKey(k) {
			continue
		}
		switch k {
		case "tests":
			if err := json.Unmarshal(raw, &out.Tests); err != nil {
				var s string
				if json.Unmarshal(raw, &s) != nil {
					return fmt.Errorf("focus: tests: want true or false")
				}
				out.Tests = s == oldTestsOnly
			}
		default:
			fc, ok := knownFacet(k)
			if !ok {
				return fmt.Errorf("focus: unknown facet %q", k)
			}
			var v *string
			if err := json.Unmarshal(raw, &v); err != nil {
				return fmt.Errorf("focus: %s: want a string or null", k)
			}
			if fc == FacetEnv && v != nil && allEnvs(*v) {
				continue
			}
			if out.Constraints == nil {
				out.Constraints = map[Facet]*string{}
			}
			out.Constraints[fc] = v
		}
	}
	out.oldEnv()
	*f = out
	return nil
}

// oldTestsOnly is the old "tests" key's value that read only test
// instances; it now means test mode.
const oldTestsOnly = "only"

// allEnvs reports whether s, an env value, means All environments: "" or
// "*".
func allEnvs(s string) bool { return s == "" || s == "*" }

// oldEnv reads an env constraint that names an old mode (record.EnvDevTest,
// record.EnvDevApp) as that mode: test mode for EnvDevTest, and no env
// constraint either way.
func (f *Focus) oldEnv() {
	v := f.Constraints[FacetEnv]
	if v == nil || (*v != record.EnvDevTest && *v != record.EnvDevApp) {
		return
	}
	if *v == record.EnvDevTest {
		f.Tests = true
	}
	delete(f.Constraints, FacetEnv)
}

// Validate checks that the constraints name known facets and that env is
// not NULL (every record has one).
func (f Focus) Validate() error {
	for fc, v := range f.Constraints {
		if _, ok := knownFacet(string(fc)); !ok {
			return fmt.Errorf("focus: unknown facet %q", fc)
		}
		if fc == FacetEnv && v == nil {
			return fmt.Errorf("focus: env: want an environment such as %s", record.EnvDefault)
		}
	}
	return nil
}

// modeParam is the URL parameter of the mode, and modeTests its value for
// test mode (no parameter is app mode).
const (
	modeParam = "mode"
	modeTests = "tests"
)

// FocusFromValues reads a focus from URL parameters: the facet names and
// mode=tests (test mode); a LegacyFocusKeys key is skipped. The old
// tests=only and env=dev/test are test mode and env=dev/app app mode, read
// for one release, each with no env constraint. It returns nil, nil when
// neither a mode, the old tests nor a facet is present (service alone is
// still the page's alias of app). An empty facet value is NULL, but an env
// of "" or "*" is no constraint (All environments).
func FocusFromValues(v url.Values) (*Focus, error) {
	present := v.Has("tests") || v.Has(modeParam)
	for _, fc := range Facets {
		if v.Has(string(fc)) {
			present = true
		}
	}
	if !present {
		return nil, nil
	}
	var f Focus
	for _, fc := range Facets {
		if v.Has(string(fc)) && !(fc == FacetEnv && allEnvs(v.Get(string(fc)))) {
			f.set(fc, v.Get(string(fc)))
		}
	}
	f.oldEnv()
	if v.Get(modeParam) == modeTests || v.Get("tests") == oldTestsOnly {
		f.Tests = true
	}
	return &f, nil
}

// set constrains fc to s, an empty s meaning NULL.
func (f *Focus) set(fc Facet, s string) {
	if f.Constraints == nil {
		f.Constraints = map[Facet]*string{}
	}
	if s == "" {
		f.Constraints[fc] = nil
		return
	}
	f.Constraints[fc] = &s
}

// Values is the focus as URL parameters, FocusFromValues' inverse: NULL is
// an empty value, and test mode is mode=tests (never the old tests).
func (f Focus) Values() url.Values {
	v := url.Values{}
	for _, fc := range Facets {
		c, ok := f.Constraints[fc]
		if !ok {
			continue
		}
		if c == nil {
			v.Set(string(fc), "")
		} else {
			v.Set(string(fc), *c)
		}
	}
	if f.Tests {
		v.Set(modeParam, modeTests)
	}
	return v
}

// ParseFocusFlag reads the -focus flag's form: comma-separated key=value
// pairs of facets, as in "env=local/dev,branch=". An empty facet value is
// NULL, but env= and env=* are no constraint (All environments). The mode
// is not a facet (it is -tests), so the old modes as environments
// (env=dev/test, env=dev/app) are refused, as are the removed tests=, run=,
// at=, host=, service= and commit=.
func ParseFocusFlag(s string) (Focus, error) {
	var f Focus
	if strings.TrimSpace(s) == "" {
		return f, fmt.Errorf("focus: empty")
	}
	for _, p := range strings.Split(s, ",") {
		k, val, ok := strings.Cut(p, "=")
		k = strings.TrimSpace(k)
		if !ok {
			return f, fmt.Errorf("focus: %q: want key=value", p)
		}
		switch k {
		case "run":
			return f, fmt.Errorf("focus: run= was removed: filter on loghorn.run.id or service.instance.id, or set the range")
		case "tests":
			return f, fmt.Errorf("focus: tests= was removed: add -tests")
		case "at":
			return f, fmt.Errorf("focus: at= was removed: set the range")
		case "host":
			return f, fmt.Errorf("focus: host= was removed: filter on host.name")
		case "service":
			return f, fmt.Errorf("focus: service= was removed: filter on service.name, or name the app")
		case "commit":
			return f, fmt.Errorf("focus: commit= was removed: filter on vcs.ref.head.revision")
		default:
			fc, ok := knownFacet(k)
			if !ok {
				return f, fmt.Errorf("focus: unknown facet %q", k)
			}
			if fc == FacetEnv {
				switch val {
				case record.EnvDevTest:
					return f, fmt.Errorf("focus: env=%s was removed: test data is a mode now; add -tests", record.EnvDevTest)
				case record.EnvDevApp:
					return f, fmt.Errorf("focus: env=%s was removed: app data is the default; drop env= or use env=%s", record.EnvDevApp, record.EnvDefault)
				}
				if allEnvs(val) {
					delete(f.Constraints, fc)
					continue
				}
			}
			f.set(fc, val)
		}
	}
	return f, nil
}

// Key is the focus as canonical text, equal for equal focuses: the app, the
// constraints sorted by facet, then mode=tests in test mode.
func (f Focus) Key() string {
	names := make([]string, 0, len(f.Constraints))
	for fc := range f.Constraints {
		names = append(names, string(fc))
	}
	sort.Strings(names)
	var b strings.Builder
	b.WriteString("app=" + strconv.Quote(f.App))
	for _, n := range names {
		b.WriteString(" " + n + "=")
		if v := f.Constraints[Facet(n)]; v == nil {
			b.WriteString("null")
		} else {
			b.WriteString(strconv.Quote(*v))
		}
	}
	if f.Tests {
		b.WriteString(" mode=tests")
	}
	return b.String()
}

// String is the focus for people: "env=local/dev branch=(none)", with
// " (tests)" after it in test mode.
func (f Focus) String() string {
	var parts []string
	for _, fc := range Facets {
		v, ok := f.Constraints[fc]
		if !ok {
			continue
		}
		if v == nil {
			parts = append(parts, string(fc)+"=(none)")
		} else {
			parts = append(parts, string(fc)+"="+*v)
		}
	}
	if f.Tests {
		parts = append(parts, "(tests)")
	}
	return strings.Join(parts, " ")
}

// WorktreeFocus is the focus on one worktree (repo and branch; a nil one is
// NULL) of app in env (nil: All environments). repo and branch both nil is
// no worktree: neither is constrained.
func WorktreeFocus(app string, env, repo, branch *string) Focus {
	f := Focus{App: app, Constraints: map[Facet]*string{}}
	cp := func(v *string) *string {
		if v == nil {
			return nil
		}
		s := *v
		return &s
	}
	if env != nil {
		f.Constraints[FacetEnv] = cp(env)
	}
	if repo != nil || branch != nil {
		f.Constraints[FacetRepo] = cp(repo)
		f.Constraints[FacetBranch] = cp(branch)
	}
	return f
}
