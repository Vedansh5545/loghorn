package web

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jimbeveridge/loghorn/internal/duckstore"
	"github.com/jimbeveridge/loghorn/internal/store"
	"github.com/jimbeveridge/loghorn/internal/testenv"
)

func TestStorageEndpoint(t *testing.T) {
	testenv.SetHome(t, t.TempDir())
	st, err := store.Open(store.Options{Dir: t.TempDir(), KeepDays: 30, ArchiveCap: 5 << 30, Warn: func(string) {}})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	srv := httptest.NewServer(New(Options{Store: st, ConfigBase: t.TempDir()}))
	defer srv.Close()
	f := &fixture{srv: srv}
	var u duckstore.Usage
	f.getJSON(t, "/api/storage", &u)
	if u.Cap != 5<<30 || u.KeepDays != 30 || u.Bytes != 0 || u.Tags == nil || len(u.Tags) != 0 {
		t.Errorf("usage %+v", u)
	}

	// A memory store keeps no archive.
	mem := newFixture(t)
	if code, b := mem.do(t, http.MethodGet, "/api/storage", "", ""); code != http.StatusNotFound {
		t.Errorf("memory store: %d %s, want 404", code, b)
	}
}
