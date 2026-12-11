package store

import (
	"database/sql"
	"strings"
	"time"

	"github.com/jimbeveridge/loghorn/internal/query"
)

// focusWhere is the WHERE clause (and its arguments) on all_instances that
// keeps f's app, its mode (test: the process is a test) and its constraints
// (NULL as IS NULL; env is env_key, never NULL), so the env and worktree
// lists are per mode. Values are always bound.
func focusWhere(f query.Focus) (string, []any) {
	where := []string{"app_key = ?", "test = ?"}
	args := []any{f.App, f.Tests}
	for _, fc := range query.Facets {
		v, ok := f.Constraints[fc]
		if !ok {
			continue
		}
		if v == nil {
			where = append(where, fc.Column()+" IS NULL")
			continue
		}
		where = append(where, fc.Column()+" = ?")
		args = append(args, *v)
	}
	return strings.Join(where, " AND "), args
}

// nullStr is s as a pointer, nil for NULL.
func nullStr(s sql.NullString) *string {
	if !s.Valid {
		return nil
	}
	return &s.String
}

// nullTime is t in UTC, zero for NULL.
func nullTime(t sql.NullTime) time.Time {
	if !t.Valid {
		return time.Time{}
	}
	return t.Time.UTC()
}

// sessionInstances is the index view over every part.
const sessionInstances = "memory.main.all_instances"
