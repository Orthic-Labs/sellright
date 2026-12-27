package settlement_test

import (
	"context"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/policy"
	"github.com/Orthic-Labs/sellright/engine/internal/settlement"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// A licence ends when its money goes back, also when that happened at the provider's own page or by a chargeback.
func TestLicencesEndWithTheirMoney(t *testing.T) {
	for kind, reason := range map[settlement.Kind]policy.ReversalReason{settlement.OrderRefunded: policy.FullRefund, settlement.DisputeOpened: policy.Chargeback} {
		t.Run(string(reason), func(t *testing.T) {
			s := newShop(t, "reversal-"+string(kind), nil, policy.Default())
			if _, err := s.pay("pi_1", 1000, gateway.Settled); err != nil {
				t.Fatal(err)
			}
			s.sql("INSERT INTO license_activation (store_id, license_id, app_key, device_id_hash, activation_token_hash) SELECT store_id, id, app_key, 'device', 'token-' || id FROM license WHERE store_id = $store")
			s.count(1, "license WHERE status = 'active'")
			if err := s.under(func(ctx context.Context, tx *tenancy.Tx) error {
				_, err := s.e.Record(ctx, tx, settlement.Operation{Kind: kind, ID: "reversal", OrderID: s.order, Deferred: true,
					Effects: []settlement.EffectRequest{{Payload: settlement.EntitlementReversalPayload{OrderID: s.order, Reason: reason}}}})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			for {
				claimed, err := s.e.Claim(t.Context(), s.store, 10)
				if err != nil {
					t.Fatal(err)
				}
				if len(claimed) == 0 {
					break
				}
				for _, e := range claimed {
					if _, err := s.e.Process(t.Context(), s.store, e); err != nil {
						t.Fatal(err)
					}
				}
			}
			s.count(1, "license WHERE status = 'revoked'")
			s.count(1, "license_activation WHERE state = 'revoked' AND generation = 1")
		})
	}
}
