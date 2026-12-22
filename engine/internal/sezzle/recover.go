package sezzle

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	client "github.com/Orthic-Labs/sellright/engine/internal/gateway/sezzle"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/orderedit"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/payments"
	"github.com/Orthic-Labs/sellright/engine/internal/policy"
	"github.com/Orthic-Labs/sellright/engine/internal/refunds"
	"github.com/Orthic-Labs/sellright/engine/internal/reservation"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// RecoverOptions bounds the recovery of a session.
type RecoverOptions struct {
	Expiry time.Duration // the age after which a session nobody paid is closed
	DryRun bool          // decide, and do nothing
}

// Recovery returns the step payments.RecoverOptions.Session takes for a session that stays unresolved after its order was
// read: capture what an order is still owed, release what it is not, close what was never paid. note is stored on the
// attempt for staff.
func (s *Service) Recovery(o RecoverOptions) func(ctx context.Context, storeID string, a *payments.Attempt, now time.Time) (resolved bool, note string, err error) {
	return func(ctx context.Context, storeID string, a *payments.Attempt, now time.Time) (bool, string, error) {
		return s.recoverSession(ctx, storeID, a, now, o)
	}
}

// facts is the engine's side of a session, read without a lock.
type facts struct {
	code       string
	status     string // the attempt's
	reconciled bool   // false: an import left the order's money to be checked by staff
	payable    bool   // the attempt still pays what is due
	cancelled  string // the reason of a stored decision to release, or ""
	capture    bool   // a capture was decided
}

func (s *Service) factsOf(ctx context.Context, storeID string, a *payments.Attempt) (f facts, found bool, err error) {
	err = s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		o, err := orderOf(ctx, tx, a.OrderID)
		if err != nil || o == nil {
			return err
		}
		var stored json.RawMessage
		if err := tx.QueryRow(ctx, "SELECT status, context FROM payment_attempt WHERE id = $1 AND store_id = $2", a.ID, storeID).Scan(&f.status, &stored); err != nil {
			return err
		}
		v := storedDecision(stored)
		f.cancelled, f.capture = v.reason, v.step == client.Capture
		f.code, f.reconciled, found = o.Code, !orderstate.ReconciliationRequired(o.Metadata), true
		f.payable, err = payable(ctx, tx, o, a)
		return err
	})
	return f, found, err
}

func orderOf(ctx context.Context, tx *tenancy.Tx, id string) (*policy.Order, error) {
	var state string
	o := policy.Order{ID: id, StoreID: tx.StoreID()}
	err := tx.QueryRow(ctx, `SELECT code, state::text, currency, grand_total, customer_id::text, metadata FROM "order" WHERE id = $1 AND store_id = $2 LIMIT 1`, id, tx.StoreID()).
		Scan(&o.Code, &state, &o.Currency, &o.GrandTotal, &o.CustomerID, &o.Metadata)
	if tenancy.NoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	o.State, err = orderstate.Parse(state)
	return &o, err
}

// payable is the one definition of "this attempt still pays its order" (#520): the order takes a payment, and the
// attempt is for exactly what is due. The balance of a prepared order edit is not in the order's total until the edit is
// live, so an attempt that carries one is judged by that edit's tender. When the edit is gone, or another attempt pays
// it, nothing is due for this one.
func payable(ctx context.Context, tx *tenancy.Tx, o *policy.Order, a *payments.Attempt) (bool, error) {
	if o.State != orderstate.PendingPayment && o.State != orderstate.Paid && o.State != orderstate.PartiallyRefunded {
		return false, nil
	}
	edit, bound, err := editOf(ctx, tx, a)
	if err != nil {
		return false, err
	}
	if edit == "" {
		due, err := orderstate.AmountDue(ctx, tx, o.ID, o.GrandTotal)
		return due == a.Amount, err
	}
	tender, err := orderedit.PreparedTender(ctx, tx, o.ID)
	return bound && tender != nil && tender.EditID == edit && tender.Amount == a.Amount && tender.Currency == a.Currency, err
}

// editOf returns the order edit whose balance the attempt was started for, or "". bound is false once another attempt took
// the edit over: the attempt's key, in which prepareCharge named the edit, is what remains of the link.
func editOf(ctx context.Context, tx *tenancy.Tx, a *payments.Attempt) (id string, bound bool, err error) {
	rows, err := tx.Query(ctx, "SELECT id::text, coalesce(settlement->>'paymentAttemptId' = $3, false) FROM order_edit WHERE store_id = $1 AND order_id = $2", tx.StoreID(), a.OrderID, a.ID)
	if err != nil {
		return "", false, err
	}
	defer rows.Close()
	for rows.Next() {
		var edit string
		var ours bool
		if err := rows.Scan(&edit, &ours); err != nil {
			return "", false, err
		}
		if id == "" && (ours || strings.HasSuffix(a.IdempotencyKey, ":edit:"+edit)) {
			id, bound = edit, ours
		}
	}
	return id, bound, rows.Err()
}

func (s *Service) recoverSession(ctx context.Context, storeID string, a *payments.Attempt, now time.Time, opts RecoverOptions) (bool, string, error) {
	ref, amount := deref(a.ProviderRef), client.Money{Cents: a.Amount, Currency: a.Currency}
	account, err := s.Accounts.Named(ctx, storeID, gateway.Sezzle, a.AccountID, gateway.Mode(a.Mode))
	if err != nil {
		return false, "", err
	}
	f, found, err := s.factsOf(ctx, storeID, a)
	if err != nil {
		return false, "", err
	}
	if !found {
		return false, "order_missing", nil
	}
	o, err := s.Client.GetOrder(ctx, account, ref)
	if err != nil {
		return false, "", err
	}
	if string(o.UUID) != ref {
		return false, "order_identity_mismatch", nil
	}
	gateway.RecordObservationDetached(ctx, s.DB, s.Log, storeID, gateway.AttemptKey{AttemptID: a.ID}, gateway.Observation{Status: o.Status(amount, time.Now())})
	if !f.reconciled {
		return false, reservation.ReconciliationRequiredCode, nil
	}
	decide := func(o *client.Order) client.Decision {
		return o.Decide(client.Facts{Reference: reference(a), Amount: amount, Payable: f.payable, Cancelled: f.cancelled, Age: now.Sub(a.CreatedAt), Expiry: opts.Expiry, Now: time.Now()})
	}
	d := decide(o)
	if d.Step == client.Wait {
		return false, d.Reason, nil
	}
	if opts.DryRun {
		return false, "dry-run:" + map[client.Step]string{client.Capture: "capture", client.Release: "release", client.Released: "released", client.Expire: "expire"}[d.Step], nil
	}
	var resolved bool
	var note string
	err = s.DB.WithAdvisoryLocks(ctx, []string{payments.LockKey(storeID, f.code)}, func(ctx context.Context) (err error) {
		resolved, note, err = s.act(ctx, storeID, a, account, d, decide)
		return err
	})
	return resolved, note, err
}

// act carries the decision out. It holds the order's payment lock, so what it reads first can be trusted: while it waited
// for the lock a webhook can have settled the attempt, and then nothing is captured or released any more.
func (s *Service) act(ctx context.Context, storeID string, a *payments.Attempt, account gateway.Account, d client.Decision, decide func(*client.Order) client.Decision) (bool, string, error) {
	f, found, err := s.factsOf(ctx, storeID, a)
	if err != nil {
		return false, "", err
	}
	if found && !unresolved(f.status) {
		return true, "resolved_meanwhile:" + f.status, nil
	}
	if found && !f.reconciled {
		return false, reservation.ReconciliationRequiredCode, nil
	}
	ref, amount := *a.ProviderRef, client.Money{Cents: a.Amount, Currency: a.Currency}
	reason := d.Reason // of a release; "" for a session that expired
	if d.Step == client.Capture || d.Step == client.Release {
		expired := d == client.Decision{Step: client.Release, Reason: authorizationExpired}
		if expired && f.capture {
			// The capture that was decided can no longer be made, but it may have been made before the authorisation expired:
			// look again now that no other worker can be sending it. Whatever Sezzle shows by then is for the next pass.
			o, err := s.Client.GetOrder(ctx, account, ref)
			if err != nil {
				return false, "", err
			}
			if decide(o) != d {
				return false, "capture_deferred:provider_order_changed", nil
			}
		}
		v, err := s.decideCapture(ctx, storeID, a, expired)
		if err != nil {
			return false, "", err
		}
		switch v.step {
		case client.Wait:
			return false, "capture_deferred:" + v.reason, nil
		case client.Capture:
			if err := ctx.Err(); err != nil { // the pass was stopped: the next one captures
				return false, "", err
			}
			if err := s.Client.CaptureOrder(ctx, account, ref, amount, a.ID+":capture"); err != nil {
				return false, "", err // it may have happened: the next pass reads the order first
			}
			done, err := s.finish(ctx, storeID, a.ID, gateway.PaymentResult{State: gateway.Settled, ProviderRef: &ref}, map[string]any{"recovery": "captured"})
			return done == "settled", "captured:" + done, err
		}
		reason = v.reason
		if err := ctx.Err(); err != nil {
			return false, "", err
		}
		// The same request id each time: a release whose answer was lost is asked for again, not made twice.
		if err := s.Client.ReleaseOrder(ctx, account, ref, amount, a.ID+":release"); err != nil {
			return false, "", err
		}
	}
	result, action, label := gateway.PaymentResult{State: gateway.Declined, ProviderRef: &ref, ErrorMessage: gateway.Ptr("Sezzle checkout expired")}, "sezzle_session_expired", "expire:"
	released := reason != ""
	if released {
		result.ErrorMessage, action, label = gateway.Ptr("Sezzle authorization released"), "sezzle_authorization_released", "release:"
	} else {
		reason = "session_expired"
	}
	status, err := s.finish(ctx, storeID, a.ID, result, map[string]any{"recovery": reason, "released": released})
	if err != nil {
		return false, "", err
	}
	err = s.DB.WithStore(context.WithoutCancel(ctx), storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		return effects.Audit(ctx, tx, recoveryActor, "payment_attempt", a.ID, action, map[string]any{"providerRef": ref, "reason": reason, "status": status})
	})
	return status != "pending" && status != "unknown", label + status, err
}

func (s *Service) finish(ctx context.Context, storeID, attemptID string, r gateway.PaymentResult, metadata map[string]any) (status string, err error) {
	if r.Metadata, err = jsonx.Marshal(metadata); err != nil {
		return "", err
	}
	v, err := s.Payments.Finish(ctx, storeID, attemptID, r)
	if err != nil {
		return "", err
	}
	return v.Status, nil
}

// authorizationExpired is the reason client.Order.Decide gives for releasing an expired authorisation.
const authorizationExpired = "authorization_expired"

// verdict is Capture, Release with a reason, or Wait with what the capture waits for.
type verdict struct {
	step   client.Step
	reason string
}

// storedDecision is what decideCapture stored before, or the zero verdict.
func storedDecision(attempt json.RawMessage) verdict {
	prior := object(object(attempt)["capture_decision"])
	switch text(prior["action"]) {
	case string(policy.Capture):
		return verdict{step: client.Capture}
	case string(policy.CancelCapture):
		return verdict{client.Release, cmp.Or(text(prior["reason"]), "policy")}
	}
	return verdict{}
}

// decideCapture decides, under the order's locks and just before Sezzle is asked, whether the money is taken or given
// back. An authorisation that expired, or that the order no longer needs, is released; otherwise the store's payment
// policy has the last word. The decision is stored in the same transaction and is final either way (#520): a crash after
// the capture comes back here as a capture, and a release whose answer was lost is never followed by a capture. The one
// exception is a decided capture whose authorisation expired with nothing captured: Sezzle would refuse it for ever, so it
// becomes a release. Had the capture landed after all, Sezzle refuses the release, and the next pass records the capture.
func (s *Service) decideCapture(ctx context.Context, storeID string, a *payments.Attempt, expired bool) (v verdict, err error) {
	err = s.Locker.WithLockedSet(ctx, storeID, orderSubject(a.OrderID), func(ctx context.Context, tx *tenancy.Tx, held *locks.Held) error {
		v = verdict{}
		row, err := refunds.FindAttempt(ctx, tx, "id = $2 LIMIT 1 FOR UPDATE", a.ID)
		if err != nil {
			return err
		}
		if row == nil {
			v = verdict{client.Wait, "attempt_missing"}
			return nil
		}
		o, err := orderOf(ctx, tx, a.OrderID)
		if err != nil {
			return err
		}
		if o != nil && orderstate.ReconciliationRequired(o.Metadata) {
			v = verdict{client.Wait, reservation.ReconciliationRequiredCode}
			return nil
		}
		if v = storedDecision(row.Context); v.step == client.Release || v.step == client.Capture && !expired {
			return nil
		}
		if o == nil {
			v = verdict{client.Wait, "order_missing"}
			return nil
		}
		store := func(decided verdict) error {
			v = decided
			stored := map[string]string{"action": string(policy.Capture), "at": iso(effects.Now())}
			if v.step == client.Release {
				stored["action"], stored["reason"] = string(policy.CancelCapture), v.reason
			}
			b, err := jsonx.Marshal(stored)
			if err != nil {
				return err
			}
			_, err = tx.Exec(ctx, "UPDATE payment_attempt SET context = coalesce(context, '{}'::jsonb) || jsonb_build_object('capture_decision', $3::text::jsonb) WHERE id = $1 AND store_id = $2",
				a.ID, storeID, string(b))
			return err
		}
		if expired {
			return store(verdict{client.Release, authorizationExpired})
		}
		owed, err := payable(ctx, tx, o, row)
		if err != nil {
			return err
		}
		if !owed {
			return store(verdict{client.Release, "order_not_payable"})
		}
		holds, err := policy.ReservationsOf(ctx, tx, o.ID)
		if err != nil {
			return err
		}
		d, err := s.Policies.BeforeCapture(ctx, tx, policy.CaptureInput{Order: *o, AttemptID: a.ID, Amount: a.Amount, Currency: a.Currency, ProviderRef: deref(a.ProviderRef), Reservations: holds, Held: held})
		var broken *policy.UnavailableError
		if errors.As(err, &broken) {
			v = verdict{client.Wait, "policy_unavailable"}
			return nil
		}
		if err != nil {
			return err
		}
		if d.Action == policy.CancelCapture {
			return store(verdict{client.Release, "policy:" + d.Reason})
		}
		return store(verdict{step: client.Capture})
	})
	return v, err
}
