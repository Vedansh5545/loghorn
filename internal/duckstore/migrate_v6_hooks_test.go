package duckstore

import (
	"testing"

	"github.com/jimbeveridge/loghorn/internal/config"
)

// What migrate_v6_test.go, outside the package because duckstoretest imports
// it, needs from inside.

// MigrateFailingAfter is Migrate failing once n files are migrated.
func MigrateFailingAfter(n int, o MigrateOptions) error {
	return migrator{target: SchemaVersion, steps: steps, precheck: blockedV5, failAfterFiles: n}.run(config.Input{}, nil, o)
}

func LowMemory(t *testing.T, limit int64) { lowMemory(t, limit) }
