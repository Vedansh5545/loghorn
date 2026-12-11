package duckstoretest

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/jimbeveridge/loghorn/internal/duckstore"
)

// MixedFile is an archive as version 4 wrote it, holding app and test rows
// together: its name (records-<first>[_<last>][.<producer>].g<gen>.parquet,
// or the legacy records-<day>.parquet) and the condition on the records
// table selecting its rows.
type MixedFile struct {
	Name, Cond string
}

// WriteV4 takes dir's stored files, written by today's loghorn with every
// record still in loghorn.duckdb, to what version 4 left: each of files'
// rows moved to a mixed archive (no _test column, stamped 4; a row may go
// to more than one file, as a merged file and a late day's file can share
// one), the records table without _test, the file stamped 4, and its run
// index stamped as an older loghorn built it (so the next open rebuilds
// it).
func WriteV4(dir string, files []MixedFile) error {
	db, err := sql.Open("duckdb", "")
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if err := os.MkdirAll(filepath.Join(dir, duckstore.ArchiveDir), 0o700); err != nil {
		return err
	}
	stmts := []string{"ATTACH " + lit(filepath.Join(dir, duckstore.FileName)) + " AS s"}
	var conds []string
	for _, f := range files {
		stmts = append(stmts, "COPY (SELECT * EXCLUDE (_test) FROM s.main.records WHERE "+f.Cond+" ORDER BY _time, _id) TO "+
			lit(filepath.Join(dir, duckstore.ArchiveDir, f.Name))+" (FORMAT parquet, ROW_GROUP_SIZE 1024, KV_METADATA {'loghorn.schema_version': '4'})")
		conds = append(conds, "("+f.Cond+")")
	}
	if len(conds) > 0 {
		stmts = append(stmts, "DELETE FROM s.main.records WHERE "+strings.Join(conds, " OR "))
	}
	stmts = append(stmts,
		"ALTER TABLE s.main.records DROP COLUMN _test",
		"UPDATE s.main."+duckstore.MetaTable+" SET value = '4' WHERE key = 'schema_version'",
		"UPDATE s.main."+duckstore.MetaTable+" SET value = 'instances 5' WHERE key = 'instances_config'",
		"CHECKPOINT s", "DETACH s")
	for _, q := range stmts {
		if _, err := db.Exec(q); err != nil {
			return fmt.Errorf("%s: %w", q, err)
		}
	}
	return nil
}
