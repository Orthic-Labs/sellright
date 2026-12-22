// Package subscriptions follows Stripe Billing. A subscription is an order whose payment repeats: the first paid invoice
// settles the order, which issues the licence, and each later one extends it.
//
// This package decides what an invoice means. The money, and the effects it may have, are recorded by package
// settlement, once per invoice id: Stripe sends events more than once and in any order.
package subscriptions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/settlement"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Events handles Stripe's billing events. It is the webhook's Subscriptions.
type Events struct {
	settle *settlement.Service
	locker *locks.Locker
}

func NewEvents(settle *settlement.Service, locker *locks.Locker) (*Events, error) {
	if settle == nil || locker == nil {
		return nil, errors.New("subscriptions: a dependency is missing")
	}
	return &Events{settle, locker}, nil
}

const actor = "stripe:webhook"

func object(raw json.RawMessage) map[string]json.RawMessage {
	var m map[string]json.RawMessage
	_ = json.Unmarshal(raw, &m)
	return m
}

func text(raw json.RawMessage) *string {
	var s *string
	if json.Unmarshal(raw, &s) != nil {
		return nil
	}
	return s
}

// ref reads a reference: an id, or the object itself when Stripe expanded it.
func ref(raw json.RawMessage) *string {
	if s := text(raw); s != nil {
		return s
	}
	return text(object(raw)["id"])
}

func at(raw json.RawMessage, path ...string) json.RawMessage {
	for _, k := range path {
		raw = object(raw)[k]
	}
	return raw
}

func firstOf(raw json.RawMessage, list string) json.RawMessage {
	var rows []json.RawMessage
	_ = json.Unmarshal(at(raw, list, "data"), &rows)
	if len(rows) == 0 {
		return nil
	}
	return rows[0]
}

// date reads seconds since 1970; none and 0 are nil.
func date(raw json.RawMessage) *time.Time {
	var n *float64
	if json.Unmarshal(raw, &n) != nil || n == nil || *n == 0 {
		return nil
	}
	t := time.UnixMilli(int64(*n * 1000)).UTC()
	return &t
}

func value(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func or(a, b *string) *string {
	if a != nil {
		return a
	}
	return b
}

// row is our record of a subscription.
type row struct {
	id, stripeID             string
	order, license, customer *string
	stripeCustomer, price    *string
	periodEnd                *time.Time
}

func find(ctx context.Context, tx *tenancy.Tx, stripeID string) (*row, error) {
	r := row{stripeID: stripeID}
	err := tx.QueryRow(ctx, `SELECT id::text, order_id::text, license_id::text, customer_id::text, stripe_customer_id, price_id, current_period_end
		FROM subscription WHERE store_id = $1 AND stripe_subscription_id = $2 LIMIT 1`, tx.StoreID(), stripeID).Scan(&r.id, &r.order, &r.license, &r.customer, &r.stripeCustomer, &r.price, &r.periodEnd)
	if tenancy.NoRows(err) {
		return nil, nil
	}
	return &r, err
}

func orderByCode(ctx context.Context, tx *tenancy.Tx, code *string) (*string, error) {
	if value(code) == "" {
		return nil, nil
	}
	var id string
	err := tx.QueryRow(ctx, `SELECT id::text FROM "order" WHERE store_id = $1 AND code = $2 LIMIT 1`, tx.StoreID(), *code).Scan(&id)
	if tenancy.NoRows(err) {
		return nil, nil
	}
	return &id, err
}

func audit(ctx context.Context, tx *tenancy.Tx, action, stripeID string, data map[string]any) error {
	return effects.Audit(ctx, tx, actor, "subscription", stripeID, action, data)
}

// Handle applies one event in the webhook's transaction. object is the event's data.object, mode what its signature
// proved.
func (e *Events) Handle(ctx context.Context, tx *tenancy.Tx, eventType string, object json.RawMessage, mode gateway.Mode) error {
	switch eventType {
	case "checkout.session.completed":
		return checkoutCompleted(ctx, tx, object)
	case "invoice.paid":
		return e.invoicePaid(ctx, tx, object, mode)
	case "invoice.payment_failed":
		return invoiceFailed(ctx, tx, object)
	case "customer.subscription.updated":
		return updated(ctx, tx, object)
	case "customer.subscription.deleted":
		return deleted(ctx, tx, object)
	default:
		return fmt.Errorf("subscriptions: event %q is not a subscription event", eventType)
	}
}

// checkoutCompleted creates the subscription's row. The first invoice can come before this event and has made the row
// then; this fills in what is missing.
func checkoutCompleted(ctx context.Context, tx *tenancy.Tx, session json.RawMessage) error {
	id := value(ref(at(session, "subscription")))
	if id == "" { // a checkout that sold no subscription
		return nil
	}
	customer, stripeCustomer := text(at(session, "metadata", "customerId")), ref(at(session, "customer"))
	order, err := orderByCode(ctx, tx, text(at(session, "metadata", "orderCode")))
	if err != nil {
		return err
	}
	known, err := find(ctx, tx, id)
	if err != nil {
		return err
	}
	if known != nil {
		_, err = tx.Exec(ctx, "UPDATE subscription SET stripe_customer_id = $3, customer_id = $4, order_id = $5, updated_at = $6 WHERE id = $1 AND store_id = $2",
			known.id, tx.StoreID(), or(stripeCustomer, known.stripeCustomer), or(known.customer, customer), or(known.order, order), effects.Now())
	} else {
		_, err = tx.Exec(ctx, "INSERT INTO subscription (store_id, stripe_subscription_id, stripe_customer_id, customer_id, order_id, status) VALUES ($1, $2, $3, $4, $5, 'incomplete')",
			tx.StoreID(), id, stripeCustomer, customer, order)
	}
	if err != nil {
		return err
	}
	return audit(ctx, tx, "subscription_checkout_completed", id, map[string]any{"orderId": order, "stripeCustomerId": stripeCustomer})
}

// status maps Stripe's words to ours.
func status(stripe string) string {
	switch stripe {
	case "active", "trialing":
		return "active"
	case "past_due", "unpaid":
		return "past_due"
	case "canceled", "incomplete_expired":
		return "canceled"
	}
	return "incomplete"
}

func updated(ctx context.Context, tx *tenancy.Tx, sub json.RawMessage) error {
	id := value(text(at(sub, "id")))
	known, err := find(ctx, tx, id)
	if err != nil || known == nil {
		return err
	}
	var ending bool
	_ = json.Unmarshal(at(sub, "cancel_at_period_end"), &ending)
	state, end := status(value(text(at(sub, "status")))), date(at(sub, "current_period_end"))
	if end == nil {
		end = known.periodEnd
	}
	if _, err := tx.Exec(ctx, "UPDATE subscription SET status = $3, cancel_at_period_end = $4, current_period_end = $5, price_id = $6, updated_at = $7 WHERE id = $1 AND store_id = $2",
		known.id, tx.StoreID(), state, ending, end, or(text(at(firstOf(sub, "items"), "price", "id")), known.price), effects.Now()); err != nil {
		return err
	}
	return audit(ctx, tx, "subscription_updated", id, map[string]any{"status": state, "cancelAtPeriodEnd": ending})
}

// deleted ends the subscription. The licence is left to run out: it is paid until its own end.
func deleted(ctx context.Context, tx *tenancy.Tx, sub json.RawMessage) error {
	return mark(ctx, tx, value(text(at(sub, "id"))), "canceled", "subscription_canceled", map[string]any{})
}

// invoiceFailed marks the subscription past due. Stripe tries again, so the licence is not touched.
func invoiceFailed(ctx context.Context, tx *tenancy.Tx, invoice json.RawMessage) error {
	return mark(ctx, tx, value(ref(at(invoice, "subscription"))), "past_due", "subscription_payment_failed", map[string]any{"invoiceId": text(at(invoice, "id"))})
}

func mark(ctx context.Context, tx *tenancy.Tx, id, state, action string, data map[string]any) error {
	known, err := find(ctx, tx, id)
	if err != nil || known == nil {
		return err
	}
	if _, err := tx.Exec(ctx, "UPDATE subscription SET status = $3, updated_at = $4 WHERE id = $1 AND store_id = $2", known.id, tx.StoreID(), state, effects.Now()); err != nil {
		return err
	}
	return audit(ctx, tx, action, id, data)
}

// invoice is a paid invoice.
type invoice struct {
	id, account           string
	mode                  gateway.Mode
	reason, currency      *string // currency in capitals
	intent                *string
	paid                  *int64
	paidAt                *time.Time
	price                 *string
	periodEnd             *time.Time
	customer              *string
	orderCode, customerOf *string // from the metadata we gave the subscription
}

func readInvoice(raw json.RawMessage, mode gateway.Mode) (invoice, error) {
	line := firstOf(raw, "lines")
	i := invoice{id: value(text(at(raw, "id"))), account: "default", mode: mode, reason: text(at(raw, "billing_reason")), currency: text(at(raw, "currency")), intent: ref(at(raw, "payment_intent")),
		paidAt: date(at(raw, "status_transitions", "paid_at")), price: text(at(line, "price", "id")), periodEnd: date(at(line, "period", "end")), customer: ref(at(raw, "customer")),
		orderCode: text(at(raw, "subscription_details", "metadata", "orderCode")), customerOf: text(at(raw, "subscription_details", "metadata", "customerId"))}
	if i.id == "" {
		return i, errors.New("stripe invoice without an id")
	}
	if i.currency != nil {
		up := strings.ToUpper(*i.currency)
		i.currency = &up
	}
	if amount := at(raw, "amount_paid"); amount != nil && json.Unmarshal(amount, &i.paid) != nil {
		return i, errors.New("stripe invoice with an unreadable amount")
	}
	return i, nil
}

func (i invoice) ref() string {
	if i.intent != nil {
		return *i.intent
	}
	return i.id
}

func (i invoice) amount() int64 {
	if i.paid == nil {
		return 0
	}
	return *i.paid
}

func (e *Events) invoicePaid(ctx context.Context, tx *tenancy.Tx, raw json.RawMessage, mode gateway.Mode) error {
	id := value(ref(at(raw, "subscription")))
	if id == "" {
		return nil
	}
	i, err := readInvoice(raw, mode)
	if err != nil {
		return err
	}
	sub, err := find(ctx, tx, id)
	if err != nil {
		return err
	}
	if sub == nil { // the invoice came before the checkout event
		order, err := orderByCode(ctx, tx, i.orderCode)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "INSERT INTO subscription (store_id, stripe_subscription_id, stripe_customer_id, customer_id, order_id, price_id, status) VALUES ($1, $2, $3, $4, $5, $6, 'incomplete')",
			tx.StoreID(), id, i.customer, i.customerOf, order, i.price); err != nil {
			return err
		}
		if sub, err = find(ctx, tx, id); err != nil {
			return err
		}
		if err := audit(ctx, tx, "subscription_created_from_invoice", id, map[string]any{"orderId": order}); err != nil {
			return err
		}
	}
	// The order and the licence are locked before any row is read for update. The effects of the invoice, which run inside,
	// find them locked; taking the licence after the order would invert the lock order.
	var subjects []locks.Subject
	if sub.order != nil {
		subjects = append(subjects, locks.OrderSubject{OrderID: *sub.order})
	}
	if sub.license != nil {
		subjects = append(subjects, locks.CheckoutSubject{SourceLicenseID: *sub.license})
		// A licence can belong to another order than the subscription, or the subscription can have none.
		var owner *string
		if err := tx.QueryRow(ctx, "SELECT order_id::text FROM license WHERE id = $1 AND store_id = $2", *sub.license, tx.StoreID()).Scan(&owner); err != nil && !tenancy.NoRows(err) {
			return err
		}
		if owner != nil {
			subjects = append(subjects, locks.OrderSubject{OrderID: *owner})
		}
	}
	if err := e.locker.WithLockedSetInTx(ctx, tx, subjects, func(ctx context.Context, tx *tenancy.Tx, _ *locks.Held) error { return e.record(ctx, tx, *sub, i) }); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, "UPDATE subscription SET status = 'active', current_period_end = $3, price_id = $4, updated_at = $5 WHERE id = $1 AND store_id = $2",
		sub.id, tx.StoreID(), i.periodEnd, or(i.price, sub.price), effects.Now())
	return err
}

type order struct {
	id, code, currency string
	state              orderstate.State
	total              int64
	customer           *string
	metadata           json.RawMessage
}

func loadOrder(ctx context.Context, tx *tenancy.Tx, id *string) (*order, error) {
	if id == nil {
		return nil, nil
	}
	o := order{id: *id}
	var state string
	err := tx.QueryRow(ctx, `SELECT code, currency, state::text, grand_total, customer_id::text, metadata FROM "order" WHERE id = $1 AND store_id = $2 LIMIT 1 FOR UPDATE`, *id, tx.StoreID()).
		Scan(&o.code, &o.currency, &state, &o.total, &o.customer, &o.metadata)
	if tenancy.NoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	o.state, err = orderstate.Parse(state)
	return &o, err
}

// unresolved is a history that knows nothing, so that only Stripe's own reason classifies an invoice.
type unresolved struct{ settlement.LocalInvoiceHistory }

func (unresolved) InitialInvoice(context.Context, *tenancy.Tx, settlement.InvoiceKey) (settlement.InitialInvoice, error) {
	return settlement.InitialUnresolved, nil
}

// classOfReason is the class Stripe's billing_reason states, or Unresolved.
func classOfReason(ctx context.Context, tx *tenancy.Tx, reason *string) (settlement.Classification, error) {
	c, _, err := settlement.ClassifyInvoice(ctx, tx, unresolved{}, settlement.InvoiceKey{}, reason)
	return c, err
}

const reconciliationRequired = "imported_financial_reconciliation_required"

func rawJSON(pairs map[string]any) (json.RawMessage, error) { return jsonx.Marshal(pairs) }

// record writes the invoice's one operation. The first sight of an invoice decides what it was for, and that is stored;
// every later one changes nothing. So a first invoice that is sent again after the licence was linked is not taken for
// a renewal.
func (e *Events) record(ctx context.Context, tx *tenancy.Tx, sub row, i invoice) error {
	var stored *string
	err := tx.QueryRow(ctx, "SELECT classification FROM settlement_operation WHERE store_id = $1 AND operation_kind = 'stripe_invoice_paid' AND operation_id = $2 LIMIT 1", tx.StoreID(), i.id).Scan(&stored)
	if err == nil {
		seen, err := classOfReason(ctx, tx, i.reason)
		if err != nil || seen == settlement.Unresolved || stored == nil || string(seen) == *stored {
			return err
		}
		return audit(ctx, tx, "settlement_classification_replayed", sub.stripeID, map[string]any{"invoiceId": i.id, "stored": *stored, "observed": seen})
	}
	if !tenancy.NoRows(err) {
		return err
	}
	o, err := loadOrder(ctx, tx, sub.order)
	if err != nil {
		return err
	}
	op := settlement.Operation{Kind: settlement.StripeInvoicePaid, ID: i.id, Provider: &settlement.ProviderFact{Account: i.account, Mode: i.mode, Ref: i.ref()}, OrderID: value(sub.order)}
	if o != nil && orderstate.ReconciliationRequired(o.metadata) {
		return e.quarantined(ctx, tx, sub, i, o, op)
	}
	key := settlement.InvoiceKey{AccountID: i.account, Mode: i.mode, InvoiceID: i.id, SubscriptionID: sub.stripeID, LicenceLinked: sub.license != nil}
	if sub.order != nil {
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM settlement_operation WHERE store_id = $1 AND operation_kind = 'stripe_invoice_paid' AND classification = 'first_cycle' AND order_id = $2)`,
			tx.StoreID(), *sub.order).Scan(&key.PriorFirstCycle); err != nil {
			return err
		}
	}
	class, hold, err := settlement.ClassifyInvoice(ctx, tx, e.settle.History, key, i.reason)
	if err != nil {
		return err
	}
	if class == settlement.Renewal && !key.LicenceLinked && !key.PriorFirstCycle { // nothing to extend yet: this one issues
		class, hold = settlement.FirstCycle, ""
	}
	op.Class = class
	decision, err := e.settle.History.Disposition(ctx, tx, key, class)
	if err != nil {
		return err
	}
	if decision.Disposition == settlement.DispositionPendingAtFrontier || decision.Entitlement == settlement.EntitlementDefer || decision.Money == settlement.MoneyDefer {
		return nil // it is recorded when it comes again under the engine that owns it
	}
	w := writer{e, sub, i, o, op, decision}
	switch {
	case decision.Disposition != settlement.DispositionNew:
		return w.historical(ctx, tx)
	case class == settlement.Unresolved:
		w.op.Disposition = "unresolved"
		if hold == "" {
			hold = "unresolved"
		}
		w.op.Effects = w.review(hold)
		_, err := e.settle.Record(ctx, tx, w.op)
		return err
	case class == settlement.FirstCycle:
		return w.firstCycle(ctx, tx)
	case class == settlement.Renewal:
		return w.renewal(ctx, tx)
	case class == settlement.Adjustment:
		return w.adjustment(ctx, tx, hold)
	}
	return fmt.Errorf("unknown invoice classification %q", string(class))
}

// quarantined records money that arrived for an imported order whose history was never reconciled. Only the journal gets
// it: the order must not move on figures nobody checked.
func (e *Events) quarantined(ctx context.Context, tx *tenancy.Tx, sub row, i invoice, o *order, op settlement.Operation) (err error) {
	if op.Class, err = classOfReason(ctx, tx, i.reason); err != nil {
		return err
	}
	op.Disposition = reconciliationRequired
	if i.paid != nil {
		disposition := reconciliationRequired
		metadata, err := rawJSON(map[string]any{"financialReconciliation": "required", "amountPaid": *i.paid})
		if err != nil {
			return err
		}
		op.Mutations = []settlement.Mutation{settlement.RecordInvoicePayment{Row: settlement.InvoicePayment{OrderID: &o.id, AccountID: i.account, Mode: i.mode, SubscriptionID: sub.stripeID, InvoiceID: i.id,
			ProviderRef: i.ref(), Amount: *i.paid, Currency: i.currency, State: gateway.Settled, PaidAt: i.paidAt, BillingReason: i.reason, Origin: "live", Disposition: &disposition, Metadata: metadata}}}
	}
	_, err = e.settle.Record(ctx, tx, op)
	return err
}

// writer records one classified invoice.
type writer struct {
	*Events
	sub      row
	i        invoice
	o        *order
	op       settlement.Operation
	decision settlement.InvoiceDecision
}

// review asks a person to look. The other engine also stores the invoice, its class, its disposition and the
// subscription in the task; settlement.AdminReviewPayload has no fields for them yet.
func (w *writer) review(reason string) []settlement.EffectRequest {
	return []settlement.EffectRequest{{Payload: settlement.AdminReviewPayload{Reason: reason}}}
}

// orderless is the journal row of money that has no order to belong to.
func (w *writer) orderless(extra map[string]any, origin string) (settlement.Mutation, error) {
	facts := map[string]any{"orphan": true, "reason": "no_backing_order"}
	for k, v := range extra {
		facts[k] = v
	}
	metadata, err := rawJSON(facts)
	disposition := string(w.decision.Disposition)
	r := settlement.InvoicePayment{OrderID: w.sub.order, AccountID: w.i.account, Mode: w.i.mode, SubscriptionID: w.sub.stripeID, InvoiceID: w.i.id, ProviderRef: w.i.ref(), Amount: w.i.amount(),
		Currency: w.i.currency, State: gateway.Settled, PaidAt: w.i.paidAt, BillingReason: w.i.reason, Origin: origin, Disposition: &disposition, Metadata: metadata}
	if w.decision.FrontierID != "" {
		r.FrontierID = &w.decision.FrontierID
	}
	return settlement.RecordInvoicePayment{Row: r}, err
}

// payment is the ledger row on the order.
func (w *writer) payment(facts map[string]any, mode, currency *string, at *time.Time) (settlement.Mutation, error) {
	facts["stripeInvoiceId"] = w.i.id
	metadata, err := rawJSON(facts)
	reference := w.i.ref()
	return settlement.InsertPayments{Rows: []settlement.Payment{{OrderID: w.o.id, Amount: w.i.amount(), Method: string(gateway.Stripe), ProviderRef: &reference, State: gateway.Settled,
		GatewayMode: mode, Currency: currency, Metadata: metadata, CreatedAt: at}}}, err
}

func (w *writer) currency() *string {
	if w.i.currency != nil {
		return w.i.currency
	}
	return &w.o.currency
}

// historical records an invoice from before this engine took over, as the history says. It never causes an effect.
func (w *writer) historical(ctx context.Context, tx *tenancy.Tx) error {
	w.op.Disposition = string(w.decision.Disposition)
	var m settlement.Mutation
	var err error
	switch money := w.decision.Money; {
	case money == settlement.MoneyRecordOrderPayment && w.o != nil:
		mode := string(w.i.mode)
		facts := map[string]any{"billing_reason": w.i.reason, "backfilled": true, "disposition": w.decision.Disposition, "frontier": nil}
		if w.decision.FrontierID != "" {
			facts["frontier"] = w.decision.FrontierID
		}
		m, err = w.payment(facts, &mode, w.currency(), w.i.paidAt)
	case money == settlement.MoneyRecordOrderless, money == settlement.MoneyRecordOrderPayment:
		m, err = w.orderless(nil, "historical_backfill")
	}
	if err != nil {
		return err
	}
	if m != nil {
		w.op.Mutations = []settlement.Mutation{m}
	}
	switch w.decision.Disposition {
	case settlement.DispositionApplied, settlement.DispositionIgnored, settlement.DispositionVoided:
	default:
		reason := w.decision.Reason
		if reason == "" {
			reason = string(w.decision.Disposition)
		}
		w.op.Effects = w.review(reason)
	}
	_, err = w.settle.Record(ctx, tx, w.op)
	return err
}

// firstCycle settles the order the subscription began with. It becomes paid only when what Stripe collected covers what
// is still owed: a trial's first invoice can be zero. The payment is booked at what was collected, never at the order's
// total.
func (w *writer) firstCycle(ctx context.Context, tx *tenancy.Tx) error {
	i, o := w.i, w.o
	if o == nil {
		if err := audit(ctx, tx, "subscription_invoice_no_order", w.sub.stripeID, map[string]any{"invoiceId": i.id}); err != nil {
			return err
		}
		if w.decision.Money != settlement.MoneyHold && w.decision.Money != settlement.MoneyNone {
			m, err := w.orderless(nil, "live")
			if err != nil {
				return err
			}
			w.op.Mutations = []settlement.Mutation{m}
		}
		w.op.Effects = w.review("first-cycle invoice has no backing order")
		_, err := w.settle.Record(ctx, tx, w.op)
		return err
	}
	due, err := orderstate.AmountDue(ctx, tx, o.id, o.total)
	if err != nil {
		return err
	}
	payable, err := orderstate.CanTransition(o.state, orderstate.Paid)
	if err != nil {
		return err
	}
	left := due - i.amount()
	pays, balance, mismatch := payable && left <= 0, !payable && o.state.InPaidLifecycle() && left >= 0, i.amount() != o.total
	now := effects.Now()
	paid, err := w.payment(map[string]any{"amountPaid": i.paid}, nil, &o.currency, nil)
	if err != nil {
		return err
	}
	w.op.OrderID, w.op.Mutations = o.id, []settlement.Mutation{paid}
	// In every case the subscription is tied to the order's licence; only an order that becomes paid now issues one.
	link := settlement.LicenseIssuePayload{OrderID: o.id, CustomerID: o.customer, PaidAt: settlement.ISO(now),
		Link: &settlement.SubscriptionLink{OperationKind: string(settlement.StripeInvoicePaid), OperationID: i.id, StripeSubscriptionID: w.sub.stripeID}}
	if !pays {
		link.Issue = new(bool)
	}
	w.op.Effects = []settlement.EffectRequest{{Payload: link}}
	switch {
	case pays:
		w.op.Mutations = append(w.op.Mutations, settlement.PayOrder{OrderID: o.id, PlacedAt: now})
		w.op.Effects = append(w.op.Effects, settlement.PaidOrderEffects(settlement.PaidOrder{OrderID: o.id, CustomerID: o.customer, PaidAt: now, Variant: settlement.Settle})[1:]...)
	case balance:
		more := settlement.EditBalanceEffects(o.id, o.customer, true, "", now)
		if left != 0 { // new licences wait until the balance is cleared
			more = slices.DeleteFunc(more, func(r settlement.EffectRequest) bool { return r.Payload.Kind() == settlement.EditReconcile })
		}
		w.op.Effects = append(w.op.Effects, more...)
	}
	if mismatch {
		w.op.Effects = append(w.op.Effects, w.review("first-cycle invoice amount differs from the order total")...)
	}
	recorded, err := w.settle.Record(ctx, tx, w.op)
	if err != nil || !recorded.Created {
		return err
	}
	if balance {
		data, err := rawJSON(map[string]any{"amount": i.amount(), "method": gateway.Stripe, "providerRef": i.ref()})
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO audit_log (store_id, actor, entity, entity_id, action, from_state, to_state, data) VALUES ($1, 'system:settle', 'order', $2, 'balance_payment', $3, $3, $4::text::jsonb)`,
			tx.StoreID(), o.id, string(o.state), string(data)); err != nil {
			return err
		}
	}
	if mismatch {
		if err := audit(ctx, tx, "subscription_amount_mismatch", w.sub.stripeID, map[string]any{"invoiceId": i.id, "amountPaid": i.amount(), "grandTotal": o.total, "orderHeldUnpaid": !pays && payable}); err != nil {
			return err
		}
	}
	if payable || balance {
		return nil
	}
	reference := i.ref() // money on an order that can no longer be paid: a person has to hear of it
	return w.settle.RecordLatePayment(ctx, tx, effects.LatePayment{OrderID: o.id, OrderCode: o.code, OrderState: o.state, Method: string(gateway.Stripe), Currency: o.currency, ProviderRef: &reference, Amount: i.amount()})
}

func (w *writer) renewal(ctx context.Context, tx *tenancy.Tx) (err error) {
	var m settlement.Mutation
	if w.o != nil {
		m, err = w.payment(map[string]any{"renewal": true}, nil, nil, nil)
	} else {
		m, err = w.orderless(map[string]any{"renewal": true}, "live")
	}
	if err != nil {
		return err
	}
	w.op.Mutations = []settlement.Mutation{m}
	w.op.Effects = []settlement.EffectRequest{{Payload: settlement.LicenseExtendPayload{StripeSubscriptionID: w.sub.stripeID, InvoiceID: w.i.id, NoOrder: w.o == nil}}}
	recorded, err := w.settle.Record(ctx, tx, w.op)
	if err != nil || w.o == nil || !recorded.Created || recorded.PaymentID != "" {
		return err
	}
	// Another invoice already carried this payment reference, so the ledger has the money once.
	return audit(ctx, tx, "subscription_renewal_payment_duplicate", w.sub.stripeID, map[string]any{"invoiceId": w.i.id, "providerRef": w.i.ref()})
}

// adjustment records money for a change of plan, a proration or a manual invoice. It buys no time.
func (w *writer) adjustment(ctx context.Context, tx *tenancy.Tx, hold string) error {
	if err := audit(ctx, tx, "subscription_invoice_adjustment", w.sub.stripeID, map[string]any{"invoiceId": w.i.id, "billingReason": w.i.reason}); err != nil {
		return err
	}
	var m settlement.Mutation
	var err error
	if w.o != nil {
		mode := string(w.i.mode)
		m, err = w.payment(map[string]any{"adjustment": true}, &mode, w.currency(), nil)
	} else {
		m, err = w.orderless(map[string]any{"adjustment": true}, "live")
	}
	if err != nil {
		return err
	}
	w.op.Mutations = []settlement.Mutation{m}
	if hold != "" {
		w.op.Effects = w.review(hold)
	}
	_, err = w.settle.Record(ctx, tx, w.op)
	return err
}
