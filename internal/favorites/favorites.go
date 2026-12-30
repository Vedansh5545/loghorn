// Package favorites keeps named queries: global ones in <base>/queries.toml,
// per-app ones in each app's svcconf folder, and built-ins in code that a
// global favorite of the same id overrides.
package favorites

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/BurntSushi/toml"
	"github.com/jimbeveridge/loghorn/internal/query"
	"github.com/jimbeveridge/loghorn/internal/svcconf"
)

// MaxNameLen is the longest favorite name accepted, in characters.
const MaxNameLen = 100

// FormatVersion is the format line of a favorites file this package writes.
const FormatVersion = 2

// allApps is the app key that means every app (the page's All).
const allApps = "*"

var (
	// ErrExists: another favorite in the same file has the name (ignoring case).
	ErrExists = errors.New("favorite already exists")
	// ErrNotFound: no favorite has the id.
	ErrNotFound = errors.New("favorite not found")
	// ErrBadName: the name is empty or over MaxNameLen characters.
	ErrBadName = fmt.Errorf("favorite name must be 1 to %d characters", MaxNameLen)
	// ErrBuiltin: the operation needs a built-in (hide), or can't apply to
	// an unedited one (delete), or would move an override out of the
	// global file.
	ErrBuiltin = errors.New("not allowed for this favorite: built-ins are reset and hidden, user favorites deleted")
	// ErrNeedApp: an app favorite was written under All. The text is what
	// the page shows.
	ErrNeedApp = errors.New("Choose an app to save")
)

// The modes a favorite can belong to: app data and test data.
const (
	ModeApp  = "app"
	ModeTest = "test"
)

// ModeOf is the mode a request's tests flag names.
func ModeOf(tests bool) string {
	if tests {
		return ModeTest
	}
	return ModeApp
}

// Favorite is a named query. Query.Columns holds its pinned columns; with
// Query.Fill (nil: on only when Columns is empty) it says what the table
// shows. Built-ins carry pinned columns in code. Modes are the modes it is
// listed in (none: app mode); a built-in's come from code, whatever its
// override says.
type Favorite struct {
	ID          string      `toml:"id" json:"id"`
	Name        string      `toml:"name" json:"name"`
	Description string      `toml:"description,omitempty" json:"description,omitempty"`
	Pin         int         `toml:"pin,omitempty,omitzero" json:"pin,omitempty"`
	Hidden      bool        `toml:"hidden,omitempty" json:"hidden,omitempty"`
	Modes       []string    `toml:"modes,omitempty" json:"modes,omitempty"`
	Query       query.Query `toml:"query" json:"query"`
}

// InMode reports whether f is listed in mode.
func (f Favorite) InMode(mode string) bool {
	if len(f.Modes) == 0 {
		return mode == ModeApp
	}
	return slices.Contains(f.Modes, mode)
}

// Scope says which file a favorite lives in.
type Scope string

// Scopes.
const (
	ScopeApp    Scope = "app"
	ScopeGlobal Scope = "global"
)

// Listed is a favorite as List shows it. Built-ins and their overrides are
// global (App "").
type Listed struct {
	Favorite
	Scope      Scope  `json:"scope"`
	App        string `json:"app,omitempty"`
	Builtin    bool   `json:"builtin,omitempty"`
	Overridden bool   `json:"overridden,omitempty"`
	ShowEmpty  bool   `json:"showEmpty,omitempty"`
}

// Book reads and writes the favorites files under Base (the svcconf base).
// Every method takes mu, so callers need not serialise.
type Book struct {
	Base string
	// Logf logs one line per notable event; nil is silent.
	Logf func(format string, args ...any)
	mu   sync.Mutex
}

// bookFile is a favorites file: format = 2, then [[favorite]] tables.
type bookFile struct {
	Format    int        `toml:"format"`
	Favorites []Favorite `toml:"favorite"`
}

// minimal reports an override that holds only a built-in's pin and hidden
// flag: a global entry with a built-in's id and an empty Name. Mark writes
// one, and so does Reset of a pinned or hidden built-in; the code's built-in
// shows with its pin and hidden flag.
func minimal(f Favorite) bool { return f.Name == "" }

func (b *Book) globalPath() string { return filepath.Join(b.Base, "queries.toml") }

func (b *Book) appPath(app string) string {
	return filepath.Join(svcconf.Dir(b.Base, app), "queries.toml")
}

// path is the file of one scope under app.
func (b *Book) path(app string, scope Scope) (string, error) {
	switch scope {
	case ScopeGlobal:
		return b.globalPath(), nil
	case ScopeApp:
		if app == allApps {
			return "", ErrNeedApp
		}
		if err := b.ensure(svcconf.Dir(b.Base, app), app); err != nil {
			return "", err
		}
		return b.appPath(app), nil
	}
	return "", fmt.Errorf("unknown scope %q: want app or global", scope)
}

// load reads one favorites file; an absent file is empty.
func load(path string) ([]Favorite, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var f bookFile
	if err := toml.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return canonOps(f.Favorites), nil
}

// canonOps is favs with every filter under its operator's current name
// (query.CanonOp), so what is listed or written never says in or not-in. It
// copies what it changes: the caller's filters stay as they are.
func canonOps(favs []Favorite) []Favorite {
	favs = slices.Clone(favs)
	for i := range favs {
		favs[i].Query.Filters = canonFilters(favs[i].Query.Filters)
	}
	return favs
}

func canonFilters(fs []query.Filter) []query.Filter {
	fs = slices.Clone(fs) // nil stays nil, so TOML leaves the key out
	for i := range fs {
		fs[i].Op = query.CanonOp(fs[i].Op)
		fs[i].Or = canonFilters(fs[i].Or)
	}
	return fs
}

// save replaces one favorites file atomically.
func save(path string, favs []Favorite) error {
	return svcconf.WriteAtomic(path, func(w io.Writer) error {
		return toml.NewEncoder(w).Encode(bookFile{Format: FormatVersion, Favorites: canonOps(favs)})
	})
}

func checkName(name string) error {
	if strings.TrimSpace(name) == "" || utf8.RuneCountInString(name) > MaxNameLen {
		return ErrBadName
	}
	return nil
}

func indexOf(favs []Favorite, id string) int {
	for i := range favs {
		if favs[i].ID == id {
			return i
		}
	}
	return -1
}

// nameTaken reports whether a user favorite other than skipID has the
// name, ignoring case. Built-in overrides don't count: built-in names may
// repeat (Logs "Errors" and Spans "Errors"), and only global entries can
// have a built-in's id (uniqueID never gives one out). Every write path
// that checks names must go through here, so it skips built-in ids too.
func nameTaken(favs []Favorite, name, skipID string) bool {
	for _, f := range favs {
		if _, bi := builtinByID(f.ID); bi {
			continue
		}
		if f.ID != skipID && !minimal(f) && strings.EqualFold(f.Name, name) {
			return true
		}
	}
	return false
}

// uniqueID returns base, or base_2, base_3, …: the first that no favorite
// of the file and no built-in has.
func uniqueID(favs []Favorite, base string) string {
	taken := map[string]bool{}
	for _, f := range favs {
		taken[f.ID] = true
	}
	for _, bi := range Builtins() {
		taken[bi.ID] = true
	}
	id := base
	for n := 2; taken[id]; n++ {
		id = base + "_" + strconv.Itoa(n)
	}
	return id
}

// isBuiltin reports whether id in scope names a built-in (built-ins and
// their overrides are global; a built-in id in an app file is ordinary).
func isBuiltin(scope Scope, id string) bool {
	_, ok := builtinByID(id)
	return ok && scope == ScopeGlobal
}

// List returns, for one app, the built-ins (overrides applied), the global
// favorites and that app's favorites, of those in mode (InMode). For "*" it
// returns the built-ins, the global favorites and every app's favorites.
// Order: pinned (by pin), then built-ins in code order, then the rest by
// name (ignoring case) and app; hidden built-ins last.
func (b *Book) List(app, mode string) ([]Listed, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	ls, err := b.list(app)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(ls, func(l Listed) bool { return !l.InMode(mode) }), nil
}

// list is List over every mode.
func (b *Book) list(app string) ([]Listed, error) {
	apps := []string{app}
	if app == allApps {
		var err error
		if apps, err = b.appKeys(); err != nil {
			return nil, err
		}
	}
	for _, a := range apps {
		if err := b.ensure(svcconf.Dir(b.Base, a), a); err != nil {
			return nil, err
		}
	}
	return b.listRaw(app)
}

// listRaw is list without converting v1 folders first (conversion itself
// needs the pins that exist).
func (b *Book) listRaw(app string) ([]Listed, error) {
	global, err := load(b.globalPath())
	if err != nil {
		return nil, err
	}
	builtins := Builtins()
	order := map[string]int{} // built-in id → code position
	for i, bi := range builtins {
		order[bi.ID] = i
	}
	overrides := map[string]Favorite{}
	var out []Listed
	for _, f := range global {
		if _, ok := order[f.ID]; ok {
			overrides[f.ID] = f
			continue
		}
		if minimal(f) {
			continue // the pin of a built-in that no longer exists
		}
		out = append(out, Listed{Favorite: f, Scope: ScopeGlobal})
	}
	for _, bi := range builtins {
		o, has := overrides[bi.ID]
		out = append(out, applyOverride(bi, o, has))
	}

	apps := []string{app}
	if app == allApps {
		if apps, err = b.appKeys(); err != nil {
			return nil, err
		}
	}
	for _, a := range apps {
		favs, err := load(b.appPath(a))
		if err != nil {
			return nil, err
		}
		for _, f := range favs {
			if !minimal(f) {
				out = append(out, Listed{Favorite: f, Scope: ScopeApp, App: a})
			}
		}
	}

	group := func(l Listed) int {
		switch {
		case l.Hidden:
			return 3
		case l.Pin > 0:
			return 0
		case l.Builtin:
			return 1
		}
		return 2
	}
	sort.SliceStable(out, func(i, j int) bool {
		x, y := out[i], out[j]
		gx, gy := group(x), group(y)
		if gx != gy {
			return gx < gy
		}
		if gx == 0 && x.Pin != y.Pin {
			return x.Pin < y.Pin
		}
		if x.Builtin && y.Builtin {
			return order[x.ID] < order[y.ID]
		}
		if x.Builtin != y.Builtin { // only among pinned ties
			return x.Builtin
		}
		if lx, ly := strings.ToLower(x.Name), strings.ToLower(y.Name); lx != ly {
			return lx < ly
		}
		return x.App < y.App
	})
	return out, nil
}

// applyOverride lists a built-in with its override o, when has is set.
func applyOverride(bi Builtin, o Favorite, has bool) Listed {
	l := Listed{Favorite: bi.Favorite, Scope: ScopeGlobal, Builtin: true, ShowEmpty: bi.ShowEmpty}
	if !has {
		return l
	}
	if minimal(o) {
		l.Pin, l.Hidden = o.Pin, o.Hidden
		return l
	}
	l.Favorite = o
	l.Modes = bi.Modes
	// An override saved before built-ins carried columns has none and no
	// fill: it would open fully adaptive, so it takes the code's columns,
	// hide and fill and keeps its own filters and name. One that sets fill
	// keeps its own columns, adaptive included.
	if len(o.Query.Columns) == 0 && o.Query.Fill == nil {
		l.Query.Columns = append([]string(nil), bi.Query.Columns...)
		l.Query.Hide = append([]string(nil), bi.Query.Hide...)
		if bi.Query.Fill != nil {
			f := *bi.Query.Fill
			l.Query.Fill = &f
		}
	}
	l.Overridden = true
	return l
}

// appKeys lists the apps that have a config folder, unescaped.
func (b *Book) appKeys() ([]string, error) {
	ents, err := os.ReadDir(filepath.Join(b.Base, "services"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var keys []string
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		k, err := svcconf.UnescapeKey(e.Name())
		if err != nil {
			continue // not a folder svcconf made
		}
		keys = append(keys, k)
	}
	return keys, nil
}

// listed finds one favorite in the list for app.
func (b *Book) listed(app string, scope Scope, id string) (Listed, error) {
	ls, err := b.list(app)
	if err != nil {
		return Listed{}, err
	}
	for _, l := range ls {
		if l.Scope == scope && l.ID == id && (scope == ScopeGlobal || l.App == app) {
			return l, nil
		}
	}
	return Listed{}, ErrNotFound
}

// Create stores f as a new favorite of scope, with ID a unique slug of its
// name. Pin and Hidden start unset (Mark sets them).
func (b *Book) Create(app string, scope Scope, f Favorite) (Listed, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := checkName(f.Name); err != nil {
		return Listed{}, err
	}
	path, err := b.path(app, scope)
	if err != nil {
		return Listed{}, err
	}
	favs, err := load(path)
	if err != nil {
		return Listed{}, err
	}
	if nameTaken(favs, f.Name, "") {
		return Listed{}, ErrExists
	}
	f.ID = uniqueID(favs, Slug(f.Name))
	f.Pin, f.Hidden = 0, false
	f.Query.Focus = nil // a favorite never keeps a focus
	if err := save(path, append(favs, f)); err != nil {
		return Listed{}, err
	}
	return b.listed(app, scope, f.ID)
}

// Update replaces the name, description and query of the favorite id in
// scope, keeping its id, pin and hidden flag, and its modes unless f names
// some. When to differs from scope it
// moves the favorite to the other file, keeping its id unless that clashes
// there. Updating a built-in with no override creates the override.
func (b *Book) Update(app string, scope Scope, id string, to Scope, f Favorite) (Listed, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := checkName(f.Name); err != nil {
		return Listed{}, err
	}
	src, err := b.path(app, scope)
	if err != nil {
		return Listed{}, err
	}
	dst, err := b.path(app, to)
	if err != nil {
		return Listed{}, err
	}
	favs, err := load(src)
	if err != nil {
		return Listed{}, err
	}
	builtin := isBuiltin(scope, id)
	i := indexOf(favs, id)
	if i < 0 && !builtin {
		return Listed{}, ErrNotFound
	}
	if builtin && to != ScopeGlobal {
		return Listed{}, ErrBuiltin // an override lives in the global file
	}
	next := Favorite{ID: id, Name: f.Name, Description: f.Description, Query: f.Query}
	next.Query.Focus = nil // a favorite never keeps a focus
	if i >= 0 {
		next.Pin, next.Hidden = favs[i].Pin, favs[i].Hidden
		next.Modes = favs[i].Modes
	}
	if len(f.Modes) > 0 {
		next.Modes = f.Modes
	}
	if builtin {
		next.Modes = nil // the code's apply
	}

	if to == scope {
		// An override may keep or take any name, like the built-in it edits.
		if !builtin && nameTaken(favs, next.Name, id) {
			return Listed{}, ErrExists
		}
		if i >= 0 {
			favs[i] = next
		} else {
			favs = append(favs, next)
		}
		if err := save(src, favs); err != nil {
			return Listed{}, err
		}
		return b.listed(app, to, id)
	}

	// A move. Write the destination first: a failure between the two
	// writes leaves a copy in both files, never in neither.
	other, err := load(dst)
	if err != nil {
		return Listed{}, err
	}
	if nameTaken(other, next.Name, "") {
		return Listed{}, ErrExists
	}
	if indexOf(other, id) >= 0 || isBuiltin(to, id) {
		next.ID = uniqueID(other, id)
	}
	if err := save(dst, append(other, next)); err != nil {
		return Listed{}, err
	}
	// i >= 0 here: only a built-in can be missing, and it can't move.
	if err := save(src, append(favs[:i:i], favs[i+1:]...)); err != nil {
		return Listed{}, err
	}
	return b.listed(app, to, next.ID)
}

// Delete removes the favorite id from scope. For a built-in's override it
// is Reset: the override's name, description and query go, and its pin and
// hidden flag stay. An unedited built-in gives ErrBuiltin.
func (b *Book) Delete(app string, scope Scope, id string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	path, err := b.path(app, scope)
	if err != nil {
		return err
	}
	favs, err := load(path)
	if err != nil {
		return err
	}
	builtin := isBuiltin(scope, id)
	i := indexOf(favs, id)
	switch {
	case builtin && (i < 0 || minimal(favs[i])):
		return ErrBuiltin
	case i < 0:
		return ErrNotFound
	case builtin && (favs[i].Pin > 0 || favs[i].Hidden):
		favs[i] = Favorite{ID: id, Pin: favs[i].Pin, Hidden: favs[i].Hidden}
	default:
		favs = append(favs[:i:i], favs[i+1:]...)
	}
	return save(path, favs)
}

// Mark pins or unpins (pinned) and hides or shows (hidden) the favorite id;
// a nil pointer leaves that flag alone. Pinning puts it after every pinned
// favorite listed for app, and keeps the place of one already pinned. Only
// built-ins can be hidden (ErrBuiltin otherwise). A built-in with no
// override gets a minimal one.
func (b *Book) Mark(app string, scope Scope, id string, pinned, hidden *bool) (Listed, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	path, err := b.path(app, scope)
	if err != nil {
		return Listed{}, err
	}
	favs, err := load(path)
	if err != nil {
		return Listed{}, err
	}
	builtin := isBuiltin(scope, id)
	if hidden != nil && *hidden && !builtin {
		return Listed{}, ErrBuiltin
	}
	i := indexOf(favs, id)
	if i < 0 {
		if !builtin {
			return Listed{}, ErrNotFound
		}
		favs = append(favs, Favorite{ID: id})
		i = len(favs) - 1
	}
	f := &favs[i]
	if pinned != nil {
		switch {
		case !*pinned:
			f.Pin = 0
		case f.Pin == 0:
			ls, err := b.list(app)
			if err != nil {
				return Listed{}, err
			}
			top := 0
			for _, l := range ls {
				top = max(top, l.Pin)
			}
			f.Pin = top + 1
		}
	}
	if hidden != nil {
		f.Hidden = *hidden
	}
	if builtin && minimal(*f) && f.Pin == 0 && !f.Hidden {
		favs = append(favs[:i:i], favs[i+1:]...) // nothing left to keep
	}
	if err := save(path, favs); err != nil {
		return Listed{}, err
	}
	return b.listed(app, scope, id)
}
