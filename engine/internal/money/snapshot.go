package money

import (
	"encoding/json"
	"math"
	"regexp"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

var uuidShape = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

const profileV1 = PricingProfile

func proven(ok bool, message string) {
	if !ok {
		throw("Invalid pricing snapshot: %s", message)
	}
}

func provenCents(v any, negative bool) {
	proven(isCents(v, negative), "money must fit integer cents")
}

var totalNames = [...]string{"subtotal", "discountTotal", "shippingTotal", "taxTotal", "grandTotal", "pointsDiscount"}

func economicTotals(v any) *jsObject {
	o := newObject()
	for _, k := range totalNames {
		o.set(k, get(v, k))
	}
	return o
}

func isMode(mode string) error {
	switch mode {
	case ModeSettlement, ModeRefund:
		return nil
	}
	return errUnknownMode
}

// BuildOrderPricingSnapshot freezes a priced cart as the proof stored with its order. lineIDs maps each cart line key to
// the stored order line. The result has passed the reader, so what is stored can be read back.
func BuildOrderPricingSnapshot(in StackInput, result *StackTotals, lineIDs map[string]string) (out *OrderPricingSnapshot, err error) {
	defer catch(&err)
	if in.CouponCodes == nil {
		in.CouponCodes = []string{} // null would change the hash
	}
	ids := map[string]bool{}
	for _, id := range lineIDs {
		ids[id] = true
	}
	proven(len(lineIDs) == len(in.Lines) && len(ids) == len(in.Lines), "line mapping must be bijective")
	mapped := func(key string) string {
		id := lineIDs[key]
		proven(uuidShape.MatchString(id), "missing native line UUID")
		return id
	}
	if in.RetainedShipping != nil && result.RetainedShippingFinal == nil {
		throw("Invalid pricing snapshot: quote hash differs")
	}
	proven(result.QuoteHash == quoteHash(&in, result), "quote hash differs")
	adjustments := []Adjustment{}
	if in.Adjustments != nil {
		adjustments = append(adjustments, *in.Adjustments...)
	}
	snap := newObject("version", 1.0, "pricingProfile", result.PricingProfile, "currency", in.Currency, "pricesIncludeTax", in.PricesIncludeTax,
		"couponCodes", textList(in.CouponCodes), "quoteHash", result.QuoteHash,
		"totals", toValue(MoneyTotals{result.Subtotal, result.DiscountTotal, result.ShippingTotal, result.TaxTotal, result.GrandTotal, result.PointsDiscount}),
		"shippingBasis", toValue(SnapshotShippingBasis{in.Shipping, in.ShippingTaxRateBps, in.ShippingIncludesTax, in.ShippingTaxRateBps != 0}),
		"pointsDiscount", float64(in.PointsDiscount), "adjustments", toValue(adjustments))
	if in.RetainedShipping != nil {
		snap.set("retainedShipping", toValue(in.RetainedShipping))
		snap.set("retainedShippingFinal", toValue(*result.RetainedShippingFinal))
	}
	lines := list()
	for _, l := range in.Lines {
		var facts *LineSnapshot
		for i := range result.LineSnapshots {
			if result.LineSnapshots[i].LineKey == l.Key {
				facts = &result.LineSnapshots[i]
				break
			}
		}
		proven(facts != nil, "missing line facts")
		lines.items = append(lines.items, toValue(l).(*jsObject).with("quantity", float64(facts.Quantity), "proratedUnitPriceWithTax", float64(facts.ProratedUnitPriceWithTax),
			"lineNet", float64(facts.LineNet), "lineGross", float64(facts.LineGross), "orderLineId", mapped(l.Key)))
	}
	snap.set("lines", lines)
	applied := list()
	for _, e := range result.Applied {
		var promotion *ResolvedPromotion
		for i := range in.Promotions {
			if in.Promotions[i].ID == e.PromotionID {
				promotion = &in.Promotions[i]
				break
			}
		}
		proven(promotion != nil, "missing applied promotion")
		allocations := list()
		for _, a := range e.LineAllocations {
			allocations.items = append(allocations.items, toValue(a).(*jsObject).with("orderLineId", mapped(a.LineKey)))
		}
		applied.items = append(applied.items, toValue(e).(*jsObject).with("priority", float64(promotion.Priority), "sequence", float64(promotion.Sequence),
			"scope", promotion.Scope, "lineAllocations", allocations))
	}
	snap.set("applied", applied)
	snap.set("selectedCredit", nil)
	if c := result.SelectedCredit; c != nil {
		allocation := newObject()
		for _, l := range in.Lines {
			if units, ok := c.Allocation[l.Key]; ok {
				allocation.set(mapped(l.Key), toValue(units))
			}
		}
		for key := range c.Allocation {
			mapped(key)
		}
		snap.set("selectedCredit", newObject("accountId", c.AccountID, "promotionId", c.PromotionID, "appliedAmount", float64(c.AppliedAmount), "allocation", allocation))
	}
	ctx := snapshotContext{currency: in.Currency, settlement: true, totals: snap.get("totals")}
	for _, l := range lines.items {
		ctx.lines = append(ctx.lines, lineCount{get(l, "orderLineId"), get(l, "quantity")})
	}
	return snapshotView(readSnapshot(snap, ctx))
}

// ReadOrderPricingSnapshot proves a stored snapshot. nil without an error is an order from before snapshots; anything
// malformed or unproven is an error, never a snapshot.
func ReadOrderPricingSnapshot(raw json.RawMessage, c SnapshotContext) (out *OrderPricingSnapshot, err error) {
	defer catch(&err)
	if err := isMode(c.Mode); err != nil {
		return nil, err
	}
	ctx := snapshotContext{currency: c.Currency, settlement: c.Mode == ModeSettlement, totals: undefinedValue{}}
	for _, l := range c.OrderLines {
		ctx.lines = append(ctx.lines, lineCount{l.ID, float64(l.Quantity)})
	}
	if c.Totals != nil {
		ctx.totals = toValue(c.Totals)
	}
	v := toValue(raw)
	if isNullish(v) {
		return nil, nil
	}
	return snapshotView(readSnapshot(v, ctx))
}

func snapshotView(v *jsObject) (*OrderPricingSnapshot, error) {
	s := &OrderPricingSnapshot{JSON: json.RawMessage(plainJSON(v)), value: v}
	if err := json.Unmarshal(s.JSON, s); err != nil {
		return nil, errUnusualSnapshot // the economic hash holds, but a field outside the checks has an unusable type
	}
	return s, nil
}

// lineCount and snapshotContext hold unconverted values: the credit reader checks a snapshot against its own lines.
type lineCount struct{ id, quantity any }

type snapshotContext struct {
	currency   any
	lines      []lineCount
	settlement bool
	totals     any
}

var retainedModes = []string{"keep", "revalidate-promotions", "recalculate-keep-promotions"}

// readSnapshot is readOrderPricingSnapshot after its null check. The order of the checks decides which refusal is
// reported, so it is the source's order throughout.
func readSnapshot(raw any, ctx snapshotContext) *jsObject {
	proven(isObject(raw), "object required")
	snap := raw.(*jsObject)
	currency := snap.get("currency")
	proven(snap.get("version") == 1.0 && snap.get("pricingProfile") == profileV1 && currency == ctx.currency && currencyShape.MatchString(text(currency)), "version/currency/profile")
	codes, ok := snap.get("couponCodes").(*jsArray)
	proven(isBool(snap.get("pricesIncludeTax")) && ok && all(codes.items, filled), "coupon stack")
	folded := map[string]bool{}
	for _, c := range codes.items {
		folded[jsnum.Lower(c.(string))] = true
	}
	proven(len(folded) == len(codes.items), "duplicate code")
	totals, basis := snap.get("totals"), snap.get("shippingBasis")
	proven(truthy(totals) && truthy(basis) && isArray(snap.get("lines")) && isArray(snap.get("applied")) && isArray(snap.get("adjustments")), "economic facts")
	lines, applied, adjustments := snap.get("lines").(*jsArray).items, snap.get("applied").(*jsArray).items, snap.get("adjustments").(*jsArray).items
	shipping := snap.get("retainedShipping")
	retained := truthy(shipping)
	hasSurcharge := func(a any) bool { return truthy(get(a, "sourceSurcharge")) }
	// Negative taxable surcharges can outweigh positive merchandise tax.
	for _, k := range totalNames {
		negative := k == "taxTotal" || k == "shippingTotal" && retained || k == "grandTotal" && (retained || some(adjustments, hasSurcharge))
		provenCents(get(totals, k), negative)
	}
	provenCents(get(basis, "amount"), retained)
	provenCents(get(basis, "taxRateBps"), false)
	provenCents(snap.get("pointsDiscount"), false)
	proven(isBool(get(basis, "includesTax")) && isBool(get(basis, "taxable")), "shipping tax basis")
	for _, a := range adjustments {
		proven(isObjectType(a), "adjustment")
		provenCents(get(a, "amount"), true)
	}
	adjustsShipping := func(e any) bool { return !isUndefined(get(e, "shippingAdjustment")) }
	if retained {
		readRetainedShipping(snap, lines, applied, adjustsShipping)
	} else {
		proven(isUndefined(snap.get("retainedShippingFinal")) && !some(applied, adjustsShipping), "unbound source shipping")
	}
	charges := map[any]bool{}
	for _, a := range adjustments {
		charge := get(a, "sourceSurcharge")
		if !truthy(charge) {
			continue
		}
		id := get(charge, "sourceId")
		proven(truthy(id) && !charges[id] && digestShape.MatchString(text(get(charge, "sourceDigest"))), "source surcharge identity")
		charges[id] = true
		provenCents(get(charge, "net"), true)
		provenCents(get(charge, "gross"), true)
		proven(get(a, "amount") == get(charge, "net"), "source surcharge amount")
	}
	byKey := readSnapshotLines(lines, ctx)
	readApplied(snap, applied, byKey, retained)
	readSelectedCredit(snap, lines, applied)
	if retained || some(adjustments, hasSurcharge) {
		readComponents(snap, lines, adjustments)
	}
	if truthy(ctx.totals) {
		proven(plainJSON(economicTotals(ctx.totals)) == plainJSON(economicTotals(totals)), "stored order totals")
	}
	hash := snap.get("quoteHash")
	proven(isString(hash) && hash == storedQuoteHash(snap, lines, applied), "economic hash")
	return clone(snap).(*jsObject)
}

func all(xs []any, f func(any) bool) bool {
	for _, x := range xs {
		if !f(x) {
			return false
		}
	}
	return true
}

func some(xs []any, f func(any) bool) bool {
	return !all(xs, func(x any) bool { return !f(x) })
}

func readRetainedShipping(snap *jsObject, lines, applied []any, adjustsShipping func(any) bool) {
	shipping, basis := snap.get("retainedShipping"), snap.get("shippingBasis")
	mode := get(shipping, "mode")
	source, isList := get(shipping, "lines").(*jsArray)
	final, isFinal := snap.get("retainedShippingFinal").(*jsArray)
	proven(digestShape.MatchString(text(get(shipping, "sourceDigest"))) && oneOf(mode, retainedModes...) && isList && isFinal && len(final.items) == len(source.items), "retained shipping vector")
	ids := map[any]bool{}
	for i, l := range source.items {
		id := get(l, "sourceId")
		proven(filled(id) && !ids[id] && maybe(final.items[i], "sourceId") == id, "retained shipping identity")
		ids[id] = true
		provenCents(get(l, "net"), true)
		provenCents(get(l, "gross"), true)
		provenCents(get(final.items[i], "net"), true)
		provenCents(get(final.items[i], "gross"), true)
	}
	sourceNet, finalNet := number(total(source.items, "net")), number(total(final.items, "net"))
	proven(sourceNet == get(basis, "amount") && finalNet == path(snap, "totals", "shippingTotal"), "retained shipping sums")
	var actionNet, actionGross float64
	actions := 0
	var adjusting []any
	for _, e := range applied {
		if adjustsShipping(e) {
			adjusting = append(adjusting, e)
		}
	}
	for _, e := range adjusting {
		actions++
		a := get(e, "shippingAdjustment")
		provenCents(get(a, "net"), true)
		provenCents(get(a, "gross"), true)
		merchandise := total(items(get(e, "lineAllocations"), "e.lineAllocations.reduce"), "amount")
		proven(get(a, "net") == number(get(e, "amount"))-number(merchandise), "shipping action net")
		actionNet += number(get(a, "net"))
		actionGross += number(get(a, "gross"))
	}
	waived := actions > 0
	proven(mode == "revalidate-promotions" || !waived, "kept shipping action")
	if repriced := get(shipping, "repricedBasis"); !isUndefined(repriced) || mode == "recalculate-keep-promotions" {
		proven(mode != "keep", "unexpected shipping repricing basis")
		bases, ok := repriced.(*jsArray)
		proven(ok && len(bases.items) == len(source.items), "shipping repricing basis")
		for i, b := range bases.items {
			proven(get(b, "sourceId") == get(source.items[i], "sourceId") && isBool(get(b, "includesTax")), "shipping repricing identity")
			provenCents(get(b, "amount"), true)
			provenCents(get(b, "taxRateBps"), false)
		}
	}
	if v := get(shipping, "carriers"); !isUndefined(v) {
		carriers, ok := v.(*jsArray)
		proven(ok && len(carriers.items) == len(source.items), "shipping carrier closure")
		members, keys := map[any]bool{}, map[any]bool{}
		for _, l := range lines {
			keys[get(l, "key")] = true
		}
		for i, c := range carriers.items {
			method := get(c, "sourceId") // read first: a null carrier fails here
			proven(method == get(source.items[i], "sourceId") && (get(c, "methodCode") == nil || filled(get(c, "methodCode"))) && isArray(get(c, "lineKeys")), "shipping carrier identity")
			for _, k := range get(c, "lineKeys").(*jsArray).items {
				proven(isString(k) && keys[k] && !members[k], "shipping carrier membership")
				members[k] = true
			}
		}
	}
	for i, l := range final.items {
		var net, gross any = 0.0, 0.0
		if !waived {
			net, gross = get(source.items[i], "net"), get(source.items[i], "gross")
		}
		proven(get(l, "net") == net && get(l, "gross") == gross, "shipping final action")
	}
	proven(actionNet == finalNet-sourceNet && actionGross == number(total(final.items, "gross"))-number(total(source.items, "gross")), "shipping action vector")
}

func readSnapshotLines(lines []any, ctx snapshotContext) map[any]any {
	native := map[any]any{}
	for _, l := range ctx.lines {
		native[l.id] = l.quantity
	}
	proven(len(native) == len(ctx.lines) && len(native) == len(lines), "same-order line closure")
	byKey, ids := map[any]any{}, map[any]bool{}
	for _, l := range lines {
		key, id, quantity := get(l, "key"), get(l, "orderLineId"), get(l, "quantity")
		_, known := byKey[key]
		stored, exists := native[id]
		proven(filled(key) && !known && uuidShape.MatchString(text(id)) && !ids[id] && exists, "line identity")
		for _, k := range []string{"quantity", "placedQuantity", "unitListPrice", "taxRateBps", "proratedUnitPriceWithTax", "lineNet", "lineGross"} {
			provenCents(get(l, k), false)
		}
		proven(isBool(get(l, "priceIncludesTax")) && (ctx.settlement && stored == quantity || !ctx.settlement && number(stored) <= number(quantity)), "purchased quantity")
		for _, a := range each(orElse(get(l, "priorAdjustments"), list()), "") {
			provenCents(get(a, "amount"), true)
			units := get(a, "units")
			if !truthy(units) {
				continue
			}
			proven(get(units, "length") == quantity, "prior unit count")
			for _, n := range items(units, "a.units.forEach") {
				provenCents(n, true)
			}
			proven(total(items(units, "a.units.reduce"), "") == get(a, "amount"), "prior sum")
		}
		byKey[key], ids[id] = l, true
	}
	return byKey
}

func atMostZero(v any) bool { return number(v) <= 0 }

func readApplied(snap *jsObject, applied []any, byKey map[any]any, retained bool) {
	ids := map[any]bool{}
	discount := 0.0
	for _, e := range applied {
		id := get(e, "promotionId")
		proven(isString(id) && !ids[id] && oneOf(get(e, "kind"), "percentage", "fixed", "free_shipping", "account_credit") &&
			oneOf(get(e, "basis"), "net", "gross") && oneOf(get(e, "scope"), "order", "line"), "applied promotion")
		provenCents(get(e, "amount"), true)
		provenCents(get(e, "amountWithTax"), true)
		provenCents(get(e, "priority"), true)
		provenCents(get(e, "sequence"), false)
		carrier := retained && truthy(get(e, "shippingAdjustment")) // a source carrier action can add shipping back
		if r := get(e, "requestedAmount"); !isUndefined(r) {
			provenCents(r, true)
			proven(atMostZero(r) || carrier, "signed requested discount")
		}
		allocations, ok := get(e, "lineAllocations").(*jsArray)
		proven((carrier || atMostZero(get(e, "amount")) && atMostZero(get(e, "amountWithTax"))) && ok, "signed discounts")
		seen := map[any]bool{}
		amount := 0.0
		for _, a := range allocations.items {
			key := get(a, "lineKey")
			line, known := byKey[key]
			units, isUnits := get(a, "units").(*jsArray)
			proven(known && get(a, "orderLineId") == get(line, "orderLineId") && !seen[key] && isUnits && float64(len(units.items)) == get(line, "quantity"), "allocation line")
			provenCents(get(a, "amount"), true)
			for _, n := range units.items {
				provenCents(n, true)
				proven(atMostZero(n), "signed unit")
			}
			proven(atMostZero(get(a, "amount")), "signed allocation")
			for _, k := range []string{"sourceAdjustmentAmount", "sourceDiscountAmount", "sourceDiscountAmountWithTax"} {
				if v := get(a, k); !isUndefined(v) {
					provenCents(v, true)
					proven(atMostZero(v), "signed source discount")
				}
			}
			if v := get(a, "sourceUnits"); !isUndefined(v) {
				source, ok := v.(*jsArray)
				proven(ok && float64(len(source.items)) == get(line, "quantity"), "source unit count")
				for _, n := range source.items {
					provenCents(n, true)
					proven(atMostZero(n), "signed source unit")
				}
			}
			proven(total(units.items, "") == get(a, "amount"), "allocation sum")
			amount += number(get(a, "amount"))
			seen[key] = true
		}
		proven(carrier || amount >= number(get(e, "amount")), "promotion allocation sum")
		discount += number(get(e, "amount")) - amount
		ids[id] = true
	}
	proven(discount == number(path(snap, "totals", "shippingTotal"))-number(path(snap, "shippingBasis", "amount")), "shipping discount sum")
}

func objectKeys(v any) []string {
	switch v := v.(type) {
	case *jsObject:
		return v.keys()
	case *jsArray:
		out := make([]string, len(v.items))
		for i := range v.items {
			out[i] = numberText(float64(i), "")
		}
		return out
	case nil, undefinedValue:
		typeError("Cannot convert undefined or null to object")
	case string:
		out := make([]string, jsnum.Len(v))
		for i := range out {
			out[i] = numberText(float64(i), "")
		}
		return out
	}
	return nil
}

func readSelectedCredit(snap *jsObject, lines, applied []any) {
	credit := snap.get("selectedCredit")
	isCredit := func(e any) bool { return get(e, "kind") == "account_credit" }
	if !truthy(credit) {
		proven(!some(applied, func(e any) bool { return isCredit(e) && number(get(e, "amount")) < 0 }), "missing selected credit")
		return
	}
	amount, allocation := get(credit, "appliedAmount"), get(credit, "allocation")
	provenCents(amount, false)
	proven(uuidShape.MatchString(text(get(credit, "accountId"))) && uuidShape.MatchString(text(get(credit, "promotionId"))) && isObjectType(allocation), "credit identity")
	var entry any
	for _, e := range applied {
		if get(e, "promotionId") == get(credit, "promotionId") && isCredit(e) {
			entry = e
			break
		}
	}
	proven(entry != nil && number(amount) > 0, "credit applied sum")
	field := "sourceDiscountAmount"
	if snap.get("pricesIncludeTax") == true {
		field = "sourceDiscountAmountWithTax"
	}
	allocations := get(entry, "lineAllocations").(*jsArray).items
	proven(all(allocations, func(a any) bool { return !isUndefined(get(a, field)) }) && -number(total(allocations, field)) == amount, "credit source debit")
	proven(len(objectKeys(allocation)) == len(lines), "credit line closure")
	sum := 0.0
	for _, id := range objectKeys(allocation) {
		var line, original any
		for _, l := range lines {
			if get(l, "orderLineId") == id {
				line = l
				break
			}
		}
		units, ok := get(allocation, id).(*jsArray)
		proven(line != nil && ok && float64(len(units.items)) == math.Max(number(get(line, "quantity")), number(get(line, "placedQuantity"))), "credit line")
		for _, n := range units.items {
			provenCents(n, false)
		}
		sum += number(total(units.items, ""))
		for _, a := range allocations {
			if get(a, "orderLineId") == id {
				original = a
				break
			}
		}
		if original != nil && truthy(get(original, "sourceAdjustmentAmount")) {
			source, ok := get(original, "sourceUnits").(*jsArray)
			same := ok && len(source.items) == len(units.items)
			for i := 0; same && i < len(units.items); i++ {
				same = -number(source.items[i]) == units.items[i]
			}
			proven(same, "credit vector provenance")
		} else {
			proven(all(units.items, func(n any) bool { return n == 0.0 }), "credit vector provenance")
		}
	}
	proven(sum == amount, "credit total")
}

// readComponents recomputes tax and grand total when shipping or surcharges were imported with exact amounts.
func readComponents(snap *jsObject, lines, adjustments []any) {
	basis, totals := snap.get("shippingBasis"), snap.get("totals")
	factor := 1 + number(get(basis, "taxRateBps"))/10000
	shippingTotal := number(get(totals, "shippingTotal"))
	net, gross := shippingTotal, shippingTotal
	switch final := snap.get("retainedShippingFinal"); {
	case truthy(final):
		net, gross = number(total(items(final, "snap.retainedShippingFinal.reduce"), "net")), number(total(items(final, "snap.retainedShippingFinal.reduce"), "gross"))
	case get(basis, "includesTax") == true:
		net = jsnum.Round(shippingTotal / factor)
	default:
		gross = jsnum.Round(float64(shippingTotal * factor))
	}
	var taxable, exactTax, adjustmentTotal, rate float64
	for _, a := range adjustments {
		adjustmentTotal += number(get(a, "amount"))
		if c := get(a, "sourceSurcharge"); truthy(c) {
			exactTax += number(get(c, "gross")) - number(get(c, "net"))
		} else if truthy(get(a, "taxable")) {
			taxable += number(get(a, "amount"))
		}
	}
	if len(lines) > 0 {
		rate = number(get(lines[0], "taxRateBps"))
	}
	inclusive := snap.get("pricesIncludeTax") == true
	scalarTax := jsnum.Round(float64(taxable*rate) / 10000)
	extra := scalarTax
	if inclusive {
		scalarTax = taxable - jsnum.Round(taxable/(1+rate/10000))
		extra = 0
	}
	lineNet, lineGross := number(total(lines, "lineNet")), number(total(lines, "lineGross"))
	proven(get(totals, "taxTotal") == lineGross-lineNet+gross-net+scalarTax+exactTax &&
		get(totals, "grandTotal") == lineGross+gross+adjustmentTotal+exactTax+extra, "exact source component arithmetic")
}

// storedQuoteHash rebuilds the hashed facts from a snapshot whose checks have passed. Lines and allocations are named by
// position. Unknown fields inside a line, promotion, allocation, adjustment, retained shipping or the selected credit
// are part of the hash; unknown fields of the snapshot itself, its totals and its shipping basis are not, and neither
// is shippingBasis.taxable, which is derived from the rate.
func storedQuoteHash(snap *jsObject, lines, applied []any) string {
	basis := snap.get("shippingBasis")
	index := map[any]float64{}
	hashedLines := list()
	for i, l := range lines {
		index[get(l, "key")] = float64(i)
		facts := newObject()
		for _, k := range []string{"quantity", "proratedUnitPriceWithTax", "lineNet", "lineGross"} {
			facts.set(k, get(l, k))
		}
		hashedLines.items = append(hashedLines.items, l.(*jsObject).omit("key", "orderLineId", "proratedUnitPriceWithTax", "lineNet", "lineGross").with("snapshot", facts))
	}
	hashedApplied := list()
	for _, e := range applied {
		allocations := list()
		for _, a := range get(e, "lineAllocations").(*jsArray).items {
			allocations.items = append(allocations.items, a.(*jsObject).omit("lineKey", "orderLineId").with("line", index[get(a, "lineKey")]))
		}
		hashedApplied.items = append(hashedApplied.items, e.(*jsObject).with("lineAllocations", allocations))
	}
	h := newObject("version", 1.0, "currency", snap.get("currency"), "pricesIncludeTax", snap.get("pricesIncludeTax"), "couponCodes", snap.get("couponCodes"),
		"pricingProfile", snap.get("pricingProfile"), "lines", hashedLines,
		"shippingBasis", newObject("amount", get(basis, "amount"), "taxRateBps", get(basis, "taxRateBps"), "includesTax", get(basis, "includesTax"), "taxable", get(basis, "taxRateBps") != 0.0),
		"pointsDiscount", snap.get("pointsDiscount"), "adjustments", snap.get("adjustments"), "totals", economicTotals(snap.get("totals")),
		"applied", hashedApplied, "selectedCredit", nil)
	if truthy(snap.get("retainedShipping")) {
		h.set("retainedShipping", snap.get("retainedShipping"))
		h.set("retainedShippingFinal", snap.get("retainedShippingFinal"))
	}
	if c, ok := snap.get("selectedCredit").(*jsObject); ok {
		allocation := list()
		for _, l := range lines {
			allocation.items = append(allocation.items, orElse(get(c.get("allocation"), text(get(l, "orderLineId"))), list()))
		}
		h.set("selectedCredit", c.with("allocation", allocation))
	}
	return sha(serial(h))
}
