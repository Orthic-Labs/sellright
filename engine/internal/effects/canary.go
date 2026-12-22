package effects

import (
	"context"
	"encoding/json"

	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// The health canary's mails: the real templates over fixed data, so that the same bytes go out every run.

const canaryOrder = "CANARY-ORDER-0001"

// CanaryOrderConfirmation is the order mail as it renders without an order behind it: one fixture line and its total.
func (s *Service) CanaryOrderConfirmation(storeName string, storeConfig json.RawMessage, currency, to string) Email {
	from := s.storeSender(storeName, storeConfig, "")
	c := from.theme.colors
	amount := escape(formatMoney(1000, currency))
	label := `<p style="margin:0;font-size:12px;font-weight:700;letter-spacing:1px;text-transform:uppercase;color:` + c.muted + `">`
	strip := from.panel(table + `><tr>
<td style="vertical-align:top">` + label + `Order</p><p style="margin:2px 0 0;font-size:17px;font-weight:700;color:` + c.text + `">` + canaryOrder + `</p></td>

</tr></table>`)
	items := from.section("Items") + table + `><tr><td style="padding:12px 12px 12px 0;border-bottom:1px solid ` + c.rule + `"><strong>Canary fixture item</strong> × 1</td><td align="right" style="padding:12px 0;border-bottom:1px solid ` +
		c.rule + `;white-space:nowrap">` + amount + `</td></tr>
<tr><td style="padding:12px 12px 0 0;font-weight:700">Total</td><td align="right" style="padding:12px 0 0;font-weight:700;font-size:17px">` + amount + `</td></tr></table>`
	body := `<p>We've received your order and we'll email you again as soon as it ships.</p>
` + strip + `
` + items + `


` + from.button(from.storefrontURL+"/orders/"+canaryOrder, "View your order")
	return Email{Kind: "order_confirmation", Recipient: to, From: from.from,
		Message: from.shell("Thanks for your order", body, "Order "+canaryOrder+" confirmed · "+formatMoney(1000, currency), "Order confirmed — "+canaryOrder)}
}

// CanaryShipping is the shipping mail without an order behind it. The fixture's carrier has no tracking page, so the button
// leads to the order.
func (s *Service) CanaryShipping(storeName string, storeConfig json.RawMessage, to string) Email {
	from := s.storeSender(storeName, storeConfig, "")
	c := from.theme.colors
	box := from.panel(`<p style="margin:0;font-size:12px;font-weight:700;letter-spacing:1px;text-transform:uppercase;color:` + c.muted + `">Canary Carrier tracking number</p>
<p style="margin:4px 0 0;font-family:ui-monospace,SFMono-Regular,Menlo,Consolas,monospace;font-size:17px;font-weight:700;letter-spacing:.5px;word-break:break-all;color:` + c.text + `">CANARY-TRACKING-0001</p>`)
	body := `<p>Good news: your order <strong>` + canaryOrder + `</strong> has shipped.</p>
` + box + `
` + from.button(from.storefrontURL+"/orders/"+canaryOrder, "View your order") + `
<p style="font-size:13px;line-height:1.55;color:` + c.muted + `">If tracking shows no update yet, check back later: the first scan can take a little while after the label is created.</p>

`
	return Email{Kind: "shipping_notification", Recipient: to, From: from.from,
		Message: from.shell("Your order is on the way", body, "Order "+canaryOrder+" has shipped · tracking CANARY-TRACKING-0001", "Your order "+canaryOrder+" is on the way")}
}

// EnqueueCanary adds a canary mail to the outbox, marked so that nothing takes it for a shopper's, and returns the row's id.
func EnqueueCanary(ctx context.Context, tx *tenancy.Tx, e Email) (id string, err error) {
	payload, err := jsonx.Marshal(struct {
		To      string `json:"to"`
		From    string `json:"from,omitempty"`
		Subject string `json:"subject"`
		HTML    string `json:"html"`
		Text    string `json:"text"`
		Canary  bool   `json:"canary"`
		Marker  string `json:"marker"`
	}{e.Recipient, e.From, e.Message.Subject, e.Message.HTML, e.Message.Text, true, canaryMarker})
	if err != nil {
		return "", err
	}
	err = tx.QueryRow(ctx, "INSERT INTO email_outbox (store_id, kind, recipient, payload) VALUES ($1, $2, $3, $4::text::jsonb) RETURNING id::text",
		tx.StoreID(), e.Kind, e.Recipient, string(payload)).Scan(&id)
	return id, err
}
