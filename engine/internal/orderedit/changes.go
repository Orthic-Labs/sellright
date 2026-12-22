package orderedit

import (
	"fmt"
)

func amount(cents int64, currency string) string {
	if cents < 0 {
		cents = -cents
	}
	return fmt.Sprintf("%d.%02d %s", cents/100, cents%100, currency)
}

// describe lists the changes for the customer's mail and the order's history.
func (p *plan) describe() []string {
	out := []string{}
	add := func(format string, args ...any) { out = append(out, fmt.Sprintf(format, args...)) }
	currency := p.order.Currency
	for _, d := range p.diffs {
		switch d.Change {
		case "added":
			add("Added %d × %s", d.AfterQty, d.Name)
		case "removed":
			add("Removed %s", d.Name)
		case "quantity":
			add("%s: quantity %d → %d", d.Name, d.BeforeQty, d.AfterQty)
		case "swapped":
			add("%s changed to %s", *d.FromSKU, d.Name)
		}
	}
	b, a := p.before.Totals, p.after.Totals
	for _, t := range []struct {
		name          string
		before, after int64
	}{{"Discount", b.DiscountTotal, a.DiscountTotal}, {"Shipping", b.ShippingTotal, a.ShippingTotal}, {"Tax", b.TaxTotal, a.TaxTotal}} {
		if t.before != t.after {
			add("%s: %s → %s", t.name, amount(t.before, currency), amount(t.after, currency))
		}
	}
	if by := a.AdjustmentTotal - b.AdjustmentTotal; by != 0 {
		sign := "+"
		if by < 0 {
			sign = "-"
		}
		add("Adjustment: %s%s", sign, amount(by, currency))
	}
	if p.address.Shipping.Changed {
		add("Shipping address updated")
	}
	if p.address.Billing.Changed {
		add("Billing address updated")
	}
	return out
}
