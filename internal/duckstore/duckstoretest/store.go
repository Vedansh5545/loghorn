// Package duckstoretest writes stored files for tests outside duckstore that
// start serve or open the store over them.
package duckstoretest

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	_ "github.com/duckdb/duckdb-go/v2" // the duckdb driver

	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/duckstore"
	"github.com/jimbeveridge/loghorn/internal/record"
)

// WriteStore writes dir's stored files as today's loghorn leaves them: a log
// record of now in loghorn.duckdb and one of the day before in an archive,
// whose path it returns.
func WriteStore(dir string, now time.Time) (archive string, err error) {
	e, err := duckstore.OpenFiles(config.Input{}, nil, duckstore.FileOptions{Dir: dir, Now: func() time.Time { return now }})
	if err != nil {
		return "", err
	}
	today := duckstore.DayNumber(now)
	for _, day := range []int{today - 1, today} {
		at := now.AddDate(0, 0, day-today)
		e.Add(record.Record{Seq: day<<32 + 1, AppKey: "default", Time: at, Fields: map[string]any{"message": "stored"},
			Raw: []byte(`{"timestamp":"` + at.UTC().Format(time.RFC3339Nano) + `","message":"stored"}`)})
	}
	if !e.Sync(time.Minute) {
		err = errors.New("duckstoretest: sync timed out")
	} else {
		err = e.Archive(today)
	}
	if err := errors.Join(err, e.Close()); err != nil {
		return "", err
	}
	paths, err := filepath.Glob(filepath.Join(dir, duckstore.ArchiveDir, "records-*.parquet"))
	if err == nil && len(paths) != 1 {
		err = fmt.Errorf("duckstoretest: archives %v, want one", paths)
	}
	if err != nil {
		return "", err
	}
	return paths[0], nil
}

// StampArchive rewrites the archive at path with schema version v.
func StampArchive(path string, v int) error {
	db, err := sql.Open("duckdb", "")
	if err != nil {
		return err
	}
	defer db.Close()
	q := "COPY (SELECT * FROM read_parquet(" + lit(path) + ")) TO " + lit(path+".x") +
		" (FORMAT parquet, KV_METADATA {'loghorn.schema_version': " + lit(strconv.Itoa(v)) + "})"
	if _, err := db.Exec(q); err != nil {
		return err
	}
	return os.Rename(path+".x", path)
}

// StampFile sets the schema version of dir's DuckDB file to v.
func StampFile(dir string, v int) error {
	db, err := sql.Open("duckdb", filepath.Join(dir, duckstore.FileName))
	if err != nil {
		return err
	}
	_, err = db.Exec("UPDATE "+duckstore.MetaTable+" SET value = ? WHERE key = 'schema_version'", strconv.Itoa(v))
	return errors.Join(err, db.Close())
}

func lit(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
