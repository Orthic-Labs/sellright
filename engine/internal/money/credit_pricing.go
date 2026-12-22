package money

import (
	"encoding/json"
	"errors"
	"runtime"
)

// CreditRedemption is the posted REDEEM transaction an order's credit was spent with.
type CreditRedemption struct {
	ID                    string             `json:"id"`
	OrderID               *string            `json:"orderId"`
	AccountCreditID       string             `json:"accountCreditId"`
	Kind                  string             `json:"kind"`
	Status                string             `json:"status"`
	Amount                int64              `json:"amount"`
	Delta                 int64              `json:"delta"`
	OperationalAllocation map[string][]int64 `json:"operationalAllocation"`
}

// CreditRestoration is one posted RESTORE transaction of that redemption.
type CreditRestoration struct {
	ID                    string             `json:"id"`
	IdempotencyKey        string             `json:"idempotencyKey"`
	OrderID               *string            `json:"orderId"`
	AccountCreditID       string             `json:"accountCreditId"`
	RelatedTransactionID  *string            `json:"relatedTransactionId"`
	OrderLineID           *string            `json:"orderLineId"`
	RefundID              *string            `json:"refundId"`
	Kind                  string             `json:"kind"`
	Status                string             `json:"status"`
	Quantity              *int64             `json:"quantity"`
	Amount                int64              `json:"amount"`
	Delta                 int64              `json:"delta"`
	Allocation            *string            `json:"allocation"`
	OperationalAllocation map[string][]int64 `json:"operationalAllocation"`
}

type CreditRefundLine struct {
	ID          string `json:"id,omitempty"`
	OrderLineID string `json:"orderLineId"`
	Quantity    int64  `json:"quantity"`
	Amount      int64  `json:"amount"`
}

type CreditRefund struct {
	ID       string             `json:"id"`
	State    string             `json:"state"`
	Metadata json.RawMessage    `json:"metadata"`
	Amount   *int64             `json:"amount,omitempty"`
	Lines    []CreditRefundLine `json:"lines"`
}

// CreditEvidence is everything the database knows about one redemption. The Complete flags are the caller's statement
// that it loaded every row; a proof over partial history is refused.
type CreditEvidence struct {
	Redemption      CreditRedemption    `json:"redemption"`
	History         []CreditRestoration `json:"history"`
	HistoryComplete bool                `json:"historyComplete"`
	Refunds         []CreditRefund      `json:"refunds"`
	RefundsComplete bool                `json:"refundsComplete,omitempty"`
	ImportedSource  json.RawMessage     `json:"importedSource,omitempty"`
	ImportedOrigin  json.RawMessage     `json:"importedOrigin,omitempty"`
}

// PricingSource is one activated order edit row.
type PricingSource struct {
	ID         string          `json:"id"`
	OrderID    string          `json:"orderId"`
	Before     json.RawMessage `json:"before"`
	After      json.RawMessage `json:"after"`
	Settlement json.RawMessage `json:"settlement"`
}

type CurrentPricingContext struct {
	SnapshotContext
	Evidence *CreditEvidence
	Sources  []PricingSource
}

type UnitEconomics struct {
	Net             int64 `json:"net"`
	Gross           int64 `json:"gross"`
	CashRefundGross int64 `json:"cashRefundGross"`
}

type SourceRefundUnit struct {
	UnitEconomics
	UnitID        string `json:"unitId"`
	OriginalIndex *int64 `json:"originalIndex"`
	Present       bool   `json:"present"`
}

type CurrentPricingLine struct {
	SnapshotLine
	CashRefundGrossUnits []int64 `json:"cashRefundGrossUnits"`
}

type CreditFundingState struct {
	Remaining       map[string][]int64 `json:"remaining"`
	ReturnedIndexes map[string][]int64 `json:"returnedIndexes"`
	Redeemed        int64              `json:"redeemed"`
	Restored        int64              `json:"restored"`
	Retained        int64              `json:"retained"`
}

// CurrentOrderPricing is a proven reading of an order's current prices. Pass it back unchanged as the predecessor of the
// next edit: the builder recomputes it from Snapshot and refuses any difference. The fields are a view of JSON.
type CurrentOrderPricing struct {
	Snapshot                json.RawMessage               `json:"snapshot"`
	Currency                string                        `json:"currency"`
	PricesIncludeTax        bool                          `json:"pricesIncludeTax"`
	CouponCodes             []string                      `json:"couponCodes"`
	QuoteHash               string                        `json:"quoteHash"`
	Lines                   []CurrentPricingLine          `json:"lines"`
	Totals                  MoneyTotals                   `json:"totals"`
	SelectedCredit          *SelectedCredit               `json:"selectedCredit"`
	OriginalUnitIndexes     map[string][]*int64           `json:"originalUnitIndexes"`
	UnitIDs                 map[string][]string           `json:"unitIds"`
	UnitEconomics           map[string][]UnitEconomics    `json:"unitEconomics"`
	ConsumedPositions       map[string][]int64            `json:"consumedPositions"`
	LiveAllocation          map[string][]int64            `json:"liveAllocation"` // later returns can lower it below the saved prices
	FundingState            *CreditFundingState           `json:"fundingState"`
	SourceCustody           json.RawMessage               `json:"sourceCustody"`
	LiveDetachedAllocation  map[string][]int64            `json:"liveDetachedAllocation"`
	SourceRefundUnits       map[string][]SourceRefundUnit `json:"sourceRefundUnits"`
	AdmittedLegacyRefundIDs []string                      `json:"admittedLegacyRefundIds"`
	ConsumedSourceUnitIDs   []string                      `json:"consumedSourceUnitIds"`
	ReservedSourceUnitIDs   []string                      `json:"reservedSourceUnitIds"`

	JSON  json.RawMessage `json:"-"`
	value *jsObject
}

// OrdinaryUnitFact is what the pricing stack applied to one line; see LineSnapshot.
type OrdinaryUnitFact struct {
	SourceAdjustmentTotal   int64 `json:"sourceAdjustmentTotal"`
	SourceAdjustmentDivisor int64 `json:"sourceAdjustmentDivisor"`
}

type CreditLineage struct {
	EditID                    string   `json:"editId"`
	PredecessorSnapshotDigest string   `json:"predecessorSnapshotDigest"`
	ConsumedUnitIDs           []string `json:"consumedUnitIds"`
	PredecessorUnitMapDigest  *string  `json:"predecessorUnitMapDigest,omitempty"`
}

type BuildCreditPricingInput struct {
	Origin              json.RawMessage // the placement snapshot, native or imported
	Ordinary            json.RawMessage // the edited order priced without the credit
	CouponCodes         []string
	Evidence            CreditEvidence
	OriginalUnitIndexes map[string][]*int64 // nil index: a unit born in an edit
	OrdinaryUnitFacts   map[string]OrdinaryUnitFact
	UnitIDs             map[string][]string
	Predecessor         *CurrentOrderPricing // nil: the placement itself
	Lineage             CreditLineage
	SourceCustody       json.RawMessage
	Sources             []PricingSource
}

type FundingTargetsInput struct {
	Ordinary               json.RawMessage
	OriginalUnitIndexes    map[string][]*int64
	Basis                  string // net | gross, of the original redemption
	OrdinaryUnitFacts      map[string]OrdinaryUnitFact
	ConsumedPositions      map[string][]int64
	SourceCustody          json.RawMessage
	LiveDetachedAllocation map[string][]int64
	ConsumedUnitIDs        []string
}

type FundingTargetUnit struct {
	OriginalIndex *int64 `json:"originalIndex"`
	MaximumCredit int64  `json:"maximumCredit"`
	Consumed      *bool  `json:"consumed,omitempty"`
	UnitID        string `json:"unitId,omitempty"`
}

type FundingTargetLine struct {
	OrderLineID string              `json:"orderLineId"`
	Units       []FundingTargetUnit `json:"units"`
}

type ShippingSourceFacts struct {
	Basis       []ShippingBasis   `json:"basis"`
	Adjustments map[string]int64  `json:"adjustments"`
	Carriers    []ShippingCarrier `json:"carriers"`
}

type ShippingOrderContext struct {
	OrderID            string  `json:"orderId"`
	ShippingMethodCode *string `json:"shippingMethodCode"`
}

var errMalformedPricing = errors.New("Invalid current credit pricing: malformed value")

// catchMalformed is catch for the credit readers. They follow the source in checking some shapes only by using them, so a
// value of the wrong type in stored JSON surfaces as a failed type assertion or index: a refusal, not a crash.
func catchMalformed(err *error) { malformed(recover(), err) }

func malformed(raised any, err *error) {
	switch v := raised.(type) {
	case nil:
	case thrown:
		*err = v.err
	case runtime.Error:
		*err = errMalformedPricing
	default:
		panic(v)
	}
}

func evidenceValue(e *CreditEvidence) any {
	if e == nil {
		return undefinedValue{}
	}
	c := *e
	if c.History == nil {
		c.History = []CreditRestoration{}
	}
	if c.Refunds == nil {
		c.Refunds = []CreditRefund{}
	}
	return toValue(c)
}

func sourcesValue(sources []PricingSource) *jsArray {
	out := list()
	for _, s := range sources {
		out.items = append(out.items, newObject("id", s.ID, "orderId", s.OrderID, "before", toValue(s.Before), "after", toValue(s.After), "settlement", toValue(s.Settlement)))
	}
	return out
}

func viewOf(v *jsObject) (*CurrentOrderPricing, error) {
	out := &CurrentOrderPricing{JSON: json.RawMessage(plainJSON(v)), value: v}
	if err := json.Unmarshal(out.JSON, out); err != nil {
		return nil, errMalformedPricing
	}
	return out, nil
}

// CreditPricingSnapshotDigest identifies a stored snapshot of any version; edit rows and refunds refer to it by this.
func CreditPricingSnapshotDigest(snapshot json.RawMessage) (digest string, err error) {
	defer catchMalformed(&err)
	return creditDigest(toValue(snapshot)), nil
}

// CurrentCreditPricingHash is the quoteHash a version 2 snapshot must carry.
func CurrentCreditPricingHash(snapshot json.RawMessage) (hash string, err error) {
	defer catchMalformed(&err)
	return currentHash(toValue(snapshot)), nil
}

// ReadCurrentOrderPricingSnapshot proves an order's current prices, following a version 2 snapshot through every edit row
// back to placement. nil without an error is an order from before snapshots.
func ReadCurrentOrderPricingSnapshot(raw json.RawMessage, c CurrentPricingContext) (out *CurrentOrderPricing, err error) {
	defer catchMalformed(&err)
	if err := isMode(c.Mode); err != nil {
		return nil, err
	}
	ctx := newObject("currency", c.Currency, "orderLines", list(), "mode", c.Mode, "creditEvidence", evidenceValue(c.Evidence), "pricingSources", sourcesValue(c.Sources))
	if c.OrderLines != nil {
		ctx.set("orderLines", toValue(c.OrderLines))
	}
	if c.Totals != nil {
		ctx.set("totals", toValue(c.Totals))
	}
	v := readPricingGraph(toValue(raw), ctx, nil)
	if v == nil {
		return nil, nil
	}
	return viewOf(v)
}

// BuildCurrentCreditPricingSnapshot prices an edited order that keeps part of a redeemed credit. Store the returned JSON.
func BuildCurrentCreditPricingSnapshot(in BuildCreditPricingInput) (snapshot json.RawMessage, err error) {
	defer catchMalformed(&err)
	input := newObject("origin", toValue(in.Origin), "ordinary", toValue(in.Ordinary), "couponCodes", textList(in.CouponCodes), "evidence", evidenceValue(&in.Evidence),
		"originalUnitIndexes", toValue(in.OriginalUnitIndexes), "ordinaryUnitFacts", toValue(in.OrdinaryUnitFacts), "unitIds", toValue(in.UnitIDs), "pricingSources", sourcesValue(in.Sources))
	lineage := in.Lineage
	if lineage.ConsumedUnitIDs == nil {
		lineage.ConsumedUnitIDs = []string{}
	}
	input.set("lineage", toValue(lineage))
	if in.Predecessor != nil {
		input.set("predecessor", clone(in.Predecessor.value))
	}
	if len(in.SourceCustody) > 0 {
		input.set("sourceCustody", toValue(in.SourceCustody))
	}
	return json.RawMessage(plainJSON(buildPricing(input, false, nil))), nil
}

// CurrentCreditFundingTargets caps what each unit may keep of the original credit. Run it before planning restorations.
func CurrentCreditFundingTargets(in FundingTargetsInput) (out []FundingTargetLine, err error) {
	defer catchMalformed(&err)
	options := newObject("sourceCustody", toValue(in.SourceCustody), "consumedUnitIds", textList(in.ConsumedUnitIDs))
	if in.ConsumedPositions != nil {
		options.set("consumedPositions", toValue(in.ConsumedPositions))
	}
	if in.LiveDetachedAllocation != nil {
		options.set("liveDetachedAllocation", toValue(in.LiveDetachedAllocation))
	}
	v := fundingTargets(toValue(in.Ordinary), toValue(in.OriginalUnitIndexes), in.Basis, toValue(in.OrdinaryUnitFacts), options)
	err = json.Unmarshal([]byte(plainJSON(v)), &out)
	return out, err
}

// CurrentShippingSourceFacts recovers the carrier prices an edited order's shipping rests on. order is needed for orders
// that never used a credit.
func CurrentShippingSourceFacts(predecessor *CurrentOrderPricing, evidence *CreditEvidence, sources []PricingSource, order *ShippingOrderContext) (out *ShippingSourceFacts, err error) {
	defer catchMalformed(&err)
	var context any = undefinedValue{}
	if order != nil {
		context = toValue(order)
	}
	v := sourceShipping(clone(predecessor.value).(*jsObject), evidenceValue(evidence), sourcesValue(sources).items, context)
	err = json.Unmarshal([]byte(plainJSON(v.value())), &out)
	return out, err
}

// RestoreCurrentPricing reads a CurrentOrderPricing back from its JSON.
func RestoreCurrentPricing(raw json.RawMessage) (out *CurrentOrderPricing, err error) {
	defer catchMalformed(&err)
	v, ok := toValue(raw).(*jsObject)
	if !ok {
		return nil, errMalformedPricing
	}
	return viewOf(v)
}

// CreditEconomicsDigest identifies what a version 2 snapshot says about money, without the ledger rows it was read with.
func CreditEconomicsDigest(snapshot json.RawMessage) (digest string, err error) {
	defer catchMalformed(&err)
	v := toValue(snapshot).(*jsObject)
	credit := v.get("credit").(*jsObject).omit("atPricingRestoreIds", "atPricingRestoreDigest")
	return sha(serial(v.omit("quoteHash").with("credit", credit))), nil
}
