package main

import (
	"strings"
	"testing"
)

// TestSQLHelpTableModel: -to-sql's header only points at this topic, so the
// topic must hold what the SQL's reader needs.
func TestSQLHelpTableModel(t *testing.T) {
	for _, want := range []string{
		"env_key", "test\n(BOOLEAN", "loghorn.run.id",
		"int BIGINT", "float DOUBLE", "bool BOOLEAN", "time TIMESTAMPTZ", "json JSON",
		"bad value", "not-empty", "15 significant digits", "run_key",
	} {
		if !strings.Contains(sqlHelp, want) {
			t.Errorf("'loghorn help query sql' lacks %q", want)
		}
	}
}
