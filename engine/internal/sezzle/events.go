package sezzle

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	client "github.com/Orthic-Labs/sellright/engine/internal/gateway/sezzle"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/money"
	"github.com/Orthic-Labs/sellright/engine/internal/payments"
	"github.com/Orthic-Labs/sellright/engine/internal/refunds"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

const (
	// manualAfter is the number of tries after which an event is shown to staff. There is no backoff: a pass runs every
	// minute, so that is about as long as the order of a failed payment is kept.
	manualAfter = 30
	eventBatch  = 25
)

type status string

// The states of a stored event. A processed one is done; a manual one waits for staff, who can make it pending again.
const (
	pending   status = "pending"
	processed status = "processed"
	manual    status = "manual"
)

const (
	noAssociation = "Payment association pending"
	notReconciled = "Provider ledger has not reconciled"
	unavailable   = "Provider verification unavailable"
	ambiguous     = "Ambiguous refund reservations — bind the refund reference explicitly"
	needsReview   = "Review external refund, dispute or unsupported provider event"
)

// event is a stored webhook.
type event struct {
	id, method, kind, accountID, ref string
	mode                             gateway.Mode
	attempts                         int64
}

// about reports whether the event is one of kinds, and Sezzle's.
func (e event) about(kinds ...string) bool {
	if e.method != string(gateway.Sezzle) {
		return false
	}
	for _, k := range kinds {
		if e.kind == k {
			return true
		}
	}
	return false
}

// ReconcileEvents works through a store's pending events, longest waiting first, and returns how many it finished. Two
// workers can run it at once: each event is taken under a lock both engines use, and read again inside it.
func (s *Service) ReconcileEvents(ctx context.Context, storeID string) (done int, err error) {
	var ids []string
	err = s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		ids = nil
		rows, err := tx.Query(ctx, "SELECT id::text FROM gateway_event WHERE store_id = $1 AND status = 'pending' ORDER BY updated_at, id LIMIT $2", storeID, eventBatch)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return rows.Err()
	})
	if err != nil {
		return 0, err
	}
	for _, id := range ids {
		finished := false
		if err := s.DB.WithAdvisoryLocks(ctx, []string{"gateway-event:" + id}, func(ctx context.Context) (err error) {
			finished, err = s.reconcileEvent(ctx, storeID, id)
			return err
		}); err != nil {
			return done, err
		}
		if finished {
			done++
		}
	}
	return done, nil
}

func (s *Service) reconcileEvent(ctx context.Context, storeID, id string) (bool, error) {
	var e event
	err := s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		return tx.QueryRow(ctx, "SELECT id::text, method, event_type, account_id, provider_ref, mode, attempts FROM gateway_event WHERE store_id = $1 AND id = $2 AND status = 'pending'", storeID, id).
			Scan(&e.id, &e.method, &e.kind, &e.accountID, &e.ref, &e.mode, &e.attempts)
	})
	if tenancy.NoRows(err) { // another worker was here first
		return false, nil
	}
	if err != nil {
		return false, err
	}
	to, note, orderID, err := s.follow(ctx, storeID, e)
	if err != nil {
		if ctx.Err() != nil { // the pass was stopped; the event did not fail
			return false, err
		}
		s.Log.Warn("gateway event could not be reconciled", "eventId", id, "eventType", e.kind, "err", err)
		to, note = pending, unavailable
	}
	if to == pending && e.attempts+1 >= manualAfter {
		to = manual
	}
	var lastError *string
	if note != "" {
		lastError = &note
	}
	err = s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		if _, err := tx.Exec(ctx, "UPDATE gateway_event SET status = $3, last_error = $4, attempts = $5, updated_at = $6 WHERE id = $1 AND store_id = $2", id, storeID, string(to), lastError,
			e.attempts+1, effects.Now()); err != nil || to != manual {
			return err
		}
		data := map[string]any{"method": e.method, "eventType": e.kind, "providerRef": e.ref}
		if orderID != "" {
			data["orderId"] = orderID
		}
		return effects.Audit(ctx, tx, eventActor, "gateway_event", id, "reconciliation_required", data)
	})
	return err == nil && to == processed, err
}

// follow does what the event asks for. note says why it is not processed, and orderID is the order it is about, if known.
func (s *Service) follow(ctx context.Context, storeID string, e event) (to status, note, orderID string, err error) {
	if e.about("order.refunded") {
		r, err := s.reconcileRefunds(ctx, storeID, e)
		if err != nil {
			return "", "", "", err
		}
		if r.Ambiguous > 0 { // waiting does not make it clearer
			return manual, ambiguous, "", nil
		}
		return processed, "", "", nil
	}
	paid := e.about("order.authorized", "order.captured")
	var a *payments.Attempt
	if e.method == string(gateway.Sezzle) && !strings.HasPrefix(e.kind, "dispute.") {
		if a, err = s.attemptFor(ctx, storeID, e); err != nil {
			return "", "", "", err
		}
	}
	if a == nil {
		if paid {
			// An imported payment was settled long ago and has no attempt. The event is acknowledged and changes nothing: money
			// may have gone back since, and an old event must not make the order paid again.
			known, err := s.imported(ctx, storeID, e)
			if err != nil {
				return "", "", "", err
			}
			if known {
				return processed, "", "", nil
			}
		}
		return pending, noAssociation, "", nil
	}
	if !paid {
		return manual, needsReview, a.OrderID, nil
	}
	v, err := s.Payments.Verify(ctx, storeID, a.ID)
	if err != nil {
		return "", "", a.OrderID, err
	}
	if v.Status == "settled" || v.Status == "pending" && e.kind == "order.authorized" {
		return processed, "", a.OrderID, nil
	}
	return pending, notReconciled, a.OrderID, nil
}

var uuidShape = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// attemptFor finds the session an event is about. When the answer that opened it was lost, the attempt does not have the
// order's id: then the order is read at Sezzle, whose reference is what this engine sent, and the two are bound once. The
// reference in the webhook itself is never used for that.
func (s *Service) attemptFor(ctx context.Context, storeID string, e event) (a *payments.Attempt, err error) {
	err = s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		a, err = refunds.FindAttempt(ctx, tx, "method = 'sezzle' AND account_id = $2 AND mode = $3 AND operation = 'session' AND provider_ref = $4 LIMIT 1", e.accountID, string(e.mode), e.ref)
		return err
	})
	if err != nil || a != nil || !e.mode.Valid() {
		return a, err
	}
	account, err := s.Accounts.Named(ctx, storeID, gateway.Sezzle, e.accountID, e.mode)
	if err != nil {
		return nil, err
	}
	o, err := s.Client.GetOrder(ctx, account, e.ref)
	if err != nil {
		return nil, err
	}
	ref := string(o.ReferenceID)
	if string(o.UUID) != e.ref || ref == "" {
		return nil, nil
	}
	var id *string
	if uuidShape.MatchString(ref) {
		id = &ref
	}
	err = s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		a, err = refunds.FindAttempt(ctx, tx, `method = 'sezzle' AND account_id = $2 AND mode = $3 AND operation = 'session' AND (id = $4::uuid OR context->>'orderReference' = $5) LIMIT 1 FOR UPDATE`,
			e.accountID, string(e.mode), id, ref)
		if err != nil || a == nil {
			return err
		}
		if bound := deref(a.ProviderRef); bound != "" {
			if bound != e.ref {
				return errors.New("Sezzle reference belongs to an attempt bound to another order")
			}
			return nil
		}
		if _, err := tx.Exec(ctx, "UPDATE payment_attempt SET provider_ref = $3, updated_at = $4 WHERE id = $1 AND store_id = $2", a.ID, storeID, e.ref, effects.Now()); err != nil {
			return err
		}
		a.ProviderRef = &e.ref
		return effects.Audit(ctx, tx, eventActor, "payment_attempt", a.ID, "bind_provider_reference", map[string]any{"providerRef": e.ref, "source": "sezzle_reference_id"})
	})
	return a, err
}

// imported reports whether the event is about a payment that an import brought in. The payment must carry the import's own
// marks, be the only candidate, and be the order Sezzle has under that reference and amount.
func (s *Service) imported(ctx context.Context, storeID string, e event) (bool, error) {
	if !e.mode.Valid() {
		return false, nil
	}
	var want client.Money
	var ref string
	found := false
	err := s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		found = false
		rows, err := tx.Query(ctx, `SELECT p.id::text, p.state::text, p.amount, coalesce(p.currency, ''), p.metadata, o.id::text, o.code, o.currency, o.metadata FROM payment p
			LEFT JOIN "order" o ON o.id = p.order_id AND o.store_id = p.store_id WHERE p.store_id = $1 AND p.method = 'sezzle' AND p.gateway_account = $2 AND p.gateway_mode = $3 AND p.provider_ref = $4 LIMIT 2`,
			storeID, e.accountID, string(e.mode), e.ref)
		if err != nil {
			return err
		}
		defer rows.Close()
		n, genuine := 0, false
		for rows.Next() {
			n++
			var id, state string
			var orderID, code, orderCurrency *string
			var meta, orderMeta []byte
			if err := rows.Scan(&id, &state, &want.Cents, &want.Currency, &meta, &orderID, &code, &orderCurrency, &orderMeta); err != nil {
				return err
			}
			ref = deref(code)
			p, o := object(object(meta)["vendure"]), object(object(orderMeta)["vendure"])
			key, payment, order := text(p["sourceKey"]), scalar(p["sourcePaymentId"]), scalar(o["id"])
			genuine = state == "Settled" && want.Cents > 0 && want.Currency != "" && ref != "" && deref(orderCurrency) == want.Currency &&
				strings.TrimSuffix(jsnum.Lower(text(p["vendureMethod"])), "-payment") == "sezzle" &&
				key != "" && payment != "" && money.MigrationID(storeID, key, "payment", payment) == id &&
				text(o["sourceKey"]) == key && order != "" && money.MigrationID(storeID, key, "order", order) == deref(orderID) &&
				!set(p["modeQuarantined"]) && (!set(p["txnMode"]) || text(p["txnMode"]) == string(e.mode))
		}
		found = n == 1 && genuine
		return rows.Err()
	})
	if err != nil || !found {
		return false, err
	}
	account, err := s.Accounts.Named(ctx, storeID, gateway.Sezzle, e.accountID, e.mode)
	if err != nil {
		return false, err
	}
	o, err := s.Client.GetOrder(ctx, account, e.ref)
	if err != nil {
		return false, err
	}
	return string(o.UUID) == e.ref && o.Matches(ref, want), nil
}

// VerifyReturned asks again about shoppers who came back from Sezzle before it had taken the money, so that their order is
// paid within a minute or two. It only reads at Sezzle. Whatever is older than window belongs to the recovery.
func (s *Service) VerifyReturned(ctx context.Context, storeID string, window time.Duration) (checked, resolved int, err error) {
	var ids []string
	err = s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		ids = nil
		rows, err := tx.Query(ctx, `SELECT id::text FROM payment_attempt WHERE store_id = $1 AND method = 'sezzle' AND operation = 'session' AND status = 'pending' AND payment_id IS NOT NULL
			AND provider_ref IS NOT NULL AND created_at >= $2 ORDER BY created_at, id LIMIT 50`, storeID, effects.Now().Add(-window))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return rows.Err()
	})
	if err != nil {
		return 0, 0, err
	}
	for _, id := range ids {
		checked++
		v, err := s.Payments.Verify(ctx, storeID, id)
		switch {
		case ctx.Err() != nil:
			return checked, resolved, ctx.Err()
		case err != nil:
			s.Log.Warn("Sezzle attempt could not be verified", "attemptId", id, "err", err)
		case v.Status == "settled" || v.Status == "failed":
			resolved++
			s.Log.Info("Sezzle attempt resolved", "attemptId", id, "status", v.Status)
		}
	}
	return checked, resolved, nil
}
