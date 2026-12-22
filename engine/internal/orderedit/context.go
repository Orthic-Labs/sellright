package orderedit

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/text/collate"
	"golang.org/x/text/language"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/money"
	"github.com/Orthic-Labs/sellright/engine/internal/orders"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/shipping"
	"github.com/Orthic-Labs/sellright/engine/internal/stock"
	"github.com/Orthic-Labs/sellright/engine/internal/storedrow"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

type refundOption struct {
	Feasible  bool         `json:"feasible"`
	Reason    string       `json:"reason,omitempty"`
	PaymentID string       `json:"paymentId,omitempty"`
	Payments  []refundable `json:"payments"`
}

type previewPromotion struct {
	Code  *string `json:"code"`
	Type  string  `json:"type"`
	Value int64   `json:"value"`
}

// Preview is what an edit would do. Its acceptance hash is what the commit must repeat.
type Preview struct {
	Code              string              `json:"code"`
	State             string              `json:"state"`
	Currency          string              `json:"currency"`
	Options           PricingOptions      `json:"pricingOptions"`
	Before            totalsView          `json:"before"`
	After             totalsView          `json:"after"`
	Lines             []lineDiff          `json:"lines"`
	Adjustments       []workingAdjustment `json:"adjustments"`
	Shipping          shippingPlan        `json:"shipping"`
	Promotion         *previewPromotion   `json:"promotion"`
	Stock             []stockCheck        `json:"stock"`
	StockOK           bool                `json:"stockOk"`
	Balance           balance             `json:"balance"`
	SettlementOptions []string            `json:"settlementOptions"`
	Refund            *refundOption       `json:"refund"`
	Warnings          []string            `json:"warnings"`
	Address           addressChange       `json:"address"`
	IsPreOrder        bool                `json:"isPreOrder"`
	Recipient         *string             `json:"recipientEmail"`
	CouponCodes       []string            `json:"couponCodes"`
	AcceptanceHash    string              `json:"previewAcceptanceHash"`
}

func (s *Service) Preview(ctx context.Context, storeID, code string, ops []Op, options PricingOptions) (out *Preview, err error) {
	err = s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		p, err := planOrderEdit(ctx, tx, code, ops, options, false)
		if err != nil {
			return err
		}
		due := p.balance.AmountDue
		out = &Preview{Code: p.order.Code, State: p.order.State, Currency: p.order.Currency, Options: p.options, Before: p.before.Totals, After: p.after.Totals, Lines: p.diffs, Adjustments: p.working.Adjustments,
			Shipping: p.shipping, Stock: p.stock, StockOK: !slices.ContainsFunc(p.stock, func(c stockCheck) bool { return !c.OK }), Balance: p.balance, SettlementOptions: allowedSettlements(due), Warnings: []string{},
			Address: p.address, IsPreOrder: p.isPreOrder, Recipient: p.recipient, CouponCodes: []string{}, AcceptanceHash: p.acceptance}
		if p.promotion != nil {
			out.Promotion = &previewPromotion{p.promotion.code, p.promotion.kind, p.promotion.value}
		}
		if due < 0 {
			id, reason := feasible(p.order.State, p.refundable, -due, nil)
			out.Refund = &refundOption{reason == "", reason, id, p.refundable}
		}
		for _, c := range p.working.CouponCodes { // the code of a credit is as good as its money
			if p.credit == nil || jsnum.Lower(c) != jsnum.Lower(p.credit.code) {
				out.CouponCodes = append(out.CouponCodes, c)
			}
		}
		return nil
	})
	return out, err
}

type contextLine struct {
	ID           string `json:"id"`
	SKU          string `json:"sku"`
	Name         string `json:"name"`
	Quantity     int64  `json:"quantity"`
	UnitPrice    int64  `json:"unitPrice"`
	LineTotal    int64  `json:"lineTotal"`
	FulfilledQty int64  `json:"fulfilledQty"`
	RefundedQty  int64  `json:"refundedQty"`
	MinQuantity  int64  `json:"minQuantity"`
}

type contextAdjustment struct {
	ID        string  `json:"id"`
	Label     string  `json:"label"`
	Amount    int64   `json:"amount"`
	Actor     *string `json:"actor"`
	CreatedAt string  `json:"createdAt"`
}

type contextMethod struct {
	Code string `json:"code"`
	Name string `json:"name"`
	Rate int64  `json:"rate"`
}

type contextEdit struct {
	ID          string  `json:"id"`
	Actor       string  `json:"actor"`
	Reason      *string `json:"reason"`
	Balance     int64   `json:"balance"`
	Settlement  outcome `json:"settlement"`
	CreatedAt   string  `json:"createdAt"`
	TotalBefore *int64  `json:"grandTotalBefore"`
	TotalAfter  *int64  `json:"grandTotalAfter"`
	stored      json.RawMessage
	after       json.RawMessage
}

type editableView struct {
	Items         bool    `json:"items"`
	AddressOnly   bool    `json:"addressOnly"`
	Address       bool    `json:"address"`
	BlockedReason *string `json:"blockedReason"`
}

// Editing is what the admin's edit screen starts from.
type Editing struct {
	Code            string              `json:"code"`
	State           string              `json:"state"`
	Currency        string              `json:"currency"`
	CouponCodes     []string            `json:"couponCodes"`
	Options         PricingOptions      `json:"pricingOptions"`
	Editable        editableView        `json:"editable"`
	Pending         *pendingView        `json:"pendingEdit"`
	Lines           []contextLine       `json:"lines"`
	Adjustments     []contextAdjustment `json:"adjustments"`
	Shipping        shippingView        `json:"shipping"`
	Methods         []contextMethod     `json:"shippingMethods"`
	AmountDue       *int64              `json:"amountDue"`
	ShippingAddress *Address            `json:"shippingAddress"`
	BillingAddress  *Address            `json:"billingAddress"`
	HasCustomer     bool                `json:"hasCustomer"`
	Imported        []importedChange    `json:"importedHistory"`
	History         []contextEdit       `json:"history"`
}

func (s *Service) LoadContext(ctx context.Context, storeID, code string) (out *Editing, err error) {
	err = s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		o, err := loadOrder(ctx, tx, "t.code", code, false)
		if err != nil {
			return err
		}
		if o == nil || o.DeletedAt != nil {
			return refuse(http.StatusNotFound, "ORDER_NOT_FOUND", "order not found")
		}
		out = &Editing{Code: o.Code, State: o.State, Currency: o.Currency, Options: PricingOptions{true, true}, Lines: []contextLine{}, Adjustments: []contextAdjustment{}, Methods: []contextMethod{},
			Shipping: shippingView{o.ShippingTotal, o.ShippingOverride, o.ShippingMethodCode}, ShippingAddress: readAddress(o.ShippingAddress), BillingAddress: readAddress(o.BillingAddress), HasCustomer: o.CustomerID != nil}
		if out.Shipping.MethodCode == nil {
			out.Shipping.MethodCode = o.meta.methodCode
		}
		lines, err := loadLines(ctx, tx, o.ID)
		if err != nil {
			return err
		}
		savedOrder(lines, o.PricingSnapshot)
		for _, l := range lines {
			out.Lines = append(out.Lines, contextLine{l.ID, l.VariantSKU, lineLabel(value(l.ProductName), l.VariantName), l.Quantity, l.UnitPrice, l.LineTotal, l.FulfilledQty, l.RefundedQty, l.FulfilledQty + l.CancelledQty})
		}
		adjustments, err := storedrow.Query(ctx, tx, "order_adjustment", "t.order_id = $1 ORDER BY t.created_at, t.id", o.ID)
		if err != nil {
			return err
		}
		if out.Adjustments, err = storedrow.Decode[contextAdjustment](adjustments); err != nil {
			return err
		}
		methods, err := shipping.EnabledMethods(ctx, tx)
		if err != nil {
			return err
		}
		for _, m := range methods {
			rate, err := shipping.Rate(m.Calculator)
			if err != nil {
				return err
			}
			out.Methods = append(out.Methods, contextMethod{m.Code, m.Name, rate})
		}
		if out.CouponCodes, err = orders.CouponCodes(ctx, tx, o.CouponCodes, o.PromotionID); err != nil {
			return err
		}
		if out.History, err = editHistory(ctx, tx, o.ID); err != nil {
			return err
		}
		if out.Imported, err = importedHistory(ctx, tx, o.ID, lines); err != nil {
			return err
		}
		return s.editable(ctx, tx, o, out)
	})
	return out, err
}

func (s *Service) editable(ctx context.Context, tx *tenancy.Tx, o *orderRow, out *Editing) error {
	quarantined := orderstate.ReconciliationRequired(o.Metadata)
	if !quarantined {
		due, err := orderstate.AmountDue(ctx, tx, o.ID, o.GrandTotal)
		if err != nil {
			return err
		}
		out.AmountDue = &due
	}
	unresolved, err := orderstate.HasUnresolvedPayment(ctx, tx, o.ID)
	if err != nil {
		return err
	}
	locked, err := protected(ctx, tx, o, nil)
	if err != nil {
		return err
	}
	pending := slices.IndexFunc(out.History, func(e contextEdit) bool { return orderstate.PendingEditStage(e.stored) })
	if pending >= 0 {
		if out.Pending, err = viewPending(&out.History[pending]); err != nil {
			return err
		}
	}
	planning, address := importedRefusal(&o.meta, true), importedRefusal(&o.meta, false)
	state := orderstate.State(o.State)
	items := !quarantined && (state == orderstate.PendingPayment || state.InPaidLifecycle()) && !locked && planning == nil && pending < 0
	e := &out.Editable
	e.Address = state != orderstate.Cancelled && address == nil && pending < 0
	e.Items, e.AddressOnly = items && !unresolved, !items && e.Address
	blocked := func(why string) { e.BlockedReason = &why }
	switch {
	case quarantined:
		blocked("Imported financial history requires reconciliation before changing money.")
	case pending >= 0:
		blocked("Resolve the prepared order edit before changing its economics.")
	case planning != nil:
		blocked(planning.Error())
	case state == orderstate.Cancelled:
		blocked("This order is cancelled.")
	case unresolved:
		blocked("A payment on this order is unresolved — resolve it before editing items.")
	case locked:
		blocked("This order supports address changes only; its saved pricing must remain intact.")
	case !items:
		blocked("A " + o.State + " order can only have its address edited.")
	}
	return nil
}

func grandTotal(view json.RawMessage) *int64 {
	return decode[int64](members(members(view)["totals"])["grandTotal"])
}

func editHistory(ctx context.Context, tx *tenancy.Tx, orderID string) ([]contextEdit, error) {
	rows, err := tx.Query(ctx, `SELECT e.id::text, e.actor, e.reason, e.balance, coalesce(e.settlement, 'null'), e.created_at, e.before, e.after,
		(SELECT r.state::text FROM refund r WHERE r.store_id = $1 AND e.settlement->>'type' = 'refund_now' AND r.id::text = e.settlement->>'refundId')
		FROM order_edit e WHERE e.order_id = $2 ORDER BY e.created_at DESC LIMIT 25`, tx.StoreID(), orderID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []contextEdit{}
	for rows.Next() {
		var e contextEdit
		var at time.Time
		var before json.RawMessage
		var refund *string
		if err := rows.Scan(&e.ID, &e.Actor, &e.Reason, &e.Balance, &e.stored, &at, &before, &e.after, &refund); err != nil {
			return nil, err
		}
		e.CreatedAt, e.TotalBefore, e.TotalAfter = storedrow.ISO(at), grandTotal(before), grandTotal(e.after)
		if !isNull(e.stored) {
			e.Settlement = readOutcome(e.stored)
			if refund != nil {
				e.Settlement = refundState(e.Settlement, *refund)
			}
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

type pendingProposal struct {
	Version        int                   `json:"version"`
	EditID         string                `json:"editId"`
	OrderID        string                `json:"orderId"`
	AcceptanceHash string                `json:"previewAcceptanceHash"`
	Digest         string                `json:"proposalDigest"`
	Requirement    money.EditRequirement `json:"settlementRequirement"`
}

type proposedOrder struct {
	Totals          totalsView       `json:"totals"`
	Lines           []lineView       `json:"lines"`
	Adjustments     []adjustmentView `json:"adjustments"`
	Shipping        shippingView     `json:"shipping"`
	ShippingAddress *Address         `json:"shippingAddress"`
	BillingAddress  *Address         `json:"billingAddress"`
	IsPreOrder      bool             `json:"isPreOrder"`
}

// pendingView shows a prepared edit by naming what may be shown. The row itself holds the credit's code and the proofs of
// its activation.
type pendingView struct {
	ID         string          `json:"id"`
	Settlement outcome         `json:"settlement"`
	Proposal   pendingProposal `json:"proposal"`
	Proposed   proposedOrder   `json:"proposed"`
}

func viewPending(e *contextEdit) (*pendingView, error) {
	p, err := money.ReadEditProposal(members(e.after)["proposal"])
	if err != nil {
		return nil, err
	}
	out := &pendingView{ID: e.ID, Settlement: outcome{}, Proposal: pendingProposal{p.Version, p.EditID, p.OrderID, p.PreviewAcceptanceHash, p.ProposalDigest, p.Requirement}}
	stored := readOutcome(e.stored)
	for _, k := range []string{"type", "status", "phase", "amount", "paymentId", "refundId", "paymentAttemptId", "refundState", "message", "paymentMethod", "reference"} {
		if v, ok := stored[k]; ok {
			out.Settlement[k] = v
		}
	}
	return out, json.Unmarshal(e.after, &out.Proposed)
}

// VariantOption is a variant that can be added to an order. Available is live; nil when its stock is not tracked.
type VariantOption struct {
	SKU         string `json:"sku"`
	Name        string `json:"name"`
	ProductName string `json:"productName"`
	UnitPrice   int64  `json:"unitPrice"`
	Available   *int64 `json:"available"`
}

var likeSpecial = regexp.MustCompile(`[%_\\]`)

func (s *Service) SearchVariants(ctx context.Context, storeID, q string) (out []VariantOption, err error) {
	out = []VariantOption{}
	err = s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		store, err := loadStore(ctx, tx)
		if err != nil {
			return err
		}
		rule := money.VariantPriceRuleFromConfig(store.config)
		rows, err := tx.Query(ctx, `SELECT v.sku, v.name, p.name, v.price, v.sale_price, v.is_pre_order, v.pre_order_price, s.on_hand, s.incoming, s.allocated
			FROM product_variant v JOIN product p ON p.id = v.product_id LEFT JOIN stock s ON s.variant_id = v.id
			WHERE v.enabled = true AND v.deleted_at IS NULL AND (v.sku ILIKE $1 OR v.name ILIKE $1 OR p.name ILIKE $1) ORDER BY v.sku LIMIT 20`, "%"+likeSpecial.ReplaceAllString(q, `\$0`)+"%")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var o VariantOption
			var v money.VariantPrices
			var onHand, incoming, allocated *int64
			if err := rows.Scan(&o.SKU, &o.Name, &o.ProductName, &v.Price, &v.SalePrice, &v.IsPreOrder, &v.PreOrderPrice, &onHand, &incoming, &allocated); err != nil {
				return err
			}
			o.UnitPrice = money.SelectUnitPrice(v, rule)
			if onHand != nil {
				n := stock.Quantities{OnHand: *onHand, Incoming: *incoming, Allocated: *allocated}.SellableRaw()
				o.Available = &n
			}
			out = append(out, o)
		}
		return rows.Err()
	})
	return out, err
}

type addressField struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

type addressFields struct {
	Fields []addressField `json:"fields"`
}

type importedLineChange struct {
	LineID   *string `json:"lineId"`
	Label    string  `json:"label"`
	Quantity int64   `json:"quantityDelta"`
}

// importedChange is a change the order had at its source. Its times stay text: their zone is not known.
type importedChange struct {
	Kind        string               `json:"kind"`
	ID          string               `json:"id"`
	CreatedAt   *string              `json:"createdAt"`
	UpdatedAt   *string              `json:"updatedAt"`
	CreatedText *string              `json:"sourceCreatedAtText"`
	UpdatedText *string              `json:"sourceUpdatedAtText"`
	PriceChange int64                `json:"priceChange"`
	Note        string               `json:"note"`
	Lines       []importedLineChange `json:"lineChanges"`
	Addresses   struct {
		Shipping *addressFields `json:"shipping"`
		Billing  *addressFields `json:"billing"`
	} `json:"addressChanges"`
	Links struct {
		RefundID  *string `json:"refundId"`
		PaymentID *string `json:"paymentId"`
	} `json:"links"`
	Actionable bool `json:"actionable"`
}

var digits = regexp.MustCompile(`^\d+$`)

func sourceID(raw json.RawMessage) string {
	if s := decode[string](raw); s != nil && digits.MatchString(*s) {
		return *s
	}
	if f := decode[float64](raw); f != nil {
		if n, ok := jsnum.SafeInteger(*f); ok && n >= 0 {
			return strconv.FormatInt(n, 10)
		}
	}
	return ""
}

func importedAddress(text *string) *addressFields {
	if text == nil {
		return nil
	}
	m := members(json.RawMessage(*text))
	if len(m) == 0 {
		return nil
	}
	out := &addressFields{Fields: []addressField{}}
	for _, f := range [][2]string{{"fullName", "Name"}, {"company", "Company"}, {"streetLine1", "Address"}, {"streetLine2", "Address line 2"}, {"city", "City"}, {"province", "Province"}, {"postalCode", "Postal code"},
		{"countryCode", "Country"}, {"phoneNumber", "Phone"}} {
		if v := decode[string](m[f[0]]); v != nil {
			out.Fields = append(out.Fields, addressField{f[1], *v})
		}
	}
	return out
}

func importedHistory(ctx context.Context, tx *tenancy.Tx, orderID string, lines []lineRow) ([]importedChange, error) {
	rows, err := tx.Query(ctx, `SELECT m.id::text, m.source_key, m.source_id, m.source_references, m.source_created_at, m.source_updated_at, m.price_change, m.note, m.shipping_address_change, m.billing_address_change,
		(SELECT r.id::text FROM refund r WHERE r.id = m.refund_id AND r.store_id = $1 AND r.order_id = $2), (SELECT p.id::text FROM payment p WHERE p.id = m.payment_id AND p.store_id = $1 AND p.order_id = $2)
		FROM imported_order_modification m WHERE m.store_id = $1 AND m.order_id = $2 AND m.scope_disposition = 'selected_channel'`, tx.StoreID(), orderID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []importedChange{}
	for rows.Next() {
		c := importedChange{Kind: "imported", Lines: []importedLineChange{}}
		var key, id string
		var references []string
		var shipping, billing *string
		if err := rows.Scan(&c.ID, &key, &id, &references, &c.CreatedText, &c.UpdatedText, &c.PriceChange, &c.Note, &shipping, &billing, &c.Links.RefundID, &c.Links.PaymentID); err != nil {
			return nil, err
		}
		c.Addresses.Shipping, c.Addresses.Billing = importedAddress(shipping), importedAddress(billing)
		for _, text := range references {
			ref := members(json.RawMessage(text))
			quantity := decode[float64](ref["quantity"])
			if value(decode[string](ref["discriminator"])) != "OrderModificationLine" || sourceID(ref["modificationId"]) != id || quantity == nil {
				continue
			}
			n, ok := jsnum.SafeInteger(*quantity)
			if !ok {
				continue
			}
			change := importedLineChange{Label: "Imported order line", Quantity: n}
			if source := sourceID(ref["orderLineId"]); source != "" {
				lineID := money.MigrationID(tx.StoreID(), key, "order-line", source)
				if i := slices.IndexFunc(lines, func(l lineRow) bool { return l.ID == lineID }); i >= 0 {
					change.LineID, change.Label = &lineID, lines[i].VariantName
				}
			}
			c.Lines = append(c.Lines, change)
		}
		out = append(out, c)
	}
	names := collate.New(language.English)
	slices.SortStableFunc(out, func(a, b importedChange) int {
		return cmp.Or(names.CompareString(value(b.CreatedText), value(a.CreatedText)), strings.Compare(a.ID, b.ID))
	})
	return out, rows.Err()
}
