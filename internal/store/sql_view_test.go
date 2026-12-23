package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/duckdb/duckdb-go/v2"
)

// TestSQLTypes: every column of an answer has its type, whichever way the
// query runs.
func TestSQLTypes(t *testing.T) {
	s := sqlStore(t, 3)
	failed := map[string]error{}
	topNFailed = func(q string, err error) { failed[q] = err }
	t.Cleanup(func() { topNFailed = func(string, error) {} })
	for q, want := range map[string][]string{
		`SELECT 1::HUGEINT a, now() b, 'x' c, DATE '2026-01-01' d, TIME '10:00' e, [1] f`: {"HUGEINT", "TIMESTAMPTZ", "VARCHAR", "DATE", "TIME", "INTEGER[]"},
		`SELECT seq, message FROM logs ORDER BY time LIMIT 1`:                             {"BIGINT", "VARCHAR"},
		`SELECT seq FROM logs WHERE false`:                                                {"BIGINT"},
	} {
		res := sqlRows(t, s, q, 10)
		if !reflect.DeepEqual(res.Types, want) {
			t.Errorf("%s: types %q, want %q", q, res.Types, want)
		}
	}
	if len(failed) > 0 {
		t.Errorf("ran as written: %v", failed)
	}
}

// TestSafeSQLError: an error whose message can quote a record isn't safe,
// also when the query dresses it up as one that is.
func TestSafeSQLError(t *testing.T) {
	s := sqlStore(t, 3)
	run := func(q string) error {
		_, err := s.SQL(context.Background(), q, 10, nil, SQLOptions{})
		return err
	}
	for _, q := range []string{
		`SELEC 1`,
		`SELECT nope FROM logs`,
		`SELECT service.name FROM logs`, // with dottedHint
		`SELECT * FROM nope`,
		`SELECT nope(1)`,
		`DELETE FROM logs`,
		`SELECT 1; SELECT 2`,
		`SELECT * FROM read_csv('/etc/passwd')`,
		"SELECT 1; -- after",
	} {
		if err := run(q); err == nil || !SafeSQLError(err) {
			t.Errorf("%s: not safe: %v", q, err)
		}
	}
	for _, q := range []string{
		`SELECT CAST(message AS INT) FROM logs`,
		`SELECT error(message) FROM logs`,
		`SELECT error('Binder Error: ' || message) FROM logs`,
		`SELECT error('Parser Error: ' || message) FROM logs`,
		`SELECT json_deserialize_sql(message::JSON) FROM logs`,
		`SELECT strptime(message, '%Y') FROM logs`,
		`SELECT error('Binder Error: ' || message) FROM logs ORDER BY seq LIMIT 1`,
	} {
		err := run(q)
		if err == nil || SafeSQLError(err) {
			t.Errorf("%s: safe: %v", q, err)
		}
		if c := SQLErrorClass(err); !strings.HasSuffix(c, " Error") || len(c) > 30 {
			t.Errorf("%s: class %q", q, c)
		}
	}
	if c := SQLErrorClass(errors.New("m0: x")); c != "an error" {
		t.Errorf("no kind: %q", c)
	}

	oom := &duckdb.Error{Type: duckdb.ErrorTypeOutOfMemory, Msg: "Out of Memory Error: failed to allocate"}
	for _, err := range []error{
		oom, memoryHint(oom, "SELECT name FROM spans", 1),
		context.DeadlineExceeded, fmt.Errorf("x: %w", ErrSQLBusy), errTrailingText,
	} {
		if !SafeSQLError(err) {
			t.Errorf("not safe: %v", err)
		}
	}
	for _, err := range []error{nil, errors.New("Binder Error: x")} {
		if SafeSQLError(err) {
			t.Errorf("safe: %v", err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := s.SQL(ctx, `SELECT count(*) FROM range(1000000) a, range(1000000) b WHERE a.range + b.range = 7`, 10, nil, SQLOptions{})
	if !SafeSQLError(err) || strings.Contains(fmt.Sprint(err), "m0") {
		t.Errorf("timed out: %v", err)
	}
}
