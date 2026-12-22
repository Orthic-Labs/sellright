package refunds

import (
	"context"
	"encoding/json"
	"regexp"

	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// View is a refund as staff see it. The last three fields are null when the refund has no such work and absent for a
// refunded duplicate capture, which has none by nature.
type View struct {
	RefundID              string           `json:"refundId"`
	RefundState           gateway.State    `json:"refundState"`
	State                 orderstate.State `json:"state"`
	Refunded              int64            `json:"refunded"`
	Pending               int64            `json:"pending"`
	CreditRestoration     json.RawMessage  `json:"creditRestoration,omitempty"`
	StockEffects          json.RawMessage  `json:"stockEffects,omitempty"`
	MerchandiseCompletion json.RawMessage  `json:"merchandiseCompletion,omitempty"`
}

type creditRestoration struct {
	State     string `json:"state"`
	Amount    int64  `json:"amount"`
	ErrorCode string `json:"errorCode,omitempty"`
}

// stockEffects is the receipt of the units and stock a refund moves. It is pending until they are applied, so a refund
// whose stock could not be moved finishes it on the next replay without touching the money again.
type stockEffects struct {
	State         string `json:"state"`
	RequestDigest string `json:"requestDigest"`
	Reason        string `json:"reason,omitempty"`
}

type completion struct {
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
}

var (
	reasonShape = regexp.MustCompile(`^[a-z_]{1,80}$`)
	codeShape   = regexp.MustCompile(`^[a-z_]{1,64}$`)
)

func readStockEffects(metadata json.RawMessage) *stockEffects {
	v := fields(fields(metadata)["stockEffects"])
	e := stockEffects{State: text(v["state"]), Reason: text(v["reason"])}
	if e.State != "pending" && e.State != "applied" || json.Unmarshal(v["requestDigest"], &e.RequestDigest) != nil || string(v["requestDigest"]) == "null" {
		return nil
	}
	if !reasonShape.MatchString(e.Reason) {
		e.Reason = ""
	}
	return &e
}

func readCompletion(metadata json.RawMessage) *completion {
	v := fields(fields(metadata)["merchandiseCompletion"])
	c := completion{text(v["state"]), text(v["reason"])}
	if c.State != "pending" && c.State != "applied" && c.State != "incomplete" {
		return nil
	}
	if !reasonShape.MatchString(c.Reason) {
		c.Reason = ""
	}
	return &c
}

func readCreditRestoration(metadata json.RawMessage) *creditRestoration {
	v := fields(fields(metadata)["creditRestoration"])
	c := creditRestoration{State: text(v["state"]), ErrorCode: text(v["errorCode"])}
	var amount *float64
	if json.Unmarshal(v["amount"], &amount) != nil || amount == nil {
		return nil
	}
	n, ok := jsnum.SafeInteger(*amount)
	if c.State != "posted" && c.State != "not_applicable" && c.State != "reconciliation_required" || !ok || !isCents(n) {
		return nil
	}
	c.Amount = n
	if !codeShape.MatchString(c.ErrorCode) {
		c.ErrorCode = ""
	}
	return &c
}

func viewOf(ctx context.Context, tx *tenancy.Tx, r *Refund) (*View, error) {
	var state string
	if err := tx.QueryRow(ctx, `SELECT state::text FROM "order" WHERE id = $1 AND store_id = $2`, r.OrderID, tx.StoreID()).Scan(&state); err != nil {
		return nil, err
	}
	v := &View{RefundID: r.ID, RefundState: r.State, State: orderstate.State(state)}
	switch r.State {
	case gateway.Settled:
		v.Refunded = r.Amount
	case gateway.Pending:
		v.Pending = r.Amount
	}
	for _, f := range []struct {
		dst *json.RawMessage
		v   any
	}{{&v.CreditRestoration, readCreditRestoration(r.Metadata)}, {&v.StockEffects, readStockEffects(r.Metadata)}, {&v.MerchandiseCompletion, readCompletion(r.Metadata)}} {
		b, err := jsonx.Marshal(f.v)
		if err != nil {
			return nil, err
		}
		*f.dst = b
	}
	return v, nil
}
