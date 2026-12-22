package fulfilment

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/money"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/promotions"
	"github.com/Orthic-Labs/sellright/engine/internal/stock"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// EditLines is PATCH /v1/admin/orders/{code}/lines: the lines of an unpaid order are replaced and priced again. An order
// whose price came from the promotion stack or from store credit is refused, because this older calculation cannot
// reproduce it; the order editor can.
func (s *Service) EditLines(w http.ResponseWriter, r *http.Request) error {
	b, err := body(r, reqin.Shape(field("lines", skuLines())))
	if err != nil {
		return err
	}
	admin, st, err := s.staff(r, write, "")
	if err != nil {
		return err
	}
	code := pathValue(r, "code")
	var total int64
	err = s.DB.WithStore(r.Context(), st.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
		o, err := lockOrder(ctx, tx, code)
		switch {
		case err != nil:
			return err
		case o == nil:
			return fault(http.StatusNotFound, "order not found")
		case orderstate.ReconciliationRequired(o.metadata):
			return httpx.NewError(http.StatusConflict, unreconciled("").ErrorCode, unreconciled("").Error)
		case o.state != orderstate.PendingPayment:
			return fault(http.StatusConflict, "only unpaid (PendingPayment) orders can be edited — this one is "+string(o.state))
		}
		promotion, err := onlyPromotion(ctx, tx, o.id)
		if err != nil {
			return err
		}
		asked := items(b.List("lines"))
		before, err := orderLines(ctx, tx, o.id)
		if err != nil {
			return err
		}
		if err := lockBoth(ctx, tx, before, asked); err != nil {
			return err
		}
		released := false
		for _, l := range before {
			if n := l.open(); n > 0 && l.variantID != nil {
				if err := release(ctx, tx, *l.variantID, n); err != nil {
					return err
				}
				released = true
			}
		}
		lines, err := want(ctx, tx, asked)
		if err != nil {
			return err
		}
		terms, err := loadTerms(ctx, tx, o.shipTo)
		if err != nil {
			return err
		}
		var shipping int64
		if err := tx.QueryRow(ctx, `SELECT shipping_total FROM "order" WHERE id = $1 AND store_id = $2`, o.id, tx.StoreID()).Scan(&shipping); err != nil {
			return err
		}
		still, err := promotion.applies(ctx, tx, o, lines, terms.total(lines, 0, nil).Subtotal)
		if err != nil {
			return err
		}
		t := terms.total(lines, shipping, still)
		if _, err := tx.Exec(ctx, "DELETE FROM order_line WHERE order_id = $1 AND store_id = $2", o.id, tx.StoreID()); err != nil {
			return err
		}
		if err := insertLines(ctx, tx, o.id, lines, t); err != nil {
			return err
		}
		total = t.GrandTotal
		if _, err := tx.Exec(ctx, `UPDATE "order" SET subtotal = $3, discount_total = $4, shipping_total = $5, tax_total = $6, grand_total = $7, updated_at = $8 WHERE id = $1 AND store_id = $2`,
			o.id, tx.StoreID(), t.Subtotal, t.DiscountTotal, t.ShippingTotal, t.TaxTotal, t.GrandTotal, effects.Now()); err != nil {
			return err
		}
		if released || lines.changed {
			tx.AfterCommit(func() { s.StockChanged(st.Slug) })
		}
		return record(ctx, tx, audit{actor: admin.Email, entity: "order", id: o.id, action: "edit_lines", data: struct {
			GrandTotal int64 `json:"grandTotal"`
			Lines      int   `json:"lines"`
		}{total, len(asked)}})
	})
	var short *stock.UnavailableError
	if errors.As(err, &short) {
		return outOfStock(w, r, "insufficient stock", short)
	}
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, struct {
		Code       string `json:"code"`
		GrandTotal int64  `json:"grandTotal"`
	}{code, total})
}

// lockBoth locks the stock rows of the old and the new lines together: releasing one set and then reserving the other
// would take rows out of order.
func lockBoth(ctx context.Context, tx *tenancy.Tx, before []line, asked []stock.Item) error {
	skus := make([]string, len(asked))
	for i, it := range asked {
		skus[i] = it.SKU
	}
	rows, err := tx.Query(ctx, "SELECT id::text FROM product_variant WHERE sku = ANY($1::text[]) AND store_id = $2 AND deleted_at IS NULL", skus, tx.StoreID())
	if err != nil {
		return err
	}
	defer rows.Close()
	all := before[:len(before):len(before)]
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		all = append(all, line{variantID: &id})
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return lockStock(ctx, tx, all)
}

// promotion is the one discount an order was placed with.
type promotion struct {
	kind         string
	value        float64
	freeShipping bool
	conditions   json.RawMessage
}

// onlyPromotion returns the order's promotion, nil for none, or refuses an order with a price this calculation cannot
// make again: a saved price, several codes, or a credit or order-wide discount anywhere on it.
func onlyPromotion(ctx context.Context, tx *tenancy.Tx, orderID string) (*promotion, error) {
	var stacked bool
	if err := tx.QueryRow(ctx, `SELECT o.pricing_snapshot IS NOT NULL OR (SELECT count(DISTINCT lower(c)) FROM unnest(o.coupon_codes) c) > 1
		OR EXISTS (SELECT 1 FROM account_credit_transaction a WHERE a.store_id = o.store_id AND a.order_id = o.id)
		OR EXISTS (SELECT 1 FROM promotion p WHERE p.store_id = o.store_id AND (p.type = 'account_credit' OR p.discount_scope = 'order')
			AND (p.id = o.promotion_id OR lower(p.code) IN (SELECT lower(c) FROM unnest(o.coupon_codes) c)
				OR EXISTS (SELECT 1 FROM promotion_usage u WHERE u.store_id = o.store_id AND u.order_id = o.id AND u.promotion_id = p.id)))
		FROM "order" o WHERE o.id = $1 AND o.store_id = $2`, orderID, tx.StoreID()).Scan(&stacked); err != nil {
		return nil, err
	}
	if stacked {
		return nil, httpx.NewError(http.StatusConflict, "ORDER_PRICING_EDIT_UNSUPPORTED", "This order supports address changes only; its saved pricing must remain intact.")
	}
	var p promotion
	err := tx.QueryRow(ctx, `SELECT p.type::text, p.value, p.free_shipping, p.conditions FROM promotion p JOIN "order" o ON o.promotion_id = p.id AND o.store_id = p.store_id
		WHERE o.id = $1 AND o.store_id = $2`, orderID, tx.StoreID()).Scan(&p.kind, &p.value, &p.freeShipping, &p.conditions)
	if tenancy.NoRows(err) {
		return nil, nil
	}
	return &p, err
}

// applies asks whether the discount still holds for the new lines. Dates and use limits are not asked again: the order
// keeps what it was given.
func (p *promotion) applies(ctx context.Context, tx *tenancy.Tx, o *order, l *wanted, subtotal int64) (*money.Promotion, error) {
	if p == nil {
		return nil, nil
	}
	var products []string
	var lines []promotions.Line
	for i, it := range l.items {
		id := l.variant(i).productID
		products, lines = append(products, id), append(lines, promotions.Line{Quantity: it.Quantity, ProductID: &id})
	}
	facts, err := promotions.LoadMatchFacts(ctx, tx, products)
	if err != nil {
		return nil, err
	}
	verified := []string{}
	if o.customerID != nil {
		if err := tx.QueryRow(ctx, "SELECT coalesce(active_verifications, '{}') FROM customer WHERE id = $1 AND store_id = $2", *o.customerID, tx.StoreID()).Scan(&verified); err != nil && !tenancy.NoRows(err) {
			return nil, err
		}
	}
	if money.EvaluateConditions(p.conditions, money.CouponContext{Subtotal: subtotal, ActiveVerifications: verified, Items: promotions.CouponItems(lines, facts)}) != "" {
		return nil, nil
	}
	return &money.Promotion{Type: p.kind, Value: p.value, FreeShipping: p.freeShipping}, nil
}
