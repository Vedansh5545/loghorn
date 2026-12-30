package web

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/jimbeveridge/loghorn/internal/query"
)

// TestLiveEndpoint: the whole request over HTTP, with settings of other views
// that Live ignores.
func TestLiveEndpoint(t *testing.T) {
	f := newFocusFixture(t)
	post := func(rest string) query.LiveResult {
		t.Helper()
		var res query.LiveResult
		f.postJSON(t, "/api/live", `{"query":{"source":"otel","app":"shop-api","columns":["name"],"focus":`+mainFocus+
			`,"view":"live","search":"zzz","range":{"from":"bogus"},"limit":-4,"plot":{"op":"p95","field":"x"},"format":"nope"}`+rest+`}`, &res)
		return res
	}
	res := post("")
	if len(res.Rows) != 2 || res.Rows[0].Cells[0] != "GET /a" || res.Rows[0].Time == 0 || res.Written < res.Rows[1].ID || res.More {
		t.Fatalf("= %+v", res)
	}
	if len(res.Columns) != 1 || res.Columns[0].Path != "name" {
		t.Errorf("columns %+v", res.Columns)
	}
	first, last := res.Rows[0].ID, res.Rows[1].ID
	b, _ := json.Marshal(first)
	if r := post(`,"after":` + string(b)); len(r.Rows) != 1 || r.Rows[0].ID != last || r.Cursor != r.Written {
		t.Errorf("after the first = %+v", r)
	}
	if r := post(`,"limit":1`); len(r.Rows) != 1 || !r.More || r.Rows[0].ID != last {
		t.Errorf("limit 1 = %+v", r)
	}
	if r := post(`,"count":true,"after":` + string(b)); r.Count != 1 || len(r.Rows) != 0 {
		t.Errorf("count = %+v", r)
	}
	// Test mode holds none of them.
	var tests query.LiveResult
	f.postJSON(t, "/api/live", `{"query":{"source":"otel","app":"*","focus":{"tests":true}}}`, &tests)
	if len(tests.Rows) != 0 || tests.Rows == nil {
		t.Errorf("tests = %+v", tests)
	}
}

// TestLiveInstance: a cursor from another serve asks for a reset; one from
// this serve, or that names none, doesn't. Every answer names the instance.
func TestLiveInstance(t *testing.T) {
	f := newFixture(t, pino) // a memory store: nothing was stored at open
	req := func(instance string) query.LiveResult {
		t.Helper()
		var res query.LiveResult
		f.postJSON(t, "/api/live", `{"query":{"source":"log","app":"*"},"after":1,"instance":"`+instance+`"}`, &res)
		return res
	}
	own := req("")
	if own.Reset || own.Instance == "" {
		t.Fatalf("no instance: %+v", own)
	}
	if r := req(own.Instance); r.Reset {
		t.Error("this serve's cursor was reset")
	}
	if r := req("deadbeef"); !r.Reset || len(r.Rows) != 0 || r.Instance != own.Instance {
		t.Errorf("another serve's cursor: %+v", r)
	}
}

func TestLiveRefusedFilter(t *testing.T) {
	f := newFixture(t, "../../testdata/web/aggregate.jsonl")
	code, b := f.do(t, http.MethodPost, "/api/live", `{"query":{"source":"otel","app":"*","filters":[`+
		`{"field":"name","op":"not-empty","values":[]},`+
		`{"field":"name","op":"not-empty","values":[],"or":[{"field":"duration_ms","op":">","values":["fast"]}]}]}}`, "")
	var got struct {
		Error       string
		Filter, Alt *int
	}
	if code != http.StatusBadRequest || json.Unmarshal(b, &got) != nil || got.Filter == nil || got.Alt == nil {
		t.Fatalf("= %d %s, want 400 with filter and alt", code, b)
	}
	if *got.Filter != 1 || *got.Alt != 0 || !strings.Contains(got.Error, "duration_ms") {
		t.Errorf("= %s, want filter 1, alt 0 and a message on duration_ms", b)
	}
	for _, body := range []string{`{`, `{}`, `{"query":{"source":"nope"}}`, `{"query":{"focus":{"bogus":1}}}`, `{"query":{},"after":"x"}`} {
		code, b := f.do(t, http.MethodPost, "/api/live", body, "")
		wantError(t, code, http.StatusBadRequest, b)
	}
	// A write from another origin is refused, as everywhere.
	if code, _ := f.do(t, http.MethodPost, "/api/live", `{"query":{}}`, "http://evil.example"); code != http.StatusForbidden {
		t.Errorf("a foreign origin: %d", code)
	}
}
