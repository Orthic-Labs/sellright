package orderedit

import (
	"cmp"
	"encoding/json"
	"slices"

	"golang.org/x/text/collate"
	"golang.org/x/text/language"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/money"
	"github.com/Orthic-Labs/sellright/engine/internal/shipping"
)

// ownTax is the tax a shipping method states for itself, over the store's.
type ownTax struct {
	TaxRate      *int64 `json:"taxRate"`
	TaxInclusive *bool  `json:"taxInclusive"`
}

func taxOf(calculator json.RawMessage) (t ownTax) {
	_ = json.Unmarshal(calculator, &t)
	return t
}

func or[T any](p *T, fallback T) T {
	if p != nil {
		return *p
	}
	return fallback
}

// carrierInput is what the shipping of an edited order is priced from, one carrier at a time: an imported order can have
// several, each carrying some of the lines.
type carrierInput struct {
	digest       string
	source       *money.ShippingSourceFacts
	final        []money.ShippingLine
	lines        []*workingLine
	methods      []shipping.Method
	selected     *string // a method the admin chose
	custom       *int64  // an amount the admin set
	remove       bool
	options      PricingOptions
	context      shipping.Context
	taxRateBps   int64
	taxInclusive bool
}

const currentShipping = "current-shipping"

func roundedPair(amount float64, inclusive bool, rateBps int64) (net, gross int64) {
	factor := 1 + float64(rateBps)/10000
	if inclusive {
		return int64(jsnum.Round(amount / factor)), int64(jsnum.Round(amount))
	}
	return int64(jsnum.Round(amount)), int64(jsnum.Round(float64(amount * factor)))
}

// priceCarriers recalculates list price and tax only. What the source's own promotions took off a carrier stays on its
// original basis unless promotions are validated again.
func priceCarriers(in carrierInput) (*money.RetainedShipping, error) {
	replaced := in.remove || in.custom != nil
	recalculate := in.options.Shipping || in.selected != nil || replaced
	carriers := []money.ShippingCarrier{}
	for _, c := range in.source.Carriers {
		c.LineKeys = append([]string{}, c.LineKeys...)
		carriers = append(carriers, c)
	}
	if in.selected != nil || replaced {
		all := money.ShippingCarrier{SourceID: currentShipping, MethodCode: in.selected, LineKeys: []string{}}
		if len(carriers) > 0 {
			all.SourceID = carriers[0].SourceID
		}
		for _, l := range in.lines {
			all.LineKeys = append(all.LineKeys, l.Key)
		}
		carriers = []money.ShippingCarrier{all}
		if in.remove {
			carriers = []money.ShippingCarrier{}
		}
	}
	basis := append([]money.ShippingBasis{}, in.source.Basis...)
	if replaced {
		basis = []money.ShippingBasis{}
		if in.custom != nil {
			basis = append(basis, money.ShippingBasis{SourceID: carriers[0].SourceID, Amount: *in.custom, IncludesTax: in.taxInclusive, TaxRateBps: in.taxRateBps})
		}
	} else if recalculate {
		basis = []money.ShippingBasis{}
		kept := []money.ShippingCarrier{}
		for _, c := range carriers {
			if !slices.ContainsFunc(in.lines, func(l *workingLine) bool { return l.Quantity > 0 && slices.Contains(c.LineKeys, l.Key) }) {
				continue
			}
			m, rate, err := in.method(c.MethodCode)
			if err != nil {
				return nil, err
			}
			if m == nil {
				continue
			}
			tax := taxOf(m.Calculator)
			basis = append(basis, money.ShippingBasis{SourceID: c.SourceID, Amount: rate, IncludesTax: or(tax.TaxInclusive, in.taxInclusive), TaxRateBps: or(tax.TaxRate, in.taxRateBps)})
			c.MethodCode = &m.Code
			kept = append(kept, c)
		}
		carriers = kept
	}
	out := &money.RetainedShipping{SourceDigest: in.digest, Mode: "keep", Lines: []money.ShippingLine{}, Carriers: &carriers}
	switch {
	case recalculate && !in.options.Promotions:
		out.Mode = "recalculate-keep-promotions"
	case in.options.Promotions:
		out.Mode = "revalidate-promotions"
	}
	if recalculate {
		out.RepricedBasis = &basis
	}
	if out.Mode == "keep" {
		out.Lines = append(out.Lines, in.final...)
		return out, nil
	}
	for _, b := range basis {
		amount := b.Amount
		if out.Mode == "recalculate-keep-promotions" {
			amount += in.source.Adjustments[b.SourceID]
		}
		l := money.ShippingLine{SourceID: b.SourceID}
		l.Net, l.Gross = roundedPair(float64(amount), b.IncludesTax, b.TaxRateBps)
		out.Lines = append(out.Lines, l)
	}
	return out, nil
}

// method is the carrier's own method while the edited order still qualifies for it, else the cheapest other one it
// qualifies for.
func (in *carrierInput) method(code *string) (*shipping.Method, int64, error) {
	type offer struct {
		m    *shipping.Method
		rate int64
	}
	var offers []offer
	for i := range in.methods {
		m := &in.methods[i]
		ok, err := shipping.Eligible(m.Calculator, in.context)
		if err != nil {
			return nil, 0, err
		}
		if !ok {
			continue
		}
		rate, err := shipping.Rate(m.Calculator)
		if err != nil {
			return nil, 0, err
		}
		if code != nil && m.Code == *code {
			return m, rate, nil
		}
		offers = append(offers, offer{m, rate})
	}
	if len(offers) == 0 {
		return nil, 0, nil
	}
	names := collate.New(language.English)
	slices.SortStableFunc(offers, func(a, b offer) int {
		return cmp.Or(cmp.Compare(a.rate, b.rate), names.CompareString(a.m.Code, b.m.Code), cmp.Compare(a.m.ID, b.m.ID))
	})
	return offers[0].m, offers[0].rate, nil
}

func roundLine(unit float64, quantity int64) int64 {
	return int64(jsnum.Round(float64(unit * float64(quantity))))
}
