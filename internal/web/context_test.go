package web

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/adapter"
	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/store"
	"github.com/jimbeveridge/loghorn/internal/testenv"
)

type ctxItem struct {
	Seq            int    `json:"seq"`
	Time           string `json:"time"`
	SeverityText   string `json:"severity_text"`
	SeverityNumber int    `json:"severity_number"`
	Message        string `json:"message"`
}

type ctxAnswer struct {
	Scope      string    `json:"scope"`
	Anchor     ctxItem   `json:"anchor"`
	Before     []ctxItem `json:"before"`
	After      []ctxItem `json:"after"`
	MoreBefore bool      `json:"moreBefore"`
	MoreAfter  bool      `json:"moreAfter"`
}

// contextFixture holds 250 records of run r1 (seqs 1..250, the 5th without a
// message), one span (251) and one record with no run id (252).
func contextFixture(t *testing.T) *fixture {
	t.Helper()
	testenv.SetHome(t, t.TempDir())
	st := store.New(store.ModeHistorical)
	t.Cleanup(func() { st.Close() })
	p := adapter.New(config.Input{})
	add := func(line string) {
		r, ok := record.Normalize(p.ParseLine([]byte(line)), config.Input{})
		if !ok {
			t.Fatalf("not a record: %s", line)
		}
		st.Add(r, time.Time{})
	}
	for i := 1; i <= 250; i++ {
		msg := fmt.Sprintf(`"message":"m%d",`, i)
		if i == 5 {
			msg = `"event":"first line only",`
		}
		add(fmt.Sprintf(`{"timestamp":"2026-11-23T10:00:00Z","severity":"ERROR",%s"labels":{"schema":"app"},"service":{"name":"api"},"loghorn.run.id":"r1"}`, msg))
	}
	st.Add(record.Record{Source: record.SourceOtel, AppKey: "api", Fields: map[string]any{"span.kind": "http.server"}}, time.Time{})
	add(`{"timestamp":"2026-11-23T10:00:00Z","message":"solo","labels":{"schema":"app"},"service":{"name":"api"}}`)
	st.Flush()
	base := t.TempDir()
	srv := httptest.NewServer(New(Options{Store: st, ConfigBase: base}))
	t.Cleanup(srv.Close)
	return &fixture{srv: srv, base: base}
}

func TestContextEndpoint(t *testing.T) {
	f := contextFixture(t)

	var a ctxAnswer
	f.getJSON(t, "/api/context?seq=100", &a)
	if a.Scope != "run" || len(a.Before) != 10 || len(a.After) != 10 || !a.MoreBefore || !a.MoreAfter {
		t.Fatalf("defaults: %+v", a)
	}
	if a.Anchor.Seq != 100 || a.Anchor.Message != "m100" || a.Anchor.SeverityText != "ERROR" || a.Anchor.SeverityNumber != 17 || a.Anchor.Time == "" {
		t.Fatalf("anchor = %+v", a.Anchor)
	}
	if a.Before[0].Seq != 90 || a.After[9].Seq != 110 {
		t.Fatalf("order: %d..%d", a.Before[0].Seq, a.After[9].Seq)
	}
	it := a.After[0]
	if it.Seq != 101 || it.Message != "m101" || it.SeverityText != "ERROR" || it.SeverityNumber != 17 || it.Time != "2026-11-23T10:00:00Z" {
		t.Fatalf("item = %+v", it)
	}

	a = ctxAnswer{}
	f.getJSON(t, "/api/context?seq=250&before=500&after=0", &a)
	if len(a.Before) != 200 || !a.MoreBefore || len(a.After) != 0 || a.MoreAfter {
		t.Fatalf("cap: before %d after %d", len(a.Before), len(a.After))
	}
	a = ctxAnswer{}
	f.getJSON(t, "/api/context?seq=250&before=0&after=999", &a)
	if len(a.After) != 0 || a.MoreAfter || !a.MoreBefore {
		t.Fatalf("end: %+v", a)
	}
	a = ctxAnswer{}
	f.getJSON(t, "/api/context?seq=3&before=300", &a)
	if len(a.Before) != 2 || a.MoreBefore {
		t.Fatalf("start: %+v", a)
	}
	a = ctxAnswer{}
	f.getJSON(t, "/api/context?seq=4&after=2", &a)
	if len(a.After) != 2 || a.After[0].Seq != 5 || a.After[0].Message != `{"timestamp":"2026-11-23T10:00:00Z","severity":"ERROR","event":"first line only","labels":{"schema":"app"},"service":{"name":"api"},"loghorn.run.id":"r1"}` {
		t.Fatalf("first-line fallback: %+v", a.After)
	}
	a = ctxAnswer{}
	f.getJSON(t, "/api/context?seq=252", &a)
	if a.Scope != "service" || len(a.Before) != 10 || a.After == nil || len(a.After) != 0 {
		t.Fatalf("service scope: %+v", a)
	}

	for path, want := range map[string]int{
		"/api/context?seq=100&before=x": http.StatusBadRequest,
		"/api/context?seq=100&after=-1": http.StatusBadRequest,
		"/api/context?seq=abc":          http.StatusBadRequest,
		"/api/context":                  http.StatusBadRequest,
		"/api/context?seq=9999":         http.StatusNotFound,
		"/api/context?seq=251":          http.StatusBadRequest,
	} {
		code, b := f.do(t, http.MethodGet, path, "", "")
		wantError(t, code, want, b)
	}
}
