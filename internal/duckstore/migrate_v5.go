package duckstore

import "strings"

// Version 5 stores the record's real environment in _env
// ("<cloud.provider or local>/<deployment.environment.name or dev>", envSQL)
// and adds _test, the record's own test mark (markSQL). It is a column step:
// no row is rewritten through its record.

// addTestRows is the version 5 layout as a SELECT over version 4 rows: _env
// recomputed, _test added.
func addTestRows(old string) string {
	cols := strings.Replace(v4ColumnList, ", _env", ", "+envSQL+" AS _env", 1)
	return "SELECT " + cols + ", " + markSQL + " AS _test FROM (" + old + ")"
}

// addTestCols and addTestSet take a version 4 records table to version 5 in
// place (alterFile). The SET leaves _time and _ts alone.
var addTestCols = []string{"_test BOOLEAN"}

var addTestSet = "_env = " + envSQL + ", _test = " + markSQL
