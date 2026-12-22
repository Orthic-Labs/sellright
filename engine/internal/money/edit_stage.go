package money

import (
	"encoding/json"
	"errors"
	"slices"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

// A prepared order edit: everything it will change, frozen under one digest until its refund or payment settles. Both
// engines read and write this row, so an edit prepared by one can be activated by the other.

const (
	EditPrepared       = "prepared"
	EditAwaitingRefund = "awaiting_refund"
	EditAwaitingTender = "awaiting_tender"
	EditReady          = "ready"
	EditActivated      = "activated"
	EditFailed         = "failed"
)

func staged(ok bool, message string) {
	if !ok {
		throw("Invalid order edit stage: %s", message)
	}
}

type EditRequirement struct {
	Type           string `json:"type"`
	Currency       string `json:"currency"`
	RequiredTender int64  `json:"requiredTender"`
	RequiredRefund int64  `json:"requiredRefund"`
}

type EditStockDelta struct {
	VariantID string `json:"variantId"`
	Quantity  int64  `json:"quantity"`
}

type EditStockReceipt struct {
	Key            string           `json:"key"`
	PositiveDeltas []EditStockDelta `json:"positiveDeltas"`
}

type EditProposal struct {
	Version                  int               `json:"version"`
	EditID                   string            `json:"editId"`
	OrderID                  string            `json:"orderId"`
	RequestFingerprint       string            `json:"requestFingerprint"`
	PreviewAcceptanceHash    string            `json:"previewAcceptanceHash"`
	BeforeFingerprint        string            `json:"beforeFingerprint"`
	BeforeLedgerPrefixDigest string            `json:"beforeLedgerPrefixDigest"`
	PricingSnapshot          json.RawMessage   `json:"pricingSnapshot"`
	LineIDs                  map[string]string `json:"lineIds"`
	Lines                    json.RawMessage   `json:"lines"`
	CouponCodes              []string          `json:"couponCodes"`
	AppliedPromotionIDs      []string          `json:"appliedPromotionIds"`
	FundingPlan              json.RawMessage   `json:"fundingPlan"`
	RequestDigest            string            `json:"requestDigest"`
	PostingKeys              []string          `json:"postingKeys"`
	Requirement              EditRequirement   `json:"settlementRequirement"`
	Stock                    EditStockReceipt  `json:"stockReservationReceipt"`
	Activation               json.RawMessage   `json:"activation"`
	ProposalDigest           string            `json:"proposalDigest,omitempty"`
	// JSON is the value as stored; the digest covers members this struct does not name.
	JSON json.RawMessage `json:"-"`
}

func uniqueText(v any, each func(string) bool) bool {
	a, ok := v.(*jsArray)
	return ok && distinct(a.items) == len(a.items) && all(a.items, func(x any) bool { s, isText := x.(string); return isText && each(s) })
}

func textUUID(v any) bool { s, ok := v.(string); return ok && uuidShape.MatchString(s) }

// BuildEditProposal freezes a prepared edit. Version and ProposalDigest are filled in.
func BuildEditProposal(p EditProposal) (out *EditProposal, err error) {
	defer catchMalformed(&err)
	p.Version, p.ProposalDigest = 1, ""
	v := toValue(p).(*jsObject)
	v.set("proposalDigest", sha(serial(v)))
	return readProposal(v)
}

func ReadEditProposal(raw json.RawMessage) (out *EditProposal, err error) {
	defer catchMalformed(&err)
	return readProposal(toValue(raw))
}

func readProposal(v any) (*EditProposal, error) {
	raw, ok := v.(*jsObject)
	staged(ok && raw.get("version") == 1.0 && isUUID(raw.get("editId")) && isUUID(raw.get("orderId")), "version/order/edit identity")
	for _, key := range []string{"requestFingerprint", "previewAcceptanceHash", "beforeFingerprint", "beforeLedgerPrefixDigest", "requestDigest", "proposalDigest"} {
		staged(digestShape.MatchString(text(raw.get(key))), key)
	}
	ids, isMap := raw.get("lineIds").(*jsObject)
	lines, isList := raw.get("lines").(*jsArray)
	var native []any
	if isMap {
		for _, k := range ids.keys() {
			native = append(native, ids.get(k))
		}
	}
	staged(isMap && isList && all(native, textUUID) && distinct(native) == len(native) && len(lines.items) == len(native), "line closure")
	codes, ok := raw.get("couponCodes").(*jsArray)
	lower := list()
	ok = ok && all(codes.items, func(c any) bool {
		s, isText := c.(string)
		lower.items = append(lower.items, jsnum.Lower(s))
		return isText && s != "" && jsnum.Len(s) <= 255
	})
	staged(ok && distinct(lower.items) == len(codes.items), "complete canonical coupon membership")
	some := func(s string) bool { return s != "" }
	staged(uniqueText(raw.get("appliedPromotionIds"), some), "applied promotion set")
	staged(uniqueText(raw.get("postingKeys"), some), "posting receipt")
	req := raw.get("settlementRequirement")
	amount := func(k string) bool { return isSafeInteger(get(req, k)) && number(get(req, k)) >= 0 }
	staged(isObject(req) && isString(get(req, "type")) && currencyShape.MatchString(text(get(req, "currency"))) && amount("requiredTender") && amount("requiredRefund") &&
		!(number(get(req, "requiredTender")) > 0 && number(get(req, "requiredRefund")) > 0), "immutable settlement requirement")
	stock := raw.get("stockReservationReceipt")
	deltas, ok := maybe(stock, "positiveDeltas").(*jsArray)
	staged(ok && get(stock, "key") == "order-edit:"+text(raw.get("editId"))+":stock", "stock reservation receipt")
	variants := map[any]bool{}
	for _, d := range deltas.items {
		staged(isObject(d) && textUUID(get(d, "variantId")) && !variants[get(d, "variantId")] && isSafeInteger(get(d, "quantity")) && number(get(d, "quantity")) > 0, "stock reservation delta")
		variants[get(d, "variantId")] = true
	}
	staged(!isNullish(raw.get("pricingSnapshot")) && !isNullish(raw.get("fundingPlan")) && !isNullish(raw.get("activation")), "complete proposal economics")
	staged(raw.get("proposalDigest") == sha(serial(raw.omit("proposalDigest"))), "proposal digest")
	p := &EditProposal{JSON: json.RawMessage(plainJSON(raw))}
	return p, json.Unmarshal(p.JSON, p)
}

// EditAmendment replaces an edit's refund by leaving the customer a credit. The proposal it amends stays as accepted.
type EditAmendment struct {
	Version                   int             `json:"version"`
	ID                        string          `json:"id"`
	Kind                      string          `json:"kind"`
	BaseProposalDigest        string          `json:"baseProposalDigest"`
	PreviousRequirementDigest string          `json:"previousRequirementDigest"`
	FailedRefundID            *string         `json:"failedRefundId"`
	FailedAttemptID           *string         `json:"failedAttemptId"`
	Requirement               EditRequirement `json:"requirement"`
	Digest                    string          `json:"digest,omitempty"`
}

func BuildEditAmendment(p *EditProposal, failedRefundID, failedAttemptID *string) EditAmendment {
	digest := func(v any) string { return sha(serial(toValue(v))) }
	a := EditAmendment{Version: 1, Kind: "leave_credit", BaseProposalDigest: p.ProposalDigest, PreviousRequirementDigest: digest(p.Requirement),
		FailedRefundID: failedRefundID, FailedAttemptID: failedAttemptID, Requirement: EditRequirement{Type: "leave_credit", Currency: p.Requirement.Currency},
		ID: digest(map[string]any{"editId": p.EditID, "action": "credit", "failedRefundId": failedRefundID, "failedAttemptId": failedAttemptID})}
	a.Digest = digest(a)
	return a
}

// EffectiveEditRequirement is what must settle before the edit activates. amendment is the stored one or nil.
func EffectiveEditRequirement(p *EditProposal, amendment json.RawMessage) (req EditRequirement, digest *string, err error) {
	defer catchMalformed(&err)
	raw := toValue(amendment)
	if isNullish(raw) {
		return p.Requirement, nil, nil
	}
	staged(p.Requirement.Type == "refund_now" && p.Requirement.RequiredRefund > 0, "amendment source requirement")
	staged(isObject(raw), "settlement amendment")
	link := func(key string) *string {
		v := get(raw, key)
		staged(v == nil || textUUID(v), "settlement amendment digest")
		if v == nil {
			return nil
		}
		s := v.(string)
		return &s
	}
	want := BuildEditAmendment(p, link("failedRefundId"), link("failedAttemptId"))
	staged(sha(serial(toValue(want))) == sha(serial(raw)), "settlement amendment digest")
	return want.Requirement, &want.Digest, nil
}

type EditReceipt struct {
	ProposalDigest        string   `json:"proposalDigest"`
	RequestDigest         string   `json:"requestDigest"`
	PostingKeys           []string `json:"postingKeys"`
	ActivatedAt           string   `json:"activatedAt"`
	AmendmentDigest       *string  `json:"amendmentDigest,omitempty"`
	ActivatedSnapshotHash string   `json:"activatedSnapshotHash,omitempty"`
}

// EditStageSettlement is how far a prepared edit has come.
type EditStageSettlement struct {
	Phase            string       `json:"phase"`
	Type             string       `json:"type"`
	Status           string       `json:"status"`
	RefundID         *string      `json:"refundId,omitempty"`
	PaymentAttemptID *string      `json:"paymentAttemptId,omitempty"`
	AmendmentDigest  *string      `json:"amendmentDigest,omitempty"`
	Receipt          *EditReceipt `json:"activationReceipt,omitempty"`
}

// EditMoneyLink is the refund or payment attempt a prepared edit waits for.
type EditMoneyLink struct {
	ID, State, OrderID, Currency string
	Amount                       int64
}

type EditActivationFacts struct {
	Settlement                      EditStageSettlement
	Amendment                       json.RawMessage
	BeforeFingerprint, LedgerPrefix string
	Refund, Tender                  *EditMoneyLink
}

func sameText(a, b *string) bool { return a == b || a != nil && b != nil && *a == *b }

// CheckEditActivation proves that a prepared edit may take effect now: the order is still as it was, and exactly the
// accepted money moved. replay is an edit that already did.
func CheckEditActivation(p *EditProposal, in EditActivationFacts) (replay bool, err error) {
	defer catchMalformed(&err)
	s := in.Settlement
	req, amendment, err := EffectiveEditRequirement(p, in.Amendment)
	if err != nil {
		return false, err
	}
	staged(sameText(s.AmendmentDigest, amendment), "settlement amendment binding")
	if s.Phase == EditActivated {
		r := s.Receipt
		staged(r != nil && r.ProposalDigest == p.ProposalDigest && r.RequestDigest == p.RequestDigest && slices.Equal(r.PostingKeys, p.PostingKeys) && sameText(r.AmendmentDigest, amendment),
			"activation replay receipt")
		return true, nil
	}
	staged(in.BeforeFingerprint == p.BeforeFingerprint && in.LedgerPrefix == p.BeforeLedgerPrefixDigest, "before economics/ledger prefix changed")
	staged(s.Phase != EditFailed && s.Phase != EditPrepared, "settlement is not ready")
	staged(s.Type == req.Type, "settlement type differs from accepted proposal")
	settled := func(link *EditMoneyLink, id *string, amount int64) bool {
		return id != nil && *id != "" && link != nil && link.ID == *id && link.State == "Settled" && link.OrderID == p.OrderID && link.Currency == req.Currency && link.Amount == amount
	}
	if req.RequiredRefund > 0 {
		staged(settled(in.Refund, s.RefundID, req.RequiredRefund), "linked refund is not settled")
	}
	if req.RequiredTender > 0 {
		staged(settled(in.Tender, s.PaymentAttemptID, req.RequiredTender), "linked tender is not settled")
	}
	return false, nil
}

// RetainedUnitPositions picks which units of a line survive an edit. Units a return consumed keep their exact place;
// shipped units count from the front.
func RetainedUnitPositions(current, quantity, locked int64, consumed []int64) (out []int64, err error) {
	keep := map[int64]bool{}
	for _, p := range consumed {
		if p < 0 || p >= current {
			return nil, errors.New("Invalid order edit stage: consumed unit custody")
		}
		keep[p] = true
	}
	if locked > current || quantity < locked {
		return nil, errors.New("Invalid order edit stage: unit quantity/locked capacity")
	}
	if len(keep) != len(consumed) || int64(len(keep)) > locked {
		return nil, errors.New("Invalid order edit stage: consumed unit custody")
	}
	for _, upTo := range []int64{locked, quantity} {
		for p := int64(0); p < current && int64(len(keep)) < upTo; p++ {
			keep[p] = true
		}
	}
	for p := range keep {
		out = append(out, p)
	}
	slices.Sort(out)
	return out, nil
}
