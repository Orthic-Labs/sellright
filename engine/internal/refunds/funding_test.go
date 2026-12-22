package refunds

import (
	"slices"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/money"
)

// Store credit is given back only when the whole history of its redemption adds up.
func TestReadFunding(t *testing.T) {
	const (
		redeem  = "00000001-0000-4000-8000-000000000001"
		order   = "00000002-0000-4000-8000-000000000001"
		account = "00000003-0000-4000-8000-000000000001"
		line    = "00000004-0000-4000-8000-000000000001"
	)
	ref := func(s string) *string { return &s }
	redemption := func() money.CreditRedemption {
		return money.CreditRedemption{ID: redeem, OrderID: ref(order), AccountCreditID: account, Kind: "REDEEM", Status: "POSTED", Amount: 600, Delta: -600,
			OperationalAllocation: map[string][]int64{line: {300, 200, 100}}}
	}
	restore := func(id string, quantity, amount int64) money.CreditRestoration {
		return money.CreditRestoration{ID: id, IdempotencyKey: "key " + id, OrderID: ref(order), AccountCreditID: account, RelatedTransactionID: ref(redeem), OrderLineID: ref(line),
			Kind: "RESTORE", Status: "POSTED", Quantity: &quantity, Amount: amount, Delta: amount}
	}
	good := func(name string, history []money.CreditRestoration, want []int64) {
		f, err := readFunding(redemption(), history)
		if err != nil || !slices.Equal(f.remaining[line], want) {
			t.Errorf("%s: %+v %v, want %v", name, f, err, want)
		}
	}
	good("nothing restored", nil, []int64{300, 200, 100})
	good("first unit restored", []money.CreditRestoration{restore("a", 1, 300)}, []int64{0, 200, 100})
	good("two rows", []money.CreditRestoration{restore("a", 1, 300), restore("b", 1, 200)}, []int64{0, 0, 100})

	for name, change := range map[string]func(*money.CreditRedemption, *[]money.CreditRestoration){
		"not posted":    func(r *money.CreditRedemption, _ *[]money.CreditRestoration) { r.Status = "PENDING" },
		"delta differs": func(r *money.CreditRedemption, _ *[]money.CreditRestoration) { r.Delta = -599 },
		"no allocation": func(r *money.CreditRedemption, _ *[]money.CreditRestoration) { r.OperationalAllocation = nil },
		"allocation too small": func(r *money.CreditRedemption, _ *[]money.CreditRestoration) {
			r.OperationalAllocation[line] = []int64{300}
		},
		"negative unit": func(r *money.CreditRedemption, _ *[]money.CreditRestoration) {
			r.OperationalAllocation[line] = []int64{700, -100}
		},
		"wrong amount": func(_ *money.CreditRedemption, h *[]money.CreditRestoration) {
			(*h)[0].Amount, (*h)[0].Delta = 299, 299
		},
		"more units than bought": func(_ *money.CreditRedemption, h *[]money.CreditRestoration) {
			*h = []money.CreditRestoration{restore("a", 4, 600)}
		},
		"no quantity":        func(_ *money.CreditRedemption, h *[]money.CreditRestoration) { (*h)[0].Quantity = nil },
		"the same row twice": func(_ *money.CreditRedemption, h *[]money.CreditRestoration) { *h = append(*h, (*h)[0]) },
		"another account":    func(_ *money.CreditRedemption, h *[]money.CreditRestoration) { (*h)[0].AccountCreditID = redeem },
		"another redemption": func(_ *money.CreditRedemption, h *[]money.CreditRestoration) {
			(*h)[0].RelatedTransactionID = ref(order)
		},
		"unreadable provenance": func(_ *money.CreditRedemption, h *[]money.CreditRestoration) { (*h)[0].Allocation = ref("{") },
		"provenance of the future": func(_ *money.CreditRedemption, h *[]money.CreditRestoration) {
			(*h)[0].Allocation = ref(`{"type":"account_credit.next"}`)
		},
	} {
		r, h := redemption(), []money.CreditRestoration{restore("a", 1, 300)}
		change(&r, &h)
		if f, err := readFunding(r, h); err == nil {
			t.Errorf("%s: accepted: %+v", name, f)
		}
	}
}
