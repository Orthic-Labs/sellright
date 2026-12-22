package disputes_test

import (
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/payments/paytest"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

func TestMain(m *testing.M) { paytest.Main(m) }

func connect(t *testing.T) func(string) paytest.Owner {
	return func(url string) paytest.Owner {
		t.Setenv("ENGINE_TEST_OWNER_DATABASE_URL", url)
		c := testdb.Owner(t)
		return paytest.Owner{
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
}

// Every story runs on real engine processes and must leave the same answers, rows, provider calls and provider effects as
// the TypeScript engine. See internal/payments/paytest.
func TestMatchesTypeScript(t *testing.T) {
	app, owner := testdb.Env(t)
	paytest.Run(t, "disputes", app, owner, connect(t))
}
