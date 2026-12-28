package payments

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/cart"
	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/stripe"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/refunds"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// The sweeps run in the background, per store, before an unpaid order may be cancelled: no order is given up while money
// for it could still arrive. A lookup that fails backs off, and after five tries is handed to a person.

const (
	sweepTries   = 5
	sweepBackoff = 5 * time.Minute
	maxBackoff   = 6 * time.Hour

	expiryActor  = "system:reservation-expiry"
	balanceActor = "system:balance-intent-sweep"
)

func backoff(tries int, base time.Duration) time.Duration {
	for range max(0, tries-1) {
		if base >= maxBackoff {
			break
		}
		base *= 2
	}
	return min(base, maxBackoff)
}

// recovery is kept in the attempt's context. While manual is set no job touches the attempt.
type recovery struct {
	Tries     int    `json:"tries"`
	LastError string `json:"lastError,omitempty"`
	Manual    bool   `json:"manual,omitempty"`
	NextAt    string `json:"nextAt,omitempty"`
}

func recoveryOf(a *Attempt) (r recovery) {
	if json.Unmarshal(fields(a.Context)["recovery"], &r) != nil {
		return recovery{}
	}
	return r
}

func (r recovery) next(note string, limit int, now time.Time, base time.Duration) recovery {
	out := recovery{Tries: r.Tries + 1, LastError: note}
	if out.Tries >= limit {
		out.Manual = true
	} else {
		out.NextAt = iso(now.Add(backoff(out.Tries, base)))
	}
	return out
}

// resolveIntent resolves one tracked intent so that its order can be cancelled: paid is settled, money in flight is held,
// anything else is cancelled at Stripe first.
func (s *Service) resolveIntent(ctx context.Context, storeID, code, intentID string, mode gateway.Mode, actor string) (out IntentOutcome, err error) {
	key := gateway.AttemptKey{Method: string(gateway.Stripe), Operation: "intent", ProviderRef: intentID}
	see := func(pi stripe.Intent) {
		gateway.RecordObservationDetached(ctx, s.DB, s.Log, storeID, key, gateway.Observation{Status: deref(pi.Status)})
	}
	pi, err := s.Stripe.RetrieveIntent(ctx, storeID, mode, intentID)
	if err == nil {
		err = readable(pi, intentID)
	}
	if err != nil {
		return "", err
	}
	see(pi)
	err = s.locked(ctx, storeID, code, func(ctx context.Context) error {
		switch deref(pi.Status) {
		case "succeeded", "processing", "requires_capture", "canceled":
		default:
			var o *order
			err := s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error { // checked right before the provider is told
				planned, err := findOrder(ctx, tx, "code = $2 LIMIT 1", code)
				if err != nil || planned == nil {
					return err
				}
				return s.Locker.WithLockedSetInTx(ctx, tx, orderSubject(planned.id), func(ctx context.Context, tx *tenancy.Tx, _ *locks.Held) (err error) {
					o, err = findOrder(ctx, tx, "id = $2 LIMIT 1 FOR UPDATE", planned.id)
					return err
				})
			})
			if err != nil {
				return err
			}
			if o == nil {
				out = OutcomeIgnored
				return nil
			}
			if orderstate.ReconciliationRequired(o.metadata) {
				out = OutcomeHeld
				return nil
			}
			if pi, err = s.Stripe.CancelIntent(ctx, storeID, mode, intentID); err == nil {
				err = readable(pi, intentID)
			}
			if err != nil {
				return err
			}
			see(pi)
		}
		return s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
			out, _, err = s.ApplyIntent(ctx, tx, pi, mode, actor)
			return err
		})
	})
	return out, err
}

// SweepStats counts what a sweep did.
type SweepStats struct{ Checked, Settled, Held, Cancelled, Bound, Errors, Flagged int }

func (st *SweepStats) count(o IntentOutcome) {
	switch {
	case o.money():
		st.Settled++
	case o == OutcomeHeld:
		st.Held++
	case o == OutcomeCancelled:
		st.Cancelled++
	}
}

const recoveryDue = ` AND coalesce((a.context->'recovery'->>'manual')::boolean, false) = false
	AND coalesce((a.context->'recovery'->>'nextAt')::timestamptz, '-infinity'::timestamptz) <= $2`

type swept struct {
	*Attempt
	code string
}

func (s *Service) due(ctx context.Context, storeID, where, order string, now time.Time, limit int, args ...any) (out []swept, err error) {
	cols := "a." + strings.Join(strings.Split(strings.Join(strings.Fields(refunds.AttemptColumns), " "), ", "), ", a.")
	err = s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		out = nil
		rows, err := tx.Query(ctx, "SELECT o.code, "+cols+` FROM payment_attempt a JOIN "order" o ON o.id = a.order_id AND o.store_id = a.store_id WHERE a.store_id = $1`+recoveryDue+
			" AND "+where+" ORDER BY "+order+" LIMIT $3", append([]any{storeID, now, limit}, args...)...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			x := swept{Attempt: &Attempt{}}
			if err := rows.Scan(append([]any{&x.code}, x.Fields()...)...); err != nil {
				return err
			}
			out = append(out, x)
		}
		return rows.Err()
	})
	return out, err
}

func (s *Service) sweep(ctx context.Context, storeID string, rows []swept, now time.Time, actor string) (st SweepStats, err error) {
	for _, a := range rows {
		if deref(a.ProviderRef) == "" {
			continue
		}
		st.Checked++
		out, e := s.resolveIntent(ctx, storeID, a.code, *a.ProviderRef, attemptMode(a.Attempt), actor)
		if e == nil {
			st.count(out)
			continue
		}
		if err := s.sweepFailed(ctx, storeID, a, e, now, actor, &st); err != nil {
			return st, err
		}
	}
	return st, nil
}

func (s *Service) sweepFailed(ctx context.Context, storeID string, a swept, cause error, now time.Time, actor string, st *SweepStats) error {
	st.Errors++
	note := clip(cause, 200)
	s.Log.Warn("stripe intent unresolved", "attemptId", a.ID, "err", cause)
	next := recoveryOf(a.Attempt).next(note, sweepTries, now, sweepBackoff)
	b, err := jsonx.Marshal(next)
	if err != nil {
		return err
	}
	return s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		n, err := tx.Exec(ctx, `UPDATE payment_attempt SET context = coalesce(context, '{}'::jsonb) || jsonb_build_object('recovery', $3::text::jsonb), updated_at = $4
			WHERE id = $1 AND store_id = $2 AND status IN `+sweepable, a.ID, storeID, string(b), effects.Now())
		if err != nil || n == 0 || !next.Manual {
			return err
		}
		st.Flagged++
		return s.RecordAlert(ctx, tx, Alert{Kind: Unresolvable, Actor: actor, OrderID: &a.OrderID, OrderCode: &a.code, ProviderRef: a.ProviderRef, Amount: &a.Amount, Currency: &a.Currency,
			Detail: fmt.Sprintf("The sweeper could not resolve this Stripe PaymentIntent after %d tries (%s). The order is held until it is reconciled.", next.Tries, note),
			Data:   map[string]any{"tries": next.Tries}})
	})
}

// SweepStaleIntents resolves the open intents of unpaid orders older than cutoff, and those left on cancelled orders.
func (s *Service) SweepStaleIntents(ctx context.Context, storeID string, cutoff, now time.Time, limit int) (SweepStats, error) {
	rows, err := s.due(ctx, storeID, "a.operation = 'intent' AND a.status IN "+sweepable+" AND (o.state = 'PendingPayment' AND o.created_at < $4 OR o.state = 'Cancelled')",
		"o.created_at, a.created_at", now, limit, cutoff)
	if err != nil {
		return SweepStats{}, err
	}
	return s.sweep(ctx, storeID, rows, now, expiryActor)
}

// SettlePaidIntents asks Stripe about intents that have had no answer for a while and records the ones that are paid, on
// their way or cancelled there, as the webhook would: the shopper closed the page before it could confirm, and no webhook came.
// An intent that is still open stays as it is, the shopper may yet pay: only the sweeps above cancel. It is asked again after
// the backoff, limit times, in a count of its own, so that it uses up none of the tries the sweeps have.
func (s *Service) SettlePaidIntents(ctx context.Context, storeID string, o RecoverOptions) (st SweepStats, err error) {
	if o.Now.IsZero() {
		o.Now = effects.Now()
	}
	rows, err := s.due(ctx, storeID, `a.operation = 'intent' AND a.method = 'stripe' AND a.status IN ('open', 'failed', 'action_required', 'processing') AND a.provider_ref IS NOT NULL
		AND o.state IN ('PendingPayment', 'Paid', 'PartiallyRefunded') AND a.created_at < $4 AND coalesce((a.context->'settleCheck'->>'tries')::int, 0) < $5
		AND coalesce((a.context->'settleCheck'->>'nextAt')::timestamptz, '-infinity'::timestamptz) <= $2`,
		"coalesce(a.context->'settleCheck'->>'nextAt', ''), a.created_at, a.id", o.Now, recoverBatch, o.Now.Add(-o.MinAge), o.MaxAttempts)
	if err != nil {
		return st, err
	}
	for _, a := range rows {
		st.Checked++
		done, e := s.settlePaid(ctx, storeID, a, o.DryRun, &st)
		if e != nil {
			st.Errors++
			s.Log.Warn("stripe intent not settled", "attemptId", a.ID, "err", e)
		}
		if done || o.DryRun {
			continue
		}
		var last struct {
			Tries int `json:"tries"`
		}
		_ = json.Unmarshal(fields(a.Context)["settleCheck"], &last)
		b, err := jsonx.Marshal(map[string]any{"tries": last.Tries + 1, "nextAt": iso(o.Now.Add(backoff(last.Tries+1, o.Backoff)))})
		if err != nil {
			return st, err
		}
		if err := s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE payment_attempt SET context = coalesce(context, '{}'::jsonb) || jsonb_build_object('settleCheck', $3::text::jsonb)
				WHERE id = $1 AND store_id = $2 AND status IN ('open', 'failed', 'action_required', 'processing')`, a.ID, storeID, string(b))
			return err
		}); err != nil {
			return st, err
		}
	}
	return st, nil
}

func (s *Service) settlePaid(ctx context.Context, storeID string, a swept, dry bool, st *SweepStats) (done bool, err error) {
	mode := attemptMode(a.Attempt)
	pi, err := s.Stripe.RetrieveIntent(ctx, storeID, mode, *a.ProviderRef)
	if err == nil {
		err = readable(pi, *a.ProviderRef)
	}
	if err != nil {
		return false, err
	}
	status := deref(pi.Status)
	s.observe(ctx, storeID, a.ID, status)
	if dry || status != "succeeded" && status != "canceled" && (status != "processing" || a.Status == "processing") {
		return false, nil
	}
	out, _, err := s.applySnapshot(ctx, storeID, a.code, pi, mode, "system:gateway-recovery")
	if err != nil {
		return false, err
	}
	st.count(out)
	return status != "processing", nil
}

// SweepBalanceIntents resolves intents for the balance of a paid order once they are older than the deadline.
func (s *Service) SweepBalanceIntents(ctx context.Context, storeID string, now time.Time, limit int) (SweepStats, error) {
	rows, err := s.due(ctx, storeID, "a.operation = 'intent' AND a.status IN "+sweepable+" AND a.provider_ref IS NOT NULL AND o.state IN ('Paid', 'PartiallyRefunded') AND a.created_at < $4",
		"a.created_at", now, limit, now.Add(-s.IntentDeadline))
	if err != nil {
		return SweepStats{}, err
	}
	return s.sweep(ctx, storeID, rows, now, balanceActor)
}

// SweepOrphanPreMints closes attempt rows whose intent was never bound: the process died before or after the mint. Stripe
// is searched for the row's mint key. Only a clean search with no candidate closes the row.
func (s *Service) SweepOrphanPreMints(ctx context.Context, storeID string, now time.Time, limit int) (st SweepStats, err error) {
	rows, err := s.due(ctx, storeID, "a.operation = 'intent' AND a.method = 'stripe' AND a.status = 'open' AND a.provider_ref IS NULL AND a.created_at < $4", "a.created_at", now, limit, now.Add(-s.IntentDeadline))
	if err != nil {
		return st, err
	}
	for _, a := range rows {
		st.Checked++
		key, ok := strings.CutPrefix(a.IdempotencyKey, preMintPrefix)
		if !ok {
			continue
		}
		bound, cancelled, e := s.resolvePreMint(ctx, storeID, a, key, now)
		switch {
		case e != nil:
			if err := s.sweepFailed(ctx, storeID, a, e, now, expiryActor, &st); err != nil {
				return st, err
			}
		case bound:
			st.Bound++
		case cancelled:
			st.Cancelled++
		}
	}
	return st, nil
}

func (s *Service) resolvePreMint(ctx context.Context, storeID string, a swept, key string, now time.Time) (bound, cancelled bool, err error) {
	intents, err := s.Stripe.SearchIntents(ctx, storeID, attemptMode(a.Attempt), a.code)
	if err != nil {
		return false, false, err
	}
	for _, pi := range intents {
		if pi.Metadata["mintKey"] == key {
			err := s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
				_, err := bindPreMint(ctx, tx, a.ID, a.OrderID, pi.ID)
				return err
			})
			return err == nil, false, err
		}
	}
	for _, pi := range intents { // minted before keys were stored: with this amount it could be the one
		if pi.Metadata["mintKey"] == "" && pi.Amount != nil && *pi.Amount == a.Amount {
			return false, false, fmt.Errorf("untracked PaymentIntent %s without mint key may be this attempt", pi.ID)
		}
	}
	err = s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		return s.Locker.WithLockedSetInTx(ctx, tx, orderSubject(a.OrderID), func(ctx context.Context, tx *tenancy.Tx, _ *locks.Held) error {
			o, err := findOrder(ctx, tx, "id = $2 LIMIT 1 FOR UPDATE", a.OrderID)
			if err != nil || o == nil || orderstate.ReconciliationRequired(o.metadata) {
				return err
			}
			b, err := jsonx.Marshal(map[string]string{"orphan": "no_intent_found", "resolved_at": iso(now)})
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE payment_attempt SET status = 'cancelled', result = $3::text::jsonb, updated_at = $4
				WHERE id = $1 AND store_id = $2 AND status = 'open' AND provider_ref IS NULL`, a.ID, storeID, string(b), now); err != nil {
				return err
			}
			cancelled = true
			_, err = s.Reservations.ReleaseOnProviderTerminal(ctx, tx, a.OrderID)
			return err
		})
	})
	return false, cancelled && err == nil, err
}

type discovery struct {
	Tries     int    `json:"tries"`
	Hold      bool   `json:"hold"`
	LastError string `json:"lastError,omitempty"`
	Manual    bool   `json:"manual,omitempty"`
	NextAt    string `json:"nextAt,omitempty"`
	CheckedAt string `json:"checkedAt,omitempty"`
}

// DiscoverUntracked searches Stripe for intents of an order that has none on record, and keeps the outcome on the order.
// held means the search failed: the order must not be cancelled on the strength of it.
func (s *Service) DiscoverUntracked(ctx context.Context, storeID string, o cart.UnpaidOrder) (held bool, err error) {
	_, held, _, err = s.discoverOrder(ctx, storeID, o, time.Now())
	return held, err
}

func (s *Service) discoverOrder(ctx context.Context, storeID string, o cart.UnpaidOrder, now time.Time) (found int, held, flagged bool, err error) {
	d, err := s.discover(ctx, storeID, o.Code)
	if err != nil {
		return 0, false, false, err
	}
	var prev, next discovery
	_ = json.Unmarshal(fields(o.Metadata)["stripeDiscovery"], &prev)
	if len(d.Errors) > 0 && d.Found == 0 {
		next = discovery{Tries: prev.Tries + 1, Hold: true, LastError: gateway.SliceUTF16(strings.Join(d.Errors, "; "), 200)}
		if flagged = next.Tries >= sweepTries; flagged {
			next.Manual = true
		} else {
			next.NextAt = iso(now.Add(backoff(next.Tries, sweepBackoff)))
		}
	} else {
		next = discovery{Tries: prev.Tries, CheckedAt: iso(now)}
	}
	b, err := jsonx.Marshal(next)
	if err != nil {
		return 0, false, false, err
	}
	err = s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE "order" SET metadata = coalesce(metadata, '{}'::jsonb) || jsonb_build_object('stripeDiscovery', $3::text::jsonb) WHERE id = $1 AND store_id = $2`,
			o.ID, storeID, string(b)); err != nil || !flagged {
			return err
		}
		return s.RecordAlert(ctx, tx, Alert{Kind: Unresolvable, Actor: expiryActor, OrderID: &o.ID, OrderCode: &o.Code, Amount: &o.GrandTotal, Currency: &o.Currency,
			Detail: fmt.Sprintf("Could not check Stripe for payments on this order after %d tries (%s). The order is held, not cancelled, until it is reconciled.", next.Tries, next.LastError),
			Data:   map[string]any{"tries": next.Tries, "discovery": true}})
	})
	return d.Found, next.Hold, flagged, err
}

// DiscoverStaleUntracked runs DiscoverUntracked for unpaid orders older than cutoff that were never searched.
func (s *Service) DiscoverStaleUntracked(ctx context.Context, storeID string, config json.RawMessage, cutoff, now time.Time, limit int) (st SweepStats, err error) {
	if !s.StripeDiscoverable(ctx, storeID, config) {
		return st, nil
	}
	var orders []cart.UnpaidOrder
	err = s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		orders = nil
		rows, err := tx.Query(ctx, `SELECT o.id::text, o.code, o.currency, o.grand_total, o.metadata FROM "order" o WHERE o.store_id = $1 AND o.state = 'PendingPayment' AND o.created_at < $2
			AND NOT EXISTS (SELECT 1 FROM payment_attempt pa WHERE pa.order_id = o.id AND pa.store_id = o.store_id AND pa.operation = 'intent')
			AND coalesce((o.metadata->'stripeDiscovery'->>'manual')::boolean, false) = false
			AND coalesce((o.metadata->'stripeDiscovery'->>'nextAt')::timestamptz, '-infinity'::timestamptz) <= $3
			AND (o.metadata->'stripeDiscovery'->>'checkedAt') IS NULL ORDER BY o.created_at LIMIT $4`, storeID, cutoff, now, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var o cart.UnpaidOrder
			if err := rows.Scan(&o.ID, &o.Code, &o.Currency, &o.GrandTotal, &o.Metadata); err != nil {
				return err
			}
			orders = append(orders, o)
		}
		return rows.Err()
	})
	if err != nil {
		return st, err
	}
	for _, o := range orders {
		st.Checked++
		found, held, flagged, err := s.discoverOrder(ctx, storeID, o, now)
		if err != nil {
			return st, err
		}
		st.Bound += found
		if held {
			st.Held++
		}
		if flagged {
			st.Flagged++
		}
	}
	return st, nil
}

// Discoverable is StripeDiscoverable in the form package cart takes.
func (s *Service) Discoverable(ctx context.Context, st *cart.Store) (bool, error) {
	return s.StripeDiscoverable(ctx, st.ID, st.Config), nil
}

var _ cart.Stripe = (*Service)(nil)

// CancelIntents cancels an order's open intents at Stripe after the order was given up, so that it can no longer be paid.
// It is best effort and audited: what fails stays open for the sweep, and an intent that was paid meanwhile is recorded.
func (s *Service) CancelIntents(ctx context.Context, storeID, orderID, actor string) error {
	rows, err := s.openIntents(ctx, storeID, orderID)
	if err != nil {
		return err
	}
	for _, a := range rows {
		if deref(a.ProviderRef) == "" {
			continue
		}
		out, e := s.resolveIntent(ctx, storeID, a.code, *a.ProviderRef, attemptMode(a.Attempt), actor)
		outcome, action := string(out), "stripe_intent_cancel_attempted"
		if e != nil {
			outcome = "error:" + clip(e, 120)
		}
		if out == OutcomeCancelled {
			action = "stripe_intent_cancelled"
		}
		if err := s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
			return effects.Audit(ctx, tx, actor, "payment_attempt", a.ID, action, map[string]any{"orderCode": a.code, "providerRef": a.ProviderRef, "outcome": outcome})
		}); err != nil {
			s.Log.Warn("intent cancel audit failed", "attemptId", a.ID, "err", err)
		}
	}
	return nil
}

func (s *Service) openIntents(ctx context.Context, storeID, orderID string) (out []swept, err error) {
	err = s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		out = nil
		o, err := findOrder(ctx, tx, "id = $2", orderID)
		if err != nil || o == nil {
			return err
		}
		rows, err := queryAttempts(ctx, tx, "order_id = $2 AND operation = 'intent' AND status IN "+sweepable, orderID)
		for _, a := range rows {
			out = append(out, swept{a, o.code})
		}
		return err
	})
	return out, err
}
