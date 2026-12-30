package favorites

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jimbeveridge/loghorn/internal/query"
	"github.com/jimbeveridge/loghorn/internal/svcconf"
)

func newBook(t *testing.T) *Book {
	t.Helper()
	return &Book{Base: filepath.Join(t.TempDir(), "loghorn")}
}

func fav(name string) Favorite {
	return Favorite{Name: name, Query: query.Query{Source: "otel", Search: name}}
}

func mustCreate(t *testing.T, b *Book, app string, scope Scope, f Favorite) Listed {
	t.Helper()
	l, err := b.Create(app, scope, f)
	if err != nil {
		t.Fatalf("Create %q (%s/%s): %v", f.Name, scope, app, err)
	}
	return l
}

func mustList(t *testing.T, b *Book, app string) []Listed {
	t.Helper()
	ls, err := b.List(app, ModeApp)
	if err != nil {
		t.Fatalf("List(%q): %v", app, err)
	}
	return ls
}

// appBuiltins are the built-ins app mode lists.
func appBuiltins() []Builtin {
	return slices.DeleteFunc(Builtins(), func(b Builtin) bool { return !b.InMode(ModeApp) })
}

// find returns the listed favorite with the given scope, app and id.
func find(ls []Listed, scope Scope, app, id string) (Listed, int) {
	for i, l := range ls {
		if l.Scope == scope && l.App == app && l.ID == id {
			return l, i
		}
	}
	return Listed{}, -1
}

func count(ls []Listed, id string) int {
	n := 0
	for _, l := range ls {
		if l.ID == id {
			n++
		}
	}
	return n
}

func ptr(v bool) *bool { return &v }

func TestSlug(t *testing.T) {
	for in, want := range map[string]string{
		"Server · HTTP":         "server_http",
		"  Slow /checkout!! ":   "slow_checkout",
		"日本":                    "fav",
		"5xx":                   "f_5xx",
		strings.Repeat("a", 60): strings.Repeat("a", 48),
		"":                      "fav",
	} {
		if got := Slug(in); got != want {
			t.Errorf("Slug(%q) = %q; want %q", in, got, want)
		}
	}
}

func TestCreateIDsUnique(t *testing.T) {
	b := newBook(t)
	mustCreate(t, b, "shop-api", ScopeApp, fav("Slow"))
	if _, err := b.Create("shop-api", ScopeApp, fav("slow")); !errors.Is(err, ErrExists) {
		t.Fatalf("second Slow (case differs) = %v; want ErrExists", err)
	}

	b = newBook(t)
	a := mustCreate(t, b, "shop-api", ScopeApp, fav("slow!"))
	c := mustCreate(t, b, "shop-api", ScopeApp, fav("slow?"))
	if a.ID != "slow" || c.ID != "slow_2" {
		t.Fatalf("ids = %q, %q; want slow, slow_2", a.ID, c.ID)
	}

	e := mustCreate(t, b, "", ScopeGlobal, fav("Errors"))
	if e.ID == "log_errors" || e.ID == "span_errors" || e.ID == "" {
		t.Fatalf("global Errors id = %q; want a non-built-in id", e.ID)
	}
	// An id that equals a built-in's gets a suffix.
	k := mustCreate(t, b, "", ScopeGlobal, fav("kind server"))
	if k.ID != "kind_server_2" {
		t.Fatalf("id of %q = %q; want kind_server_2", "kind server", k.ID)
	}

	for _, name := range []string{"", "   ", strings.Repeat("x", MaxNameLen+1)} {
		if _, err := b.Create("shop-api", ScopeApp, fav(name)); !errors.Is(err, ErrBadName) {
			t.Errorf("Create(%q) = %v; want ErrBadName", name, err)
		}
	}
}

func TestRenameKeepsID(t *testing.T) {
	b := newBook(t)
	a := mustCreate(t, b, "shop-api", ScopeApp, fav("Slow checkout"))
	nf := fav("Very slow checkout")
	nf.Description = "over 2s"
	got, err := b.Update("shop-api", ScopeApp, a.ID, ScopeApp, nf)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != a.ID || got.Name != "Very slow checkout" || got.Description != "over 2s" {
		t.Fatalf("Update = %+v; want id %q kept, new name and description", got, a.ID)
	}
	ls := mustList(t, b, "shop-api")
	if l, i := find(ls, ScopeApp, "shop-api", a.ID); i < 0 || l.Name != "Very slow checkout" || l.Query.Search != nf.Query.Search {
		t.Fatalf("listed = %+v (at %d)", l, i)
	}
	if _, err := b.Update("shop-api", ScopeApp, "nope", ScopeApp, nf); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Update missing = %v; want ErrNotFound", err)
	}
	// A name taken by another favorite of the file is refused.
	mustCreate(t, b, "shop-api", ScopeApp, fav("Other"))
	if _, err := b.Update("shop-api", ScopeApp, a.ID, ScopeApp, fav("OTHER")); !errors.Is(err, ErrExists) {
		t.Fatalf("rename onto a taken name = %v; want ErrExists", err)
	}
}

func TestScopes(t *testing.T) {
	b := newBook(t)
	s := mustCreate(t, b, "shop-api", ScopeApp, fav("Checkout"))
	g := mustCreate(t, b, "shop-api", ScopeGlobal, fav("Everywhere"))
	if s.Scope != ScopeApp || s.App != "shop-api" || g.Scope != ScopeGlobal || g.App != "" {
		t.Fatalf("created = %+v, %+v", s, g)
	}

	ls := mustList(t, b, "shop-api")
	if _, i := find(ls, ScopeApp, "shop-api", s.ID); i < 0 {
		t.Fatalf("shop-api list lacks its own favorite: %+v", ls)
	}
	if _, i := find(ls, ScopeGlobal, "", g.ID); i < 0 {
		t.Fatalf("shop-api list lacks the global favorite: %+v", ls)
	}
	for _, bi := range appBuiltins() {
		l, i := find(ls, ScopeGlobal, "", bi.ID)
		if i < 0 || !l.Builtin || l.Overridden || l.ShowEmpty != bi.ShowEmpty {
			t.Fatalf("built-in %s listed as %+v (at %d)", bi.ID, l, i)
		}
	}
	if len(ls) != len(appBuiltins())+2 {
		t.Fatalf("shop-api lists %d; want %d", len(ls), len(appBuiltins())+2)
	}

	ls = mustList(t, b, "mail-worker")
	if _, i := find(ls, ScopeGlobal, "", g.ID); i < 0 {
		t.Fatalf("mail-worker lacks the global favorite")
	}
	if count(ls, s.ID) != 0 {
		t.Fatalf("mail-worker shows shop-api's favorite: %+v", ls)
	}

	mustCreate(t, b, "mail-worker", ScopeApp, fav("Bounces"))
	mustCreate(t, b, "a/b", ScopeApp, fav("Odd app"))
	ls = mustList(t, b, "*")
	if l, i := find(ls, ScopeApp, "shop-api", s.ID); i < 0 || l.Name != "Checkout" {
		t.Fatalf("All lacks shop-api's favorite: %+v", ls)
	}
	if _, i := find(ls, ScopeApp, "mail-worker", "bounces"); i < 0 {
		t.Fatalf("All lacks mail-worker's favorite")
	}
	if _, i := find(ls, ScopeApp, "a/b", "odd_app"); i < 0 {
		t.Fatalf("All lacks the escaped app's favorite (app key not unescaped?)")
	}
	if _, i := find(ls, ScopeGlobal, "", g.ID); i < 0 {
		t.Fatalf("All lacks the global favorite")
	}

	if _, err := b.Create("*", ScopeApp, fav("Nope")); !errors.Is(err, ErrNeedApp) {
		t.Fatalf("Create app scope under * = %v; want ErrNeedApp", err)
	}
	if _, err := b.Create("*", ScopeGlobal, fav("Fine")); err != nil {
		t.Fatalf("Create global under * = %v", err)
	}
	if _, err := os.Stat(filepath.Join(svcconf.Dir(b.Base, "shop-api"), "queries.toml")); err != nil {
		t.Fatalf("app file: %v", err)
	}
	if _, err := os.Stat(filepath.Join(b.Base, "queries.toml")); err != nil {
		t.Fatalf("global file: %v", err)
	}
}

func TestMoveScope(t *testing.T) {
	b := newBook(t)
	a := mustCreate(t, b, "shop-api", ScopeApp, fav("Checkout"))
	if _, err := b.Mark("shop-api", ScopeApp, a.ID, ptr(true), nil); err != nil {
		t.Fatal(err)
	}
	got, err := b.Update("shop-api", ScopeApp, a.ID, ScopeGlobal, fav("Checkout"))
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != a.ID || got.Scope != ScopeGlobal || got.Pin != 1 {
		t.Fatalf("moved = %+v; want same id, global, still pinned", got)
	}
	ls := mustList(t, b, "shop-api")
	if count(ls, a.ID) != 1 {
		t.Fatalf("after move %q is listed %d times", a.ID, count(ls, a.ID))
	}
	if _, i := find(ls, ScopeGlobal, "", a.ID); i < 0 {
		t.Fatalf("moved favorite not global")
	}
	if _, i := find(mustList(t, b, "mail-worker"), ScopeGlobal, "", a.ID); i < 0 {
		t.Fatalf("moved favorite not listed under another app")
	}

	// Moving onto an id the other file already holds keeps both, with a
	// new id for the moved one.
	mustCreate(t, b, "shop-api", ScopeApp, fav("Other"))
	g2 := mustCreate(t, b, "", ScopeGlobal, fav("Other"))
	if g2.ID != "other" {
		t.Fatalf("g2 id = %q", g2.ID)
	}
	if _, err := b.Update("shop-api", ScopeGlobal, "other", ScopeApp, fav("Other 2")); err != nil {
		t.Fatal(err)
	}
	ls = mustList(t, b, "shop-api")
	if _, i := find(ls, ScopeApp, "shop-api", "other_2"); i < 0 || count(ls, "other") != 1 {
		t.Fatalf("clashing move: %+v", ls)
	}
	if _, err := b.Update("*", ScopeGlobal, a.ID, ScopeApp, fav("Checkout")); !errors.Is(err, ErrNeedApp) {
		t.Fatalf("move to app under * = %v; want ErrNeedApp", err)
	}
}

func TestBuiltinOverrideAndReset(t *testing.T) {
	var orig Builtin
	for _, bi := range Builtins() {
		if bi.ID == "server_http" {
			orig = bi
		}
	}
	for _, mark := range []string{"none", "pin", "hide"} {
		t.Run(mark, func(t *testing.T) {
			b := newBook(t)
			switch mark {
			case "pin":
				if _, err := b.Mark("shop-api", ScopeGlobal, "server_http", ptr(true), nil); err != nil {
					t.Fatal(err)
				}
			case "hide":
				if _, err := b.Mark("shop-api", ScopeGlobal, "server_http", nil, ptr(true)); err != nil {
					t.Fatal(err)
				}
			}
			edit := orig.Favorite
			edit.Name = "My HTTP"
			edit.Description = "mine"
			edit.Query.Filters = append(append([]query.Filter(nil), orig.Query.Filters...),
				query.Filter{Field: "http.route", Op: "=", Values: []string{"/checkout"}})
			got, err := b.Update("shop-api", ScopeGlobal, "server_http", ScopeGlobal, edit)
			if err != nil {
				t.Fatal(err)
			}
			check := func(when string, l Listed, overridden bool) {
				t.Helper()
				if !l.Builtin || l.Overridden != overridden || l.Scope != ScopeGlobal || !l.ShowEmpty {
					t.Fatalf("%s: %+v", when, l)
				}
				if (l.Pin != 0) != (mark == "pin") || l.Hidden != (mark == "hide") {
					t.Fatalf("%s: pin %d hidden %v; mark was %s", when, l.Pin, l.Hidden, mark)
				}
			}
			check("Update result", got, true)
			ls := mustList(t, b, "shop-api")
			if count(ls, "server_http") != 1 {
				t.Fatalf("server_http listed %d times", count(ls, "server_http"))
			}
			l, _ := find(ls, ScopeGlobal, "", "server_http")
			check("after edit", l, true)
			if l.Name != "My HTTP" || len(l.Query.Filters) != len(orig.Query.Filters)+1 {
				t.Fatalf("override not applied: %+v", l)
			}

			if err := b.Delete("shop-api", ScopeGlobal, "server_http"); err != nil {
				t.Fatalf("Reset: %v", err)
			}
			ls = mustList(t, b, "mail-worker")
			l, _ = find(ls, ScopeGlobal, "", "server_http")
			check("after reset", l, false)
			if l.Name != orig.Name || l.Description != orig.Description || !reflect.DeepEqual(l.Query, orig.Query) {
				t.Fatalf("after reset = %+v; want the code's built-in", l)
			}
			if count(ls, "server_http") != 1 {
				t.Fatalf("server_http listed %d times after reset", count(ls, "server_http"))
			}
			if err := b.Delete("shop-api", ScopeGlobal, "server_http"); !errors.Is(err, ErrBuiltin) {
				t.Fatalf("Delete unedited built-in = %v; want ErrBuiltin", err)
			}
		})
	}
	// Built-in names may repeat: both Errors built-ins can be edited
	// keeping their name, even with a user favorite named Errors.
	b := newBook(t)
	mustCreate(t, b, "", ScopeGlobal, fav("Errors"))
	for _, id := range []string{"span_errors", "log_errors"} {
		bi, _ := builtinByID(id)
		edit := bi.Favorite
		edit.Description = "edited"
		if _, err := b.Update("shop-api", ScopeGlobal, id, ScopeGlobal, edit); err != nil {
			t.Fatalf("edit %s keeping its name: %v", id, err)
		}
	}
	if _, err := b.Create("", ScopeGlobal, fav("errors")); !errors.Is(err, ErrExists) {
		t.Fatalf("second user Errors = %v; want ErrExists", err)
	}
	if _, err := b.Create("", ScopeGlobal, fav("Stack dumps")); err != nil {
		t.Fatalf("user favorite named like a built-in: %v", err)
	}
	if err := b.Delete("shop-api", ScopeGlobal, "kind_server"); !errors.Is(err, ErrBuiltin) {
		t.Fatalf("Delete built-in = %v; want ErrBuiltin", err)
	}
	// A built-in id in an app file is an ordinary id: not found.
	if err := b.Delete("shop-api", ScopeApp, "kind_server"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Delete app kind_server = %v; want ErrNotFound", err)
	}
}

func TestHideBuiltin(t *testing.T) {
	b := newBook(t)
	before := mustList(t, b, "shop-api")
	_, place := find(before, ScopeGlobal, "", "client_db")
	got, err := b.Mark("shop-api", ScopeGlobal, "client_db", nil, ptr(true))
	if err != nil {
		t.Fatal(err)
	}
	if !got.Hidden || !got.Builtin || got.Overridden {
		t.Fatalf("Mark hidden = %+v", got)
	}
	ls := mustList(t, b, "shop-api")
	if l := ls[len(ls)-1]; l.ID != "client_db" || !l.Hidden {
		t.Fatalf("hidden built-in not last: last is %+v", l)
	}
	if _, err := b.Mark("shop-api", ScopeGlobal, "client_db", nil, ptr(false)); err != nil {
		t.Fatal(err)
	}
	ls = mustList(t, b, "shop-api")
	if l, i := find(ls, ScopeGlobal, "", "client_db"); i != place || l.Hidden {
		t.Fatalf("unhidden at %d (%+v); want back at %d", i, l, place)
	}
	// Unhiding leaves no override behind.
	if data, err := os.ReadFile(filepath.Join(b.Base, "queries.toml")); err == nil && strings.Contains(string(data), "client_db") {
		t.Fatalf("global file still holds client_db:\n%s", data)
	}

	a := mustCreate(t, b, "shop-api", ScopeApp, fav("Mine"))
	if _, err := b.Mark("shop-api", ScopeApp, a.ID, nil, ptr(true)); !errors.Is(err, ErrBuiltin) {
		t.Fatalf("hide user favorite = %v; want ErrBuiltin", err)
	}
	g := mustCreate(t, b, "", ScopeGlobal, fav("Global mine"))
	if _, err := b.Mark("shop-api", ScopeGlobal, g.ID, nil, ptr(true)); !errors.Is(err, ErrBuiltin) {
		t.Fatalf("hide global favorite = %v; want ErrBuiltin", err)
	}
	if _, err := b.Mark("shop-api", ScopeApp, "nope", ptr(true), nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Mark missing = %v; want ErrNotFound", err)
	}
}

func TestPinOrder(t *testing.T) {
	b := newBook(t)
	a := mustCreate(t, b, "shop-api", ScopeApp, fav("Zed A"))
	g := mustCreate(t, b, "shop-api", ScopeGlobal, fav("Glob"))
	bb := mustCreate(t, b, "shop-api", ScopeApp, fav("Alpha B"))
	mustCreate(t, b, "shop-api", ScopeApp, fav("Unpinned"))
	for _, x := range []Listed{a, g, bb} {
		if _, err := b.Mark("shop-api", x.Scope, x.ID, ptr(true), nil); err != nil {
			t.Fatal(err)
		}
	}
	ids := func(ls []Listed, n int) []string {
		var out []string
		for _, l := range ls[:n] {
			out = append(out, l.ID)
		}
		return out
	}
	ls := mustList(t, b, "shop-api")
	if got := ids(ls, 4); !reflect.DeepEqual(got, []string{a.ID, g.ID, bb.ID, Builtins()[0].ID}) {
		t.Fatalf("order = %v; want A, G, B, then built-ins", got)
	}
	// Pinning again keeps the position.
	if l, err := b.Mark("shop-api", ScopeApp, a.ID, ptr(true), nil); err != nil || l.Pin != 1 {
		t.Fatalf("re-pin = %+v, %v; want pin 1 kept", l, err)
	}
	if _, i := find(mustList(t, b, "mail-worker"), ScopeGlobal, "", g.ID); i != 0 {
		t.Fatalf("under mail-worker, pinned G at %d; want 0", i)
	}
	if _, err := b.Mark("shop-api", ScopeGlobal, g.ID, ptr(false), nil); err != nil {
		t.Fatal(err)
	}
	ls = mustList(t, b, "shop-api")
	if got := ids(ls, 3); !reflect.DeepEqual(got, []string{a.ID, bb.ID, Builtins()[0].ID}) {
		t.Fatalf("after unpin G = %v; want A, B, built-ins", got)
	}
	// The rest sort by name, ignoring case, after the built-ins.
	n := len(appBuiltins())
	rest := ls[2+n:]
	var names []string
	for _, l := range rest {
		names = append(names, l.Name)
	}
	if !reflect.DeepEqual(names, []string{"Glob", "Unpinned"}) {
		t.Fatalf("rest = %v", names)
	}
	// Pinning under All for a global favorite counts every app's pins.
	if l, err := b.Mark("*", ScopeGlobal, g.ID, ptr(true), nil); err != nil || l.Pin != 4 {
		t.Fatalf("pin G under * = %+v, %v; want pin 4 (B holds 3)", l, err)
	}
	if _, err := b.Mark("*", ScopeApp, a.ID, ptr(false), nil); !errors.Is(err, ErrNeedApp) {
		t.Fatalf("app Mark under * = %v; want ErrNeedApp", err)
	}
}

func TestWriteFormat(t *testing.T) {
	b := newBook(t)
	mustCreate(t, b, "shop-api", ScopeApp, fav("Plain"))
	path := filepath.Join(svcconf.Dir(b.Base, "shop-api"), "queries.toml")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(data), "format = 2\n") {
		t.Fatalf("file starts %q; want format = 2", data[:min(len(data), 40)])
	}
	if strings.Contains(string(data), "columns") {
		t.Fatalf("favorite without columns wrote a columns key:\n%s", data)
	}
	withCols := fav("Cols")
	withCols.Query.Columns = []string{"name", "duration"}
	mustCreate(t, b, "shop-api", ScopeApp, withCols)
	l, _ := find(mustList(t, b, "shop-api"), ScopeApp, "shop-api", "cols")
	if !reflect.DeepEqual(l.Query.Columns, []string{"name", "duration"}) {
		t.Fatalf("columns = %v", l.Query.Columns)
	}
	ents, _ := os.ReadDir(filepath.Dir(path))
	if len(ents) != 1 {
		t.Fatalf("app dir holds %v; want only queries.toml", ents)
	}
}

func TestFavoriteDropsFocus(t *testing.T) {
	b := newBook(t)
	branch := "main"
	f := fav("Slow")
	f.Query.Focus = &query.Focus{Constraints: map[query.Facet]*string{query.FacetBranch: &branch}}
	l := mustCreate(t, b, "shop-api", ScopeApp, f)
	if l.Query.Focus != nil {
		t.Errorf("Create: Listed.Query.Focus = %+v; want nil", l.Query.Focus)
	}
	u, err := b.Update("shop-api", ScopeApp, l.ID, ScopeApp, f)
	if err != nil {
		t.Fatal(err)
	}
	if u.Query.Focus != nil {
		t.Errorf("Update: Listed.Query.Focus = %+v; want nil", u.Query.Focus)
	}
	if f.Query.Focus == nil {
		t.Error("Create cleared the caller's focus")
	}
	err = filepath.Walk(b.Base, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if strings.Contains(string(data), "focus") || strings.Contains(string(data), "laptop") {
			t.Errorf("%s keeps the focus:\n%s", p, data)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestLegacyOverrideTakesBuiltinColumns(t *testing.T) {
	b := newBook(t)
	legacy := Favorite{Name: "Mine", Query: query.Query{Source: "otel", Search: "x", Columns: []string{}}}
	if _, err := b.Update("", ScopeGlobal, "server_http", ScopeGlobal, legacy); err != nil {
		t.Fatal(err)
	}
	bi, _ := builtinByID("server_http")
	got, _ := find(mustList(t, b, ""), ScopeGlobal, "", "server_http")
	if got.Name != "Mine" || got.Query.Search != "x" || !got.Overridden {
		t.Fatalf("override not applied: %+v", got)
	}
	if !reflect.DeepEqual(got.Query.Columns, bi.Query.Columns) || got.Query.Fill == nil || !*got.Query.Fill {
		t.Errorf("columns %v fill %v, want the built-in's %v and true", got.Query.Columns, got.Query.Fill, bi.Query.Columns)
	}

	on := true
	adaptive := Favorite{Name: "Mine", Query: query.Query{Source: "otel", Fill: &on}}
	if _, err := b.Update("", ScopeGlobal, "server_http", ScopeGlobal, adaptive); err != nil {
		t.Fatal(err)
	}
	got, _ = find(mustList(t, b, ""), ScopeGlobal, "", "server_http")
	if len(got.Query.Columns) != 0 || got.Query.Fill == nil || !*got.Query.Fill {
		t.Errorf("fill=true override changed: columns %v fill %v", got.Query.Columns, got.Query.Fill)
	}
}

func TestFillRoundTripsTOML(t *testing.T) {
	b := newBook(t)
	off, on := false, true
	for name, fill := range map[string]*bool{"off": &off, "on": &on, "unset": nil} {
		f := Favorite{Name: name, Query: query.Query{Source: "otel", Columns: []string{"timestamp"}, Hide: []string{"a"}, Fill: fill}}
		mustCreate(t, b, "", ScopeGlobal, f)
	}
	ls := mustList(t, b, "")
	for name, fill := range map[string]*bool{"off": &off, "on": &on, "unset": nil} {
		var got *Listed
		for i := range ls {
			if ls[i].Name == name && !ls[i].Builtin {
				got = &ls[i]
			}
		}
		if got == nil {
			t.Fatalf("%s not listed", name)
		}
		if !reflect.DeepEqual(got.Query.Fill, fill) || !reflect.DeepEqual(got.Query.Hide, []string{"a"}) {
			t.Errorf("%s: fill %v hide %v, want %v", name, got.Query.Fill, got.Query.Hide, fill)
		}
	}
	data, err := os.ReadFile(filepath.Join(b.Base, "queries.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(data), "fill"); n != 2 {
		t.Errorf("queries.toml has %d fill keys, want 2 (nil writes none):\n%s", n, data)
	}
}

// TestListByMode: a favorite is listed only in its modes (none: app mode),
// and the file keeps modes, omitting it when empty.
func TestListByMode(t *testing.T) {
	b := newBook(t)
	plain := mustCreate(t, b, "shop", ScopeApp, fav("plain"))
	tf, both := fav("only tests"), fav("both")
	tf.Modes = []string{ModeTest}
	both.Modes = []string{ModeApp, ModeTest}
	only := mustCreate(t, b, "shop", ScopeApp, tf)
	two := mustCreate(t, b, "shop", ScopeApp, both)
	if !reflect.DeepEqual(only.Modes, []string{ModeTest}) {
		t.Errorf("created modes = %v", only.Modes)
	}
	for mode, want := range map[string]map[string]bool{
		ModeApp:  {plain.ID: true, two.ID: true},
		ModeTest: {only.ID: true, two.ID: true},
	} {
		ls, err := b.List("shop", mode)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]bool{}
		for _, l := range ls {
			if !l.Builtin {
				got[l.ID] = true
			}
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s mode lists %v, want %v", mode, got, want)
		}
	}
	data, err := os.ReadFile(b.appPath("shop"))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(data), "modes ="); n != 2 {
		t.Errorf("%d modes lines, want 2:\n%s", n, data)
	}
	saved, err := load(b.appPath("shop"))
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range [][]string{nil, {ModeTest}, {ModeApp, ModeTest}} {
		if !reflect.DeepEqual(saved[i].Modes, want) {
			t.Errorf("%s: loaded modes %v, want %v", saved[i].ID, saved[i].Modes, want)
		}
	}

	// An update that names no modes (a rename) keeps them, a move too; one
	// that names modes replaces them.
	u, err := b.Update("shop", ScopeApp, only.ID, ScopeGlobal, fav("renamed"))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(u.Modes, []string{ModeTest}) {
		t.Errorf("modes after a move = %v", u.Modes)
	}
	next := fav("renamed")
	next.Modes = []string{ModeApp}
	if u, err = b.Update("shop", ScopeGlobal, u.ID, ScopeGlobal, next); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(u.Modes, []string{ModeApp}) {
		t.Errorf("modes after an update naming them = %v", u.Modes)
	}
}

func TestModeOf(t *testing.T) {
	if ModeOf(false) != "app" || ModeOf(true) != "test" {
		t.Errorf("ModeOf = %q, %q", ModeOf(false), ModeOf(true))
	}
	if !(Favorite{}).InMode(ModeApp) || (Favorite{}).InMode(ModeTest) {
		t.Error("a favorite with no modes belongs to app mode only")
	}
}

func TestInReadAsEquals(t *testing.T) {
	b := newBook(t)
	data := []byte(`format = 2

[[favorite]]
  id = "old"
  name = "Old"
  [favorite.query]
    source = "otel"
    [[favorite.query.filters]]
      field = "name"
      op = "in"
      values = ["a", "b"]
    [[favorite.query.filters]]
      field = "status"
      op = "="
      values = ["1"]
      [[favorite.query.filters.or]]
        field = "status"
        op = "not-in"
        values = ["2"]
`)
	path := b.globalPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	l, at := find(mustList(t, b, "shop"), ScopeGlobal, "", "old")
	if at < 0 {
		t.Fatal("favorite not listed")
	}
	got := l.Query.Filters
	if len(got) != 2 || got[0].Op != "=" || len(got[1].Or) != 1 || got[1].Or[0].Op != "!=" {
		t.Fatalf("filters = %+v", got)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(after, data) {
		t.Fatalf("listing rewrote the file:\n%s", after)
	}
}

func TestSaveWritesEquals(t *testing.T) {
	b := newBook(t)
	f := fav("Posted")
	f.Query.Filters = []query.Filter{{Field: "name", Op: "in", Values: []string{"a"},
		Or: []query.Filter{{Field: "name", Op: "not-in", Values: []string{"b"}}}}}
	mustCreate(t, b, "shop", ScopeApp, f)
	data, err := os.ReadFile(b.appPath("shop"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`op = "="`, `op = "!="`} {
		if !strings.Contains(string(data), want) {
			t.Errorf("no %s in:\n%s", want, data)
		}
	}
	if f.Query.Filters[0].Op != "in" || f.Query.Filters[0].Or[0].Op != "not-in" {
		t.Errorf("save changed the caller's filters: %+v", f.Query.Filters)
	}
}
