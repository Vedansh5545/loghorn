package duckstore

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/jimbeveridge/loghorn/internal/record"
)

// The one-time migration from version 5, whose records held a level loghorn
// made (severity), to version 6 (severity_text, severity_number).

// renormalizeV5 is the step from version 5: every record is built again from
// its line (Rebuild), with what the line can't give carried over.
func renormalizeV5(e *Engine, oldRows string, put func(recs []record.Record, test []bool) error) error {
	return e.recordBatches(oldRows, put)
}

// startOldServe is how to get past what blockedV5 finds.
const startOldServe = "start the loghorn serve that wrote this folder once more, let it finish, stop it, then run the migration again"

// blockedV5 returns a *MigrationError when dir holds a file at version 5 and
// something the version 5 loghorn has yet to finish, which this one can't: an
// import's scratch part, an interrupted commit, or its own migration (rows
// whose _test isn't final). A folder it can't read is a plain error, as in
// storedFiles. It changes nothing in dir.
func blockedV5(e *Engine, dir string) error {
	archives, err := readArchives(dir)
	if err != nil {
		return err
	}
	files, meta, err := e.fileVersions(dir, archives)
	if err != nil {
		return err
	}
	old := false
	for _, f := range files {
		old = old || f.version == 5
	}
	if !old {
		return nil
	}
	blocked := func(err error) error { return &MigrationError{File: dir, Err: err} }
	if err := importParts(dir); err != nil {
		return blocked(err)
	}
	ents, err := os.ReadDir(filepath.Join(dir, ArchiveDir))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, en := range ents {
		if strings.HasPrefix(en.Name(), "commit-") && strings.HasSuffix(en.Name(), ".json") {
			return blocked(fmt.Errorf("an archive commit was interrupted (%s): %s", en.Name(), startOldServe))
		}
	}
	for _, a := range archives {
		if a.tag == "" && !a.superseded {
			return blocked(fmt.Errorf("%s still holds app and test records together: %s", filepath.Base(a.path), startOldServe))
		}
	}
	if _, ok := meta["test_split"]; ok {
		return blocked(fmt.Errorf("the upgrade to schema 5 is not finished: %s", startOldServe))
	}
	return nil
}

// importParts fails when dir holds a scratch part of an import.
func importParts(dir string) error {
	ents, err := os.ReadDir(filepath.Join(dir, ImportDir))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, en := range ents {
		if _, ok := importN(en.Name()); ok {
			return fmt.Errorf("%s holds imported records not yet published (%s): %s", ImportDir, en.Name(), startOldServe)
		}
	}
	return nil
}
