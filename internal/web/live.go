package web

import (
	"encoding/json"
	"net/http"

	"github.com/jimbeveridge/loghorn/internal/query"
)

// live answers POST /api/live, the Live view's lines: {"query": …} with the
// source, app, focus, filters and columns of the page's query (the rest of
// it is ignored), beside a query.LiveRequest's fields. The query has a key
// of its own because it reads its own JSON (Query.UnmarshalJSON). A refused
// filter is a 400 that names its place, as /api/query's is.
func (s *server) live(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Query json.RawMessage `json:"query"`
		query.LiveRequest
	}
	if err := decode(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	q, sch, ok := s.parseQuery(w, r, body.Query, func(q *query.Query) error {
		*q = q.LiveOnly()
		return nil
	})
	if !ok {
		return
	}
	lr := body.LiveRequest
	lr.Restarted = lr.Instance != "" && lr.Instance != s.instance
	res, err := s.o.Store.Live(r.Context(), sch, q, lr)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	res.Instance = s.instance
	writeJSON(w, http.StatusOK, res)
}
