package settlement_test

import (
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/settlement"
	"github.com/Orthic-Labs/sellright/engine/internal/settlement/settletest"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

func owner(t *testing.T) settletest.Owner {
	c := testdb.Owner(t)
	return settletest.Owner{
		Exec: func(sql string) error { _, err := c.Exec(t.Context(), sql); return err },
		Texts: func(sql string, args ...any) (out []string, err error) {
			rows, err := c.Query(t.Context(), sql, args...)
			if err != nil {
				return nil, err
			}
			defer rows.Close()
			for rows.Next() {
				var s string
				if err := rows.Scan(&s); err != nil {
					return nil, err
				}
				out = append(out, s)
			}
			return out, rows.Err()
		},
	}
}

// Every scenario ran on the TypeScript engine first (testdata/README.md). The same operations must give the same
// answers and leave the same rows in every table. ENGINE_SETTLEMENT_CORPUS names a larger file.
func TestMatchesTypeScript(t *testing.T) {
	need := []string{"apply:", "apply:!", "work:", "classify:", "due_amount:", "retry_edit:", "attention:", "approve:edit_reconcile", "approve:edit_reconcile!", "requeue:license_issue"}
	for _, k := range settlement.Kinds() {
		need = append(need, "record:"+string(k))
	}
	testdb.Reset(t) // scenario store ids are fixed, and other packages use the same database
	settletest.Replay(t, "testdata/scenarios.jsonl", "ENGINE_SETTLEMENT_CORPUS", testdb.Open(t, "4"), owner(t), need)
}
