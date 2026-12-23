package duckstore

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"strings"
)

// querier is a *sql.DB or *sql.Conn.
type querier interface {
	QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row
}

// queryNodes are the query node types a read may contain: a data-modifying
// CTE (DELETE_QUERY_NODE and the like) parses as a SELECT, so every other
// node type is refused.
var queryNodes = map[string]bool{
	"SELECT_NODE": true, "SET_OPERATION_NODE": true, "RECURSIVE_CTE_NODE": true, "CTE_NODE": true,
}

// plainName is what a CTE may be called: a name that can never be read as
// a file (a replacement scan), so a CTE cannot disguise a file read.
var plainName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// allowedTableFunctions are the table functions SQL from the command line
// may call besides the duckdb_* catalog functions: none of them reads or
// writes files or runs other SQL.
var allowedTableFunctions = map[string]bool{
	"range": true, "generate_series": true, "unnest": true, "json_each": true, "json_tree": true,
}

// modelSchemas are the schemas a query may read any table from, in the
// memory catalog only: the table model's loghorn and favorites schemas and
// DuckDB's catalog views. No attached catalog is ever named like one of
// them, so a two-part name such as favorites.x always means this schema.
var modelSchemas = map[string]bool{
	"loghorn": true, "favorites": true, "information_schema": true, "pg_catalog": true,
}

// modelTables are the table model's tables, in the session database's main
// schema; nothing else there may be read.
var modelTables = map[string]bool{"logs": true, "spans": true}

// QueryRefused is CheckReadOnly's answer to a query it doesn't let through.
// Its message holds only the query's own text and names.
type QueryRefused struct{ msg string }

func (e *QueryRefused) Error() string { return e.msg }

// CheckReadOnly lets q through only when DuckDB's parser reads it as exactly
// one query (SELECT, WITH, FROM-first, DESCRIBE, SHOW, SUMMARIZE or a set
// operation of them) whose tables are the table model's or DuckDB's catalog
// views and whose table functions read no files. Everything else, including
// writes, ATTACH, INSTALL, SET, COPY and several statements, is refused with a
// *QueryRefused.
func CheckReadOnly(ctx context.Context, db querier, q string) error {
	stmt, err := parseOne(ctx, db, q)
	if err != nil {
		return err
	}
	if err := checkRefs(stmt, nil); err != nil {
		return &QueryRefused{err.Error()}
	}
	return nil
}

// parseOne is the one query of q as DuckDB's parser reads it
// (json_serialize_sql), or an error when q is anything else.
func parseOne(ctx context.Context, db querier, q string) (map[string]any, error) {
	var text string
	if err := db.QueryRowContext(ctx, "SELECT CAST(json_serialize_sql(?) AS VARCHAR)", q).Scan(&text); err != nil {
		return nil, err
	}
	var tree struct {
		Error      bool             `json:"error"`
		ErrorType  string           `json:"error_type"`
		Message    string           `json:"error_message"`
		Statements []map[string]any `json:"statements"`
	}
	if err := decodeTree([]byte(text), &tree); err != nil {
		return nil, err
	}
	if tree.Error && tree.ErrorType == "parser" {
		return nil, &QueryRefused{tree.Message}
	}
	if tree.Error || len(tree.Statements) != 1 {
		return nil, &QueryRefused{"only one query (SELECT, WITH, FROM, DESCRIBE, SHOW or SUMMARIZE) is allowed; it reads the logs and spans tables"}
	}
	return tree.Statements[0], nil
}

// checkRefs refuses a table function or table q may not read. ctes are the
// WITH names in scope at x: a name stands for its CTE only inside the query
// node whose WITH defines it (and that node's children), and within the WITH
// clause only in the CTEs after it, so a WITH name can never unlock a table
// elsewhere in the query.
func checkRefs(x any, ctes map[string]bool) error {
	switch v := x.(type) {
	case map[string]any:
		typ, _ := v["type"].(string)
		if strings.HasSuffix(typ, "_NODE") && !queryNodes[typ] {
			return fmt.Errorf("%s is not allowed: a query only reads", strings.TrimSuffix(strings.TrimSuffix(typ, "_NODE"), "_QUERY"))
		}
		switch typ {
		case "TABLE_FUNCTION":
			f, _ := v["function"].(map[string]any)
			name, _ := f["function_name"].(string)
			if !allowedTableFunctions[strings.ToLower(name)] && !strings.HasPrefix(strings.ToLower(name), "duckdb_") {
				return fmt.Errorf("table function %s is not allowed: read the logs and spans tables", name)
			}
		case "BASE_TABLE":
			catalog, _ := v["catalog_name"].(string)
			sch, _ := v["schema_name"].(string)
			table, _ := v["table_name"].(string)
			ok := (catalog == "" || strings.EqualFold(catalog, "memory")) &&
				(modelSchemas[strings.ToLower(sch)] || (sch == "" || strings.EqualFold(sch, "main")) && modelTables[strings.ToLower(table)])
			if catalog == "" && sch == "" && ctes[strings.ToLower(table)] {
				ok = true
			}
			if !ok {
				name := table
				if sch != "" {
					name = sch + "." + name
				}
				if catalog != "" {
					name = catalog + "." + name
				}
				return fmt.Errorf("table %q is not allowed: read logs or spans (SELECT * FROM loghorn.tables lists them)", name)
			}
		}
		ctes, err := withCTEs(v, ctes)
		if err != nil {
			return err
		}
		if typ == "RECURSIVE_CTE_NODE" {
			// The recursive part reads the CTE itself; the anchor (left)
			// does not.
			name, _ := v["cte_name"].(string)
			inner := withName(ctes, name)
			for k, c := range v {
				if k == "cte_map" {
					continue
				}
				scope := inner
				if k == "left" {
					scope = ctes
				}
				if err := checkRefs(c, scope); err != nil {
					return err
				}
			}
			return nil
		}
		for k, c := range v {
			if k == "cte_map" {
				continue
			}
			if err := checkRefs(c, ctes); err != nil {
				return err
			}
		}
	case []any:
		for _, c := range v {
			if err := checkRefs(c, ctes); err != nil {
				return err
			}
		}
	}
	return nil
}

// withCTEs checks the WITH clause of query node v, if it has one, and
// returns ctes with its names added: each CTE sees only those before it.
func withCTEs(v map[string]any, ctes map[string]bool) (map[string]bool, error) {
	m, ok := v["cte_map"].(map[string]any)
	if !ok {
		return ctes, nil
	}
	list, _ := m["map"].([]any)
	for _, e := range list {
		e, _ := e.(map[string]any)
		k, _ := e["key"].(string)
		if !plainName.MatchString(k) {
			return nil, fmt.Errorf("WITH name %q is not allowed: use a plain name (letters, digits, _)", k)
		}
		if err := checkRefs(e["value"], ctes); err != nil {
			return nil, err
		}
		ctes = withName(ctes, k)
	}
	return ctes, nil
}

// withName is ctes and name, leaving ctes as it was.
func withName(ctes map[string]bool, name string) map[string]bool {
	out := make(map[string]bool, len(ctes)+1)
	for k := range ctes {
		out[k] = true
	}
	out[strings.ToLower(name)] = true
	return out
}
