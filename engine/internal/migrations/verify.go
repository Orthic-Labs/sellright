// Package migrations checks that the database is current. The Go engine never applies a migration in this build: the
// TypeScript migrator stays the only thing that does, against the same files, journal and applied-version records.
package migrations

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	Schema = "drizzle"
	Table  = "__drizzle_migrations"
)

type Entry struct {
	Tag  string `json:"tag"`
	When int64  `json:"when"`
}

type LastAppliedReader interface {
	MigrationLastApplied(ctx context.Context, schema, table string) (*int64, error)
}

type Status struct {
	Entries     int
	LastApplied *int64
	Pending     []string
}

// PendingError lists the migrations the engine would need before it can serve.
type PendingError struct{ Pending []string }

func (e *PendingError) Error() string {
	return fmt.Sprintf("refusing to serve: unapplied migrations: %s. Run the migrate step with the owner credential first", strings.Join(e.Pending, ", "))
}

// ReadJournal reads <dir>/meta/_journal.json, the same file the TypeScript engine verifies against.
func ReadJournal(dir string) ([]Entry, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "meta", "_journal.json"))
	if err != nil {
		return nil, fmt.Errorf("migration journal not found: %w", err)
	}
	var j struct {
		Entries []Entry `json:"entries"`
	}
	if err := json.Unmarshal(raw, &j); err != nil {
		return nil, fmt.Errorf("migration journal is not valid JSON: %w", err)
	}
	if len(j.Entries) == 0 { // an empty journal would make every database look current
		return nil, fmt.Errorf("migration journal in %s has no entries", dir)
	}
	return j.Entries, nil
}

// Verify returns a *PendingError when the journal holds an entry newer than the last applied one.
func Verify(ctx context.Context, db LastAppliedReader, dir string) (Status, error) {
	entries, err := ReadJournal(dir)
	if err != nil {
		return Status{}, err
	}
	last, err := db.MigrationLastApplied(ctx, Schema, Table)
	if err != nil {
		return Status{}, fmt.Errorf("reading the applied-migration journal: %w", err)
	}
	st := Status{Entries: len(entries), LastApplied: last}
	for _, e := range entries {
		if last == nil || *last < e.When {
			st.Pending = append(st.Pending, e.Tag)
		}
	}
	if len(st.Pending) > 0 {
		return st, &PendingError{Pending: st.Pending}
	}
	return st, nil
}
