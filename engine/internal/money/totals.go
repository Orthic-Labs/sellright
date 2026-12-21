package money

import (
	"cmp"
	"math"
	"slices"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

type CartLine struct {
	UnitPrice int64 `json:"unitPrice"`
	Quantity  int64 `json:"quantity"`
}

type Promotion struct {
	Type         string  `json:"type"` // percentage | fixed | free_shipping
	Value        float64 `json:"value"`
	FreeShipping bool    `json:"freeShipping,omitempty"`
}

type Adjustment struct {
	Label           *string       `json:"label,omitempty"`
	Amount          int64         `json:"amount"`
	Taxable         *bool         `json:"taxable,omitempty"`
	SourceSurcharge *SourceCharge `json:"sourceSurcharge,omitempty"`
}

func (a Adjustment) taxable() bool { return a.Taxable != nil && *a.Taxable }

type TotalsInput struct {
	Lines                []CartLine    `json:"lines"`
	Shipping             int64         `json:"shipping"`
	TaxRate              int64         `json:"taxRate"`
	ShippingTaxable      bool          `json:"shippingTaxable"`
	ShippingTaxRate      *int64        `json:"shippingTaxRate"`
	ShippingTaxInclusive *bool         `json:"shippingTaxInclusive"`
	TaxInclusive         bool          `json:"taxInclusive"`
	Promotion            *Promotion    `json:"promotion"`
	PointsDiscount       int64         `json:"pointsDiscount"`
	Adjustments          *[]Adjustment `json:"adjustments"` // nil: none passed, and no adjustmentTotal in the result
}

type LineTotals struct {
	UnitPrice    int64 `json:"unitPrice"`
	Quantity     int64 `json:"quantity"`
	LineSubtotal int64 `json:"lineSubtotal"`
	LineDiscount int64 `json:"lineDiscount"`
	LineTotal    int64 `json:"lineTotal"`
}

type OrderTotals struct {
	Lines           []LineTotals `json:"lines"`
	Subtotal        int64        `json:"subtotal"`
	DiscountTotal   int64        `json:"discountTotal"`
	ShippingTotal   int64        `json:"shippingTotal"`
	TaxTotal        int64        `json:"taxTotal"`
	GrandTotal      int64        `json:"grandTotal"`
	PointsDiscount  int64        `json:"pointsDiscount"`
	AdjustmentTotal *int64       `json:"adjustmentTotal,omitempty"`
}

// largestRemainder splits target across weights in proportion; leftover cents go to the largest fractions, earlier line
// first on a tie.
func largestRemainder(target int64, weights []int64) []int64 {
	out := make([]int64, len(weights))
	var total int64
	for _, w := range weights {
		total += w
	}
	if target <= 0 || total <= 0 {
		return out
	}
	type part struct {
		i    int
		frac float64
	}
	parts := make([]part, len(weights))
	left := target
	for i, w := range weights {
		raw := float64(float64(w) / float64(total) * float64(target))
		f := math.Floor(raw)
		out[i], parts[i] = int64(f), part{i, raw - f}
		left -= int64(f)
	}
	slices.SortStableFunc(parts, func(a, b part) int { return cmp.Compare(b.frac, a.frac) })
	for _, p := range parts {
		if left <= 0 {
			break
		}
		out[p.i]++
		left--
	}
	return out
}

func extractTax(base, rate int64) int64 {
	return base - int64(jsnum.Round(float64(base*10000)/float64(10000+rate)))
}
func addTax(base, rate int64) int64 { return int64(jsnum.Round(float64(base*rate) / 10000)) }

// CalculateOrderTotals is the single-promotion path. Its percentage rounding deliberately differs from the promotion
// stack: 50% of 101 is 51 here and 50 there.
func CalculateOrderTotals(in TotalsInput) OrderTotals {
	n := len(in.Lines)
	subtotals := make([]int64, n)
	var subtotal int64
	for i, l := range in.Lines {
		subtotals[i] = l.UnitPrice * l.Quantity
		subtotal += subtotals[i]
	}
	discount := make([]int64, n)
	freeShipping := false
	if p := in.Promotion; p != nil {
		freeShipping = p.Type == "free_shipping" || p.FreeShipping
		switch p.Type {
		case "percentage":
			if pct := min(100, max(0, p.Value)); pct > 0 {
				for i, s := range subtotals {
					discount[i] = int64(jsnum.Round(float64(float64(s)*pct) / 100))
				}
			}
		case "fixed":
			discount = largestRemainder(int64(min(p.Value, float64(subtotal))), subtotals)
		}
	}
	after := make([]int64, n)
	var remaining int64
	for i := range after {
		after[i] = subtotals[i] - discount[i]
		remaining += after[i]
	}
	points := min(max(0, in.PointsDiscount), max(0, remaining))
	for i, s := range largestRemainder(points, after) {
		discount[i] += s
	}
	out := OrderTotals{Lines: make([]LineTotals, n), Subtotal: subtotal, PointsDiscount: points}
	for i, l := range in.Lines {
		out.Lines[i] = LineTotals{l.UnitPrice, l.Quantity, subtotals[i], discount[i], subtotals[i] - discount[i]}
		out.DiscountTotal += discount[i]
	}
	goods := subtotal - out.DiscountTotal
	if !freeShipping {
		out.ShippingTotal = in.Shipping
	}
	var adjustments, taxableAdjustments int64
	if in.Adjustments != nil {
		for _, a := range *in.Adjustments {
			adjustments += a.Amount
			if a.taxable() {
				taxableAdjustments += a.Amount
			}
		}
		out.AdjustmentTotal = &adjustments
	}
	tax := func(base, rate int64, inclusive bool) int64 {
		switch {
		case rate <= 0:
			return 0
		case inclusive:
			return extractTax(base, rate)
		default:
			return addTax(base, rate)
		}
	}
	itemBase := goods + taxableAdjustments
	grand := goods + out.ShippingTotal + adjustments
	if in.ShippingTaxRate == nil {
		base := itemBase
		if in.ShippingTaxable {
			base += out.ShippingTotal
		}
		out.TaxTotal = tax(base, in.TaxRate, in.TaxInclusive)
		if !in.TaxInclusive {
			grand += out.TaxTotal
		}
	} else {
		shippingInclusive := in.TaxInclusive
		if in.ShippingTaxInclusive != nil {
			shippingInclusive = *in.ShippingTaxInclusive
		}
		itemTax := tax(itemBase, in.TaxRate, in.TaxInclusive)
		shippingTax := tax(out.ShippingTotal, *in.ShippingTaxRate, shippingInclusive)
		out.TaxTotal = itemTax + shippingTax
		if !in.TaxInclusive {
			grand += itemTax
		}
		if !shippingInclusive {
			grand += shippingTax
		}
	}
	out.GrandTotal = max(0, grand)
	return out
}
