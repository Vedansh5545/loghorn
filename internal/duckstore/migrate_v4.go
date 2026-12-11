package duckstore

import "github.com/jimbeveridge/loghorn/internal/record"

// Version 4 adds the worktree's repo and branch ("vcs.repository.url.full",
// "vcs.ref.head.name") and _env, the record's environment, as columns, so the
// focus filters on columns instead of reading JSON. It is a column step: no
// row is rewritten through its record.

// v3ColumnList is the version 3 records columns, written out: never derived
// from columns, which moves on with each version.
const v3ColumnList = v2ColumnList + `, _ts`

// v4ColumnList is the version 4 records columns, written out.
const v4ColumnList = v3ColumnList + `, "vcs.repository.url.full", "vcs.ref.head.name", _env`

// envV4SQL is version 4's _env, written out: dev/test for a record with a
// test.* key, else dev/app. Frozen here; envSQL moves on.
const envV4SQL = `'dev/' || CASE WHEN coalesce(len(list_filter(json_keys(attributes), lambda k: starts_with(k, 'test.') OR starts_with(k, 'otel.resource.test.'))) > 0, false) THEN 'test' ELSE 'app' END`

// addEnvRows is the version 4 layout as a SELECT over version 3 rows.
func addEnvRows(old string) string {
	return "SELECT " + v3ColumnList + ", " + attrIdentitySQL(record.AttrRepo) + ` AS "vcs.repository.url.full", ` +
		attrIdentitySQL(record.AttrBranch) + ` AS "vcs.ref.head.name", ` + envV4SQL + " AS _env FROM (" + old + ")"
}

// addEnvCols and addEnvSet take a version 3 records table to version 4 in
// place (alterFile). The SET leaves _time and _ts alone.
var addEnvCols = []string{`"vcs.repository.url.full" VARCHAR`, `"vcs.ref.head.name" VARCHAR`, "_env VARCHAR"}

var addEnvSet = `"vcs.repository.url.full" = ` + attrIdentitySQL(record.AttrRepo) +
	`, "vcs.ref.head.name" = ` + attrIdentitySQL(record.AttrBranch) + ", _env = " + envV4SQL
