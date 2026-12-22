package checkout

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"strconv"

	"github.com/Orthic-Labs/sellright/engine/internal/checkoutrules"
	"github.com/Orthic-Labs/sellright/engine/internal/events"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/money"
	"github.com/Orthic-Labs/sellright/engine/internal/ordernumber"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/policy"
	"github.com/Orthic-Labs/sellright/engine/internal/settlement"
	"github.com/Orthic-Labs/sellright/engine/internal/shipping"
	"github.com/Orthic-Labs/sellright/engine/internal/stock"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

func lineKey(i int, sku string) string { return strconv.Itoa(i) + ":" + sku }

// published is false only for a store its owner has not opened yet. Its orders are demonstrations.
func published(config json.RawMessage) bool {
	var c struct {
		Published any `json:"published"`
	}
	return json.Unmarshal(config, &c) != nil || c.Published != false
}

func document(v *address) (*string, error) {
	if v == nil {
		return nil, nil
	}
	b, err := jsonx.Marshal(v)
	s := string(b)
	return &s, err
}

func nullable(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// promotionID is the promotion the order names for readers that know only one: the credit it pays with, else the first
// that applied. A policy's own discount is not a promotion of the store.
func (a *attempt) promotionID(replaced bool) *string {
	switch {
	case a.totals.SelectedCredit != nil:
		return &a.totals.SelectedCredit.PromotionID
	case !replaced && len(a.totals.Applied) > 0:
		return &a.totals.Applied[0].PromotionID
	}
	return nil
}

// insertOrder writes the order under the store's next number, and its lines.
func (a *attempt) insertOrder(ctx context.Context) error {
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return err
	}
	// Whoever holds this token may read the order. Order codes can be guessed; it cannot.
	a.receiptToken = base64.RawURLEncoding.EncodeToString(secret[:])
	var err error
	if a.metadata, err = jsonx.Marshal(orderMetadata{LinkedVia: a.linkedVia, Contact: contact{a.contactEmail()}, TaxInclusive: a.st.TaxInclusive, Fingerprint: a.fingerprint,
		LegalReceipt: a.receipt, Loyalty: a.loyaltyTerms(), Attribution: checkoutrules.NormalizeAttribution(a.attribution),
		AdvertMatches: checkoutrules.AdMatchFor(a.tracking, a.ip, a.userAgent)}); err != nil {
		return err
	}
	shipTo, err := document(a.shipTo)
	if err != nil {
		return err
	}
	billTo, err := document(a.billTo)
	if err != nil {
		return err
	}
	codes, err := money.CanonicalCouponCodes(a.coupons(a.row))
	if err != nil {
		return err
	}
	var methodCode, methodName *string
	if a.method != nil {
		methodCode, methodName = &a.method.Code, &a.method.Name
	}
	preOrder := slices.ContainsFunc(a.lines, func(l line) bool { return l.IsPreOrder })
	t := a.totals
	if a.code, err = ordernumber.With(ctx, a.tx, func(ctx context.Context, sp *tenancy.Tx, code string) error {
		_, err := sp.Exec(ctx, `INSERT INTO "order" (id, store_id, code, customer_id, state, currency, idempotency_key, promotion_id, coupon_codes, receipt_token, shipping_method_code,
			shipping_method_name, subtotal, discount_total, shipping_total, tax_total, grand_total, is_pre_order, is_demo, shipping_address, billing_address, metadata)
			VALUES ($1, $2, $3, $4, 'PendingPayment', $5, $6, $7, $8::text[], $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19::text::jsonb, $20::text::jsonb, $21::text::jsonb)`,
			a.orderID, sp.StoreID(), code, a.customerID, a.st.Currency, nullable(a.key), a.promoted, codes, a.receiptToken, methodCode, methodName,
			t.Subtotal, t.DiscountTotal, t.ShippingTotal, t.TaxTotal, t.GrandTotal, preOrder, !published(a.st.Config), shipTo, billTo, string(a.metadata))
		return err
	}); err != nil {
		return err
	}
	n := len(a.lines)
	ids, variants, skus, names, notes := make([]string, n), make([]string, n), make([]string, n), make([]string, n), make([]*string, n)
	quantities, prices, subtotals, discounts, totals := make([]int64, n), make([]int64, n), make([]int64, n), make([]int64, n), make([]int64, n)
	for i, l := range a.lines {
		ids[i], variants[i], skus[i], names[i], quantities[i], prices[i] = l.id, l.ID, l.SKU, l.name, l.quantity, l.unitPrice
		subtotals[i], discounts[i], totals[i] = t.Lines[i].LineSubtotal, t.Lines[i].LineDiscount, t.Lines[i].LineTotal
		if l.backorder { // what the shopper was told, kept when the variant's own label changes
			var label *string
			if l.backorderLabel != nil {
				label = nullable(stock.NormalizeBackorderLabel(*l.backorderLabel))
			}
			b, err := jsonx.Marshal(map[string]any{"backorder": true, "shipLabel": label})
			if err != nil {
				return err
			}
			note := string(b)
			notes[i] = &note
		}
	}
	_, err = a.tx.Exec(ctx, `INSERT INTO order_line (id, store_id, order_id, variant_id, variant_sku, variant_name, quantity, unit_price, line_subtotal, line_discount, line_tax, line_total, metadata)
		SELECT l.id, $1::uuid, $2::uuid, l.variant, l.sku, l.name, l.quantity, l.price, l.subtotal, l.discount, 0, l.total, l.note::jsonb
		  FROM unnest($3::text[]::uuid[], $4::text[]::uuid[], $5::text[], $6::text[], $7::int[], $8::int[], $9::int[], $10::int[], $11::int[], $12::text[])
		       WITH ORDINALITY AS l(id, variant, sku, name, quantity, price, subtotal, discount, total, note, n) ORDER BY l.n`,
		a.tx.StoreID(), a.orderID, ids, variants, skus, names, quantities, prices, subtotals, discounts, totals, notes)
	return err
}

func (a *attempt) updateLines(ctx context.Context, set string, values func(money.LineTotals) []any) error {
	for i, l := range a.totals.Lines {
		if _, err := a.tx.Exec(ctx, "UPDATE order_line SET "+set+" WHERE id = $1", append([]any{a.lines[i].id}, values(l)...)...); err != nil {
			return err
		}
	}
	return nil
}

// applyPolicies asks the policies about the order just written and applies what they contribute. replaced is true when
// one of them put its own discount in the place of every promotion.
func (a *attempt) applyPolicies(ctx context.Context) (replaced bool, err error) {
	out, err := a.Policies.OnCheckoutOrder(ctx, a.tx, policy.CheckoutOrderInput{Order: a.policyOrder(a.totals.GrandTotal), Lines: a.policyLines(),
		Customer: asPolicyCustomer(a.session), Intent: a.intent(), Held: a.held}, a.ext)
	if err != nil {
		return false, err
	}
	patch := map[string]any{}
	for k, v := range out.Metadata {
		patch[k] = v
	}
	if out.ReplacePromotion != nil {
		replaced = true
		if err := a.replacePromotion(ctx, *out.ReplacePromotion); err != nil {
			return replaced, err
		}
		if terms := a.loyaltyTerms(); terms != nil {
			patch["loyalty"] = terms
		}
	} else if a.shippingRefused {
		return false, &shipping.UnavailableError{Reason: "not_eligible"}
	} else if a.pointsRefused != "" {
		return false, noPoints(a.pointsRefused)
	}
	if len(out.Adjustments) > 0 {
		adjustments := make([]money.Adjustment, len(out.Adjustments))
		labels, amounts, actors := make([]string, len(adjustments)), make([]int64, len(adjustments)), make([]string, len(adjustments))
		for i, x := range out.Adjustments {
			adjustments[i] = money.Adjustment{Label: &x.Label, Amount: x.Amount}
			labels[i], amounts[i], actors[i] = x.Label, x.Amount, "policy:"+x.PolicyID
		}
		a.input.Adjustments = &adjustments
		if a.totals, err = money.CalculatePromotionStack(a.input); err != nil {
			return replaced, err
		}
		if _, err := a.tx.Exec(ctx, `INSERT INTO order_adjustment (store_id, order_id, label, amount, actor)
			SELECT $1::uuid, $2::uuid, x.label, x.amount, x.actor FROM unnest($3::text[], $4::int[], $5::text[]) WITH ORDINALITY AS x(label, amount, actor, n) ORDER BY x.n`,
			a.tx.StoreID(), a.orderID, labels, amounts, actors); err != nil {
			return replaced, err
		}
	}
	if !replaced && len(out.Adjustments) == 0 && len(patch) == 0 {
		return replaced, nil
	}
	text, err := jsonx.Marshal(patch)
	if err != nil {
		return replaced, err
	}
	t := a.totals
	if replaced {
		return replaced, a.tx.QueryRow(ctx, `UPDATE "order" SET grand_total = $2, metadata = metadata || $3::text::jsonb, discount_total = $4, shipping_total = $5, tax_total = $6, promotion_id = NULL
			WHERE id = $1 RETURNING metadata`, a.orderID, t.GrandTotal, string(text), t.DiscountTotal, t.ShippingTotal, t.TaxTotal).Scan(&a.metadata)
	}
	return replaced, a.tx.QueryRow(ctx, `UPDATE "order" SET grand_total = $2, metadata = metadata || $3::text::jsonb WHERE id = $1 RETURNING metadata`,
		a.orderID, t.GrandTotal, string(text)).Scan(&a.metadata)
}

// replacePromotion prices the order with a policy's fixed discount and no promotion. Whatever depends on the discount
// is decided again, in either direction: shipping eligibility and the points it takes.
func (a *attempt) replacePromotion(ctx context.Context, discount int64) error {
	a.input.Promotions = []money.ResolvedPromotion{{ID: "policy-replacement", Kind: "fixed", Scope: "order", Value: float64(discount), Conditions: json.RawMessage("null")}}
	bare := a.input
	bare.Shipping, bare.PointsDiscount = 0, 0
	merchandise, err := money.CalculatePromotionStack(bare)
	if err != nil {
		return err
	}
	if a.method != nil {
		_, _, afterDiscount, err := methodTax(a.method.Calculator)
		if err != nil {
			return err
		}
		if a.shippingRefused || afterDiscount {
			if ok, err := a.eligible(merchandise); err != nil {
				return err
			} else if !ok {
				return &shipping.UnavailableError{Reason: "not_eligible"}
			}
		}
	}
	if a.redeem != nil || a.pointsRefused != "" {
		plan := money.PlanRedemption(a.program, a.redeemPoints, a.points, merchandise.Subtotal-merchandise.DiscountTotal)
		if !plan.OK {
			return noPoints(plan.Reason)
		}
		a.redeem = &plan
	}
	stack := a.stack // which credits the shopper asked for does not change
	if err := a.reprice(); err != nil {
		return err
	}
	a.stack = stack
	return a.updateLines(ctx, "line_discount = $2, line_total = $3", func(l money.LineTotals) []any { return []any{l.LineDiscount, l.LineTotal} })
}

// finishPrice holds the credit, checks the price the shopper accepted and stores the order's final amounts with their
// proof. Then it counts the promotions and spends the points.
func (a *attempt) finishPrice(ctx context.Context, replaced bool) error {
	if err := a.holdCredit(ctx, replaced); err != nil {
		return err
	}
	asked := slices.ContainsFunc(a.stack.ResolvedPromotions, func(p money.ResolvedPromotion) bool { return p.Kind == creditKind }) ||
		slices.ContainsFunc(a.totals.Coupons, func(c money.CouponStatus) bool { return c.Kind == creditKind })
	if asked && a.acceptedQuoteHash == nil || a.acceptedQuoteHash != nil && *a.acceptedQuoteHash != a.totals.QuoteHash {
		return a.quoteChanged(a.totals)
	}
	ids := map[string]string{}
	for i, l := range a.lines {
		ids[lineKey(i, l.SKU)] = l.id
	}
	snapshot, err := money.BuildOrderPricingSnapshot(a.input, a.totals, ids)
	if err != nil {
		return err
	}
	t := a.totals
	if _, err := a.tx.Exec(ctx, `UPDATE "order" SET pricing_snapshot = $2::text::jsonb, coupon_codes = $3::text[], promotion_id = $4, subtotal = $5, discount_total = $6, shipping_total = $7,
		tax_total = $8, grand_total = $9 WHERE id = $1`, a.orderID, string(snapshot.JSON), a.input.CouponCodes, a.promotionID(replaced), t.Subtotal, t.DiscountTotal, t.ShippingTotal,
		t.TaxTotal, t.GrandTotal); err != nil {
		return err
	}
	if err := a.updateLines(ctx, "line_subtotal = $2, line_discount = $3, line_total = $4", func(l money.LineTotals) []any {
		return []any{l.LineSubtotal, l.LineDiscount, l.LineTotal}
	}); err != nil {
		return err
	}
	if !replaced {
		if err := a.countPromotions(ctx); err != nil {
			return err
		}
	}
	if a.redeem != nil {
		return a.Loyalty.ReserveRedemption(ctx, a.tx, a.session.ID, a.orderID, a.redeem.Points, a.redeem.DiscountCents)
	}
	return nil
}

func (a *attempt) countPromotions(ctx context.Context) error {
	seen := map[string]bool{}
	for _, p := range a.totals.Applied {
		if seen[p.PromotionID] {
			continue
		}
		seen[p.PromotionID] = true
		n, err := a.tx.Exec(ctx, "INSERT INTO promotion_usage (store_id, promotion_id, customer_id, order_id) VALUES ($1, $2, $3, $4) ON CONFLICT DO NOTHING",
			a.tx.StoreID(), p.PromotionID, a.customerID, a.orderID)
		if err != nil {
			return err
		}
		if n > 0 {
			if _, err := a.tx.Exec(ctx, "UPDATE promotion SET used_count = used_count + 1 WHERE id = $1", p.PromotionID); err != nil {
				return err
			}
		}
	}
	return nil
}

func (a *attempt) policyOrder(grandTotal int64) policy.Order {
	return policy.Order{ID: a.orderID, StoreID: a.st.ID, Code: a.code, State: orderstate.PendingPayment, Currency: a.st.Currency, GrandTotal: grandTotal, CustomerID: a.customerID, Metadata: a.metadata}
}

// settle retires the cart, announces the order and pays it when it needs no gateway: it is free, or a gift card covers
// all of it.
func (a *attempt) settle(ctx context.Context) (paid bool, giftCard int64, err error) {
	if a.row != nil {
		n, err := a.tx.Exec(ctx, `UPDATE cart SET status = 'converted', converted_order_id = $2, revision = revision + 1, updated_at = $3
			WHERE id = $1 AND status IN ('active', 'abandoned') AND converted_order_id IS NULL`, a.row.ID, a.orderID, nowMS())
		if err != nil {
			return false, 0, err
		}
		if n == 0 { // cannot happen under the cart's lock; an order without its cart must not survive
			return false, 0, errors.New("cart conversion raced — cart was already converted")
		}
		if err := events.Emit(ctx, a.tx, "cart.converted", struct {
			Token   string `json:"token"`
			OrderID string `json:"orderId"`
			Code    string `json:"code"`
		}{a.row.Token, a.orderID, a.code}); err != nil {
			return false, 0, err
		}
	}
	due := a.totals.GrandTotal
	if err := events.Emit(ctx, a.tx, "order.created", struct {
		Code       string `json:"code"`
		GrandTotal int64  `json:"grandTotal"`
		Currency   string `json:"currency"`
	}{a.code, due, a.st.Currency}); err != nil {
		return false, 0, err
	}
	if due == 0 { // no money moves, so no payment row either
		if err := a.Policies.CheckPlacement(ctx, a.tx, policy.ZeroTotal, a.policyOrder(due)); err != nil {
			return false, 0, err
		}
		return true, 0, a.pay(ctx)
	}
	if a.giftCardCode == nil || *a.giftCardCode == "" {
		return false, 0, nil
	}
	var id string
	var card money.GiftCard
	err = a.tx.QueryRow(ctx, "SELECT id::text, balance, enabled, expires_at FROM gift_card WHERE code = $1 LIMIT 1 FOR UPDATE", *a.giftCardCode).Scan(&id, &card.Balance, &card.Enabled, &card.ExpiresAt)
	if tenancy.NoRows(err) {
		return false, 0, nil
	}
	if err != nil {
		return false, 0, err
	}
	use := money.ApplyGiftCard(card, due, nowMS())
	if !use.Applicable {
		return false, 0, nil
	}
	if use.RemainingDue > 0 {
		return false, 0, errors.New("a gift card must cover the whole order")
	}
	if err := a.Policies.CheckPlacement(ctx, a.tx, policy.GiftCard, a.policyOrder(due)); err != nil {
		return false, 0, err
	}
	if err := a.pay(ctx, settlement.InsertPayments{Rows: []settlement.Payment{{ID: newUUID(), OrderID: a.orderID, Amount: use.Applied, Method: "gift_card", State: gateway.Settled}}}); err != nil {
		return false, 0, err
	}
	if _, err := a.tx.Exec(ctx, "UPDATE gift_card SET balance = $2, updated_at = $3 WHERE id = $1", id, use.NewBalance, nowMS()); err != nil {
		return false, 0, err
	}
	_, err = a.tx.Exec(ctx, "INSERT INTO gift_card_transaction (store_id, gift_card_id, order_id, amount) VALUES ($1, $2, $3, $4)", a.tx.StoreID(), id, a.orderID, -use.Applied)
	return true, use.Applied, err
}

// pay moves the order to Paid, with the payment that covers it, and runs what that causes in this transaction: a mail
// or a licence never outlives an order that rolls back.
func (a *attempt) pay(ctx context.Context, tender ...settlement.Mutation) error {
	at := nowMS()
	var items int64
	for _, l := range a.lines {
		items += l.quantity
	}
	_, err := a.Settlement.Record(ctx, a.tx, settlement.Operation{Kind: settlement.OrderPaidTransition, ID: a.orderID, OrderID: a.orderID,
		Mutations: append(tender, settlement.PayOrder{OrderID: a.orderID, PlacedAt: at, UpdatedAt: &at}),
		Effects:   settlement.PaidOrderEffects(settlement.PaidOrder{OrderID: a.orderID, CustomerID: a.customerID, PaidAt: at, Variant: settlement.Checkout, GuestEmail: a.email, ItemCount: items})})
	return err
}
