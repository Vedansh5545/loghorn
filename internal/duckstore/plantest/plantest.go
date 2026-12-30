// Package plantest checks that a time filter reaches every scan of the
// records. It imports only the standard library, so duckstore's own tests
// can use it.
//
// Statistics trap: DuckDB drops a bound that every row of a scan satisfies
// (the scan then has no Filters) and turns a scan no row can satisfy into
// EMPTY_RESULT; an empty table is always EMPTY_RESULT. A test's bounds must
// therefore fall strictly inside every scanned part's time range, or the
// check passes or fails for the wrong reason.
package plantest

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"
)

// Querier is a *sql.DB or *sql.Conn.
type Querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// Scans counts the records scans a plan check found and checked.
type Scans struct{ Tables, Parquet int }

type node struct {
	Name      string         `json:"name"`
	ExtraInfo map[string]any `json:"extra_info"`
	Children  []node         `json:"children"`
}

// Check runs EXPLAIN (FORMAT json) query with args (passed through, not
// inlined) and returns an error unless every records scan has a filter on
// col as a bare operand and at least min scans of each kind were checked.
func Check(db Querier, query string, args []any, col string, min Scans) (Scans, error) {
	plan, err := explain(db, query, args)
	if err != nil {
		return Scans{}, err
	}
	got, problems := checkPlan(plan, col)
	if got.Tables < min.Tables {
		problems = append(problems, fmt.Sprintf("checked %d table scans, want at least %d", got.Tables, min.Tables))
	}
	if got.Parquet < min.Parquet {
		problems = append(problems, fmt.Sprintf("checked %d parquet scans, want at least %d", got.Parquet, min.Parquet))
	}
	if len(problems) > 0 {
		return got, fmt.Errorf("plan check on %s:\n  %s\nplan:\n%s", col, strings.Join(problems, "\n  "), dump(plan))
	}
	return got, nil
}

// explain is query's plan as JSON.
func explain(db Querier, query string, args []any) (string, error) {
	rows, err := db.QueryContext(context.Background(), "EXPLAIN (FORMAT json) "+query, args...)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var plan string
	for rows.Next() {
		var key, val string
		if err := rows.Scan(&key, &val); err != nil {
			return "", err
		}
		plan = val
	}
	return plan, rows.Err()
}

// Reading counts the records scans of query's plan (all), and those that name
// col among what they read or filter on (reading).
func Reading(db Querier, query string, args []any, col string) (reading, all Scans, err error) {
	plan, err := explain(db, query, args)
	if err != nil {
		return reading, all, err
	}
	var nodes []node
	if err := json.Unmarshal([]byte(plan), &nodes); err != nil {
		return reading, all, fmt.Errorf("plan is not JSON: %w", err)
	}
	re := regexp.MustCompile(`\b` + regexp.QuoteMeta(col) + `\b`)
	var walk func(n node)
	walk = func(n node) {
		if kind := scanKind(n); kind != "" {
			info, _ := json.Marshal([]any{n.ExtraInfo["Projections"], n.ExtraInfo["Filters"]})
			hit := re.Match(info)
			if kind == "READ_PARQUET" {
				all.Parquet++
				if hit {
					reading.Parquet++
				}
			} else {
				all.Tables++
				if hit {
					reading.Tables++
				}
			}
		}
		for _, c := range n.Children {
			walk(c)
		}
	}
	for _, n := range nodes {
		walk(n)
	}
	return reading, all, nil
}

// scanKind is n's name when it is a scan of the records, else "".
func scanKind(n node) string {
	if n.Name == "READ_PARQUET" {
		return n.Name
	}
	if n.Name == "SEQ_SCAN" {
		if tbl := text(n.ExtraInfo["Table"]); tbl == "records" || strings.HasSuffix(tbl, ".records") {
			return n.Name
		}
	}
	return ""
}

// TimeFilters is Check that fails t (Fatalf, with the plan) on error.
func TimeFilters(t testing.TB, db Querier, query string, args []any, col string, min Scans) Scans {
	t.Helper()
	got, err := Check(db, query, args, col, min)
	if err != nil {
		t.Fatalf("%v", err)
	}
	return got
}

// checkPlan walks the plan's records scans and returns how many it found
// and one problem for each without a filter on col.
func checkPlan(planJSON, col string) (Scans, []string) {
	var nodes []node
	if err := json.Unmarshal([]byte(planJSON), &nodes); err != nil {
		return Scans{}, []string{"plan is not JSON: " + err.Error()}
	}
	re := regexp.MustCompile(`(^|\()\s*` + regexp.QuoteMeta(col) + `\s*(>=|>|<=|<|=)\s`)
	// DuckDB lifts a subquery it plans more than once (the hot ids, when
	// the records are read in several places) into a CTE, read by CTE_SCANs.
	// A CTE is skipped like an inline hot-ids probe only when every one of
	// its CTE_SCANs is in a hot-ids probe's place.
	type uses struct{ hot, all int }
	cteUses := map[string]*uses{}
	var collect func(n node, hot bool)
	collect = func(n node, hot bool) {
		if n.Name == "CTE_SCAN" {
			idx := fmt.Sprint(n.ExtraInfo["CTE Index"])
			if cteUses[idx] == nil {
				cteUses[idx] = &uses{}
			}
			cteUses[idx].all++
			if hot {
				cteUses[idx].hot++
			}
		}
		for i, c := range n.Children {
			collect(c, hot || (isHotIDs(n) && i == 1))
		}
	}
	for _, n := range nodes {
		collect(n, false)
	}
	var got Scans
	var problems []string
	var walk func(n node)
	walk = func(n node) {
		kind := scanKind(n)
		switch kind {
		case "READ_PARQUET":
			got.Parquet++
		case "SEQ_SCAN":
			got.Tables++
		}
		if kind != "" {
			lines := filterLines(n.ExtraInfo["Filters"])
			ok := false
			for _, l := range lines {
				if re.MatchString(l) {
					ok = true
				}
			}
			if !ok {
				problems = append(problems, fmt.Sprintf("%s of %q has no filter on %s (filters: %q)", kind, text(n.ExtraInfo["Table"]), col, lines))
			}
		}
		hotCTE := false
		if n.Name == "CTE" {
			u := cteUses[fmt.Sprint(n.ExtraInfo["Table Index"])]
			hotCTE = u != nil && u.hot == u.all
		}
		for i, c := range n.Children {
			if (isHotIDs(n) && i == 1) || (hotCTE && i == 0) {
				continue
			}
			walk(c)
		}
	}
	for _, n := range nodes {
		walk(n)
	}
	return got, problems
}

// isHotIDs is the probe a records view makes into the hot ids (an overlapping
// archive's "_id NOT IN"): its second child reads only _id from the tables.
func isHotIDs(n node) bool {
	return n.Name == "HASH_JOIN" && text(n.ExtraInfo["Join Type"]) == "MARK" && strings.TrimSpace(text(n.ExtraInfo["Conditions"])) == "_id = #0"
}

func text(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// filterLines is a Filters value (a string of lines or a list of strings)
// as lines without a leading "optional: ".
func filterLines(v any) []string {
	var raw []string
	switch f := v.(type) {
	case string:
		raw = strings.Split(f, "\n")
	case []any:
		for _, x := range f {
			if s, ok := x.(string); ok {
				raw = append(raw, strings.Split(s, "\n")...)
			}
		}
	}
	var out []string
	for _, l := range raw {
		out = append(out, strings.TrimPrefix(strings.TrimSpace(l), "optional: "))
	}
	return out
}

// dump is an indented outline of the plan: each node's name and extra_info.
func dump(planJSON string) string {
	var nodes []node
	if err := json.Unmarshal([]byte(planJSON), &nodes); err != nil {
		return planJSON
	}
	var b strings.Builder
	var walk func(n node, depth int)
	walk = func(n node, depth int) {
		info, _ := json.Marshal(n.ExtraInfo)
		fmt.Fprintf(&b, "%s%s %s\n", strings.Repeat("  ", depth), n.Name, info)
		for _, c := range n.Children {
			walk(c, depth+1)
		}
	}
	for _, n := range nodes {
		walk(n, 1)
	}
	return b.String()
}
