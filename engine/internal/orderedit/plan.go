// Package orderedit changes placed orders: lines, coupons, shipping, adjustments and addresses, with the balance that
// follows. An edit is planned in one pass over stored facts, shown to the admin, and planned again under locks when it is
// committed; it is refused when anything the admin saw has moved since.
package orderedit

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/credit"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/money"
	"github.com/Orthic-Labs/sellright/engine/internal/orders"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/promotions"
	"github.com/Orthic-Labs/sellright/engine/internal/shipping"
	"github.com/Orthic-Labs/sellright/engine/internal/stock"
	"github.com/Orthic-Labs/sellright/engine/internal/storedrow"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

type stockCheck struct {
	SKU       string `json:"sku"`
	Name      string `json:"name"`
	VariantID string `json:"variantId"`
	Delta     int64  `json:"delta"`
	Available *int64 `json:"available"`
	OK        bool   `json:"ok"`
}

type balance struct {
	NewGrandTotal int64 `json:"newGrandTotal"`
	Settled       int64 `json:"settled"`
	Refunded      int64 `json:"refunded"`
	NetPaid       int64 `json:"netPaid"`
	EditRefunded  int64 `json:"editRefunded"` // given back by earlier edits; the grand total already lacks it
	AmountDue     int64 `json:"amountDue"`    // above zero the customer owes, below zero the store does
}

type refundable struct {
	ID        string `json:"id"`
	Method    string `json:"method"`
	Amount    int64  `json:"amount"`
	Available int64  `json:"available"`
}

type shippingPlan struct {
	Amount     int64   `json:"amount"`
	Base       int64   `json:"base"`
	Override   bool    `json:"override"`
	MethodCode *string `json:"methodCode"`
	MethodName *string `json:"methodName"`
}

type addressChange struct {
	Shipping struct {
		Changed        bool `json:"changed"`
		CountryChanged bool `json:"countryChanged"`
	} `json:"shipping"`
	Billing struct {
		Changed bool `json:"changed"`
	} `json:"billing"`
}

type stockDelta struct {
	variantID string
	units     int64 // above zero reserves, below zero releases
}

func (d stockDelta) MarshalJSON() ([]byte, error) { return jsonx.Marshal([]any{d.variantID, d.units}) }

func (d *stockDelta) UnmarshalJSON(b []byte) error {
	return json.Unmarshal(b, &[]any{&d.variantID, &d.units})
}

type plan struct {
	options       PricingOptions
	order         *orderRow
	working       *workingOrder
	before, after orderView
	diffs         []lineDiff
	totals        money.MoneyTotals
	perLine       []money.ProjectedLine // one per working line, in its order
	stock         []stockCheck
	deltas        []stockDelta
	balance       balance
	refundable    []refundable
	promotion     *promotionRow
	shipping      shippingPlan
	address       addressChange
	variants      map[string]*Variant
	variantList   []*Variant
	isPreOrder    bool
	store         *storeRow
	recipient     *string
	taxRate       int64
	taxInclusive  bool
	stack         *money.EditStackCandidate
	lines         []lineRow
	removed       []removedUnit
	fingerprint   string
	importedBasis json.RawMessage
	legacy        *money.OrderPricingSnapshot
	acceptance    string
	credit        *creditPlan
}

// Imported orders record the state they had at the source. It decides, not the fulfilment derived from it.
func importedRefusal(m *orderMeta, planning bool) error {
	if m.vendure == nil {
		return nil
	}
	state, _ := m.state.(string)
	switch state {
	case "Cancelled":
		return conflict("ORDER_NOT_EDITABLE", "This imported order is cancelled; it cannot be edited.")
	case "Refunded", "PartiallyRefunded", "PaymentSettled", "PartiallyShipped", "Shipped", "PartiallyDelivered", "PaymentAuthorized":
		return nil
	case "Delivered":
		if planning {
			return conflict("ORDER_NOT_EDITABLE", "This imported order was delivered; its pricing cannot be edited.")
		}
		return nil
	}
	if planning {
		return conflict("ORDER_SOURCE_STATE_REQUIRES_RECONCILIATION", "Reconcile this imported order’s source state before editing its pricing.")
	}
	return nil
}

func editable(state string, ops []Op) error {
	switch state {
	case string(orderstate.Cancelled):
		return conflict("ORDER_NOT_EDITABLE", "a cancelled order cannot be edited")
	case string(orderstate.PendingPayment), string(orderstate.Paid), string(orderstate.PartiallyRefunded):
		return nil
	case string(orderstate.Refunded):
		if addressOnly(ops) {
			return nil
		}
	}
	return conflict("ORDER_NOT_EDITABLE", "a "+state+" order cannot be edited (only its address can)")
}

func unreconciled() error {
	return conflict("IMPORTED_FINANCIAL_RECONCILIATION_REQUIRED", "Imported financial history requires reconciliation before changing money.")
}

const heldCredit = "SELECT 1 FROM account_credit_transaction WHERE store_id = $1 AND order_id = $2 AND kind = 'RESERVE' AND status = 'PENDING'"

type snapshotHead struct {
	Version  float64         `json:"version"`
	Kind     string          `json:"kind"`
	Ordinary json.RawMessage `json:"ordinary"`
	Origin   json.RawMessage `json:"origin"`
	Totals   struct {
		PointsDiscount int64 `json:"pointsDiscount"`
	} `json:"totals"`
	Capture struct {
		Totals struct {
			PointsDiscount int64 `json:"pointsDiscount"`
		} `json:"totals"`
	} `json:"capture"`
	Credit struct {
		PromotionID string `json:"promotionId"`
	} `json:"credit"`
	AccountSource struct {
		PromotionID string `json:"promotionId"`
	} `json:"accountSource"`
	SelectedCredit *struct {
		PromotionID string `json:"promotionId"`
	} `json:"selectedCredit"`
}

func headOf(snapshot json.RawMessage) (h snapshotHead) {
	_ = json.Unmarshal(snapshot, &h)
	return h
}

// protected reports an order whose saved pricing this engine cannot carry through an edit. It only decides that; the plan
// proves the prices of the rest.
func protected(ctx context.Context, tx *tenancy.Tx, o *orderRow, coupons []string) (bool, error) {
	priced := !isNull(o.PricingSnapshot)
	if !priced && o.imported() && !o.meta.editBasis {
		return true, nil
	}
	head := headOf(o.PricingSnapshot)
	if priced && head.Version != 1 && head.Version != 2 {
		return true, nil
	}
	if held, err := exists(ctx, tx, heldCredit, tx.StoreID(), o.ID); err != nil || held {
		return held, err
	}
	ledger, err := exists(ctx, tx, "SELECT 1 FROM account_credit_transaction WHERE store_id = $1 AND order_id = $2", tx.StoreID(), o.ID)
	if err != nil {
		return false, err
	}
	basis := o.imported() && o.meta.editBasis
	if ledger && !priced && !basis {
		return true, nil
	}
	retained := ""
	switch {
	case head.Version == 2:
		retained = head.Credit.PromotionID
	case money.IsImportedCreditOrigin(o.PricingSnapshot):
		retained = head.AccountSource.PromotionID
	case head.SelectedCredit != nil:
		retained = head.SelectedCredit.PromotionID
	case basis && !priced:
		ids, err := texts(ctx, tx, `SELECT coalesce(a.promotion_id::text, '') FROM account_credit_transaction t LEFT JOIN account_credit a ON a.id = t.account_credit_id AND a.store_id = t.store_id
			WHERE t.store_id = $1 AND t.order_id = $2 AND t.kind = 'REDEEM' AND t.status = 'POSTED'`, tx.StoreID(), o.ID)
		if err != nil {
			return false, err
		}
		if len(ids) == 1 {
			retained = ids[0]
		}
	}
	if ledger && retained == "" {
		return true, nil
	}
	used, err := texts(ctx, tx, "SELECT promotion_id::text FROM promotion_usage WHERE store_id = $1 AND order_id = $2", tx.StoreID(), o.ID)
	if err != nil {
		return false, err
	}
	used = append(used, value(o.PromotionID))
	codes := map[string]bool{}
	for _, c := range append(slices.Clone(o.CouponCodes), coupons...) {
		codes[jsnum.Lower(c)] = true
	}
	rows, err := tx.Query(ctx, "SELECT id::text, code FROM promotion WHERE store_id = $1 AND type = 'account_credit'", tx.StoreID())
	if err != nil {
		return false, err
	}
	defer rows.Close()
	found := false
	for rows.Next() {
		var id string
		var code *string
		if err := rows.Scan(&id, &code); err != nil {
			return false, err
		}
		found = found || id != retained && (slices.Contains(used, id) || code != nil && codes[jsnum.Lower(*code)])
	}
	return found, rows.Err()
}

func unresolvedPayment() error {
	return conflict("PAYMENT_UNRESOLVED", "resolve the pending payment before editing this order")
}

// refundsSettled refuses to edit credited prices while a refund could still change which units carry the credit.
func refundsSettled(ctx context.Context, tx *tenancy.Tx, orderID string) error {
	spent, err := exists(ctx, tx, "SELECT 1 FROM account_credit_transaction WHERE store_id = $1 AND order_id = $2 AND kind = 'REDEEM' AND status = 'POSTED'", tx.StoreID(), orderID)
	if err != nil || !spent {
		return err
	}
	open, err := exists(ctx, tx, `SELECT 1 FROM refund WHERE store_id = $1 AND order_id = $2 AND state <> 'Failed' AND (state <> 'Settled'
		OR metadata->'creditRestoration'->>'status' = 'reconciliation_required' OR metadata->'creditRestoration'->>'state' = 'reconciliation_required'
		OR metadata->'stockEffects'->>'state' = 'pending' OR metadata->'merchandiseCompletion'->>'state' = 'pending')`, tx.StoreID(), orderID)
	if err == nil && open {
		return conflict("REFUND_UNRESOLVED", "Resolve pending merchandise refunds before editing credited pricing.")
	}
	return err
}

// planner carries one planning pass. Each step proves its facts before the next one uses them.
type planner struct {
	*plan
	ctx  context.Context
	tx   *tenancy.Tx
	ops  []Op
	lock bool
	// asStored takes the lines as they lie on disk.
	asStored bool

	methods      []shipping.Method
	rule         money.VariantPriceRule
	initialCodes []string
	adjustments  []adjustmentRow
	adjustRows   []json.RawMessage

	evidence  *credit.Evidence
	sources   []money.PricingSource
	stored    money.MoneyTotals
	native    []money.EditNativeLine
	snapshot  *money.CurrentOrderPricing // nil for an order without proven saved prices
	ordinary  *money.OrderPricingSnapshot
	imported  *money.ImportedEditBasis
	charges   *money.ImportedEditBasis // the source's shipping and surcharges
	creditTag *string                  // the code of the credit the order keeps
	surcharge map[string]*money.SourceCharge

	beforeTaxRate int64
	base          money.StackInput
	items         []money.CouponItem
	bases         []money.EditWorkingLine
	legacyInput   *money.StackInput
	legacyResult  *money.StackTotals
	resolved      *money.StackTotals
	email         string
	beforeShip    *Address
	beforeBill    *Address
	storedMethod  *string
	calculator    json.RawMessage
	override      bool
	methodCode    *string
	baseShipping  int64
	storedBase    int64
}

// planOrderEdit works out what ops do to the order. With lock it is the commit's plan: the caller holds the order's lock
// set, promotions are locked, and a payment that could still be made at the old amount refuses the edit.
func planOrderEdit(ctx context.Context, tx *tenancy.Tx, code string, ops []Op, options PricingOptions, lock bool) (*plan, error) {
	p, err := runPlan(ctx, tx, code, ops, options, lock)
	if err != nil {
		return nil, err
	}
	return p.plan, nil
}

// errLegacy is an order from before saved prices whose stored money its lines do not give.
var errLegacy = unsupported("Stored native pricing cannot be reproduced from complete list-price evidence.")

func runPlan(ctx context.Context, tx *tenancy.Tx, code string, ops []Op, options PricingOptions, lock bool) (*planner, error) {
	p, err := planInOrder(ctx, tx, code, ops, options, lock, false)
	if err == errLegacy {
		// Which line got the odd cent of a discount depended on the order the rows had on disk. Without saved prices that is
		// the only trace of it, so it is tried before the order is refused. The first edit saves its prices.
		p, err = planInOrder(ctx, tx, code, ops, options, lock, true)
	}
	return p, answerable(err)
}

// answerable turns a proof that failed into an answer. The rows can also have changed between two statements of a plan
// that holds no lock.
func answerable(err error) error {
	var stack *money.StackError
	var edited *money.EditStackError
	switch {
	case errors.As(err, &edited):
		return unsupported(edited.Message)
	case errors.As(err, &stack) && stack.Code == money.EditStackBasisInvalid:
		return unsupported(stack.Message)
	case errors.As(err, new(*credit.Error)), errors.As(err, new(*credit.ProofError)):
		return conflict("CREDIT_ALLOCATION_INVALID", "Saved credit evidence does not match this order.")
	}
	return err
}

func planInOrder(ctx context.Context, tx *tenancy.Tx, code string, ops []Op, options PricingOptions, lock, asStored bool) (*planner, error) {
	p := &planner{plan: &plan{options: options, variants: map[string]*Variant{}}, ctx: ctx, tx: tx, ops: ops, lock: lock, asStored: asStored, surcharge: map[string]*money.SourceCharge{}}
	for _, step := range []func() error{p.admit(code), p.load, p.savedPrices, p.nameLines, p.sourceCharges, p.basis, p.legacyPrices, p.carriers, p.coupons, p.price, p.promotions, p.hash, p.holds, p.stockPlan,
		p.owed, p.views} {
		if err := step(); err != nil {
			return nil, err
		}
	}
	return p, nil
}

func (p *planner) admit(code string) func() error {
	return func() error {
		o, err := loadOrder(p.ctx, p.tx, "t.code", code, p.lock)
		if err != nil {
			return err
		}
		if o == nil || o.DeletedAt != nil {
			return refuse(http.StatusNotFound, "ORDER_NOT_FOUND", "order not found")
		}
		p.order = o
		if orderstate.ReconciliationRequired(o.Metadata) {
			return unreconciled()
		}
		if err := importedRefusal(&o.meta, true); err != nil {
			return err
		}
		if err := editable(o.State, p.ops); err != nil {
			return err
		}
		if pending, err := orderstate.HasPendingEdit(p.ctx, p.tx, o.ID); err != nil {
			return err
		} else if pending {
			return conflict("ORDER_EDIT_PENDING", "Resolve the prepared order edit before changing its economics.")
		}
		var coupons []string
		for _, op := range p.ops {
			if op.Kind == opApplyCoupon {
				coupons = append(coupons, *op.Code)
			}
		}
		if refused, err := protected(p.ctx, p.tx, o, coupons); err != nil {
			return err
		} else if refused {
			return unsupported("This order supports address changes only; its saved pricing must remain intact.")
		}
		if !addressOnly(p.ops) {
			if open, err := orderstate.HasUnresolvedPayment(p.ctx, p.tx, o.ID); err != nil {
				return err
			} else if open {
				return unresolvedPayment()
			}
		}
		return nil
	}
}

func (p *planner) load() (err error) {
	ctx, tx, o := p.ctx, p.tx, p.order
	if p.lines, err = loadLines(ctx, tx, o.ID); err != nil {
		return err
	}
	if !p.asStored {
		savedOrder(p.lines, o.PricingSnapshot)
	}
	if p.adjustRows, err = storedrow.Query(ctx, tx, "order_adjustment", "t.order_id = $1 ORDER BY t.created_at, t.id", o.ID); err != nil {
		return err
	}
	if p.adjustments, err = storedrow.Decode[adjustmentRow](p.adjustRows); err != nil {
		return err
	}
	if p.store, err = loadStore(ctx, tx); err != nil {
		return err
	}
	zones, err := taxZones(ctx, tx)
	if err != nil {
		return err
	}
	if p.methods, err = shipping.EnabledMethods(ctx, tx); err != nil {
		return err
	}
	var ids, skus, coupons []string
	for _, l := range p.lines {
		if l.VariantID != nil {
			ids = append(ids, *l.VariantID)
		}
	}
	for _, op := range p.ops {
		if op.Kind == opAdd || op.Kind == opSwap {
			skus = append(skus, op.SKU)
		}
	}
	add := func(rows []*Variant, err error) error {
		for _, v := range rows {
			if p.variants[v.ID] == nil {
				p.variants[v.ID] = v
				p.variantList = append(p.variantList, v)
			}
		}
		return err
	}
	if len(ids) > 0 {
		if err := add(loadVariants(ctx, tx, "t.id = ANY($1::text[]::uuid[])", ids)); err != nil {
			return err
		}
	}
	if len(skus) > 0 {
		if err := add(loadVariants(ctx, tx, "t.sku = ANY($1::text[]) AND t.deleted_at IS NULL", skus)); err != nil {
			return err
		}
	}
	look := &lookups{variants: map[string]*Variant{}, methods: map[string]*shipping.Method{}, rule: money.VariantPriceRuleFromConfig(p.store.config), storeID: tx.StoreID()}
	p.rule = look.rule
	for _, v := range p.variantList {
		look.variants[v.SKU] = v
	}
	for i := range p.methods {
		look.methods[p.methods[i].Code] = &p.methods[i]
	}
	if slices.ContainsFunc(p.ops, func(op Op) bool { return op.Kind == opApplyCoupon }) {
		now := time.Now().Truncate(time.Millisecond)
		if coupons, err = texts(ctx, tx, `SELECT code FROM promotion WHERE store_id = $1 AND enabled = true AND (starts_at IS NULL OR starts_at <= $2) AND (ends_at IS NULL OR ends_at >= $2)
			AND code <> '' AND type <> 'account_credit'`, tx.StoreID(), now); err != nil {
			return err
		}
	}
	slices.Sort(coupons)
	look.coupons = slices.Compact(coupons)

	p.initialCodes = append([]string{}, o.CouponCodes...)
	if len(p.initialCodes) == 0 {
		// What is priced keeps a credit's code; what is shown never does. Without codes the order's one old promotion counts.
		if p.initialCodes, err = legacyCodes(ctx, tx, o); err != nil {
			return err
		}
	}
	w := &workingOrder{CouponCodes: p.initialCodes, Promotion: keepPromotion{"keep"}, Shipping: workingShipping{Kind: "keep"}, Lines: []*workingLine{}, Adjustments: []workingAdjustment{}}
	for i := range p.lines {
		l := &p.lines[i]
		w.Lines = append(w.Lines, &workingLine{Key: l.ID, ID: &l.ID, VariantID: l.VariantID, SKU: l.VariantSKU, Name: l.VariantName, UnitPrice: l.UnitPrice, Quantity: l.Quantity, FulfilledQty: l.FulfilledQty,
			RefundedQty: l.RefundedQty, CancelledQty: l.CancelledQty, EditRemovedQty: &l.EditRemovedQty, Original: &originalLine{l.VariantID, l.VariantSKU, l.VariantName, l.UnitPrice, l.Quantity}})
	}
	for i := range p.adjustments {
		a := &p.adjustments[i]
		w.Adjustments = append(w.Adjustments, workingAdjustment{&a.ID, a.Label, a.Amount})
	}
	if err := w.apply(p.ops, look); err != nil {
		return err
	}
	p.working = w

	p.beforeShip, p.beforeBill = readAddress(o.ShippingAddress), readAddress(o.BillingAddress)
	p.taxRate = money.ResolveTaxRate(zones, countryOf(p.afterShip()), p.store.taxRate)
	p.beforeTaxRate = money.ResolveTaxRate(zones, countryOf(p.beforeShip), p.store.taxRate)
	p.taxInclusive = or(o.meta.taxInclusive, p.store.taxInclusive)

	p.storedBase = or(o.meta.shippingBase, o.ShippingTotal)
	p.baseShipping, p.override, p.methodCode = p.storedBase, o.ShippingOverride, o.ShippingMethodCode
	if p.methodCode == nil {
		p.methodCode = o.meta.methodCode
	}
	p.storedMethod = p.methodCode
	switch w.Shipping.Kind {
	case "method":
		p.calculator, p.override, p.methodCode = w.Shipping.Method.Calculator, false, &w.Shipping.Method.Code
		p.baseShipping, err = shipping.Rate(p.calculator)
	case "custom":
		p.baseShipping, p.override, p.methodCode = *w.Shipping.Amount, true, nil
	case "none":
		p.baseShipping, p.override, p.methodCode = 0, true, nil
	}
	return err
}

func (p *planner) afterShip() *Address {
	if p.working.ShippingAddress != nil {
		return p.working.ShippingAddress
	}
	return p.beforeShip
}

func (p *planner) afterBill() *Address {
	if p.working.BillingAddress != nil {
		return p.working.BillingAddress
	}
	return p.beforeBill
}

// savedPrices proves what the order costs now from its snapshot, its ledger and its edits.
func (p *planner) savedPrices() (err error) {
	ctx, tx, o := p.ctx, p.tx, p.order
	head, origin := headOf(o.PricingSnapshot), money.IsImportedCreditOrigin(o.PricingSnapshot)
	points := o.meta.pointsDiscount
	if origin {
		points = head.Capture.Totals.PointsDiscount
	} else if !isNull(o.PricingSnapshot) {
		points = head.Totals.PointsDiscount
	}
	p.stored = o.totals(points)
	quantities := []money.LineQuantity{}
	for _, l := range p.lines {
		p.native = append(p.native, money.EditNativeLine{Key: l.ID, ID: l.ID, Quantity: l.Quantity})
		quantities = append(quantities, money.LineQuantity{ID: l.ID, Quantity: l.Quantity})
	}
	if err := refundsSettled(ctx, tx, o.ID); err != nil {
		return err
	}
	if p.evidence, err = credit.ReadEvidence(ctx, tx, o.ID); err != nil {
		return err
	}
	if p.sources, err = credit.PricingSources(ctx, tx, o.ID); err != nil {
		return err
	}
	saved := o.PricingSnapshot
	if (isNull(saved) || origin) && o.imported() {
		lines, err := jsonx.Marshal(rowsOf(p.lines, false))
		if err != nil {
			return err
		}
		if p.imported, err = money.ReadImportedEditBasis(o.Metadata, tx.StoreID(), o.ID, o.Currency, lines, p.initialCodes); err != nil {
			return err
		}
		if p.evidence != nil && isNull(saved) {
			if saved = p.evidence.ImportedOrigin; isNull(saved) {
				return conflict("CREDIT_ALLOCATION_INVALID", "Retained imported account/redemption source proof is absent.")
			}
		}
	}
	if isNull(saved) {
		return nil
	}
	in := money.CurrentPricingContext{SnapshotContext: money.SnapshotContext{Currency: o.Currency, OrderLines: quantities, Totals: &p.stored, Mode: money.ModeSettlement}, Sources: p.sources}
	if p.evidence != nil {
		in.Evidence = &p.evidence.CreditEvidence
	}
	if p.snapshot, err = money.ReadCurrentOrderPricingSnapshot(saved, in); err != nil {
		return unsupported("Saved pricing evidence does not match this order.")
	}
	if p.snapshot == nil {
		return nil
	}
	if c := p.snapshot.SelectedCredit; c != nil {
		if p.evidence == nil {
			return conflict("CREDIT_ALLOCATION_INVALID", "Immutable credit redemption proof is absent.")
		}
		if held, err := exists(ctx, tx, heldCredit, tx.StoreID(), o.ID); err != nil {
			return err
		} else if held {
			return conflict("CREDIT_ALLOCATION_INVALID", "Posted redemption has a contradictory pending reserve.")
		}
		err := tx.QueryRow(ctx, "SELECT code FROM promotion WHERE store_id = $1 AND id = $2", tx.StoreID(), c.PromotionID).Scan(&p.creditTag)
		if err != nil && !tenancy.NoRows(err) {
			return err
		}
		if value(p.creditTag) == "" {
			return conflict("CREDIT_ALLOCATION_INVALID", "Retained credit bearer identity is absent.")
		}
	}
	if !slices.Equal(p.snapshot.CouponCodes, p.initialCodes) {
		return unsupported("Saved pricing differs from complete stored coupon membership.")
	}
	return p.matchLines()
}

// matchLines compares the saved prices with the order's lines. Lines are stored net of tax; checkouts used to store them
// in the price basis with no tax, which is accepted only when it is exactly that.
func (p *planner) matchLines() error {
	keys := map[string]string{}
	saved := map[string]money.CurrentPricingLine{}
	for _, l := range p.snapshot.Lines {
		keys[l.OrderLineID], saved[l.OrderLineID] = l.Key, l
	}
	for _, l := range p.lines {
		s := saved[l.ID]
		list := s.NetListUnit()
		subtotal := roundLine(list, s.Quantity)
		native := l.UnitPrice == int64(jsnum.Round(list)) && l.LineSubtotal == subtotal && l.LineDiscount == subtotal-s.LineNet && l.LineTax == s.LineGross-s.LineNet && l.LineTotal == s.LineGross
		old := s.LineNet
		if s.PriceIncludesTax {
			old = s.LineGross
		}
		checkout := l.UnitPrice == s.UnitListPrice && l.LineSubtotal == s.UnitListPrice*s.Quantity && l.LineDiscount == s.UnitListPrice*s.Quantity-old && l.LineTax == 0 && l.LineTotal == old
		if !native && !checkout {
			return unsupported("Saved pricing differs from stored financial lines.")
		}
	}
	for i := range p.native {
		p.native[i].Key = keys[p.native[i].ID]
	}
	for _, l := range p.working.Lines {
		if l.ID != nil {
			l.Key = keys[*l.ID]
		}
	}
	return nil
}

// nameLines keys the new lines. A saved snapshot keeps the keys of lines that were new once, so those are taken.
func (p *planner) nameLines() error {
	used := map[string]bool{}
	for _, l := range p.working.Lines {
		used[l.Key] = used[l.Key] || l.ID != nil
	}
	n := int64(0)
	for _, l := range p.working.Lines {
		if l.ID != nil {
			continue
		}
		for n++; used["new:"+count(n)]; n++ {
		}
		l.Key = "new:" + count(n)
		used[l.Key] = true
	}
	return nil
}

func (p *planner) origin() json.RawMessage {
	if h := headOf(p.snapshot.Snapshot); h.Version == 2 {
		return h.Origin
	}
	return p.snapshot.Snapshot
}

// sourceCharges binds the import's surcharges to their stored adjustments. They keep the source's exact net and gross.
func (p *planner) sourceCharges() error {
	o := p.order
	if p.snapshot != nil {
		raw := p.snapshot.Snapshot
		if h := headOf(raw); h.Version == 2 {
			raw = h.Ordinary
		} else if money.IsImportedCreditOrigin(raw) {
			raw = nil
		}
		if raw != nil {
			if err := json.Unmarshal(raw, &p.ordinary); err != nil {
				return err
			}
		}
	}
	p.charges = p.imported
	if p.charges == nil && o.imported() && o.meta.editBasis {
		var err error
		if p.charges, err = money.ReadImportedEditComponents(o.Metadata, o.Currency); err != nil {
			return err
		}
	}
	bind := func(s money.SourceCharge, amount int64, label *string, message string) error {
		if o.meta.sourceKey == nil {
			return unsupported("Imported surcharge source identity is absent.")
		}
		id := money.MigrationID(p.tx.StoreID(), *o.meta.sourceKey, "order-adjustment", s.SourceID)
		i := slices.IndexFunc(p.adjustments, func(a adjustmentRow) bool { return a.ID == id })
		if i < 0 || p.adjustments[i].Amount != s.Net || s.Net != amount || label != nil && *label != p.adjustments[i].Label {
			return unsupported(message)
		}
		p.surcharge[id] = &s
		return nil
	}
	if p.imported != nil {
		if o.meta.sourceKey == nil {
			return unsupported("Imported surcharge source identity is absent.")
		}
		for _, c := range p.imported.Surcharges {
			if err := bind(money.SourceCharge{SourceID: c.SourceID, SourceDigest: p.imported.Digest, Net: c.Net, Gross: c.Gross}, c.Net, &c.Description, "Stored surcharge differs from retained source getter."); err != nil {
				return err
			}
		}
	} else if p.ordinary != nil {
		for _, a := range p.ordinary.Adjustments {
			if a.SourceSurcharge != nil {
				if err := bind(*a.SourceSurcharge, a.Amount, nil, "Stored surcharge differs from current pricing."); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (p *planner) couponItem(variantID *string, quantity int64, facts map[string]promotions.MatchFacts) (money.CouponItem, bool) {
	v := p.variants[value(variantID)]
	if v == nil {
		return money.CouponItem{}, false
	}
	if _, known := facts[v.ProductID]; !known {
		return money.CouponItem{}, false
	}
	return promotions.CouponItems([]promotions.Line{{Quantity: quantity, ProductID: &v.ProductID}}, facts)[0], true
}

func (p *planner) carrierPriced() bool {
	kind := p.working.Shipping.Kind
	return p.charges != nil || p.ordinary != nil && p.ordinary.RetainedShipping != nil || (kind == "keep" || kind == "method") && (!p.options.Shipping || !p.options.Promotions)
}

// basis gathers what the edited order is priced from.
func (p *planner) basis() error {
	ctx, tx, o := p.ctx, p.tx, p.order
	products := []string{}
	for _, v := range p.variantList {
		products = append(products, v.ProductID)
	}
	facts, err := promotions.LoadMatchFacts(ctx, tx, products)
	if err != nil {
		return err
	}
	verifications := []string{}
	if o.CustomerID != nil {
		err := tx.QueryRow(ctx, "SELECT coalesce(active_verifications, '{}') FROM customer WHERE id = $1 AND store_id = $2", *o.CustomerID, tx.StoreID()).Scan(&verifications)
		if err != nil && !tenancy.NoRows(err) {
			return err
		}
	}
	if p.recipient, err = recipient(ctx, tx, o); err != nil {
		return err
	}
	p.email = value(p.recipient)
	p.items = []money.CouponItem{}
	for _, l := range p.working.Lines {
		item, ok := p.couponItem(l.VariantID, l.Quantity, facts)
		if !ok {
			return unsupported("Promotion line identity cannot be established.", "lineId", l.ID)
		}
		p.items = append(p.items, item)
	}
	if !p.carrierPriced() && p.working.Shipping.Kind == "keep" && !p.override {
		i := slices.IndexFunc(p.methods, func(m shipping.Method) bool { return sameText(&m.Code, p.storedMethod) })
		if i < 0 && p.storedBase != 0 {
			return unsupported("Shipping requires a mapped current calculator or an explicit amount.")
		}
		p.methodCode, p.baseShipping = nil, 0
		if i >= 0 {
			p.calculator, p.methodCode = p.methods[i].Calculator, &p.methods[i].Code
			if p.baseShipping, err = shipping.Rate(p.calculator); err != nil {
				return err
			}
		}
	}
	tax, storeTax := taxOf(p.calculator), int64(0)
	if p.store.shippingTaxable {
		storeTax = p.taxRate
	}
	adjustments := []money.Adjustment{}
	for _, a := range p.working.Adjustments {
		x := money.Adjustment{Label: &a.Label, Amount: a.Amount}
		if a.ID != nil {
			x.SourceSurcharge = p.surcharge[*a.ID]
		}
		adjustments = append(adjustments, x)
	}
	p.base = money.StackInput{Currency: o.Currency, Phase: "PaymentSettled", PricesIncludeTax: p.taxInclusive, Shipping: p.baseShipping, ShippingTaxRateBps: or(tax.TaxRate, storeTax),
		ShippingIncludesTax: or(tax.TaxInclusive, p.taxInclusive), CouponContext: money.StackCouponContext{ActiveVerifications: verifications, Items: p.items}, PointsDiscount: p.stored.PointsDiscount,
		Adjustments: &adjustments, CouponCodes: []string{}}
	if p.snapshot != nil {
		p.base.PricesIncludeTax = p.snapshot.PricesIncludeTax
	} else if p.imported != nil {
		p.base.PricesIncludeTax = p.imported.PricesIncludeTax
	}
	for _, c := range p.working.CouponCodes {
		if p.creditTag == nil || jsnum.Lower(c) != jsnum.Lower(*p.creditTag) {
			p.base.CouponCodes = append(p.base.CouponCodes, c)
		}
	}
	before := map[string]money.StackLine{}
	for _, l := range p.savedLines() {
		before[l.Key] = l
	}
	moved := countryOf(p.beforeShip) != countryOf(p.afterShip())
	for _, l := range p.working.Lines {
		original, known := before[l.Key]
		untouched := l.Original != nil && !l.repointed() && l.Original.Quantity == l.Quantity
		if untouched && !moved {
			p.bases = append(p.bases, money.EditWorkingLine{Key: l.Key, Quantity: l.Quantity, Change: money.EditUntouched})
			continue
		}
		v := p.variants[value(l.VariantID)]
		if v == nil {
			return unsupported("Current line price cannot be established.", "lineId", l.ID)
		}
		b := &money.StackLine{UnitListPrice: v.unitPrice(p.rule), PriceIncludesTax: p.store.taxInclusive, TaxRateBps: p.taxRate, PlacedQuantity: l.Quantity, PriorAdjustments: &[]money.SignedAdjustment{}}
		switch {
		case untouched:
			b.UnitListPrice, b.PriceIncludesTax = l.UnitPrice, p.taxInclusive
			if known {
				b.UnitListPrice, b.PriceIncludesTax = original.UnitListPrice, original.PriceIncludesTax
			}
		case value(l.CustomPrice):
			b.UnitListPrice = l.UnitPrice
		}
		if known {
			b.PlacedQuantity = max(original.PlacedQuantity, l.Quantity)
		} else if l.Original != nil {
			b.PlacedQuantity = max(l.Original.Quantity, l.Quantity)
		}
		change := money.EditTouched
		if l.ID == nil {
			change = money.EditNew
		}
		p.bases = append(p.bases, money.EditWorkingLine{Key: l.Key, Quantity: l.Quantity, Change: change, Basis: b})
	}
	if p.snapshot != nil || p.imported != nil {
		return nil
	}
	items := []money.CouponItem{}
	for _, l := range p.lines {
		item, ok := p.couponItem(l.VariantID, l.Quantity, facts)
		if !ok {
			return unsupported("Stored promotion line identity cannot be established.")
		}
		items = append(items, item)
	}
	p.legacyInput = &money.StackInput{CouponContext: money.StackCouponContext{ActiveVerifications: verifications, Items: items}}
	return nil
}

// savedLines are the proven prices of the order's lines before the edit.
func (p *planner) savedLines() []money.StackLine {
	switch {
	case p.snapshot != nil:
		out := []money.StackLine{}
		for _, l := range p.snapshot.Lines {
			out = append(out, l.StackLine)
		}
		return out
	case p.imported != nil:
		return p.imported.Lines
	case p.legacyInput != nil:
		return p.legacyInput.Lines
	}
	return nil
}

func (p *planner) resolve(in money.StackInput, mode promotions.Mode) (*money.StackTotals, error) {
	return promotions.Resolve(p.ctx, p.tx, promotions.Input{Stack: in, OrderID: p.order.ID, CustomerID: value(p.order.CustomerID), CustomerEmail: p.email, Mode: mode})
}

// legacyPrices covers orders from before snapshots. A stored unit price is a list price only if pricing the order again
// from it gives every stored line and total.
func (p *planner) legacyPrices() error {
	if p.legacyInput == nil {
		return nil
	}
	in := p.base
	in.CouponContext = p.legacyInput.CouponContext
	in.Shipping, in.CouponCodes = p.storedBase, p.initialCodes
	var tax ownTax
	if i := slices.IndexFunc(p.methods, func(m shipping.Method) bool { return sameText(&m.Code, p.storedMethod) }); i >= 0 {
		tax = taxOf(p.methods[i].Calculator)
	}
	rate, storeTax := p.beforeTaxRate, int64(0)
	if p.store.shippingTaxable {
		storeTax = rate
	}
	in.ShippingTaxRateBps, in.ShippingIncludesTax = or(tax.TaxRate, storeTax), or(tax.TaxInclusive, p.taxInclusive)
	adjustments := []money.Adjustment{}
	for i := range p.adjustments {
		adjustments = append(adjustments, money.Adjustment{Label: &p.adjustments[i].Label, Amount: p.adjustments[i].Amount})
	}
	in.Adjustments = &adjustments
	in.Lines = []money.StackLine{}
	ids := map[string]string{}
	for _, l := range p.lines {
		in.Lines = append(in.Lines, money.StackLine{Key: l.ID, Quantity: l.Quantity, PlacedQuantity: l.Quantity, UnitListPrice: l.UnitPrice, PriceIncludesTax: p.taxInclusive, TaxRateBps: rate})
		ids[l.ID] = l.ID
	}
	result, err := p.resolve(in, promotions.ModeQuote)
	if err != nil {
		return err
	}
	in.Promotions = result.ResolvedPromotions
	projected, err := money.ProjectEditStackLines(&in, result)
	if err != nil {
		return err
	}
	same := result.Subtotal == p.stored.Subtotal && result.DiscountTotal == p.stored.DiscountTotal && result.ShippingTotal == p.stored.ShippingTotal && result.TaxTotal == p.stored.TaxTotal &&
		result.GrandTotal == p.stored.GrandTotal
	for i, l := range p.lines {
		x, old := projected[i], result.Lines[i]
		native := x.UnitPrice == l.UnitPrice && x.LineSubtotal == l.LineSubtotal && x.LineDiscount == l.LineDiscount && x.LineTotal == l.LineTotal && x.LineTax == l.LineTax
		checkout := old.UnitPrice == l.UnitPrice && old.LineSubtotal == l.LineSubtotal && old.LineDiscount == l.LineDiscount && old.LineTotal == l.LineTotal && l.LineTax == 0
		same = same && (native || checkout)
	}
	if !same {
		return errLegacy
	}
	p.legacyInput, p.legacyResult = &in, result
	p.legacy, err = money.BuildOrderPricingSnapshot(in, result, ids)
	return err
}

func (p *planner) afterLines() []money.StackLine {
	before := map[string]money.StackLine{}
	for _, l := range p.savedLines() {
		before[l.Key] = l
	}
	out := []money.StackLine{}
	for _, b := range p.bases {
		l := before[b.Key]
		if b.Basis != nil {
			l = *b.Basis
		}
		l.Key, l.Quantity, l.PriorAdjustments = b.Key, b.Quantity, &[]money.SignedAdjustment{}
		out = append(out, l)
	}
	return out
}

func (p *planner) quote() error {
	in, mode := p.base, promotions.ModeQuote
	in.Lines = p.afterLines()
	if p.lock {
		mode = promotions.ModePayment
	}
	var err error
	p.resolved, err = p.resolve(in, mode)
	return err
}

// carriers prices the edited order once to know what its shipping is judged against, then settles the shipping.
func (p *planner) carriers() error {
	if err := p.quote(); err != nil {
		return err
	}
	at := shipping.Context{Country: countryOf(p.afterShip()), DiscountedSubtotalWithTax: new(int64)}
	for _, l := range p.afterLines() {
		factor, unit := 1+float64(l.TaxRateBps)/10000, float64(l.UnitListPrice)
		switch {
		case p.base.PricesIncludeTax && !l.PriceIncludesTax:
			unit = float64(unit * factor)
		case !p.base.PricesIncludeTax && l.PriceIncludesTax:
			unit /= factor
		}
		at.Subtotal += roundLine(unit, l.Quantity)
	}
	for _, l := range p.resolved.LineSnapshots {
		*at.DiscountedSubtotalWithTax += l.LineGross
	}
	if !p.carrierPriced() {
		if p.calculator == nil {
			return nil
		}
		ok, err := shipping.Eligible(p.calculator, at)
		if err == nil && !ok {
			return conflict("SHIPPING_UNAVAILABLE", "Shipping method is not available for this order.", "code", p.methodCode)
		}
		return err
	}
	source, final, digest, err := p.shippingSource()
	if err != nil {
		return err
	}
	in := carrierInput{digest: digest, source: source, final: final, lines: p.working.Lines, methods: p.methods, options: p.options, context: at, taxInclusive: p.taxInclusive}
	if p.store.shippingTaxable {
		in.taxRateBps = p.taxRate
	}
	switch p.working.Shipping.Kind {
	case "method":
		in.selected = &p.working.Shipping.Method.Code
	case "custom":
		in.custom = p.working.Shipping.Amount
	case "none":
		in.remove = true
	default:
		if p.override && p.options.Shipping && len(source.Carriers) > 0 {
			in.custom = &source.Basis[0].Amount
		}
	}
	retained, err := priceCarriers(in)
	if err != nil {
		return err
	}
	p.baseShipping, p.methodCode = 0, nil
	for _, l := range retained.Lines {
		p.baseShipping += l.Net
	}
	if len(*retained.Carriers) > 0 {
		p.methodCode = (*retained.Carriers)[0].MethodCode
	}
	p.base.RetainedShipping, p.base.Shipping, p.base.ShippingTaxRateBps, p.base.ShippingIncludesTax = retained, p.baseShipping, 0, false
	return p.quote()
}

// shippingSource is the shipping the order has now: its carriers, their list prices and what they finally cost.
func (p *planner) shippingSource() (source *money.ShippingSourceFacts, final []money.ShippingLine, digest string, err error) {
	single := func(basis money.ShippingBasis, total int64) []money.ShippingLine {
		l := money.ShippingLine{SourceID: currentShipping}
		l.Net, l.Gross = roundedPair(float64(total), basis.IncludesTax, basis.TaxRateBps)
		return []money.ShippingLine{l}
	}
	keyOf := map[string]string{}
	for _, l := range p.working.Lines {
		if l.ID != nil {
			keyOf[*l.ID] = l.Key
		}
	}
	switch {
	case p.snapshot != nil:
		var evidence *money.CreditEvidence
		if p.evidence != nil {
			evidence = &p.evidence.CreditEvidence
		}
		source, err = money.CurrentShippingSourceFacts(p.snapshot, evidence, p.sources, &money.ShippingOrderContext{OrderID: p.order.ID, ShippingMethodCode: p.storedMethod})
		if err == nil {
			digest, err = money.CreditPricingSnapshotDigest(p.snapshot.Snapshot)
		}
	case p.charges != nil:
		digest = p.charges.Digest
		source = &money.ShippingSourceFacts{Basis: []money.ShippingBasis{}, Adjustments: map[string]int64{}, Carriers: []money.ShippingCarrier{}}
		for _, c := range p.charges.Shipping {
			source.Basis = append(source.Basis, money.ShippingBasis{SourceID: c.SourceID, Amount: c.ListPrice, IncludesTax: c.IncludesTax, TaxRateBps: c.TaxRateBps})
			source.Adjustments[c.SourceID] = c.Adjustment
			carrier := money.ShippingCarrier{SourceID: c.SourceID, MethodCode: c.MethodCode, LineKeys: []string{}}
			for _, id := range c.OrderLineIDs {
				key, ok := keyOf[id]
				if !ok {
					return nil, nil, "", unsupported("Retained shipping member identity is absent.")
				}
				carrier.LineKeys = append(carrier.LineKeys, key)
			}
			source.Carriers = append(source.Carriers, carrier)
		}
	default: // the order was reproduced in full above
		in := p.legacyInput
		b := money.ShippingBasis{SourceID: currentShipping, Amount: in.Shipping, IncludesTax: in.ShippingIncludesTax, TaxRateBps: in.ShippingTaxRateBps}
		c := money.ShippingCarrier{SourceID: currentShipping, MethodCode: p.storedMethod, LineKeys: []string{}}
		for _, l := range in.Lines {
			c.LineKeys = append(c.LineKeys, l.Key)
		}
		source = &money.ShippingSourceFacts{Basis: []money.ShippingBasis{b}, Adjustments: map[string]int64{currentShipping: p.legacyResult.ShippingTotal - in.Shipping}, Carriers: []money.ShippingCarrier{c}}
		digest, err = money.CreditPricingSnapshotDigest(p.legacy.JSON)
		final = single(b, p.legacyResult.ShippingTotal)
	}
	switch {
	case p.ordinary != nil && p.ordinary.RetainedShippingFinal != nil:
		final = *p.ordinary.RetainedShippingFinal
	case p.ordinary != nil:
		b := p.ordinary.ShippingBasis
		final = single(money.ShippingBasis{IncludesTax: b.IncludesTax, TaxRateBps: b.TaxRateBps}, p.ordinary.Totals.ShippingTotal)
	case p.charges != nil:
		final = []money.ShippingLine{}
		for _, c := range p.charges.Shipping {
			final = append(final, money.ShippingLine{SourceID: c.SourceID, Net: c.Net, Gross: c.Gross})
		}
	}
	return source, final, digest, err
}

func (p *planner) coupons() error {
	for _, op := range p.ops {
		if op.Kind != opApplyCoupon || p.creditTag != nil && jsnum.Lower(*p.creditTag) == jsnum.Lower(*op.Code) {
			continue
		}
		reason, applied := "unavailable", false
		for _, c := range p.resolved.Coupons {
			if jsnum.Lower(c.Code) == jsnum.Lower(*op.Code) {
				if applied = c.Applied; c.Reason != "" {
					reason = c.Reason
				}
				break
			}
		}
		if !applied {
			return conflict("COUPON_INVALID", "Coupon cannot be applied: "+reason, "code", *op.Code)
		}
	}
	return nil
}

func (p *planner) price() error {
	before := money.EditBefore{Currency: p.order.Currency, OrderLines: p.native, Totals: p.stored}
	switch {
	case p.snapshot != nil && p.snapshot.SelectedCredit != nil:
		before.Hash = p.snapshot.QuoteHash
		before.Basis = money.EditBasis{Kind: money.EditBasisCurrent, Lines: p.savedLines(), PricesIncludeTax: p.snapshot.PricesIncludeTax, Hash: before.Hash, SignedHeader: money.IsImportedCreditOrigin(p.origin())}
	case p.snapshot != nil:
		before.Hash, before.Basis = p.snapshot.QuoteHash, money.EditBasis{Kind: money.EditBasisSnapshot, Snapshot: p.snapshot.Snapshot}
	case p.imported != nil:
		before.Hash = p.imported.Fingerprint
		before.Basis = money.EditBasis{Kind: money.EditBasisImported, Lines: p.imported.Lines, PricesIncludeTax: p.imported.PricesIncludeTax, Hash: before.Hash}
	default:
		before.Hash, before.Basis = p.legacyResult.QuoteHash, money.EditBasis{Kind: money.EditBasisLegacy, Input: p.legacyInput, Result: p.legacyResult}
	}
	in := p.base
	in.Promotions = p.resolved.ResolvedPromotions
	var err error
	if p.stack, err = money.PriceOrderEditStack(before, p.bases, in); err != nil {
		if e := new(money.EditStackError); errors.As(err, &e) {
			return unsupported(e.Message)
		}
		return err
	}
	p.stack.Result.Coupons = p.resolved.Coupons
	if p.perLine, err = money.ProjectEditStackLines(&p.stack.Input, p.stack.Result); err != nil {
		return err
	}
	r := p.stack.Result
	p.totals = money.MoneyTotals{Subtotal: r.Subtotal, DiscountTotal: r.DiscountTotal, ShippingTotal: r.ShippingTotal, TaxTotal: r.TaxTotal, GrandTotal: r.GrandTotal, PointsDiscount: r.PointsDiscount}
	if p.snapshot != nil && p.snapshot.SelectedCredit != nil {
		if err := p.keepCredit(); err != nil {
			return err
		}
	}
	for i, l := range p.working.Lines {
		l.UnitPrice = p.perLine[i].UnitPrice
	}
	return nil
}

func (p *planner) promotions() error {
	for _, a := range p.stack.Result.Applied {
		if a.Kind != "account_credit" {
			row, err := loadPromotion(p.ctx, p.tx, a.PromotionID)
			if row != nil && row.kind != "account_credit" {
				p.promotion = row
			}
			return err
		}
	}
	return nil
}

func (p *planner) hash() error {
	usage, err := storedrow.Query(p.ctx, p.tx, "promotion_usage", "t.store_id = $1 AND t.order_id = $2", p.tx.StoreID(), p.order.ID)
	if err != nil {
		return err
	}
	variants := []json.RawMessage{}
	for _, v := range p.variantList {
		variants = append(variants, v.row)
	}
	facts := map[string]any{"order": p.order.row, "lines": sortedByID(rowsOf(p.lines, true)), "adjustments": p.adjustRows, "couponCodes": p.initialCodes, "usage": sortedByID(usage), "variants": sortedByID(variants)}
	if p.imported != nil && isNull(p.order.PricingSnapshot) && p.order.meta.sourceKey != nil && (p.snapshot == nil || p.snapshot.SelectedCredit == nil) {
		source := members(p.order.meta.vendure)
		var id any
		_ = json.Unmarshal(source["id"], &id)
		if p.importedBasis, err = jsonx.Marshal(map[string]any{"kind": "vendure-order-edit-basis-v1", "storeId": p.tx.StoreID(), "orderId": p.order.ID, "currency": p.order.Currency, "sourceKey": *p.order.meta.sourceKey,
			"sourceOrderId": scalar(id), "editBasisV1": source["editBasisV1"]}); err != nil {
			return err
		}
		facts["importedPricingBasis"] = p.importedBasis
	}
	after := p.stack.AfterHash
	if p.credit != nil {
		if facts["refundPrefixDigest"], err = money.EditRefundsDigest(p.evidence.Refunds, nil); err != nil {
			return conflict("CREDIT_ALLOCATION_INVALID", err.Error())
		}
		if after, err = p.creditHash(); err != nil {
			return err
		}
	}
	if p.fingerprint, err = fingerprint(facts); err != nil {
		return err
	}
	economics, err := fingerprint(map[string]any{"economics": after, "pricingOptions": p.options})
	if err != nil {
		return err
	}
	p.acceptance, err = money.EditAcceptanceHash(p.fingerprint, economics, opsJSON(p.ops))
	return err
}

func inert(o *orderRow, t money.MoneyTotals) bool {
	t.PointsDiscount = 0
	return o.totals(0) == t
}

// holds refuses an edit that a payment under way or an issued licence stands against.
func (p *planner) holds() error {
	if !inert(p.order, p.totals) {
		if addressOnly(p.ops) { // a new country changes the tax
			if open, err := orderstate.HasUnresolvedPayment(p.ctx, p.tx, p.order.ID); err != nil {
				return err
			} else if open {
				return unresolvedPayment()
			}
		}
		if p.lock {
			if open, err := orderstate.HasConfirmableIntent(p.ctx, p.tx, p.order.ID); err != nil {
				return err
			} else if open {
				return conflict("PAYMENT_UNRESOLVED", "an open card payment for the old amount could not be cancelled yet — retry in a moment")
			}
		}
	}
	licensed, err := licensedLines(p.ctx, p.tx, p.order.ID, p.working.Lines)
	if err != nil || len(licensed) == 0 {
		return err
	}
	var skus []string
	for _, l := range p.working.Lines {
		if l.ID != nil && slices.Contains(licensed, *l.ID) {
			skus = append(skus, l.SKU)
		}
	}
	return conflict("LINE_LICENSED", "a line with an issued license cannot be removed, reduced or swapped: "+strings.Join(skus, ", "), "lineIds", licensed)
}

func (p *planner) stockPlan() error {
	move := func(id *string, units int64) {
		v := p.variants[value(id)]
		if v == nil || units == 0 || v.IsPreOrder || v.FulfillmentType != "physical" {
			return
		}
		i := slices.IndexFunc(p.deltas, func(d stockDelta) bool { return d.variantID == v.ID })
		if i < 0 {
			i, p.deltas = len(p.deltas), append(p.deltas, stockDelta{variantID: v.ID})
		}
		p.deltas[i].units += units
	}
	for _, l := range p.lines {
		move(l.VariantID, -open(l.Quantity, l.FulfilledQty, l.CancelledQty))
	}
	for _, l := range p.working.Lines {
		move(l.VariantID, open(l.Quantity, l.FulfilledQty, l.CancelledQty))
	}
	p.deltas = slices.DeleteFunc(p.deltas, func(d stockDelta) bool { return d.units == 0 })
	growing := []string{}
	for _, d := range p.deltas {
		if v := p.variants[d.variantID]; d.units > 0 {
			if !v.Enabled || v.DeletedAt != nil {
				return conflict("VARIANT_UNAVAILABLE", "variant is not available: "+v.SKU, "sku", v.SKU)
			}
			growing = append(growing, v.ID)
		}
	}
	have := map[string]stock.Quantities{}
	if len(growing) > 0 {
		var err error
		if have, err = loadStock(p.ctx, p.tx, growing); err != nil {
			return err
		}
	}
	p.stock = []stockCheck{}
	for _, d := range p.deltas {
		v := p.variants[d.variantID]
		c := stockCheck{SKU: v.SKU, Name: v.Name, VariantID: v.ID, Delta: d.units, OK: d.units <= 0}
		if q, ok := have[v.ID]; ok {
			sellable := q.SellableRaw()
			c.Available, c.OK = &sellable, c.OK || sellable >= d.units
		}
		p.stock = append(p.stock, c)
	}
	return nil
}

// owed compares the new total with the money the order has taken.
func (p *planner) owed() error {
	b := balance{NewGrandTotal: p.totals.GrandTotal}
	var err error
	if p.refundable, b.Settled, err = settledPayments(p.ctx, p.tx, p.order.ID); err != nil {
		return err
	}
	if err := p.tx.QueryRow(p.ctx, "SELECT coalesce(sum(amount), 0)::bigint FROM refund WHERE order_id = $1 AND state <> 'Failed'", p.order.ID).Scan(&b.Refunded); err != nil {
		return err
	}
	b.NetPaid = b.Settled - b.Refunded
	if b.AmountDue, err = orderstate.AmountDue(p.ctx, p.tx, p.order.ID, b.NewGrandTotal); err != nil {
		return err
	}
	b.EditRefunded, err = orderstate.EditRefundedTotal(p.ctx, p.tx, p.order.ID)
	p.balance = b
	return err
}

func (p *planner) views() error {
	o, w := p.order, p.working
	b, a := &p.before, &p.after
	*b = orderView{Totals: totalsView{o.Subtotal, o.DiscountTotal, o.ShippingTotal, o.TaxTotal, o.GrandTotal, 0}, Lines: []lineView{}, Adjustments: []adjustmentView{}, IsPreOrder: o.IsPreOrder,
		Shipping: shippingView{o.ShippingTotal, o.ShippingOverride, p.storedMethod}, ShippingAddress: p.beforeShip, BillingAddress: p.beforeBill}
	t := p.totals
	*a = orderView{Totals: totalsView{t.Subtotal, t.DiscountTotal, t.ShippingTotal, t.TaxTotal, t.GrandTotal, value(p.stack.Result.AdjustmentTotal)}, Lines: []lineView{}, Adjustments: []adjustmentView{},
		Shipping: shippingView{t.ShippingTotal, p.override, p.methodCode}, ShippingAddress: p.afterShip(), BillingAddress: p.afterBill()}
	for i := range p.lines {
		l := &p.lines[i]
		b.Lines = append(b.Lines, lineView{&l.ID, l.VariantSKU, l.VariantName, l.UnitPrice, l.Quantity, l.LineTotal, l.FulfilledQty, l.RefundedQty})
	}
	for _, x := range p.adjustments {
		b.Adjustments = append(b.Adjustments, adjustmentView{x.Label, x.Amount})
		b.Totals.AdjustmentTotal += x.Amount
	}
	if o.PromotionID != nil {
		row, err := loadPromotion(p.ctx, p.tx, *o.PromotionID)
		if err != nil {
			return err
		}
		if row != nil {
			b.Promotion = &promotionView{row.id, row.code}
		}
	}
	if p.promotion != nil {
		a.Promotion = &promotionView{p.promotion.id, p.promotion.code}
	}
	priced := map[string]money.ProjectedLine{}
	for i, l := range w.Lines {
		priced[l.Key] = p.perLine[i]
		a.Lines = append(a.Lines, lineView{l.ID, l.SKU, l.Name, l.UnitPrice, l.Quantity, p.perLine[i].LineTotal, l.FulfilledQty, l.RefundedQty})
		if v := p.variants[value(l.VariantID)]; l.Quantity > 0 && v != nil && v.IsPreOrder {
			p.isPreOrder = true
		}
	}
	for _, x := range w.Adjustments {
		a.Adjustments = append(a.Adjustments, adjustmentView{x.Label, x.Amount})
	}
	a.IsPreOrder = p.isPreOrder
	p.removed = removedUnits(b.Lines, w.Lines, priced)
	p.diffs = diffLines(b.Lines, w.Lines, priced)
	names, err := productNames(p.ctx, p.tx, p.variantList)
	if err != nil {
		return err
	}
	for _, l := range p.lines {
		if value(l.ProductName) != "" {
			names[l.VariantSKU] = *l.ProductName
		}
	}
	for i := range p.diffs {
		p.diffs[i].Name = lineLabel(names[p.diffs[i].SKU], p.diffs[i].Name)
	}
	p.shipping = shippingPlan{Amount: t.ShippingTotal, Base: p.baseShipping, Override: p.override, MethodCode: p.methodCode}
	for i := range p.methods {
		if sameText(&p.methods[i].Code, p.methodCode) {
			p.shipping.MethodName = &p.methods[i].Name
		}
	}
	p.address.Shipping.Changed = !sameAddress(p.beforeShip, a.ShippingAddress)
	p.address.Shipping.CountryChanged = countryOf(p.beforeShip) != countryOf(a.ShippingAddress)
	p.address.Billing.Changed = !sameAddress(p.beforeBill, a.BillingAddress)
	return nil
}

func legacyCodes(ctx context.Context, tx *tenancy.Tx, o *orderRow) ([]string, error) {
	return orders.CouponCodes(ctx, tx, nil, o.PromotionID)
}
