package fulfilment

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/money"
	"github.com/Orthic-Labs/sellright/engine/internal/stock"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// variant is what may be sold now.
type variant struct {
	stock.Variant
	name, productID string
	backorderLabel  *string
	prices          money.VariantPrices
}

// wanted are lines a member of staff asks for by SKU, priced at today's price.
type wanted struct {
	items     []stock.Item
	bySKU     map[string]*variant
	backorder []bool // per item: more units than ship now
	changed   bool   // stock was allocated
}

func (l *wanted) variant(i int) *variant { return l.bySKU[l.items[i].SKU] }

func items(list []any) []stock.Item {
	out := make([]stock.Item, len(list))
	for i, v := range list {
		o := v.(*reqin.Object)
		out[i] = stock.Item{SKU: o.Text("sku"), Quantity: o.Int("quantity")}
	}
	return out
}

func skuLines() reqin.Type {
	return reqin.Array(reqin.Shape(field("sku", reqin.String()), field("quantity", reqin.Int(reqin.AtLeast(1)))), reqin.Min(1))
}

// want reads the variants and allocates their stock, or returns a *stock.UnavailableError, which must roll back.
func want(ctx context.Context, tx *tenancy.Tx, list []stock.Item) (*wanted, error) {
	out := &wanted{items: list, bySKU: map[string]*variant{}}
	skus := make([]string, len(list))
	for i, it := range list {
		skus[i] = it.SKU
	}
	rows, err := tx.Query(ctx, `SELECT id::text, sku, name, product_id::text, enabled, is_pre_order, fulfillment_type::text, backorder_label, price, sale_price, pre_order_price
		FROM product_variant WHERE sku = ANY($1::text[]) AND store_id = $2 AND deleted_at IS NULL`, skus, tx.StoreID())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	reservable := map[string]*stock.Variant{}
	for rows.Next() {
		var v variant
		if err := rows.Scan(&v.ID, &v.SKU, &v.name, &v.productID, &v.Enabled, &v.IsPreOrder, &v.FulfillmentType, &v.backorderLabel, &v.prices.Price, &v.prices.SalePrice, &v.prices.PreOrderPrice); err != nil {
			return nil, err
		}
		v.prices.IsPreOrder = v.IsPreOrder
		out.bySKU[v.SKU], reservable[v.SKU] = &v, &v.Variant
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if missing := stock.Unknown(list, reservable); len(missing) > 0 {
		return nil, &stock.UnavailableError{SKUs: missing}
	}
	held, err := stock.Reserve(ctx, tx, list, reservable)
	out.backorder, out.changed = held.Backorder, held.Changed
	return out, err
}

// terms are the store's rules for pricing an order.
type terms struct {
	taxRate                       int64
	taxInclusive, shippingTaxable bool
	config                        json.RawMessage
}

// loadTerms resolves the tax of the destination. A store that charges tax inside its prices must say so here too: leaving
// it out once mispriced every phone order of such a store.
func loadTerms(ctx context.Context, tx *tenancy.Tx, shipTo json.RawMessage) (t terms, err error) {
	if err = tx.QueryRow(ctx, "SELECT tax_rate, tax_inclusive, shipping_taxable, config FROM store WHERE id = $1", tx.StoreID()).Scan(&t.taxRate, &t.taxInclusive, &t.shippingTaxable, &t.config); err != nil {
		return t, err
	}
	rows, err := tx.Query(ctx, "SELECT countries, rate, priority FROM tax_zone WHERE enabled AND store_id = $1", tx.StoreID())
	if err != nil {
		return t, err
	}
	defer rows.Close()
	var zones []money.TaxZone
	for rows.Next() {
		var z money.TaxZone
		if err := rows.Scan(&z.Countries, &z.Rate, &z.Priority); err != nil {
			return t, err
		}
		zones = append(zones, z)
	}
	var to struct{ Country any }
	_ = json.Unmarshal(shipTo, &to)
	country, _ := to.Country.(string)
	t.taxRate = money.ResolveTaxRate(zones, country, t.taxRate)
	return t, rows.Err()
}

// total prices the lines at today's unit prices.
func (t terms) total(l *wanted, shipping int64, promotion *money.Promotion) money.OrderTotals {
	rule := money.VariantPriceRuleFromConfig(t.config)
	in := money.TotalsInput{Shipping: shipping, TaxRate: t.taxRate, TaxInclusive: t.taxInclusive, ShippingTaxable: t.shippingTaxable, Promotion: promotion}
	for i, it := range l.items {
		in.Lines = append(in.Lines, money.CartLine{UnitPrice: money.SelectUnitPrice(l.variant(i).prices, rule), Quantity: it.Quantity})
	}
	return money.CalculateOrderTotals(in)
}

// insertLines writes the lines of an order in the order they were asked for. A line that waits for stock keeps the label
// it was sold with.
func insertLines(ctx context.Context, tx *tenancy.Tx, orderID string, l *wanted, t money.OrderTotals) error {
	for i, it := range l.items {
		v := l.variant(i)
		var note *string
		if l.backorder[i] {
			var label *string
			if v.backorderLabel != nil {
				if s := stock.NormalizeBackorderLabel(*v.backorderLabel); s != "" {
					label = &s
				}
			}
			b, err := jsonx.Marshal(map[string]any{"backorder": true, "shipLabel": label})
			if err != nil {
				return err
			}
			s := string(b)
			note = &s
		}
		p := t.Lines[i]
		if _, err := tx.Exec(ctx, `INSERT INTO order_line (store_id, order_id, variant_id, variant_sku, variant_name, quantity, unit_price, line_subtotal, line_discount, line_tax, line_total, metadata)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, 0, $10, $11::text::jsonb)`,
			tx.StoreID(), orderID, v.ID, v.SKU, v.name, it.Quantity, p.UnitPrice, p.LineSubtotal, p.LineDiscount, p.LineTotal, note); err != nil {
			return err
		}
	}
	return nil
}

func outOfStock(w http.ResponseWriter, r *http.Request, message string, e *stock.UnavailableError) error {
	return httpx.WriteErrorExtra(w, r, httpx.NewError(http.StatusConflict, "OUT_OF_STOCK", message), "skus", slices.Clone(e.SKUs))
}
