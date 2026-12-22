package migrations

import (
	"context"
	"fmt"
)

// Track is one journal of applied migrations: the engine's own, or a plugin's.
type Track struct {
	Name, Dir, Schema, Table string
}

// VerifyTrack is Verify for any track.
func VerifyTrack(ctx context.Context, db LastAppliedReader, t Track) (Status, error) {
	entries, err := ReadJournal(t.Dir)
	if err != nil {
		return Status{}, err
	}
	last, err := db.MigrationLastApplied(ctx, t.Schema, t.Table)
	if err != nil {
		return Status{}, fmt.Errorf("reading the applied-migration journal of %s: %w", t.Name, err)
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
