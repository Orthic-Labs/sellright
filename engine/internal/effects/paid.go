package effects

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/events"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

type paidOrder struct {
	id, code, currency                         string
	total                                      int64
	customerID                                 *string
	contact                                    string
	customerEmail, customerFirst, customerLast *string
	storeName                                  string
	storeConfig                                json.RawMessage
}

func loadPaidOrder(ctx context.Context, tx *tenancy.Tx, orderID string) (o paidOrder, err error) {
	var metadata json.RawMessage
	o.id = orderID
	err = tx.QueryRow(ctx, `SELECT o.code, o.currency, o.grand_total, o.customer_id::text, o.metadata, c.email, c.first_name, c.last_name, s.name, s.config
		FROM "order" o JOIN store s ON s.id = o.store_id LEFT JOIN customer c ON c.id = o.customer_id WHERE o.id = $1 AND o.store_id = $2`, orderID, tx.StoreID()).
		Scan(&o.code, &o.currency, &o.total, &o.customerID, &metadata, &o.customerEmail, &o.customerFirst, &o.customerLast, &o.storeName, &o.storeConfig)
	o.contact, _ = nested(object(metadata), "contact")["email"].(string)
	return o, err
}

func (o paidOrder) event(ctx context.Context, tx *tenancy.Tx) error {
	return events.Emit(ctx, tx, "order.paid", map[string]any{"code": o.code, "grandTotal": o.total, "currency": o.currency})
}

func (o paidOrder) alertBody() (string, error) {
	amount, ok := formatCurrency(o.total, o.currency)
	if !ok {
		return "", fmt.Errorf("Invalid currency code : %s", o.currency)
	}
	return o.code + " — " + amount, nil
}

func (s *Service) pushAlert(ctx context.Context, tx *tenancy.Tx, o paidOrder) error {
	body, err := o.alertBody()
	if err != nil {
		return err
	}
	return s.enqueuePush(ctx, tx, "order.paid", pushAlert, map[string]any{
		"aps":       map[string]any{"alert": map[string]any{"title": "New order", "body": body}, "sound": "default", "thread-id": "orders"},
		"orderCode": o.code, "topic": "order.paid"})
}

// pushActivity starts the Live Activity. Its keys must match the app's Swift types: a mismatch is dropped by the phone
// without an error reaching the server.
func (s *Service) pushActivity(ctx context.Context, tx *tenancy.Tx, o paidOrder, items int64) error {
	body, err := o.alertBody()
	if err != nil {
		return err
	}
	now := time.Now().Unix()
	return s.enqueuePush(ctx, tx, "order.paid", pushLiveActivity, map[string]any{
		"aps": map[string]any{
			"timestamp": now, "event": "start",
			"content-state":   map[string]any{"status": "Paid", "grandTotal": o.total, "itemCount": items, "trackingCode": nil},
			"attributes-type": "OrderActivityAttributes",
			"attributes":      map[string]any{"orderCode": o.code, "currency": o.currency},
			"alert":           map[string]any{"title": "New order", "body": body},
			"dismissal-date":  now + 8*3600},
		"orderCode": o.code})
}

// NotifySettled is the notification of an order paid through a gateway: event, confirmation e-mail, list enrolment and
// staff push. The e-mail is keyed by the order, so a second settlement path cannot send it twice.
func (s *Service) NotifySettled(ctx context.Context, tx *tenancy.Tx, orderID string) error {
	o, err := loadPaidOrder(ctx, tx, orderID)
	if err != nil {
		return err
	}
	if err := o.event(ctx, tx); err != nil {
		return err
	}
	if err := s.confirmAndEnrol(ctx, tx, o); err != nil {
		return err
	}
	if o.code == "" {
		return nil
	}
	return s.pushAlert(ctx, tx, o)
}

func (s *Service) confirmAndEnrol(ctx context.Context, tx *tenancy.Tx, o paidOrder) error {
	customer := normalizeEmail(deref(o.customerEmail))
	recipient := normalizeEmail(first(o.contact, deref(o.customerEmail)))
	if recipient == "" {
		return nil
	}
	name := ""
	if customer == recipient {
		name = strings.Join(nonEmpty(jsnum.Trim(deref(o.customerFirst)), jsnum.Trim(deref(o.customerLast))), " ")
	}
	if name == "" {
		name, _, _ = strings.Cut(recipient, "@")
	}
	details, apps, err := loadOrderDetails(ctx, tx, o.id)
	if err != nil {
		return err
	}
	from := s.storeSender(o.storeName, o.storeConfig, singleApp(apps))
	if _, err := EnqueueEmail(ctx, tx, Email{Kind: "order_confirmation", Recipient: recipient, From: from.from, DedupeKey: "order_confirmation:" + o.id,
		Message: from.orderConfirmation(o.code, o.total, o.currency, details)}); err != nil {
		return err
	}
	if !strings.Contains(recipient, "@") {
		return nil
	}
	meta, err := json.Marshal(map[string]string{"orderId": o.id, "orderCode": o.code})
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO subscriber (store_id, email, name, kind, topic, status, confirmed_at, source, meta)
		VALUES ($1, $2, $3, 'order', '', 'confirmed', now(), 'checkout', $4::text::jsonb) ON CONFLICT (store_id, email, kind, topic) DO NOTHING`,
		tx.StoreID(), recipient, name, string(meta))
	return err
}

func nonEmpty(parts ...string) []string {
	var out []string
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// NotifyCheckout is the notification of an order paid inside checkout itself (zero total, full gift card). Unlike
// NotifySettled it opens the purchase account, also starts a Live Activity, has no dedupe key and enrols nobody. The
// sender and links come from the environment only, so a store's own emailFrom, storefrontUrl and theme are not used;
// that is the source's behaviour, reported as a defect.
func (s *Service) NotifyCheckout(ctx context.Context, tx *tenancy.Tx, orderID, guestEmail string, items int64) error {
	o, err := loadPaidOrder(ctx, tx, orderID)
	if err != nil {
		return err
	}
	if err := o.event(ctx, tx); err != nil {
		return err
	}
	if err := s.BootstrapAccount(ctx, tx, orderID, o.customerID); err != nil {
		return err
	}
	if err := s.pushAlert(ctx, tx, o); err != nil {
		return err
	}
	if err := s.pushActivity(ctx, tx, o, items); err != nil {
		return err
	}
	recipient := guestEmail
	if o.customerEmail != nil {
		recipient = *o.customerEmail
	}
	if recipient = normalizeEmail(recipient); recipient == "" {
		return nil
	}
	details, apps, err := loadOrderDetails(ctx, tx, orderID)
	if err != nil {
		return err
	}
	app := singleApp(apps)
	from := sender{name: o.storeName, storefrontURL: first(appValue(s.cfg.StorefrontBy, app), s.cfg.StorefrontURL), from: first(appValue(s.cfg.FromByApp, app), s.cfg.SMTPFrom), theme: defaultTheme()}
	_, err = EnqueueEmail(ctx, tx, Email{Kind: "order_confirmation", Recipient: recipient, From: from.from,
		Message: from.orderConfirmation(o.code, o.total, o.currency, details)})
	return err
}

// LatePayment is money that settled on an order that can no longer be paid.
type LatePayment struct {
	OrderID, OrderCode string
	OrderState         orderstate.State
	Method, Currency   string
	ProviderRef        *string
	Amount             int64
}

// AlertLatePayment e-mails the operators once per order, reference and recipient.
func (s *Service) AlertLatePayment(ctx context.Context, tx *tenancy.Tx, p LatePayment) error {
	var name string
	var config json.RawMessage
	if err := tx.QueryRow(ctx, "SELECT name, config FROM store WHERE id = $1", tx.StoreID()).Scan(&name, &config); err != nil {
		return err
	}
	recipients, err := OperatorRecipients(ctx, tx, config)
	if err != nil {
		return err
	}
	storefront, ok := object(config)["storefrontUrl"].(string)
	if !ok {
		storefront = s.cfg.StorefrontURL
	}
	from := sender{name: name, storefrontURL: storefront, theme: defaultTheme()}
	ref := "none"
	if p.ProviderRef != nil {
		ref = *p.ProviderRef
	}
	for _, r := range recipients {
		if _, err := EnqueueEmail(ctx, tx, Email{Kind: "payment_after_cancel_alert", Recipient: r, From: s.cfg.SMTPFrom,
			DedupeKey: "payment_after_cancel:" + p.OrderID + ":" + ref + ":" + r, Message: from.paymentAfterCancelMessage(p, p.Currency)}); err != nil {
			return err
		}
	}
	return nil
}

// OperatorRecipients are the addresses in the store's notification settings, or else its owners and managers.
func OperatorRecipients(ctx context.Context, tx *tenancy.Tx, config json.RawMessage) ([]string, error) {
	settings := nested(object(config), "notifications")
	raw := settings["disputeEmail"]
	if raw == nil {
		raw = settings["operatorEmail"]
	}
	list, ok := raw.([]any)
	if !ok {
		list = []any{raw}
	}
	var out []string
	for _, v := range list {
		if s, _ := v.(string); strings.Contains(s, "@") {
			out = append(out, jsnum.Trim(s))
		}
	}
	if out = distinct(out); len(out) > 0 {
		return out[:min(len(out), 10)], nil
	}
	rows, err := tx.Query(ctx, `SELECT au.email FROM admin_user au JOIN admin_user_store aus ON aus.admin_user_id = au.id
		WHERE aus.store_id = $1 AND aus.role IN ('owner', 'manager') ORDER BY aus.role = 'owner' DESC, au.email LIMIT 10`, tx.StoreID())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return distinct(out), rows.Err()
}
