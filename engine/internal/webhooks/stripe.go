// Package webhooks receives Stripe's events: payments, refunds made at Stripe's dashboard, and disputes.
//
// An event is acknowledged only when it was processed, had been processed, or can never be. Everything else is answered
// 5xx, because Stripe then delivers it again: a store that cannot be found yet, a refund that came before its payment, a
// database that is busy. The event id is claimed in the transaction that does the work, so a crash leaves neither half.
package webhooks

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/disputes"
	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/stripe"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/payments"
	"github.com/Orthic-Labs/sellright/engine/internal/ratelimit"
	"github.com/Orthic-Labs/sellright/engine/internal/refunds"
	"github.com/Orthic-Labs/sellright/engine/internal/refunds/mail"
	"github.com/Orthic-Labs/sellright/engine/internal/reservation"
	"github.com/Orthic-Labs/sellright/engine/internal/settlement"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Subscriptions handles Stripe Billing events in the claim's transaction, which holds the locks of the subscription's
// order and licence. object is the event's data.object.
type Subscriptions interface {
	Handle(ctx context.Context, tx *tenancy.Tx, eventType string, object json.RawMessage, mode gateway.Mode) error
}

// Deps are the collaborators. StockChanged and Subscriptions may be nil; without Subscriptions their events are answered
// 503, so that Stripe keeps them for an engine that serves them.
type Deps struct {
	DB            *tenancy.DB
	Locker        *locks.Locker
	Stripe        *stripe.Service
	Env           stripe.EnvCreds
	Payments      *payments.Service
	Refunds       *refunds.Service
	Disputes      *disputes.Service
	Settlement    *settlement.Service
	Reservations  *reservation.Service
	Mail          *mail.Service
	Limiter       *ratelimit.Limiter
	ClientIP      func(*http.Request) string
	Subscriptions Subscriptions
	Log           *slog.Logger
	StockChanged  func(storeSlug string)
}

type Service struct{ Deps }

func New(d Deps) (*Service, error) {
	if d.DB == nil || d.Locker == nil || d.Stripe == nil || d.Payments == nil || d.Refunds == nil || d.Disputes == nil || d.Settlement == nil || d.Reservations == nil || d.Mail == nil ||
		d.Limiter == nil || d.ClientIP == nil || d.Log == nil {
		return nil, errors.New("webhooks: a dependency is missing")
	}
	return &Service{d}, nil
}

func plain(w http.ResponseWriter, status int, message string) error {
	return httpx.WriteJSON(w, status, map[string]string{"error": message})
}

func acknowledge(w http.ResponseWriter) error {
	return httpx.WriteJSON(w, http.StatusOK, map[string]bool{"received": true})
}

func subscriptionEvent(kind string) bool {
	switch kind {
	case "checkout.session.completed", "invoice.paid", "invoice.payment_failed", "customer.subscription.updated", "customer.subscription.deleted":
		return true
	}
	return false
}

func object(raw json.RawMessage) map[string]json.RawMessage {
	var m map[string]json.RawMessage
	_ = json.Unmarshal(raw, &m)
	return m
}

func text(raw json.RawMessage) string {
	var s string
	_ = json.Unmarshal(raw, &s)
	return s
}

func path(raw json.RawMessage, keys ...string) json.RawMessage {
	for _, k := range keys {
		raw = object(raw)[k]
	}
	return raw
}

// refID reads a reference that is an id or, when expanded, an object with one.
func refID(raw json.RawMessage) string {
	if s := text(raw); s != "" {
		return s
	}
	return text(object(raw)["id"])
}

func number(raw json.RawMessage) *int64 {
	var n *int64
	if json.Unmarshal(raw, &n) != nil {
		return nil
	}
	return n
}

var modes = []gateway.Mode{gateway.Test, gateway.Live}

// StripeWebhook is POST /v1/webhooks/stripe.
func (s *Service) StripeWebhook(w http.ResponseWriter, r *http.Request) error {
	if r.ContentLength > stripe.WebhookBodyLimit {
		return plain(w, http.StatusRequestEntityTooLarge, "payload too large")
	}
	header, _ := auth.Header(r, "Stripe-Signature")
	switch stripe.PrecheckSignature(header, time.Now()) { // costs no database read
	case stripe.OK:
	case stripe.Absent:
		return plain(w, http.StatusBadRequest, "missing signature")
	default:
		return plain(w, http.StatusBadRequest, "bad signature")
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, stripe.WebhookBodyLimit+1))
	if err != nil {
		return err
	}
	if len(body) > stripe.WebhookBodyLimit {
		return plain(w, http.StatusRequestEntityTooLarge, "payload too large")
	}
	var event *stripe.Event
	var mode gateway.Mode
	signer := "" // the store whose own secret signed; "" for the deployment's
	verify := func(secret gateway.Credential, m gateway.Mode) bool {
		if secret == "" {
			return false
		}
		e, err := stripe.VerifyWebhook(body, header, secret, time.Now())
		if err != nil {
			return false
		}
		event, mode = &e, m
		return true
	}
	for _, m := range modes {
		if verify(s.Env.For(m).WebhookSecret, m) {
			break
		}
	}
	outage := false
	peer := s.ClientIP(r)
	if event == nil {
		wait, err := s.Limiter.WebhookSignatureRetryAfter(r.Context(), "stripe", peer)
		if err != nil {
			return err
		}
		if wait > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(wait))
			return plain(w, http.StatusTooManyRequests, "bad signature")
		}
		stores, err := s.DB.Stores(r.Context())
		if err != nil {
			return err
		}
	search:
		for _, st := range stores {
			for _, m := range modes {
				secret, err := s.Stripe.StoredWebhookSecret(r.Context(), st.ID, m)
				if err != nil { // an outage is not a verdict on the signature
					outage = true
					continue
				}
				if verify(secret, m) {
					signer = st.ID
					break search
				}
			}
		}
	}
	if event == nil && outage {
		return plain(w, http.StatusServiceUnavailable, "secret lookup unavailable — retry")
	}
	if event == nil {
		if err := s.Limiter.RecordWebhookSignatureFailure(r.Context(), "stripe", peer); err != nil {
			s.Log.Warn("webhook signature failure not counted", "err", err)
		}
		return plain(w, http.StatusBadRequest, "bad signature")
	}
	ctx := context.WithoutCancel(r.Context())
	storeID, err := s.storeOf(ctx, *event, mode)
	if err != nil {
		return err
	}
	if storeID == "" {
		return plain(w, http.StatusServiceUnavailable, "tenant unresolved — retry")
	}
	if signer != "" && signer != storeID {
		// A store's secret proves who signed, not whom the event is about. Whoever holds one store's secret must not settle or
		// refund another store's orders with it. Sending it again cannot help, so it is acknowledged, and the signer is told.
		err := s.DB.WithStore(ctx, signer, func(ctx context.Context, tx *tenancy.Tx) error {
			return effects.Audit(ctx, tx, "system:webhook", "store_secret", "stripe:webhookSecret", "cross_tenant_signature_rejected",
				map[string]any{"eventId": event.ID, "eventType": event.Type, "verifiedStoreId": signer, "resolvedStoreId": storeID})
		})
		if err != nil {
			s.Log.Error("cross-tenant webhook audit failed", "err", err)
		}
		return acknowledge(w)
	}
	if subscriptionEvent(event.Type) && s.Subscriptions == nil {
		return plain(w, http.StatusServiceUnavailable, "subscription events are not served — retry")
	}
	if err := s.process(ctx, storeID, *event, mode); err != nil {
		return err
	}
	return acknowledge(w)
}

// storeOf finds the event's store: from the metadata the engine put on the object, or from the payment or subscription it
// names. "" means it is not known yet.
func (s *Service) storeOf(ctx context.Context, e stripe.Event, mode gateway.Mode) (string, error) {
	valid := func(id string) string {
		if looseUUID(id) {
			return id
		}
		return ""
	}
	o := object(e.Object)
	if id := valid(text(path(o["metadata"], "storeId"))); id != "" {
		return id, nil
	}
	id := text(o["id"])
	refs := gateway.EventRefs{PaymentRef: refID(o["payment_intent"]), Mode: mode}
	if subscriptionEvent(e.Type) {
		if refs.SubscriptionRef = refID(o["subscription"]); refs.SubscriptionRef == "" && strings.HasPrefix(id, "sub_") {
			refs.SubscriptionRef = id
		}
	} else if refs.PaymentRef == "" && strings.HasPrefix(id, "pi_") {
		refs.PaymentRef = id
	}
	found, err := gateway.StoreForEvent(ctx, s.DB, gateway.Stripe, refs)
	if err != nil || found != "" || !subscriptionEvent(e.Type) {
		return found, err
	}
	return valid(text(path(o["subscription_details"], "metadata", "storeId"))), nil
}

func looseUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, c := range []byte(s) {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return false
			}
		} else if !strings.ContainsRune("0123456789abcdefABCDEF", rune(c)) {
			return false
		}
	}
	return true
}

type refundEvent struct {
	id, status, intentID, attemptID string
	amount                          *int64
}

func refundOf(raw json.RawMessage, charge string) refundEvent {
	o := object(raw)
	r := refundEvent{id: text(o["id"]), status: text(o["status"]), intentID: refID(o["payment_intent"]), attemptID: text(path(o["metadata"], stripe.RefundAttemptKey)), amount: number(o["amount"])}
	if r.intentID == "" {
		r.intentID = charge
	}
	return r
}

// refundsIn lists the refunds an event is about. An entry without an id or an intent says nothing that can be used.
func refundsIn(e stripe.Event) []refundEvent {
	var out []refundEvent
	switch e.Type {
	case "refund.created", "refund.updated":
		out = []refundEvent{refundOf(e.Object, "")}
	case "charge.refunded":
		o := object(e.Object)
		var rows []json.RawMessage
		_ = json.Unmarshal(object(o["refunds"])["data"], &rows)
		for _, r := range rows {
			out = append(out, refundOf(r, refID(o["payment_intent"])))
		}
	}
	return slices.DeleteFunc(out, func(r refundEvent) bool { return r.id == "" || r.intentID == "" })
}

// subjects names the rows the event's work locks: the orders it settles, refunds or disputes, and for a subscription
// invoice the licence it extends. They are read without locks, before the transaction. None means no order is known yet.
func (s *Service) subjects(ctx context.Context, storeID string, e stripe.Event) (out []locks.Subject, err error) {
	o := object(e.Object)
	var intents []string
	code := ""
	switch e.Type {
	case "payment_intent.succeeded":
		code = text(path(o["metadata"], "orderCode"))
	case "refund.created", "refund.updated", "charge.refunded":
		for _, r := range refundsIn(e) {
			intents = append(intents, r.intentID)
		}
	case "charge.dispute.created":
		intents = []string{refID(o["payment_intent"])}
	case "invoice.paid":
		code = text(path(o["subscription_details"], "metadata", "orderCode"))
		if ref := refID(o["subscription"]); ref != "" {
			// The licence can belong to another order than the subscription's. Extending it needs that order too.
			var order, licence, owner *string
			err := s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
				return tx.QueryRow(ctx, `SELECT s.order_id::text, s.license_id::text, l.order_id::text FROM subscription s LEFT JOIN license l ON l.id = s.license_id AND l.store_id = s.store_id
					WHERE s.store_id = $1 AND s.stripe_subscription_id = $2 LIMIT 1`, storeID, ref).Scan(&order, &licence, &owner)
			})
			if err != nil && !tenancy.NoRows(err) {
				return nil, err
			}
			if err == nil {
				code = ""
				if order != nil {
					out = append(out, locks.OrderSubject{OrderID: *order})
				}
				if owner != nil && (order == nil || *owner != *order) {
					out = append(out, locks.OrderSubject{OrderID: *owner})
				}
				if licence != nil {
					out = append(out, locks.CheckoutSubject{SourceLicenseID: *licence})
				}
			}
		}
	}
	if code != "" {
		id, found, err := locks.OrderIDByCode(ctx, s.DB, storeID, code)
		if err != nil {
			return nil, err
		}
		if found {
			out = append(out, locks.OrderSubject{OrderID: id})
		}
	}
	intents = slices.DeleteFunc(intents, func(id string) bool { return id == "" })
	if len(intents) == 0 {
		return out, nil
	}
	err = s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		rows, err := tx.Query(ctx, "SELECT DISTINCT order_id::text FROM payment WHERE store_id = $1 AND method = 'stripe' AND provider_ref = ANY($2::text[])", storeID, intents)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			out = append(out, locks.OrderSubject{OrderID: id})
		}
		return rows.Err()
	})
	return out, err
}

func (s *Service) process(ctx context.Context, storeID string, e stripe.Event, mode gateway.Mode) error {
	slug, stock := "", false
	run := func(ctx context.Context) error {
		work := func(ctx context.Context, tx *tenancy.Tx) (err error) {
			slug, stock, err = s.claim(ctx, tx, e, mode)
			return err
		}
		subjects, err := s.subjects(ctx, storeID, e)
		if err != nil {
			return err
		}
		if len(subjects) == 0 {
			return s.DB.WithStore(ctx, storeID, work)
		}
		return s.Locker.WithLockedSet(ctx, storeID, subjects, func(ctx context.Context, tx *tenancy.Tx, _ *locks.Held) error { return work(ctx, tx) }, locks.MustCommit())
	}
	err := func() error {
		// Payment events share the lock of the browser's confirmation, the lookups and the other providers' captures.
		if code := text(path(e.Object, "metadata", "orderCode")); strings.HasPrefix(e.Type, "payment_intent.") && code != "" {
			return s.DB.WithAdvisoryLocks(ctx, []string{payments.LockKey(storeID, code)}, run)
		}
		return run(ctx)
	}()
	if err == nil && stock && s.StockChanged != nil {
		s.StockChanged(slug)
	}
	return err
}

const webhookActor = "stripe:webhook"

func (s *Service) claim(ctx context.Context, tx *tenancy.Tx, e stripe.Event, mode gateway.Mode) (slug string, stock bool, err error) {
	var config json.RawMessage
	err = tx.QueryRow(ctx, "SELECT slug, config FROM store WHERE id = $1 LIMIT 1", tx.StoreID()).Scan(&slug, &config)
	if tenancy.NoRows(err) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if configured := stripe.ModeFromConfig(config); configured != mode {
		// The test secret must never settle a live store's order. The event is dropped, but not silently: a store can have
		// changed its mode while payments were in flight.
		o := object(e.Object)
		str := func(raw json.RawMessage) *string {
			if v := text(raw); v != "" {
				return &v
			}
			return nil
		}
		return slug, false, s.Payments.RecordAlert(ctx, tx, payments.Alert{Kind: payments.ModeMismatch, Actor: webhookActor, Quiet: true, OrderCode: str(path(o["metadata"], "orderCode")), ProviderRef: str(o["id"]),
			Detail: "Stripe " + string(mode) + "-mode event ignored: store is configured for " + string(configured) + " mode",
			Data:   map[string]any{"eventId": e.ID, "eventType": e.Type, "verifiedMode": mode}})
	}
	n, err := tx.Exec(ctx, "INSERT INTO processed_event (id, store_id, type) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING", e.ID, tx.StoreID(), e.Type)
	if err != nil || n == 0 {
		return slug, false, err
	}
	switch e.Type {
	case "payment_intent.succeeded", "payment_intent.payment_failed", "payment_intent.canceled", "payment_intent.processing", "payment_intent.requires_action":
		pi, err := stripe.ParseIntent(e.Object)
		if err != nil {
			return slug, false, err
		}
		_, _, err = s.Payments.ApplyIntent(ctx, tx, pi, mode, webhookActor)
		return slug, false, err
	case "refund.created", "refund.updated", "charge.refunded":
		for _, r := range refundsIn(e) {
			moved, err := s.reconcileRefund(ctx, tx, r, mode)
			if err != nil {
				return slug, false, err
			}
			stock = stock || moved
		}
		return slug, stock, nil
	case "charge.dispute.created":
		o := object(e.Object)
		d := disputes.StripeDispute{ID: text(o["id"]), IntentID: refID(o["payment_intent"]), Amount: number(o["amount"])}
		_ = json.Unmarshal(o["reason"], &d.Reason)
		_ = json.Unmarshal(o["status"], &d.Status)
		return slug, false, s.Disputes.RecordStripe(ctx, tx, d)
	}
	if !subscriptionEvent(e.Type) {
		return slug, false, nil
	}
	if err := s.Subscriptions.Handle(ctx, tx, e.Type, e.Object, mode); err != nil || e.Type != "invoice.paid" {
		return slug, false, err
	}
	return slug, false, s.recordInvoiceMode(ctx, tx, e.Object, mode)
}

// recordInvoiceMode fills in which Stripe mode an invoice's payment moved through. Billing writes that row without it, and
// a later refund must not have to guess.
func (s *Service) recordInvoiceMode(ctx context.Context, tx *tenancy.Tx, invoice json.RawMessage, mode gateway.Mode) error {
	o := object(invoice)
	ref := refID(o["payment_intent"])
	if ref == "" {
		ref = text(o["id"])
	}
	var id string
	err := tx.QueryRow(ctx, "SELECT id::text FROM payment WHERE store_id = $1 AND provider_ref = $2 AND method = 'stripe' AND gateway_mode IS NULL LIMIT 1", tx.StoreID(), ref).Scan(&id)
	if tenancy.NoRows(err) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = s.Settlement.Record(ctx, tx, settlement.Operation{Kind: settlement.PaymentModeCorrected, ID: id, Mutations: []settlement.Mutation{settlement.IdentifyPayment{PaymentID: id, Mode: gateway.Ptr(string(mode))}}})
	return err
}
