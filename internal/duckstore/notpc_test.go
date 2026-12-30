//go:build duckdb_use_static_lib

package duckstore

import "testing"

// TestNoTPCExtensions checks the build that ships (D-071): the TPC extensions
// (functions dbgen and dsdgen) aren't linked, and the ones loghorn uses are.
// duckdb_extensions() would say so directly, but it reads the extension
// folder, which harden() forbids.
func TestNoTPCExtensions(t *testing.T) {
	g := newRig(t)
	got := g.one(`SELECT string_agg(DISTINCT function_name, ' ' ORDER BY function_name) FROM duckdb_functions()
		WHERE function_name IN ('dbgen', 'dsdgen', 'json_extract', 'read_parquet')`)
	if got != "json_extract read_parquet" {
		t.Errorf("functions: %v, want json_extract and read_parquet alone", got)
	}
}
