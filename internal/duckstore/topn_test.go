package duckstore

import (
	"strings"
	"testing"
)

// TestTopNShapes: which queries TopN reads in two steps, and how many ids
// the first step takes. The row cap here is 100 (so at most 101 rows).
func TestTopNShapes(t *testing.T) {
	db := newRig(t).e.DB()
	for _, c := range []struct {
		q string
		n string // the first step's limit; "" for a query run as written
	}{
		{`SELECT * FROM spans ORDER BY time DESC LIMIT 20`, "20"},
		{`select * from main.SPANS as s where s.name = 'a' order by s.time limit 5 offset 7`, "12"},
		{`FROM logs ORDER BY time`, "101"},
		{`SELECT raw, 1 + 1 AS x FROM memory.main.logs ORDER BY x, 1 LIMIT 5000`, "101"},
		// No sort: DuckDB stops at the limit.
		{`SELECT * FROM spans LIMIT 20`, ""},
		// Another number of rows than the table's, or values that depend on
		// the other rows or change between two runs.
		{`SELECT DISTINCT name FROM spans ORDER BY name LIMIT 20`, ""},
		{`SELECT name FROM spans GROUP BY name ORDER BY name LIMIT 20`, ""},
		{`SELECT name, count(*) FROM spans GROUP BY ALL ORDER BY name LIMIT 20`, ""},
		{`SELECT *, row_number() OVER (ORDER BY time) FROM spans ORDER BY time LIMIT 20`, ""},
		{`SELECT * FROM spans QUALIFY row_number() OVER (ORDER BY time) = 1 ORDER BY time LIMIT 20`, ""},
		{`SELECT unnest(json_keys(attributes)) FROM spans ORDER BY time LIMIT 20`, ""},
		{`SELECT * FROM spans WHERE random() < 0.5 ORDER BY time LIMIT 20`, ""},
		{`SELECT * FROM spans TABLESAMPLE 10% ORDER BY time LIMIT 20`, ""},
		{`SELECT * FROM spans ORDER BY time LIMIT 20 USING SAMPLE 10%`, ""},
		// A subquery would run in both steps, and may break ties differently.
		{`SELECT * FROM spans WHERE seq IN (SELECT seq FROM spans ORDER BY time DESC LIMIT 20) ORDER BY time DESC`, ""},
		{`SELECT * FROM spans WHERE EXISTS (FROM logs USING SAMPLE 5 ROWS) ORDER BY time LIMIT 20`, ""},
		{`SELECT *, (SELECT any_value(seq) FROM logs) AS x FROM spans ORDER BY x LIMIT 20`, ""},
		// Limits that aren't a plain count.
		{`SELECT * FROM spans ORDER BY time LIMIT 5%`, ""},
		{`SELECT * FROM spans ORDER BY time LIMIT 2 + 3`, ""},
		{`SELECT * FROM spans ORDER BY time LIMIT 5 OFFSET 100000000`, ""},
		// The sort reads every column anyway.
		{`SELECT * FROM spans ORDER BY ALL LIMIT 20`, ""},
		// Other tables and shapes.
		{`SELECT * FROM spans s(a, seq) ORDER BY a LIMIT 20`, ""},
		{`SELECT * FROM loghorn.instances ORDER BY key LIMIT 20`, ""},
		{`WITH spans AS (SELECT 1 AS seq) SELECT * FROM spans ORDER BY seq LIMIT 20`, ""},
		{`SELECT * FROM spans JOIN logs USING (trace_id) ORDER BY spans.time LIMIT 20`, ""},
		{`SELECT * FROM (SELECT * FROM spans) ORDER BY time LIMIT 20`, ""},
		{`SELECT seq FROM spans UNION ALL SELECT seq FROM logs ORDER BY seq LIMIT 20`, ""},
		{`DESCRIBE spans`, ""},
	} {
		top, ok := FindTopN(bg, db, c.q, 101)
		if ok != (c.n != "") {
			t.Errorf("%s: two steps %v", c.q, ok)
			continue
		}
		if ok && !strings.Contains(top.IDs, "LIMIT "+c.n+")") {
			t.Errorf("%s: want %s ids:\n%s", c.q, c.n, top.IDs)
		}
	}
}

// TestTopNRows: the second step is the caller's text on the same lines, its
// table replaced by the picked rows under the same name.
func TestTopNRows(t *testing.T) {
	db := newRig(t).e.DB()
	q := "SELECT 'é—', \"S x\".raw -- why\nFROM /* c */ main.spans AS \"S x\"\nORDER BY time LIMIT 2"
	top, ok := FindTopN(bg, db, q, 101)
	if !ok {
		t.Fatal("not a top-N")
	}
	want := "SELECT 'é—', \"S x\".raw -- why\nFROM /* c */ (SELECT * FROM memory.main.spans WHERE seq IN (3, 1)) AS \"S x\"\nORDER BY time LIMIT 2"
	if got := top.Rows([]int64{3, 1}); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	if got := top.Rows(nil); !strings.Contains(got, "IN (NULL)") {
		t.Errorf("no ids: %s", got)
	}
}

// TestRowwiseFunctions: notRowwise names every DuckDB function that is
// volatile or makes several rows of one, so a DuckDB upgrade that adds one
// shows here.
func TestRowwiseFunctions(t *testing.T) {
	rows, err := newRig(t).e.DB().Query(`SELECT DISTINCT function_name FROM duckdb_functions()
WHERE function_type IN ('scalar', 'macro') AND (stability = 'VOLATILE' OR regexp_matches(macro_definition, '\b(unnest|unlist|random|uuid)\('))`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		n++
		if !notRowwise[name] {
			t.Errorf("%s is missing", name)
		}
	}
	if n == 0 || rows.Err() != nil {
		t.Fatalf("%d functions, %v", n, rows.Err())
	}
}
