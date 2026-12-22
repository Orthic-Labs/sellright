package money

import (
	"encoding/json"
	"errors"
	"slices"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

const (
	// EditStackCreditUnsupported is an account credit where only ordinary promotions may be priced.
	EditStackCreditUnsupported = "ORDER_EDIT_STACK_CREDIT_UNSUPPORTED"
	EditStackBasisInvalid      = "ORDER_EDIT_STACK_BASIS_INVALID"
)

// EditStackError says why an order's stored prices cannot be edited. The message reaches the admin.
type EditStackError struct{ Code, Message string }

func (e *EditStackError) Error() string { return e.Message }

func editFact(ok bool, message string) {
	if !ok {
		throwErr(&EditStackError{EditStackBasisInvalid, message})
	}
}

func creditFree(ok bool) {
	if !ok {
		throwErr(&EditStackError{EditStackCreditUnsupported, "Account-credit edits require funding-aware integration"})
	}
}

func editCents(v int64, label string, signed bool) {
	least := int64(0)
	if signed {
		least = -MaxCents
	}
	editFact(v >= least && v <= MaxCents, "Invalid "+label)
}

func catchEdit(err *error) {
	malformed(recover(), err)
	var typed *EditStackError
	if *err != nil && !errors.As(*err, &typed) {
		*err = &EditStackError{EditStackBasisInvalid, (*err).Error()}
	}
}

// EditNativeLine ties a pricing key to the stored order line.
type EditNativeLine struct {
	Key      string
	ID       string
	Quantity int64
}

const (
	EditBasisSnapshot = "snapshot"        // a version 1 snapshot without a credit
	EditBasisImported = "imported-source" // prices proven from the import's retained source rows
	EditBasisCurrent  = "current-proof"   // a credited order whose current prices the caller already proved
	EditBasisLegacy   = "legacy"          // no snapshot: Input must reproduce the stored money exactly
)

// EditBasis is the proof of what an order costs before the edit.
type EditBasis struct {
	Kind             string
	Snapshot         json.RawMessage
	Lines            []StackLine
	PricesIncludeTax bool
	Hash             string // the imported source fingerprint, or the hash of the current prices
	SignedHeader     bool
	Input            *StackInput
	Result           *StackTotals
}

type EditBefore struct {
	Basis      EditBasis
	Currency   string
	OrderLines []EditNativeLine
	Totals     MoneyTotals
	Hash       string
}

const (
	EditUntouched = "untouched"
	EditTouched   = "touched"
	EditNew       = "new"
)

// EditWorkingLine is a line after the edit. Basis is its refreshed price, unless the line is untouched.
type EditWorkingLine struct {
	Key      string
	Quantity int64
	Change   string
	Basis    *StackLine
}

// EditStackCandidate is an edited order priced with ordinary promotions only. A retained credit is applied to it later.
type EditStackCandidate struct {
	Input      StackInput
	Result     *StackTotals
	BeforeHash string
	AfterHash  string
}

func editTotals(t MoneyTotals, signedHeader, signedDiscount bool) {
	editCents(t.Subtotal, "stored total", signedHeader)
	editCents(t.DiscountTotal, "stored total", signedHeader || signedDiscount)
	editCents(t.ShippingTotal, "stored total", signedHeader)
	editCents(t.TaxTotal, "stored total", true)
	editCents(t.GrandTotal, "stored total", signedHeader)
	editCents(t.PointsDiscount, "stored total", signedHeader)
}

func (r *StackTotals) money() MoneyTotals {
	return MoneyTotals{Subtotal: r.Subtotal, DiscountTotal: r.DiscountTotal, ShippingTotal: r.ShippingTotal, TaxTotal: r.TaxTotal, GrandTotal: r.GrandTotal, PointsDiscount: r.PointsDiscount}
}

func editCodes(codes []string) {
	editFact(len(canonicalCodes(codes)) == len(codes), "Coupon array must already be canonical")
}

func editLine(l StackLine) {
	editFact(l.Key != "", "Missing logical line key")
	for _, v := range []int64{l.Quantity, l.PlacedQuantity, l.UnitListPrice, l.TaxRateBps} {
		editCents(v, "line basis", false)
	}
	editCents(l.Quantity*l.UnitListPrice, "line subtotal", false)
	for _, a := range l.prior() {
		// Generated actions are calculated again, including those of a removed coupon.
		editFact(a.Kind == "item" && a.PromotionID == "", "Generated promotion adjustment cannot be retained")
		editCents(a.Amount, "prior adjustment", true)
		editFact(a.Amount <= 0 && a.Units != nil && int64(len(*a.Units)) == l.Quantity, "Incomplete prior unit provenance")
		sum := int64(0)
		for _, u := range *a.Units {
			editCents(u, "prior unit", true)
			editFact(u <= 0, "Invalid prior unit sign")
			sum += u
		}
		editFact(sum == a.Amount, "Prior unit sum differs")
	}
}

func editConditionArgs(code string, args []any) {
	named := map[string]string{}
	for _, a := range args {
		named[text(get(a, "name"))] = text(get(a, "value"))
	}
	editFact(len(named) == len(args), "Ambiguous condition arguments")
	amount := func(name string, fallback float64, label string) float64 {
		n := fallback
		if raw, ok := named[name]; ok {
			n = number(raw)
		}
		editFact(isSafeInteger(n) && n >= 0 && n <= MaxCents, "Invalid "+label)
		return n
	}
	if code == "minimum_order_amount" {
		amount("amount", 0, "minimum order condition")
		inclusive, ok := named["taxInclusive"]
		editFact(!ok || inclusive == "true" || inclusive == "false", "Invalid condition tax basis")
		return
	}
	member := map[string]string{"verified_customer": "categories", "at_least_n_in_collections": "collectionIds", "at_least_n_products": "productIds", "at_least_n_with_tags": "tags"}[code]
	raw, ok := named[member]
	if !ok {
		raw = "[]"
	}
	values, ok := parsed(raw).(*jsArray)
	editFact(ok && all(values.items, isString), "Invalid condition member facts")
	if code != "verified_customer" {
		editFact(amount("minimum", 1, "item minimum") > 0, "Invalid item minimum")
	}
}

func editPricing(in *StackInput, itemKeys []string) {
	editCents(in.Shipping, "shipping", in.RetainedShipping != nil)
	editCents(in.ShippingTaxRateBps, "shipping tax rate", false)
	if s := in.RetainedShipping; s != nil {
		editFact(digestShape.MatchString(s.SourceDigest) && slices.Contains([]string{"keep", "revalidate-promotions", "recalculate-keep-promotions"}, s.Mode) && s.Lines != nil, "Incomplete retained shipping basis")
		ids, sum := map[string]bool{}, int64(0)
		for _, l := range s.Lines {
			editFact(l.SourceID != "" && !ids[l.SourceID], "Invalid retained shipping identity")
			ids[l.SourceID] = true
			editCents(l.Net, "source shipping net", true)
			editCents(l.Gross, "source shipping gross", true)
			sum += l.Net
		}
		if s.RepricedBasis != nil || s.Mode == "recalculate-keep-promotions" {
			editFact(s.Mode != "keep", "Unbound repriced shipping basis")
			editFact(s.RepricedBasis != nil && len(*s.RepricedBasis) == len(s.Lines), "Incomplete repriced shipping basis")
			for i, b := range *s.RepricedBasis {
				editFact(b.SourceID == s.Lines[i].SourceID, "Repriced shipping identity differs")
				editCents(b.Amount, "repriced shipping amount", false)
				editCents(b.TaxRateBps, "repriced shipping tax rate", false)
			}
		}
		if s.Carriers != nil {
			editFact(len(*s.Carriers) == len(s.Lines), "Incomplete shipping carrier closure")
			members := map[string]bool{}
			for i, c := range *s.Carriers {
				editFact(c.SourceID == s.Lines[i].SourceID && (c.MethodCode == nil || *c.MethodCode != ""), "Invalid shipping carrier identity")
				for _, key := range c.LineKeys {
					editFact(!members[key] && slices.ContainsFunc(in.Lines, func(l StackLine) bool { return l.Key == key }), "Shipping carrier member closure differs")
					members[key] = true
				}
			}
		}
		editFact(sum == in.Shipping, "Retained shipping sum differs")
	}
	editFact(in.Adjustments != nil, "Missing points/adjustment basis")
	editCents(in.PointsDiscount, "points discount", false)
	charges := map[string]bool{}
	for _, a := range *in.Adjustments {
		editCents(a.Amount, "order adjustment", true)
		if s := a.SourceSurcharge; s != nil {
			editFact(s.SourceID != "" && !charges[s.SourceID] && digestShape.MatchString(s.SourceDigest), "Invalid source surcharge identity")
			charges[s.SourceID] = true
			editCents(s.Net, "source surcharge net", true)
			editCents(s.Gross, "source surcharge gross", true)
			editFact(s.Net == a.Amount, "Source surcharge net differs")
		}
	}
	editCodes(in.CouponCodes)
	keys := map[string]int64{}
	for _, l := range in.Lines {
		editLine(l)
		_, seen := keys[l.Key]
		editFact(!seen, "Duplicate logical line")
		keys[l.Key] = l.Quantity
	}
	seen := map[string]bool{}
	for i, item := range in.CouponContext.Items {
		editFact(item.ProductID != "", "Invalid promotion item facts")
		editCents(item.Quantity, "promotion item quantity", false)
		q, ok := keys[itemKeys[i]]
		editFact(ok && !seen[itemKeys[i]] && q == item.Quantity, "Promotion item identity/quantity differs")
		seen[itemKeys[i]] = true
	}
	editFact(len(seen) == len(in.Lines), "Promotion item line closure differs")
	ids, sequences, codes := map[string]bool{}, map[int64]bool{}, map[string]bool{}
	for _, p := range in.Promotions {
		editFact(p.ID != "", "Missing promotion identity")
		creditFree(p.Kind != "account_credit" && p.Credit == nil)
		editFact(!ids[p.ID] && !sequences[p.Sequence], "Ambiguous promotion sequence")
		ids[p.ID], sequences[p.Sequence] = true, true
		editCents(p.Priority, "promotion priority", true)
		editCents(p.Sequence, "promotion sequence", false)
		conditions := toValue(p.Conditions)
		editFact(isNullish(conditions) || isArray(conditions), "Incomplete promotion facts")
		if p.Code != nil {
			editCodes([]string{*p.Code})
			code := jsnum.Lower(*p.Code)
			editFact(!codes[code], "Ambiguous promotion code")
			codes[code] = true
		}
		if isNullish(conditions) {
			continue
		}
		for _, c := range conditions.(*jsArray).items {
			code, ok := maybe(c, "code").(string)
			editFact(ok, "Invalid promotion condition")
			creditFree(code != "account_credit_eligible" && code != "account_credit_discount")
			args := get(c, "args")
			members, isList := args.(*jsArray)
			editFact(oneOf(code, "minimum_order_amount", "verified_customer", "at_least_n_in_collections", "at_least_n_products", "at_least_n_with_tags") &&
				(isUndefined(args) || isList && all(members.items, func(a any) bool { return isString(maybe(a, "name")) && isString(maybe(a, "value")) })), "Unsupported or malformed promotion condition")
			if members == nil {
				members = list()
			}
			editConditionArgs(code, members.items)
		}
	}
	// A coupon stays on the order after its promotion is gone; it then does nothing. Adding a new code is checked when the
	// promotions are resolved.
}

func editSurcharged(in *StackInput) bool {
	return in.RetainedShipping != nil || in.Adjustments != nil && slices.ContainsFunc(*in.Adjustments, func(a Adjustment) bool { return a.SourceSurcharge != nil })
}

func editResult(in *StackInput, r *StackTotals) {
	editFact(r != nil && r.PricingProfile == PricingProfile, "Incomplete result provenance")
	creditFree(r.SelectedCredit == nil && !slices.ContainsFunc(r.Applied, func(a AppliedPromotion) bool { return a.Kind == "account_credit" }) &&
		!slices.ContainsFunc(r.ResolvedPromotions, func(p ResolvedPromotion) bool { return p.Kind == "account_credit" || p.Credit != nil }))
	editTotals(r.money(), editSurcharged(in), false)
	if s := in.RetainedShipping; s != nil {
		editFact(r.RetainedShippingFinal != nil && len(*r.RetainedShippingFinal) == len(s.Lines), "Retained shipping result closure differs")
		sum := int64(0)
		for i, l := range *r.RetainedShippingFinal {
			editFact(l.SourceID == s.Lines[i].SourceID, "Retained shipping result identity differs")
			editCents(l.Net, "final source shipping net", true)
			editCents(l.Gross, "final source shipping gross", true)
			sum += l.Net
		}
		editFact(sum == r.ShippingTotal, "Retained shipping result total differs")
	} else {
		editFact(r.RetainedShippingFinal == nil, "Unbound retained shipping result")
	}
	if r.AdjustmentTotal != nil {
		editCents(*r.AdjustmentTotal, "adjustment total", true)
	}
	editFact(len(r.Lines) == len(in.Lines) && len(r.LineSnapshots) == len(in.Lines), "Result line closure differs")
	for i, l := range in.Lines {
		s, f := r.Lines[i], r.LineSnapshots[i]
		editFact(f.LineKey == l.Key && s.Quantity == l.Quantity && f.Quantity == l.Quantity, "Result line identity differs")
		for _, v := range []int64{s.UnitPrice, s.LineSubtotal, s.LineDiscount, s.LineTotal, f.LineNet, f.LineGross, f.ProratedUnitPriceWithTax} {
			editCents(v, "result line money", false)
		}
		total := f.LineNet
		if l.PriceIncludesTax {
			total = f.LineGross
		}
		editFact(s.UnitPrice == l.UnitListPrice && s.LineSubtotal == l.UnitListPrice*l.Quantity && s.LineSubtotal-s.LineDiscount == s.LineTotal && s.LineTotal == total,
			"Stored line money differs from authoritative basis")
	}
	editFact(r.QuoteHash == quoteHash(in, r), "Economic hash differs")
}

func editBeforeLines(b *EditBefore) (lines []StackLine, inclusive bool) {
	editFact(currencyShape.MatchString(b.Currency) && digestShape.MatchString(b.Hash), "Missing before economic identity")
	native, ids := map[string]EditNativeLine{}, map[string]bool{}
	for _, l := range b.OrderLines {
		_, seen := native[l.Key]
		editFact(l.Key != "" && uuidShape.MatchString(l.ID) && !seen && !ids[l.ID], "Invalid native line closure")
		editCents(l.Quantity, "stored quantity", false)
		native[l.Key], ids[l.ID] = l, true
	}
	var hash string
	basis := &b.Basis
	switch basis.Kind {
	case EditBasisSnapshot:
		raw := toValue(basis.Snapshot)
		adjustments, _ := maybe(raw, "adjustments").(*jsArray)
		editTotals(b.Totals, truthy(maybe(raw, "retainedShipping")) || adjustments != nil && some(adjustments.items, func(a any) bool { return truthy(maybe(a, "sourceSurcharge")) }), false)
		creditFree(get(raw, "selectedCredit") == nil)
		quantities := make([]LineQuantity, len(b.OrderLines))
		for i, l := range b.OrderLines {
			quantities[i] = LineQuantity{ID: l.ID, Quantity: l.Quantity}
		}
		snap, err := ReadOrderPricingSnapshot(basis.Snapshot, SnapshotContext{Currency: b.Currency, OrderLines: quantities, Totals: &b.Totals, Mode: ModeSettlement})
		if err != nil {
			throwErr(err)
		}
		editFact(snap != nil, "Current snapshot is absent")
		for _, l := range snap.Lines {
			editFact(native[l.Key].ID == l.OrderLineID, "Snapshot logical/native closure differs")
			lines = append(lines, l.StackLine)
		}
		editCodes(snap.CouponCodes)
		for _, l := range lines {
			editLine(l)
		}
		hash, inclusive = snap.QuoteHash, snap.PricesIncludeTax
	case EditBasisCurrent, EditBasisImported:
		// An imported header can hold sums its lines do not explain. The caller proved the stored lines; the header is never
		// repaired by pricing the order as it was again.
		editTotals(b.Totals, basis.Kind == EditBasisImported || basis.SignedHeader, basis.Kind == EditBasisCurrent)
		editFact(digestShape.MatchString(basis.Hash), "Missing current pricing admission")
		lines, hash, inclusive = basis.Lines, basis.Hash, basis.PricesIncludeTax
		for _, l := range lines {
			l.PriorAdjustments = nil
			editLine(l)
		}
	case EditBasisLegacy:
		exact := editSurcharged(basis.Input)
		editTotals(b.Totals, exact, false)
		editFact(basis.Input.Currency == b.Currency, "Before basis currency differs")
		keys := make([]string, len(basis.Input.Lines))
		for i, l := range basis.Input.Lines {
			keys[i] = l.Key
		}
		editPricing(basis.Input, keys)
		editResult(basis.Input, basis.Result)
		again, err := CalculatePromotionStack(*basis.Input)
		if err != nil {
			throwErr(err)
		}
		editFact(again.QuoteHash == basis.Result.QuoteHash && slices.Equal(again.Lines, basis.Result.Lines), "Explicit before basis does not reproduce money")
		editFact(again.money() == b.Totals, "Explicit before basis differs from stored totals")
		lines, hash, inclusive = basis.Input.Lines, again.QuoteHash, basis.Input.PricesIncludeTax
	default:
		editFact(false, "Explicit legacy/imported basis required")
	}
	same := len(lines) == len(b.OrderLines)
	for _, l := range lines {
		n, ok := native[l.Key]
		same = same && ok && n.Quantity == l.Quantity
	}
	editFact(same, "Before line closure differs")
	editFact(hash == b.Hash, "Before economic hash differs")
	return lines, inclusive
}

// PriceOrderEditStack prices an edited order with ordinary promotions. An untouched line keeps the price it was sold at;
// every stored line must be named, a removed one with quantity 0. pricing.Lines is ignored: lines replaces it. Each
// promotion item in pricing belongs to the working line at the same position.
func PriceOrderEditStack(before EditBefore, lines []EditWorkingLine, pricing StackInput) (out *EditStackCandidate, err error) {
	defer catchEdit(&err)
	old, inclusive := editBeforeLines(&before)
	editFact(pricing.PricesIncludeTax == inclusive, "Channel pricing basis cannot change within an edit")
	existing := map[string]StackLine{}
	for _, l := range old {
		existing[l.Key] = l
	}
	seen, keys := map[string]bool{}, make([]string, len(lines))
	stackLines := make([]StackLine, len(lines))
	for i, l := range lines {
		editFact(!seen[l.Key], "Duplicate working line")
		seen[l.Key], keys[i] = true, l.Key
		editCents(l.Quantity, "working quantity", false)
		original, ok := existing[l.Key]
		if l.Change == EditUntouched {
			editFact(ok && l.Quantity == original.Quantity && l.Basis == nil, "Untouched line basis/quantity differs")
			if original.PriorAdjustments != nil {
				original.PriorAdjustments = &[]SignedAdjustment{}
			}
			stackLines[i] = original
			continue
		}
		editFact(l.Change == EditNew && !ok || l.Change == EditTouched && ok, "Working line origin differs")
		editFact(l.Basis != nil, "Refreshed authoritative basis required")
		stackLines[i] = *l.Basis
		stackLines[i].Key, stackLines[i].Quantity = l.Key, l.Quantity
	}
	for key := range existing {
		editFact(seen[key], "Existing lines must remain explicitly, including zero quantities")
	}
	pricing.Lines, pricing.Currency, pricing.Phase = stackLines, before.Currency, "PaymentSettled"
	editPricing(&pricing, keys)
	result, err := CalculatePromotionStack(pricing)
	if err != nil {
		throwErr(err)
	}
	editResult(&pricing, result)
	return &EditStackCandidate{Input: pricing, Result: result, BeforeHash: before.Hash, AfterHash: result.QuoteHash}, nil
}

// ProjectedLine is what an order line stores: net list and discount, the tax, and a total with tax, whatever basis the
// channel prices in.
type ProjectedLine struct {
	Key          string `json:"key"`
	UnitPrice    int64  `json:"unitPrice"`
	Quantity     int64  `json:"quantity"`
	LineSubtotal int64  `json:"lineSubtotal"`
	LineDiscount int64  `json:"lineDiscount"`
	LineTax      int64  `json:"lineTax"`
	LineTotal    int64  `json:"lineTotal"`
}

// NetListUnit is a line's unrounded list price without tax.
func (l StackLine) NetListUnit() float64 {
	if l.PriceIncludesTax {
		return float64(l.UnitListPrice) / taxFactor(l.TaxRateBps)
	}
	return float64(l.UnitListPrice)
}

func ProjectEditStackLines(in *StackInput, r *StackTotals) (out []ProjectedLine, err error) {
	defer catchEdit(&err)
	editResult(in, r)
	for i, l := range in.Lines {
		f, unit := r.LineSnapshots[i], l.NetListUnit()
		subtotal := int64(jsnum.Round(float64(unit * float64(l.Quantity))))
		out = append(out, ProjectedLine{Key: l.Key, UnitPrice: int64(jsnum.Round(unit)), Quantity: l.Quantity, LineSubtotal: subtotal, LineDiscount: subtotal - f.LineNet,
			LineTax: f.LineGross - f.LineNet, LineTotal: f.LineGross})
	}
	return out, nil
}

// EditStoredFingerprint hashes a JSON value with its keys in order. Both engines compute it over whole stored rows, so an
// edit previewed by one is accepted by the other.
func EditStoredFingerprint(raw json.RawMessage) (hash string, err error) {
	defer catchMalformed(&err)
	return sha(serial(toValue(raw))), nil
}

// EditAcceptanceHash names exactly what an admin saw and accepted: the order as it was, the new money and the operations.
// Coupon codes compare without regard to case.
func EditAcceptanceHash(beforeFingerprint, afterHash string, ops json.RawMessage) (hash string, err error) {
	defer catchEdit(&err)
	editFact(digestShape.MatchString(beforeFingerprint) && digestShape.MatchString(afterHash), "Invalid edit acceptance identity")
	out := list()
	for _, op := range toValue(ops).(*jsArray).items {
		if o, ok := op.(*jsObject); ok && oneOf(o.get("op"), "apply_coupon", "remove_coupon") {
			if code, ok := o.get("code").(string); ok {
				op = o.with("code", jsnum.Lower(code))
			}
		}
		out.items = append(out.items, op)
	}
	return sha(serial(newObject("version", 1.0, "beforeFingerprint", beforeFingerprint, "afterEconomicHash", afterHash, "ops", out))), nil
}

// ImportedCharge is a shipping line or surcharge of an imported order as its source stored it.
type ImportedCharge struct {
	SourceID     string
	ListPrice    int64
	IncludesTax  bool
	TaxRateBps   int64
	Adjustment   int64 // the source's promotions on it, on its list price's basis
	Net, Gross   int64
	Description  string
	MethodCode   *string
	OrderLineIDs []string
}

// ImportedEditBasis is what an imported order was sold for, proven from the source rows the import retained.
type ImportedEditBasis struct {
	Digest               string
	Fingerprint          string // empty from ReadImportedEditComponents
	PricesIncludeTax     bool
	Lines                []StackLine
	Shipping, Surcharges []ImportedCharge
}

func importedCharges(cs []*importedCharge) []ImportedCharge {
	out := []ImportedCharge{}
	for _, c := range cs {
		x := ImportedCharge{SourceID: c.id, ListPrice: int64(c.listPrice), IncludesTax: c.includesTax, TaxRateBps: int64(c.rate), Net: int64(c.net), Gross: int64(c.gross),
			Adjustment: int64(number(total(c.adjustments, "")))}
		if code, ok := c.methodCode.(string); ok {
			x.MethodCode = &code
		}
		if c.record != nil {
			x.Description, _ = c.record.get("description").(string)
		}
		for _, id := range c.lineIDs {
			x.OrderLineIDs = append(x.OrderLineIDs, id.(string))
		}
		out = append(out, x)
	}
	return out
}

func (b *importedBasis) view() *ImportedEditBasis {
	return &ImportedEditBasis{Digest: b.digest, PricesIncludeTax: b.inclusive == true, Shipping: importedCharges(b.shipping), Surcharges: importedCharges(b.surcharges)}
}

// ReadImportedEditComponents proves the charges of an imported order. The proof stays valid after its quantities change.
func ReadImportedEditComponents(metadata json.RawMessage, currency string) (out *ImportedEditBasis, err error) {
	defer catchMalformed(&err)
	return readImportedComponents(toValue(metadata), currency, undefinedValue{}).view(), nil
}

// ReadImportedEditBasis also proves the lines, each against the stored row. orderLines is the JSON of the billed order
// lines with every column.
func ReadImportedEditBasis(metadata json.RawMessage, storeID, orderID, currency string, orderLines json.RawMessage, couponCodes []string) (out *ImportedEditBasis, err error) {
	defer catchMalformed(&err)
	m, lines := toValue(metadata), toValue(orderLines)
	b := readImportedBasis(m, storeID, orderID, currency, lines, textList(couponCodes))
	out = b.view()
	out.Fingerprint = sha(serial(newObject("metadata", m, "lines", lines)))
	for _, l := range b.lines {
		var x StackLine
		if err := json.Unmarshal([]byte(plainJSON(l)), &x); err != nil {
			return nil, err
		}
		out.Lines = append(out.Lines, x)
	}
	return out, nil
}
