package policy_test

import (
	"testing"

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

// Every pair of scripted answers of two policies, at every host entry point, ran on the TypeScript host first
// (testdata/README.md). ENGINE_POLICY_CORPUS names a larger file.
func TestMatchesTypeScript(t *testing.T) {
	need := []string{"attempt:", "attempt:!", "placement:", "placement:!", "capture:", "capture:!", "shape:", "checkout:", "checkout:!", "replay:", "extensions:", "eligibility:", "eligibility:!"}
	testdb.Reset(t)
	settletest.Replay(t, "testdata/scenarios.jsonl", "ENGINE_POLICY_CORPUS", testdb.Open(t, "4"), owner(t), need)
}
