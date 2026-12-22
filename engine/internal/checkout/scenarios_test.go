package checkout_test

import (
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/checkout/checkouttest"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

func owner(t *testing.T) checkouttest.Owner {
	c := testdb.Owner(t)
	return checkouttest.Owner{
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

// The TypeScript app answered every request first (testdata/README.md). ENGINE_CHECKOUT_CORPUS names a larger file.
func TestMatchesTypeScript(t *testing.T) {
	testdb.Reset(t) // the stores' ids are fixed
	need := []string{"POST checkout 200", "GET cart/*/checkout 200", "GET cart/*/checkout 404 ORDER_NOT_FOUND", "POST checkout 403 CSRF_INVALID", "POST checkout 415 BAD_REQUEST"}
	for _, code := range []string{"400 INVALID_ADDRESS", "400 INVALID_CHECKOUT_REQUEST", "400 INVALID_JSON", "409 BACKORDER_CHANGED", "409 CART_INVALID", "409 CART_STALE", "409 CART_TOO_LARGE",
		"409 CREDIT_PAYMENT_UNAVAILABLE", "409 IDEMPOTENCY_PAYLOAD_MISMATCH", "409 LOYALTY_REDEEM_FAILED", "409 OUT_OF_STOCK", "409 PAYMENT_POLICY_UNAVAILABLE", "409 QUOTE_CHANGED",
		"409 RESERVATION_CONFLICT", "409 REVISION_REQUIRED", "409 SHIPPING_UNAVAILABLE", "422 LEGAL_ACCEPTANCE_REQUIRED", "422 NO", "429 RATE_LIMITED", "500 INTERNAL_ERROR"} {
		need = append(need, "POST checkout "+code)
	}
	app, err := checkouttest.New(testdb.Open(t, "4"))
	if err != nil {
		t.Fatal(err)
	}
	checkouttest.Replay(t, "testdata/scenarios.jsonl.gz", "ENGINE_CHECKOUT_CORPUS", app, owner(t), need, nil)
}
