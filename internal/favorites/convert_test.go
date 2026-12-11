package favorites

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/query"
	"github.com/jimbeveridge/loghorn/internal/svcconf"
)

const v1Queries1 = `[[favorite]]
name = "slow checkout"
[favorite.query]
stream = "checkout"
source = "log"
columns = ["timestamp", "message"]
search = "slow"
[favorite.query.range]
from = "1h"
to = "now"
[[favorite.query.filters]]
field = "latency"
op = ">"
values = ["500"]

[[favorite]]
name = "otlp logs"
[favorite.query]
stream = "otel"

[[favorite]]
name = "requests"
[favorite.query]
stream = "http-request"

[[favorite]]
name = "db calls"
[favorite.query]
stream = "db"
source = "otel"
[[favorite.query.filters]]
field = "duration"
op = ">"
values = ["100"]

[[favorite]]
name = "cart"
[favorite.query]
stream = "GET /cart"
source = "otel"

[[favorite]]
name = "everything"
[favorite.query]
stream = "*"
`

type convSetup struct {
	b    *Book
	dir  string
	logs *[]string
	mu   *sync.Mutex
}

func newConv(t *testing.T, queries, pins string) convSetup {
	t.Helper()
	b := newBook(t)
	var mu sync.Mutex
	var logs []string
	b.Logf = func(f string, a ...any) {
		mu.Lock()
		defer mu.Unlock()
		logs = append(logs, strings.TrimSpace(fmt.Sprintf(f, a...)))
	}
	dir := svcconf.Dir(b.Base, "shop-api")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if queries != "" {
		writeFile(t, filepath.Join(dir, "queries.toml"), queries)
	}
	if pins != "" {
		writeFile(t, filepath.Join(dir, "pins.toml"), pins)
	}
	return convSetup{b, dir, &logs, &mu}
}

func writeFile(t *testing.T, path, s string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (c convSetup) logText() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return strings.Join(*c.logs, "\n")
}

func byName(ls []Listed, name string) (Listed, bool) {
	for _, l := range ls {
		if l.Name == name && l.Scope == ScopeApp {
			return l, true
		}
	}
	return Listed{}, false
}

func TestConvertFavorites(t *testing.T) {
	c := newConv(t, v1Queries1, "")
	ls := mustList(t, c.b, "shop-api")

	checkout, ok := byName(ls, "slow checkout")
	if !ok {
		t.Fatalf("slow checkout missing: %+v", ls)
	}
	wantOr := query.Filter{Field: "labels.schema", Op: "=", Values: []string{"checkout"}, Or: []query.Filter{
		{Field: "logging.googleapis.com/labels.schema", Op: "=", Values: []string{"checkout"}},
		{Field: "event.name", Op: "=", Values: []string{"checkout"}},
		{Field: "otel.scope.name", Op: "=", Values: []string{"checkout"}},
	}}
	if len(checkout.Query.Filters) != 2 || !reflect.DeepEqual(checkout.Query.Filters[0], wantOr) ||
		checkout.Query.Filters[1].Field != "latency" {
		t.Errorf("checkout filters = %+v", checkout.Query.Filters)
	}
	if !reflect.DeepEqual(checkout.Query.Columns, []string{"timestamp", "message"}) ||
		checkout.Query.Range.From != "1h" || checkout.Query.Search != "slow" {
		t.Errorf("checkout kept columns/range/search = %+v", checkout.Query)
	}
	if checkout.ID != "slow_checkout" {
		t.Errorf("id = %q", checkout.ID)
	}

	otlp, _ := byName(ls, "otlp logs")
	if got := otlp.Query.Filters; len(got) != 3 || got[0].Field != "loghorn.source" || got[0].Values[0] != "otlp" ||
		got[1].Op != "empty" || got[2].Field != "otel.scope.name" || got[2].Op != "empty" {
		t.Errorf("otel log filters = %+v", got)
	}
	req, _ := byName(ls, "requests")
	if got := req.Query.Filters; len(got) != 1 || got[0].Field != "httpRequest.requestMethod" || got[0].Op != "not-empty" {
		t.Errorf("http-request filters = %+v", got)
	}

	db, _ := byName(ls, "db calls")
	bi, _ := builtinByID("client_db")
	want := append(append([]query.Filter(nil), bi.Query.Filters...), query.Filter{Field: "duration", Op: ">", Values: []string{"100"}})
	if !reflect.DeepEqual(db.Query.Filters, want) {
		t.Errorf("db filters = %+v; want %+v", db.Query.Filters, want)
	}
	cart, _ := byName(ls, "cart")
	if got := cart.Query.Filters; len(got) != 1 || got[0].Field != "name" || got[0].Values[0] != "GET /cart" {
		t.Errorf("cart filters = %+v", got)
	}
	all, _ := byName(ls, "everything")
	if len(all.Query.Filters) != 0 {
		t.Errorf("everything filters = %+v", all.Query.Filters)
	}

	data, _ := os.ReadFile(filepath.Join(c.dir, "queries.toml"))
	if !strings.HasPrefix(string(data), "format = 2\n") {
		t.Errorf("file does not start with format = 2:\n%s", data)
	}
	if !strings.Contains(c.logText(), `favorite "slow checkout" (stream checkout) → filter labels.schema = checkout`) {
		t.Errorf("log lacks the checkout line:\n%s", c.logText())
	}
}

// A converted span favorite's name filter matches a span by its name field.
func TestConvertedNameFilterShape(t *testing.T) {
	fs, id := streamFilters("otel", "GET /cart")
	if id != "" || !reflect.DeepEqual(fs, []query.Filter{{Field: "name", Op: "=", Values: []string{"GET /cart"}}}) {
		t.Errorf("streamFilters = %+v, %q", fs, id)
	}
	if fs, id := streamFilters("otel", "span"); fs != nil || id != "" {
		t.Errorf("span = %+v, %q", fs, id)
	}
	for stream, want := range builtinStreams {
		if _, id := streamFilters("otel", stream); id != want {
			t.Errorf("%s → %q; want %q", stream, id, want)
		}
	}
}

func TestConvertPins(t *testing.T) {
	c := newConv(t, v1Queries1, `[[pin]]
source = "log"
kind = "checkout"

[[pin]]
source = "otel"
kind = "http.server"

[[pin]]
source = "otel"
kind = "*"

[[pin]]
source = "otel"
kind = "checkout"
`)
	ls := mustList(t, c.b, "shop-api")
	chk, ok := byName(ls, "checkout")
	if !ok || chk.Pin == 0 || chk.Query.Source != "log" || len(chk.Query.Filters) != 1 || len(chk.Query.Filters[0].Or) != 3 {
		t.Errorf("checkout pin = %+v", chk)
	}
	sp, ok := byName(ls, "checkout (spans)")
	if !ok || sp.Pin == 0 || sp.Query.Source != "otel" || sp.Query.Filters[0].Field != "name" {
		t.Errorf("checkout (spans) = %+v", sp)
	}
	srv, _ := find(ls, ScopeGlobal, "", "server_http")
	if !srv.Builtin || srv.Pin == 0 {
		t.Errorf("server_http = %+v", srv)
	}
	if !(chk.Pin < srv.Pin && srv.Pin < sp.Pin) {
		t.Errorf("pin order checkout %d, server_http %d, checkout (spans) %d", chk.Pin, srv.Pin, sp.Pin)
	}
	n := 0
	for _, l := range ls {
		if l.Pin > 0 {
			n++
		}
	}
	if n != 3 {
		t.Errorf("%d pinned; want 3 (the * pin is dropped)", n)
	}
	if _, err := os.Stat(filepath.Join(c.dir, "pins.toml.v1")); err != nil {
		t.Errorf("pins.toml.v1: %v", err)
	}
	if _, err := os.Stat(filepath.Join(c.dir, "pins.toml")); !os.IsNotExist(err) {
		t.Errorf("pins.toml still there: %v", err)
	}
	log := c.logText()
	for _, want := range []string{
		`pin checkout → favorite "checkout", pinned`,
		`pin http.server (spans) → built-in "Server · HTTP", pinned`,
		`pin * (spans) dropped`,
		`pin checkout (spans) → favorite "checkout (spans)", pinned`,
		`converted; the old pins are in pins.toml.v1`,
	} {
		if !strings.Contains(log, "favorites of shop-api: "+want) {
			t.Errorf("log lacks %q:\n%s", want, log)
		}
	}
}

func TestConvertNameClash(t *testing.T) {
	c := newConv(t, "[[favorite]]\nname = \"Checkout\"\n", "[[pin]]\nsource = \"log\"\nkind = \"checkout\"\n")
	ls := mustList(t, c.b, "shop-api")
	if _, ok := byName(ls, "Checkout"); !ok {
		t.Errorf("Checkout lost: %+v", ls)
	}
	if l, ok := byName(ls, "checkout (2)"); !ok || l.Pin == 0 {
		t.Errorf("checkout (2) = %+v, %v", l, ok)
	}
}

func TestConvertOnce(t *testing.T) {
	c := newConv(t, v1Queries1, "[[pin]]\nsource = \"otel\"\nkind = \"db\"\n")
	mustList(t, c.b, "shop-api")
	path := filepath.Join(c.dir, "queries.toml")
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	before, _ := os.Stat(path)
	nLogs := len(*c.logs)
	mustList(t, c.b, "shop-api")
	mustList(t, c.b, "*")
	after, _ := os.Stat(path)
	if !after.ModTime().Equal(before.ModTime()) {
		t.Errorf("file rewritten: %v → %v", before.ModTime(), after.ModTime())
	}
	if len(*c.logs) != nLogs {
		t.Errorf("second list logged: %v", (*c.logs)[nLogs:])
	}
}

func TestConvertConcurrent(t *testing.T) {
	c := newConv(t, v1Queries1, "[[pin]]\nsource = \"otel\"\nkind = \"db\"\n[[pin]]\nsource = \"log\"\nkind = \"checkout\"\n")
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := c.b.List("shop-api", ModeApp); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	ls := mustList(t, c.b, "shop-api")
	counts := map[string]int{}
	for _, l := range ls {
		if l.Scope == ScopeApp {
			counts[l.Name]++
		}
	}
	// six favorites and one pinned favorite
	if len(counts) != 7 {
		t.Errorf("favorites = %v", counts)
	}
	for name, n := range counts {
		if n != 1 {
			t.Errorf("%q listed %d times", name, n)
		}
	}
	if got := strings.Count(c.logText(), "converted;"); got != 1 {
		t.Errorf("converted %d times:\n%s", got, c.logText())
	}
	db, _ := find(ls, ScopeGlobal, "", "client_db")
	if db.Pin != 1 {
		t.Errorf("client_db pin = %d; want 1", db.Pin)
	}
}

func TestConvertResumesAfterCrash(t *testing.T) {
	// A v2 queries.toml, written, then the process died before the rename.
	c := newConv(t, "format = 2\n\n[[favorite]]\nid = \"a\"\nname = \"A\"\n", "[[pin]]\nsource = \"log\"\nkind = \"checkout\"\n")
	ls := mustList(t, c.b, "shop-api")
	if _, err := os.Stat(filepath.Join(c.dir, "pins.toml.v1")); err != nil {
		t.Errorf("pins.toml.v1: %v", err)
	}
	if _, err := os.Stat(filepath.Join(c.dir, "pins.toml")); !os.IsNotExist(err) {
		t.Errorf("pins.toml still there")
	}
	n := 0
	for _, l := range ls {
		if l.Scope == ScopeApp {
			n++
		}
	}
	if n != 1 {
		t.Errorf("app favorites = %d; want only A (the pin is not converted twice)", n)
	}
}

// The built-in pins were written, then the process died before queries.toml
// was: a second conversion keeps the pin and doesn't double it.
func TestConvertResumesAfterPartialPins(t *testing.T) {
	c := newConv(t, "", "[[pin]]\nsource = \"otel\"\nkind = \"db\"\n[[pin]]\nsource = \"log\"\nkind = \"checkout\"\n")
	if _, err := c.b.pinBuiltin("client_db", new(int)); err != nil {
		t.Fatal(err)
	}
	ls := mustList(t, c.b, "shop-api")
	db, _ := find(ls, ScopeGlobal, "", "client_db")
	chk, _ := byName(ls, "checkout")
	if db.Pin != 1 || chk.Pin != 2 {
		t.Errorf("client_db pin %d, checkout pin %d", db.Pin, chk.Pin)
	}
}

func TestConvertLeavesBadFileAlone(t *testing.T) {
	const bad = "[[favorite\nname = oops"
	const pins = "[[pin]]\nsource = \"log\"\nkind = \"x\"\n"
	c := newConv(t, bad, pins)
	_, err := c.b.List("shop-api", ModeApp)
	if err == nil || !strings.Contains(err.Error(), "queries.toml") {
		t.Fatalf("err = %v; want one naming queries.toml", err)
	}
	for name, want := range map[string]string{"queries.toml": bad, "pins.toml": pins} {
		got, _ := os.ReadFile(filepath.Join(c.dir, name))
		if string(got) != want {
			t.Errorf("%s changed: %q", name, got)
		}
	}

	// A bad pins.toml with a good queries.toml: nothing is written either.
	c = newConv(t, v1Queries1, "[[pin\n")
	if _, err := c.b.List("shop-api", ModeApp); err == nil || !strings.Contains(err.Error(), "pins.toml") {
		t.Fatalf("err = %v; want one naming pins.toml", err)
	}
	got, _ := os.ReadFile(filepath.Join(c.dir, "queries.toml"))
	if string(got) != v1Queries1 {
		t.Errorf("queries.toml changed")
	}
}

func TestConvertKeepsEarlierPinsFile(t *testing.T) {
	c := newConv(t, "", "[[pin]]\nsource = \"log\"\nkind = \"x\"\n")
	writeFile(t, filepath.Join(c.dir, "pins.toml.v1"), "old")
	mustList(t, c.b, "shop-api")
	if got, _ := os.ReadFile(filepath.Join(c.dir, "pins.toml.v1")); string(got) != "old" {
		t.Errorf("earlier pins.toml.v1 overwritten: %q", got)
	}
	if _, err := os.Stat(filepath.Join(c.dir, "pins.toml.v1.2")); err != nil {
		t.Errorf("pins.toml.v1.2: %v", err)
	}
}

// TestConvertWritesAll: a v1 pin converted to a favorite reads from all to
// now (this-run is retired).
func TestConvertWritesAll(t *testing.T) {
	c := newConv(t, v1Queries1, "[[pin]]\nsource = \"log\"\nkind = \"checkout\"\n")
	chk, ok := byName(mustList(t, c.b, "shop-api"), "checkout")
	if !ok || chk.Pin == 0 {
		t.Fatalf("checkout pin not converted: %+v", chk)
	}
	if chk.Query.Range.From != "all" || chk.Query.Range.To != "now" {
		t.Errorf("range = %+v; want all to now", chk.Query.Range)
	}
}
