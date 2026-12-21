package money

import "slices"

// Which shipping charge an edited order started from. A kept charge proves nothing by itself: the chain is followed
// back through the stored edit rows to the original carrier prices.

type shippingFacts struct {
	basis       []any // { sourceId, amount, includesTax, taxRateBps }
	adjustments *jsObject
	carriers    []any // { sourceId, methodCode, lineKeys }
}

func (f shippingFacts) value() *jsObject {
	return newObject("basis", list(f.basis...), "adjustments", f.adjustments, "carriers", list(f.carriers...))
}

func fieldsOf(xs []any, key string) []any {
	out := make([]any, len(xs))
	for i, x := range xs {
		out[i] = get(x, key)
	}
	return out
}

func find(xs []any, key string, v any) any {
	for _, x := range xs {
		if get(x, key) == v {
			return x
		}
	}
	return undefinedValue{}
}

func shippingCarriers(source any, prior shippingFacts, lines []any) []any {
	keys, active := map[any]bool{}, map[any]bool{}
	for _, l := range lines {
		keys[get(l, "key")] = true
		if number(get(l, "quantity")) > 0 {
			active[get(l, "key")] = true
		}
	}
	ids, priorIDs := fieldsOf(get(source, "lines").(*jsArray).items, "sourceId"), fieldsOf(prior.basis, "sourceId")
	sameIDs := sameSerial(list(ids...), list(priorIDs...))
	cursor, subset := -1, true
	for _, id := range ids {
		i := slices.Index(priorIDs, id)
		subset = i > cursor
		cursor = i
		if !subset {
			break
		}
	}
	for _, c := range prior.carriers {
		if !slices.Contains(ids, get(c, "sourceId")) {
			subset = subset && !some(get(c, "lineKeys").(*jsArray).items, func(k any) bool { return active[k] })
		}
	}
	repriced, isRepriced := get(source, "repricedBasis").(*jsArray)
	first := any("current-shipping")
	if len(priorIDs) > 0 {
		first = priorIDs[0]
	}
	replacement := isRepriced && len(ids) == 1 && ids[0] == first
	removal := isRepriced && len(repriced.items) == 0 && len(ids) == 0
	current(sameIDs || subset || replacement || removal, "shipping carrier custody differs")
	derived := make([]any, len(ids))
	for i, id := range ids {
		var method any
		held := list()
		if c := find(prior.carriers, "sourceId", id); !isUndefined(c) {
			method = orElse(get(c, "methodCode"), nil)
			for _, k := range get(c, "lineKeys").(*jsArray).items {
				if keys[k] {
					held.items = append(held.items, k)
				}
			}
		}
		derived[i] = newObject("sourceId", id, "methodCode", method, "lineKeys", held)
	}
	carriers := derived
	if c, ok := get(source, "carriers").(*jsArray); ok {
		carriers = c.items
	}
	current(len(carriers) == len(ids), "shipping carrier closure differs")
	members := map[any]bool{}
	everyKey := []any{}
	for _, l := range lines {
		everyKey = append(everyKey, get(l, "key"))
	}
	for i, c := range carriers {
		method := get(c, "methodCode")
		lineKeys, ok := get(c, "lineKeys").(*jsArray)
		current(get(c, "sourceId") == ids[i] && (method == nil || filled(method)) && ok, "shipping carrier identity differs")
		for _, k := range lineKeys.items {
			current(keys[k] && !members[k], "shipping carrier membership differs")
			members[k] = true
		}
		mine := sortedText(lineKeys.items)
		all := replacement && len(carriers) == 1 && sameSerial(mine, sortedText(everyKey))
		current(all || sameSerial(mine, sortedText(get(derived[i], "lineKeys").(*jsArray).items)), "shipping carrier membership transferred")
		// An older version 1 snapshot captured no method; its first source vector records the order's method.
		current(isRepriced || get(derived[i], "methodCode") == nil || method == get(derived[i], "methodCode"), "shipping carrier method changed without recalculation")
	}
	return carriers
}

func currentShipping(ordinary *jsObject, prior shippingFacts) shippingFacts {
	source := ordinary.get("retainedShipping")
	carriers := shippingCarriers(source, prior, linesOf(ordinary))
	ids := fieldsOf(get(source, "lines").(*jsArray).items, "sourceId")
	var basis []any
	if r, ok := get(source, "repricedBasis").(*jsArray); ok {
		basis = r.items
	} else {
		for _, b := range prior.basis {
			if slices.Contains(ids, get(b, "sourceId")) {
				basis = append(basis, b)
			}
		}
	}
	waived := some(ordinary.get("applied").(*jsArray).items, func(a any) bool { return !isUndefined(get(a, "shippingAdjustment")) })
	adjustments := newObject()
	for _, b := range basis {
		id := text(get(b, "sourceId"))
		var n any
		switch {
		case get(source, "mode") != "revalidate-promotions":
			n = orElse(prior.adjustments.get(id), 0.0)
		case waived:
			n = -number(get(b, "amount"))
		default:
			n = 0.0
		}
		adjustments.set(id, n)
	}
	return shippingFacts{basis, adjustments, carriers}
}

func shippingPairs(basis []any, adjustments *jsObject) []any {
	out := make([]any, len(basis))
	for i, b := range basis {
		amount := number(get(b, "amount"))
		if adjustments != nil {
			amount += number(orElse(adjustments.get(text(get(b, "sourceId"))), 0.0))
		}
		net, gross := taxPair(amount, number(get(b, "taxRateBps")), truthy(get(b, "includesTax")))
		out[i] = newObject("sourceId", get(b, "sourceId"), "net", net, "gross", gross)
	}
	return out
}

func directMoneyClosure(saved any, snapshot *jsObject, before bool) {
	s, ok := saved.(*jsObject)
	current(ok && isObject(s.get("totals")) && isArray(s.get("lines")), "direct shipping saved financial closure absent")
	for _, k := range totalNames[:5] {
		current(path(s, "totals", k) == path(snapshot, "totals", k), "direct shipping saved totals differ")
	}
	captured, lines := linesOf(snapshot), s.get("lines").(*jsArray).items
	current(len(lines) == len(captured), "direct shipping saved line closure differs")
	seen := map[any]bool{}
	for _, line := range lines {
		current(isObject(line) && isString(get(line, "id")) && !seen[get(line, "id")], "direct shipping saved line identity")
		id := get(line, "id")
		seen[id] = true
		c := find(captured, "orderLineId", id)
		current(!isUndefined(c) && get(line, "quantity") == get(c, "quantity"), "direct shipping saved line money differs")
		if get(line, "lineTotal") == get(c, "lineGross") {
			continue
		}
		current(before, "direct shipping saved line money differs")
		financial, ok := s.get("financialLines").(*jsArray)
		current(ok && len(financial.items) == len(captured), "direct shipping historical financial proof absent")
		var matches []any
		for _, f := range financial.items {
			if isObject(f) && get(f, "id") == id {
				matches = append(matches, f)
			}
		}
		current(len(matches) == 1, "direct shipping historical financial identity")
		actual, oldTotal := matches[0], number(get(c, "lineNet"))
		if truthy(get(c, "priceIncludesTax")) {
			oldTotal = number(get(c, "lineGross"))
		}
		subtotal := number(get(c, "unitListPrice")) * number(get(c, "quantity"))
		current(get(actual, "quantity") == get(c, "quantity") && get(actual, "unitPrice") == get(c, "unitListPrice") && get(actual, "lineSubtotal") == subtotal &&
			get(actual, "lineDiscount") == subtotal-oldTotal && get(actual, "lineTax") == 0.0 && get(actual, "lineTotal") == oldTotal && get(line, "lineTotal") == get(actual, "lineTotal"),
			"direct shipping historical checkout projection differs")
	}
}

// importedShipping turns retained source charges into facts. view translates order line ids to its line keys; nil keeps
// the ids.
func importedShipping(b *importedBasis, view *jsObject) shippingFacts {
	f := shippingFacts{adjustments: newObject()}
	for _, c := range b.shipping {
		f.basis = append(f.basis, newObject("sourceId", c.id, "amount", c.listPrice, "includesTax", c.includesTax, "taxRateBps", c.rate))
		f.adjustments.set(c.id, currentSum(c.adjustments))
		keys := list()
		for _, id := range c.lineIDs {
			if view == nil {
				keys.items = append(keys.items, id)
			} else if k := maybe(find(linesOf(view), "orderLineId", id), "key"); !isUndefined(k) {
				keys.items = append(keys.items, k)
			}
		}
		f.carriers = append(f.carriers, newObject("sourceId", c.id, "methodCode", c.methodCode, "lineKeys", keys))
	}
	return f
}

func (b *importedBasis) finalShipping() []any {
	var out []any
	for _, c := range b.shipping {
		out = append(out, newObject("sourceId", c.id, "net", c.net, "gross", c.gross))
	}
	return out
}

func directImportedShipping(before *jsObject, orderID any) *importedBasis {
	d, ok := before.get("importedPricingBasis").(*jsObject)
	current(ok && d.get("kind") == "vendure-order-edit-basis-v1" && d.get("orderId") == orderID && isString(d.get("storeId")) && isString(d.get("currency")) && isString(d.get("sourceKey")) &&
		isString(d.get("sourceOrderId")) && isObject(before.get("storedOrder")) && isArray(before.get("financialLines")), "direct imported shipping anchor absent")
	order := before.get("storedOrder")
	current(get(order, "id") == orderID && get(order, "storeId") == d.get("storeId") && get(order, "currency") == d.get("currency") && isObject(before.get("totals")), "direct imported shipping order differs")
	for _, k := range totalNames[:5] {
		current(path(before, "totals", k) == get(order, k), "direct imported shipping captured totals differ")
	}
	lines := list()
	for _, l := range before.get("financialLines").(*jsArray).items {
		ok := isObject(l) && isString(get(l, "id")) && isString(get(l, "orderId")) && isString(get(l, "storeId"))
		for _, k := range []string{"quantity", "unitPrice", "lineSubtotal", "lineDiscount", "lineTax", "lineTotal"} {
			if ok {
				_, ok = get(l, k).(float64)
			}
		}
		current(ok, "direct imported financial line")
		lines.items = append(lines.items, pickFields(l, "id", "orderId", "storeId", "quantity", "unitPrice", "lineSubtotal", "lineDiscount", "lineTax", "lineTotal", "metadata"))
	}
	display, ok := before.get("lines").(*jsArray)
	current(ok && len(display.items) == len(lines.items), "direct imported display line closure")
	seen := map[any]bool{}
	for _, l := range display.items {
		current(isObject(l) && isString(get(l, "id")) && !seen[get(l, "id")], "direct imported display line identity")
		seen[get(l, "id")] = true
		actual := find(lines.items, "id", get(l, "id"))
		current(!isUndefined(actual) && get(actual, "quantity") == get(l, "quantity") && get(actual, "lineTotal") == get(l, "lineTotal"), "direct imported captured line differs")
	}
	return readImportedBasis(importedMetadata(d), d.get("storeId"), orderID, d.get("currency"), lines, undefinedValue{})
}

func distinctRows(sources []any) int { return distinct(fieldsOf(sources, "id")) }

// shippingSource follows a view's shipping back to its source. seen guards against a cycle and bounds the chain by the
// number of stored rows. orderContext is undefined for orders priced with a credit.
func shippingSource(view *jsObject, evidence any, sources []any, seen map[string]bool, resolve pricingResolver, orderContext any) shippingFacts {
	snapshot := view.get("snapshot")
	hash := creditDigest(snapshot)
	current(!seen[hash], "shipping predecessor cycle")
	seen[hash] = true
	if isImportedOrigin(snapshot) {
		return importedShipping(originBasis(snapshot), view)
	}
	native := get(snapshot, "version") == 1.0
	ordinary := snapshot.(*jsObject)
	if get(snapshot, "version") == 2.0 {
		ordinary = get(snapshot, "ordinary").(*jsObject)
	}
	retained := ordinary.get("retainedShipping")
	if !truthy(retained) {
		basis := ordinary.get("shippingBasis")
		return shippingFacts{
			[]any{newObject("sourceId", "current-shipping", "amount", get(basis, "amount"), "includesTax", get(basis, "includesTax"), "taxRateBps", get(basis, "taxRateBps"))},
			newObject("current-shipping", number(path(ordinary, "totals", "shippingTotal"))-number(get(basis, "amount"))),
			[]any{newObject("sourceId", "current-shipping", "methodCode", orElse(maybe(orderContext, "shippingMethodCode"), nil), "lineKeys", list(fieldsOf(linesOf(ordinary), "key")...))}}
	}
	mode := get(retained, "mode")
	if native {
		orderID := orElse(maybe(orderContext, "orderId"), maybe(maybe(evidence, "redemption"), "orderId"))
		current(truthy(orderID) && len(seen) <= distinctRows(sources), "direct shipping durable ancestry exhausted")
		var candidates []any
		for _, row := range sources {
			if after, ok := durable(row, "after"); get(row, "orderId") == orderID && ok && after.get("currentPricingDigest") == hash && creditDigest(after.get("currentPricing")) == hash {
				candidates = append(candidates, row)
			}
		}
		current(len(candidates) == 1, "direct shipping durable source ambiguous or absent")
		before, okBefore := durable(candidates[0], "before")
		after, _ := durable(candidates[0], "after")
		current(okBefore, "direct shipping durable row shape")
		actual := strictSnapshot(after.get("currentPricing"), "s")
		current(sameSerial(actual, snapshot), "direct shipping actual snapshot differs")
		directMoneyClosure(after, actual, false)
		var facts shippingFacts
		var priorFinal []any
		if old := before.get("currentPricing"); !isNullish(old) {
			current(isObject(old) && get(old, "version") == 1.0 && !isImportedOrigin(old), "direct shipping predecessor must be native V1")
			prior := strictSnapshot(old, "s")
			directMoneyClosure(before, prior, true)
			current(get(retained, "sourceDigest") == creditDigest(prior), "direct shipping predecessor digest differs")
			var method any
			if s := before.get("shipping"); isObject(s) && isString(get(s, "methodCode")) {
				method = get(s, "methodCode")
			}
			facts = shippingSource(viewV1(prior, evidence), evidence, sources, seen, resolve, newObject("orderId", orderID, "shippingMethodCode", method))
			if f, ok := prior.get("retainedShippingFinal").(*jsArray); ok {
				priorFinal = f.items
			} else {
				priorFinal = shippingPairs(facts.basis, facts.adjustments)
			}
		} else {
			raw := directImportedShipping(before, orderID)
			facts, priorFinal = importedShipping(raw, nil), raw.finalShipping()
			current(get(retained, "sourceDigest") == raw.digest, "direct imported shipping digest differs")
		}
		shippingCarriers(retained, facts, linesOf(ordinary))
		repriced, isRepriced := get(retained, "repricedBasis").(*jsArray)
		expected := priorFinal
		switch {
		case mode == "keep":
		case mode == "revalidate-promotions" && isRepriced:
			expected = shippingPairs(repriced.items, nil)
		case mode == "revalidate-promotions":
			expected = shippingPairs(facts.basis, nil)
		default:
			expected = shippingPairs(repriced.items, facts.adjustments)
		}
		current(sameSerial(list(retainedOnly(expected, get(retained, "lines").(*jsArray).items)...), get(retained, "lines")), "direct shipping source pairs differ")
		return currentShipping(ordinary, facts)
	}
	current(truthy(evidence), "shipping durable credit evidence absent")
	current(get(snapshot, "version") == 2.0 && len(seen) <= distinctRows(sources), "shipping durable ancestry exhausted")
	rowContext := func(lines *jsArray) *jsObject {
		return newObject("currency", view.get("currency"), "orderLines", lines, "mode", ModeSettlement, "creditEvidence", evidence, "pricingSources", list(sources...))
	}
	if resolve != nil {
		resolve(hash)
	} else {
		readPricingGraph(snapshot, rowContext(orderLinesOf(view)), nil)
	}
	lineage := get(snapshot, "lineage")
	var row any
	for _, r := range sources {
		if get(r, "id") == get(lineage, "editId") && get(r, "orderId") == path(evidence, "redemption", "orderId") {
			row = r
			break
		}
	}
	current(row != nil && isObject(get(row, "before")) && creditDigest(path(row, "before", "currentPricing")) == get(lineage, "predecessorSnapshotDigest"), "shipping durable predecessor differs")
	raw := path(row, "before", "currentPricing")
	sold := list()
	if isImportedOrigin(raw) {
		for _, l := range path(raw, "capture", "lines").(*jsArray).items {
			sold.items = append(sold.items, pickFields(l, "id", "quantity"))
		}
	} else if ls, ok := maybe(raw, "lines").(*jsArray); ok {
		for _, l := range ls.items {
			_, isNumber := maybe(l, "quantity").(float64)
			current(isObject(l) && isString(get(l, "orderLineId")) && isNumber, "shipping predecessor line")
			sold.items = append(sold.items, newObject("id", get(l, "orderLineId"), "quantity", get(l, "quantity")))
		}
	}
	var prior *jsObject
	if resolve != nil {
		prior = resolve(text(get(lineage, "predecessorSnapshotDigest")))
	} else {
		prior = readPricingGraph(raw, rowContext(sold), nil)
	}
	current(prior != nil, "shipping predecessor absent")
	facts := shippingSource(prior, evidence, sources, seen, resolve, undefinedValue{})
	if mode == "revalidate-promotions" {
		origin := get(snapshot, "origin")
		if isImportedOrigin(origin) && isObject(get(origin, "editBasisV1")) && get(retained, "sourceDigest") == path(origin, "editBasisV1", "sourceDigest") {
			facts = shippingSource(viewImported(origin.(*jsObject), evidence), evidence, sources, map[string]bool{}, resolve, undefinedValue{})
		}
	}
	return currentShipping(ordinary, facts)
}

func orderLinesOf(view *jsObject) *jsArray {
	out := list()
	for _, l := range linesOf(view) {
		out.items = append(out.items, newObject("id", get(l, "orderLineId"), "quantity", get(l, "quantity")))
	}
	return out
}

// retainedOnly drops the source lines an edit removed.
func retainedOnly(pairs, kept []any) []any {
	var out []any
	for _, p := range pairs {
		if !isUndefined(find(kept, "sourceId", get(p, "sourceId"))) {
			out = append(out, p)
		}
	}
	return out
}

// sourceShipping validates the credit chain once and then follows shipping through the validated views.
func sourceShipping(view *jsObject, evidence any, sources []any, orderContext any) shippingFacts {
	var resolve pricingResolver
	if snapshot := view.get("snapshot"); get(snapshot, "version") == 2.0 {
		current(truthy(evidence), "shipping durable credit evidence absent")
		cache := map[string]*jsObject{}
		readPricingGraph(snapshot, newObject("currency", view.get("currency"), "orderLines", orderLinesOf(view), "mode", ModeSettlement, "creditEvidence", evidence, "pricingSources", list(sources...)),
			func(hash string, v *jsObject) { cache[hash] = v })
		resolve = func(hash string) *jsObject {
			v := cache[hash]
			current(v != nil, "shipping source outside validated graph")
			return v
		}
	}
	return shippingSource(view, evidence, sources, map[string]bool{}, resolve, orderContext)
}

func validateSourceComponents(ordinary, origin, predecessor *jsObject, evidence, pricingSources any, resolve pricingResolver) {
	var imported *importedBasis
	if isImportedOrigin(origin) {
		imported = originBasis(origin)
	}
	var sources []any
	if !isUndefined(pricingSources) {
		sources = each(pricingSources, "sources")
	}
	oldSnapshot := predecessor.get("snapshot")
	var previous *jsObject
	switch {
	case get(oldSnapshot, "version") == 2.0:
		previous = get(oldSnapshot, "ordinary").(*jsObject)
	case !isImportedOrigin(oldSnapshot):
		previous = oldSnapshot.(*jsObject)
	}
	if source := ordinary.get("retainedShipping"); truthy(source) {
		mode, digest := get(source, "mode"), get(source, "sourceDigest")
		repriced, isRepriced := get(source, "repricedBasis").(*jsArray)
		var facts shippingFacts
		if resolve != nil {
			facts = shippingSource(predecessor, evidence, sources, map[string]bool{}, resolve, undefinedValue{})
		} else {
			facts = sourceShipping(predecessor, evidence, sources, undefinedValue{})
		}
		var expected []any
		if digest == creditDigest(oldSnapshot) {
			switch {
			case isRepriced && mode == "revalidate-promotions":
				expected = shippingPairs(repriced.items, nil)
			case isRepriced:
				expected = shippingPairs(repriced.items, facts.adjustments)
			case mode == "revalidate-promotions":
				expected = shippingPairs(facts.basis, nil)
			case previous == nil:
				current(imported != nil, "predecessor shipping source absent")
				expected = imported.finalShipping()
			case truthy(previous.get("retainedShipping")):
				expected = previous.get("retainedShippingFinal").(*jsArray).items
			default:
				basis := previous.get("shippingBasis")
				amount := get(basis, "amount")
				if mode == "keep" {
					amount = path(previous, "totals", "shippingTotal")
				}
				expected = shippingPairs([]any{newObject("sourceId", "current-shipping", "amount", amount, "includesTax", get(basis, "includesTax"), "taxRateBps", get(basis, "taxRateBps"))}, nil)
			}
		} else {
			current(mode != "recalculate-keep-promotions", "shipping repricing requires immediate predecessor proof")
			current(imported != nil && digest == imported.digest, "shipping raw source binding")
			facts = importedShipping(imported, predecessor)
			switch {
			case isRepriced:
				expected = shippingPairs(repriced.items, nil)
			case mode == "keep":
				expected = imported.finalShipping()
			default:
				expected = shippingPairs(facts.basis, nil)
			}
		}
		shippingCarriers(source, facts, linesOf(ordinary))
		lines := get(source, "lines").(*jsArray)
		current(sameSerial(lines, list(retainedOnly(expected, lines.items)...)), "shipping source pairs differ")
	}
	for _, a := range ordinary.get("adjustments").(*jsArray).items {
		charge := get(a, "sourceSurcharge")
		if !truthy(charge) {
			continue
		}
		ok := imported != nil && get(charge, "sourceDigest") == imported.digest
		if ok {
			original := findCharge(imported.surcharges, get(charge, "sourceId"))
			ok = original != nil && get(charge, "net") == original.net && get(charge, "gross") == original.gross
		}
		current(ok, "surcharge raw source binding")
	}
}
