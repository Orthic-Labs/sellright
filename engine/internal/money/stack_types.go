package money

import "encoding/json"

type SignedAdjustment struct {
	Amount      int64    `json:"amount"`
	Units       *[]int64 `json:"units,omitempty"`
	PromotionID string   `json:"promotionId,omitempty"`
	Kind        string   `json:"kind"` // item | order
}

type StackLine struct {
	Key              string              `json:"key"`
	Quantity         int64               `json:"quantity"`
	PlacedQuantity   int64               `json:"placedQuantity"`
	UnitListPrice    int64               `json:"unitListPrice"`
	PriceIncludesTax bool                `json:"priceIncludesTax"`
	TaxRateBps       int64               `json:"taxRateBps"`
	PriorAdjustments *[]SignedAdjustment `json:"priorAdjustments,omitempty"` // nil and empty hash differently
}

func (l StackLine) prior() []SignedAdjustment {
	if l.PriorAdjustments == nil {
		return nil
	}
	return *l.PriorAdjustments
}

type CreditBudget struct {
	AccountID      string `json:"accountId"`
	AvailableCents int64  `json:"availableCents"`
}

type ResolvedPromotion struct {
	ID           string          `json:"id"`
	Code         *string         `json:"code"`
	Kind         string          `json:"kind"`  // percentage | fixed | free_shipping | account_credit
	Scope        string          `json:"scope"` // order | line
	Value        float64         `json:"value"`
	Priority     int64           `json:"priority"`
	Sequence     int64           `json:"sequence"`
	FreeShipping bool            `json:"freeShipping"`
	Conditions   json.RawMessage `json:"conditions"`
	Credit       *CreditBudget   `json:"credit,omitempty"`
}

// SourceCharge is a surcharge imported with an exact net and gross; it is never recalculated.
type SourceCharge struct {
	SourceID     string `json:"sourceId"`
	SourceDigest string `json:"sourceDigest"`
	Net          int64  `json:"net"`
	Gross        int64  `json:"gross"`
}

type ShippingLine struct {
	SourceID string `json:"sourceId"`
	Net      int64  `json:"net"`
	Gross    int64  `json:"gross"`
}

type ShippingBasis struct {
	SourceID    string `json:"sourceId"`
	Amount      int64  `json:"amount"`
	IncludesTax bool   `json:"includesTax"`
	TaxRateBps  int64  `json:"taxRateBps"`
}

type ShippingCarrier struct {
	SourceID   string   `json:"sourceId"`
	MethodCode *string  `json:"methodCode"`
	LineKeys   []string `json:"lineKeys"`
}

type RetainedShipping struct {
	SourceDigest  string             `json:"sourceDigest"`
	Mode          string             `json:"mode"` // keep | revalidate-promotions | recalculate-keep-promotions
	Lines         []ShippingLine     `json:"lines"`
	RepricedBasis *[]ShippingBasis   `json:"repricedBasis,omitempty"`
	Carriers      *[]ShippingCarrier `json:"carriers,omitempty"`
}

type StackInput struct {
	Lines               []StackLine         `json:"lines"`
	Promotions          []ResolvedPromotion `json:"promotions"`
	CouponCodes         []string            `json:"couponCodes"`
	Phase               string              `json:"phase"` // AddingItems | ArrangingPayment | PaymentSettled
	Currency            string              `json:"currency"`
	PricesIncludeTax    bool                `json:"pricesIncludeTax"`
	Shipping            int64               `json:"shipping"`
	ShippingTaxRateBps  int64               `json:"shippingTaxRateBps"`
	ShippingIncludesTax bool                `json:"shippingIncludesTax"`
	CouponContext       StackCouponContext  `json:"couponContext"`
	PointsDiscount      int64               `json:"pointsDiscount"`
	Adjustments         *[]Adjustment       `json:"adjustments"`
	RetainedShipping    *RetainedShipping   `json:"retainedShipping"`
}

type StackCouponContext struct {
	ActiveVerifications []string     `json:"activeVerifications"`
	Items               []CouponItem `json:"items"`
}

type CouponStatus struct {
	Code            string  `json:"code"`
	PromotionID     *string `json:"promotionId"`
	Kind            string  `json:"kind,omitempty"`
	Applied         bool    `json:"applied"`
	AppliedAmount   *int64  `json:"appliedAmount,omitempty"`
	AvailableAmount *int64  `json:"availableAmount,omitempty"`
	RemainingAmount *int64  `json:"remainingAmount,omitempty"`
	Reason          string  `json:"reason,omitempty"`
}

type LineAllocation struct {
	LineKey                     string  `json:"lineKey"`
	Amount                      int64   `json:"amount"`
	Units                       []int64 `json:"units"`
	SourceAdjustmentAmount      int64   `json:"sourceAdjustmentAmount"`
	SourceUnits                 []int64 `json:"sourceUnits"`
	SourceDiscountAmount        int64   `json:"sourceDiscountAmount"`
	SourceDiscountAmountWithTax int64   `json:"sourceDiscountAmountWithTax"`
}

type NetGross struct {
	Net   int64 `json:"net"`
	Gross int64 `json:"gross"`
}

type AppliedPromotion struct {
	PromotionID        string           `json:"promotionId"`
	Kind               string           `json:"kind"`
	Basis              string           `json:"basis"` // net | gross
	Amount             int64            `json:"amount"`
	AmountWithTax      int64            `json:"amountWithTax"`
	LineAllocations    []LineAllocation `json:"lineAllocations"`
	RequestedAmount    int64            `json:"requestedAmount"`
	ShippingAdjustment *NetGross        `json:"shippingAdjustment,omitempty"`
}

type LineSnapshot struct {
	LineKey                  string `json:"lineKey"`
	Quantity                 int64  `json:"quantity"`
	ProratedUnitPriceWithTax int64  `json:"proratedUnitPriceWithTax"`
	LineNet                  int64  `json:"lineNet"`
	LineGross                int64  `json:"lineGross"`
	SourceAdjustmentTotal    int64  `json:"sourceAdjustmentTotal"`
	SourceAdjustmentDivisor  int64  `json:"sourceAdjustmentDivisor"`
}

type SelectedCredit struct {
	AccountID     string             `json:"accountId"`
	PromotionID   string             `json:"promotionId"`
	AppliedAmount int64              `json:"appliedAmount"`
	Allocation    map[string][]int64 `json:"allocation"`
}

const PricingProfile = "captured-default-v1"

type StackTotals struct {
	PricingProfile        string              `json:"pricingProfile"`
	Lines                 []LineTotals        `json:"lines"`
	Subtotal              int64               `json:"subtotal"`
	DiscountTotal         int64               `json:"discountTotal"`
	ShippingTotal         int64               `json:"shippingTotal"`
	TaxTotal              int64               `json:"taxTotal"`
	GrandTotal            int64               `json:"grandTotal"`
	PointsDiscount        int64               `json:"pointsDiscount"`
	AdjustmentTotal       *int64              `json:"adjustmentTotal,omitempty"`
	Coupons               []CouponStatus      `json:"coupons"`
	Applied               []AppliedPromotion  `json:"applied"`
	LineSnapshots         []LineSnapshot      `json:"lineSnapshots"`
	SelectedCredit        *SelectedCredit     `json:"selectedCredit"`
	QuoteHash             string              `json:"quoteHash"`
	ResolvedPromotions    []ResolvedPromotion `json:"resolvedPromotions"`
	RetainedShippingFinal *[]ShippingLine     `json:"retainedShippingFinal,omitempty"`
}

// StackError is a pricing outcome the shopper can act on, as opposed to invalid input.
type StackError struct{ Code, Message string }

func (e *StackError) Error() string { return e.Message }
