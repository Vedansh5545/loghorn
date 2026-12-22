package duckstore

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"strconv"
	"strings"
)

// TopN is a query of the shape SELECT … FROM logs|spans [WHERE …] ORDER BY …
// [LIMIT n [OFFSET m]], split into two statements: IDs picks the rows, and
// Rows reads the caller's columns of those rows alone.
//
// DuckDB pushes neither a top-N nor its late materialization through the
// UNION ALL of the records views, so such a query, run as written, builds
// raw and attributes of every matching row and sorts them along: SELECT *
// for the newest 20 of 90,000 spans ran out of 4 GiB. IDs sorts the ORDER
// BY's values and seq only. The ids go into Rows as literals because those
// reach the scans as a filter; seq IN (SELECT …) prunes far less (2.1 s
// against 0.4 s for 1001 of 10.7M spans).
type TopN struct {
	// IDs returns one column, the seq of each row the query can show (those
	// an OFFSET skips included), in no set order.
	IDs string

	before, after string // the query's text around its table
	table, alias  string
}

// maxTopIDs is the most rows a TopN picks: more ids than this make a
// statement too long to be worth it, and the query runs as written. It
// leaves room for the highest row cap (/api/sql's 100,000, and one more).
const maxTopIDs = 110_000

// notRowwise are the functions that keep a query from being read in two
// steps: volatile ones, whose value in the second step is another than the
// one that picked the row, and those that make several rows of one.
var notRowwise = map[string]bool{
	"unnest": true, "unlist": true, "generate_subscripts": true, "regexp_split_to_table": true,
	"current_connection_id": true, "current_query": true, "current_query_id": true, "current_transaction_id": true,
	"currval": true, "error": true, "gen_random_uuid": true, "nextval": true, "random": true, "setseed": true,
	"setval": true, "sleep_ms": true, "stats": true, "uuid": true, "uuidv4": true, "uuidv7": true,
	"vector_type": true, "write_log": true,
}

// FindTopN is q, a query CheckReadOnly passed, as a TopN showing at most max
// rows; ok is false when q has another shape and must run as written. A
// query that isn't row by row for a reason only the binder sees (an
// aggregate with no GROUP BY) gives a TopN whose IDs fails to bind.
func FindTopN(ctx context.Context, db querier, q string, max int) (top TopN, ok bool) {
	stmt, err := parseOne(ctx, db, q)
	if err != nil {
		return TopN{}, false
	}
	node, _ := stmt["node"].(map[string]any)
	from, _ := node["from_table"].(map[string]any)
	if node["type"] != "SELECT_NODE" || from["type"] != "BASE_TABLE" || !rowwise(node) {
		return TopN{}, false
	}
	// Without a WITH, and past CheckReadOnly, an unqualified logs or spans
	// is the model's.
	cteMap, _ := node["cte_map"].(map[string]any)
	table := strings.ToLower(textOf(from["table_name"]))
	sch := textOf(from["schema_name"])
	if !modelTables[table] || sch != "" && !strings.EqualFold(sch, "main") || !none(cteMap["map"]) {
		return TopN{}, false
	}
	for _, v := range []any{from["sample"], from["column_name_alias"], from["at_clause"], node["sample"],
		node["group_expressions"], node["group_sets"], node["having"], node["qualify"]} {
		if !none(v) {
			return TopN{}, false
		}
	}
	if node["aggregate_handling"] != "STANDARD_HANDLING" {
		return TopN{}, false
	}
	n, ok := topRows(node["modifiers"], max)
	if !ok {
		return TopN{}, false
	}
	start, end, ok := placeOf(from, len(q))
	if !ok {
		return TopN{}, false
	}
	alias := textOf(from["alias"])
	if alias == "" {
		alias = textOf(from["table_name"])
	}

	// The first step is the caller's query with seq as one more, last,
	// column, so an ORDER BY of an alias or a position means what it did.
	// Only that column is read from it; DuckDB drops the others the sort
	// doesn't need. The nodes put into the tree come from the parser too.
	// Its name is random, so no column of the caller's or of a record has it.
	id := "loghorn_top_" + strings.ToLower(rand.Text())
	tmpl, err := parseOne(ctx, db, "SELECT "+ident(alias)+".seq AS "+id+" LIMIT "+strconv.Itoa(n))
	if err != nil {
		return TopN{}, false
	}
	tmplNode, _ := tmpl["node"].(map[string]any)
	list, _ := node["select_list"].([]any)
	add, _ := tmplNode["select_list"].([]any)
	limit, _ := tmplNode["modifiers"].([]any)
	mods, _ := node["modifiers"].([]any)
	node["select_list"] = append(list, add...)
	node["modifiers"] = append(mods[:1:1], limit...)
	tree, err := json.Marshal(map[string]any{"error": false, "statements": []any{stmt}})
	if err != nil {
		return TopN{}, false
	}
	var ids string
	if err := db.QueryRowContext(ctx, "SELECT json_deserialize_sql(CAST(? AS JSON))", string(tree)).Scan(&ids); err != nil {
		return TopN{}, false
	}
	return TopN{
		IDs:    "SELECT " + id + " FROM (" + ids + ")",
		before: q[:start], after: q[end:], table: table, alias: alias,
	}, true
}

// Rows is the caller's query over the rows of ids alone, its text otherwise
// as it was, line for line. Its WHERE, ORDER BY, LIMIT and OFFSET hold for
// the picked rows as they did for the table, since each depends on the row
// alone (rowwise).
func (t TopN) Rows(ids []int64) string {
	var b strings.Builder
	b.WriteString(t.before + "(SELECT * FROM memory.main." + t.table + " WHERE seq IN (")
	for i, id := range ids {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(strconv.FormatInt(id, 10))
	}
	if len(ids) == 0 {
		b.WriteString("NULL")
	}
	b.WriteString(")) AS " + ident(t.alias) + t.after)
	return b.String()
}

// topRows is how many rows the first step picks for a query with modifiers
// mods showing at most max rows: its LIMIT, or max when that is less, and
// its OFFSET. ok is false unless mods are an ORDER BY of expressions and at
// most a LIMIT and OFFSET of plain numbers.
func topRows(mods any, max int) (n int, ok bool) {
	list, _ := mods.([]any)
	if len(list) == 0 || len(list) > 2 {
		return 0, false
	}
	order, _ := list[0].(map[string]any)
	if order["type"] != "ORDER_MODIFIER" {
		return 0, false
	}
	orders, _ := order["orders"].([]any)
	for _, o := range orders {
		o, _ := o.(map[string]any)
		// ORDER BY ALL sorts by every column.
		if x, _ := o["expression"].(map[string]any); x == nil || x["class"] == "STAR" {
			return 0, false
		}
	}
	n = max
	if len(list) == 2 {
		m, _ := list[1].(map[string]any)
		if m["type"] != "LIMIT_MODIFIER" || m["limit_type"] != "ROW_COUNT" {
			return 0, false
		}
		if m["limit"] != nil {
			limit, ok := literalCount(m["limit"])
			if !ok {
				return 0, false
			}
			n = min(n, limit)
		}
		if m["offset"] != nil {
			offset, ok := literalCount(m["offset"])
			if !ok || offset > maxTopIDs {
				return 0, false
			}
			n += offset
		}
	}
	return n, n <= maxTopIDs
}

// literalCount is the value of x when it is a plain integer literal.
func literalCount(x any) (int, bool) {
	m, _ := x.(map[string]any)
	l, _ := m["literal"].(map[string]any)
	if m["class"] != "CONSTANT" || l["kind"] != "INTEGER" {
		return 0, false
	}
	n, err := strconv.Atoi(textOf(l["text"]))
	return n, err == nil && n >= 0
}

// rowwise reports whether nothing under x is a window function, one of
// notRowwise or a subquery. A subquery would run once in each step, and one
// that picks among tied rows (ORDER BY time LIMIT 20, a sample) may pick
// others the second time, which loses rows of the first step.
func rowwise(x any) bool {
	switch v := x.(type) {
	case map[string]any:
		if v["class"] == "WINDOW" || v["class"] == "SUBQUERY" || notRowwise[strings.ToLower(textOf(v["function_name"]))] {
			return false
		}
		for _, c := range v {
			if !rowwise(c) {
				return false
			}
		}
	case []any:
		for _, c := range v {
			if !rowwise(c) {
				return false
			}
		}
	}
	return true
}

// placeOf is where node stands in a query of size bytes.
func placeOf(node map[string]any, size int) (start, end int, ok bool) {
	at, _ := node["query_location"].(json.Number)
	length, _ := node["query_location_length"].(json.Number)
	start, err1 := strconv.Atoi(at.String())
	n, err2 := strconv.Atoi(length.String())
	return start, start + n, err1 == nil && err2 == nil && start >= 0 && n > 0 && start+n <= size
}

// none reports whether a part of a parsed query is absent: null or an empty
// list.
func none(v any) bool {
	l, isList := v.([]any)
	return v == nil || isList && len(l) == 0
}

func textOf(v any) string {
	s, _ := v.(string)
	return s
}

// decodeTree decodes a part of a parsed query, numbers kept as written: an
// unknown query_location is 2^64-1, which no float64 holds.
func decodeTree(raw []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	return d.Decode(v)
}
