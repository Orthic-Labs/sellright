package payments

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/stripe"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/refunds"
	"github.com/Orthic-Labs/sellright/engine/internal/settlement"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Every Stripe intent of an order is a payment_attempt row with operation 'intent'. Its status:
//
//	open             minted, waiting for the shopper
//	action_required  waiting for the shopper's bank; it can still be cancelled
//	processing       money may move without the shopper: holds the order
//	failed           the last confirmation was declined; the intent can be used again
//	unknown          paid at Stripe but it could not be applied: holds the order
//	settled          recorded as a payment
//	cancelled        cancelled at Stripe
//
// ApplyIntent is the one place a snapshot of an intent changes an order, whether a webhook or a lookup brought it.

// IntentOutcome is what a snapshot did.
type IntentOutcome string

const (
	OutcomeSettled        IntentOutcome = "settled"
	OutcomeAlready        IntentOutcome = "already_settled"
	OutcomeAfterCancel    IntentOutcome = "after_cancel"
	OutcomeDuplicate      IntentOutcome = "duplicate"
	OutcomeVerifyFailed   IntentOutcome = "verify_failed"
	OutcomeHeld           IntentOutcome = "held"
	OutcomeActionRequired IntentOutcome = "action_required"
	OutcomeFailed         IntentOutcome = "failed"
	OutcomeCancelled      IntentOutcome = "cancelled"
	OutcomeOpen           IntentOutcome = "open"
	OutcomeIgnored        IntentOutcome = "ignored"
	OutcomeError          IntentOutcome = "error"
)

// money is true when the snapshot was of an intent that had been paid.
func (o IntentOutcome) money() bool {
	return slices.Contains([]IntentOutcome{OutcomeSettled, OutcomeAlready, OutcomeAfterCancel, OutcomeDuplicate, OutcomeVerifyFailed}, o)
}

// sweepable intents must be resolved at Stripe before their order may be cancelled.
const sweepable = "('open', 'failed', 'action_required')"

const byIntent = "provider_ref = $2 AND operation = 'intent' LIMIT 1 FOR UPDATE"

// trackIntent records an intent against its order, or returns the attempt that already does.
func trackIntent(ctx context.Context, tx *tenancy.Tx, orderID, intentID string, amount int64, currency string, mode gateway.Mode, source string) (*Attempt, error) {
	a, err := refunds.FindAttempt(ctx, tx, byIntent, intentID)
	if err != nil || a != nil {
		return a, err
	}
	b, err := jsonx.Marshal(map[string]string{"source": source})
	if err != nil {
		return nil, err
	}
	key := "stripe-pi:" + intentID
	if _, err := tx.Exec(ctx, `INSERT INTO payment_attempt (store_id, order_id, operation, method, account_id, mode, amount, currency, idempotency_key, fingerprint, status, provider_ref, context)
		VALUES ($1, $2, 'intent', 'stripe', 'stripe', $3, $4, $5, $6, $7, 'open', $8, $9::text::jsonb) ON CONFLICT DO NOTHING`, tx.StoreID(), orderID, string(mode), max(1, amount),
		strings.ToUpper(currency), key, hashHex(key), intentID, string(b)); err != nil {
		return nil, err
	}
	if a, err = refunds.FindAttempt(ctx, tx, byIntent, intentID); err == nil && a == nil {
		err = errors.New("stripe intent attempt missing after insert")
	}
	return a, err
}

const preMintPrefix = "stripe-pi-pending:"

func openPreMint(ctx context.Context, tx *tenancy.Tx, orderID, mintKey string, amount int64, currency string, mode gateway.Mode) (*Attempt, error) {
	key := preMintPrefix + mintKey
	if _, err := tx.Exec(ctx, `INSERT INTO payment_attempt (store_id, order_id, operation, method, account_id, mode, amount, currency, idempotency_key, fingerprint, status, context)
		VALUES ($1, $2, 'intent', 'stripe', 'stripe', $3, $4, $5, $6, $7, 'open', '{"source": "payment-intent", "preMint": true}'::jsonb) ON CONFLICT DO NOTHING`, tx.StoreID(), orderID,
		string(mode), max(1, amount), strings.ToUpper(currency), key, hashHex(key)); err != nil {
		return nil, err
	}
	a, err := refunds.FindAttempt(ctx, tx, "idempotency_key = $2 LIMIT 1 FOR UPDATE", key)
	if err == nil && (a == nil || a.OrderID != orderID) {
		err = errors.New("stripe pre-mint attempt is missing or belongs to another order")
	}
	return a, err
}

// bindPreMint gives the pre-mint row its intent. When another attempt already tracks the intent, which is what a repeated
// mint returns, the row never had one of its own and is closed in favour of the other.
func bindPreMint(ctx context.Context, tx *tenancy.Tx, rowID, orderID, intentID string) (*Attempt, error) {
	a, err := refunds.FindAttempt(ctx, tx, byIntent, intentID)
	if err != nil || a != nil && a.ID == rowID {
		return a, err
	}
	if a != nil {
		b, err := jsonx.Marshal(map[string]string{"superseded_by": a.ID})
		if err != nil {
			return nil, err
		}
		_, err = tx.Exec(ctx, "UPDATE payment_attempt SET status = 'cancelled', result = $3::text::jsonb, updated_at = $4 WHERE id = $1 AND store_id = $2 AND provider_ref IS NULL",
			rowID, tx.StoreID(), string(b), effects.Now())
		return a, err
	}
	n, err := tx.Exec(ctx, "UPDATE payment_attempt SET provider_ref = $3, updated_at = $4 WHERE id = $1 AND store_id = $2 AND provider_ref IS NULL AND order_id = $5",
		rowID, tx.StoreID(), intentID, effects.Now(), orderID)
	if err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, errors.New("stripe pre-mint attempt could not be bound")
	}
	return refunds.FindAttempt(ctx, tx, "id = $2", rowID)
}

// setIntent moves an attempt. A settled one never moves again, whatever order events arrive in.
func (s *Service) setIntent(ctx context.Context, tx *tenancy.Tx, a *Attempt, status string, paymentID *string, result map[string]any) error {
	if a.Status == "settled" && status != "settled" {
		return nil
	}
	var stored *string
	if result != nil {
		b, err := jsonx.Marshal(result)
		if err != nil {
			return err
		}
		text := string(b)
		stored = &text
	}
	if _, err := tx.Exec(ctx, `UPDATE payment_attempt SET status = $3, updated_at = $4, payment_id = coalesce($5, payment_id), result = coalesce($6::text::jsonb, result)
		WHERE id = $1 AND store_id = $2`, a.ID, tx.StoreID(), status, effects.Now(), paymentID, stored); err != nil {
		return err
	}
	if status != "cancelled" {
		return nil
	}
	// The provider confirmed that no money can come from this intent: a requested release of the order's holds may go on.
	o, err := findOrder(ctx, tx, "id = $2 LIMIT 1 FOR UPDATE", a.OrderID)
	if err != nil || o == nil || orderstate.ReconciliationRequired(o.metadata) {
		return err
	}
	_, err = s.Reservations.ReleaseOnProviderTerminal(ctx, tx, a.OrderID)
	return err
}

type intentPayment struct {
	id, state string
	amount    int64
}

func paymentOfIntent(ctx context.Context, tx *tenancy.Tx, intentID string) (*intentPayment, error) {
	var p intentPayment
	err := tx.QueryRow(ctx, "SELECT id::text, state::text, amount FROM payment WHERE store_id = $1 AND method = 'stripe' AND provider_ref = $2 LIMIT 1", tx.StoreID(), intentID).Scan(&p.id, &p.state, &p.amount)
	if tenancy.NoRows(err) {
		return nil, nil
	}
	return &p, err
}

func (p *intentPayment) in(st gateway.State) bool { return p != nil && p.state == string(st) }

// ApplyIntent applies a snapshot of an intent to the order its metadata names, in the caller's transaction. It never calls
// Stripe.
func (s *Service) ApplyIntent(ctx context.Context, tx *tenancy.Tx, pi stripe.Intent, mode gateway.Mode, actor string) (out IntentOutcome, st orderstate.State, err error) {
	code := pi.Metadata["orderCode"]
	if code == "" {
		return OutcomeIgnored, "", nil
	}
	planned, err := findOrder(ctx, tx, "code = $2 LIMIT 1", code)
	if err != nil || planned == nil {
		return OutcomeIgnored, "", err
	}
	err = s.Locker.WithLockedSetInTx(ctx, tx, orderSubject(planned.id), func(ctx context.Context, tx *tenancy.Tx, _ *locks.Held) (err error) {
		o, err := findOrder(ctx, tx, "code = $2 LIMIT 1 FOR UPDATE", code)
		if err != nil {
			return err
		}
		if o == nil {
			out = OutcomeIgnored
			return nil
		}
		out, st, err = s.applyIntent(ctx, tx, o, pi, mode, actor)
		return err
	})
	return out, st, err
}

func gatewayMode(mode gateway.Mode) map[string]any {
	return map[string]any{"gateway": map[string]any{"mode": mode}}
}

// chargeID is the id of the intent's charge. A looked-up intent carries the whole charge, which holds the payer's billing
// details; the source stores it as it is in two of the branches below. Only the id is kept here.
func chargeID(latest json.RawMessage) *string {
	if id := text(latest); id != "" {
		return &id
	}
	return null(text(fields(latest)["id"]))
}

func (s *Service) applyIntent(ctx context.Context, tx *tenancy.Tx, o *order, pi stripe.Intent, mode gateway.Mode, actor string) (IntentOutcome, orderstate.State, error) {
	fail := func(err error) (IntentOutcome, orderstate.State, error) { return "", "", err }
	quarantined := orderstate.ReconciliationRequired(o.metadata)
	currency, amount := o.currency, int64(0)
	if quarantined {
		currency = pi.Currency
	}
	if pi.Amount != nil {
		amount = *pi.Amount
	}
	a, err := trackIntent(ctx, tx, o.id, pi.ID, amount, currency, mode, "reconcile")
	if err != nil {
		return fail(err)
	}
	if a.OrderID != o.id {
		return OutcomeIgnored, o.state, nil
	}
	known, err := paymentOfIntent(ctx, tx, pi.ID)
	if err != nil {
		return fail(err)
	}
	status := deref(pi.Status)
	switch status {
	case "succeeded":
		out, st, err := s.applyPaid(ctx, tx, o, a, known, pi, amount, mode, actor, quarantined)
		if err != nil {
			return fail(err)
		}
		return out, st, nil
	case "requires_action":
		return OutcomeActionRequired, o.state, s.setIntent(ctx, tx, a, "action_required", nil, map[string]any{"status": status})
	case "processing", "requires_capture":
		return OutcomeHeld, o.state, s.setIntent(ctx, tx, a, "processing", nil, map[string]any{"status": status})
	case "canceled":
		if err := s.setIntent(ctx, tx, a, "cancelled", nil, map[string]any{"status": status}); err != nil {
			return fail(err)
		}
		if known.in(gateway.Pending) {
			if err := s.decline(ctx, tx, o, pi.ID, known.amount, "payment intent canceled", mode); err != nil {
				return fail(err)
			}
		}
		return OutcomeCancelled, o.state, nil
	}
	// A declined confirmation leaves the intent usable, so it stops holding the order and the shopper may try again. The
	// Declined payment row is what lets the order page say why.
	if status == "requires_payment_method" && (pi.LastPaymentError != nil || known.in(gateway.Pending)) {
		if err := s.setIntent(ctx, tx, a, "failed", nil, map[string]any{"status": status, "error": pi.LastPaymentError}); err != nil {
			return fail(err)
		}
		if o.state == orderstate.PendingPayment && !known.in(gateway.Settled) {
			reason := "payment failed"
			if pi.LastPaymentError != nil {
				reason = *pi.LastPaymentError
			}
			if known != nil {
				amount = known.amount
			}
			if err := s.decline(ctx, tx, o, pi.ID, amount, reason, mode); err != nil {
				return fail(err)
			}
		}
		return OutcomeFailed, o.state, nil
	}
	if a.Status != "failed" {
		if err := s.setIntent(ctx, tx, a, "open", nil, map[string]any{"status": status}); err != nil {
			return fail(err)
		}
	}
	return OutcomeOpen, o.state, nil
}

func (s *Service) decline(ctx context.Context, tx *tenancy.Tx, o *order, intentID string, amount int64, reason string, mode gateway.Mode) error {
	metadata, err := jsonx.Marshal(gatewayMode(mode))
	if err != nil {
		return err
	}
	_, err = s.Settlement.ApplyPayment(ctx, tx, settlement.PaymentApplication{OrderID: o.id, Method: string(gateway.Stripe), Amount: &amount,
		Result: gateway.PaymentResult{State: gateway.Declined, ProviderRef: &intentID, ErrorMessage: &reason, Metadata: metadata}})
	return err
}

func (s *Service) applyPaid(ctx context.Context, tx *tenancy.Tx, o *order, a *Attempt, known *intentPayment, pi stripe.Intent, amount int64, mode gateway.Mode, actor string, quarantined bool) (IntentOutcome, orderstate.State, error) {
	settle := func(result gateway.PaymentResult, amount int64) (settlement.PaymentApplied, error) {
		return s.Settlement.ApplyPayment(ctx, tx, settlement.PaymentApplication{OrderID: o.id, Method: string(gateway.Stripe), Amount: &amount, PaymentAttemptID: &a.ID, Result: result})
	}
	settled := func(metadata map[string]any) (gateway.PaymentResult, error) {
		b, err := jsonx.Marshal(metadata)
		return gateway.PaymentResult{State: gateway.Settled, ProviderRef: &pi.ID, Metadata: b}, err
	}
	paidID := func() (*string, error) {
		p, err := paymentOfIntent(ctx, tx, pi.ID)
		if err != nil || p == nil {
			return nil, err
		}
		return &p.id, nil
	}
	currency := strings.ToUpper(pi.Currency)
	if quarantined { // what the import owes is unknown, but the order and the currency must still match
		v := stripe.VerifyIntent(pi, o.code, amount, o.currency, mode)
		if v.State != gateway.Settled {
			seen := map[string]any{"id": pi.ID, "amount": pi.Amount, "currency": currency, "status": pi.Status}
			reason := verifyReason(v)
			if err := s.setIntent(ctx, tx, a, "unknown", nil, map[string]any{"state": "Settled", "verifyError": reason, "providerObservation": seen}); err != nil {
				return "", "", err
			}
			if a.Status == "unknown" {
				return OutcomeVerifyFailed, o.state, nil
			}
			return OutcomeVerifyFailed, o.state, s.RecordAlert(ctx, tx, Alert{Kind: VerifyFailed, Actor: actor, OrderID: &o.id, OrderCode: &o.code, ProviderRef: &pi.ID, Amount: pi.Amount, Currency: &currency,
				Detail: "Stripe captured this payment but it did not match the imported order (" + reason + "). It was not applied.",
				Data:   map[string]any{"orderState": o.state, "financialReconciliationRequired": true, "providerObservation": seen}})
		}
		metadata := gatewayMode(mode)
		metadata["latest_charge"], metadata["financialReconciliation"] = chargeID(pi.LatestCharge), map[string]string{"state": "required"}
		result, err := settled(metadata)
		if err != nil {
			return "", "", err
		}
		applied, err := settle(result, amount)
		if err != nil {
			return "", "", err
		}
		id, err := paidID()
		if err != nil {
			return "", "", err
		}
		out := OutcomeSettled
		if known.in(gateway.Settled) {
			out = OutcomeAlready
		}
		return out, applied.Order, s.setIntent(ctx, tx, a, "settled", id, map[string]any{"state": "Settled", "reconciliationRequired": true})
	}
	if known.in(gateway.Settled) {
		if err := s.setIntent(ctx, tx, a, "settled", &known.id, nil); err != nil {
			return "", "", err
		}
		result, err := settled(gatewayMode(mode))
		if err != nil {
			return "", "", err
		}
		applied, err := settle(result, known.amount)
		return OutcomeAlready, applied.Order, err
	}
	due := int64(0)
	if o.state == orderstate.PendingPayment || o.state == orderstate.Cancelled || o.state.InPaidLifecycle() {
		tender, err := s.Edits.PreparedTender(ctx, tx, o.id)
		if err != nil {
			return "", "", err
		}
		bound := false
		if tender != nil { // only the attempt the edit is bound to may pay for it
			id, err := boundAttempt(ctx, tx, o.id, tender.EditID, pi.ID)
			if err != nil {
				return "", "", err
			}
			bound = id != nil && *id == a.ID
		}
		if bound {
			due = tender.Amount
		} else if due, err = orderstate.AmountDue(ctx, tx, o.id, o.grandTotal); err != nil {
			return "", "", err
		}
	}
	if due > 0 {
		v := stripe.VerifyIntent(pi, o.code, due, o.currency, mode)
		if v.State == gateway.Settled {
			applied, err := settle(v, due)
			if err != nil {
				return "", "", err
			}
			id, err := paidID()
			if err != nil {
				return "", "", err
			}
			out := OutcomeSettled
			if o.state == orderstate.Cancelled { // the settlement raised the alert
				out = OutcomeAfterCancel
			}
			return out, applied.Order, s.setIntent(ctx, tx, a, "settled", id, map[string]any{"state": "Settled"})
		}
		// Captured money that does not match what the order owes, typically because the order changed after the intent was
		// minted. It is held and reported once, never dropped.
		if a.Status == "unknown" {
			return OutcomeVerifyFailed, o.state, nil
		}
		reason := verifyReason(v)
		if err := s.setIntent(ctx, tx, a, "unknown", nil, map[string]any{"state": "Settled", "verifyError": reason}); err != nil {
			return "", "", err
		}
		return OutcomeVerifyFailed, o.state, s.RecordAlert(ctx, tx, Alert{Kind: VerifyFailed, Actor: actor, OrderID: &o.id, OrderCode: &o.code, ProviderRef: &pi.ID, Amount: pi.Amount, Currency: &currency,
			Detail: "Stripe captured this payment but it did not match the order (" + reason + "). It was not applied.", Data: map[string]any{"amountDue": due, "orderState": o.state}})
	}
	// Money for an order that needs none: a second charge. It is recorded so that it can be refunded, and reported; nothing
	// is fulfilled for it and nothing is refunded by itself.
	id := newID()
	metadata := gatewayMode(mode)
	metadata["duplicate"], metadata["latest_charge"] = true, chargeID(pi.LatestCharge)
	b, err := jsonx.Marshal(metadata)
	if err != nil {
		return "", "", err
	}
	rec, err := s.Settlement.Record(ctx, tx, settlement.Operation{Kind: settlement.DuplicateCaptureRecorded, ID: id, Mutations: []settlement.Mutation{settlement.InsertPayments{Rows: []settlement.Payment{{
		ID: id, OrderID: o.id, Amount: amount, Method: string(gateway.Stripe), ProviderRef: &pi.ID, State: gateway.Settled, GatewayMode: gateway.Ptr(string(mode)), Currency: &currency, Metadata: b,
		ErrorMessage: gateway.Ptr("duplicate payment — order was already covered")}}}}})
	if err != nil {
		return "", "", err
	}
	paymentID := &id
	if !rec.Created {
		if paymentID, err = paidID(); err != nil {
			return "", "", err
		}
	}
	if err := s.setIntent(ctx, tx, a, "settled", paymentID, map[string]any{"state": "Settled", "duplicate": true}); err != nil || !rec.Created {
		return OutcomeDuplicate, o.state, err
	}
	was := string(o.state)
	if o.state == orderstate.PendingPayment {
		was = "covered"
	}
	return OutcomeDuplicate, o.state, s.RecordAlert(ctx, tx, Alert{Kind: DuplicatePayment, Actor: actor, OrderID: &o.id, OrderCode: &o.code, ProviderRef: &pi.ID, Amount: pi.Amount, Currency: &currency,
		Detail: "Stripe captured a second payment for an order that was already " + was + ". It was recorded as a duplicate; refund it from the order.", Data: map[string]any{"orderState": o.state}})
}

func verifyReason(r gateway.PaymentResult) string {
	if r.ErrorMessage != nil {
		return *r.ErrorMessage
	}
	return "verification failed"
}

// OrderRef names an order by id or by code.
type OrderRef struct{ ID, Code string }

// IntentResult is what a lookup of one intent did.
type IntentResult struct {
	IntentID string        `json:"intentId"`
	Outcome  IntentOutcome `json:"outcome"`
	Error    string        `json:"error,omitempty"`
}

// Discovery is the result of searching Stripe for intents this engine has no record of. Errors not empty means the
// answer is incomplete, which is never the same as "none".
type Discovery struct {
	Found  int            `json:"found"`
	Modes  []gateway.Mode `json:"modes"`
	Errors []string       `json:"errors"`
}

// Reconciled is the result of ReconcileOrder.
type Reconciled struct {
	Found     bool             `json:"found"`
	Code      string           `json:"code,omitempty"`
	State     orderstate.State `json:"state,omitempty"`
	Intents   []IntentResult   `json:"intents"`
	Discovery *Discovery       `json:"discovery,omitempty"`
}

func clip(err error, n int) string { return gateway.SliceUTF16(err.Error(), n) }

func (s *Service) discover(ctx context.Context, storeID, code string) (Discovery, error) {
	d := Discovery{Modes: []gateway.Mode{}, Errors: []string{}}
	for _, mode := range []gateway.Mode{gateway.Test, gateway.Live} {
		creds, err := s.Stripe.Resolve(ctx, storeID, mode)
		if err != nil {
			d.Errors = append(d.Errors, string(mode)+": credential lookup failed")
			continue
		}
		if !creds.Configured(mode) {
			continue
		}
		d.Modes = append(d.Modes, mode)
		intents, err := s.Stripe.SearchIntents(ctx, storeID, mode, code)
		if err != nil {
			d.Errors = append(d.Errors, string(mode)+": "+clip(err, 160))
			continue
		}
		if len(intents) == 0 {
			continue
		}
		n := 0
		err = s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
			n = 0
			o, err := findOrder(ctx, tx, "code = $2 LIMIT 1", code)
			if err != nil || o == nil {
				return err
			}
			for _, pi := range intents {
				amount := int64(0)
				if pi.Amount != nil {
					amount = *pi.Amount
				}
				a, err := trackIntent(ctx, tx, o.id, pi.ID, amount, o.currency, mode, "discovery")
				if err != nil {
					return err
				}
				if a.OrderID == o.id {
					n++
				}
			}
			return nil
		})
		if err != nil {
			return d, err
		}
		d.Found += n
	}
	return d, nil
}

// StripeDiscoverable reports whether intents of this store can exist and be searched for. A failed key lookup counts as
// yes, the careful answer.
func (s *Service) StripeDiscoverable(ctx context.Context, storeID string, config json.RawMessage) bool {
	if !gateway.Enabled(config, string(gateway.Stripe)) {
		return false
	}
	for _, mode := range []gateway.Mode{gateway.Test, gateway.Live} {
		if creds, err := s.Stripe.Resolve(ctx, storeID, mode); err != nil || creds.Configured(mode) {
			return true
		}
	}
	return false
}

func queryAttempts(ctx context.Context, tx *tenancy.Tx, where string, args ...any) ([]*Attempt, error) {
	rows, err := tx.Query(ctx, "SELECT "+refunds.AttemptColumns+" FROM payment_attempt WHERE store_id = $1 AND "+where, append([]any{tx.StoreID()}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Attempt
	for rows.Next() {
		var a Attempt
		if err := rows.Scan(a.Fields()...); err != nil {
			return nil, err
		}
		out = append(out, &a)
	}
	return out, rows.Err()
}

type tracked struct {
	order    *order
	attempts []*Attempt
	any      bool
}

func (s *Service) loadTracked(ctx context.Context, storeID string, ref OrderRef) (t tracked, err error) {
	err = s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		t = tracked{}
		if ref.ID != "" {
			t.order, err = findOrder(ctx, tx, "id = $2 LIMIT 1", ref.ID)
		} else {
			t.order, err = findOrder(ctx, tx, "code = $2 LIMIT 1", ref.Code)
		}
		if err != nil || t.order == nil {
			return err
		}
		// A settled intent is looked at again only while an edit is still waiting for it to be applied.
		if t.attempts, err = queryAttempts(ctx, tx, `order_id = $2 AND method = 'stripe' AND operation = 'intent' AND (status NOT IN ('settled', 'cancelled') OR status = 'settled' AND EXISTS (
			SELECT 1 FROM order_edit e WHERE e.store_id = payment_attempt.store_id AND e.order_id = payment_attempt.order_id
			AND e.settlement->>'phase' IN ('prepared', 'awaiting_refund', 'awaiting_tender', 'ready', 'failed') AND e.settlement->>'paymentAttemptId' = payment_attempt.id::text))`, t.order.id); err != nil {
			return err
		}
		return tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM payment_attempt WHERE store_id = $1 AND order_id = $2 AND operation = 'intent')", storeID, t.order.id).Scan(&t.any)
	})
	return t, err
}

// ReconcileOrder reads every unresolved intent of an order at Stripe and applies what it says. It is the way to a
// settlement when the webhook never came. With discover, an order without any tracked intent is searched for at Stripe.
func (s *Service) ReconcileOrder(ctx context.Context, storeID string, ref OrderRef, actor string, discover bool) (*Reconciled, error) {
	t, err := s.loadTracked(ctx, storeID, ref)
	if err != nil {
		return nil, err
	}
	out := &Reconciled{Intents: []IntentResult{}}
	if t.order == nil {
		return out, nil
	}
	out.Found, out.Code, out.State = true, t.order.code, t.order.state
	if t.order.state == orderstate.Refunded {
		return out, nil
	}
	if discover && !t.any {
		d, err := s.discover(ctx, storeID, t.order.code)
		if err != nil {
			return nil, err
		}
		out.Discovery = &d
		if d.Found > 0 {
			if t, err = s.loadTracked(ctx, storeID, ref); err != nil || t.order == nil {
				return nil, errors.Join(err, errors.New("order vanished"))
			}
		}
	}
	for _, a := range t.attempts {
		if deref(a.ProviderRef) == "" {
			continue
		}
		outcome, st, err := s.reconcileIntent(ctx, storeID, t.order, a, actor)
		r := IntentResult{IntentID: *a.ProviderRef, Outcome: outcome}
		if err != nil {
			s.Log.Warn("stripe intent reconcile failed", "attemptId", a.ID, "err", err)
			r.Outcome, r.Error = OutcomeError, err.Error()
		} else if st != "" {
			out.State = st
		}
		out.Intents = append(out.Intents, r)
	}
	return out, nil
}

func (s *Service) reconcileIntent(ctx context.Context, storeID string, o *order, a *Attempt, actor string) (out IntentOutcome, st orderstate.State, err error) {
	var durable *settlement.RecoveredEdit
	err = s.locked(ctx, storeID, o.code, func(ctx context.Context) error {
		return s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
			return s.Locker.WithLockedSetInTx(ctx, tx, orderSubject(o.id), func(ctx context.Context, tx *tenancy.Tx, _ *locks.Held) (err error) {
				durable, err = s.Settlement.RetryPreparedEdit(ctx, tx, o.id, settlement.EditMatch{PaymentAttemptID: a.ID, Method: string(gateway.Stripe)})
				return err
			})
		})
	})
	if err != nil {
		return "", "", err
	}
	if durable != nil {
		return OutcomeAlready, durable.Order, nil
	}
	if a.Status == "settled" {
		return "", "", errors.New("Settled edit tender requires reconciliation")
	}
	mode := attemptMode(a)
	pi, err := s.Stripe.RetrieveIntent(ctx, storeID, mode, *a.ProviderRef)
	if err != nil {
		return "", "", err
	}
	if err := readable(pi, *a.ProviderRef); err != nil {
		return "", "", err
	}
	s.observe(ctx, storeID, a.ID, deref(pi.Status))
	return s.applySnapshot(ctx, storeID, o.code, pi, mode, actor)
}

// readable refuses an answer that is not about this intent. Applied, it would read as an open, unpaid one.
func readable(pi stripe.Intent, id string) error {
	if pi.ID != id || pi.Amount == nil || pi.Currency == "" || deref(pi.Status) == "" {
		return errors.New("Stripe did not answer about this PaymentIntent")
	}
	return nil
}

func (s *Service) applySnapshot(ctx context.Context, storeID, code string, pi stripe.Intent, mode gateway.Mode, actor string) (out IntentOutcome, st orderstate.State, err error) {
	err = s.locked(ctx, storeID, code, func(ctx context.Context) error {
		return s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
			out, st, err = s.ApplyIntent(ctx, tx, pi, mode, actor)
			return err
		})
	})
	return out, st, err
}

func attemptMode(a *Attempt) gateway.Mode {
	if a.Mode == string(gateway.Live) {
		return gateway.Live
	}
	return gateway.Test
}

const (
	reconcileEvery = 5 * time.Second
	maxChecked     = 10_000
)

// ClaimReconcileSlot allows one shopper-driven Stripe lookup per order every five seconds, so a page that polls cannot
// flood Stripe. It caches nothing: every allowed call reads live state.
func (s *Service) ClaimReconcileSlot(storeID, orderID string) bool {
	key, now := storeID+":"+orderID, time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if last, ok := s.checked[key]; ok && now.Sub(last) < reconcileEvery {
		return false
	}
	if len(s.checked) > maxChecked {
		for k, t := range s.checked {
			if now.Sub(t) >= reconcileEvery {
				delete(s.checked, k)
			}
		}
	}
	s.checked[key] = now
	return true
}
