package money

import (
	"encoding/hex"
	"math"
	"math/big"
	"regexp"
	"slices"
	"strings"

	"crypto/sha256"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

// Orders imported from Vendure carry no native placement snapshot. Their pricing is proven from the retained source
// records instead: import/order-edit-basis.ts and the reading half of import/credit-origin.ts.

func basisFact(ok bool, message string) {
	if !ok {
		throwErr(&StackError{"ORDER_EDIT_STACK_BASIS_INVALID", message})
	}
}

func basisMoney(v any, label string, negative bool) float64 {
	basisFact(isCents(v, negative), "Invalid "+label)
	return v.(float64)
}

func retainedRecord(record any, label string) *jsObject {
	basisFact(filled(record), "Missing retained "+label)
	o, ok := parsed(record.(string)).(*jsObject)
	basisFact(ok, "Invalid retained "+label)
	return o
}

// headerToken returns the literal text of a top-level field: a PostgreSQL JSON integer can exceed what a number holds.
func headerToken(record, field string) (string, bool) {
	p := strings.IndexByte(record, '{') + 1
	space := func() {
		for p < len(record) && strings.IndexByte(" \t\n\r", record[p]) >= 0 {
			p++
		}
	}
	stringEnd := func(i int) int {
		for i++; i < len(record); i++ {
			if record[i] == '\\' {
				i++
			} else if record[i] == '"' {
				return i + 1
			}
		}
		return i
	}
	is := func(c byte) bool { return p < len(record) && record[p] == c }
	for p < len(record) {
		space()
		if is('}') {
			return "", false
		}
		basisFact(is('"'), "Invalid retained header key")
		end := stringEnd(p)
		key := parsed(record[p:end])
		p = end
		space()
		basisFact(is(':'), "Invalid retained header separator")
		p++
		space()
		start, depth := p, 0
	scan:
		for ; p < len(record); p++ {
			switch record[p] {
			case '"':
				p = stringEnd(p) - 1
			case '[', '{':
				depth++
			case ']', '}':
				if depth == 0 {
					break scan
				}
				depth--
			case ',':
				if depth == 0 {
					break scan
				}
			}
		}
		if key == field {
			return jsnum.Trim(record[start:p]), true
		}
		if is('}') {
			return "", false
		}
		basisFact(is(','), "Invalid retained header boundary")
		p++
	}
	return "", false
}

var (
	positiveInteger = regexp.MustCompile(`^[1-9][0-9]*$`)
	signedInteger   = regexp.MustCompile(`^-?[0-9]+$`)
)

func sourceIdentity(v any) (string, bool) {
	s, isText := v.(string)
	if isText && positiveInteger.MatchString(s) || isSafeInteger(v) && number(v) > 0 {
		return text(v), true
	}
	return "", false
}

func basisID(v any) string {
	id, ok := sourceIdentity(v)
	basisFact(ok, "Invalid retained source identity")
	return id
}

func basisInteger(v any, label string, negative bool) float64 {
	s, isText := v.(string)
	_, isNumber := v.(float64)
	basisFact(isNumber || isText && signedInteger.MatchString(s), "Invalid retained "+label)
	return basisMoney(number(v), label, negative)
}

type importedCharge struct {
	id                          string
	listPrice, rate, net, gross float64
	includesTax                 bool
	adjustments                 []any
	methodCode                  any
	lineIDs                     []any
	record                      *jsObject
}

type importedBasis struct {
	raw                  *jsObject
	digest               string
	inclusive            any
	shipping, surcharges []*importedCharge
	shippingIDs          map[string]bool
	lines                []*jsObject
}

func (b *importedBasis) carrier(id string) *importedCharge { return findCharge(b.shipping, id) }

func findCharge(cs []*importedCharge, id any) *importedCharge {
	for _, c := range cs {
		if c.id == id {
			return c
		}
	}
	return nil
}

func couponList(codes []any) []string {
	var out []string
	for _, c := range codes {
		s, ok := c.(string)
		if !ok {
			throw("Invalid coupon code")
		}
		out = append(out, s)
	}
	return out
}

func taxRateOf(tax any, message string) float64 {
	_, isNumber := maybe(tax, "taxRate").(float64)
	basisFact(isObject(tax) && (isNumber || isString(get(tax, "taxRate"))), "Invalid "+message)
	rate := number(get(tax, "taxRate"))
	basisFact(!math.IsNaN(rate) && !math.IsInf(rate, 0) && rate >= 0, "Invalid "+message+" rate")
	return rate
}

func readCharge(record *jsObject, id string, shipping bool) *importedCharge {
	c := &importedCharge{id: id, record: record, listPrice: basisInteger(record.get("listPrice"), "source charge list price", true)}
	var inclusive bool
	inclusive, isFlag := record.get("listPriceIncludesTax").(bool)
	taxes, hasTaxes := record.get("taxLines").(*jsArray)
	basisFact(isFlag && hasTaxes && (!shipping || isArray(record.get("adjustments"))), "Missing retained source charge price/tax facts")
	for _, tax := range taxes.items {
		c.rate += float64(taxRateOf(tax, "source charge tax") * 100)
	}
	basisMoney(c.rate, "source charge tax rate", false)
	sum := 0.0
	if shipping {
		for _, a := range record.get("adjustments").(*jsArray).items {
			basisFact(isObject(a), "Invalid source shipping adjustment")
			n := basisInteger(get(a, "amount"), "source shipping adjustment", true)
			c.adjustments = append(c.adjustments, n)
			sum += n
		}
	}
	adjusted := c.listPrice + sum
	basisMoney(adjusted, "source discounted charge", true)
	c.includesTax = inclusive
	c.net, c.gross = taxPair(adjusted, c.rate, inclusive)
	basisMoney(c.net, "source charge net", true)
	basisMoney(c.gross, "source charge gross", true)
	basisMoney(c.gross-c.net, "source charge tax", true)
	return c
}

// taxPair rounds an amount to its net and gross.
func taxPair(amount, rateBps float64, includesTax bool) (net, gross float64) {
	factor := 1 + rateBps/10000
	if includesTax {
		return jsnum.Round(amount / factor), jsnum.Round(amount)
	}
	return jsnum.Round(amount), jsnum.Round(float64(amount * factor))
}

// readImportedComponents validates the retained order, channel, shipping and surcharge records. codes is undefined when
// the caller passes no coupon membership to compare.
func readImportedComponents(metadata any, currency any, codes any) *importedBasis {
	basisFact(isObject(metadata) && isObject(get(metadata, "vendure")), "Missing imported source identity")
	source := get(metadata, "vendure")
	raw, ok := get(source, "editBasisV1").(*jsObject)
	basisFact(ok && raw.get("version") == 1.0 && raw.get("format") == "retained-pg-jsonb-text-v1" && isString(get(source, "sourceKey")) && raw.get("sourceKey") == get(source, "sourceKey") &&
		basisID(raw.get("sourceOrderId")) == basisID(get(source, "id")) && isString(raw.get("sourceDigest")), "Missing retained imported edit basis")
	b := &importedBasis{raw: raw, digest: raw.get("sourceDigest").(string), shippingIDs: map[string]bool{}}
	basisFact(b.digest == sha(serial(raw.omit("sourceDigest"))), "Retained source digest differs")
	orderID := raw.get("sourceOrderId")
	order := retainedRecord(raw.get("sourceOrderRecord"), "order")
	basisFact(basisID(order.get("id")) == orderID && order.get("currencyCode") == currency, "Retained order identity/currency differs")
	selection, ok := raw.get("channel").(*jsObject)
	basisFact(ok && selection.get("projection") == "pricing-v1", "Missing retained selected channel pricing")
	channel, membership := retainedRecord(selection.get("sourceRecord"), "channel pricing"), retainedRecord(selection.get("orderChannelRecord"), "selected channel relation")
	basisFact(basisID(selection.get("sourceId")) == basisID(channel.get("id")) && basisID(membership.get("channelId")) == basisID(channel.get("id")) && basisID(membership.get("orderId")) == orderID &&
		isBool(channel.get("pricesIncludeTax")) && channel.get("defaultCurrencyCode") == currency && len(channel.names) == 4 && channel.has("id") && channel.has("defaultTaxZoneId"),
		"Retained selected channel pricing/ownership differs")
	b.inclusive = channel.get("pricesIncludeTax")
	header, ok := raw.get("header").(*jsObject)
	basisFact(ok, "Missing source header")
	for _, k := range []string{"subTotal", "subTotalWithTax", "shipping", "shippingWithTax"} {
		value := header.get(k)
		token, found := headerToken(text(raw.get("sourceOrderRecord")), k)
		s, isText := value.(string)
		basisFact(value == nil || isText && signedInteger.MatchString(s), "Invalid source header lexeme")
		same := found && token == "null"
		if value != nil {
			same = found && signedInteger.MatchString(token)
			if same {
				x, _ := new(big.Int).SetString(s, 10)
				y, _ := new(big.Int).SetString(token, 10)
				same = x.Cmp(y) == 0
			}
		}
		basisFact(same, "Retained header differs from source record")
	}
	if !isUndefined(codes) {
		retained, ok := order.get("couponCodes").(*jsArray)
		basisFact(ok && all(retained.items, isString), "Missing complete source coupon array")
		stored := canonicalCodes(couponList(retained.items))
		basisFact(slices.Equal(stored, canonicalCodes(couponList(items(codes, "codes.filter")))), "Retained coupon membership differs")
	}
	lines, okLines := raw.get("lines").(*jsArray)
	shippingLines, okShipping := raw.get("shippingLines").(*jsArray)
	surcharges, okSurcharges := raw.get("surcharges").(*jsArray)
	shippingMethods, okMethods := raw.get("shippingMethods").(*jsArray)
	basisFact(okLines && okShipping && okSurcharges && okMethods, "Imported source child closure differs")
	methods := map[string]*jsObject{}
	for _, entry := range shippingMethods.items {
		basisFact(isObject(entry), "Invalid retained shipping method")
		record := retainedRecord(get(entry, "sourceRecord"), "shipping method")
		id := basisID(get(entry, "sourceId"))
		basisFact(id == basisID(record.get("id")) && methods[id] == nil && filled(record.get("code")), "Retained shipping method identity differs")
		methods[id] = record
	}
	used := map[string]bool{}
	child := func(entry any) (*jsObject, string) {
		basisFact(isObject(entry), "Invalid source child")
		record := retainedRecord(get(entry, "sourceRecord"), "child")
		id := basisID(get(entry, "sourceId"))
		basisFact(id == basisID(record.get("id")) && basisID(record.get("orderId")) == orderID, "Source child ownership differs")
		return record, id
	}
	for _, entry := range shippingLines.items {
		record, id := child(entry)
		var method *jsObject
		methodID := ""
		if v := record.get("shippingMethodId"); !isNullish(v) {
			methodID = basisID(v)
			method = methods[methodID]
		}
		basisFact(!b.shippingIDs[id] && (methodID == "" || method != nil), "Source shipping line/method closure differs")
		b.shippingIDs[id] = true
		c := readCharge(record, id, true)
		if method != nil {
			used[methodID] = true
			c.methodCode = method.get("code")
		}
		b.shipping = append(b.shipping, c)
	}
	for _, entry := range surcharges.items {
		record, id := child(entry)
		basisFact(findCharge(b.surcharges, id) == nil && isString(record.get("description")), "Source surcharge closure differs")
		b.surcharges = append(b.surcharges, readCharge(record, id, false))
	}
	basisFact(len(used) == len(methods), "Source shipping method set differs")
	lineIDs, sourceLines := map[any]bool{}, map[string]bool{}
	for _, entry := range lines.items {
		basisFact(isObject(entry) && isString(get(entry, "orderLineId")) && !lineIDs[get(entry, "orderLineId")], "Invalid source shipping membership")
		record := retainedRecord(get(entry, "sourceRecord"), "shipping member line")
		id := basisID(get(entry, "sourceId"))
		basisFact(id == basisID(record.get("id")) && basisID(record.get("orderId")) == orderID && !sourceLines[id], "Source shipping member ownership differs")
		lineIDs[get(entry, "orderLineId")], sourceLines[id] = true, true
		if v := record.get("shippingLineId"); !isNullish(v) {
			var carrier *importedCharge
			if len(b.shipping) > 0 { // an empty list is never searched, so its identity is not checked
				carrier = b.carrier(basisID(v))
			}
			basisFact(carrier != nil, "Source line shipping relation differs")
			carrier.lineIDs = append(carrier.lineIDs, get(entry, "orderLineId"))
		}
	}
	return b
}

// migrationID is the stable id an imported record received.
func migrationID(storeID, sourceKey any, entity string, sourceID any) string {
	h := sha256.Sum256([]byte(plainJSON(list(storeID, sourceKey, entity, text(sourceID)))))
	h[6] = h[6]&0x0f | 0x50
	h[8] = h[8]&0x3f | 0x80
	x := hex.EncodeToString(h[:16])
	return x[:8] + "-" + x[8:12] + "-" + x[12:16] + "-" + x[16:20] + "-" + x[20:]
}

// sourceUnitPrices are Vendure's unrounded per-unit prices of a stored order line.
type sourceUnitPrices struct{ quantity, net, proratedNet, proratedGross float64 }

func lenientNumber(v any) float64 {
	f, ok := v.(float64)
	if !ok {
		f = number(orElse(v, 0.0))
	}
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0
	}
	return f
}

func sourceLinePrices(quantity, placed, listPrice float64, inclusive bool, adjustments, taxes []any) sourceUnitPrices {
	quantity = max(0, math.Trunc(quantity))
	placed = max(quantity, math.Trunc(placed))
	rate, perUnit := 0.0, 0.0
	for _, t := range taxes {
		rate += lenientNumber(get(t, "taxRate"))
	}
	if quantity > 0 {
		for _, a := range adjustments { // each adjustment is divided on its own, as the source does
			perUnit += lenientNumber(get(a, "amount")) / placed
		}
	}
	adjusted := listPrice + perUnit
	factor := (100 + rate) / 100
	if inclusive {
		return sourceUnitPrices{quantity, listPrice / factor, adjusted / factor, adjusted}
	}
	return sourceUnitPrices{quantity, listPrice, adjusted, float64(adjusted * factor)}
}

func sourceLineMoney(p sourceUnitPrices) *jsObject {
	subtotal := jsnum.Round(float64(p.net * p.quantity))
	net, gross := jsnum.Round(float64(p.proratedNet*p.quantity)), jsnum.Round(float64(p.proratedGross*p.quantity))
	return newObject("unitPrice", jsnum.Round(p.net), "lineSubtotal", subtotal, "lineDiscount", subtotal-net, "lineTax", gross-net, "lineTotal", gross)
}

func readImportedBasis(metadata any, storeID, orderID, currency any, orderLines any, codes any) *importedBasis {
	b := readImportedComponents(metadata, currency, codes)
	raw := b.raw
	sourceKey := text(raw.get("sourceKey"))
	basisFact(orderID == migrationID(storeID, sourceKey, "order", raw.get("sourceOrderId")), "Native/source order identity differs")
	entries := raw.get("lines").(*jsArray).items
	basisFact(float64(len(entries)) == get(orderLines, "length"), "Imported source child closure differs")
	ids, sourceIDs := map[any]bool{}, map[string]bool{}
	for _, entry := range entries {
		lineID := maybe(entry, "orderLineId")
		basisFact(isObject(entry) && isString(lineID) && !ids[lineID], "Invalid retained native line mapping")
		ids[lineID] = true
		var line any
		for _, l := range items(orderLines, "context.orderLines.find") {
			if get(l, "id") == lineID {
				line = l
				break
			}
		}
		record := retainedRecord(get(entry, "sourceRecord"), "line")
		id := basisID(get(entry, "sourceId"))
		basisFact(!sourceIDs[id] && id == basisID(record.get("id")) && basisID(record.get("orderId")) == raw.get("sourceOrderId") && line != nil && get(line, "orderId") == orderID &&
			get(line, "storeId") == storeID && get(line, "id") == migrationID(storeID, sourceKey, "order-line", id), "Source line ownership differs")
		sourceIDs[id] = true
		m := get(line, "metadata")
		basisFact(isObject(m) && isObject(get(m, "vendure")) && basisID(path(m, "vendure", "id")) == id, "Native/source line identity differs")
		if v := record.get("shippingLineId"); !isNullish(v) {
			basisFact(b.shippingIDs[basisID(v)], "Source line shipping relation differs")
		}
		quantity := basisInteger(record.get("quantity"), "quantity", false)
		placed := quantity
		if v := record.get("orderPlacedQuantity"); !isNullish(v) {
			placed = basisInteger(v, "placed quantity", false)
		}
		listPrice := basisInteger(record.get("listPrice"), "list price", false)
		inclusive, isFlag := record.get("listPriceIncludesTax").(bool)
		rawAdjustments, okAdjustments := record.get("adjustments").(*jsArray)
		rawTaxes, okTaxes := record.get("taxLines").(*jsArray)
		basisFact(isFlag && okAdjustments && okTaxes, "Missing retained raw line price facts")
		var adjustments, taxes []any
		for _, a := range rawAdjustments.items {
			basisFact(isObject(a), "Invalid retained adjustment")
			adjustments = append(adjustments, newObject("amount", basisInteger(get(a, "amount"), "adjustment", true)))
		}
		rate := 0.0
		for _, t := range rawTaxes.items {
			_, isNumber := maybe(t, "taxRate").(float64)
			basisFact(isObject(t) && (isNumber || isString(get(t, "taxRate"))), "Invalid retained tax line")
			n := number(get(t, "taxRate"))
			basisFact(!math.IsNaN(n) && !math.IsInf(n, 0) && n >= 0, "Invalid retained tax rate")
			taxes = append(taxes, newObject("taxRate", n))
			rate += float64(n * 100)
		}
		basisMoney(rate, "retained tax rate", false)
		projection := sourceLineMoney(sourceLinePrices(quantity, placed, listPrice, inclusive, adjustments, taxes))
		same := get(line, "quantity") == quantity
		for _, k := range projection.names {
			same = same && get(line, k) == projection.fields[k]
		}
		basisFact(same, "Retained source getter/native financial parity differs")
		b.lines = append(b.lines, newObject("key", get(line, "id"), "quantity", quantity, "placedQuantity", max(quantity, placed), "unitListPrice", listPrice,
			"priceIncludesTax", inclusive, "taxRateBps", rate, "priorAdjustments", list()))
	}
	return b
}

// ---- retained credit origin ----

func originFact(ok bool, message string) {
	if !ok {
		throw("Invalid imported credit origin: %s", message)
	}
}

func originInteger(v any, negative bool) float64 {
	if s, ok := v.(string); ok && signedInteger.MatchString(s) {
		v = number(v)
	}
	originFact(isCents(v, negative), "integer cents")
	return v.(float64)
}

func originRecord(v any) *jsObject {
	originFact(filled(v), "retained raw record absent")
	o, ok := parsed(v.(string)).(*jsObject)
	originFact(ok, "retained raw record shape")
	return o
}

func originID(v any) string {
	id, ok := sourceIdentity(v)
	originFact(ok, "source identity")
	return id
}

func sameDigest(a, b any) bool { return creditDigest(a) == creditDigest(b) }

func isImportedOrigin(v any) bool {
	o, ok := v.(*jsObject)
	return ok && o.get("kind") == "vendure-retained-credit-v1"
}

// sortedBy is [...rows].sort((a, b) => a[key].localeCompare(b[key])).
func sortedBy(rows []any, key func(any) string) []any {
	out := slices.Clone(rows)
	slices.SortStableFunc(out, func(a, b any) int { return localeCompare(key(a), key(b)) })
	return out
}

// sortedByID is [...rows].sort((a, b) => a.id.localeCompare(b.id)). The engine's sort passes every row but the first as a,
// so only the first can carry an id that is not text.
func sortedByID(rows []any) []any {
	for _, row := range rows[min(1, len(rows)):] {
		switch id := get(row, "id"); {
		case isNullish(id):
			typeError("Cannot read properties of " + nullishName(id) + " (reading 'localeCompare')")
		case !isString(id):
			typeError("a.id.localeCompare is not a function")
		}
	}
	return sortedBy(rows, func(row any) string { return text(get(row, "id")) })
}

func pickFields(v any, names ...string) *jsObject {
	o := newObject()
	for _, k := range names {
		o.set(k, get(v, k))
	}
	return o
}

func restoreFacts(history []any) *jsArray {
	out := list()
	for _, row := range sortedByID(history) {
		o := pickFields(row, "id", "idempotencyKey", "orderId", "accountCreditId", "relatedTransactionId", "orderLineId", "refundId", "kind", "status", "quantity", "amount", "delta", "allocation", "operationalAllocation")
		o.set("refundId", orElse(o.get("refundId"), nil))
		out.items = append(out.items, o)
	}
	return out
}

func importedMetadata(origin any) *jsObject {
	return newObject("vendure", newObject("id", get(origin, "sourceOrderId"), "sourceKey", get(origin, "sourceKey"), "editBasisV1", get(origin, "editBasisV1")))
}

func originBasis(origin any) *importedBasis {
	c := get(origin, "capture")
	return readImportedBasis(importedMetadata(origin), get(origin, "storeId"), get(origin, "orderId"), get(c, "currency"), get(c, "lines"), get(c, "couponCodes"))
}

type exactUnit struct{ net, gross float64 }

// originUnits are the ordinary unrounded prices of an imported order: every source adjustment except the credit itself.
func originUnits(origin any) map[string]exactUnit {
	entries, ok := maybe(get(origin, "editBasisV1"), "lines").(*jsArray)
	originFact(isObject(get(origin, "editBasisV1")) && ok, "ordinary source basis")
	promotionID := originID(originRecord(path(origin, "accountSource", "sourcePromotionRecord")).get("id"))
	out := map[string]exactUnit{}
	for _, entry := range entries.items {
		originFact(isObject(entry) && isString(get(entry, "orderLineId")), "ordinary source line")
		record := originRecord(get(entry, "sourceRecord"))
		adjustments, okA := record.get("adjustments").(*jsArray)
		taxes, okT := record.get("taxLines").(*jsArray)
		originFact(okA && okT, "ordinary source adjustments")
		matched := 0
		var ordinary []any
		for _, a := range adjustments.items {
			originFact(isObject(a), "ordinary source adjustment")
			if get(a, "adjustmentSource") != "PROMOTION:"+promotionID {
				ordinary = append(ordinary, a)
				continue
			}
			amount := originInteger(get(a, "amount"), true)
			originFact(amount <= 0, "source credit adjustment sign")
			if data := get(a, "data"); !isUndefined(data) {
				originFact(isObject(data), "source credit data")
				if v := get(data, "itemDistribution"); !isUndefined(v) {
					d, ok := v.(*jsArray)
					originFact(ok && all(d.items, func(n any) bool { _, isNumber := n.(float64); return isNumber && originInteger(n, true) <= 0 }) && total(d.items, "") == amount, "source credit distribution proof")
				}
			}
			matched++
		}
		originFact(matched <= 1, "source credit adjustment closure")
		quantity := originInteger(record.get("quantity"), false)
		placed := quantity
		if v := record.get("orderPlacedQuantity"); !isNullish(v) {
			placed = originInteger(v, false)
		}
		adjustment := 0.0
		for _, a := range ordinary {
			adjustment += originInteger(get(a, "amount"), true)
		}
		price := originInteger(record.get("listPrice"), false)
		if quantity != 0 {
			price += adjustment / max(quantity, placed)
		}
		rate := 0.0
		for _, t := range taxes.items {
			_, isNumber := maybe(t, "taxRate").(float64)
			originFact(isObject(t) && (isNumber || isString(get(t, "taxRate"))), "source ordinary tax")
			n := number(get(t, "taxRate"))
			originFact(!math.IsNaN(n) && !math.IsInf(n, 0) && n >= 0, "source ordinary tax")
			rate += n
		}
		factor := 1 + rate/100
		inclusive, isFlag := record.get("listPriceIncludesTax").(bool)
		originFact(price >= 0 && factor > 0 && isFlag, "source ordinary unit")
		if inclusive {
			out[get(entry, "orderLineId").(string)] = exactUnit{price / factor, price}
		} else {
			out[get(entry, "orderLineId").(string)] = exactUnit{price, float64(price * factor)}
		}
	}
	return out
}

func legacyRefundFacts(refund any) *jsObject {
	metadata := newObject()
	if m, ok := get(refund, "metadata").(*jsObject); ok {
		for _, k := range m.keys() {
			if oneOf(k, "vendureId", "sourceKey", "sourceId", "sourceMetadata", "vendure", "allocation", "creditUnitReturns") {
				metadata.set(k, m.fields[k])
			}
		}
	}
	var lines []any
	for _, l := range each(get(refund, "lines"), "refund.lines") {
		lines = append(lines, pickFields(l, "id", "orderLineId", "quantity", "amount"))
	}
	return newObject("id", get(refund, "id"), "state", get(refund, "state"), "amount", get(refund, "amount"), "metadata", metadata,
		"lines", list(sortedBy(lines, func(l any) string { return text(get(l, "id")) })...))
}

// legacyRefundMatches lets an open imported refund settle or fail; nothing else about it may change.
func legacyRefundMatches(captured, actual any) bool {
	before, after := get(captured, "state"), get(actual, "state")
	return (before == after || oneOf(before, "Pending", "Created") && oneOf(after, "Pending", "Created", "Settled", "Failed")) &&
		sameDigest(legacyRefundFacts(captured).with("state", undefinedValue{}), legacyRefundFacts(actual).with("state", undefinedValue{}))
}

const retainedFormat = "retained-pg-jsonb-text-v1"

func decoded(v any) any {
	if s, ok := v.(string); ok {
		return parsed(s)
	}
	return v
}

func validateOriginSources(origin *jsObject, actual any) {
	a, r := origin.get("accountSource"), origin.get("redemptionSource")
	account, promotion, redeem := originRecord(get(a, "sourceRecord")), originRecord(get(a, "sourcePromotionRecord")), originRecord(get(r, "sourceRecord"))
	store, key, order := origin.get("storeId"), origin.get("sourceKey"), origin.get("orderId")
	mapped := func(entity string, id any) string { return migrationID(store, key, entity, originID(id)) }
	originFact(get(a, "storeId") == store && get(r, "storeId") == store && get(a, "sourceKey") == key && get(r, "sourceKey") == key &&
		get(a, "id") == mapped("account-credit", get(a, "sourceId")) && get(a, "id") == mapped("account-credit", account.get("id")) &&
		get(a, "promotionId") == mapped("promotion", account.get("promotionId")) && get(a, "promotionId") == mapped("promotion", promotion.get("id")) &&
		path(a, "promotion", "id") == get(a, "promotionId") && path(a, "promotion", "storeId") == store && path(a, "promotion", "type") == "account_credit" &&
		get(a, "currency") == account.get("currencyCode") && get(a, "currency") == path(origin, "capture", "currency"), "account/promotion native mapping")
	originFact(get(a, "sourceDigest") == sha(serial(newObject("format", retainedFormat, "account", get(a, "sourceRecord"), "promotion", get(a, "sourcePromotionRecord")))) &&
		get(r, "sourceDigest") == sha(serial(newObject("format", retainedFormat, "transaction", get(r, "sourceRecord")))), "retained raw digest")
	actions, okActions := decoded(promotion.get("actions")).(*jsArray)
	conditions, okConditions := decoded(promotion.get("conditions")).(*jsArray)
	originFact(okActions && len(actions.items) == 1 && isObject(actions.items[0]) && get(actions.items[0], "code") == "account_credit_discount" && okConditions &&
		all(conditions.items, func(c any) bool { return isObject(c) && get(c, "code") == "account_credit_eligible" }), "source credit promotion semantics")
	originFact(get(r, "id") == mapped("account-credit-transaction", get(r, "sourceId")) && get(r, "id") == mapped("account-credit-transaction", redeem.get("id")) &&
		get(r, "accountCreditId") == get(a, "id") && get(r, "accountCreditId") == mapped("account-credit", redeem.get("accountCreditId")) &&
		get(r, "orderId") == order && get(r, "sourceOrderId") == origin.get("sourceOrderId") && originID(redeem.get("orderId")) == origin.get("sourceOrderId") &&
		get(r, "kind") == "REDEEM" && get(r, "status") == "POSTED" && redeem.get("kind") == get(r, "kind") && redeem.get("status") == get(r, "status") &&
		get(r, "amount") == originInteger(redeem.get("amount"), false) && number(get(r, "amount")) > 0 && get(r, "delta") == -number(get(r, "amount")) &&
		get(r, "delta") == originInteger(redeem.get("delta"), true), "immutable source redemption")
	stored, ok := get(r, "allocation").(string)
	originFact(ok, "original source allocation absent")
	allocation := parsed(stored)
	rawAllocation := decoded(redeem.get("allocation"))
	originFact(isObject(allocation) && sameDigest(allocation, rawAllocation) && (!isString(redeem.get("allocation")) || stored == redeem.get("allocation")) && isObject(get(r, "operationalAllocation")), "raw redemption allocation")
	native := newObject()
	for _, line := range objectKeys(allocation) {
		units, ok := get(allocation, line).(*jsArray)
		originFact(ok && len(units.items) > 0 && all(units.items, func(v any) bool { _, isNumber := v.(float64); return isNumber && originInteger(v, false) == v }), "source allocation unit vector")
		native.set(mapped("order-line", line), units)
	}
	originFact(sameDigest(native, get(r, "operationalAllocation")) && total(flat(get(r, "operationalAllocation")), "") == get(r, "amount"), "mapped full redemption allocation")
	if truthy(actual) {
		originFact(sameDigest(a, get(actual, "accountSource")) && sameDigest(r, pickFields(get(actual, "redemptionSource"), "id", "orderId", "accountCreditId", "kind", "status", "amount", "delta",
			"operationalAllocation", "storeId", "sourceKey", "sourceId", "sourceRecord", "sourceDigest", "allocation", "sourceOrderId")), "actual immutable source rows differ")
	}
}

// originUnitDomain lists every unit the source sold on each line and which of them the order still holds.
func originUnitDomain(origin *jsObject, state *fundingState, history []any) *jsObject {
	byID := map[any]any{}
	for _, row := range history {
		byID[get(row, "id")] = row
	}
	basis := origin.get("editBasisV1")
	originFact(isObject(basis) && isString(get(basis, "sourceDigest")) && isArray(get(basis, "lines")), "source basis domain")
	current, sources := newObject(), newObject()
	operational := path(origin, "redemptionSource", "operationalAllocation")
	for _, entry := range get(basis, "lines").(*jsArray).items {
		originFact(isObject(entry) && isString(get(entry, "orderLineId")), "source line domain")
		record, lineID := originRecord(get(entry, "sourceRecord")), get(entry, "orderLineId").(string)
		originFact(lineID == migrationID(origin.get("storeId"), origin.get("sourceKey"), "order-line", originID(get(entry, "sourceId"))), "source native line mapping")
		quantity := originInteger(record.get("quantity"), false)
		placed := quantity
		if v := record.get("orderPlacedQuantity"); !isNullish(v) {
			placed = originInteger(v, false)
		}
		allocated := 0
		if a, ok := get(operational, lineID).(*jsArray); ok {
			allocated = len(a.items)
		}
		adjustments, okA := record.get("adjustments").(*jsArray)
		taxes, okT := record.get("taxLines").(*jsArray)
		inclusive, isFlag := record.get("listPriceIncludesTax").(bool)
		originFact(okA && okT && isFlag, "source cash facts")
		listPrice, cash := originInteger(record.get("listPrice"), false), 0.0
		if placed > 0 {
			cash = originInteger(jsnum.Round(sourceLinePrices(quantity, placed, listPrice, inclusive, adjustments.items, taxes.items).proratedGross), false)
		}
		units := make([]any, int(max(quantity, placed, float64(allocated))))
		for i := range units {
			var index any
			id := "vendure:" + text(get(basis, "sourceDigest")) + ":" + lineID + ":" + numberText(float64(i), "")
			if i < allocated {
				index, id = float64(i), originalUnitID(path(origin, "redemptionSource", "id"), lineID, float64(i))
			}
			units[i] = newObject("sourceSlot", float64(i), "originalIndex", index, "unitId", id, "cashRefundGross", cash)
		}
		for _, refund := range each(path(origin, "capture", "legacyRefunds"), "origin.capture.legacyRefunds") {
			lines := []any{}
			originFact(isString(get(refund, "id")) && !isUndefined(get(refund, "amount")) &&
				all(items(get(refund, "lines"), "refund.lines.every"), func(l any) bool { return isString(get(l, "id")) }), "historical refund native identities")
			for _, l := range get(refund, "lines").(*jsArray).items {
				if get(l, "orderLineId") == lineID {
					lines = append(lines, l)
				}
			}
			if len(lines) == 0 {
				continue
			}
			var posted []any
			for _, id := range items(path(origin, "capture", "restoreIds"), "origin.capture.restoreIds.flatMap") {
				if row := byID[id]; row != nil && get(row, "refundId") == get(refund, "id") && get(row, "orderLineId") == lineID {
					posted = append(posted, row)
				}
			}
			settled := get(refund, "state") == "Settled"
			originFact(settled || len(posted) == 0, "historical refund/restore state differs")
			if get(refund, "state") == "Failed" {
				continue
			}
			original, refunded := 0.0, 0.0
			for _, row := range posted {
				original += originInteger(get(row, "quantity"), false)
			}
			for _, l := range lines {
				refunded += originInteger(get(l, "quantity"), false)
			}
			refunded = originInteger(refunded, false)
			originFact(original <= refunded && (allocated == 0 || original > 0 || refunded == 0), "historical original refund lacks restoration association")
			var available []*jsObject
			for _, u := range units {
				if u := u.(*jsObject); u.get("originalIndex") == nil && !truthy(u.get("legacyRefundId")) {
					available = append(available, u)
				}
			}
			spare := int(refunded - original)
			originFact(spare <= len(available), "historical refund exceeds retained null source slots")
			for _, u := range available[:spare] {
				u.set("legacyRefundId", get(refund, "id"))
				u.set("consumed", settled)
			}
		}
		var held, gone []any
		for _, u := range units {
			index := get(u, "originalIndex")
			if index != nil && state.isReturned(lineID, index) || get(u, "consumed") == true {
				gone = append(gone, get(u, "unitId"))
			} else {
				held = append(held, get(u, "unitId"))
			}
		}
		sources.set(lineID, list(units...))
		current.set(lineID, list(append(held, gone...)[:int(quantity)]...))
	}
	originFact(all(textList(objectKeys(operational)).items, func(id any) bool { return sources.has(id.(string)) }), "redemption source line outside order")
	return newObject("currentUnitIds", current, "sourceUnits", sources)
}

// provenOrigin is what later pricing needs from a placement, native or imported.
type provenOrigin struct {
	currency, inclusive, accountID, promotionID, amount any
	allocation                                          *jsObject
}

// decodeOrigin proves a placement. evidence may be nil or undefined.
func decodeOrigin(v any, evidence any) provenOrigin {
	if !isImportedOrigin(v) {
		credit := strictSnapshot(v, "origin").get("selectedCredit")
		originFact(truthy(credit), "native placement credit required")
		return provenOrigin{get(v, "currency"), get(v, "pricesIncludeTax"), get(credit, "accountId"), get(credit, "promotionId"), get(credit, "appliedAmount"), get(credit, "allocation").(*jsObject)}
	}
	origin := v.(*jsObject)
	originFact(origin.get("version") == 1.0 && origin.get("captureDigest") == creditDigest(origin.with("captureDigest", undefinedValue{})), "capture digest")
	validateOriginSources(origin, maybe(evidence, "importedSource"))
	c := origin.get("capture")
	originBasis(origin)
	if truthy(evidence) {
		ids := map[any]bool{}
		for _, id := range each(get(c, "restoreIds"), "c.restoreIds") {
			ids[id] = true
		}
		var prefix []any
		for _, row := range items(get(evidence, "history"), "evidence.history.filter") {
			if ids[get(row, "id")] {
				prefix = append(prefix, row)
			}
		}
		originFact(len(prefix) == len(ids) && creditDigest(restoreFacts(prefix)) == get(c, "restoreDigest"), "captured restore prefix")
		refunds, ok := get(evidence, "refunds").(*jsArray)
		originFact(get(evidence, "refundsComplete") == true && ok && all(items(get(c, "legacyRefunds"), "c.legacyRefunds.every"), func(refund any) bool {
			return some(refunds.items, func(actual any) bool {
				return get(actual, "id") == get(refund, "id") && legacyRefundMatches(refund, actual)
			})
		}) && creditDigest(get(c, "legacyRefunds")) == get(c, "refundDigest"), "captured refund prefix")
		state, refusal := tryFundingState(origin.get("redemptionSource"), list(prefix...), get(evidence, "historyComplete"))
		if refusal != nil {
			originFact(false, refusal.message)
		}
		originFact(sameDigest(originUnitDomain(origin, state, prefix), newObject("currentUnitIds", get(c, "currentUnitIds"), "sourceUnits", get(c, "sourceUnits"))), "captured source unit domain")
	}
	r := origin.get("redemptionSource")
	return provenOrigin{get(c, "currency"), get(c, "pricesIncludeTax"), path(origin, "accountSource", "id"), path(origin, "accountSource", "promotionId"), get(r, "amount"), clone(get(r, "operationalAllocation")).(*jsObject)}
}

// tryFundingState separates a refusal from any other error, which keeps unwinding.
func tryFundingState(redemption, history, complete any) (state *fundingState, refusal *fundingRefusal) {
	defer func() {
		switch v := recover().(type) {
		case nil:
		case thrown:
			r, ok := v.err.(*fundingRefusal)
			if !ok {
				panic(v)
			}
			refusal = r
		default:
			panic(v)
		}
	}()
	return readFundingState(redemption, history, complete), nil
}

// strictSnapshot is a native snapshot checked against its own lines.
func strictSnapshot(v any, name string) *jsObject {
	ctx := snapshotContext{currency: get(v, "currency"), settlement: true, totals: undefinedValue{}}
	for _, l := range items(get(v, "lines"), name+".lines.map") {
		ctx.lines = append(ctx.lines, lineCount{get(l, "orderLineId"), get(l, "quantity")})
	}
	return readSnapshot(v, ctx)
}
