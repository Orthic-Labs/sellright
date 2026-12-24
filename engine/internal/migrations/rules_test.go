package migrations_test

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/migrations"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

// A table that names a store holds that store's data, and row-level security must bind everyone, its owner included. These few
// are read before any store is chosen, or by jobs that serve all stores.
var notStoreData = []string{
	"store", "admin_user", "admin_user_store", "staff_invite", // who may enter which store
	"session", "admin_api_token", "admin_passkey_credential", "admin_passkey_challenge", // found by a secret, before the store is known
	"processed_event", "catalog_manifest_pending", "edge_purge_pending", // ledgers of jobs
}

func TestEveryStoreTableIsRowSecured(t *testing.T) {
	rows, err := testdb.Owner(t).Query(t.Context(), `
		SELECT c.relname, c.relrowsecurity AND c.relforcerowsecurity AND EXISTS (SELECT FROM pg_policy p WHERE p.polrelid = c.oid)
		FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace JOIN pg_attribute a ON a.attrelid = c.oid AND a.attname = 'store_id' AND NOT a.attisdropped
		WHERE n.nspname = 'public' AND c.relkind IN ('r', 'p') ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var table string
		var secured bool
		if err := rows.Scan(&table, &secured); err != nil {
			t.Fatal(err)
		}
		n++
		if !secured && !slices.Contains(notStoreData, table) {
			t.Errorf("%s has a store_id but no forced row-level security with a policy", table)
		}
	}
	if err := rows.Err(); err != nil || n < 50 {
		t.Fatalf("only %d tables seen: %v", n, err)
	}
}

// lastFreeForm is the last migration written before the rule below.
const lastFreeForm = "0125_restock_trigger_sellable"

var (
	comment = regexp.MustCompile(`--[^\n]*`)
	breaks  = regexp.MustCompile(`(?is)\bDROP\s+(TABLE|COLUMN|TYPE|VIEW)\b|\bRENAME\s+(TO|COLUMN|CONSTRAINT|VALUE)\b|\bALTER\s+(COLUMN\s+)?\S+\s+(SET\s+DATA\s+)?TYPE\b|\bSET\s+NOT\s+NULL\b|\bTRUNCATE\b|\bADD\s+COLUMN\b[^,;]*\bNOT\s+NULL\b(?:[^,;]*)`)
	unused  = regexp.MustCompile(`(?m)^-- contract: unused since \d+\.\d+\.\d+$`)
)

// `sellright update` migrates while the old version still runs, and goes back to it when the new one does not work. So a
// migration may only add: what the version before reads or writes stays. Something is removed in a later release, with the line
// "-- contract: unused since <version>" naming the first version that no longer touches it.
func breaking(sql string) string {
	if unused.MatchString(sql) {
		return ""
	}
	for _, found := range breaks.FindAllString(comment.ReplaceAllString(sql, ""), -1) {
		if upper := strings.ToUpper(found); strings.HasPrefix(upper, "ADD") && strings.Contains(upper, "DEFAULT") {
			continue // the old version's inserts get the default
		}
		return found
	}
	return ""
}

func TestMigrationsOnlyAdd(t *testing.T) {
	entries, err := migrations.ReadJournal("")
	if err != nil {
		t.Fatal(err)
	}
	from := slices.IndexFunc(entries, func(e migrations.Entry) bool { return e.Tag == lastFreeForm })
	if from < 0 {
		t.Fatal(lastFreeForm + " is not in the journal")
	}
	for _, e := range entries[from+1:] {
		sql, err := fs.ReadFile(migrations.Files(""), e.Tag+".sql")
		if err != nil {
			t.Fatal(err)
		}
		if found := breaking(string(sql)); found != "" {
			t.Errorf("%s: %q would break the version before, which runs during an update and after a roll-back", e.Tag, found)
		}
	}
	for sql, bad := range map[string]bool{
		"CREATE TABLE x (id int NOT NULL);":                                       false,
		"ALTER TABLE x ADD COLUMN a int;":                                         false,
		"ALTER TABLE x ADD COLUMN a int NOT NULL DEFAULT 0;":                      false,
		"-- ALTER TABLE x DROP COLUMN a\nSELECT 1;":                               false,
		"-- contract: unused since 1.2.0\nALTER TABLE x DROP COLUMN a;":           false,
		"ALTER TABLE x DROP COLUMN a;":                                            true,
		"ALTER TABLE x ADD COLUMN a int NOT NULL;":                                true,
		"ALTER TABLE x\n  RENAME COLUMN a TO b;":                                  true,
		"alter table x alter column a type bigint;":                               true,
		"ALTER TABLE x ALTER COLUMN a SET NOT NULL;":                              true,
		"DROP TABLE IF EXISTS x;":                                                 true,
		"ALTER TABLE x ADD COLUMN a int DEFAULT 1, ADD COLUMN b text NOT NULL;\n": true,
	} {
		if got := breaking(sql); (got != "") != bad {
			t.Errorf("%q: %q", sql, got)
		}
	}
}

// An applied migration never runs again, so a change to its file reaches new installations alone. testdata/applied.txt has the
// SHA-256 of every file, in the order of the journal; a new migration adds its line (sha256sum <file>).
func TestAppliedMigrationsStay(t *testing.T) {
	entries, err := migrations.ReadJournal("")
	if err != nil {
		t.Fatal(err)
	}
	var got strings.Builder
	inJournal := map[string]bool{}
	for _, e := range entries {
		sql, err := fs.ReadFile(migrations.Files(""), e.Tag+".sql")
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(sql)
		got.WriteString(hex.EncodeToString(sum[:]) + "  " + e.Tag + ".sql\n")
		inJournal[e.Tag+".sql"] = true
	}
	want, err := os.ReadFile("testdata/applied.txt")
	if err != nil {
		t.Fatal(err)
	}
	if got.String() != string(want) {
		have := strings.Split(string(want), "\n")
		for line := range strings.Lines(got.String()) {
			if !slices.Contains(have, strings.TrimSpace(line)) {
				t.Errorf("not in testdata/applied.txt: %s", line)
			}
		}
		t.Fatal("the migrations and testdata/applied.txt differ")
	}
	files, err := fs.Glob(migrations.Files(""), "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if !inJournal[f] {
			t.Errorf("%s is not in meta/_journal.json, so it never runs", f)
		}
	}
}
