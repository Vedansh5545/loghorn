package web

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"

	"github.com/jimbeveridge/loghorn/internal/favorites"
	"github.com/jimbeveridge/loghorn/internal/store"
)

// sqlFavorites lists every app's favorites, and the global ones, of the
// mode tests names, for loghorn.favorites, each with its page link (which
// opens that mode). When the favorites files can't be read it lists the
// built-ins only and returns a note saying so.
func (s *server) sqlFavorites(tests bool) ([]store.SQLFavorite, string) {
	mode := favorites.ModeOf(tests)
	ls, err := s.book.List("*", mode)
	note := ""
	if err != nil {
		note = fmt.Sprintf("favorites unavailable: %v; loghorn.favorites lists the built-ins only", err)
		ls = nil
		for _, b := range favorites.Builtins() {
			if !b.InMode(mode) {
				continue
			}
			ls = append(ls, favorites.Listed{Favorite: b.Favorite, Scope: favorites.ScopeGlobal, Builtin: true, ShowEmpty: b.ShowEmpty})
		}
	}
	out := make([]store.SQLFavorite, 0, len(ls))
	for _, l := range ls {
		link := favoriteURL(s.o.Port, l)
		if tests {
			link += "&mode=tests"
		}
		out = append(out, store.SQLFavorite{
			ID: l.ID, Name: l.Name, Description: l.Description,
			Scope: string(l.Scope), App: l.App, Query: l.Query,
			URL: link,
		})
	}
	return out, note
}

// favoriteURL is the page link that opens a favorite: the query without
// its focus, cell and offset, with the app of an app favorite and a
// this-run range widened to all (a link has no run). Port 0 gives a
// relative link.
func favoriteURL(port int, l favorites.Listed) string {
	q := l.Query
	q.Focus, q.Cell, q.Offset = nil, nil, 0
	q.App = ""
	fav := "global:" + l.ID
	if l.Scope == favorites.ScopeApp {
		q.App = l.App
		fav = "app:" + l.App + ":" + l.ID
	}
	if q.Range.From == "this-run" {
		q.Range.From = "all"
	}
	b, _ := json.Marshal(q)
	v := url.Values{}
	v.Set("q", string(b))
	v.Set("fav", fav)
	base := ""
	if port != 0 {
		base = "http://127.0.0.1:" + strconv.Itoa(port)
	}
	return base + "/?" + v.Encode()
}
