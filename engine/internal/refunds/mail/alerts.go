package mail

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Service writes the mails to the outbox on the caller's transaction.
type Service struct{ cfg effects.Config }

func New(cfg effects.Config) *Service { return &Service{cfg} }

const rowStart = `<tr><td style="padding:7px 12px 7px 0;border-bottom:1px solid `

func (s sender) row(label, value string) string {
	c := s.theme.colors
	return rowStart + c.rule + `;font-size:14px;color:` + c.muted + `;white-space:nowrap;width:38%">` + label +
		`</td><td style="padding:7px 0;border-bottom:1px solid ` + c.rule + `;font-size:14px">` + escape(value) + `</td></tr>`
}

func amountText(cents *int64, currency string) string {
	if cents == nil {
		return "unknown amount"
	}
	return jsnum.Trim(fixed2(*cents) + " " + currency)
}

// operators resolves who is told and how the mail is signed. No recipients is not an error.
func (s *Service) operators(ctx context.Context, tx *tenancy.Tx) (from sender, currency string, to []string, err error) {
	var name string
	var config json.RawMessage
	if err = tx.QueryRow(ctx, "SELECT name, currency, config FROM store WHERE id = $1 LIMIT 1", tx.StoreID()).Scan(&name, &currency, &config); err != nil {
		return from, "", nil, err
	}
	to, err = effects.OperatorRecipients(ctx, tx, config)
	storefront, ok := object(config)["storefrontUrl"].(string)
	if !ok {
		storefront = s.cfg.StorefrontURL
	}
	return sender{name: name, storefrontURL: storefront, theme: defaultTheme()}, currency, to, err
}

// PaymentAlert is money an operator has to look at.
type PaymentAlert struct {
	Kind, Title, Detail string
	ProviderRef         *string
	OrderID, OrderCode  *string
	Amount              *int64
	Currency            *string
}

// SendPaymentAlert mails every operator once per kind, reference and recipient.
func (s *Service) SendPaymentAlert(ctx context.Context, tx *tenancy.Tx, a PaymentAlert) error {
	from, currency, to, err := s.operators(ctx, tx)
	if err != nil || len(to) == 0 {
		return err
	}
	if a.Currency != nil {
		currency = *a.Currency
	}
	subject, ref := "payment", "none"
	if a.OrderID != nil {
		ref = *a.OrderID
	}
	rows := from.row("Alert", a.Kind) + "\n       " + from.row("Provider", "stripe") + "\n       "
	if a.ProviderRef != nil {
		subject, ref = *a.ProviderRef, *a.ProviderRef
		rows += from.row("Reference", *a.ProviderRef)
	}
	rows += "\n       "
	if a.OrderCode != nil {
		subject = *a.OrderCode
		rows += from.row("Order", *a.OrderCode)
	}
	rows += "\n       " + from.row("Amount", amountText(a.Amount, currency))
	message := from.shell(a.Title+" — "+subject, `<p>`+escape(a.Detail)+`</p>
     `+table+` style="margin:16px 0">
       `+rows+`
     </table>
     <p>It is listed under Payment reconciliation in the admin.</p>`, "", "")
	for _, r := range to {
		if _, err := effects.EnqueueEmail(ctx, tx, effects.Email{Kind: "payment_alert", Recipient: r, From: s.cfg.SMTPFrom, Message: message,
			DedupeKey: "payment_alert:" + a.Kind + ":" + ref + ":" + r}); err != nil {
			return err
		}
	}
	return nil
}

// DisputeAlert describes a recorded chargeback. DedupePrefix plus the recipient is the outbox key.
type DisputeAlert struct {
	Provider, ProviderRef, Status, DedupePrefix string
	OrderCode, Currency, Reason                 *string
	Amount                                      *int64
}

// SendDisputeAlert returns how many operators were mailed.
func (s *Service) SendDisputeAlert(ctx context.Context, tx *tenancy.Tx, d DisputeAlert) (int, error) {
	from, currency, to, err := s.operators(ctx, tx)
	if err != nil || len(to) == 0 {
		return 0, err
	}
	if d.Currency != nil {
		currency = *d.Currency
	}
	subject, against, order, reason := d.ProviderRef, "", "", "No reason supplied"
	if d.OrderCode != nil && *d.OrderCode != "" {
		subject = *d.OrderCode
		against = " against order <strong>" + escape(*d.OrderCode) + "</strong>"
		order = from.row("Order", *d.OrderCode)
	}
	if d.Reason != nil {
		reason = *d.Reason
	}
	provider := escape(d.Provider)
	message := from.shell("Chargeback/dispute opened — "+subject, `<p>A `+provider+` dispute was recorded`+against+
		`. Disputes are never auto-refunded or auto-cancelled — review and respond in the `+provider+` dashboard.</p>
     `+table+` style="margin:16px 0">
       `+from.row("Provider", d.Provider)+`
       `+from.row("Reference", d.ProviderRef)+`
       `+order+`
       `+from.row("Amount", amountText(d.Amount, currency))+`
       `+from.row("Reason", reason)+`
       `+from.row("Status", d.Status)+`
     </table>`, "", "")
	for _, r := range to {
		if _, err := effects.EnqueueEmail(ctx, tx, effects.Email{Kind: "dispute_alert", Recipient: r, From: s.cfg.SMTPFrom, Message: message,
			DedupeKey: d.DedupePrefix + ":" + r}); err != nil {
			return 0, err
		}
	}
	return len(to), nil
}

// SendRefundConfirmation tells the customer about one settled refund, once per refund. An order without an address, or
// an import whose money is not reconciled, sends nothing.
func (s *Service) SendRefundConfirmation(ctx context.Context, tx *tenancy.Tx, orderID, refundID string, amount int64) error {
	var code, currency, storeName string
	var total, refunded int64
	var metadata, config json.RawMessage
	var customer *string
	err := tx.QueryRow(ctx, `SELECT o.code, o.currency, o.grand_total, o.metadata, c.email, s.name, s.config,
		(SELECT coalesce(sum(r.amount), 0)::bigint FROM refund r WHERE r.order_id = o.id AND r.store_id = o.store_id AND r.state = 'Settled')
		FROM "order" o JOIN store s ON s.id = o.store_id LEFT JOIN customer c ON c.id = o.customer_id WHERE o.id = $1 AND o.store_id = $2`, orderID, tx.StoreID()).
		Scan(&code, &currency, &total, &metadata, &customer, &storeName, &config, &refunded)
	if tenancy.NoRows(err) || err == nil && orderstate.ReconciliationRequired(metadata) {
		return nil
	}
	if err != nil {
		return err
	}
	contact, _ := nested(object(metadata), "contact")["email"].(string)
	to := normalizeEmail(first(contact, deref(customer)))
	if to == "" {
		return nil
	}
	d, apps, err := loadOrderDetails(ctx, tx, orderID)
	if err != nil {
		return err
	}
	from := s.storeSender(storeName, config, singleApp(apps))
	_, err = effects.EnqueueEmail(ctx, tx, effects.Email{Kind: "order-refund-confirmation", Recipient: to, From: from.from,
		DedupeKey: "refund_confirmation:" + refundID, Message: from.refundConfirmation(code, amount, refunded, total, currency, d)})
	return err
}

// SendReturnDeclined tells the customer that the store will not take a return, once per request. reason is what staff wrote for
// the customer, or "". An order without an address sends nothing.
func (s *Service) SendReturnDeclined(ctx context.Context, tx *tenancy.Tx, returnID, reason string) error {
	var orderID, code, storeName string
	var metadata, config json.RawMessage
	var customer *string
	err := tx.QueryRow(ctx, `SELECT o.id::text, o.code, o.metadata, c.email, s.name, s.config FROM return_request q JOIN "order" o ON o.id = q.order_id
		JOIN store s ON s.id = o.store_id LEFT JOIN customer c ON c.id = o.customer_id WHERE q.id = $1 AND q.store_id = $2`, returnID, tx.StoreID()).
		Scan(&orderID, &code, &metadata, &customer, &storeName, &config)
	if err != nil {
		return err
	}
	contact, _ := nested(object(metadata), "contact")["email"].(string)
	to := normalizeEmail(first(contact, deref(customer)))
	if to == "" {
		return nil
	}
	rows, err := tx.Query(ctx, `SELECT coalesce(l.product_name, ''), l.variant_name, l.variant_sku, sum(r.quantity)::bigint FROM return_line r JOIN order_line l ON l.id = r.order_line_id
		WHERE r.return_id = $1 AND r.store_id = $2 GROUP BY 1, 2, 3 ORDER BY 3`, returnID, tx.StoreID())
	if err != nil {
		return err
	}
	defer rows.Close()
	var items strings.Builder
	for rows.Next() {
		var product, variant, sku string
		var quantity int64
		if err := rows.Scan(&product, &variant, &sku, &quantity); err != nil {
			return err
		}
		if product != "" && product != variant {
			variant = product + " · " + variant
		}
		items.WriteString("<li>" + strconv.FormatInt(quantity, 10) + " × " + escape(variant) + " (" + escape(sku) + ")</li>")
	}
	if err := rows.Err(); err != nil {
		return err
	}
	from := s.storeSender(storeName, config, "")
	_, err = effects.EnqueueEmail(ctx, tx, effects.Email{Kind: "return_declined", Recipient: to, From: from.from, DedupeKey: "return:" + returnID + ":declined",
		Message: from.returnDeclined(code, reason, items.String())})
	return err
}

func (s sender) returnDeclined(code, reason, items string) Message {
	why := ""
	if reason != "" {
		why = s.panel(`<p style="margin:0;white-space:pre-wrap">`+escape(reason)+`</p>`) + "\n"
	}
	return s.shell("About your return request", `<p>We can't accept this return from order <strong>`+escape(code)+`</strong>:</p>
<ul>`+items+`</ul>
`+why+`<p>If you have a question about this, reply to this email.</p>
`+s.button(s.storefrontURL+"/orders/"+encodeURIComponent(code), "View your order"), "", "Your return request for order "+code)
}

func (s sender) refundConfirmation(code string, amount, refunded, total int64, currency string, d orderDetails) Message {
	c := s.theme.colors
	money := func(cents int64) string { return escape(formatMoney(cents, currency)) }
	to, progress := "", "Refunded so far: "+money(refunded)+" of "+money(total)+"."
	if d.payment != "" {
		to = " to your " + escape(d.payment)
	}
	if refunded >= total {
		progress = "This fully refunds your order total of " + money(total) + "."
	}
	return s.shell("Your refund is on its way", `<p>We've issued a refund`+to+` for order <strong>`+escape(code)+`</strong>.</p>
`+s.panel(`<p style="margin:0;font-size:12px;font-weight:700;letter-spacing:1px;text-transform:uppercase;color:`+c.muted+`">Refund amount</p>
<p style="margin:4px 0 0;font-size:28px;font-weight:700;color:`+c.text+`">`+money(amount)+`</p>
<p style="margin:6px 0 0;font-size:14px;color:`+c.muted+`">`+progress+`</p>`)+`
<p style="font-size:13px;line-height:1.55;color:`+c.muted+`">Depending on your bank, it can take a few business days for the refund to show on your statement.</p>
`+s.orderStrip(code, d)+"\n"+s.orderItems(d)+"\n"+s.orderParties(d)+`
`+s.button(s.storefrontURL+"/orders/"+encodeURIComponent(code), "View your order"),
		formatMoney(amount, currency)+" refunded for order "+code, "Refund issued for order "+code)
}
