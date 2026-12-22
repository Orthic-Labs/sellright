package orderedit

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/loyalty"
	"github.com/Orthic-Labs/sellright/engine/internal/money"
	"github.com/Orthic-Labs/sellright/engine/internal/stock"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// change is an edit ready to be written to the order. Both a plain edit and the activation of a prepared one end here.
type change struct {
	order       *orderRow
	working     *workingOrder
	perLine     []money.ProjectedLine
	lineIDs     map[string]string // by key
	variants    map[string]*Variant
	backorder   []string // variants whose added units wait for incoming stock
	applied     []string // promotions
	promotionID *string
	totals      money.MoneyTotals
	pricing     json.RawMessage
	shipping    shippingPlan
	isPreOrder  bool
	receipt     *string
	actor       string
	rewriteAll  bool // also the lines the edit leaves as they are
}

func (s *Service) releaseStock(ctx context.Context, tx *tenancy.Tx, deltas []stockDelta) (released bool, err error) {
	// Every row of the edit in the shared order before the first change, those it will reserve included.
	ids := make([]string, len(deltas))
	for i, d := range deltas {
		ids[i] = d.variantID
	}
	if _, err := locks.StockRowsInOrder(ctx, tx, ids); err != nil {
		return false, err
	}
	for _, d := range deltas {
		if d.units < 0 {
			if _, err := tx.Exec(ctx, "UPDATE stock SET allocated = greatest(allocated - $3::int, 0) WHERE store_id = $1 AND variant_id = $2", tx.StoreID(), d.variantID, -d.units); err != nil {
				return false, err
			}
			released = true
		}
	}
	return released, nil
}

// reserveStock takes what the edit adds, by the live availability alone.
func reserveStock(ctx context.Context, tx *tenancy.Tx, deltas []stockDelta, variants map[string]*Variant, message string) (backorder []string, changed bool, err error) {
	var items []stock.Item
	var ids []string
	bySKU := map[string]*stock.Variant{}
	for _, d := range deltas {
		if v := variants[d.variantID]; d.units > 0 {
			items, ids = append(items, stock.Item{SKU: v.SKU, Quantity: d.units}), append(ids, v.ID)
			bySKU[v.SKU] = &stock.Variant{ID: v.ID, SKU: v.SKU, Enabled: v.Enabled, IsPreOrder: v.IsPreOrder, FulfillmentType: &v.FulfillmentType}
		}
	}
	if len(items) == 0 {
		return nil, false, nil
	}
	r, err := stock.Reserve(ctx, tx, items, bySKU)
	if e := new(stock.UnavailableError); errors.As(err, &e) {
		return nil, false, conflict("OUT_OF_STOCK", message, "skus", e.SKUs)
	}
	if err != nil {
		return nil, false, err
	}
	for i, waits := range r.Backorder {
		if waits {
			backorder = append(backorder, ids[i])
		}
	}
	return backorder, r.Changed, nil
}

// backorderMetadata records on the line when it ships, as the shopper is told. Taking units away never clears it.
func backorderMetadata(current json.RawMessage, label *string) (string, error) {
	base := map[string]json.RawMessage{}
	if m := members(current); m != nil {
		base = m
	}
	ships := base["shipLabel"]
	if string(base["backorder"]) != "true" || decode[string](ships) == nil {
		ships = json.RawMessage("null")
	}
	if l := stock.NormalizeBackorderLabel(value(label)); l != "" {
		var err error
		if ships, err = jsonx.Marshal(l); err != nil {
			return "", err
		}
	}
	base["backorder"], base["shipLabel"] = json.RawMessage("true"), ships
	b, err := jsonx.Marshal(base)
	return string(b), err
}

func jsonText(raw json.RawMessage) *string {
	if isNull(raw) {
		return nil
	}
	s := string(raw)
	return &s
}

func (c *change) write(ctx context.Context, tx *tenancy.Tx) error {
	stored, err := loadLines(ctx, tx, c.order.ID)
	if err != nil {
		return err
	}
	for i, l := range c.working.Lines {
		if err := c.writeLine(ctx, tx, l, c.perLine[i], stored); err != nil {
			return err
		}
	}
	if err := c.writeAdjustments(ctx, tx); err != nil {
		return err
	}
	if err := c.writePromotions(ctx, tx); err != nil {
		return err
	}
	return c.writeOrder(ctx, tx)
}

func (c *change) writeLine(ctx context.Context, tx *tenancy.Tx, l *workingLine, p money.ProjectedLine, stored []lineRow) error {
	id := c.lineIDs[l.Key]
	var metadata *string
	waits := l.VariantID != nil && slices.Contains(c.backorder, *l.VariantID)
	label := func(current json.RawMessage) error {
		text, err := backorderMetadata(current, c.variants[*l.VariantID].BackorderLabel)
		metadata = &text
		return err
	}
	if l.ID == nil {
		if waits {
			if err := label(nil); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `INSERT INTO order_line (id, store_id, order_id, variant_id, variant_sku, variant_name, quantity, unit_price, line_subtotal, line_discount, line_tax, line_total, metadata)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13::text::jsonb)`,
			id, tx.StoreID(), c.order.ID, l.VariantID, l.SKU, l.Name, l.Quantity, p.UnitPrice, p.LineSubtotal, p.LineDiscount, p.LineTax, p.LineTotal, metadata)
		return err
	}
	i := slices.IndexFunc(stored, func(x lineRow) bool { return x.ID == id })
	if i < 0 {
		return errors.New("orderedit: an edited line is gone")
	}
	cur := stored[i]
	if !c.rewriteAll && cur.Quantity == l.Quantity && cur.UnitPrice == p.UnitPrice && sameText(cur.VariantID, l.VariantID) && cur.LineSubtotal == p.LineSubtotal && cur.LineDiscount == p.LineDiscount &&
		cur.LineTotal == p.LineTotal && cur.LineTax == p.LineTax {
		return nil
	}
	if waits && (l.Quantity > cur.Quantity || !sameText(cur.VariantID, l.VariantID)) {
		if err := label(cur.Metadata); err != nil {
			return err
		}
	}
	// quantity stays what was ordered. Units an edit removes count as cancelled, and come back before new ones are added.
	ordered, removed := cur.Quantity+cur.EditRemovedQty, cur.EditRemovedQty
	cancelled := cur.CancelledQty + removed
	if by := l.Quantity - cur.Quantity; by < 0 {
		cancelled, removed = cancelled-by, removed-by
	} else {
		back := min(by, removed)
		ordered, cancelled, removed = ordered+by-back, cancelled-back, removed-back
	}
	_, err := tx.Exec(ctx, `UPDATE order_line SET quantity = $3, cancelled_qty = $4, edit_removed_qty = $5, unit_price = $6, variant_id = $7, variant_sku = $8, variant_name = $9, line_subtotal = $10,
		line_discount = $11, line_tax = $12, line_total = $13, metadata = coalesce($14::text::jsonb, metadata) WHERE store_id = $1 AND id = $2`,
		tx.StoreID(), id, ordered, cancelled, removed, p.UnitPrice, l.VariantID, l.SKU, l.Name, p.LineSubtotal, p.LineDiscount, p.LineTax, p.LineTotal, metadata)
	return err
}

func (c *change) writeAdjustments(ctx context.Context, tx *tenancy.Tx) error {
	keep := []string{}
	for _, a := range c.working.Adjustments {
		if a.ID != nil {
			keep = append(keep, *a.ID)
		}
	}
	if _, err := tx.Exec(ctx, "DELETE FROM order_adjustment WHERE order_id = $1 AND NOT id = ANY($2::text[]::uuid[])", c.order.ID, keep); err != nil {
		return err
	}
	for _, a := range c.working.Adjustments {
		if a.ID == nil {
			if _, err := tx.Exec(ctx, "INSERT INTO order_adjustment (store_id, order_id, label, amount, actor) VALUES ($1, $2, $3, $4, $5)", tx.StoreID(), c.order.ID, a.Label, a.Amount, c.actor); err != nil {
				return err
			}
		}
	}
	return nil
}

func (c *change) writePromotions(ctx context.Context, tx *tenancy.Tx) error {
	used, err := texts(ctx, tx, "SELECT promotion_id::text FROM promotion_usage WHERE store_id = $1 AND order_id = $2", tx.StoreID(), c.order.ID)
	if err != nil {
		return err
	}
	for _, id := range used {
		if slices.Contains(c.applied, id) {
			continue
		}
		if _, err := tx.Exec(ctx, "DELETE FROM promotion_usage WHERE store_id = $1 AND order_id = $2 AND promotion_id = $3", tx.StoreID(), c.order.ID, id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE promotion SET used_count = greatest(used_count - 1, 0) WHERE id = $1", id); err != nil {
			return err
		}
	}
	for _, id := range c.applied {
		if slices.Contains(used, id) {
			continue
		}
		added, err := tx.Exec(ctx, "INSERT INTO promotion_usage (store_id, promotion_id, customer_id, order_id) VALUES ($1, $2, $3, $4) ON CONFLICT DO NOTHING", tx.StoreID(), id, c.order.CustomerID, c.order.ID)
		if err != nil {
			return err
		}
		if added > 0 {
			if _, err := tx.Exec(ctx, "UPDATE promotion SET used_count = used_count + 1 WHERE id = $1", id); err != nil {
				return err
			}
		}
	}
	return nil
}

func addressJSON(a *Address, stored json.RawMessage) (*string, error) {
	if a == nil {
		return jsonText(stored), nil
	}
	b, err := jsonx.Marshal(a)
	return jsonText(b), err
}

func (c *change) writeOrder(ctx context.Context, tx *tenancy.Tx) error {
	o, w := c.order, c.working
	ship, err := addressJSON(w.ShippingAddress, o.ShippingAddress)
	if err != nil {
		return err
	}
	bill, err := addressJSON(w.BillingAddress, o.BillingAddress)
	if err != nil {
		return err
	}
	metadata := o.Metadata
	m := members(o.Metadata)
	// What shipping rests on is recorded only when this edit set it or it was recorded before: a guess is never stored.
	if recorded := m["shipping"]; w.Shipping.Kind != "keep" || !isNull(recorded) && string(recorded) != "false" && string(recorded) != "0" && string(recorded) != `""` {
		if m == nil {
			m = map[string]json.RawMessage{}
		}
		if m["shipping"], err = jsonx.Marshal(map[string]any{"methodCode": c.shipping.MethodCode, "base": c.shipping.Base, "override": c.shipping.Override}); err != nil {
			return err
		}
		if metadata, err = jsonx.Marshal(m); err != nil {
			return err
		}
	}
	method := w.Shipping.Kind != "keep" || !sameText(c.shipping.MethodCode, o.ShippingMethodCode)
	if _, err := tx.Exec(ctx, `UPDATE "order" SET subtotal = $3, discount_total = $4, shipping_total = $5, tax_total = $6, grand_total = $7, coupon_codes = $8, pricing_snapshot = $9::text::jsonb, is_pre_order = $10,
		promotion_id = $11, shipping_override = $12, receipt_token = $13, shipping_method_code = CASE WHEN $14 THEN $15 ELSE shipping_method_code END, shipping_method_name = CASE WHEN $14 THEN $16 ELSE shipping_method_name END,
		shipping_address = $17::text::jsonb, billing_address = $18::text::jsonb, metadata = $19::text::jsonb, updated_at = $20 WHERE store_id = $1 AND id = $2`,
		tx.StoreID(), o.ID, c.totals.Subtotal, c.totals.DiscountTotal, c.totals.ShippingTotal, c.totals.TaxTotal, c.totals.GrandTotal, w.CouponCodes, string(c.pricing), c.isPreOrder, c.promotionID, c.shipping.Override,
		c.receipt, method, c.shipping.MethodCode, c.shipping.MethodName, ship, bill, jsonText(metadata), effects.Now()); err != nil {
		return err
	}
	if w.SaveToAddressBook {
		for _, a := range []*Address{w.ShippingAddress, w.BillingAddress} {
			if _, err := saveToBook(ctx, tx, o.CustomerID, a); err != nil {
				return err
			}
		}
	}
	return nil
}

// saveToBook adds the address to the customer's book unless it is there.
func saveToBook(ctx context.Context, tx *tenancy.Tx, customerID *string, a *Address) (bool, error) {
	if customerID == nil || a == nil || a.Line1 == nil || a.City == nil || a.Country == nil {
		return false, nil
	}
	r, err := tx.Exec(ctx, `INSERT INTO address (store_id, customer_id, full_name, line1, line2, city, province, postal_code, country, phone)
		SELECT $1, $2::uuid, $3::text, $4::text, $5::text, $6::text, $7::text, $8::text, $9::text, $10::text WHERE NOT EXISTS (SELECT 1 FROM address WHERE customer_id = $2::uuid AND line1 = $4::text AND city = $6::text
			AND postal_code IS NOT DISTINCT FROM $8::text AND country = $9::text AND full_name IS NOT DISTINCT FROM $3::text AND line2 IS NOT DISTINCT FROM $5::text)`,
		tx.StoreID(), *customerID, a.FullName, a.Line1, a.Line2, a.City, a.Province, a.PostalCode, a.Country, a.Phone)
	return err == nil && r > 0, err
}

// syncPoints moves what the order earned to its edited merchandise. nil means there is nothing it could be computed from.
func (s *Service) syncPoints(ctx context.Context, tx *tenancy.Tx, c *change, editID string, taxRate int64, taxInclusive bool, due int64) (*loyalty.EditEarn, error) {
	if c.order.CustomerID == nil {
		return nil, nil
	}
	snap := loyalty.OrderSnapshot(c.order.Metadata)
	if snap == nil {
		return nil, nil
	}
	m := loyalty.EditedMerchandise{Subtotal: c.totals.Subtotal, DiscountTotal: c.totals.DiscountTotal, TaxRate: taxRate, TaxInclusive: taxInclusive}
	for i, l := range c.working.Lines {
		if v := c.variants[value(l.VariantID)]; l.Quantity > 0 && v != nil {
			m.Lines = append(m.Lines, money.EarningLine{ProductID: v.ProductID, Cents: c.perLine[i].LineSubtotal})
		}
	}
	target, ok := loyalty.EditedEarnTarget(snap, m)
	if !ok {
		return nil, nil
	}
	earned, err := s.Loyalty.SyncEditEarn(ctx, tx, c.order.ID, editID, target, c.actor, due <= 0)
	return &earned, err
}

func audit(ctx context.Context, tx *tenancy.Tx, actor, orderID, action, from, to string, data any) error {
	b, err := jsonx.Marshal(data)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO audit_log (store_id, actor, entity, entity_id, action, from_state, to_state, data) VALUES ($1, $2, 'order', $3, $4, nullif($5, ''), nullif($6, ''), $7::text::jsonb)`,
		tx.StoreID(), actor, orderID, action, from, to, string(b))
	return err
}
