package refunds

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
)

// The digests were captured from the TypeScript engine. The vectors predate #475, so a request with a shipping amount has
// to match them only in its legacy form.
func TestRefundFingerprintVectors(t *testing.T) {
	raw, err := os.ReadFile("../payments/testdata/vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Vectors struct {
			RefundAttempt []struct {
				Input struct {
					OrderID, Actor, IdempotencyKey, PaymentID string
					Amount                                    *int64
					Reason                                    *string
				}
				Stored *struct{ IdempotencyKey, Fingerprint string }
			}
		}
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, x := range v.Vectors.RefundAttempt {
		if x.Stored == nil {
			continue
		}
		n++
		r := Request{OrderID: x.Input.OrderID, IdempotencyKey: x.Input.IdempotencyKey, PaymentID: x.Input.PaymentID, Amount: x.Input.Amount, Reason: x.Input.Reason}
		if got, err := r.Fingerprint(false); err != nil || got != x.Stored.Fingerprint {
			t.Errorf("fingerprint %s, want %s (%v)", got, x.Stored.Fingerprint, err)
		}
		if x.Stored.IdempotencyKey != "refund:"+r.IdempotencyKey {
			t.Errorf("stored key %q", x.Stored.IdempotencyKey)
		}
		r.ShippingAmount = gateway.Ptr(int64(100))
		if got, _ := r.Fingerprint(false); got == x.Stored.Fingerprint {
			t.Error("a shipping amount must change the digest (#475)")
		}
		if got, _ := r.Fingerprint(true); got != x.Stored.Fingerprint {
			t.Error("the legacy digest must leave the shipping amount out")
		}
	}
	if n == 0 {
		t.Fatal("no refund vectors")
	}
}
