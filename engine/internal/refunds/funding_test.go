package refunds

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/money"
)

// A refund gives back the credit of exactly the units it returned, each once.
func TestPlanReturn(t *testing.T) {
	const (
		redeem  = "00000001-0000-4000-8000-000000000001"
		order   = "00000002-0000-4000-8000-000000000001"
		account = "00000003-0000-4000-8000-000000000001"
		line    = "00000004-0000-4000-8000-000000000001"
		first   = "00000005-0000-4000-8000-000000000001"
		second  = "00000005-0000-4000-8000-000000000002"
	)
	ref := func(s string) *string { return &s }
	at := func(i int64) *int64 { return &i }
	e := &money.CreditEvidence{HistoryComplete: true, History: []money.CreditRestoration{}, Redemption: money.CreditRedemption{ID: redeem, OrderID: ref(order), AccountCreditID: account,
		Kind: "REDEEM", Status: "POSTED", Amount: 600, Delta: -600, OperationalAllocation: map[string][]int64{line: {300, 200, 100}}}}

	p, err := planReturn(e, first, line, []*int64{at(1), nil})
	if err != nil {
		t.Fatal(err)
	}
	var stored struct {
		Operation struct{ Kind, ID string }
	}
	if err := json.Unmarshal([]byte(p.Allocation), &stored); err != nil {
		t.Fatal(err)
	}
	if p.Amount != 200 || p.Quantity != 1 || !slices.Equal(p.Units, []int64{200}) || *p.RefundID != first || p.IdempotencyKey != "refund:"+first+":line:"+line ||
		stored.Operation.Kind != "refund" || stored.Operation.ID != first {
		t.Fatalf("planned %+v", p)
	}

	// The proof accepts the row as posted, and the unit is gone from then on.
	e.History = append(e.History, p.Restoration("00000006-0000-4000-8000-000000000001"))
	f, err := money.ReadCreditFundingState(e)
	if err != nil || f.Retained != 400 {
		t.Fatalf("%+v %v", f, err)
	}
	if got := openUnits(&f, line, 3); len(got) != 2 || *got[0] != 0 || *got[1] != 2 {
		t.Fatalf("open units %v", got)
	}
	if p, err := planReturn(e, second, line, []*int64{at(1)}); err == nil {
		t.Fatalf("the same unit was returned twice: %+v", p)
	}
	if p, err := planReturn(e, second, line, []*int64{nil}); err != nil || p != nil {
		t.Fatalf("a unit without credit posted %+v %v", p, err)
	}
}
