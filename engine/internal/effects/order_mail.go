package effects

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/orders"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

type mailLine struct {
	id, name, sku                  string
	quantity, unitPrice, lineTotal int64
	notice                         string // "" = ships now
}

type orderDetails struct {
	placedAt                                 time.Time
	email                                    string
	lines                                    []mailLine
	subtotal, discount, shipping, tax, total int64
	currency                                 string
	coupons                                  []string
	shippingMethod, payment                  string
	shippingAddress, billingAddress          address
	anyLater                                 bool // counts lines an edit emptied, as the source does
}

type address map[string]any

func (a address) get(k string) string {
	switch v := a[k].(type) {
	case string:
		return v
	case float64:
		b, _ := json.Marshal(v)
		return string(b)
	}
	return ""
}

func (a address) usable() bool {
	return first(a.get("line1"), a.get("city"), a.get("postalCode"), a.get("fullName")) != ""
}

func (a address) html() string {
	join := func(sep string, parts ...string) string {
		var kept []string
		for _, p := range parts {
			if p != "" {
				kept = append(kept, p)
			}
		}
		return strings.Join(kept, sep)
	}
	phone := a.get("phone")
	if phone != "" {
		phone = "Phone: " + phone
	}
	var out []string
	for _, p := range []string{a.get("fullName"), a.get("company"), a.get("line1"), a.get("line2"),
		join(", ", a.get("city"), join(" ", a.get("province"), a.get("postalCode"))), a.get("country"), phone} {
		if p = jsnum.Trim(p); p != "" {
			out = append(out, escape(p))
		}
	}
	return strings.Join(out, "<br>")
}

func paymentLabel(method string, metadata json.RawMessage) string {
	base := title(method)
	switch method {
	case "nmi", "stripe":
		base = "Card"
	case "paypal":
		base = "PayPal"
	}
	card := nested(object(metadata), "card")
	last4, _ := card["last4"].(string)
	if last4 == "" {
		return base
	}
	if brand, _ := card["brand"].(string); brand != "" {
		base = title(brand)
	}
	return base + " ending " + last4
}

// shipsLater is the label the shopper was shown at checkout for a line that needed incoming stock, or "" when it ships
// now. It reads the snapshot on the line, never the live variant.
func shipsLater(metadata json.RawMessage) string {
	m := object(metadata)
	if m["backorder"] != true {
		return ""
	}
	label, _ := m["shipLabel"].(string)
	return first(jsnum.Trim(label), "Ships later")
}

// loadOrderDetails also returns the app each line belongs to.
func loadOrderDetails(ctx context.Context, tx *tenancy.Tx, orderID string) (d orderDetails, apps []*string, err error) {
	var shipping, billing, metadata, snapshot json.RawMessage
	var customerEmail, method *string
	var created time.Time
	var placed *time.Time
	err = tx.QueryRow(ctx, `SELECT o.placed_at, o.created_at, o.currency, o.subtotal, o.discount_total, o.shipping_total, o.tax_total, o.grand_total, o.coupon_codes,
		o.shipping_method_name, o.shipping_address, o.billing_address, o.metadata, o.pricing_snapshot, c.email
		FROM "order" o LEFT JOIN customer c ON c.id = o.customer_id WHERE o.id = $1 AND o.store_id = $2`, orderID, tx.StoreID()).
		Scan(&placed, &created, &d.currency, &d.subtotal, &d.discount, &d.shipping, &d.tax, &d.total, &d.coupons, &method, &shipping, &billing, &metadata, &snapshot, &customerEmail)
	if err != nil {
		return d, nil, err
	}
	d.placedAt = created
	if placed != nil {
		d.placedAt = *placed
	}
	contact, _ := nested(object(metadata), "contact")["email"].(string)
	d.email = first(contact, deref(customerEmail))
	d.shippingMethod = deref(method)
	d.shippingAddress, d.billingAddress = object(shipping), object(billing)

	rows, err := tx.Query(ctx, `SELECT l.id::text, l.variant_name, l.product_name, l.variant_sku, l.quantity - l.edit_removed_qty, l.unit_price, l.line_total, l.metadata,
		(SELECT v.app_key FROM product_variant v WHERE v.id = l.variant_id)
		FROM order_line l WHERE l.order_id = $1 AND l.store_id = $2`, orderID, tx.StoreID())
	if err != nil {
		return d, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var l mailLine
		var variant string
		var product, app *string
		var meta json.RawMessage
		if err := rows.Scan(&l.id, &variant, &product, &l.sku, &l.quantity, &l.unitPrice, &l.lineTotal, &meta, &app); err != nil {
			return d, nil, err
		}
		apps = append(apps, app)
		l.name, l.notice = lineLabel(product, variant), shipsLater(meta)
		d.anyLater = d.anyLater || l.notice != ""
		if l.quantity > 0 { // a line an edit emptied is not part of what was bought
			d.lines = append(d.lines, l)
		}
	}
	if err := rows.Err(); err != nil {
		return d, nil, err
	}
	orders.InSavedOrder(d.lines, func(l mailLine) string { return l.id }, snapshot)
	rows, err = tx.Query(ctx, "SELECT method, metadata FROM payment WHERE order_id = $1 AND store_id = $2 AND state IN ('Settled', 'Authorized')", orderID, tx.StoreID())
	if err != nil {
		return d, nil, err
	}
	defer rows.Close()
	var labels []string
	for rows.Next() {
		var method string
		var meta json.RawMessage
		if err := rows.Scan(&method, &meta); err != nil {
			return d, nil, err
		}
		labels = append(labels, paymentLabel(method, meta))
	}
	d.payment = strings.Join(distinct(labels), " + ")
	return d, apps, rows.Err()
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func (s sender) orderItems(d orderDetails) string {
	c := s.theme.colors
	money := func(cents int64) string { return escape(formatMoney(cents, d.currency)) }
	abs := func(n int64) int64 { return max(n, -n) }
	var rows, totals strings.Builder
	for _, l := range d.lines {
		notice := ""
		if l.notice != "" {
			notice = `<br><span style="display:inline-block;margin-top:6px;padding:2px 8px;border-radius:4px;background:` + c.surface +
				`;font-size:12px;font-weight:600;color:` + c.text + `">` + escape(l.notice) + `</span>`
		}
		fmt.Fprintf(&rows, `<tr>
<td style="padding:14px 12px 14px 0;border-bottom:1px solid %s;vertical-align:top"><span style="font-size:15px;font-weight:600;color:%s">%s</span><br><span style="font-size:13px;color:%s">SKU %s · %d × %s</span>%s</td>
<td align="right" style="padding:14px 0;border-bottom:1px solid %s;vertical-align:top;font-size:15px;font-weight:600;white-space:nowrap;color:%s">%s</td></tr>`,
			c.rule, c.text, escape(l.name), c.muted, escape(l.sku), l.quantity, money(l.unitPrice), notice, c.rule, c.text, money(l.lineTotal))
	}
	sum := func(label, value string) {
		totals.WriteString(`<tr><td style="padding:4px 12px 4px 0;font-size:14px;color:` + c.muted + `">` + label +
			`</td><td align="right" style="padding:4px 0;font-size:14px;white-space:nowrap;color:` + c.text + `">` + value + `</td></tr>`)
	}
	sum("Subtotal", money(d.subtotal))
	if d.discount != 0 {
		label := "Discount"
		if len(d.coupons) > 0 {
			label += " (" + escape(strings.Join(d.coupons, ", ")) + ")"
		}
		sum(label, "-"+money(abs(d.discount)))
	}
	label, value := "Shipping", "Free"
	if d.shippingMethod != "" {
		label += " · " + escape(d.shippingMethod)
	}
	if d.shipping != 0 {
		value = money(d.shipping)
	}
	sum(label, value)
	if d.tax != 0 {
		sum("Tax", money(d.tax))
	}
	// Points, store credit or anything else in the total that no line above names.
	if other := d.total - (d.subtotal - abs(d.discount) + d.shipping + d.tax); other < 0 {
		sum("Rewards / credit", "-"+money(-other))
	} else if other > 0 {
		sum("Adjustment", money(other))
	}
	totals.WriteString(`<tr><td style="padding:12px 12px 0 0;border-top:2px solid ` + c.text + `;font-size:16px;font-weight:700;color:` + c.text +
		`">Total</td><td align="right" style="padding:12px 0 0;border-top:2px solid ` + c.text + `;font-size:18px;font-weight:700;white-space:nowrap;color:` + c.text + `">` + money(d.total) + `</td></tr>`)
	return s.section("Items") + table + ` style="margin:0">` + rows.String() + "</table>\n" + table + ` style="margin:12px 0 8px">` + totals.String() + `</table>`
}

const longDate = "January 2, 2006"

func (s sender) orderParties(d orderDetails) string {
	c := s.theme.colors
	card := func(heading, inner, padding string) string {
		return `<td class="sr-col" width="50%" style="width:50%;padding:` + padding + `;vertical-align:top">` + table + `><tr><td style="background:` + c.surface +
			`;border-radius:8px;padding:16px 18px;font-size:14px;line-height:1.55;color:` + c.text + `"><p style="margin:0 0 6px;font-size:12px;font-weight:700;letter-spacing:1px;text-transform:uppercase;color:` +
			c.muted + `">` + heading + `</p><p style="margin:0">` + inner + `</p></td></tr></table></td>`
	}
	ship, note := "No shipping address on this order.", ""
	if d.shippingAddress.usable() {
		ship = d.shippingAddress.html()
		note = `<p style="font-size:13px;color:` + c.muted + `">Something wrong with the shipping address? Reply to this email right away so we can fix it before your order ships.</p>`
	}
	var pay []string
	if d.payment != "" {
		pay = append(pay, "Paid with "+escape(d.payment))
	}
	if d.email != "" {
		pay = append(pay, escape(d.email))
	}
	paid := strings.Join(append(pay, "Ordered "+d.placedAt.UTC().Format(longDate)), "<br>")
	second := card("Payment and contact", paid, "0 0 0 8px")
	if d.billingAddress.usable() {
		second = card("Billing address", d.billingAddress.html()+"<br><br>"+paid, "0 0 0 8px")
	}
	return s.section("Delivery") + table + ` style="margin:0 0 16px"><tr>` + card("Shipping address", ship, "0 8px 0 0") + second + `</tr></table>` + note
}

func (s sender) orderConfirmation(code string, total int64, currency string, d orderDetails) Message {
	c := s.theme.colors
	greeting := "W"
	if d.shippingAddress.usable() {
		if name := spaces.Split(jsnum.Trim(d.shippingAddress.get("fullName")), 2)[0]; name != "" {
			greeting = "Hi " + escape(name) + ", w"
		}
	}
	later := ""
	if d.anyLater {
		later = s.panel(`<p style="margin:0;font-size:14px"><strong>Ships later:</strong> Your whole order ships together when these items arrive.</p>`)
	}
	label := `<p style="margin:0;font-size:12px;font-weight:700;letter-spacing:1px;text-transform:uppercase;color:` + c.muted + `">`
	strip := s.panel(table + `><tr>
<td style="vertical-align:top">` + label + `Order</p><p style="margin:2px 0 0;font-size:17px;font-weight:700;color:` + c.text + `">` + escape(code) + `</p></td>
<td align="right" style="vertical-align:top">` + label + `Date</p><p style="margin:2px 0 0;font-size:15px;color:` + c.text + `">` + d.placedAt.UTC().Format(longDate) + `</p></td>
</tr></table>`)
	return s.shell("Thanks for your order", `<p>`+greeting+`e've received your order and we'll email you again as soon as it ships.</p>
`+strip+`
`+s.orderItems(d)+`
`+later+`
`+s.orderParties(d)+`
`+s.button(s.storefrontURL+"/orders/"+encodeURIComponent(code), "View your order"),
		"Order "+code+" confirmed · "+formatMoney(total, currency), "Order confirmed — "+code)
}
