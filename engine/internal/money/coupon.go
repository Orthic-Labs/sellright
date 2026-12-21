package money

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

type CouponItem struct {
	Quantity      int64    `json:"quantity"`
	ProductID     string   `json:"productId"`
	Tags          []string `json:"tags"`
	CollectionIDs []string `json:"collectionIds"`
}

type CouponContext struct {
	Subtotal            int64        `json:"subtotal"`
	NetSubtotal         *int64       `json:"netSubtotal,omitempty"`
	GrossSubtotal       *int64       `json:"grossSubtotal,omitempty"`
	ActiveVerifications []string     `json:"activeVerifications"`
	Items               []CouponItem `json:"items,omitempty"` // nil means "not supplied", which fails item conditions
}

type condition struct {
	code string
	args [][2]string
}

func (c condition) arg(name string) (string, bool) {
	for _, a := range c.args {
		if a[0] == name {
			return a[1], true
		}
	}
	return "", false
}

// conditionList reads the stored JSON: null, or an array. Entries are validated one at a time as they are evaluated, so
// the reason reported is the first failing entry's even when a later entry is malformed.
func conditionList(raw json.RawMessage) ([]any, bool) {
	var v any
	if len(raw) > 0 && json.Unmarshal(raw, &v) != nil {
		return nil, false
	}
	if v == nil {
		return nil, true
	}
	list, ok := v.([]any)
	return list, ok
}

// parseCondition accepts {code, args?: [{name, value}]}.
func parseCondition(item any) (c condition, ok bool) {
	m, _ := item.(map[string]any)
	if c.code, ok = m["code"].(string); !ok {
		return c, false
	}
	if m["args"] == nil {
		return c, true
	}
	args, ok := m["args"].([]any)
	if !ok {
		return c, false
	}
	for _, a := range args {
		am, _ := a.(map[string]any)
		name, ok1 := am["name"].(string)
		value, ok2 := am["value"].(string)
		if !ok1 || !ok2 {
			return c, false
		}
		c.args = append(c.args, [2]string{name, value})
	}
	return c, true
}

func stringList(c condition, name string) ([]string, bool) {
	raw, ok := c.arg(name)
	if !ok {
		return nil, true
	}
	var v any
	if json.Unmarshal([]byte(raw), &v) != nil {
		return nil, false
	}
	list, ok := v.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, len(list))
	for i, x := range list {
		if out[i], ok = x.(string); !ok {
			return nil, false
		}
	}
	return out, true
}

func integerArg(c condition, name string, def int64) (int64, bool) {
	raw, ok := c.arg(name)
	if !ok {
		return def, true
	}
	f, ok := jsnum.Number(raw)
	if !ok {
		return 0, false
	}
	return jsnum.SafeInteger(f)
}

// EvaluateConditions returns "" when every condition holds, otherwise why not. Conditions are checked in order and one
// it does not know fails: a promotion is never granted on a rule this engine cannot read.
func EvaluateConditions(raw json.RawMessage, ctx CouponContext) string {
	net, gross := ctx.Subtotal, ctx.Subtotal
	if ctx.NetSubtotal != nil {
		net = *ctx.NetSubtotal
	}
	if ctx.GrossSubtotal != nil {
		gross = *ctx.GrossSubtotal
	}
	if ctx.Subtotal < 0 || net < 0 || gross < 0 || slices.ContainsFunc(ctx.Items, func(i CouponItem) bool { return i.Quantity < 0 }) {
		return "invalid promotion context"
	}
	const invalid = "invalid promotion conditions"
	conditions, ok := conditionList(raw)
	if !ok {
		return invalid
	}
	for _, item := range conditions {
		c, ok := parseCondition(item)
		if !ok {
			return invalid
		}
		switch c.code {
		case "minimum_order_amount":
			amount, ok := integerArg(c, "amount", 0)
			inclusive, has := c.arg("taxInclusive")
			if !ok || amount < 0 || (has && inclusive != "true" && inclusive != "false") {
				return "invalid minimum order amount"
			}
			subtotal := net
			if inclusive == "true" {
				subtotal = gross
			}
			if subtotal < amount {
				return fmt.Sprintf("minimum order of %d.%02d not met", amount/100, amount%100)
			}
		case "verified_customer":
			categories, ok := stringList(c, "categories")
			if !ok || !slices.ContainsFunc(ctx.ActiveVerifications, func(v string) bool { return slices.Contains(categories, v) }) {
				return "requires verified status"
			}
		case "at_least_n_in_collections":
			if !enough(c, ctx, "collectionIds", func(i CouponItem) []string { return i.CollectionIDs }) {
				return "requires eligible products"
			}
		case "at_least_n_products":
			if !enough(c, ctx, "productIds", func(i CouponItem) []string { return []string{i.ProductID} }) {
				return "requires eligible products"
			}
		case "at_least_n_with_tags":
			if !enough(c, ctx, "tags", func(i CouponItem) []string { return i.Tags }) {
				return "requires eligible products"
			}
		default:
			return "unsupported condition: " + c.code
		}
	}
	return ""
}

func enough(c condition, ctx CouponContext, list string, of func(CouponItem) []string) bool {
	wanted, ok := stringList(c, list)
	minimum, okMin := integerArg(c, "minimum", 1)
	if !ok || !okMin || minimum < 1 || ctx.Items == nil {
		return false
	}
	var matched int64
	for _, item := range ctx.Items {
		if slices.ContainsFunc(of(item), func(v string) bool { return slices.Contains(wanted, v) }) {
			matched += item.Quantity
		}
	}
	return matched >= minimum
}
