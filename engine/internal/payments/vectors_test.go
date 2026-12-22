package payments

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/nmi"
)

func TestChargeVectors(t *testing.T) {
	raw, err := os.ReadFile("testdata/vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Vectors struct {
			NMIOrderReference []struct{ OrderCode, AttemptID, Out string }
			ChargeAttempt     []struct {
				Input struct {
					OrderID           string
					Amount, AmountDue int64
				}
				Stored struct {
					AttemptID, IdempotencyKey, Fingerprint string
					Context                                struct {
						AccountID, StoreID, Method, Mode, NMIEnvironment, OrderReference string
					}
				}
			}
		}
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	if len(v.Vectors.NMIOrderReference) == 0 || len(v.Vectors.ChargeAttempt) == 0 {
		t.Fatal("no vectors")
	}
	for _, x := range v.Vectors.NMIOrderReference {
		if got := nmi.OrderReference(x.OrderCode, x.AttemptID); got != x.Out {
			t.Errorf("reference %q, want %q", got, x.Out)
		}
	}
	for _, x := range v.Vectors.ChargeAttempt {
		c := x.Stored.Context
		account := gateway.Account{AccountID: c.AccountID, StoreID: c.StoreID, Method: gateway.Method(c.Method), Mode: gateway.Mode(c.Mode), NMIEnvironment: gateway.Environment(c.NMIEnvironment)}
		amount := x.Input.Amount
		if amount == 0 { // the balance case names what was due
			amount = x.Input.AmountDue
		}
		got, err := chargeFingerprint(x.Input.OrderID, amount, "USD", account)
		if err != nil || got != x.Stored.Fingerprint {
			t.Errorf("fingerprint %s, want %s (%v)", got, x.Stored.Fingerprint, err)
		}
	}
}
