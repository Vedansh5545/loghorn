package duckstoretest

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/jimbeveridge/loghorn/internal/duckstore"
	"github.com/jimbeveridge/loghorn/internal/duckstore/plantest"
)

func TestPushdownFixture(t *testing.T) {
	e := OpenPushdown(t, t.TempDir())
	defer e.Close()
	var n, distinct, untimed int
	if err := e.DB().QueryRow(`SELECT count(*), count(DISTINCT _id), count(*) FILTER (WHERE _time IS NULL) FROM all_records`).Scan(&n, &distinct, &untimed); err != nil {
		t.Fatal(err)
	}
	want := len(PushdownRecords())
	if n != want || distinct != want {
		t.Errorf("rows = %d, distinct ids = %d, want %d", n, distinct, want)
	}
	if untimed < 1 {
		t.Errorf("untimed rows = %d, want at least 1", untimed)
	}
	args := []any{PushdownFrom.UnixNano(), PushdownTo.UnixNano()}
	// Each mode's view scans its own files.
	for _, tests := range []bool{false, true} {
		q := "SELECT _id FROM " + duckstore.RecordsView(tests) + " WHERE _time >= make_timestamp_ns(CAST(? AS BIGINT)) AND _time <= make_timestamp_ns(CAST(? AS BIGINT))"
		if got := plantest.TimeFilters(t, e.DB(), q, args, "_time", PushdownScans); got != PushdownScans {
			t.Errorf("tests=%v: db scans = %+v, want %+v", tests, got, PushdownScans)
		}
		err := e.ReadOnly(context.Background(), func(conn *sql.Conn) error {
			got, err := plantest.Check(conn, q, args, "_time", PushdownScans)
			if err != nil {
				return err
			}
			if got != PushdownScans {
				t.Errorf("tests=%v: conn scans = %+v, want %+v", tests, got, PushdownScans)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestCheckDetectsCast(t *testing.T) {
	e := OpenPushdown(t, t.TempDir())
	defer e.Close()
	if _, err := e.DB().Exec(`CREATE VIEW memory.main.cast_check AS SELECT _id, CAST(timezone('UTC', _time) AS TIMESTAMPTZ) AS "time" FROM memory.main.all_records`); err != nil {
		t.Fatal(err)
	}
	got, err := plantest.Check(e.DB(), `SELECT _id FROM cast_check WHERE "time" >= ?`, []any{PushdownFrom}, "_time", PushdownScans)
	if err == nil {
		t.Fatal("a cast filter passed the plan check")
	}
	if got.Tables < PushdownScans.Tables || got.Parquet < PushdownScans.Parquet || !strings.Contains(err.Error(), "has no filter on _time") {
		t.Errorf("failed for the wrong reason: scans %+v, error %v", got, err)
	}
}
