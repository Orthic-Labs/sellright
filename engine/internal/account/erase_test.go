package account_test

import (
	"os"
	"regexp"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

// A table that references customer without ON DELETE needs a step in erase, or erasure fails for everybody with a row in it.
// The list comes from the live schema, so a table added later fails here first.
func TestErasureCoversTheSchema(t *testing.T) {
	source, err := os.ReadFile("erase.go")
	if err != nil {
		t.Fatal(err)
	}
	rows, err := testdb.Owner(t).Query(t.Context(), `SELECT r.relname::text FROM pg_constraint k JOIN pg_class r ON r.oid = k.conrelid
		WHERE k.contype = 'f' AND k.confrelid = 'customer'::regclass AND k.confdeltype = 'a' ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var table string
		if err := rows.Scan(&table); err != nil {
			t.Fatal(err)
		}
		n++
		if !regexp.MustCompile(`(UPDATE|DELETE FROM) "?` + table + `"? (SET customer_id = NULL|WHERE store_id = \$1 AND customer_id = \$2)`).Match(source) {
			t.Errorf("%s references customer, and erase neither deletes nor detaches its rows", table)
		}
	}
	if err := rows.Err(); err != nil || n < 10 {
		t.Fatalf("found %d references: %v", n, err)
	}
}
