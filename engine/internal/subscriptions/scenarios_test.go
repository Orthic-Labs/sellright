package subscriptions_test

import (
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/licensing/replay"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

func owner(t *testing.T) replay.Owner {
	c := testdb.Owner(t)
	return replay.Owner{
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

// TestScenarios plays what scripts/oracle/subscriptions.vec.ts recorded from the TypeScript engine.
func TestScenarios(t *testing.T) {
	pem, public := replay.Key()
	app, err := replay.New(replay.Options{DB: testdb.Open(t, "8"), SigningKey: pem, WebhookSecret: "whsec_synthetic_test"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Close)
	const foreign = "a first invoice in another currency does not pay the order (#250)"
	replay.Test{Path: "testdata/scenarios.jsonl.gz", Env: "SUBSCRIPTIONS_CORPUS", App: app, Owner: owner(t), Need: []string{
		"POST /v1/webhooks/stripe 200", "POST /v1/shop/subscribe 200", "POST /v1/shop/subscribe 409 IDEMPOTENCY_PAYLOAD_MISMATCH", "POST /v1/shop/account/billing-portal 200", "GET /v1/admin/subscriptions 200", "together POST /v1/webhooks/stripe 200"},
		Differs: map[string]string{"story 1": foreign, "story 26": foreign, "story 36": foreign, "story 47": foreign, "story 57": foreign},
		Public:  public, Secret: "whsec_synthetic_test"}.Run(t)
}
