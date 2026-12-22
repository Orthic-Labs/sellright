package checkout

import (
	"context"
	"slices"

	"github.com/Orthic-Labs/sellright/engine/internal/credit"
	"github.com/Orthic-Labs/sellright/engine/internal/loyalty"
	"github.com/Orthic-Labs/sellright/engine/internal/settlement"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// SettledCredit lets settlement post store credit.
type SettledCredit struct{ *credit.Service }

var _ settlement.Credit = SettledCredit{}

func (c SettledCredit) RedeemAfterSettlement(ctx context.Context, tx *tenancy.Tx, in settlement.CreditRedemption) (*settlement.CreditReconciliation, error) {
	allocation := credit.Allocation{}
	for id, cents := range in.Allocation {
		allocation = append(allocation, credit.LineUnits{OrderLineID: id, Cents: cents})
	}
	// The posting keeps the allocation as text. The other engine writes it in the order jsonb lists keys of one length.
	slices.SortFunc(allocation, func(a, b credit.LineUnits) int {
		if a.OrderLineID < b.OrderLineID {
			return -1
		}
		return 1
	})
	if _, failed := c.Service.RedeemAfterSettlement(ctx, tx, in.OrderID, in.AppliedAmount, allocation); failed != nil {
		return &settlement.CreditReconciliation{OrderID: in.OrderID, ErrorCode: failed.ErrorCode}, nil
	}
	return nil, nil
}

// SettledRewards lets settlement post loyalty points.
type SettledRewards struct{ *loyalty.Service }

var _ settlement.Rewards = SettledRewards{}

func (r SettledRewards) PostPaidOrderRewards(ctx context.Context, tx *tenancy.Tx, in settlement.PaidOrderRewards) error {
	_, _, err := r.Service.PostPaidOrderRewards(ctx, tx, in.OrderID, in.PaidAt, loyalty.StoreFacts{Name: in.StoreName, Currency: in.StoreCurrency, Config: in.StoreConfig})
	return err
}

func (r SettledRewards) SettleDeferredEditEarn(ctx context.Context, tx *tenancy.Tx, orderID string) error {
	_, err := r.Service.SettleDeferredEarn(ctx, tx, orderID)
	return err
}
