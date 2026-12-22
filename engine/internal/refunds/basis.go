package refunds

import (
	"context"

	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Basis is the one calculation behind an order's refund state. Duplicate captures and their refunds are outside it. What
// an order edit handed back is taken off Captured, because the edit already lowered the total, and never counts as
// Refunded.
type Basis struct{ Captured, Refunded int64 }

func OrderBasis(ctx context.Context, tx *tenancy.Tx, orderID string) (b Basis, err error) {
	payments, err := settledPayments(ctx, tx, orderID, false)
	if err != nil {
		return b, err
	}
	counted := map[string]bool{}
	for _, p := range payments {
		if !p.duplicate() {
			counted[p.id] = true
			b.Captured += p.amount
		}
	}
	refunds, err := queryRefunds(ctx, tx, "order_id = $2", orderID)
	for _, r := range refunds {
		switch {
		case r.State != gateway.Settled || !counted[r.PaymentID]:
		case orderstate.IsEditRefund(r.Metadata):
			b.Captured -= r.Amount
		default:
			b.Refunded += r.Amount
		}
	}
	return b, err
}

// State is what the refunds so far make of the order; "" when nothing was refunded.
func (b Basis) State() orderstate.State {
	switch {
	case b.Refunded <= 0:
		return ""
	case b.Captured > 0 && b.Refunded >= b.Captured:
		return orderstate.Refunded
	}
	return orderstate.PartiallyRefunded
}
