package money

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
)

type object map[string]any

// toObject turns a struct into its JSON object, so the hash covers exactly the fields that are serialised.
func toObject(v any) object {
	raw, err := jsonx.Marshal(v)
	if err != nil {
		throwErr(err)
	}
	var o object
	if err := decodeNumbers(raw, &o); err != nil {
		throwErr(err)
	}
	return o
}

// stableJSON serialises with every object's keys sorted, the preimage format of every stored economic hash.
func stableJSON(v any) []byte {
	switch v := v.(type) {
	case object:
		return stableObject(v)
	case map[string]any:
		return stableObject(v)
	case []any:
		b := []byte{'['}
		for i, x := range v {
			if i > 0 {
				b = append(b, ',')
			}
			b = append(b, stableJSON(x)...)
		}
		return append(b, ']')
	default:
		b, err := jsonx.Marshal(v)
		if err != nil {
			throwErr(err)
		}
		return b
	}
}

func stableObject(o map[string]any) []byte {
	keys := make([]string, 0, len(o))
	for k := range o {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, jsnum.CompareKeys)
	b := []byte{'{'}
	for i, k := range keys {
		if i > 0 {
			b = append(b, ',')
		}
		b = append(b, stableJSON(k)...)
		b = append(b, ':')
		b = append(b, stableJSON(o[k])...)
	}
	return append(b, '}')
}

func without(o object, keys ...string) object {
	for _, k := range keys {
		delete(o, k)
	}
	return o
}

// quoteHash covers economic facts only. Lines are named by position, so the hash survives replacing provisional line
// ids with stored ones.
func quoteHash(in *StackInput, r *StackTotals) string {
	index := map[string]int{}
	lines := make([]any, len(in.Lines))
	for i, l := range in.Lines {
		index[l.Key] = i
		o := without(toObject(l), "key")
		for _, s := range r.LineSnapshots {
			if s.LineKey == l.Key {
				o["snapshot"] = without(toObject(s), "lineKey", "sourceAdjustmentTotal", "sourceAdjustmentDivisor")
				break
			}
		}
		lines[i] = o
	}
	applied := make([]any, len(r.Applied))
	for i, e := range r.Applied {
		o := toObject(e)
		for _, p := range in.Promotions {
			if p.ID == e.PromotionID {
				o["scope"], o["priority"], o["sequence"] = p.Scope, p.Priority, p.Sequence
				break
			}
		}
		as := make([]any, len(e.LineAllocations))
		for j, a := range e.LineAllocations {
			n, ok := index[a.LineKey]
			if !ok {
				throw("Invalid pricing snapshot: unknown quote line")
			}
			x := without(toObject(a), "lineKey")
			x["line"] = n
			as[j] = x
		}
		o["lineAllocations"] = as
		applied[i] = o
	}
	adjustments := []Adjustment{}
	if in.Adjustments != nil {
		adjustments = append(adjustments, *in.Adjustments...)
	}
	h := object{
		"version": 1, "currency": in.Currency, "pricesIncludeTax": in.PricesIncludeTax, "couponCodes": in.CouponCodes, "pricingProfile": r.PricingProfile,
		"lines":          lines,
		"shippingBasis":  object{"amount": in.Shipping, "taxRateBps": in.ShippingTaxRateBps, "includesTax": in.ShippingIncludesTax, "taxable": in.ShippingTaxRateBps != 0},
		"pointsDiscount": in.PointsDiscount, "adjustments": anyOf(adjustments),
		"totals": object{"subtotal": r.Subtotal, "discountTotal": r.DiscountTotal, "shippingTotal": r.ShippingTotal, "taxTotal": r.TaxTotal,
			"grandTotal": r.GrandTotal, "pointsDiscount": r.PointsDiscount},
		"applied": applied, "selectedCredit": nil,
	}
	if in.RetainedShipping != nil {
		h["retainedShipping"] = toObject(in.RetainedShipping)
		h["retainedShippingFinal"] = anyOf(*r.RetainedShippingFinal)
	}
	if c := r.SelectedCredit; c != nil {
		allocation := make([]any, len(in.Lines))
		for i, l := range in.Lines {
			units := c.Allocation[l.Key]
			if units == nil {
				units = []int64{}
			}
			allocation[i] = units
		}
		h["selectedCredit"] = object{"accountId": c.AccountID, "promotionId": c.PromotionID, "appliedAmount": c.AppliedAmount, "allocation": allocation}
	}
	d := sha256.Sum256(stableJSON(h))
	return hex.EncodeToString(d[:])
}

func anyOf[T any](items []T) []any {
	out := make([]any, len(items))
	for i, it := range items {
		out[i] = toObject(it)
	}
	return out
}

func decodeNumbers(raw []byte, into *object) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber() // keep the exact digits
	return d.Decode(into)
}
