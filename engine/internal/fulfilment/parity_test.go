package fulfilment_test

import (
	"context"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/account/accounttest"
	"github.com/Orthic-Labs/sellright/engine/internal/fulfilment/fulfiltest"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

func connect(t *testing.T) accounttest.Connect {
	return accounttest.Connect{
		Extra: fulfiltest.Extra,
		Owner: func(url string) accounttest.Owner {
			t.Setenv("ENGINE_TEST_OWNER_DATABASE_URL", url)
			c := testdb.Owner(t)
			return accounttest.Owner{
				Exec: func(sql string) error { _, err := c.Exec(t.Context(), sql); return err },
				Texts: func(sql string) (out []string, err error) {
					rows, err := c.Query(t.Context(), sql)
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
		},
		Engine: func(url string) *tenancy.DB {
			t.Setenv("ENGINE_TEST_DATABASE_URL", url)
			return testdb.Open(t, "6")
		},
	}
}

// Every story must leave the same answers, rows and outside calls as the TypeScript engine. See internal/fulfilment/fulfiltest.
func TestMatchesTypeScript(t *testing.T) {
	app, owner := testdb.Env(t)
	o := testdb.Owner(t)
	t.Cleanup(func() {
		if _, err := o.Exec(context.Background(), fulfiltest.FreeLineIDs); err != nil {
			t.Error(err)
		}
	})
	accounttest.Run(t, "fulfilment", fulfiltest.Fulfilment(), app, owner, connect(t))
}
