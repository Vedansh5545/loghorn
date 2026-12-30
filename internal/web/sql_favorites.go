package web

import (
	"fmt"
	"strconv"

	"github.com/jimbeveridge/loghorn/internal/favorites"
	"github.com/jimbeveridge/loghorn/internal/pageurl"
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
		out = append(out, store.SQLFavorite{
			ID: l.ID, Name: l.Name, Description: l.Description,
			Scope: string(l.Scope), App: l.App, Query: l.Query,
			URL: favoriteURL(s.o.Port, l, tests),
		})
	}
	return out, note
}

// favoriteURL is the page link that opens a favorite in the mode tests names:
// its query without its focus, cell and offset, under the app of an app
// favorite. Port 0 gives a host-less link.
func favoriteURL(port int, l favorites.Listed, tests bool) string {
	app, fav := "", "global:"+l.ID
	if l.Scope == favorites.ScopeApp {
		app, fav = l.App, "app:"+l.ID
	}
	p := pageurl.New(app, tests)
	p.Query, p.Fav, p.Bare = l.Query, &fav, false
	base := ""
	if port != 0 {
		base = "http://127.0.0.1:" + strconv.Itoa(port)
	}
	return base + p.String()
}
