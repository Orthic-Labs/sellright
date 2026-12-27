package checkout

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/cart"
	"github.com/Orthic-Labs/sellright/engine/internal/checkout/jsvalue"
	"github.com/Orthic-Labs/sellright/engine/internal/checkoutrules"
	"github.com/Orthic-Labs/sellright/engine/internal/credit"
	"github.com/Orthic-Labs/sellright/engine/internal/legal"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/money"
	"github.com/Orthic-Labs/sellright/engine/internal/policy"
	"github.com/Orthic-Labs/sellright/engine/internal/promotions"
	"github.com/Orthic-Labs/sellright/engine/internal/reservation"
	"github.com/Orthic-Labs/sellright/engine/internal/shipping"
	"github.com/Orthic-Labs/sellright/engine/internal/stock"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

var errCart = conflict("CART_INVALID", "cart is empty, invalid, or already checked out")

func outOfStock(skus []string) *refusal {
	return conflict("OUT_OF_STOCK", "unavailable or out of stock", extra{"skus", skus})
}

func noPoints(reason string) *refusal {
	return conflict("LOYALTY_REDEEM_FAILED", "points could not be redeemed", extra{"reason", reason})
}

// run places the order and turns what stopped it into an answer.
func (s *Service) run(ctx context.Context, c *call) (outcome, error) {
	// Points are locked with the customer's other orders, so the customer has to be known before the locks are planned.
	// They are looked up again under the locks.
	peeked := ""
	if c.redeemPoints != 0 {
		var err error
		if peeked, err = s.sessionCustomerID(ctx, c.st.ID, c.token); err != nil {
			return outcome{}, err
		}
	}
	// The order is named up front, so that its lock set is held before any row of it exists: paying it inside this
	// transaction, and issuing its licences, then runs under the request's own set.
	orderID := newUUID()
	subjects := []locks.Subject{locks.CheckoutSubject{}, locks.OrderSubject{OrderID: orderID}}
	if peeked != "" {
		subjects = append(subjects, locks.LoyaltySubject{CustomerID: peeked})
	}
	var out outcome
	err := s.Locker.WithLockedSet(ctx, c.st.ID, subjects, func(ctx context.Context, tx *tenancy.Tx, held *locks.Held) (err error) {
		out = outcome{}
		a := &attempt{Service: s, call: c, tx: tx, held: held, orderID: orderID, peeked: peeked}
		out, err = a.place(ctx)
		return err
	})
	if err != nil {
		return s.recovered(ctx, c, err)
	}
	if out.replay != nil {
		from := *out.replay
		out = outcome{}
		if out.order, out.refused, err = s.replayLocked(ctx, c, from); err != nil {
			return refusalFor(err)
		}
		if out.order == nil && out.refused == nil {
			if out.refused = errRetry; from.origin == policy.ConvertedCart {
				out.refused = errCart
			}
		}
		return out, nil
	}
	if out.stockChanged && s.StockChanged != nil {
		s.StockChanged(c.st.Slug)
	}
	return out, nil
}

var errRetry = conflict("CHECKOUT_RETRY", "checkout is busy, retry shortly")

// recovered answers an attempt that rolled back.
func (s *Service) recovered(ctx context.Context, c *call, err error) (outcome, error) {
	if c.key != "" && tenancy.SQLState(err) == "23505" {
		// The same request ran twice at once and the unique index let one through. The winner has committed.
		var winner *storedOrder
		if e := s.DB.WithStore(ctx, c.st.ID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
			winner, err = findOrder(ctx, tx, "idempotency_key = $1", c.key)
			return err
		}); e != nil {
			return outcome{}, e
		}
		if winner == nil {
			return outcome{}, err
		}
		order, refused, e := s.replayLocked(ctx, c, replay{winner.id, policy.UniqueViolation})
		if e != nil {
			return refusalFor(e)
		}
		if order == nil && refused == nil {
			return outcome{}, err
		}
		return outcome{order: order, refused: refused}, nil
	}
	return refusalFor(err)
}

// refusalFor is what a refusal that rolled back answers, in the attempt and in a replay alike. An error it does not
// know is returned as it is.
func refusalFor(err error) (outcome, error) {
	var known *refusal
	var pricing *money.StackError
	var stocked *stock.UnavailableError
	var unshippable *shipping.UnavailableError
	var veto *policy.VetoError
	var refused *policy.RefusalError
	var silent *policy.UnavailableError
	var taken *reservation.ConflictError
	switch {
	case errors.As(err, &known):
	case errors.As(err, &pricing):
		known = &refusal{answer: cart.StackError(pricing)}
	case errors.Is(err, locks.ErrUnstable):
		known = errRetry
	case errors.As(err, &stocked):
		known = outOfStock(stocked.SKUs)
	case errors.As(err, &unshippable):
		known = conflict("SHIPPING_UNAVAILABLE", "shipping unavailable", extra{"reason", unshippable.Reason})
	case errors.As(err, &veto):
		state := veto.Veto.Code
		if veto.Veto.State != nil {
			state = *veto.Veto.State
		}
		known = conflict(veto.Veto.Code, veto.Veto.Message, extra{"state", state})
	case errors.As(err, &refused):
		known = policyRefusal(refused.Refusal)
	case errors.As(err, &silent):
		known = conflict("PAYMENT_POLICY_UNAVAILABLE", "payment is temporarily unavailable, retry shortly")
	case errors.As(err, &taken):
		known = conflict("RESERVATION_CONFLICT", "an item in this order is reserved by another order")
	default:
		return outcome{}, err
	}
	return outcome{refused: known}, nil
}

type variant struct {
	stock.Variant
	name, productID string
	prices          money.VariantPrices
	appKey          *string
	backorderLabel  *string
}

type line struct {
	*variant
	id        string
	quantity  int64
	unitPrice int64
	backorder bool
}

// attempt is one run of the transaction. Everything in it belongs to that run: the lock set may run it again.
type attempt struct {
	*Service
	*call
	tx              *tenancy.Tx
	held            *locks.Held
	orderID, peeked string

	row      *cart.Row // nil without a server cart
	items    []cart.Item
	lines    []line
	receipt  *legal.Receipt
	quote    *cart.PricedCart
	taxRate  int64
	method   *shipping.Method
	subtotal int64

	session    *auth.Customer
	customerID *string
	owner      *auth.Customer // whom points are earned for: the session's customer, or the account with the guest's address
	linkedVia  string

	basis  promotions.Input // what promotions are resolved from
	input  money.StackInput // the last priced input
	stack  *money.StackTotals
	totals *money.StackTotals
	// promoted is the promotion the order row names while the policies look at it.
	promoted *string
	program  money.LoyaltySettings
	redeem   *money.RedeemPlan
	points   int64 // spendable
	// A refusal that depends on the discount waits while a policy may still replace the promotion.
	shippingRefused bool
	pointsRefused   string

	code         string
	receiptToken string
	metadata     json.RawMessage
}

func (a *attempt) place(ctx context.Context) (outcome, error) {
	if out, done, err := a.replayed(ctx); done || err != nil {
		return out, err
	}
	if out, done, err := a.loadItems(ctx); done || err != nil {
		return out, err
	}
	stockChanged, no, err := a.reserveLines(ctx)
	if err != nil || no != nil {
		return outcome{refused: no}, err
	}
	if err := a.price(ctx); err != nil {
		return outcome{}, err
	}
	if err := a.insertOrder(ctx); err != nil {
		return outcome{}, err
	}
	replaced, err := a.applyPolicies(ctx)
	if err != nil {
		return outcome{}, err
	}
	if err := a.finishPrice(ctx, replaced); err != nil {
		return outcome{}, err
	}
	paid, giftCard, err := a.settle(ctx)
	if err != nil {
		return outcome{}, err
	}
	out := &placed{Code: a.code, State: "PendingPayment", GrandTotal: a.totals.GrandTotal, DiscountTotal: a.totals.DiscountTotal, GiftCardApplied: giftCard,
		CouponApplied: a.promotionID(replaced) != nil, ReceiptToken: a.receiptToken, PointsDiscount: a.totals.PointsDiscount}
	if paid {
		out.State = "Paid"
	}
	if a.redeem != nil {
		out.PointsRedeemed = a.redeem.Points
	}
	return outcome{order: out, stockChanged: stockChanged}, nil
}

// replayed answers a request whose key already made an order.
func (a *attempt) replayed(ctx context.Context) (out outcome, done bool, err error) {
	if a.key == "" {
		return out, false, nil
	}
	o, err := findOrder(ctx, a.tx, "idempotency_key = $1", a.key)
	switch {
	case err != nil || o == nil:
		return out, false, err
	case a.Policies.HasReplayPolicy():
		out.replay = &replay{o.id, policy.IdempotencyKey}
	case !matches(o.metadata, a.fingerprint):
		out.refused = errPayload
	default:
		out.order, err = again(ctx, a.tx, o)
	}
	return out, true, err
}

// loadItems takes the items of the server cart when the request names one, and never the client's list in its place.
// The cart's row lock holds off every other writer of the cart: of two checkouts of one cart, the second finds it
// converted and gets the first one's order.
func (a *attempt) loadItems(ctx context.Context) (out outcome, done bool, err error) {
	a.items = a.call.items
	token := a.cartRef()
	if token == "" {
		return out, false, nil
	}
	row, err := cart.ByToken(ctx, a.tx, token, true)
	if err != nil {
		return out, false, err
	}
	if row == nil || row.Status == "merged" { // a merged cart's lines moved to another cart: there is no order to resume
		return outcome{refused: errCart}, true, nil
	}
	if row.Status == "converted" {
		var o *storedOrder
		if row.ConvertedOrderID != nil {
			if o, err = findOrder(ctx, a.tx, "id = $1 AND deleted_at IS NULL", *row.ConvertedOrderID); err != nil {
				return out, false, err
			}
		}
		switch {
		case o == nil:
			out.refused = errCart
		case a.Policies.HasReplayPolicy():
			out.replay = &replay{o.id, policy.ConvertedCart}
		default:
			out.order, err = again(ctx, a.tx, o)
		}
		return out, true, err
	}
	// Converting a cart is not an append: the client must name the revision it showed the shopper.
	code, wire, message := cart.ConflictCode(""), "", ""
	switch {
	case a.expectedRevision == nil:
		code, wire, message = cart.RevisionRequired, "REVISION_REQUIRED", "expectedRevision is required for checkout — read the cart and echo its revision"
	case row.Revision != *a.expectedRevision:
		code, wire, message = cart.Stale, "CART_STALE", "cart changed — refresh and retry"
	}
	if code != "" {
		current, err := a.Cart.CartResponse(ctx, a.tx, a.st, row, cart.ResponseOptions{CouponCodes: a.quotedCoupons(), Token: a.token, ShipCountry: a.country(), Intent: cart.Checkout,
			ShippingMethodCode: a.call.method, RedeemPoints: a.redeemPoints, Conflict: code})
		if err != nil {
			return out, false, err
		}
		out.refused = conflict(wire, message, extra{"code", code}, extra{"revision", current.Revision}, extra{"cart", current})
		return out, true, nil
	}
	if a.items, err = cart.Items(ctx, a.tx, row); err != nil {
		return out, false, err
	}
	if len(a.items) == 0 {
		return outcome{refused: errCart}, true, nil
	}
	a.row = row
	return out, false, nil
}

// variants are read by their SKU. One whose product is not published cannot be bought, whoever knows its SKU.
func (a *attempt) variants(ctx context.Context) (map[string]*variant, error) {
	skus := make([]string, len(a.items))
	for i, it := range a.items {
		skus[i] = it.SKU
	}
	rows, err := a.tx.Query(ctx, `SELECT id::text, sku, name, product_id::text, price, sale_price, is_pre_order, pre_order_price,
		enabled AND EXISTS (SELECT 1 FROM product p WHERE p.id = product_id AND p.status = 'active' AND p.deleted_at IS NULL), fulfillment_type::text, app_key, backorder_label
		FROM product_variant WHERE sku = ANY($1::text[]) AND deleted_at IS NULL`, skus)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]*variant{}
	for rows.Next() {
		var v variant
		if err := rows.Scan(&v.ID, &v.SKU, &v.name, &v.productID, &v.prices.Price, &v.prices.SalePrice, &v.prices.IsPreOrder, &v.prices.PreOrderPrice, &v.Enabled, &v.FulfillmentType,
			&v.appKey, &v.backorderLabel); err != nil {
			return nil, err
		}
		v.IsPreOrder = v.prices.IsPreOrder
		out[v.SKU] = &v
	}
	return out, rows.Err()
}

// acceptance verifies the legal acceptance of licensed products. A product whose app has no configured manifest needs
// none. One order carries one receipt, so it can cover one app.
func (a *attempt) acceptance(found map[string]*variant) (*refusal, error) {
	unaccepted := func(message string) *refusal {
		no := conflict("LEGAL_ACCEPTANCE_REQUIRED", message)
		no.answer.Status = 422
		return no
	}
	var manifest *legal.Manifest
	covered := map[string]bool{}
	for _, v := range found {
		if v.appKey == nil || *v.appKey == "" || v.FulfillmentType == nil || !slices.Contains([]string{"license", "update_pass"}, *v.FulfillmentType) {
			continue
		}
		m, err := legal.ManifestForApp(a.st.Config, *v.appKey)
		if err != nil {
			return nil, err
		}
		if m != nil {
			covered[*v.appKey], manifest = true, m
		}
	}
	switch len(covered) {
	case 0:
		return nil, nil
	case 1:
	default:
		return unaccepted("licensed checkout must contain one configured app"), nil
	}
	receipt, err := legal.ReceiptForOrder(manifest, jsvalue.Plain(a.legalAcceptance), time.Now())
	if err != nil {
		return unaccepted(err.Error()), nil
	}
	a.receipt = receipt
	return nil, nil
}

// reserveLines allocates the stock. The refusals before the allocation have written nothing.
func (a *attempt) reserveLines(ctx context.Context) (changed bool, no *refusal, err error) {
	found, err := a.variants(ctx)
	if err != nil {
		return false, nil, err
	}
	bySKU := map[string]*stock.Variant{}
	for sku, v := range found {
		bySKU[sku] = &v.Variant
	}
	wanted := make([]stock.Item, len(a.items))
	for i, it := range a.items {
		wanted[i] = stock.Item(it)
	}
	if unknown := stock.Unknown(wanted, bySKU); len(unknown) > 0 {
		return false, outOfStock(unknown), nil
	}
	if no, err := a.acceptance(found); no != nil || err != nil {
		return false, no, err
	}
	if a.quote, err = a.Cart.PriceCart(ctx, a.tx, a.st, a.items, cart.PriceOptions{CustomerEmail: a.contact(), CouponCodes: a.coupons(a.row), Token: a.token, ShipCountry: a.country(),
		ShippingMethodCode: a.call.method, RedeemPoints: a.redeemPoints, Intent: cart.Checkout}); err != nil {
		return false, nil, err
	}
	if a.quote.GrandTotal <= 0 && slices.ContainsFunc(a.quote.Coupons, func(c cart.Coupon) bool {
		return c.Kind == creditKind && c.AppliedAmount != nil && *c.AppliedAmount > 0
	}) {
		return false, nil, conflict("CREDIT_PAYMENT_UNAVAILABLE", "This credit order needs a payable shipping or tax balance",
			extra{"reason", "PAYABLE_BALANCE_REQUIRED"}, extra{"quote", a.quote}, extra{"quoteHash", a.quote.QuoteHash})
	}
	held, err := stock.Reserve(ctx, a.tx, wanted, bySKU)
	if err != nil {
		return false, nil, err
	}
	// A line that now ships later than the shopper was shown stops the order. One that ships sooner does not.
	if a.backorderSKUs != nil {
		var later []string
		for i, it := range a.items {
			if held.Backorder[i] && !slices.Contains(a.backorderSKUs, it.SKU) && !slices.Contains(later, it.SKU) {
				later = append(later, it.SKU)
			}
		}
		if len(later) > 0 {
			return false, nil, conflict("BACKORDER_CHANGED", "shipping time changed for an item in the cart", extra{"skus", later})
		}
	}
	rule := money.VariantPriceRuleFromConfig(a.st.Config)
	for i, it := range a.items {
		v := found[it.SKU]
		a.lines = append(a.lines, line{variant: v, id: newUUID(), quantity: it.Quantity, unitPrice: money.SelectUnitPrice(v.prices, rule), backorder: held.Backorder[i]})
	}
	return held.Changed, nil, nil
}

const creditKind = "account_credit"

func (a *attempt) policyLines() []policy.CheckoutLine {
	out := make([]policy.CheckoutLine, len(a.lines))
	for i, l := range a.lines {
		out[i] = policy.CheckoutLine{VariantID: l.ID, SKU: l.SKU, ProductID: l.productID, Quantity: l.quantity, UnitPrice: l.unitPrice}
	}
	return out
}

// identify finds whose order this is. A guest's address links the order to the account that has it, which keeps the
// history and the per-customer coupon limits together, but it proves nothing: the link is marked, and verified benefits
// and points need the session.
func (a *attempt) identify(ctx context.Context) (err error) {
	if a.token != "" {
		if a.session, err = a.Auth.ResolveCustomer(ctx, a.tx, a.token, auth.RenewInWindow); err != nil {
			return err
		}
	}
	if a.session != nil {
		a.owner, a.customerID, a.linkedVia = a.session, &a.session.ID, "session"
		return nil
	}
	if a.email == nil {
		return nil
	}
	var known auth.Customer
	err = a.tx.QueryRow(ctx, "SELECT id::text, email, email_verified FROM customer WHERE email = $1 LIMIT 1", a.contact()).Scan(&known.ID, &known.Email, &known.EmailVerified)
	if tenancy.NoRows(err) {
		return nil
	}
	if err == nil {
		a.owner, a.customerID, a.linkedVia = &known, &known.ID, "email_match"
	}
	return err
}

// contactEmail is where the order's mail goes.
func (a *attempt) contactEmail() string {
	if a.session != nil {
		return auth.NormalizeEmail(a.session.Email)
	}
	return a.contact()
}

func (a *attempt) taxZones(ctx context.Context) ([]money.TaxZone, error) {
	rows, err := a.tx.Query(ctx, "SELECT countries, rate, priority FROM tax_zone WHERE enabled = true")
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

// methodTax is the tax a shipping method states for itself, where it does.
func methodTax(calculator json.RawMessage) (rate *int64, inclusive *bool, afterDiscount bool, err error) {
	var c map[string]any
	if json.Unmarshal(calculator, &c) != nil { // not an object: it states nothing
		return nil, nil, false, nil
	}
	if v := c["taxRate"]; v != nil {
		f, ok := v.(float64)
		n := int64(f)
		if !ok || float64(n) != f {
			return nil, nil, false, errors.New("Shipping tax rate must fit integer cents")
		}
		rate = &n
	}
	if v, ok := c["taxInclusive"].(bool); ok {
		inclusive = &v
	}
	return rate, inclusive, c["subtotalBasis"] == "discounted_with_tax", nil
}

// eligible judges the chosen method on the discounted merchandise with tax.
func (a *attempt) eligible(merchandise *money.StackTotals) (bool, error) {
	return shipping.Eligible(a.method.Calculator, shipping.Context{Country: a.country(), Subtotal: a.subtotal, DiscountedSubtotalWithTax: &merchandise.GrandTotal})
}

// price decides everything the order will cost before a policy may change it.
func (a *attempt) price(ctx context.Context) error {
	matched, productIDs := make([]promotions.Line, len(a.lines)), make([]string, len(a.lines))
	physical := false
	for i, l := range a.lines {
		matched[i], productIDs[i] = promotions.Line{Quantity: l.quantity, ProductID: &l.productID}, l.productID
		a.subtotal += l.unitPrice * l.quantity
		physical = physical || l.FulfillmentType != nil && *l.FulfillmentType == "physical"
	}
	facts, err := promotions.LoadMatchFacts(ctx, a.tx, productIDs)
	if err != nil {
		return err
	}
	var shippingAmount int64
	if physical { // anything else ships for nothing and needs no method
		methods, err := shipping.EnabledMethods(ctx, a.tx)
		if err != nil {
			return err
		}
		if a.method, shippingAmount, err = shipping.Choose(methods, a.call.method); err != nil {
			return err
		}
	}
	if err := a.identify(ctx); err != nil {
		return err
	}
	// Before any discount, points or tax, so that a policy's refusal is never hidden behind one of theirs.
	if err := a.Policies.CheckoutEligibility(ctx, a.tx, policy.EligibilityInput{Currency: a.st.Currency, Lines: a.policyLines(), Customer: asPolicyCustomer(a.session),
		Intent: a.intent(), Held: a.held}, a.ext); err != nil {
		return err
	}
	codes, err := money.CanonicalCouponCodes(a.coupons(a.row))
	if err != nil {
		return err
	}
	zones, err := a.taxZones(ctx)
	if err != nil {
		return err
	}
	a.taxRate = money.ResolveTaxRate(zones, a.country(), int64(a.st.TaxRate))
	verified := []string{}
	if a.session != nil {
		verified = a.session.ActiveVerifications
	}
	stack := money.StackInput{CouponCodes: codes, Phase: "AddingItems", Currency: a.st.Currency, PricesIncludeTax: a.st.TaxInclusive, Shipping: shippingAmount,
		ShippingIncludesTax: a.st.TaxInclusive, CouponContext: money.StackCouponContext{ActiveVerifications: verified, Items: promotions.CouponItems(matched, facts)}}
	if a.st.ShippingTaxable {
		stack.ShippingTaxRateBps = a.taxRate
	}
	afterDiscount := false
	if a.method != nil {
		rate, inclusive, basis, err := methodTax(a.method.Calculator)
		if err != nil {
			return err
		}
		if rate != nil {
			stack.ShippingTaxRateBps = *rate
		}
		if inclusive != nil {
			stack.ShippingIncludesTax = *inclusive
		}
		afterDiscount = basis
	}
	for i, l := range a.lines {
		stack.Lines = append(stack.Lines, money.StackLine{Key: lineKey(i, l.SKU), Quantity: l.quantity, PlacedQuantity: l.quantity, UnitListPrice: l.unitPrice,
			PriceIncludesTax: a.st.TaxInclusive, TaxRateBps: a.taxRate})
	}
	a.basis = promotions.Input{Stack: stack, CustomerEmail: a.contactEmail(), Mode: promotions.ModePayment}
	if a.customerID != nil {
		a.basis.CustomerID = *a.customerID
	}
	if a.stack, err = promotions.Resolve(ctx, a.tx, a.basis); err != nil {
		return err
	}
	a.totals = a.stack
	a.promoted = a.promotionID(false)
	a.input = stack
	a.input.CouponCodes, a.input.Promotions = couponCodes(a.stack), a.stack.ResolvedPromotions
	bare := a.input
	bare.Shipping = 0
	discounted, err := money.CalculatePromotionStack(bare)
	if err != nil {
		return err
	}
	if a.method != nil && string(a.method.Calculator) != "null" {
		ok, err := a.eligible(discounted)
		if err != nil {
			return err
		}
		if !ok {
			if !afterDiscount || !a.Policies.HasCheckoutOrderPolicy() {
				return &shipping.UnavailableError{Reason: "not_eligible"}
			}
			a.shippingRefused = true
		}
	}
	a.program = money.LoyaltySettingsFromConfig(a.st.Config)
	if a.redeemPoints != 0 {
		if err := a.planPoints(ctx, discounted); err != nil {
			return err
		}
	}
	return a.reprice()
}

// planPoints decides the redemption. From LockedAvailable on, no other checkout of this customer can read the balance
// until this one ends.
func (a *attempt) planPoints(ctx context.Context, discounted *money.StackTotals) (err error) {
	switch {
	case !a.program.Enabled:
		return noPoints("disabled")
	case a.session == nil || !a.session.EmailVerified:
		return noPoints("not_signed_in")
	case a.session.ID != a.peeked: // the locks were planned for somebody else
		return locks.ErrUnstable
	}
	if a.points, err = a.Loyalty.LockedAvailable(ctx, a.tx, a.session.ID, nowMS()); err != nil {
		return err
	}
	plan := money.PlanRedemption(a.program, a.redeemPoints, a.points, discounted.Subtotal-discounted.DiscountTotal)
	switch {
	case plan.OK:
		a.redeem = &plan
	case (plan.Reason == "nothing_to_discount" || plan.Reason == "below_minimum") && a.Policies.HasCheckoutOrderPolicy():
		a.pointsRefused = plan.Reason
	default:
		return noPoints(plan.Reason)
	}
	return nil
}

// reprice computes the totals of the current input and redemption.
func (a *attempt) reprice() (err error) {
	a.input.PointsDiscount = 0
	if a.redeem != nil {
		a.input.PointsDiscount = a.redeem.DiscountCents
	}
	if a.stack, err = money.CalculatePromotionStack(a.input); err != nil {
		return err
	}
	a.totals = a.stack
	return nil
}

func couponCodes(t *money.StackTotals) []string {
	out := []string{}
	for _, c := range t.Coupons {
		out = append(out, c.Code)
	}
	return out
}

// loyaltyTerms is order.metadata.loyalty: what the order spends and earns, by the programme's terms at this moment. The
// points are posted when the order is paid.
type loyaltyTerms struct {
	RedeemPoints       int64                     `json:"redeemPoints"`
	PointsDiscount     int64                     `json:"pointsDiscount"`
	EarnPoints         int64                     `json:"earnPoints"`
	ExpiryDays         *int64                    `json:"expiryDays"`
	EarnRatePerDollar  int64                     `json:"earnRatePerDollar"`
	ProductMultipliers []money.ProductMultiplier `json:"productMultipliers,omitempty"`
}

func (a *attempt) loyaltyTerms() *loyaltyTerms {
	if !a.program.Enabled && a.redeem == nil {
		return nil
	}
	t := &loyaltyTerms{PointsDiscount: a.totals.PointsDiscount, ExpiryDays: a.program.ExpiryDays, EarnRatePerDollar: a.program.EarnRatePerDollar, ProductMultipliers: a.program.ProductMultipliers}
	if a.redeem != nil {
		t.RedeemPoints = a.redeem.Points
	}
	if a.program.Enabled && a.owner != nil && a.earns() {
		base := money.EarnableCents(a.totals.Subtotal, a.totals.DiscountTotal, a.taxRate, a.st.TaxInclusive)
		var earning []money.EarningLine
		for _, l := range a.lines {
			earning = append(earning, money.EarningLine{ProductID: l.productID, Cents: l.unitPrice * l.quantity})
		}
		t.EarnPoints = money.PointsEarned(base, a.program.EarnRatePerDollar) +
			money.MultiplierBonusPoints(earning, a.totals.Subtotal, base, a.program.EarnRatePerDollar, a.program.ProductMultipliers)
	}
	return t
}

// earns reports whether the order will belong to the account it is linked to.
func (a *attempt) earns() bool {
	b, err := json.Marshal(orderMetadata{LinkedVia: a.linkedVia, Contact: contact{a.contactEmail()}})
	return err == nil && auth.CustomerOwnsOrder(a.owner, a.customerID, b)
}

type contact struct {
	Email string `json:"email"`
}

type orderMetadata struct {
	LinkedVia     string                     `json:"linked_via,omitempty"` // session | email_match
	Contact       contact                    `json:"contact"`
	TaxInclusive  bool                       `json:"taxInclusive"`
	Fingerprint   string                     `json:"checkoutFingerprint"`
	LegalReceipt  *legal.Receipt             `json:"legal_acceptance,omitempty"`
	Loyalty       *loyaltyTerms              `json:"loyalty,omitempty"`
	Attribution   *checkoutrules.Attribution `json:"attribution,omitempty"`
	AdvertMatches *checkoutrules.AdMatch     `json:"adMatch,omitempty"`
}

// holdCredit reserves the store credit the price counted on. A credit somebody else took meanwhile is a changed quote.
func (a *attempt) holdCredit(ctx context.Context, replaced bool) error {
	c := a.totals.SelectedCredit
	if c == nil || c.AppliedAmount <= 0 {
		return nil
	}
	if _, err := a.tx.Exec(ctx, `UPDATE "order" SET grand_total = $2 WHERE id = $1`, a.orderID, a.totals.GrandTotal); err != nil {
		return err
	}
	resolve := func(change func(*promotions.Input)) (*money.StackTotals, error) {
		in := a.basis
		in.Stack.PointsDiscount, in.Stack.Adjustments = a.input.PointsDiscount, a.input.Adjustments
		change(&in)
		return promotions.Resolve(ctx, a.tx, in)
	}
	_, err := a.Credit.Reserve(ctx, a.tx, a.orderID, c.AccountID, c.AppliedAmount, time.Time{})
	var gone *credit.Error
	if errors.As(err, &gone) && gone.Code == credit.Unavailable {
		refreshed, err := resolve(func(*promotions.Input) {})
		if err != nil {
			return err
		}
		return a.quoteChanged(refreshed)
	}
	if err != nil || replaced {
		return err
	}
	// The price the order is kept with is the one payment will compute again: with the credit already held.
	held, err := resolve(func(in *promotions.Input) {
		in.Mode, in.OrderID, in.Stack.Phase = promotions.ModeQuote, a.orderID, "ArrangingPayment"
	})
	if err != nil {
		return err
	}
	a.input.CouponCodes, a.input.Phase, a.input.Promotions, a.totals = couponCodes(held), "ArrangingPayment", held.ResolvedPromotions, held
	return nil
}

// quoteChanged shows the shopper the new price. Everything written so far is undone.
func (a *attempt) quoteChanged(t *money.StackTotals) *refusal {
	q := *a.quote
	q.Lines = slices.Clone(q.Lines)
	for i := range min(len(q.Lines), len(t.Lines)) {
		l := t.Lines[i]
		q.Lines[i].UnitPrice, q.Lines[i].Quantity = l.UnitPrice, l.Quantity
		q.Lines[i].LineSubtotal, q.Lines[i].LineDiscount, q.Lines[i].LineTotal = l.LineSubtotal, l.LineDiscount, l.LineTotal
	}
	q.Subtotal, q.DiscountTotal, q.TaxTotal, q.ShippingTotal, q.GrandTotal, q.PointsDiscount = t.Subtotal, t.DiscountTotal, t.TaxTotal, t.ShippingTotal, t.GrandTotal, t.PointsDiscount
	q.CouponCodes, q.Coupons, q.QuoteHash = couponCodes(t), []cart.Coupon{}, t.QuoteHash
	for _, c := range t.Coupons {
		q.Coupons = append(q.Coupons, cart.Coupon(c))
	}
	extras := []extra{{"quote", q}, {"quoteHash", q.QuoteHash}}
	if a.row != nil {
		extras = append(extras, extra{"revision", a.row.Revision})
	}
	return conflict("QUOTE_CHANGED", "price changed — review refreshed quote before paying", extras...)
}
