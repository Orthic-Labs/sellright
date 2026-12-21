package cart

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"golang.org/x/text/cases"
	"golang.org/x/text/collate"
	"golang.org/x/text/language"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/money"
	"github.com/Orthic-Labs/sellright/engine/internal/shipping"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// QuotedMethod is a method offered to a cart. Price is Rate plus tax where shipping is taxed on top.
type QuotedMethod struct {
	Code  string `json:"code"`
	Name  string `json:"name"`
	Rate  int64  `json:"rate"`
	Price int64  `json:"price"`
}

// ShippingQuote is the methods a cart can use to one country.
type ShippingQuote struct {
	Methods []QuotedMethod
	// FreeShipping is the nearest free tier; nil when shipping is free already or no tier can be reached.
	FreeShipping *shipping.FreeTier

	quoted bool // false: nothing could be quoted
}

// MarshalJSON keeps the other engine's key order, which differs between a real quote and an empty one.
func (q ShippingQuote) MarshalJSON() ([]byte, error) {
	if q.quoted {
		return jsonx.Marshal(struct {
			FreeShipping *shipping.FreeTier `json:"freeShipping"`
			Methods      []QuotedMethod     `json:"methods"`
		}{q.FreeShipping, q.Methods})
	}
	return jsonx.Marshal(struct {
		Methods      []QuotedMethod     `json:"methods"`
		FreeShipping *shipping.FreeTier `json:"freeShipping"`
	}{q.Methods, q.FreeShipping})
}

// QuoteShipping is the one shipping quote: the shipping-methods route and the cart read share it. The items are priced
// as at checkout first, because eligibility and the free tier depend on discounts and tax. An unavailable item has no
// quote.
func (s *Service) QuoteShipping(ctx context.Context, tx *tenancy.Tx, st *Store, items []Item, country string, codes []string, token string) (*ShippingQuote, error) {
	options := PriceOptions{ShipCountry: country, CouponCodes: codes, Intent: Checkout, Token: token}
	quote, err := s.PriceCart(ctx, tx, st, items, options)
	if err != nil {
		return nil, err
	}
	out := &ShippingQuote{Methods: []QuotedMethod{}}
	if len(quote.Unavailable) > 0 {
		return out, nil
	}
	out.quoted = true
	methods, err := shipping.EnabledMethods(ctx, tx)
	if err != nil {
		return nil, err
	}
	about := shipping.Context{Country: country, Subtotal: quote.Subtotal, DiscountedSubtotalWithTax: &quote.GrandTotal}
	calculators := make([]json.RawMessage, len(methods))
	for i, m := range methods {
		calculators[i] = m.Calculator
	}
	if out.FreeShipping, err = shipping.FreeShippingThreshold(calculators, about); err != nil {
		return nil, err
	}
	zones, err := taxZones(ctx, tx)
	if err != nil {
		return nil, err
	}
	taxRate := money.ResolveTaxRate(zones, country, int64(st.TaxRate))
	waived, err := s.waived(ctx, tx, st, items, options)
	if err != nil {
		return nil, err
	}
	if waived {
		out.FreeShipping = nil
	}
	for _, m := range methods {
		ok, err := shipping.Eligible(m.Calculator, about)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		q := QuotedMethod{Code: m.Code, Name: m.Name}
		if !waived {
			if q.Rate, err = shipping.Rate(m.Calculator); err != nil {
				return nil, err
			}
			if q.Price, err = ShippingPrice(st, m.Calculator, taxRate); err != nil {
				return nil, err
			}
		}
		out.Methods = append(out.Methods, q)
	}
	return out, nil
}

// waived is true when a promotion makes shipping free for these items. The pricing stack decides, on one cent of
// shipping; it is asked only when the store has such a promotion that this request can reach.
func (s *Service) waived(ctx context.Context, tx *tenancy.Tx, st *Store, items []Item, o PriceOptions) (bool, error) {
	codes, err := money.CanonicalCouponCodes(o.CouponCodes)
	if err != nil {
		return false, err
	}
	for i, c := range codes {
		codes[i] = jsnum.Lower(c)
	}
	var candidate bool
	err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM promotion WHERE store_id = $1 AND enabled = true AND (free_shipping = true OR type = 'free_shipping')
		AND (code IS NULL OR lower(code) = ANY($2::text[])))`, tx.StoreID(), codes).Scan(&candidate)
	if err != nil || !candidate {
		return false, err
	}
	o.Shipping = 1
	probe, err := s.PriceCart(ctx, tx, st, items, o)
	return err == nil && probe.ShippingTotal == 0, err
}

// ShippingPrice is what a method costs the shopper at the destination's tax rate.
func ShippingPrice(st *Store, calculator json.RawMessage, taxRate int64) (int64, error) {
	rate, err := shipping.Rate(calculator)
	if err != nil {
		return 0, err
	}
	tax, err := methodTax(calculator)
	if err != nil {
		return 0, err
	}
	return money.CalculateOrderTotals(money.TotalsInput{Shipping: rate, TaxRate: taxRate, TaxInclusive: st.TaxInclusive, ShippingTaxable: st.ShippingTaxable,
		ShippingTaxRate: tax.rate, ShippingTaxInclusive: tax.inclusive}).GrandTotal, nil
}

// SelectMethod is the method a quoted cart is priced with: the requested one while it is offered, else the cheapest, the
// first of equals. "" when nothing is offered.
func SelectMethod(methods []QuotedMethod, requested string) string {
	if len(methods) == 0 {
		return ""
	}
	best := methods[0]
	for _, m := range methods {
		if requested != "" && m.Code == requested {
			return requested
		}
		if m.Rate < best.Rate {
			best = m
		}
	}
	return best.Code
}

// upper is String.prototype.toUpperCase.
func upper(s string) string {
	for i := range len(s) {
		if s[i] >= 0x80 {
			return cases.Upper(language.Und).String(s)
		}
	}
	return strings.ToUpper(s)
}

type expressMethod struct {
	Code string `json:"code"`
	Name string `json:"name"`
	Rate int64  `json:"rate"`
}

// byPrice orders by rate, then by code as localeCompare does.
func byPrice(methods []expressMethod) {
	c := collate.New(language.English) // not safe for concurrent use, so one per call
	slices.SortStableFunc(methods, func(a, b expressMethod) int {
		switch {
		case a.Rate < b.Rate:
			return -1
		case a.Rate > b.Rate:
			return 1
		}
		return c.CompareString(a.Code, b.Code)
	})
}
