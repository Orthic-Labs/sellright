package fulfilment

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/checkoutrules"
	"github.com/Orthic-Labs/sellright/engine/internal/fulfilment/mail"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/orders"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/refunds"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// shownOrder is the order page. The field order is the source's.
type shownOrder struct {
	AmountDue          *int64                     `json:"amountDue"` // above 0 is owed by the customer, below 0 to them; null while an import's money is unreconciled
	ShippingOverride   bool                       `json:"shippingOverride"`
	ShippingMethodCode *string                    `json:"shippingMethodCode"`
	ShippingMethodName *string                    `json:"shippingMethodName"`
	Adjustments        []shownAdjustment          `json:"adjustments"`
	Code               string                     `json:"code"`
	State              orderstate.State           `json:"state"`
	Status             string                     `json:"status"`
	PaymentStatus      orders.PaymentStatus       `json:"paymentStatus"`
	FulfillmentStatus  orders.FulfillmentStatus   `json:"fulfillmentStatus"`
	IsPreOrder         bool                       `json:"isPreOrder"`
	Currency           string                     `json:"currency"`
	Subtotal           int64                      `json:"subtotal"`
	DiscountTotal      int64                      `json:"discountTotal"`
	ShippingTotal      int64                      `json:"shippingTotal"`
	TaxTotal           int64                      `json:"taxTotal"`
	GrandTotal         int64                      `json:"grandTotal"`
	PlacedAt           *string                    `json:"placedAt"`
	CreatedAt          string                     `json:"createdAt"`
	Attribution        *checkoutrules.Attribution `json:"attribution"` // what the shopper's browser claimed; for display only
	ShippingAddress    json.RawMessage            `json:"shippingAddress"`
	BillingAddress     json.RawMessage            `json:"billingAddress"`
	Customer           *shownCustomer             `json:"customer"`
	Contact            shownContact               `json:"contact"`
	HasPostedCredit    bool                       `json:"hasPostedCredit"`
	HasBackorder       bool                       `json:"hasBackorder"`
	Lines              []shownLine                `json:"lines"`
	Payments           []shownPayment             `json:"payments"`
	Fulfillments       []shownShipment            `json:"fulfillments"`
	Refunds            []shownRefund              `json:"refunds"`
	Locations          []shownLocation            `json:"locations"`
	Events             []shownEvent               `json:"events"`
}

type shownAdjustment struct {
	ID     string `json:"id"`
	Label  string `json:"label"`
	Amount int64  `json:"amount"`
}

type shownCustomer struct {
	ID        string  `json:"id"`
	Email     string  `json:"email"`
	FirstName *string `json:"firstName"`
	LastName  *string `json:"lastName"`
	Phone     *string `json:"phone"`
}

// shownContact is who the order itself names, for a guest's order.
type shownContact struct {
	Name  *string `json:"name"`
	Email *string `json:"email"`
	Phone *string `json:"phone"`
}

// shownLine is a line as it is billed: units an edit removed are out of quantity and cancelledQty.
type shownLine struct {
	Backorder               bool    `json:"backorder"` // as the shopper was told at checkout
	ShipLabel               *string `json:"shipLabel"`
	RefundQuantity          int64   `json:"refundQuantity"`
	RefundUnitPrice         *int64  `json:"refundUnitPrice"`
	RefundCashAmounts       []int64 `json:"refundCashAmounts"`
	RefundAvailableQuantity int64   `json:"refundAvailableQuantity"`
	ID                      string  `json:"id"`
	SKU                     string  `json:"sku"`
	Name                    string  `json:"name"`
	Quantity                int64   `json:"quantity"`
	OrderedQty              int64   `json:"orderedQty"`
	EditRemovedQty          int64   `json:"editRemovedQty"`
	UnitPrice               int64   `json:"unitPrice"`
	LineTotal               int64   `json:"lineTotal"`
	FulfilledQty            int64   `json:"fulfilledQty"`
	CancelledQty            int64   `json:"cancelledQty"`
	RefundedQty             int64   `json:"refundedQty"`
	IsPreOrder              bool    `json:"isPreOrder"` // this and the label are the variant's of today
	ShipDateLabel           *string `json:"shipDateLabel"`
}

type shownPayment struct {
	ID          string  `json:"id"`
	Method      string  `json:"method"`
	Amount      int64   `json:"amount"`
	State       string  `json:"state"`
	ProviderRef *string `json:"providerRef"`
	CreatedAt   string  `json:"createdAt"`
}

type shownShipment struct {
	ID             string     `json:"id"`
	State          string     `json:"state"`
	TrackingCode   *string    `json:"trackingCode"`
	Carrier        *string    `json:"carrier"`
	LocationID     *string    `json:"locationId"`
	NotifyCustomer bool       `json:"notifyCustomer"`
	CreatedAt      string     `json:"createdAt"`
	Lines          []boxedQty `json:"lines"`
}

type boxedQty struct {
	OrderLineID string `json:"orderLineId"`
	Quantity    int64  `json:"quantity"`
}

type shownRefund struct {
	ID             string `json:"id"`
	State          string `json:"state"`
	Amount         int64  `json:"amount"`
	ItemsAmount    *int64 `json:"itemsAmount"`
	ShippingAmount *int64 `json:"shippingAmount"`
	refunds.Work
	Reason    *string       `json:"reason"`
	CreatedAt string        `json:"createdAt"`
	Lines     []refundedQty `json:"lines"`
}

type refundedQty struct {
	OrderLineID string `json:"orderLineId"`
	Quantity    int64  `json:"quantity"`
	Amount      int64  `json:"amount"`
	Restock     bool   `json:"restock"`
}

type shownLocation struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Code      string `json:"code"`
	IsDefault bool   `json:"isDefault"`
}

type shownEvent struct {
	ID        string          `json:"id"`
	Action    string          `json:"action"`
	FromState *string         `json:"fromState"`
	ToState   *string         `json:"toState"`
	Actor     *string         `json:"actor"`
	At        string          `json:"at"`
	Data      json.RawMessage `json:"data,omitempty"` // only of the actions the timeline explains
}

// explained are the actions whose data the timeline shows. Other entries may hold what staff need not see.
func explained(action string) bool {
	return slices.Contains([]string{"note", "edit", "edit_address", "record_payment", "edit_refund", "refund", "fulfill", "tracking_import"}, action)
}

// each scans every row of a query.
func each(ctx context.Context, tx *tenancy.Tx, sql string, args []any, row func(scan func(...any) error) error) error {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := row(rows.Scan); err != nil {
			return err
		}
	}
	return rows.Err()
}

// Show is GET /v1/admin/orders/{code}. An agent does not see the billing address, nor the name and telephone in it.
func (s *Service) Show(w http.ResponseWriter, r *http.Request) error {
	admin, st, err := s.staff(r, read, "")
	if err != nil {
		return err
	}
	var out *shownOrder
	err = s.DB.WithStore(r.Context(), st.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
		out, err = showOrder(ctx, tx, pathValue(r, "code"), admin.Kind == auth.KindAgent)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}

func showOrder(ctx context.Context, tx *tenancy.Tx, code string, agent bool) (*shownOrder, error) {
	o := &shownOrder{Adjustments: []shownAdjustment{}, Lines: []shownLine{}, Payments: []shownPayment{}, Fulfillments: []shownShipment{}, Refunds: []shownRefund{}, Locations: []shownLocation{},
		Events: []shownEvent{}}
	var id, state string
	var customerID, metadata, shipTo, billTo *string
	var snapshot json.RawMessage
	var placed *time.Time
	var created time.Time
	err := tx.QueryRow(ctx, `SELECT id::text, code, state::text, status, is_pre_order, currency, subtotal, discount_total, shipping_total, tax_total, grand_total, placed_at, created_at, customer_id::text,
		shipping_override, shipping_method_code, shipping_method_name, metadata::text, shipping_address::text, billing_address::text, pricing_snapshot FROM "order"
		WHERE code = $1 AND store_id = $2 LIMIT 1`, code, tx.StoreID()).
		Scan(&id, &o.Code, &state, &o.Status, &o.IsPreOrder, &o.Currency, &o.Subtotal, &o.DiscountTotal, &o.ShippingTotal, &o.TaxTotal, &o.GrandTotal, &placed, &created, &customerID,
			&o.ShippingOverride, &o.ShippingMethodCode, &o.ShippingMethodName, &metadata, &shipTo, &billTo, &snapshot)
	if tenancy.NoRows(err) {
		return nil, fault(http.StatusNotFound, "order not found")
	}
	if err != nil {
		return nil, err
	}
	if o.State, err = orderstate.Parse(state); err != nil {
		return nil, err
	}
	o.PlacedAt, o.CreatedAt = isoOrNil(placed), iso(created)
	if agent {
		billTo = nil
	}
	if o.ShippingAddress, err = jsval.Canonical(shipTo); err != nil {
		return nil, err
	}
	if o.BillingAddress, err = jsval.Canonical(billTo); err != nil {
		return nil, err
	}
	facts := jsval.Parse(json.RawMessage(text(metadata)))
	o.Attribution = checkoutrules.OrderAttribution(facts)
	ship, bill := jsval.Parse(o.ShippingAddress), jsval.Parse(o.BillingAddress)
	o.Contact = shownContact{Name: firstText(jsval.Get(ship, "fullName"), jsval.Get(bill, "fullName")), Email: firstText(jsval.Get(facts, "contact", "email")),
		Phone: firstText(jsval.Get(ship, "phone"), jsval.Get(bill, "phone"))}
	if customerID != nil {
		var c shownCustomer
		err := tx.QueryRow(ctx, "SELECT id::text, email, first_name, last_name, phone FROM customer WHERE id = $1 AND store_id = $2", *customerID, tx.StoreID()).
			Scan(&c.ID, &c.Email, &c.FirstName, &c.LastName, &c.Phone)
		if err == nil {
			o.Customer = &c
		} else if !tenancy.NoRows(err) {
			return nil, err
		}
	}

	of := []any{id, tx.StoreID()}
	var credits int
	if err := tx.QueryRow(ctx, "SELECT count(*) FROM account_credit_transaction WHERE order_id = $1 AND store_id = $2 AND kind = 'REDEEM' AND status = 'POSTED'", of...).Scan(&credits); err != nil {
		return nil, err
	}
	o.HasPostedCredit = credits == 1
	if err := showLines(ctx, tx, o, id, snapshot, credits > 0); err != nil {
		return nil, err
	}
	var paid []string
	if err := each(ctx, tx, "SELECT id::text, method, amount, state::text, provider_ref, created_at FROM payment WHERE order_id = $1 AND store_id = $2 ORDER BY created_at DESC", of, func(scan func(...any) error) error {
		var p shownPayment
		var at time.Time
		err := scan(&p.ID, &p.Method, &p.Amount, &p.State, &p.ProviderRef, &at)
		paid = append(paid, p.State)
		p.State, p.CreatedAt = orders.WirePaymentState(p.State), iso(at)
		o.Payments = append(o.Payments, p)
		return err
	}); err != nil {
		return nil, err
	}
	if err := showShipments(ctx, tx, o, of); err != nil {
		return nil, err
	}
	if err := showRefunds(ctx, tx, o, of); err != nil {
		return nil, err
	}
	place := map[string]int{} // boxes and refunds list their lines as the order does
	for i, l := range o.Lines {
		place[l.ID] = i
	}
	for _, f := range o.Fulfillments {
		slices.SortStableFunc(f.Lines, func(a, b boxedQty) int { return place[a.OrderLineID] - place[b.OrderLineID] })
	}
	for _, r := range o.Refunds {
		slices.SortStableFunc(r.Lines, func(a, b refundedQty) int { return place[a.OrderLineID] - place[b.OrderLineID] })
	}
	if err := each(ctx, tx, "SELECT id::text, label, amount FROM order_adjustment WHERE order_id = $1 AND store_id = $2 ORDER BY created_at, id", of, func(scan func(...any) error) error {
		var a shownAdjustment
		err := scan(&a.ID, &a.Label, &a.Amount)
		o.Adjustments = append(o.Adjustments, a)
		return err
	}); err != nil {
		return nil, err
	}
	// Where a part of the order can be shipped from.
	if err := each(ctx, tx, "SELECT id::text, name, code, is_default FROM location WHERE store_id = $1 AND enabled ORDER BY is_default DESC", []any{tx.StoreID()}, func(scan func(...any) error) error {
		var l shownLocation
		err := scan(&l.ID, &l.Name, &l.Code, &l.IsDefault)
		o.Locations = append(o.Locations, l)
		return err
	}); err != nil {
		return nil, err
	}
	if err := each(ctx, tx, `SELECT id::text, action, from_state, to_state, actor, at, data::text FROM audit_log WHERE entity = 'order' AND entity_id = $1 AND store_id = $2
		ORDER BY at DESC LIMIT 50`, of, func(scan func(...any) error) error {
		var e shownEvent
		var at time.Time
		var data *string
		if err := scan(&e.ID, &e.Action, &e.FromState, &e.ToState, &e.Actor, &at, &data); err != nil {
			return err
		}
		e.At = iso(at)
		if explained(e.Action) {
			if e.Data, err = jsval.Canonical(data); err != nil {
				return err
			}
		}
		o.Events = append(o.Events, e)
		return nil
	}); err != nil {
		return nil, err
	}

	if !orderstate.ReconciliationRequired(json.RawMessage(text(metadata))) {
		due, err := orderstate.AmountDue(ctx, tx, id, o.GrandTotal)
		if err != nil {
			return nil, err
		}
		o.AmountDue = &due
	}
	if o.PaymentStatus, err = orders.DerivePaymentStatus(o.State, paid, o.AmountDue); err != nil {
		return nil, err
	}
	var counts []orders.LineCount
	for _, l := range o.Lines {
		counts = append(counts, orders.LineCount{Quantity: l.Quantity, Fulfilled: l.FulfilledQty, Cancelled: l.CancelledQty})
	}
	var sent []string
	for _, f := range o.Fulfillments {
		sent = append(sent, f.State)
	}
	o.FulfillmentStatus = orders.DeriveFulfillmentStatus(counts, sent)
	return o, nil
}

// firstText is the first value that is a text and says something, trimmed.
func firstText(values ...any) *string {
	for _, v := range values {
		if s, ok := v.(string); ok {
			if s = jsnum.Trim(s); s != "" {
				return &s
			}
		}
	}
	return nil
}

func showLines(ctx context.Context, tx *tenancy.Tx, o *shownOrder, id string, snapshot json.RawMessage, credited bool) error {
	if err := each(ctx, tx, `SELECT l.id::text, l.variant_sku, l.variant_name, l.product_name, l.quantity, l.edit_removed_qty, l.unit_price, l.line_total, l.fulfilled_qty, l.cancelled_qty - l.edit_removed_qty,
		l.refunded_qty, l.metadata, coalesce(v.is_pre_order, false), v.metafields FROM order_line l LEFT JOIN product_variant v ON v.id = l.variant_id AND v.store_id = l.store_id
		WHERE l.order_id = $1 AND l.store_id = $2`, []any{id, tx.StoreID()}, func(scan func(...any) error) error {
		var l shownLine
		var variant string
		var product *string
		var metadata, metafields json.RawMessage
		if err := scan(&l.ID, &l.SKU, &variant, &product, &l.OrderedQty, &l.EditRemovedQty, &l.UnitPrice, &l.LineTotal, &l.FulfilledQty, &l.CancelledQty, &l.RefundedQty, &metadata, &l.IsPreOrder, &metafields); err != nil {
			return err
		}
		l.Quantity, l.Name = l.OrderedQty-l.EditRemovedQty, mail.LineLabel(product, variant)
		told := jsval.Parse(metadata)
		if l.Backorder = jsval.Get(told, "backorder") == true; l.Backorder {
			o.HasBackorder = true
			if label, _ := jsval.Get(told, "shipLabel").(string); jsnum.Trim(label) != "" {
				l.ShipLabel = &label
			}
		}
		if label, _ := jsval.Get(jsval.Parse(metafields), "shipDateLabel").(string); label != "" {
			l.ShipDateLabel = &label
		}
		o.Lines = append(o.Lines, l)
		return nil
	}); err != nil {
		return err
	}
	orders.InSavedOrder(o.Lines, func(l shownLine) string { return l.ID }, snapshot)
	quotes, err := refunds.Quotes(ctx, tx, id, o.Currency, snapshot, credited)
	if err != nil {
		return err
	}
	for i := range o.Lines {
		l := &o.Lines[i]
		q := quotes[l.ID]
		l.RefundQuantity, l.RefundUnitPrice, l.RefundCashAmounts, l.RefundAvailableQuantity = q.Sold, q.UnitPrice, q.Amounts, q.Available
	}
	return nil
}

func showShipments(ctx context.Context, tx *tenancy.Tx, o *shownOrder, of []any) error {
	at := map[string]int{}
	if err := each(ctx, tx, `SELECT id::text, state::text, tracking_code, carrier, location_id::text, notify_customer, created_at FROM fulfillment WHERE order_id = $1 AND store_id = $2
		ORDER BY created_at DESC`, of, func(scan func(...any) error) error {
		f := shownShipment{Lines: []boxedQty{}}
		var created time.Time
		err := scan(&f.ID, &f.State, &f.TrackingCode, &f.Carrier, &f.LocationID, &f.NotifyCustomer, &created)
		f.CreatedAt, at[f.ID] = iso(created), len(o.Fulfillments)
		o.Fulfillments = append(o.Fulfillments, f)
		return err
	}); err != nil {
		return err
	}
	return each(ctx, tx, `SELECT fulfillment_id::text, order_line_id::text, quantity FROM fulfillment_line WHERE store_id = $2 AND fulfillment_id IN (SELECT id FROM fulfillment WHERE order_id = $1 AND store_id = $2)`, of, func(scan func(...any) error) error {
		var id string
		var l boxedQty
		err := scan(&id, &l.OrderLineID, &l.Quantity)
		if i, ok := at[id]; ok {
			o.Fulfillments[i].Lines = append(o.Fulfillments[i].Lines, l)
		}
		return err
	})
}

func showRefunds(ctx context.Context, tx *tenancy.Tx, o *shownOrder, of []any) error {
	at := map[string]int{}
	if err := each(ctx, tx, `SELECT id::text, state::text, amount, items_amount, shipping_amount, reason, created_at, metadata FROM refund WHERE order_id = $1 AND store_id = $2
		ORDER BY created_at DESC`, of, func(scan func(...any) error) error {
		r := shownRefund{Lines: []refundedQty{}}
		var created time.Time
		var metadata json.RawMessage
		err := scan(&r.ID, &r.State, &r.Amount, &r.ItemsAmount, &r.ShippingAmount, &r.Reason, &created, &metadata)
		r.Work, r.CreatedAt, at[r.ID] = refunds.WorkOf(metadata), iso(created), len(o.Refunds)
		o.Refunds = append(o.Refunds, r)
		return err
	}); err != nil {
		return err
	}
	return each(ctx, tx, `SELECT refund_id::text, order_line_id::text, quantity, amount, restock FROM refund_line WHERE store_id = $2 AND refund_id IN (SELECT id FROM refund WHERE order_id = $1 AND store_id = $2)`, of, func(scan func(...any) error) error {
		var id string
		var l refundedQty
		err := scan(&id, &l.OrderLineID, &l.Quantity, &l.Amount, &l.Restock)
		if i, ok := at[id]; ok {
			o.Refunds[i].Lines = append(o.Refunds[i].Lines, l)
		}
		return err
	})
}
