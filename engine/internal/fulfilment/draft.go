package fulfilment

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/ordernumber"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/policy"
	"github.com/Orthic-Labs/sellright/engine/internal/settlement"
	"github.com/Orthic-Labs/sellright/engine/internal/shipping"
	"github.com/Orthic-Labs/sellright/engine/internal/stock"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

var draftBody = reqin.Shape(
	field("items", skuLines()),
	field("email", reqin.Optional(reqin.String(reqin.Email()))),
	field("shipping", reqin.Optional(reqin.Int())), // else the method's own rate, else nothing
	field("shippingMethodCode", reqin.Optional(reqin.String(reqin.Min(1)))),
	field("shippingAddress", reqin.Optional(reqin.Record(reqin.String(), reqin.Any()))),
	field("markPaid", reqin.Default(reqin.Bool(), false)),
	field("idempotencyKey", reqin.Optional(reqin.String(reqin.UUID())))) // becomes the order's id: the same key twice is one order

// Draft is POST /v1/admin/draft-orders: an order taken by phone. With markPaid the money was received outside the shop, so
// the order is paid at once and its licences are issued with it; only a person may say so.
func (s *Service) Draft(w http.ResponseWriter, r *http.Request) error {
	b, err := body(r, draftBody)
	if err != nil {
		return err
	}
	admin, st, err := s.staff(r, write, "")
	if err != nil {
		return err
	}
	paid := b.Flag("markPaid")
	if paid {
		if err := auth.RequireHuman(admin); err != nil {
			return err
		}
	}
	d := &draft{Service: s, st: st, actor: admin.Email, in: b, paid: paid, id: strings.ToLower(b.Text("idempotencyKey"))}
	if d.id == "" {
		d.id = newID()
	}
	// The order has an id before the transaction, so its locks are held before any row is written and the licences issued
	// at the end find them held.
	err = s.Locker.WithLockedSet(r.Context(), st.StoreID, []locks.Subject{locks.OrderSubject{OrderID: d.id}}, func(ctx context.Context, tx *tenancy.Tx, _ *locks.Held) error {
		return d.place(ctx, tx)
	})
	var short *stock.UnavailableError
	if errors.As(err, &short) {
		return outOfStock(w, r, "unavailable or out of stock", short)
	}
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, struct {
		Code       string           `json:"code"`
		State      orderstate.State `json:"state"`
		GrandTotal int64            `json:"grandTotal"`
	}{d.code, d.now, d.total})
}

type draft struct {
	*Service
	st       *auth.StoreAccess
	actor    string
	in       *reqin.Object
	paid     bool
	id, code string
	now      orderstate.State
	total    int64
}

func (d *draft) state() orderstate.State {
	if d.paid {
		return orderstate.Paid
	}
	return orderstate.PendingPayment
}

func (d *draft) place(ctx context.Context, tx *tenancy.Tx) error {
	if d.now = d.state(); d.in.Has("idempotencyKey") {
		err := tx.QueryRow(ctx, `SELECT code, state::text, grand_total FROM "order" WHERE id = $1 AND store_id = $2`, d.id, tx.StoreID()).Scan(&d.code, &d.now, &d.total)
		if err == nil || !tenancy.NoRows(err) {
			return err // placed before, its answer was lost
		}
	}
	lines, err := want(ctx, tx, items(d.in.List("items")))
	if err != nil {
		return err
	}
	var address json.RawMessage
	if d.in.Has("shippingAddress") {
		if address, err = jsonx.Marshal(d.in.Object("shippingAddress")); err != nil {
			return err
		}
	}
	terms, err := loadTerms(ctx, tx, address)
	if err != nil {
		return err
	}
	o := settlement.NewOrder{ID: d.id, Currency: d.st.Currency, State: d.state(), ShippingAddress: address}
	freight := d.in.Int("shipping")
	if code := d.in.Ptr("shippingMethodCode"); code != nil {
		var name string
		var calculator json.RawMessage
		err := tx.QueryRow(ctx, "SELECT name, calculator FROM shipping_method WHERE code = $1 AND store_id = $2 AND enabled LIMIT 1", *code, tx.StoreID()).Scan(&name, &calculator)
		if tenancy.NoRows(err) {
			return fault(http.StatusBadRequest, "unknown shipping method")
		}
		if err != nil {
			return err
		}
		o.ShippingMethodCode, o.ShippingMethodName = code, &name
		if !d.in.Has("shipping") {
			if freight, err = shipping.Rate(calculator); err != nil {
				return err
			}
		}
	}
	totals := terms.total(lines, freight, nil)
	d.total = totals.GrandTotal
	o.Subtotal, o.DiscountTotal, o.ShippingTotal, o.TaxTotal, o.GrandTotal = totals.Subtotal, totals.DiscountTotal, totals.ShippingTotal, totals.TaxTotal, totals.GrandTotal
	if email := d.in.Text("email"); email != "" {
		var id string
		err := tx.QueryRow(ctx, "SELECT id::text FROM customer WHERE email = $1 AND store_id = $2 LIMIT 1", auth.NormalizeEmail(email), tx.StoreID()).Scan(&id)
		if err == nil {
			o.CustomerID = &id
		} else if !tenancy.NoRows(err) {
			return err
		}
	}
	effectIDs, err := d.insert(ctx, tx, o)
	if err != nil {
		return err
	}
	if err := insertLines(ctx, tx, d.id, lines, totals); err != nil {
		return err
	}
	if err := d.Settlement.RunNow(ctx, tx, effectIDs); err != nil { // the licences are issued per line, so only now
		return err
	}
	if lines.changed {
		tx.AfterCommit(func() { d.StockChanged(d.st.Slug) })
	}
	return record(ctx, tx, audit{actor: d.actor, entity: "order", id: d.id, action: "draft_create", to: string(d.state())})
}

// insert writes the order under the store's next number. An unpaid draft is an operation of its own kind: the paid
// transition of this order must still be free for the payment that comes later.
func (d *draft) insert(ctx context.Context, tx *tenancy.Tx, o settlement.NewOrder) (effectIDs []string, err error) {
	op := settlement.Operation{Kind: settlement.AdminDraftCreate, ID: d.id, OrderID: d.id, Deferred: true}
	now := effects.Now()
	if d.paid {
		op.Kind, o.PlacedAt = settlement.OrderPaidTransition, &now
		op.Effects = settlement.PaidOrderEffects(settlement.PaidOrder{OrderID: d.id, CustomerID: o.CustomerID, PaidAt: now, Variant: settlement.Settle})[:1] // licences only
	}
	d.code, err = ordernumber.With(ctx, tx, func(ctx context.Context, tx *tenancy.Tx, code string) error {
		o, op := o, op
		o.Code = code
		op.Mutations = []settlement.Mutation{settlement.InsertOrders{Rows: []settlement.NewOrder{o}}}
		if d.paid {
			err := d.Policies.CheckPlacement(ctx, tx, policy.Manual, policy.Order{ID: d.id, StoreID: tx.StoreID(), Code: code, State: orderstate.Paid, Currency: o.Currency, GrandTotal: o.GrandTotal,
				CustomerID: o.CustomerID, Metadata: json.RawMessage(`{}`)})
			var veto *policy.VetoError
			if errors.As(err, &veto) {
				return fault(http.StatusConflict, veto.Veto.Message)
			}
			if err != nil {
				return err
			}
			by, err := jsonx.Marshal(struct {
				Manual bool   `json:"manual"`
				By     string `json:"by"`
			}{true, d.actor})
			if err != nil {
				return err
			}
			ref := "admin-" + code
			op.Mutations = append(op.Mutations, settlement.InsertPayments{Rows: []settlement.Payment{{OrderID: d.id, Amount: o.GrandTotal, Method: "manual", ProviderRef: &ref, State: gateway.Settled, Metadata: by}}})
		}
		done, err := d.Settlement.Record(ctx, tx, op)
		effectIDs = done.EffectIDs
		return err
	})
	return effectIDs, err
}
