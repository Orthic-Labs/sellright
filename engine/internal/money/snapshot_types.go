package money

import (
	"encoding/json"
	"errors"
)

var (
	errUnknownMode     = errors.New("Invalid pricing snapshot: unknown mode")
	errUnusualSnapshot = errors.New("Invalid pricing snapshot: field type")
)

// MoneyTotals are the six amounts an order stores and a snapshot proves.
type MoneyTotals struct {
	Subtotal       int64 `json:"subtotal"`
	DiscountTotal  int64 `json:"discountTotal"`
	ShippingTotal  int64 `json:"shippingTotal"`
	TaxTotal       int64 `json:"taxTotal"`
	GrandTotal     int64 `json:"grandTotal"`
	PointsDiscount int64 `json:"pointsDiscount"`
}

type SnapshotShippingBasis struct {
	Amount      int64 `json:"amount"`
	TaxRateBps  int64 `json:"taxRateBps"`
	IncludesTax bool  `json:"includesTax"`
	Taxable     bool  `json:"taxable"`
}

type SnapshotLine struct {
	StackLine
	OrderLineID              string `json:"orderLineId"`
	ProratedUnitPriceWithTax int64  `json:"proratedUnitPriceWithTax"`
	LineNet                  int64  `json:"lineNet"`
	LineGross                int64  `json:"lineGross"`
}

// SnapshotAllocation keeps the source fields as pointers: snapshots written before they existed lack them.
type SnapshotAllocation struct {
	LineKey                     string  `json:"lineKey"`
	OrderLineID                 string  `json:"orderLineId"`
	Amount                      int64   `json:"amount"`
	Units                       []int64 `json:"units"`
	SourceAdjustmentAmount      *int64  `json:"sourceAdjustmentAmount,omitempty"`
	SourceUnits                 []int64 `json:"sourceUnits,omitempty"`
	SourceDiscountAmount        *int64  `json:"sourceDiscountAmount,omitempty"`
	SourceDiscountAmountWithTax *int64  `json:"sourceDiscountAmountWithTax,omitempty"`
}

type SnapshotPromotion struct {
	PromotionID        string               `json:"promotionId"`
	Kind               string               `json:"kind"`
	Basis              string               `json:"basis"`
	Scope              string               `json:"scope"`
	Priority           int64                `json:"priority"`
	Sequence           int64                `json:"sequence"`
	Amount             int64                `json:"amount"`
	AmountWithTax      int64                `json:"amountWithTax"`
	RequestedAmount    *int64               `json:"requestedAmount,omitempty"`
	ShippingAdjustment *NetGross            `json:"shippingAdjustment,omitempty"`
	LineAllocations    []SnapshotAllocation `json:"lineAllocations"`
}

// OrderPricingSnapshot is a proven version 1 snapshot. The fields are a reading view: store JSON, never a re-encoding of
// the fields, because the stored value can carry fields this struct does not name and the hash covers most of them.
type OrderPricingSnapshot struct {
	Version               int                   `json:"version"`
	PricingProfile        string                `json:"pricingProfile"`
	Currency              string                `json:"currency"`
	PricesIncludeTax      bool                  `json:"pricesIncludeTax"`
	CouponCodes           []string              `json:"couponCodes"`
	QuoteHash             string                `json:"quoteHash"`
	RetainedShipping      *RetainedShipping     `json:"retainedShipping,omitempty"`
	RetainedShippingFinal *[]ShippingLine       `json:"retainedShippingFinal,omitempty"`
	ShippingBasis         SnapshotShippingBasis `json:"shippingBasis"`
	PointsDiscount        int64                 `json:"pointsDiscount"`
	Adjustments           []Adjustment          `json:"adjustments"`
	Totals                MoneyTotals           `json:"totals"`
	Lines                 []SnapshotLine        `json:"lines"`
	Applied               []SnapshotPromotion   `json:"applied"`
	SelectedCredit        *SelectedCredit       `json:"selectedCredit"`

	JSON  json.RawMessage `json:"-"`
	value *jsObject
}

// LineQuantity is an order line as the database holds it now.
type LineQuantity struct {
	ID       string `json:"id"`
	Quantity int64  `json:"quantity"`
}

const (
	// ModeSettlement demands the purchased quantities; ModeRefund also accepts lines reduced since.
	ModeSettlement = "settlement"
	ModeRefund     = "refund"
)

type SnapshotContext struct {
	Currency   string
	OrderLines []LineQuantity
	Mode       string
	Totals     *MoneyTotals // nil: the order's stored totals are not compared
}
