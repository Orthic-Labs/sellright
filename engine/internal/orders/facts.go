package orders

import (
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/checkout/jsvalue"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// The facts about an order that the receipt, guest tracking and the account pages show. They are read here only, so
// that no two pages disagree. Every loader takes many orders and groups by order id; one page asks once.

func iso(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := t.UTC().Truncate(time.Millisecond).Format("2006-01-02T15:04:05.000Z")
	return &s
}

// Payment is one payment record. The card brand and its last four digits are all that is ever shown of a card.
type Payment struct {
	Method       string  `json:"method"`
	State        string  `json:"state"` // a settled payment reads as "captured"
	Amount       int64   `json:"amount"`
	ProviderRef  *string `json:"providerRef"`
	ErrorMessage *string `json:"errorMessage"`
	CreatedAt    string  `json:"createdAt"`
	CardBrand    *string `json:"cardBrand"`
	CardLast4    *string `json:"cardLast4"`
}

var (
	lastFour   = regexp.MustCompile(`^[0-9]{4}$`)
	brandShape = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9 .&_-]{0,23}$`)
)

// CardFacts reads the card out of a payment's metadata: metadata.card, or metadata.public of an import. A malformed
// value yields nothing rather than a longer piece of the card number, and one fact without the other is not shown.
func CardFacts(metadata json.RawMessage) (brand, last4 *string) {
	var m map[string]any
	_ = json.Unmarshal(metadata, &m)
	card, _ := m["card"].(map[string]any)
	imported, _ := m["public"].(map[string]any)
	pick := func(a, b any) string {
		if a == nil {
			a = b
		}
		s, _ := a.(string)
		return s
	}
	b, l := jsnum.Trim(pick(card["brand"], imported["cardType"])), pick(card["last4"], imported["last4"])
	if !lastFour.MatchString(l) || !brandShape.MatchString(b) {
		return nil, nil
	}
	return &b, &l
}

// collect runs a query whose rows each belong to an order.
func collect[T any](ctx context.Context, tx *tenancy.Tx, ids []string, sql string, scan func(scan func(...any) error) (order string, v T, err error)) (map[string][]T, error) {
	out := map[string][]T{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := tx.Query(ctx, sql, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		id, v, err := scan(rows.Scan)
		if err != nil {
			return nil, err
		}
		out[id] = append(out[id], v)
	}
	return out, rows.Err()
}

// Payments returns the payments of orders, newest first.
func Payments(ctx context.Context, tx *tenancy.Tx, ids ...string) (map[string][]Payment, error) {
	return collect(ctx, tx, ids, `SELECT order_id::text, method, state::text, amount, provider_ref, error_message, created_at, metadata FROM payment
		WHERE order_id = ANY($1::text[]::uuid[]) ORDER BY created_at DESC`, func(scan func(...any) error) (id string, p Payment, err error) {
		var at time.Time
		var metadata json.RawMessage
		err = scan(&id, &p.Method, &p.State, &p.Amount, &p.ProviderRef, &p.ErrorMessage, &at, &metadata)
		p.State, p.CreatedAt = wirePaymentState(p.State), *iso(&at)
		p.CardBrand, p.CardLast4 = CardFacts(metadata)
		return id, p, err
	})
}

// Fulfillment is one shipment.
type Fulfillment struct {
	State        string  `json:"state"`
	TrackingCode *string `json:"trackingCode"`
	Carrier      *string `json:"carrier"`
	UpdatedAt    *string `json:"updatedAt"`
}

// Fulfillments returns the shipments of orders, newest first.
func Fulfillments(ctx context.Context, tx *tenancy.Tx, ids ...string) (map[string][]Fulfillment, error) {
	return collect(ctx, tx, ids, `SELECT order_id::text, state::text, tracking_code, carrier, updated_at FROM fulfillment
		WHERE order_id = ANY($1::text[]::uuid[]) ORDER BY created_at DESC`, func(scan func(...any) error) (id string, f Fulfillment, err error) {
		var at *time.Time
		err = scan(&id, &f.State, &f.TrackingCode, &f.Carrier, &at)
		f.UpdatedAt = iso(at)
		return id, f, err
	})
}

// Line is one order line. The SKU, the names and the prices are what was bought; the image, the pre-order flag and the
// ship date come from the variant as it is now and are gone when it is.
type Line struct {
	SKU           string  `json:"sku"`
	Name          string  `json:"name"`
	ProductName   *string `json:"productName"`
	Quantity      int64   `json:"quantity"` // ordered, less what an edit removed
	UnitPrice     int64   `json:"unitPrice"`
	LineTotal     int64   `json:"lineTotal"`
	IsPreOrder    bool    `json:"isPreOrder"`
	ShipDate      *string `json:"shipDate"`
	ProductSlug   *string `json:"productSlug"`
	ShipDateLabel *string `json:"shipDateLabel"`
	Image         *string `json:"image"`
	Backorder     bool    `json:"backorder"` // as the shopper was told at checkout, never the variant's present state
	ShipLabel     *string `json:"shipLabel"`
}

// Lines returns the lines of orders. The other engine asks for no order of lines, so neither do we: they come as they
// lie in the table.
func Lines(ctx context.Context, tx *tenancy.Tx, ids ...string) (map[string][]Line, error) {
	return collect(ctx, tx, ids, `SELECT order_line.order_id::text, order_line.metadata, order_line.variant_sku, order_line.variant_name, order_line.product_name,
		(order_line.quantity - order_line.edit_removed_qty)::int, order_line.unit_price, order_line.line_total, coalesce(product_variant.is_pre_order, false), product_variant.ship_date, product.slug,
		CASE WHEN jsonb_typeof(product_variant.metafields->'shipDateLabel') = 'string' THEN nullif(product_variant.metafields->>'shipDateLabel', '') END,
		coalesce(
		  (SELECT a.path FROM variant_asset va JOIN asset a ON a.id = va.asset_id WHERE va.variant_id = order_line.variant_id ORDER BY va.position LIMIT 1),
		  (SELECT a.path FROM product_variant pv JOIN product_asset pa ON pa.product_id = pv.product_id JOIN asset a ON a.id = pa.asset_id WHERE pv.id = order_line.variant_id ORDER BY pa.position LIMIT 1))
		FROM order_line LEFT JOIN product_variant ON order_line.variant_id = product_variant.id LEFT JOIN product ON product_variant.product_id = product.id
		WHERE order_line.order_id = ANY($1::text[]::uuid[])`, func(scan func(...any) error) (id string, l Line, err error) {
		var metadata json.RawMessage
		var ships *time.Time
		err = scan(&id, &metadata, &l.SKU, &l.Name, &l.ProductName, &l.Quantity, &l.UnitPrice, &l.LineTotal, &l.IsPreOrder, &ships, &l.ProductSlug, &l.ShipDateLabel, &l.Image)
		l.ShipDate = iso(ships)
		var m map[string]any
		_ = json.Unmarshal(metadata, &m)
		if l.Backorder = m["backorder"] == true; l.Backorder {
			if label, ok := m["shipLabel"].(string); ok && jsnum.Trim(label) != "" {
				l.ShipLabel = &label
			}
		}
		return id, l, err
	})
}

// HasBackorder is true when any line waits for stock: the order then ships as a whole once it has arrived.
func HasBackorder(lines []Line) bool {
	return slices.ContainsFunc(lines, func(l Line) bool { return l.Backorder })
}

// Ref is what the statuses of an order are derived from besides its own rows.
type Ref struct {
	ID     string
	State  orderstate.State
	Status Status // the generated column
}

type StatusFacts struct {
	Status            Status            `json:"status"`
	PaymentStatus     PaymentStatus     `json:"paymentStatus"`
	FulfillmentStatus FulfillmentStatus `json:"fulfillmentStatus"`
}

// StatusesOf derives the statuses of orders.
func StatusesOf(ctx context.Context, tx *tenancy.Tx, refs ...Ref) (map[string]StatusFacts, error) {
	ids := make([]string, len(refs))
	for i, r := range refs {
		ids[i] = r.ID
	}
	state := func(scan func(...any) error) (id, state string, err error) {
		err = scan(&id, &state)
		return id, state, err
	}
	payments, err := collect(ctx, tx, ids, "SELECT order_id::text, state::text FROM payment WHERE order_id = ANY($1::text[]::uuid[]) ORDER BY created_at DESC", state)
	if err != nil {
		return nil, err
	}
	lines, err := collect(ctx, tx, ids, "SELECT order_id::text, quantity, fulfilled_qty, cancelled_qty FROM order_line WHERE order_id = ANY($1::text[]::uuid[])",
		func(scan func(...any) error) (id string, l LineCount, err error) {
			err = scan(&id, &l.Quantity, &l.Fulfilled, &l.Cancelled)
			return id, l, err
		})
	if err != nil {
		return nil, err
	}
	shipments, err := collect(ctx, tx, ids, "SELECT order_id::text, state::text FROM fulfillment WHERE order_id = ANY($1::text[]::uuid[])", state)
	if err != nil {
		return nil, err
	}
	due, err := collect(ctx, tx, ids, "SELECT o.id::text, o.metadata, "+balanceDue("o")+` FROM "order" o WHERE o.id = ANY($1::text[]::uuid[])`,
		func(scan func(...any) error) (id string, due *int64, err error) {
			var metadata json.RawMessage
			var n int64
			if err = scan(&id, &metadata, &n); !orderstate.ReconciliationRequired(metadata) {
				due = &n
			}
			return id, due, err
		})
	if err != nil {
		return nil, err
	}
	out := map[string]StatusFacts{}
	for _, r := range refs {
		var owed *int64
		if d := due[r.ID]; len(d) > 0 {
			owed = d[0]
		}
		paid, err := DerivePaymentStatus(r.State, payments[r.ID], owed)
		if err != nil {
			return nil, err
		}
		out[r.ID] = StatusFacts{r.Status, paid, DeriveFulfillmentStatus(lines[r.ID], shipments[r.ID])}
	}
	return out, nil
}

// PromotionCode is the code of the promotion an order names, nil for one without a code. A credit's code is as good as
// money and is never shown.
func PromotionCode(ctx context.Context, tx *tenancy.Tx, promotionID *string) (*string, error) {
	if promotionID == nil {
		return nil, nil
	}
	var code *string
	var kind string
	err := tx.QueryRow(ctx, "SELECT code, type::text FROM promotion WHERE id = $1 LIMIT 1", *promotionID).Scan(&code, &kind)
	if tenancy.NoRows(err) || kind == "account_credit" {
		return nil, nil
	}
	return code, err
}

// CouponCodes is every coupon an order was placed with, without credit codes. An order from before the list was kept has
// only its promotion.
func CouponCodes(ctx context.Context, tx *tenancy.Tx, codes []string, promotionID *string) ([]string, error) {
	out := []string{}
	if len(codes) == 0 {
		code, err := PromotionCode(ctx, tx, promotionID)
		if err != nil {
			return nil, err
		}
		if code != nil && *code != "" {
			out = append(out, *code)
		}
		return out, nil
	}
	rows, err := tx.Query(ctx, "SELECT code FROM promotion WHERE type = 'account_credit' AND code <> ''")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	private := map[string]bool{}
	for rows.Next() {
		var code string
		if err := rows.Scan(&code); err != nil {
			return nil, err
		}
		private[jsnum.Lower(code)] = true
	}
	for _, c := range codes {
		if !private[jsnum.Lower(c)] {
			out = append(out, c)
		}
	}
	return out, rows.Err()
}

// Summary is what a row in a list of orders says about shipping.
type Summary struct {
	TrackingCode  *string `json:"trackingCode"` // of the newest shipment that has one
	Carrier       *string `json:"carrier"`
	IsPreOrder    bool    `json:"isPreOrder"`
	ShipDate      *string `json:"shipDate"` // the latest of the pre-order lines
	ShipDateLabel *string `json:"shipDateLabel"`
}

func Summarize(lines []Line, shipments []Fulfillment) (s Summary) {
	for _, f := range shipments {
		if f.TrackingCode != nil && *f.TrackingCode != "" {
			s.TrackingCode, s.Carrier = f.TrackingCode, f.Carrier
			break
		}
	}
	var labels []string
	for _, l := range lines {
		if !l.IsPreOrder {
			continue
		}
		s.IsPreOrder = true
		if l.ShipDate != nil && (s.ShipDate == nil || *l.ShipDate > *s.ShipDate) { // one fixed-width format, so text order is time order
			s.ShipDate = l.ShipDate
		}
		if l.ShipDateLabel != nil && !slices.Contains(labels, *l.ShipDateLabel) {
			labels = append(labels, *l.ShipDateLabel)
		}
	}
	if len(labels) > 0 {
		all := strings.Join(labels, "; ")
		s.ShipDateLabel = &all
	}
	return s
}

// BalanceChange tells the shopper why a paid order asks for more money. It never names who edited it or why.
type BalanceChange struct {
	PreviousGrandTotal any      `json:"previousGrandTotal"`
	Changes            []string `json:"changes"`
	EditedAt           *string  `json:"editedAt"`
}

type editedLine struct {
	sku      string
	name     *string
	quantity float64
}

// editedLines reads one side of an edit, one entry per SKU in first-seen order; the last line of a SKU wins.
func editedLines(snapshot json.RawMessage) (lines []editedLine, at map[string]int) {
	var s struct {
		Lines []struct {
			SKU, Name *string
			Quantity  float64
		}
	}
	_ = json.Unmarshal(snapshot, &s)
	at = map[string]int{}
	for _, l := range s.Lines {
		e := editedLine{name: l.Name, quantity: l.Quantity}
		if l.SKU != nil {
			e.sku = *l.SKU
		}
		if i, seen := at[e.sku]; seen {
			lines[i] = e
			continue
		}
		at[e.sku] = len(lines)
		lines = append(lines, e)
	}
	return lines, at
}

func (l editedLine) label() string {
	if l.name != nil {
		return *l.name
	}
	return l.sku
}

// SummarizeEdit compares an edit's snapshots.
func SummarizeEdit(before, after json.RawMessage, editedAt *time.Time) *BalanceChange {
	old, oldAt := editedLines(before)
	now, nowAt := editedLines(after)
	out := &BalanceChange{Changes: []string{}, EditedAt: iso(editedAt)}
	count := func(n float64) string { return strconv.FormatFloat(n, 'f', -1, 64) }
	for _, l := range now {
		i, had := oldAt[l.sku]
		switch {
		case l.quantity == 0:
		case !had || old[i].quantity == 0:
			out.Changes = append(out.Changes, "Added "+count(l.quantity)+" × "+l.label())
		case old[i].quantity != l.quantity:
			out.Changes = append(out.Changes, l.label()+": quantity "+count(old[i].quantity)+" → "+count(l.quantity))
		}
	}
	for _, l := range old {
		if i, kept := nowAt[l.sku]; l.quantity != 0 && (!kept || now[i].quantity == 0) {
			out.Changes = append(out.Changes, "Removed "+l.label())
		}
	}
	var s struct{ Totals struct{ GrandTotal any } }
	if json.Unmarshal(before, &s) == nil {
		out.PreviousGrandTotal = s.Totals.GrandTotal
	}
	return out
}

// stored is a jsonb value as the other engine sends it, after a round trip through JavaScript.
func stored(raw json.RawMessage) (json.RawMessage, error) {
	if len(raw) == 0 {
		return json.RawMessage("null"), nil
	}
	v, err := jsvalue.Parse(raw)
	if err != nil {
		return nil, err
	}
	return jsvalue.Stringify(v)
}
