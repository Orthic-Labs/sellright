package payments

import (
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/stripe"
)

// A refund is found by its bound id, then by the attempt's stamp, then by being the only unclaimed one of the amount.
// Whatever is not certain is an error or pending: a wrong match would let the same money go back twice.
func TestMatchStripeRefund(t *testing.T) {
	a := &Attempt{ID: "attempt", Amount: 100}
	re := func(id string, amount int64, status, stamp string) stripe.Refund {
		r := stripe.Refund{ID: id, Amount: &amount, Status: status}
		if stamp != "" {
			r.Metadata = map[string]string{stripe.RefundAttemptKey: stamp}
		}
		return r
	}
	unknown := re("a", 100, "succeeded", "attempt")
	unknown.Amount = nil
	for name, c := range map[string]struct {
		all     []stripe.Refund
		bound   string
		claimed map[string]bool
		state   gateway.State
		ref     string // "" with a state: pending without a reference
		fails   bool
	}{
		"none":                      {state: gateway.Pending},
		"bound":                     {all: []stripe.Refund{re("b", 100, "succeeded", ""), re("a", 100, "succeeded", "attempt")}, bound: "b", state: gateway.Settled, ref: "b"},
		"bound, not listed":         {all: []stripe.Refund{re("a", 100, "succeeded", "attempt")}, bound: "b", state: gateway.Pending, ref: "b"},
		"bound, other amount":       {all: []stripe.Refund{re("b", 99, "succeeded", "")}, bound: "b", fails: true},
		"stamped":                   {all: []stripe.Refund{re("x", 100, "succeeded", ""), re("a", 100, "failed", "attempt")}, state: gateway.Failed, ref: "a"},
		"stamped, other amount":     {all: []stripe.Refund{re("a", 99, "succeeded", "attempt")}, fails: true},
		"stamped, no amount":        {all: []stripe.Refund{unknown}, fails: true},
		"stamped twice":             {all: []stripe.Refund{re("a", 100, "succeeded", "attempt"), re("b", 100, "succeeded", "attempt")}, fails: true},
		"stamped, already claimed":  {all: []stripe.Refund{re("a", 100, "succeeded", "attempt")}, claimed: map[string]bool{"a": true}, fails: true},
		"stamped by another":        {all: []stripe.Refund{re("a", 100, "succeeded", "other")}, state: gateway.Pending},
		"one of the amount":         {all: []stripe.Refund{re("a", 100, "succeeded", ""), re("b", 50, "succeeded", "")}, state: gateway.Settled, ref: "a"},
		"one of the amount claimed": {all: []stripe.Refund{re("a", 100, "succeeded", "")}, claimed: map[string]bool{"a": true}, state: gateway.Pending},
		"two of the amount":         {all: []stripe.Refund{re("a", 100, "succeeded", ""), re("b", 100, "succeeded", "")}, fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := matchStripeRefund(c.all, a, c.bound, c.claimed)
			if c.fails {
				if err == nil {
					t.Fatalf("got %+v, want an error", got)
				}
				return
			}
			if err != nil || got.State != c.state || deref(got.ProviderRef) != c.ref {
				t.Fatalf("got %+v %v, want %v %q", got, err, c.state, c.ref)
			}
		})
	}
}
