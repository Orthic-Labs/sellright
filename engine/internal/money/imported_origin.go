package money

import (
	"encoding/json"
	"slices"
)

// ImportedOriginInput is an imported order's stored facts. Lines is the JSON of its billed lines, AccountSource and
// RedemptionSource the rows the import wrote.
type ImportedOriginInput struct {
	StoreID, OrderID, Currency      string
	Metadata, Lines                 json.RawMessage
	CouponCodes                     []string
	Totals                          MoneyTotals
	AccountSource, RedemptionSource json.RawMessage
	Evidence                        CreditEvidence
}

// BuildImportedCreditOrigin captures the placement of an imported order that was paid with credit. The import could not
// write a snapshot, so the first change to the order proves one from the retained source rows. Store the result once.
func BuildImportedCreditOrigin(in ImportedOriginInput) (snapshot json.RawMessage, err error) {
	defer catchFunding(&err)
	metadata, lines, evidence := toValue(in.Metadata), toValue(in.Lines), evidenceValue(&in.Evidence)
	key, isText := maybe(maybe(metadata, "vendure"), "sourceKey").(string)
	originFact(isText, "order source identity")
	source := get(metadata, "vendure")
	basis := readImportedBasis(metadata, in.StoreID, in.OrderID, in.Currency, lines, textList(in.CouponCodes))
	originFact(in.Evidence.RefundsComplete && in.Evidence.Refunds != nil, "complete initial refunds required")
	state, refusal := tryFundingState(get(evidence, "redemption"), get(evidence, "history"), get(evidence, "historyComplete"))
	if refusal != nil {
		originFact(false, refusal.message)
	}
	history := get(evidence, "history").(*jsArray).items
	ids := make([]string, len(history))
	for i, row := range history {
		ids[i] = text(get(row, "id"))
	}
	slices.SortFunc(ids, compareUTF16)
	refunds := list()
	for _, r := range get(evidence, "refunds").(*jsArray).items {
		refunds.items = append(refunds.items, legacyRefundFacts(r))
	}
	redemption := []string{"id", "orderId", "accountCreditId", "kind", "status", "amount", "delta", "operationalAllocation"}
	capture := newObject("currency", in.Currency, "pricesIncludeTax", basis.inclusive, "couponCodes", textList(in.CouponCodes), "totals", toValue(in.Totals), "lines", lines,
		"restoreIds", textList(ids), "restoreDigest", creditDigest(restoreFacts(history)), "legacyRefunds", refunds, "refundDigest", creditDigest(refunds))
	origin := newObject("kind", "vendure-retained-credit-v1", "version", 1.0, "storeId", in.StoreID, "orderId", in.OrderID, "sourceKey", key, "sourceOrderId", originID(get(source, "id")),
		"editBasisV1", get(source, "editBasisV1"), "accountSource", toValue(in.AccountSource),
		"redemptionSource", pickFields(toValue(in.RedemptionSource), append(slices.Clone(redemption), "storeId", "sourceKey", "sourceId", "sourceRecord", "sourceDigest", "allocation", "sourceOrderId")...),
		"capture", capture)
	originFact(in.OrderID == migrationID(in.StoreID, key, "order", origin.get("sourceOrderId")), "native/source order mapping")
	actual := get(evidence, "importedSource")
	if isNullish(actual) {
		actual = newObject("accountSource", toValue(in.AccountSource), "redemptionSource", toValue(in.RedemptionSource))
	}
	validateOriginSources(origin, actual)
	originFact(sameDigest(pickFields(get(evidence, "redemption"), redemption...), pickFields(origin.get("redemptionSource"), redemption...)), "actual redemption projection")
	domain := originUnitDomain(origin, state, history)
	capture.set("currentUnitIds", domain.get("currentUnitIds"))
	capture.set("sourceUnits", domain.get("sourceUnits"))
	origin.set("captureDigest", creditDigest(origin))
	return json.RawMessage(plainJSON(origin)), nil
}

// IsImportedCreditOrigin reports whether a stored snapshot is a captured imported placement.
func IsImportedCreditOrigin(snapshot json.RawMessage) bool {
	v, err := parseValue(snapshot)
	return err == nil && isImportedOrigin(v)
}

// CheckCreditOrigin proves a placement against the ledger. evidence may be nil.
func CheckCreditOrigin(origin json.RawMessage, evidence *CreditEvidence) (inclusive bool, err error) {
	defer catchFunding(&err)
	return decodeOrigin(toValue(origin), evidenceValue(evidence)).inclusive == true, nil
}

// PendingImportedEdit is a prepared edit of an imported order whose placement is not on the order yet: the edit row holds
// it until the edit activates.
type PendingImportedEdit struct {
	ID, OrderID, Fingerprint string
	Before, After            json.RawMessage
	Order                    json.RawMessage   // the order's stored row
	Redemption               json.RawMessage   // stored ledger rows
	History                  []json.RawMessage // in the order of Evidence.History
	Sources                  []PricingSource
}

func financialOrder(v any) *jsObject {
	pending(isObject(v))
	meta := get(v, "metadata")
	points := maybe(maybe(meta, "loyalty"), "pointsDiscount")
	if isNullish(points) {
		points = 0.0
	}
	return pickFields(v, "id", "storeId", "currency", "couponCodes", "subtotal", "discountTotal", "shippingTotal", "taxTotal", "grandTotal").
		with("pointsDiscount", points, "sourceMetadata", maybe(meta, "vendure"))
}

func pending(ok bool) {
	if !ok {
		throw("Pending imported origin proof differs")
	}
}

// ProvePendingImportedOrigin returns the placement a prepared edit captured. The row is no authority by itself: its
// financial facts must equal the live ones, and the placement must come out the same when it is built again from the
// source rows and the part of the ledger it was built on.
func ProvePendingImportedOrigin(in ImportedOriginInput, edit PendingImportedEdit) (snapshot json.RawMessage, err error) {
	defer catchFunding(&err)
	before, after := toValue(edit.Before), toValue(edit.After)
	pending(isObject(before) && isObject(after))
	stored, origin, beforeLines := get(before, "storedOrder"), get(before, "currentPricing"), get(before, "financialLines")
	pending(isImportedOrigin(origin) && isObject(stored) && isArray(beforeLines))
	p, err := readProposal(get(after, "proposal"))
	if err != nil {
		return nil, err
	}
	equal := func(a, b any) bool { return sha(serial(a)) == sha(serial(b)) }
	activation := toValue(p.Activation)
	pending(edit.OrderID == in.OrderID && p.EditID == edit.ID && p.OrderID == edit.OrderID && p.RequestFingerprint == edit.Fingerprint && p.BeforeFingerprint == get(before, "storedFingerprint") &&
		get(origin, "orderId") == in.OrderID && get(origin, "storeId") == in.StoreID && isObject(activation) && isObject(get(activation, "predecessor")) &&
		equal(get(activation, "beforeOrder"), stored) && equal(get(activation, "origin"), origin) && equal(path(activation, "predecessor", "snapshot"), origin))
	pending(equal(financialOrder(stored), financialOrder(toValue(edit.Order))))
	var financial []any
	for _, l := range beforeLines.(*jsArray).items {
		pending(isObject(l))
		financial = append(financial, pickFields(l, "id", "storeId", "orderId", "quantity", "unitPrice", "lineSubtotal", "lineDiscount", "lineTax", "lineTotal", "metadata"))
	}
	lines := toValue(in.Lines).(*jsArray)
	pending(equal(list(sortedByID(financial)...), list(sortedByID(lines.items)...)))
	decodeOrigin(origin, evidenceValue(&in.Evidence))

	capture := get(origin, "capture")
	prefix := map[any]bool{}
	for _, id := range each(get(capture, "restoreIds"), "capture.restoreIds") {
		prefix[id] = true
	}
	captured := in
	captured.Evidence.History = []CreditRestoration{}
	history := []json.RawMessage{}
	for i, h := range in.Evidence.History {
		if prefix[h.ID] {
			captured.Evidence.History = append(captured.Evidence.History, h)
			history = append(history, edit.History[i])
		}
	}
	captured.Evidence.Refunds = []CreditRefund{}
	if err := json.Unmarshal([]byte(plainJSON(get(capture, "legacyRefunds"))), &captured.Evidence.Refunds); err != nil {
		return nil, err
	}
	ordered := list()
	for _, l := range each(get(capture, "lines"), "capture.lines") {
		found := false
		for _, actual := range lines.items {
			if get(actual, "id") == get(l, "id") {
				ordered.items, found = append(ordered.items, actual), true
				break
			}
		}
		pending(found)
	}
	pending(len(ordered.items) == len(lines.items))
	captured.Lines = json.RawMessage(plainJSON(ordered))
	again, err := BuildImportedCreditOrigin(captured)
	if err != nil {
		return nil, err
	}
	ledger, err := EditLedgerDigest(edit.Redemption, history)
	if err != nil {
		return nil, err
	}
	pending(equal(toValue(again), origin) && p.BeforeLedgerPrefixDigest == ledger)

	quantities := []LineQuantity{}
	for _, l := range lines.items {
		quantities = append(quantities, LineQuantity{ID: text(get(l, "id")), Quantity: int64(number(get(l, "quantity")))})
	}
	snapshot = json.RawMessage(plainJSON(origin))
	read := func(e CreditEvidence, sources []PricingSource) *CurrentOrderPricing {
		e.ImportedOrigin = snapshot
		c, err := ReadCurrentOrderPricingSnapshot(snapshot, CurrentPricingContext{SnapshotContext{in.Currency, quantities, ModeSettlement, &in.Totals}, &e, sources})
		if err != nil {
			throwErr(err)
		}
		return c
	}
	predecessor := read(captured.Evidence, nil)
	pending(predecessor != nil && equal(get(activation, "predecessor"), predecessor.value))
	read(in.Evidence, edit.Sources)
	return snapshot, nil
}

// MigrationID is the id an import gave the row it made from a source row.
func MigrationID(storeID, sourceKey, entity, sourceID string) string {
	return migrationID(storeID, sourceKey, entity, sourceID)
}
