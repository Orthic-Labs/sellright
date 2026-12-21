// Package shipping interprets the calculator a store saves with each shipping method. It is the only source of a shipping
// price: a shopper never names one.
package shipping

import (
	"encoding/json"
	"errors"
	"math"
	"slices"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

// Context is the cart a method is judged against. A nil DiscountedSubtotalWithTax makes a method that uses that basis
// ineligible.
type Context struct {
	Country                   string // ISO 3166-1 alpha-2 in any case; empty when unknown
	Subtotal                  int64  // before discounts
	DiscountedSubtotalWithTax *int64
}

// ErrMalformed is a calculator whose fields have unusable types. Admin validation prevents it for new methods.
var ErrMalformed = errors.New("malformed shipping calculator")

type calculator map[string]any

// read treats null or another non-object as an empty calculator: free and always eligible. Unreadable JSON is an error,
// so it can never pass for one.
func read(raw json.RawMessage) (calculator, error) {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return nil, ErrMalformed
	}
	if list, ok := v.([]any); ok {
		return calculator{"flat": list}, nil // offered, but without a usable rate, as in the TypeScript engine
	}
	c, _ := v.(map[string]any)
	return c, nil
}

// amount is a numeric field after JavaScript's conversion, which the TypeScript comparisons apply. set is false when the
// field is absent or null; NaN compares false with everything.
func (c calculator) amount(key string) (v float64, set bool) {
	switch x := c[key].(type) {
	case nil:
		return 0, false
	case float64:
		return x, true
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	case string:
		if n, ok := jsnum.Number(x); ok {
			return n, true
		}
	}
	return math.NaN(), true
}

func (c calculator) flag(key string) bool {
	switch x := c[key].(type) {
	case nil:
		return false
	case bool:
		return x
	case float64:
		return x != 0
	case string:
		return x != ""
	}
	return true
}

func (c calculator) basis(ctx Context) (int64, bool) {
	if c["subtotalBasis"] != "discounted_with_tax" {
		return ctx.Subtotal, true
	}
	if ctx.DiscountedSubtotalWithTax == nil {
		return 0, false
	}
	return *ctx.DiscountedSubtotalWithTax, true
}

func countryCode(s string) string {
	s = jsnum.Trim(s)
	for i := range len(s) {
		if s[i] >= 0x80 {
			return cases.Upper(language.Und).String(s)
		}
	}
	b := []byte(s)
	for i, c := range b {
		if c >= 'a' && c <= 'z' {
			b[i] = c - 'a' + 'A'
		}
	}
	return string(b)
}

func (c calculator) eligible(ctx Context) (bool, error) {
	subtotal, known := c.basis(ctx)
	country := countryCode(ctx.Country)
	if !known || subtotal < 0 || subtotal > jsnum.MaxSafeInteger || c.flag("requireCountry") && country == "" {
		return false, nil
	}
	if lowest, set := c.amount("min"); set && float64(subtotal) < lowest {
		return false, nil
	}
	if highest, set := c.amount("max"); set && float64(subtotal) > highest {
		return false, nil
	}
	if !c.flag("countries") {
		return true, nil
	}
	list, ok := c["countries"].([]any)
	if _, isText := c["countries"].(string); !ok && (isText || c.flag("requireCountry")) {
		return false, ErrMalformed
	}
	if len(list) == 0 && !c.flag("requireCountry") {
		return true, nil
	}
	codes := make([]string, len(list))
	for i, v := range list {
		s, ok := v.(string)
		if !ok {
			return false, ErrMalformed
		}
		codes[i] = countryCode(s)
	}
	listed := country != "" && slices.Contains(codes, country)
	return listed != c.flag("exclude"), nil // exclude turns the allow-list into a block-list
}

func (c calculator) rate() (int64, error) {
	flat, _ := c.amount("flat")
	flat = max(0, jsnum.Round(flat))
	if n, ok := jsnum.SafeInteger(flat); ok {
		return n, nil
	}
	return 0, ErrMalformed
}

// Eligible reports whether the method is offered to the cart.
func Eligible(calculator json.RawMessage, ctx Context) (bool, error) {
	c, err := read(calculator)
	if err != nil {
		return false, err
	}
	return c.eligible(ctx)
}

// Rate is the method's charge in cents, never negative.
func Rate(calculator json.RawMessage) (int64, error) {
	c, err := read(calculator)
	if err != nil {
		return 0, err
	}
	return c.rate()
}

type FreeTier struct {
	Threshold int64 `json:"threshold"`
	Remaining int64 `json:"remaining"`
}

// FreeShippingThreshold is the nearest free tier this destination can still reach, for "spend X more" hints. nil when
// shipping is already free or no free tier is within reach. Each method is judged on its own subtotal basis.
func FreeShippingThreshold(calculators []json.RawMessage, ctx Context) (*FreeTier, error) {
	var best *FreeTier
	for _, raw := range calculators {
		c, err := read(raw)
		if err != nil {
			return nil, err
		}
		if rate, err := c.rate(); err != nil || rate != 0 {
			continue
		}
		free, err := c.eligible(ctx)
		if err != nil {
			return nil, err
		}
		if free {
			return nil, nil
		}
		subtotal, known := c.basis(ctx)
		lowest, limited := c["min"].(float64)
		threshold, whole := jsnum.SafeInteger(lowest)
		if !known || !limited || !whole || subtotal >= threshold {
			continue // ineligible for a reason other than the minimum
		}
		// Country, maximum and requireCountry must still allow it at the minimum.
		reached, err := c.eligible(Context{Country: ctx.Country, Subtotal: threshold, DiscountedSubtotalWithTax: &threshold})
		if err != nil {
			return nil, err
		}
		if reached && (best == nil || threshold-subtotal < best.Remaining) {
			best = &FreeTier{threshold, threshold - subtotal}
		}
	}
	return best, nil
}

// UnavailableError stops a checkout whose shipping cannot be priced.
type UnavailableError struct{ Reason string } // method_not_found | not_eligible | method_required | not_configured

func (e *UnavailableError) Error() string { return "shipping unavailable: " + e.Reason }
