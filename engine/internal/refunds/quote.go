package refunds

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/Orthic-Labs/sellright/engine/internal/credit"
	"github.com/Orthic-Labs/sellright/engine/internal/orders"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Quote is what a refund of one line can still give back, as the order page offers it.
type Quote struct {
	Sold      int64
	Available int64
	Amounts   []int64 // the cash for 1, 2, … units; nil when no amount is proven
	UnitPrice *int64  // nil unless every unit gives back the same
}

// Quotes reads the quote of every line of an order. An order whose money cannot be proven still has a page: its lines, or
// those after the first unproven one, are quoted without amounts, and the refund itself refuses.
func Quotes(ctx context.Context, tx *tenancy.Tx, orderID, currency string, snapshot json.RawMessage, credited bool) (map[string]Quote, error) {
	lines, err := orderLines(ctx, tx, orderID, false)
	if err != nil {
		return nil, err
	}
	orders.InSavedOrder(lines, func(l line) string { return l.id }, snapshot)
	out := map[string]Quote{}
	for i := range lines {
		out[lines[i].id] = Quote{Sold: refundableQuantity(&lines[i])}
	}
	o := &order{id: orderID, currency: currency, pricingSnapshot: snapshot}
	evidence, err := credit.ReadEvidence(ctx, tx, orderID)
	if err != nil {
		var unproven *credit.ProofError
		var refused *credit.Error
		if errors.As(err, &unproven) || errors.As(err, &refused) {
			return out, nil
		}
		return nil, err
	}
	taken, err := reservedUnits(ctx, tx, orderID)
	if err != nil {
		return nil, err
	}
	bases, err := unitBases(o, lines, evidence)
	if err != nil {
		return out, nil
	}
	var units map[string][]int64
	if evidence != nil {
		s, err := selectUnits(o, lines, evidence)
		if err != nil {
			return out, nil
		}
		units = s.available
	}
	for i := range lines {
		l := &lines[i]
		q, b := out[l.id], bases[l.id]
		if b.units != nil {
			q.Sold = int64(len(b.units))
		}
		open, listed := units[l.id]
		if q.Available = max(0, refundableQuantity(l)-taken[l.id]); listed {
			q.Available = int64(len(open))
			if b.units != nil {
				b.units = make([]int64, len(open))
				for j, position := range open {
					if position >= int64(len(bases[l.id].units)) {
						return out, nil
					}
					b.units[j] = bases[l.id].units[position]
				}
			}
		}
		q.Amounts = make([]int64, q.Available)
		uniform := q.Available > 0
		for j := range q.Amounts {
			if q.Amounts[j], err = cashAmount(l, int64(j+1), b, credited); err != nil {
				return out, nil
			}
			uniform = uniform && q.Amounts[j] == q.Amounts[0]*int64(j+1)
		}
		if uniform {
			q.UnitPrice = &q.Amounts[0]
		}
		out[l.id] = q
	}
	return out, nil
}

// reservedUnits counts the units per line that refunds took or hold. The refund of an order edit names units the edit
// removed, which are not among those still billed.
func reservedUnits(ctx context.Context, tx *tenancy.Tx, orderID string) (map[string]int64, error) {
	rows, err := tx.Query(ctx, `SELECT l.order_line_id::text, l.quantity, r.metadata FROM refund_line l JOIN refund r ON r.id = l.refund_id AND r.store_id = l.store_id
		WHERE r.store_id = $1 AND r.order_id = $2 AND r.state <> 'Failed'`, tx.StoreID(), orderID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var id string
		var n int64
		var metadata json.RawMessage
		if err := rows.Scan(&id, &n, &metadata); err != nil {
			return nil, err
		}
		if !orderstate.IsEditRefund(metadata) {
			out[id] += n
		}
	}
	return out, rows.Err()
}

// Work is what a refund still has to do beside the money, each null when it has none of that kind.
type Work struct {
	CreditRestoration     *creditRestoration `json:"creditRestoration"`
	StockEffects          *stockEffects      `json:"stockEffects"`
	MerchandiseCompletion *completion        `json:"merchandiseCompletion"`
}

func WorkOf(metadata json.RawMessage) Work {
	return Work{readCreditRestoration(metadata), readStockEffects(metadata), readCompletion(metadata)}
}
