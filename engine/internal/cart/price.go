package cart

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/loyalty"
	"github.com/Orthic-Labs/sellright/engine/internal/money"
	"github.com/Orthic-Labs/sellright/engine/internal/promotions"
	"github.com/Orthic-Labs/sellright/engine/internal/shipping"
	"github.com/Orthic-Labs/sellright/engine/internal/stock"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

type Store = stores.Store

type Intent string

const (
	Preview  Intent = "preview"
	Checkout Intent = "checkout" // only the first credit code may pay, as in the order that follows
)

// PriceOptions is what a quote depends on besides the items.
type PriceOptions struct {
	CouponCodes        []string
	Intent             Intent // empty: Preview
	Shipping           int64  // cents, used only without a shipping method
	ShippingMethodCode string
	RedeemPoints       int64  // 0: none
	Token              string // customer session token; empty for a guest
	ShipCountry        string // empty: the store's flat tax rate, not final until an address is known
	// CustomerEmail is a guest's address, so that a per-customer coupon limit is enforced at the quote already.
	CustomerEmail string
}

// PricedLine is one line. Only an available line has money.
type PricedLine struct {
	SKU               string  `json:"sku"`
	Name              string  `json:"name"`
	UnitPrice         int64   `json:"unitPrice"`
	Quantity          int64   `json:"quantity"`
	Available         bool    `json:"available"`
	AvailableQuantity *int64  `json:"availableQuantity"` // nil: not limited by stock
	IsPreOrder        bool    `json:"isPreOrder"`
	ShipDate          *string `json:"shipDate"`
	ShipDateLabel     *string `json:"shipDateLabel"`
	Image             *string `json:"image"`
	ProductName       *string `json:"productName"`
	ProductSlug       *string `json:"productSlug"`
	Backorder         bool    `json:"backorder"` // needs units that have not arrived; the whole line ships later
	ShipLabel         *string `json:"shipLabel"`
	ShipsNowQuantity  *int64  `json:"shipsNowQuantity"`
	LineSubtotal      int64   `json:"lineSubtotal"`
	LineDiscount      int64   `json:"lineDiscount"`
	LineTotal         int64   `json:"lineTotal"`

	productID string
}

// Coupon is a coupon's outcome. Its amount is always sent.
type Coupon money.CouponStatus

// MarshalJSON keeps the key order of the other engine: it appends the amount when the outcome has none.
func (c Coupon) MarshalJSON() ([]byte, error) {
	b, err := jsonx.Marshal(money.CouponStatus(c))
	if err != nil || c.AppliedAmount != nil {
		return b, err
	}
	return append(b[:len(b)-1], `,"appliedAmount":0}`...), nil
}

// FirstCoupon is the single-coupon form older clients read.
type FirstCoupon struct {
	Code    string `json:"code"`
	Applied bool   `json:"applied"`
	Reason  string `json:"reason,omitempty"`
}

// PricedCart is a quote. The fields are declared in the order they are sent.
type PricedCart struct {
	Currency           string       `json:"currency"`
	Lines              []PricedLine `json:"lines"`
	PricingIntent      Intent       `json:"pricingIntent"`
	CouponCodes        []string     `json:"couponCodes"`
	Coupons            []Coupon     `json:"coupons"`
	QuoteHash          string       `json:"quoteHash"`
	ShippingMethodCode *string      `json:"shippingMethodCode"`
	PointsDiscount     int64        `json:"pointsDiscount"`
	Subtotal           int64        `json:"subtotal"`
	DiscountTotal      int64        `json:"discountTotal"`
	ShippingTotal      int64        `json:"shippingTotal"`
	TaxTotal           int64        `json:"taxTotal"`
	GrandTotal         int64        `json:"grandTotal"`
	Unavailable        []string     `json:"unavailable"` // SKUs
	Coupon             *FirstCoupon `json:"coupon"`
	PointsToEarn       *int64       `json:"pointsToEarn,omitempty"` // an estimate; nil while the programme is off
}

// StockLimited is true for what checkout reserves stock for. A pre-order or a digital product is never limited.
func StockLimited(isPreOrder bool, fulfillmentType string) bool {
	return !isPreOrder && fulfillmentType == "physical"
}

type variant struct {
	name, productID, fulfillment string
	prices                       money.VariantPrices
	enabled                      bool
	shipDate                     *time.Time
	shipDateLabel                *string
	backorderLabel               *string
	productName, productSlug     *string
	image                        *string
	stock                        stock.Quantities
}

// loadVariants reads prices and stock live. Nothing here may be cached or taken from a search index. A variant without a
// stock row has none.
func loadVariants(ctx context.Context, tx *tenancy.Tx, items []Item) (map[string]*variant, []string, error) {
	found, productIDs := map[string]*variant{}, []string{}
	if len(items) == 0 {
		return found, productIDs, nil
	}
	skus := make([]string, len(items))
	for i, it := range items {
		skus[i] = it.SKU
	}
	rows, err := tx.Query(ctx, `SELECT v.sku, v.name, v.price, v.product_id::text, v.sale_price, v.is_pre_order, v.ship_date,
		CASE WHEN jsonb_typeof(v.metafields->'shipDateLabel') = 'string' THEN nullif(v.metafields->>'shipDateLabel', '') END,
		v.pre_order_price, v.enabled AND EXISTS (SELECT 1 FROM product p WHERE p.id = v.product_id AND p.status = 'active' AND p.deleted_at IS NULL), v.fulfillment_type::text,
		(SELECT p.name FROM product p WHERE p.id = v.product_id), (SELECT p.slug FROM product p WHERE p.id = v.product_id),
		coalesce(k.on_hand, 0), coalesce(k.incoming, 0), coalesce(k.allocated, 0), v.backorder_label,
		coalesce(
		  (SELECT a.path FROM variant_asset va JOIN asset a ON a.id = va.asset_id WHERE va.variant_id = v.id ORDER BY va.position, a.id LIMIT 1),
		  (SELECT a.path FROM product p JOIN asset a ON a.id = p.featured_asset_id WHERE p.id = v.product_id))
		FROM product_variant v LEFT JOIN stock k ON k.variant_id = v.id
		WHERE v.sku = ANY($1::text[]) AND v.deleted_at IS NULL`, skus)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var v variant
		var sku string
		if err := rows.Scan(&sku, &v.name, &v.prices.Price, &v.productID, &v.prices.SalePrice, &v.prices.IsPreOrder, &v.shipDate, &v.shipDateLabel,
			&v.prices.PreOrderPrice, &v.enabled, &v.fulfillment, &v.productName, &v.productSlug, &v.stock.OnHand, &v.stock.Incoming, &v.stock.Allocated,
			&v.backorderLabel, &v.image); err != nil {
			return nil, nil, err
		}
		found[sku] = &v
		productIDs = append(productIDs, v.productID)
	}
	return found, productIDs, rows.Err()
}

func isoTime(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := t.UTC().Truncate(time.Millisecond).Format("2006-01-02T15:04:05.000Z")
	return &s
}

func describe(it Item, v *variant, rule money.VariantPriceRule) PricedLine {
	l := PricedLine{SKU: it.SKU, Name: "(unavailable)", Quantity: it.Quantity}
	if v == nil {
		return l
	}
	l.Name, l.UnitPrice, l.productID = v.name, money.SelectUnitPrice(v.prices, rule), v.productID
	l.IsPreOrder, l.ShipDate, l.ShipDateLabel = v.prices.IsPreOrder, isoTime(v.shipDate), v.shipDateLabel
	l.Image, l.ProductName, l.ProductSlug = v.image, v.productName, v.productSlug
	l.Available = v.enabled
	if StockLimited(v.prices.IsPreOrder, v.fulfillment) {
		sellable, shipsNow := v.stock.Sellable(), v.stock.ShipsNow()
		l.AvailableQuantity, l.ShipsNowQuantity = &sellable, &shipsNow
		l.Available = v.enabled && sellable >= it.Quantity
		l.Backorder = l.Available && v.stock.LineNeedsBackorder(it.Quantity)
	}
	if l.Backorder && v.backorderLabel != nil {
		if label := stock.NormalizeBackorderLabel(*v.backorderLabel); label != "" {
			l.ShipLabel = &label
		}
	}
	return l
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

// taxOverride is the tax a shipping method states for itself. A nil field leaves the store's rule in place.
type taxOverride struct {
	rate      *int64
	inclusive *bool
}

func methodTax(calculator json.RawMessage) (t taxOverride, err error) {
	var c map[string]any
	if json.Unmarshal(calculator, &c) != nil { // not an object: it states nothing
		return t, nil
	}
	switch v := c["taxRate"].(type) {
	case nil:
	case float64:
		n, ok := jsnum.SafeInteger(v)
		if !ok {
			return t, fmt.Errorf("Shipping tax rate must fit integer cents")
		}
		t.rate = &n
	default:
		return t, fmt.Errorf("Shipping tax rate must fit integer cents")
	}
	if v, ok := c["taxInclusive"].(bool); ok {
		t.inclusive = &v
	}
	return t, nil
}

func enabledMethod(ctx context.Context, tx *tenancy.Tx, code string) (*shipping.Method, error) {
	var m shipping.Method
	err := tx.QueryRow(ctx, "SELECT id::text, code, name, calculator FROM shipping_method WHERE code = $1 AND enabled = true LIMIT 1", code).
		Scan(&m.ID, &m.Code, &m.Name, &m.Calculator)
	if tenancy.NoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// priceable refuses amounts beyond the integer columns before the pricing stack fails on them. The total is taken before
// discounts, as the stack checks it, plus shipping. Floats, because a stored quantity times a price can pass int64.
func priceable(in *money.StackInput) error {
	gross := func(net float64, inclusive bool, bps int64) float64 {
		if inclusive {
			return jsnum.Round(net)
		}
		return jsnum.Round(float64(net * (1 + float64(bps)/10000)))
	}
	total := gross(float64(in.Shipping), in.ShippingIncludesTax, in.ShippingTaxRateBps)
	for _, l := range in.Lines {
		if l.Quantity > MaxLineQuantity { // the pricing stack holds one number per unit, whatever the price
			return lineTooLong()
		}
		listed := float64(float64(l.UnitListPrice) * float64(l.Quantity))
		total += gross(listed, l.PriceIncludesTax, l.TaxRateBps)
		if listed > money.MaxCents {
			return tooMuch("cart line total is too large")
		}
	}
	if total > money.MaxCents {
		return tooMuch("cart total is too large")
	}
	return nil
}

// PriceCart is the one place a cart is priced: the estimate, the stored cart, every change to it and the conflict bodies
// of checkout all use it. It reads only. A *money.StackError is an outcome the shopper can act on.
func (s *Service) PriceCart(ctx context.Context, tx *tenancy.Tx, st *Store, items []Item, o PriceOptions) (*PricedCart, error) {
	p, _, err := s.price(ctx, tx, st, items, o)
	return p, err
}

func (s *Service) price(ctx context.Context, tx *tenancy.Tx, st *Store, items []Item, o PriceOptions) (*PricedCart, *auth.Customer, error) {
	variants, productIDs, err := loadVariants(ctx, tx, items)
	if err != nil {
		return nil, nil, err
	}
	rule := money.VariantPriceRuleFromConfig(st.Config)
	out := &PricedCart{Currency: st.Currency, Lines: make([]PricedLine, len(items)), PricingIntent: o.Intent, CouponCodes: []string{}, Coupons: []Coupon{}, Unavailable: []string{}}
	if out.PricingIntent == "" {
		out.PricingIntent = Preview
	}
	var matched []promotions.Line
	for i, it := range items {
		v := variants[it.SKU]
		out.Lines[i] = describe(it, v, rule)
		if !out.Lines[i].Available {
			out.Unavailable = append(out.Unavailable, it.SKU)
		}
		if v != nil {
			matched = append(matched, promotions.Line{Quantity: it.Quantity, ProductID: &v.productID})
		}
	}
	codes, err := money.CanonicalCouponCodes(o.CouponCodes)
	if err != nil {
		return nil, nil, err
	}
	var customer *auth.Customer
	if o.Token != "" {
		if customer, err = s.auth.ResolveCustomer(ctx, tx, o.Token, auth.RenewNever); err != nil {
			return nil, nil, err
		}
	}
	facts, err := promotions.LoadMatchFacts(ctx, tx, productIDs)
	if err != nil {
		return nil, nil, err
	}
	taxRate := int64(st.TaxRate)
	if o.ShipCountry != "" {
		zones, err := taxZones(ctx, tx)
		if err != nil {
			return nil, nil, err
		}
		taxRate = money.ResolveTaxRate(zones, o.ShipCountry, taxRate)
	}
	in := promotions.Input{CustomerEmail: o.CustomerEmail, SelectedCreditOnly: o.Intent == Checkout, Now: s.nowMS(), Stack: money.StackInput{
		CouponCodes: codes, Phase: "AddingItems", Currency: st.Currency, PricesIncludeTax: st.TaxInclusive, Shipping: o.Shipping, ShippingIncludesTax: st.TaxInclusive,
		CouponContext: money.StackCouponContext{ActiveVerifications: []string{}, Items: promotions.CouponItems(matched, facts)}}}
	if st.ShippingTaxable {
		in.Stack.ShippingTaxRateBps = taxRate
	}
	if customer != nil {
		in.CustomerID, in.CustomerEmail, in.Stack.CouponContext.ActiveVerifications = customer.ID, customer.Email, customer.ActiveVerifications
	}
	if o.ShippingMethodCode != "" {
		method, err := enabledMethod(ctx, tx, o.ShippingMethodCode)
		if err != nil {
			return nil, nil, err
		}
		if method != nil {
			out.ShippingMethodCode = &method.Code
			if string(method.Calculator) != "null" {
				if in.Stack.Shipping, err = shipping.Rate(method.Calculator); err != nil {
					return nil, nil, err
				}
				tax, err := methodTax(method.Calculator)
				if err != nil {
					return nil, nil, err
				}
				if tax.rate != nil {
					in.Stack.ShippingTaxRateBps = *tax.rate
				}
				if tax.inclusive != nil {
					in.Stack.ShippingIncludesTax = *tax.inclusive
				}
			}
		}
	}
	var earning []money.EarningLine
	for _, l := range out.Lines {
		if l.Available {
			in.Stack.Lines = append(in.Stack.Lines, money.StackLine{Key: fmt.Sprintf("%d:%s", len(in.Stack.Lines), l.SKU), Quantity: l.Quantity, PlacedQuantity: l.Quantity,
				UnitListPrice: l.UnitPrice, PriceIncludesTax: st.TaxInclusive, TaxRateBps: taxRate})
			earning = append(earning, money.EarningLine{ProductID: l.productID, Cents: l.UnitPrice * l.Quantity})
		}
	}
	if err := priceable(&in.Stack); err != nil {
		return nil, nil, err
	}
	totals, err := promotions.Resolve(ctx, tx, in)
	if err != nil {
		return nil, nil, err
	}
	program := money.LoyaltySettingsFromConfig(st.Config)
	if o.RedeemPoints != 0 && customer != nil && customer.EmailVerified {
		points, err := loyalty.Balance(ctx, tx, customer.ID, s.nowMS())
		if err != nil {
			return nil, nil, err
		}
		if plan := money.PlanRedemption(program, o.RedeemPoints, points.Available, totals.Subtotal-totals.DiscountTotal); plan.OK {
			in.Stack.PointsDiscount = plan.DiscountCents
			if totals, err = promotions.Resolve(ctx, tx, in); err != nil {
				return nil, nil, err
			}
		}
	}
	for _, c := range totals.Coupons {
		out.CouponCodes, out.Coupons = append(out.CouponCodes, c.Code), append(out.Coupons, Coupon(c))
	}
	if len(totals.Coupons) > 0 {
		c := totals.Coupons[0]
		out.Coupon = &FirstCoupon{c.Code, c.Applied, c.Reason}
	}
	next := 0
	for i := range out.Lines {
		if l := &out.Lines[i]; l.Available {
			t := totals.Lines[next]
			next++
			l.LineSubtotal, l.LineDiscount, l.LineTotal = t.LineSubtotal, t.LineDiscount, t.LineTotal
		}
	}
	out.QuoteHash, out.PointsDiscount = totals.QuoteHash, totals.PointsDiscount
	out.Subtotal, out.DiscountTotal, out.ShippingTotal, out.TaxTotal, out.GrandTotal = totals.Subtotal, totals.DiscountTotal, totals.ShippingTotal, totals.TaxTotal, totals.GrandTotal
	if program.Enabled {
		// The base checkout uses: merchandise after discounts, without shipping and tax. Checkout decides the real number.
		base := money.EarnableCents(totals.Subtotal, totals.DiscountTotal, taxRate, st.TaxInclusive)
		n := money.PointsEarned(base, program.EarnRatePerDollar) + money.MultiplierBonusPoints(earning, totals.Subtotal, base, program.EarnRatePerDollar, program.ProductMultipliers)
		out.PointsToEarn = &n
	}
	return out, customer, nil
}

// Response is a stored cart with its price.
type Response struct {
	PricedCart
	Token      string  `json:"token"`
	Status     string  `json:"status"`
	Email      *string `json:"email"`
	CustomerID *string `json:"customerId"`
	Revision   int64   `json:"revision"` // to be sent back as expectedRevision
}

// ResponseOptions is what the request adds to a stored cart's own data.
type ResponseOptions struct {
	CouponCodes        []string // nil: the codes stored with the cart
	Token              string
	ShipCountry        string
	Intent             Intent
	ShippingMethodCode string
	RedeemPoints       int64
	Conflict           ConflictCode // set when the cart is read to answer a conflict
}

// CartResponse prices a stored cart. A credit code is as good as money to whoever reads it, so the codes are left out of
// a finished cart and of a customer's cart that someone else is reading.
func (s *Service) CartResponse(ctx context.Context, tx *tenancy.Tx, st *Store, r *Row, o ResponseOptions) (*Response, error) {
	lines, err := items(ctx, tx, r, o.Conflict)
	if err != nil {
		return nil, err
	}
	codes := o.CouponCodes
	if codes == nil {
		codes = r.CouponCodes
	}
	email := ""
	if r.Email != nil {
		email = *r.Email
	}
	priced, caller, err := s.price(ctx, tx, st, lines, PriceOptions{CouponCodes: codes, Intent: o.Intent, ShippingMethodCode: o.ShippingMethodCode,
		RedeemPoints: o.RedeemPoints, Token: o.Token, ShipCountry: o.ShipCountry, CustomerEmail: email})
	if err != nil {
		return nil, err
	}
	if !live(r) || r.CustomerID != nil && (caller == nil || caller.ID != *r.CustomerID) {
		if err := hideCredits(ctx, tx, priced); err != nil {
			return nil, err
		}
	}
	return &Response{PricedCart: *priced, Token: r.Token, Status: r.Status, Email: r.Email, CustomerID: r.CustomerID, Revision: r.Revision}, nil
}

func hideCredits(ctx context.Context, tx *tenancy.Tx, p *PricedCart) error {
	rows, err := tx.Query(ctx, "SELECT code FROM promotion WHERE type = 'account_credit' AND code <> ''")
	if err != nil {
		return err
	}
	defer rows.Close()
	private := map[string]bool{}
	for rows.Next() {
		var code string
		if err := rows.Scan(&code); err != nil {
			return err
		}
		private[jsnum.Lower(code)] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	hidden := func(code string) bool { return private[jsnum.Lower(code)] }
	p.CouponCodes = slices.DeleteFunc(p.CouponCodes, hidden)
	p.Coupons = slices.DeleteFunc(p.Coupons, func(c Coupon) bool { return hidden(c.Code) })
	if p.Coupon != nil && hidden(p.Coupon.Code) {
		p.Coupon = nil
	}
	return nil
}
