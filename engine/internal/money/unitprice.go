package money

import "encoding/json"

// VariantPriceRule decides which of a variant's prices applies; each store keeps the rule of the site it came from.
type VariantPriceRule string

const (
	// PriceRulePreorder: a positive pre-order price while on pre-order, else base, never the sale price. Off pre-order, a
	// positive sale price, else base. It is the default.
	PriceRulePreorder VariantPriceRule = "preorder"
	// PriceRuleSale: a positive sale price, else base. Pre-order fields are ignored.
	PriceRuleSale VariantPriceRule = "sale"
)

type VariantPrices struct {
	Price         int64  `json:"price"`
	SalePrice     *int64 `json:"salePrice"`
	IsPreOrder    bool   `json:"isPreOrder"`
	PreOrderPrice *int64 `json:"preOrderPrice"`
}

// VariantPriceRuleFromConfig reads store.config.pricing.variantRule. Anything unknown is the default: configuration
// never makes pricing fail.
func VariantPriceRuleFromConfig(config json.RawMessage) VariantPriceRule {
	v, err := parseValue(config)
	if err != nil {
		return PriceRulePreorder
	}
	if maybe(maybe(v, "pricing"), "variantRule") == string(PriceRuleSale) {
		return PriceRuleSale
	}
	return PriceRulePreorder
}

// SelectUnitPrice is the price every surface charges for a variant. A zero or negative override means "not set": a
// null check alone once sold variants at 0.
func SelectUnitPrice(v VariantPrices, rule VariantPriceRule) int64 {
	override := v.SalePrice
	if rule != PriceRuleSale && v.IsPreOrder {
		override = v.PreOrderPrice
	}
	if override != nil && *override > 0 {
		return *override
	}
	return v.Price
}
