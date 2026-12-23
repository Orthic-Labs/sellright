package migrations_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/migrations"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

const realJournal = "" // the migrations built into the binary

func TestVerifyAgainstRealDatabase(t *testing.T) {
	db := testdb.Open(t, "1") // the runtime role, which cannot read the journal table itself
	st, err := migrations.Verify(t.Context(), db, realJournal)
	if err != nil || st.LastApplied == nil {
		t.Fatalf("a current database was refused: %v (%+v)", err, st)
	}
	entries, err := migrations.ReadJournal(realJournal)
	if err != nil {
		t.Fatal(err)
	}
	last := entries[len(entries)-1]
	// The same database seen by an engine that ships one more migration is one behind and must be refused.
	dir := t.TempDir()
	raw, _ := json.Marshal(map[string]any{"entries": append(entries, migrations.Entry{Tag: "9999_next", When: last.When + 1})})
	if err := os.MkdirAll(filepath.Join(dir, "meta"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "meta", "_journal.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	var pending *migrations.PendingError
	if _, err := migrations.Verify(t.Context(), db, dir); !errors.As(err, &pending) || len(pending.Pending) != 1 || pending.Pending[0] != "9999_next" {
		t.Fatalf("one migration behind: got %v", err)
	}
}

func TestMissingOrEmptyJournalIsRefused(t *testing.T) {
	dir := t.TempDir()
	if _, err := migrations.ReadJournal(dir); err == nil {
		t.Fatal("a missing journal was accepted")
	}
	_ = os.MkdirAll(filepath.Join(dir, "meta"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "meta", "_journal.json"), []byte(`{"entries":[]}`), 0o644)
	if _, err := migrations.ReadJournal(dir); err == nil {
		t.Fatal("an empty journal was accepted: every database would look current")
	}
}
