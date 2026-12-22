package orderedit

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/money"
	"github.com/Orthic-Labs/sellright/engine/internal/stock"
	"github.com/Orthic-Labs/sellright/engine/internal/storedrow"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

type orderRow struct {
	ID                 string          `json:"id"`
	Code               string          `json:"code"`
	CustomerID         *string         `json:"customerId"`
	State              string          `json:"state"`
	Currency           string          `json:"currency"`
	Subtotal           int64           `json:"subtotal"`
	DiscountTotal      int64           `json:"discountTotal"`
	ShippingTotal      int64           `json:"shippingTotal"`
	TaxTotal           int64           `json:"taxTotal"`
	GrandTotal         int64           `json:"grandTotal"`
	IsPreOrder         bool            `json:"isPreOrder"`
	ShippingOverride   bool            `json:"shippingOverride"`
	ShippingMethodCode *string         `json:"shippingMethodCode"`
	PromotionID        *string         `json:"promotionId"`
	CouponCodes        []string        `json:"couponCodes"`
	PricingSnapshot    json.RawMessage `json:"pricingSnapshot"`
	ShippingAddress    json.RawMessage `json:"shippingAddress"`
	BillingAddress     json.RawMessage `json:"billingAddress"`
	ReceiptToken       *string         `json:"receiptToken"`
	Metadata           json.RawMessage `json:"metadata"`
	DeletedAt          *string         `json:"deletedAt"`
	row                storedrow.Row
	meta               orderMeta
}

// orderMeta is what editing reads of an order's metadata. Members of the wrong type count as absent.
type orderMeta struct {
	methodCode     *string
	shippingBase   *int64
	taxInclusive   *bool
	pointsDiscount int64
	contactEmail   string
	vendure        json.RawMessage // the import's record; nil for a native order
	sourceKey      *string
	editBasis      bool
	state          any
}

func isNull(raw json.RawMessage) bool { return len(raw) == 0 || string(raw) == "null" }

func members(raw json.RawMessage) map[string]json.RawMessage {
	var out map[string]json.RawMessage
	_ = json.Unmarshal(raw, &out)
	return out
}

func decode[T any](raw json.RawMessage) *T {
	var v *T
	if json.Unmarshal(raw, &v) != nil {
		return nil
	}
	return v
}

func readMeta(raw json.RawMessage) (m orderMeta) {
	top := members(raw)
	shipping := members(top["shipping"])
	m.methodCode, m.shippingBase = decode[string](shipping["methodCode"]), decode[int64](shipping["base"])
	m.taxInclusive = decode[bool](top["taxInclusive"])
	if points := decode[float64](members(top["loyalty"])["pointsDiscount"]); points != nil {
		m.pointsDiscount = max(0, int64(*points))
	}
	m.contactEmail = value(decode[string](members(top["contact"])["email"]))
	if source, imported := top["vendure"]; imported {
		m.vendure = source
		v := members(source)
		m.sourceKey, m.editBasis = decode[string](v["sourceKey"]), !isNull(v["editBasisV1"])
		_ = json.Unmarshal(v["state"], &m.state)
	}
	return m
}

func (o *orderRow) imported() bool { return !isNull(o.meta.vendure) }

func (o *orderRow) totals(points int64) money.MoneyTotals {
	return money.MoneyTotals{Subtotal: o.Subtotal, DiscountTotal: o.DiscountTotal, ShippingTotal: o.ShippingTotal, TaxTotal: o.TaxTotal, GrandTotal: o.GrandTotal, PointsDiscount: points}
}

func one[T any](rows []T, err error) (*T, error) {
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return &rows[0], nil
}

func loadOrder(ctx context.Context, tx *tenancy.Tx, where, key string, lock bool) (*orderRow, error) {
	where = "t.store_id = $1 AND " + where + " = $2"
	if lock {
		where += " FOR UPDATE"
	}
	row, err := one(storedrow.Query(ctx, tx, "order", where, tx.StoreID(), key))
	if err != nil || row == nil {
		return nil, err
	}
	var o orderRow
	if err := json.Unmarshal(*row, &o); err != nil {
		return nil, err
	}
	o.row, o.meta = *row, readMeta(o.Metadata)
	return &o, nil
}

// lineRow is the billed view of an order line. Its row is that view too; stored is the row as it is.
type lineRow struct {
	ID             string          `json:"id"`
	VariantID      *string         `json:"variantId"`
	VariantSKU     string          `json:"variantSku"`
	VariantName    string          `json:"variantName"`
	ProductName    *string         `json:"productName"`
	Metadata       json.RawMessage `json:"metadata"`
	Quantity       int64           `json:"quantity"`
	UnitPrice      int64           `json:"unitPrice"`
	LineSubtotal   int64           `json:"lineSubtotal"`
	LineDiscount   int64           `json:"lineDiscount"`
	LineTax        int64           `json:"lineTax"`
	LineTotal      int64           `json:"lineTotal"`
	FulfilledQty   int64           `json:"fulfilledQty"`
	CancelledQty   int64           `json:"cancelledQty"`
	RefundedQty    int64           `json:"refundedQty"`
	EditRemovedQty int64           `json:"editRemovedQty"`
	row, stored    storedrow.Row
}

// savedOrder puts lines in the order they have in the order's saved prices, others after them by id. The table has no order
// of its own: rows come as they lie on disk and move when they are written, while the quote hash, the rounding of a
// discount and the answers depend on the position of a line.
func savedOrder(lines []lineRow, snapshot json.RawMessage) {
	var saved struct {
		Lines []struct {
			ID string `json:"orderLineId"`
		} `json:"lines"`
		Capture *struct {
			Lines []struct {
				ID string `json:"id"`
			} `json:"lines"`
		} `json:"capture"`
	}
	_ = json.Unmarshal(snapshot, &saved)
	at := map[string]int{}
	if saved.Capture != nil {
		for i, l := range saved.Capture.Lines {
			at[l.ID] = i
		}
	} else {
		for i, l := range saved.Lines {
			at[l.ID] = i
		}
	}
	place := func(id string) int {
		if i, ok := at[id]; ok {
			return i
		}
		return len(at)
	}
	slices.SortStableFunc(lines, func(a, b lineRow) int {
		return cmp.Or(cmp.Compare(place(a.ID), place(b.ID)), strings.Compare(a.ID, b.ID))
	})
}

// loadLines returns the lines as the rows lie on disk; see savedOrder.
func loadLines(ctx context.Context, tx *tenancy.Tx, orderID string) ([]lineRow, error) {
	rows, err := storedrow.Query(ctx, tx, "order_line", "t.order_id = $1", orderID)
	if err != nil {
		return nil, err
	}
	out, err := storedrow.Decode[lineRow](rows)
	if err != nil {
		return nil, err
	}
	for i := range out {
		l := &out[i]
		l.row, l.stored = rows[i], rows[i]
		if l.EditRemovedQty == 0 {
			continue
		}
		l.Quantity -= l.EditRemovedQty
		l.CancelledQty -= l.EditRemovedQty
		m := members(rows[i])
		m["quantity"], m["cancelledQty"] = json.RawMessage(count(l.Quantity)), json.RawMessage(count(l.CancelledQty))
		if l.row, err = jsonx.Marshal(m); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func rowsOf(lines []lineRow, stored bool) []json.RawMessage {
	out := []json.RawMessage{}
	for _, l := range lines {
		if stored {
			out = append(out, l.stored)
		} else {
			out = append(out, l.row)
		}
	}
	return out
}

func sortedByID(rows []json.RawMessage) []json.RawMessage {
	id := func(r json.RawMessage) string { return value(decode[string](members(r)["id"])) }
	rows = slices.Clone(rows)
	slices.SortStableFunc(rows, func(a, b json.RawMessage) int { return strings.Compare(id(a), id(b)) })
	return rows
}

type adjustmentRow struct {
	ID     string `json:"id"`
	Label  string `json:"label"`
	Amount int64  `json:"amount"`
}

type promotionRow struct {
	id           string
	code         *string
	kind         string
	value        int64
	freeShipping bool
}

func loadPromotion(ctx context.Context, tx *tenancy.Tx, id string) (*promotionRow, error) {
	var p promotionRow
	err := tx.QueryRow(ctx, "SELECT id::text, code, type::text, value, free_shipping FROM promotion WHERE id = $1", id).Scan(&p.id, &p.code, &p.kind, &p.value, &p.freeShipping)
	if tenancy.NoRows(err) {
		return nil, nil
	}
	return &p, err
}

func texts(ctx context.Context, tx *tenancy.Tx, sql string, args ...any) ([]string, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func exists(ctx context.Context, tx *tenancy.Tx, sql string, args ...any) (found bool, err error) {
	err = tx.QueryRow(ctx, "SELECT EXISTS ("+sql+")", args...).Scan(&found)
	return found, err
}

type storeRow struct {
	name            string
	config          json.RawMessage
	taxRate         int64
	taxInclusive    bool
	shippingTaxable bool
}

func loadStore(ctx context.Context, tx *tenancy.Tx) (*storeRow, error) {
	var s storeRow
	err := tx.QueryRow(ctx, "SELECT name, coalesce(config, 'null'), tax_rate, tax_inclusive, shipping_taxable FROM store WHERE id = $1", tx.StoreID()).
		Scan(&s.name, &s.config, &s.taxRate, &s.taxInclusive, &s.shippingTaxable)
	if tenancy.NoRows(err) {
		return nil, refuse(404, "STORE_NOT_FOUND", "store not found")
	}
	return &s, err
}

func taxZones(ctx context.Context, tx *tenancy.Tx) ([]money.TaxZone, error) {
	rows, err := tx.Query(ctx, "SELECT countries, rate, priority FROM tax_zone WHERE enabled = true")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []money.TaxZone
	for rows.Next() {
		var z money.TaxZone
		if err := rows.Scan(&z.Countries, &z.Rate, &z.Priority); err != nil {
			return nil, err
		}
		out = append(out, z)
	}
	return out, rows.Err()
}

func loadVariants(ctx context.Context, tx *tenancy.Tx, where string, args ...any) ([]*Variant, error) {
	rows, err := storedrow.Query(ctx, tx, "product_variant", where+" ORDER BY t.id", args...)
	if err != nil {
		return nil, err
	}
	return storedrow.Decode[*Variant](rows)
}

func loadStock(ctx context.Context, tx *tenancy.Tx, variantIDs []string) (map[string]stock.Quantities, error) {
	out := map[string]stock.Quantities{}
	rows, err := tx.Query(ctx, "SELECT variant_id::text, on_hand, incoming, allocated FROM stock WHERE store_id = $1 AND variant_id = ANY($2::text[]::uuid[])", tx.StoreID(), variantIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var q stock.Quantities
		if err := rows.Scan(&id, &q.OnHand, &q.Incoming, &q.Allocated); err != nil {
			return nil, err
		}
		out[id] = q
	}
	return out, rows.Err()
}

// recipient is whom the order's mail goes to: the address given at checkout, else the account's.
func recipient(ctx context.Context, tx *tenancy.Tx, o *orderRow) (*string, error) {
	email := o.meta.contactEmail
	if email == "" && o.CustomerID != nil {
		err := tx.QueryRow(ctx, "SELECT coalesce(email, '') FROM customer WHERE id = $1", *o.CustomerID).Scan(&email)
		if err != nil && !tenancy.NoRows(err) {
			return nil, err
		}
	}
	if email = jsnum.Lower(jsnum.Trim(email)); email == "" {
		return nil, nil
	}
	return &email, nil
}

// licensedLines are the lines an edit would strand an issued licence on: below the live count, or pointed at another
// variant. A revoked licence blocks a new variant too, because issuing counts every licence a line ever had.
func licensedLines(ctx context.Context, tx *tenancy.Tx, orderID string, working []*workingLine) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT l.order_line_id::text, (count(*) FILTER (WHERE l.status <> 'revoked'))::int, (SELECT o.variant_id::text FROM order_line o WHERE o.id = l.order_line_id AND o.store_id = $1 AND o.order_id = $2),
		EXISTS (SELECT 1 FROM order_line o WHERE o.id = l.order_line_id AND o.store_id = $1 AND o.order_id = $2)
		FROM license l WHERE l.store_id = $1 AND l.order_id = $2 AND l.source = 'order' AND l.order_line_id IS NOT NULL GROUP BY l.order_line_id`, tx.StoreID(), orderID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var bad []string
	for rows.Next() {
		var id string
		var live int64
		var variant *string
		var owned bool
		if err := rows.Scan(&id, &live, &variant, &owned); err != nil {
			return nil, err
		}
		i := slices.IndexFunc(working, func(l *workingLine) bool { return l.ID != nil && *l.ID == id })
		if i >= 0 && owned && !sameText(variant, working[i].VariantID) || live > 0 && (i < 0 || working[i].Quantity < live) {
			bad = append(bad, id)
		}
	}
	return bad, rows.Err()
}

func fingerprint(v any) (string, error) {
	raw, err := jsonx.Marshal(v)
	if err != nil {
		return "", err
	}
	return money.EditStoredFingerprint(raw)
}

func productNames(ctx context.Context, tx *tenancy.Tx, variants []*Variant) (map[string]string, error) {
	names := map[string]string{}
	rows, err := tx.Query(ctx, "SELECT v.sku, p.name FROM product p JOIN product_variant v ON v.product_id = p.id WHERE v.id = ANY($1::text[]::uuid[])", variantIDs(variants))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var sku, name string
		if err := rows.Scan(&sku, &name); err != nil {
			return nil, err
		}
		if name != "" {
			names[sku] = name
		}
	}
	return names, rows.Err()
}

func variantIDs(vs []*Variant) []string {
	out := []string{}
	for _, v := range vs {
		out = append(out, v.ID)
	}
	return out
}
